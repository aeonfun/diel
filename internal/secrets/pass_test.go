package secrets

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// The expected value came from a real Actions run of the verify workflow's
// openssl line (nonce abc123, a 18-byte value).
func TestFingerprintMatchesWorkflow(t *testing.T) {
	if got := Fingerprint("abc123", "probe-value-123456"); got != "2ce56a8ebd465e31" {
		t.Fatalf("Fingerprint = %s, want the workflow's 2ce56a8ebd465e31", got)
	}
	if got := Fingerprint("abc123", "123456789"); len(got) != 4 {
		t.Fatalf("a value under %d bytes gets 4 hex characters, got %q", ShortSecret, got)
	}
	if Fingerprint("a", "same-value-long-enough") == Fingerprint("b", "same-value-long-enough") {
		t.Fatal("the nonce must change the fingerprint")
	}
}

func TestFingerprintMatchesOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	for _, v := range []string{"short", "a-much-longer-token-value-0123456789"} {
		out, err := exec.Command("sh", "-c", `printf '%s' "$V" | openssl dgst -sha256 -hmac "$N" -r | cut -c1-64`).CombinedOutput()
		if err != nil {
			t.Skip("openssl:", err)
		}
		_ = out
		cmd := exec.Command("sh", "-c", `printf '%s' "$V" | openssl dgst -sha256 -hmac "$N" -r | cut -c1-64`)
		cmd.Env = append(os.Environ(), "V="+v, "N=00112233445566778899aabbccddeeff")
		raw, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		full := strings.TrimSpace(string(raw))
		want := full[:16]
		if len(v) < ShortSecret {
			want = full[:4]
		}
		if got := Fingerprint("00112233445566778899aabbccddeeff", v); got != want {
			t.Fatalf("Fingerprint(%q) = %s, openssl %s", v, got, want)
		}
	}
}

func TestVerifyNamesPads(t *testing.T) {
	got := VerifyNames([]string{"A_KEY", "B_KEY"})
	if !strings.HasPrefix(got, `["A_KEY","B_KEY",""`) || strings.Count(got, `"`) != 2*VerifySlots {
		t.Fatalf("VerifyNames = %s", got)
	}
}

func TestParseVerifyLog(t *testing.T) {
	log := "verify\tFingerprint secrets\t2026-10-14T20:15:41.2Z aeon-fp GH_GLOBAL set 2ce56a8ebd465e31\n" +
		"verify\tFingerprint secrets\t2026-10-14T20:15:41.3Z aeon-fp TELEGRAM_CHAT_ID set ab12\r\n" +
		"verify\tFingerprint secrets\t2026-10-14T20:15:41.4Z aeon-fp MISSING_KEY unset \n" +
		"verify\tFingerprint secrets\t2026-10-14T20:15:41.1Z   echo \"aeon-fp $name set $fp\"\n"
	got := ParseVerifyLog(log)
	if len(got) != 3 {
		t.Fatalf("got %d entries: %v", len(got), got)
	}
	if r := got["GH_GLOBAL"]; !r.Set || r.Fingerprint != "2ce56a8ebd465e31" {
		t.Fatalf("GH_GLOBAL = %+v", r)
	}
	if r := got["TELEGRAM_CHAT_ID"]; !r.Set || r.Fingerprint != "ab12" {
		t.Fatalf("TELEGRAM_CHAT_ID = %+v", r)
	}
	if r := got["MISSING_KEY"]; r.Set {
		t.Fatalf("MISSING_KEY = %+v", r)
	}
}

func TestCompare(t *testing.T) {
	n := "00112233445566778899aabbccddeeff"
	v := "the-value-on-this-machine"
	for _, tc := range []struct {
		local string
		r     Remote
		ok    bool
		want  string
	}{
		{v, Remote{Set: true, Fingerprint: Fingerprint(n, v)}, true, VerdictMatch},
		{v, Remote{Set: true, Fingerprint: Fingerprint(n, v+"x")}, true, VerdictDifferent},
		{v, Remote{}, true, VerdictMissingRepo},
		{"", Remote{Set: true, Fingerprint: "ab"}, true, VerdictMissingHere},
		{"", Remote{}, true, VerdictMissingBoth},
		{v, Remote{}, false, VerdictNotReported},
	} {
		if got := Compare(n, tc.local, tc.r, tc.ok); got != tc.want {
			t.Errorf("Compare(%q, %+v, %v) = %s, want %s", tc.local, tc.r, tc.ok, got, tc.want)
		}
	}
}

