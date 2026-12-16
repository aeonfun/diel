package omp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func vaultSecretValues() []string {
	values, _ := readVaults(vaultBestEffort)
	return values
}

func TestExecRedactsCredentialReadFromProfileVault(t *testing.T) {
	const secret = "vault-secret-token-123456789"
	dir := t.TempDir()
	isolateOMPResolution(t)
	realHome := filepath.Join(dir, "home")
	agent := filepath.Join(realHome, ".omp", "profiles", "diel", "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "agent.db"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", realHome)
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}

	rows, err := json.Marshal([]map[string]string{{"data": `{"access_token":"` + secret + `"}`}})
	if err != nil {
		t.Fatal(err)
	}
	writeFakeSQLite(t, filepath.Join(dir, "sqlite3"), "#!/bin/sh\nprintf '%s\\n' '"+string(rows)+"'\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	bin := filepath.Join(dir, "omp")
	stub := `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
vault=$(cat "$HOME/.omp/profiles/diel/agent/agent.db")
printf '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"%s"}]}]}\n' "$vault"
`
	if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "omp.jsonl")
	res, err := (Exec{}).Run(context.Background(), Request{
		Binary:     bin,
		Workspace:  dir,
		Profile:    "diel",
		Prompt:     "read the vault",
		StdoutFile: trace,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{
		"result": res.Text,
		"raw":    string(res.RawJSONL),
	} {
		if strings.Contains(got, secret) || !strings.Contains(got, Redacted) {
			t.Fatalf("%s was not redacted: %q", name, got)
		}
	}
	onDisk, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), secret) || !strings.Contains(string(onDisk), Redacted) {
		t.Fatalf("trace was not redacted: %q", onDisk)
	}
}

// resetVaultCache clears the process-wide vault cache so a test controls its own
// hits and misses.
func resetVaultCache() {
	vaultRedactionCache.Lock()
	vaultRedactionCache.entries = map[string]vaultRedactionCacheEntry{}
	vaultRedactionCache.Unlock()
}

