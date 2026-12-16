package omp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A helper the engine starts while a skill runs (sqlite3 on the vault, ps) is
// an ordinary process of the same user, whose /proc environ a skill's shell
// can read on Linux. It gets the base keys only.
func TestHelperEnvCarriesNoCredentials(t *testing.T) {
	secret := map[string]string{
		"TELEGRAM_BOT_TOKEN":       "123456:telegram-secret-value",
		"ANTHROPIC_OAUTH_TOKEN":    "sk-ant-oat-secret-value",
		"GH_TOKEN":                 "gho_operator_login_secret",
		"GH_GLOBAL":                "ghp_fleet_pat_secret",
		"DIEL_LANGFUSE_SECRET_KEY": "sk-lf-secret-value",
		"DIEL_OUTBOUND_KEY":        "outbound-signing-secret",
	}
	for k, v := range secret {
		t.Setenv(k, v)
	}
	env := HelperEnv()
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, bad := secret[k]; bad || slices.Contains(secretValues(secret), v) {
			t.Errorf("helper env carries %s", k)
		}
	}
	if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }) {
		t.Fatalf("helper env has no PATH: %v", env)
	}
}

func secretValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// A run's transcript is its owner's alone (CS-8).
func TestTraceFilesAreOwnerOnly(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "omp.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lt := openLiveTrace(path, EnvSpec{})
	if lt == nil {
		t.Fatal("no live trace")
	}
	lt.f.Close()
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("live trace mode = %v, want 0600", fi.Mode().Perm())
	}
	final := filepath.Join(t.TempDir(), "final.jsonl")
	writeTraceFile(final, []byte("{}\n"))
	if fi, _ := os.Stat(final); fi.Mode().Perm() != 0o600 {
		t.Fatalf("final trace mode = %v, want 0600", fi.Mode().Perm())
	}
}