func TestParseChanges(t *testing.T) {
	got := parseChanges("A\taeon/x/NEW_KEY.gpg\nM\tapi/foo.gpg\nD\taeon/x/OLD_KEY.gpg\nR100\taeon/x/A_KEY.gpg\taeon/x/B_KEY.gpg\nM\t.gpg-id\nA\t.gitattributes\n")
	want := []Change{
		{Path: "aeon/x/NEW_KEY"},
		{Path: "api/foo"},
		{Path: "aeon/x/OLD_KEY", Removed: true},
		{Path: "aeon/x/A_KEY", Removed: true},
		{Path: "aeon/x/B_KEY"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("parseChanges = %+v\nwant %+v", got, want)
	}
}

func TestOwnedAndPassPath(t *testing.T) {
	store := t.TempDir()
	t.Setenv("PASSWORD_STORE_DIR", store)
	dir := filepath.Join(store, "aeon", "inst")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"GOOD_KEY.gpg", "lower.gpg", "NOTE.txt", "TELEGRAM_BOT_TOKEN.gpg"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.File{Secrets: config.Secrets{PassPrefix: "aeon/inst/", Pass: map[string]string{"GH_GLOBAL": "api/github-pat", "TELEGRAM_BOT_TOKEN": "api/tg"}}}
	got := Owned(cfg)
	want := map[string]string{
		"aeon/inst/GOOD_KEY":           "GOOD_KEY",
		"aeon/inst/TELEGRAM_BOT_TOKEN": "TELEGRAM_BOT_TOKEN",
		"api/github-pat":               "GH_GLOBAL",
		"api/tg":                       "TELEGRAM_BOT_TOKEN",
	}
	if len(got) != len(want) {
		t.Fatalf("Owned = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("Owned[%s] = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if !slices.Equal(OwnedNames(cfg), []string{"GH_GLOBAL", "GOOD_KEY", "TELEGRAM_BOT_TOKEN"}) {
		t.Fatalf("OwnedNames = %v", OwnedNames(cfg))
	}
	it := Item{Name: "RESEND_API_KEY", Secret: "RESEND_API_KEY"}
	if p := PassPath(cfg, it, ""); p != "aeon/inst/RESEND_API_KEY" {
		t.Fatalf("PassPath with the instance prefix = %q", p)
	}
	if p := PassPath(cfg, Item{Name: "GH_GLOBAL", Secret: "GH_GLOBAL"}, ""); p != "api/github-pat" {
		t.Fatalf("[secrets.pass] must win over the prefix, got %q", p)
	}
	if !PassHas("aeon/inst/GOOD_KEY") || PassHas("aeon/inst/NOPE") || PassHas("../x") {
		t.Fatal("PassHas reads the entry file")
	}
}

func TestDefaultPrefix(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "My Agent!")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DefaultPrefix(ws); got != "aeon/my-agent" {
		t.Fatalf("DefaultPrefix = %q", got)
	}
	if !config.PassPathOK(DefaultPrefix(ws)) {
		t.Fatal("the default prefix must be a valid pass path")
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
}

func TestInstallHook(t *testing.T) {
	store := t.TempDir()
	if err := InstallHook(store, "/x/aeon"); err == nil {
		t.Fatal("a store that is not a git repo has no hook to install")
	}
	gitInit(t, store)
	if err := InstallHook(store, "/x/a'eon"); err != nil {
		t.Fatal(err)
	}
	if !HookInstalled(store) {
		t.Fatal("hook not installed")
	}
	path := filepath.Join(store, ".git", "hooks", "post-commit")
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(raw), "#!/bin/sh\n") || !strings.Contains(string(raw), `'/x/a'\''eon'`) {
		t.Fatalf("hook body:\n%s", raw)
	}
	// Reinstalling replaces the block in place.
	if err := InstallHook(store, "/y/aeon"); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if strings.Count(string(raw), hookBegin) != 1 || !strings.Contains(string(raw), "/y/aeon") || strings.Contains(string(raw), "/x/a") {
		t.Fatalf("reinstall did not replace the block:\n%s", raw)
	}

	// An operator's own shell hook keeps its lines.
	other := t.TempDir()
	gitInit(t, other)
	own := filepath.Join(other, ".git", "hooks", "post-commit")
	if err := os.WriteFile(own, []byte("#!/bin/bash\necho mine\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallHook(other, "/x/aeon"); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(own)
	if !strings.HasPrefix(string(raw), "#!/bin/bash\necho mine\n") || !strings.Contains(string(raw), hookBegin) {
		t.Fatalf("own hook not kept:\n%s", raw)
	}

	// A hook in another language is left alone.
	py := t.TempDir()
	gitInit(t, py)
	pyHook := filepath.Join(py, ".git", "hooks", "post-commit")
	if err := os.WriteFile(pyHook, []byte("#!/usr/bin/env python3\nprint(1)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallHook(py, "/x/aeon"); err == nil {
		t.Fatal("a python hook must not be edited")
	}
}

// TestHookSkipsWhenOff pins that a write the engine makes itself (HookEnv=off)
// never re-enters the hook.
func TestHookSkipsWhenOff(t *testing.T) {
	store := t.TempDir()
	gitInit(t, store)
	marker := filepath.Join(t.TempDir(), "ran")
	fake := filepath.Join(t.TempDir(), "aeon")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallHook(store, fake); err != nil {
		t.Fatal(err)
	}
	commit := func(env ...string) {
		t.Helper()
		f := filepath.Join(store, "X.gpg")
		raw, _ := os.ReadFile(f)
		if err := os.WriteFile(f, append(raw, 'x'), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", "git add -A && git -c user.email=t@t -c user.name=t commit -qm c")
		cmd.Dir = store
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit: %v %s", err, out)
		}
	}
	commit(HookEnv + "=off")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the hook ran with AEON_PASS_HOOK=off")
	}
	commit()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the hook did not run on a plain commit")
	}
}

func TestRegister(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	ws := t.TempDir()
	gone := t.TempDir()
	for _, w := range []string{ws, gone} {
		if err := os.WriteFile(filepath.Join(w, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if Registered(ws) {
		t.Fatal("registered before Register")
	}
	if err := Register(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(gone, "aeon.toml")); err != nil {
		t.Fatal(err)
	}
	if err := Register(ws); err != nil {
		t.Fatal(err)
	}
	if err := Register(ws); err != nil {
		t.Fatal(err)
	}
	if !Registered(ws) || Registered(gone) {
		t.Fatalf("Workspaces = %v", Workspaces())
	}
	if n := len(Workspaces()); n != 1 {
		t.Fatalf("Workspaces = %v, want only %s", Workspaces(), ws)
	}
}
