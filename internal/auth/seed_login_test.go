package auth

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// vaultSchema is the omp auth_credentials table a real `omp usage` creates.
const vaultSchema = `CREATE TABLE auth_credentials (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	provider TEXT NOT NULL,
	credential_type TEXT NOT NULL,
	data TEXT NOT NULL,
	disabled_cause TEXT DEFAULT NULL,
	identity_key TEXT DEFAULT NULL,
	created_at INTEGER NOT NULL DEFAULT (CAST(strftime('%s','now') AS INTEGER)),
	updated_at INTEGER NOT NULL DEFAULT (CAST(strftime('%s','now') AS INTEGER))
);`

// seedVault sets up a runner-like machine: a fresh HOME with an empty omp
// vault, a stub omp and no codex env credential.
func seedVault(t *testing.T) (*config.File, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_CODEX_OAUTH_TOKEN", "")
	t.Setenv(omp.PathEnv, writeFakeOMP(t, t.TempDir(), "{}"))
	cfg := &config.File{}
	db := filepath.Join(home, ".omp", "profiles", Profile(cfg), "agent", "agent.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sq, db, vaultSchema).CombinedOutput(); err != nil {
		t.Fatalf("create vault: %v: %s", err, out)
	}
	return cfg, db
}

func vaultExec(t *testing.T, db, sql string) {
	t.Helper()
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
}

// A blob exported while its row was disabled used to seed a disabled row, so
// the runner had a "seeded" Codex login that HasLogin never counted and the
// usage gate never fell back to it. A seed is a fresh restore: omp itself
// disables the row again if the token really is dead.
func TestSeedCredentialSeedsAnEnabledLogin(t *testing.T) {
	cfg, _ := seedVault(t)
	blob := `[{"provider":"openai-codex","credential_type":"oauth","data":"{\"refresh\":\"r\"}","identity_key":null,"disabled_cause":"oauth refresh failed: invalid_grant"}]`
	if err := SeedCredential(cfg, "openai-codex", []byte(blob)); err != nil {
		t.Fatal(err)
	}
	if !HasLogin(cfg, "openai-codex") {
		t.Fatal("a seeded codex login must count as a login")
	}
	if got := DisabledLogin(cfg, "openai-codex"); got != "" {
		t.Fatalf("seeded login reported disabled: %q", got)
	}
}

// A real outage: the seeded Codex refresh token had been rotated by
// another machine, so omp's first usage probe on the runner failed the refresh
// and disabled the row. HasLogin is then rightly false, and DisabledLogin says
// why, so the usage gate's skip line can tell the operator to re-export.
func TestSeededLoginDisabledByOmpIsNoLoginWithACause(t *testing.T) {
	cfg, db := seedVault(t)
	blob := `[{"provider":"openai-codex","credential_type":"oauth","data":"{\"refresh\":\"r\"}","identity_key":null,"disabled_cause":null}]`
	if err := SeedCredential(cfg, "openai-codex", []byte(blob)); err != nil {
		t.Fatal(err)
	}
	if !HasLogin(cfg, "openai-codex") {
		t.Fatal("fresh seed must count as a login")
	}
	// What omp writes when the refresh token was already rotated elsewhere.
	vaultExec(t, db, `UPDATE auth_credentials SET disabled_cause = 'Encountered invalidated oauth token for user, failing request' WHERE provider = 'openai-codex';`)
	if HasLogin(cfg, "openai-codex") {
		t.Fatal("a login omp disabled must not count")
	}
	if got := DisabledLogin(cfg, "openai-codex"); !strings.Contains(got, "invalidated oauth token") {
		t.Fatalf("DisabledLogin = %q, want omp's cause", got)
	}
	if got := DisabledLogin(cfg, "anthropic"); got != "" {
		t.Fatalf("no anthropic row, got %q", got)
	}
}

// omp's cause for a rejected Codex refresh embeds the raw 401 body; the line
// doctor and the usage gate print keeps one readable cause, no cut JSON.
func TestDisabledCauseIsOneLine(t *testing.T) {
	raw := "oauth refresh failed: OAuthError: openai-codex token refresh failed: 401 {\n  \"error\": {\n    \"message\": \"Your refresh token has already been used to generate a new access token. Please try signing in again.\",\n    \"type\": \"invalid_request_error\"\n  }\n}"
	got := disabledCause(raw)
	if want := "oauth refresh failed: openai-codex token refresh failed: 401 (Your refresh token has already been used to generate a new access token)"; got != want {
		t.Fatalf("disabledCause = %q, want %q", got, want)
	}
	if got := disabledCause(`refresh failed: 400 {"error":"invalid_grant","error_description":"Token revoked`); got != "refresh failed: 400 (Token revoked)" {
		t.Fatalf("cut body: %q", got)
	}
	if got := disabledCause("Encountered invalidated oauth token for user, failing request"); got != "Encountered invalidated oauth token for user, failing request" {
		t.Fatalf("plain cause changed: %q", got)
	}
	if got := disabledCause("401 " + strings.Repeat("x", 300)); len([]rune(got)) > disabledCauseMax+3 || strings.ContainsAny(got, "{\n") {
		t.Fatalf("long cause not cut: %q", got)
	}
}
