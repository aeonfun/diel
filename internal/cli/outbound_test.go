package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/outbound"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// `aeon outbound`: list shows a staged draft; dispatch cards it; show
// prints the card; approve needs the carded --version and only records it
// (never sends, even on the owner with GH_GLOBAL set); --dry-run prints the
// exact request and changes nothing; reject declines. A decision is signed
// with AEON_OUTBOUND_KEY, and refused without it. Outside approve every
// subcommand but list refuses, and dispatch is a quiet no-op. It runs as the
// Actions owner (the dispatch job), where no sandbox is asked for.
func TestOutboundCommand(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GH_GLOBAL", "ghp-local-pat-never-used")
	t.Setenv(outbound.KeyEnv, "")
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	draft := "---\nrepo: acme/widget\nseverity: high\nchannel: pvr\ntitle: Widget auth bypass\nstatus: pending-operator-send\n---\n\n<!-- REPORT-BODY-START -->\nDetails.\n<!-- REPORT-BODY-END -->\n"
	mustWriteFile(t, filepath.Join(dir, "memory", "pending-disclosures", "acme-widget-auth.md"), draft)

	if code, _ := captureStderr(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", "deadbeef", "--no-git"})
	}); code != 1 {
		t.Fatalf("approve with outbound off: exit %d", code)
	}
	if code := cmdOutbound([]string{"dispatch", "--no-git"}); code != 0 {
		t.Fatalf("dispatch with outbound off: exit %d", code)
	}

	toml := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, toml, strings.Replace(string(raw), "\n[scheduler]\n", "\n[scheduler]\nowner = \"actions\"\n", 1)+
		"\n[security]\noutbound = \"approve\"\n[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n")

	code, out := captureStdout(t, func() int { return cmdOutbound(nil) })
	if code != 0 || !strings.Contains(out, "acme-widget-auth") || !strings.Contains(out, "staged") {
		t.Fatalf("list: exit %d\n%s", code, out)
	}
	// No signing key: the dispatcher cards and sends nothing.
	code, stderr := captureStderr(t, func() int { return cmdOutbound([]string{"dispatch", "--no-git"}) })
	if r, _ := outbound.Load(dir, "acme-widget-auth"); code != 1 || r != nil || !strings.Contains(stderr, outbound.KeyEnv) {
		t.Fatalf("dispatch without the key: exit %d, record %+v, %q", code, r, stderr)
	}
	t.Setenv(outbound.KeyEnv, "cli-test-key-0123456789abcdef0123456789")
	// --no-git: cards (the card is `outbound show` with no channel on), sends nothing.
	if code := cmdOutbound([]string{"dispatch", "--no-git"}); code != 1 {
		t.Fatalf("dispatch without git must report it sent nothing: exit %d", code)
	}
	r, _ := outbound.Load(dir, "acme-widget-auth")
	if r == nil || r.CardedAt.IsZero() {
		t.Fatalf("not carded: %+v", r)
	}
	v := r.Hash[:8]
	code, out = captureStdout(t, func() int { return cmdOutbound([]string{"show", "acme-widget-auth"}) })
	if code != 0 || !strings.Contains(out, "--version "+v) || !strings.Contains(out, "Details.") {
		t.Fatalf("show: exit %d\n%s", code, out)
	}
	code, stderr = captureStderr(t, func() int { return cmdOutbound([]string{"approve", "acme-widget-auth", "--no-git"}) })
	if code != 1 || !strings.Contains(stderr, "--version") {
		t.Fatalf("approve without --version: exit %d %q", code, stderr)
	}
	code, stderr = captureStderr(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", "0badc0de", "--no-git"})
	})
	if code != 1 || !strings.Contains(stderr, "not the carded version") {
		t.Fatalf("approve with a wrong version: exit %d %q", code, stderr)
	}
	code, out = captureStdout(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", v, "--dry-run", "--no-git"})
	})
	if code != 0 || !strings.Contains(out, "security-advisories/reports") || !strings.Contains(out, "vulnerabilities") {
		t.Fatalf("dry run: exit %d\n%s", code, out)
	}
	if r, _ := outbound.Load(dir, "acme-widget-auth"); r.State != outbound.StatePending {
		t.Fatalf("dry run changed the record: %+v", r)
	}
	t.Setenv(outbound.KeyEnv, "")
	code, stderr = captureStderr(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", v, "--by", "operator", "--no-git"})
	})
	if code != 1 || !strings.Contains(stderr, outbound.KeyEnv) {
		t.Fatalf("approve without the signing key: exit %d %q", code, stderr)
	}
	t.Setenv(outbound.KeyEnv, "cli-test-key-0123456789abcdef0123456789")
	code, out = captureStdout(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", v, "--by", "operator", "--no-git"})
	})
	if code != 0 || !strings.Contains(out, "the actions executor (the schedule owner) sends it") {
		t.Fatalf("approve: exit %d %q", code, out)
	}
	if r, _ := outbound.Load(dir, "acme-widget-auth"); r.State != outbound.StateApproved || r.Decision.Operator != "operator" || r.Decision.MAC == "" {
		t.Fatalf("approve on the owner must only record a signed decision: %+v", r)
	}
	code, out = captureStdout(t, func() int { return cmdOutbound([]string{"reject", "acme-widget-auth", "--no-git"}) })
	if code != 0 || !strings.Contains(out, "declined") {
		t.Fatalf("reject: exit %d %q", code, out)
	}
	if r, _ := outbound.Load(dir, "acme-widget-auth"); r.State != outbound.StateDeclined {
		t.Fatalf("record after reject: %+v", r)
	}
	if code, _ := captureStderr(t, func() int { return cmdOutbound([]string{"approve", "--bogus"}) }); code != 2 {
		t.Fatalf("bad flag: exit %d", code)
	}
}