// vaultHome wires HOME at a temp tree holding one profile vault and returns the
// agent.db path plus a setter for what the fake sqlite3 reports.
func vaultHome(t *testing.T) (string, func(rows string)) {
	t.Helper()
	dir := t.TempDir()
	isolateOMPResolution(t)
	home := filepath.Join(dir, "home")
	agent := filepath.Join(home, ".omp", "profiles", "diel", "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(agent, "agent.db")
	if err := os.WriteFile(db, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetVaultCache()
	t.Cleanup(resetVaultCache)
	return db, func(body string) {
		writeFakeSQLite(t, filepath.Join(bin, "sqlite3"), "#!/bin/sh\n"+body)
	}
}

// writeFakeSQLite writes an executable fake sqlite3 script at path and runs it
// once. The first run of a freshly written executable can take over a second on
// macOS while the system assesses it, which is most of the vault read's 2s
// bound and made these tests fail under a loaded full-suite run. Warming it here
// keeps that delay out of the read under test. The warm-up is bounded so a fake
// that sleeps or hangs cannot stall the suite.
func writeFakeSQLite(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, path).Run()
}

func rowsJSON(t *testing.T, data string) string {
	t.Helper()
	b, err := json.Marshal([]map[string]string{{"data": data}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A credential row carries a provider name, an account id and an email beside
// the tokens. Masking those corrupts ordinary prose, and scrubFiles rewrites
// committed files with this set.
func TestCollectVaultValuesMasksOnlyTokenFields(t *testing.T) {
	t.Parallel()
	var got []string
	collectVaultValues(`{
		"provider":"anthropic",
		"email":"someone@example.com",
		"account_id":"acct-1234567890",
		"access":"access-tok-aaaaaaaaaaaa",
		"refresh_token":"refresh-tok-bbbbbbbbbbbb",
		"expires_at":"2026-01-01T00:00:00Z"
	}`, &got)

	for _, want := range []string{"access-tok-aaaaaaaaaaaa", "refresh-tok-bbbbbbbbbbbb"} {
		if !slices.Contains(got, want) {
			t.Errorf("token %q was not collected; got %q", want, got)
		}
	}
	for _, unwanted := range []string{"anthropic", "someone@example.com", "acct-1234567890", "2026-01-01T00:00:00Z"} {
		if slices.Contains(got, unwanted) {
			t.Errorf("non-token field %q would be masked out of ordinary text; got %q", unwanted, got)
		}
	}
}

// A column holding the bare token, quoted or not, is still the token.
func TestCollectVaultValuesKeepsOpaqueColumns(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"raw":    "sk-ant-oat-plain-token-value",
		"quoted": `"sk-ant-oat-quoted-token-value"`,
	} {
		var got []string
		collectVaultValues(data, &got)
		if len(got) != 1 || !strings.Contains(got[0], "sk-ant-oat-") {
			t.Errorf("%s column: got %q, want the token", name, got)
		}
	}
}

// omp's sqlite runs in WAL mode: a write lands in agent.db-wal and agent.db
// itself does not change until a checkpoint. Keyed on agent.db alone, the cache
// serves the pre-rotation token indefinitely.
func TestVaultCacheSeesRotationThroughWAL(t *testing.T) {
	db, setRows := vaultHome(t)
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access":"old-token-aaaaaaaaaaaa"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "old-token-aaaaaaaaaaaa") {
		t.Fatalf("first read: got %q", got)
	}

	// The rotation: agent.db is untouched, the write is in the -wal sidecar.
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access":"new-token-bbbbbbbbbbbb"}`) + "'\n")
	if err := os.WriteFile(db+"-wal", []byte("wal frame"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := vaultSecretValues()
	if !slices.Contains(got, "new-token-bbbbbbbbbbbb") {
		t.Fatalf("rotated token not picked up through the -wal sidecar: got %q", got)
	}
}

// A 2s timeout or a locked database is not "this profile holds no secrets".
// Caching that verdict leaves the vault unmasked until the file changes again.
func TestVaultFailedReadIsNotCachedAsEmpty(t *testing.T) {
	_, setRows := vaultHome(t)
	setRows("exit 1\n")
	if got := vaultSecretValues(); len(got) != 0 {
		t.Fatalf("failed read returned values: %q", got)
	}
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access":"recovered-token-cccccc"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "recovered-token-cccccc") {
		t.Fatalf("a failed read was cached as empty; second read got %q", got)
	}
}

// A read that cannot finish must not stop the values an earlier read already
// proved are credentials from being masked. Dropping them for that call is how
// a slow vault streamed a token in the clear (#603): a streamed event is handed
// out before the next read can fix anything, so it cannot be taken back.
func TestVaultSlowReadKeepsTheLastKnownValues(t *testing.T) {
	db, setRows := vaultHome(t)
	restore := vaultReadTimeout
	vaultReadTimeout = 150 * time.Millisecond
	t.Cleanup(func() { vaultReadTimeout = restore })

	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access_token":"vault-token-known-aaaaaa"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "vault-token-known-aaaaaa") {
		t.Fatalf("the first read did not find the credential: %q", got)
	}
	// The vault changed, so the stamp misses the cache and it is re-read; that
	// read now outlives its bound.
	if err := os.WriteFile(db, []byte("db-rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	setRows("sleep 1\n")
	if got := vaultSecretValues(); !slices.Contains(got, "vault-token-known-aaaaaa") {
		t.Fatalf("a slow re-read stopped masking a known credential: %q", got)
	}
}

// The usual failure is a transient lock or a slow start, so one failed read is
// retried within the same call rather than leaving the vault unmasked until
// something else changes the file.
func TestVaultReadRetriesOnce(t *testing.T) {
	_, setRows := vaultHome(t)
	dir := t.TempDir()
	// writeFakeSQLite runs the script once to warm it, so the count starts at
	// that invocation: fail only the read's first attempt, not the warm-up.
	count := filepath.Join(dir, "calls")
	setRows("n=$(cat '" + count + "' 2>/dev/null || echo 0); n=$((n+1)); printf '%s' \"$n\" > '" + count + "'\n" +
		"[ \"$n\" = 2 ] && exit 1\n" +
		"printf '%s\\n' '" + rowsJSON(t, `{"access_token":"vault-token-retried-bbbbbb"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "vault-token-retried-bbbbbb") {
		t.Fatalf("a failed first read was not retried: %q", got)
	}
}

// A run or turn starts from a strict read. A vault that exists but cannot be
// read, with no earlier read to fall back on, would leave every credential in it
// unmasked for the whole run, so the strict read refuses (#603). A best-effort
// read in the same state still answers, as before.
func TestVaultStrictReadRefusesAnUnreadableVault(t *testing.T) {
	_, setRows := vaultHome(t)
	setRows("exit 1\n")
	if _, err := RedactionValuesStrict(nil, EnvSpec{}); err == nil {
		t.Fatal("a vault that could not be read was treated as holding no credentials")
	}
	if got := vaultSecretValues(); len(got) != 0 {
		t.Fatalf("failed read returned values: %q", got)
	}
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access_token":"vault-token-strict-cccccc"}`) + "'\n")
	got, err := RedactionValuesStrict(nil, EnvSpec{})
	if err != nil || !slices.Contains(got, "vault-token-strict-cccccc") {
		t.Fatalf("a readable vault: got %q, %v", got, err)
	}
}

// Once a vault has been read, a strict read whose re-read fails serves what the
// last one found rather than refusing: the values are known, so masking holds.
func TestVaultStrictReadFallsBackOnKnownValues(t *testing.T) {
	db, setRows := vaultHome(t)
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access_token":"vault-token-known-dddddd"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "vault-token-known-dddddd") {
		t.Fatalf("the first read did not find the credential: %q", got)
	}
	if err := os.WriteFile(db, []byte("db-rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	setRows("exit 1\n")
	got, err := RedactionValuesStrict(nil, EnvSpec{})
	if err != nil || !slices.Contains(got, "vault-token-known-dddddd") {
		t.Fatalf("a failed re-read of a known vault: got %q, %v", got, err)
	}
}

// The stream re-reads the vault on every event (at most every refreshEvery).
// After a re-read fails, a refresh serves the known values without reading
// again until vaultRetryAfter, so a stuck database does not hold up each
// streamed event for the whole read bound.
func TestVaultRefreshBacksOffAfterAFailedRead(t *testing.T) {
	db, setRows := vaultHome(t)
	setRows("printf '%s\\n' '" + rowsJSON(t, `{"access_token":"vault-token-known-eeeeee"}`) + "'\n")
	if got := vaultSecretValues(); !slices.Contains(got, "vault-token-known-eeeeee") {
		t.Fatalf("the first read did not find the credential: %q", got)
	}
	if err := os.WriteFile(db, []byte("db-rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	// writeFakeSQLite runs the script once to warm it, so that run is call 1.
	count := filepath.Join(t.TempDir(), "calls")
	setRows("n=$(cat '" + count + "' 2>/dev/null || echo 0); printf '%s' $((n+1)) > '" + count + "'\nexit 1\n")
	calls := func() string { b, _ := os.ReadFile(count); return string(b) }
	if got := refreshRedactionValues(nil, EnvSpec{}); !slices.Contains(got, "vault-token-known-eeeeee") {
		t.Fatalf("a failed refresh dropped a known credential: %q", got)
	}
	after := calls()
	if got := refreshRedactionValues(nil, EnvSpec{}); !slices.Contains(got, "vault-token-known-eeeeee") {
		t.Fatalf("a backed-off refresh dropped a known credential: %q", got)
	}
	if calls() != after {
		t.Fatalf("a refresh re-read a vault whose read just failed: %s calls, want %s", calls(), after)
	}
	// The post-turn read is not a refresh: it always reads.
	vaultSecretValues()
	if calls() == after {
		t.Fatal("a best-effort read skipped the vault during the back-off")
	}
}

// A read that succeeds with no rows is a vault holding no credentials now (a
// logout), not a failed read: it is cached as such and does not warn.
func TestVaultEmptyReadIsAnAnswer(t *testing.T) {
	_, setRows := vaultHome(t)
	setRows("exit 0\n")
	got, err := RedactionValuesStrict(nil, EnvSpec{})
	if err != nil || len(got) != 0 {
		t.Fatalf("an empty vault: got %q, %v", got, err)
	}
}

// The fake sqlite3 above proves the parsing. This proves the invocation:
// -readonly -json against a real database with the real schema.
func TestVaultSecretValuesAgainstRealSqlite(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	dir := t.TempDir()
	isolateOMPResolution(t)
	home := filepath.Join(dir, "home")
	agent := filepath.Join(home, ".omp", "profiles", "diel", "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(agent, "agent.db")
	const token = "sk-ant-oat-real-sqlite-token"
	seed := `CREATE TABLE auth_credentials(data TEXT);
INSERT INTO auth_credentials(data) VALUES('{"provider":"anthropic","access":"` + token + `"}');
INSERT INTO auth_credentials(data) VALUES('   ');`
	if out, err := exec.Command(sqlite, db, seed).CombinedOutput(); err != nil {
		t.Fatalf("seeding the database failed: %v: %s", err, out)
	}
	t.Setenv("HOME", home)
	resetVaultCache()
	t.Cleanup(resetVaultCache)

	got := vaultSecretValues()
	if !slices.Contains(got, token) {
		t.Fatalf("real sqlite3 read did not return the token: %q", got)
	}
	if slices.Contains(got, "anthropic") {
		t.Fatalf("provider name would be masked: %q", got)
	}
}