func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// `--key-from pass` signs with the key from the pass entry [secrets.pass]
// maps, for this command only, so an Actions owner's laptop need not keep it
// in daemon.env.
func TestOutboundApproveKeyFromPass(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv(outbound.KeyEnv, "")
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID"} {
		t.Setenv(k, "")
	}
	bin := t.TempDir()
	mustWriteFile(t, filepath.Join(bin, "pass"), "#!/bin/sh\n[ \"$1\" = show ] && [ \"$2\" = aeon/outbound-key ] && echo pass-test-key-0123456789abcdef0123456789\n")
	if err := os.Chmod(filepath.Join(bin, "pass"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)
	mustWriteFile(t, filepath.Join(dir, "memory", "pending-disclosures", "acme-widget-auth.md"), "---\nrepo: acme/widget\nchannel: pvr\ntitle: Widget auth bypass\nstatus: pending-operator-send\n---\n\n<!-- REPORT-BODY-START -->\nDetails.\n<!-- REPORT-BODY-END -->\n")
	toml := filepath.Join(dir, "aeon.toml")
	raw, _ := os.ReadFile(toml)
	mustWriteFile(t, toml, strings.Replace(string(raw), "\n[scheduler]\n", "\n[scheduler]\nowner = \"actions\"\n", 1)+
		"\n[security]\noutbound = \"approve\"\n[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme/widget\"]\n")
	t.Setenv(outbound.KeyEnv, "pass-test-key-0123456789abcdef0123456789")
	if code := cmdOutbound([]string{"dispatch", "--no-git"}); code != 1 {
		t.Fatalf("dispatch: exit %d", code)
	}
	t.Setenv(outbound.KeyEnv, "")
	v := mustRec(t, dir).Hash[:8]
	if code, stderr := captureStderr(t, func() int {
		return cmdOutbound([]string{"approve", "acme-widget-auth", "--version", v, "--key-from", "pass", "--no-git"})
	}); code != 1 || !strings.Contains(stderr, "[secrets.pass]") {
		t.Fatalf("unmapped pass entry: exit %d %q", code, stderr)
	}
	raw, _ = os.ReadFile(toml)
	mustWriteFile(t, toml, string(raw)+"\n[secrets.pass]\nAEON_OUTBOUND_KEY = \"aeon/outbound-key\"\n")
	if code := cmdOutbound([]string{"approve", "acme-widget-auth", "--version", v, "--key-from", "pass", "--no-git"}); code != 0 {
		t.Fatalf("approve --key-from pass: exit %d", code)
	}
	s, _ := outbound.NewSigner(func(string) string { return "pass-test-key-0123456789abcdef0123456789" })
	dr, _ := outbound.ReadDraft(dir, "acme-widget-auth")
	if r := mustRec(t, dir); r.State != outbound.StateApproved || s.Approval(r, dr) != "" {
		t.Fatalf("not a valid signed approval: %+v", r)
	}
}

func mustRec(t *testing.T, dir string) *outbound.Record {
	t.Helper()
	r, err := outbound.Load(dir, "acme-widget-auth")
	if err != nil || r == nil {
		t.Fatalf("no record: %v", err)
	}
	return r
}

// A dry-run dispatch with outbound off says why nothing would send, where the
// workflow's plain dispatch stays quiet.
func TestOutboundDispatchDryRunOff(t *testing.T) {
	ws := t.TempDir()
	if err := scaffold.MustInit(ws, false); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	code, out := captureStdout(t, func() int { return cmdOutbound([]string{"dispatch", "--dry-run", "--no-git"}) })
	if code != 0 || !strings.Contains(out, `outbound is "off": dispatch sends nothing`) {
		t.Fatalf("exit %d, out %q", code, out)
	}
	if code, out := captureStdout(t, func() int { return cmdOutbound([]string{"dispatch", "--no-git"}) }); code != 0 || out != "" {
		t.Fatalf("plain dispatch: exit %d, out %q", code, out)
	}
}
