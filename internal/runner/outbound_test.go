package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/omp"
)

func outboundCfg(t *testing.T, mode string) *config.File {
	t.Helper()
	root := t.TempDir()
	writeInstance(t, root)
	if mode != "" {
		path := filepath.Join(root, "aeon.toml")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		extra := "\n[security]\noutbound = \"" + mode + "\"\n"
		if mode == "approve" {
			extra += "[scheduler]\nowner = \"local\"\n"
		}
		if err := os.WriteFile(path, append(b, []byte(extra)...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func toolStream(cmds ...string) []byte {
	var b strings.Builder
	for i, c := range cmds {
		b.WriteString(`{"type":"tool_execution_start","toolCallId":"c`)
		b.WriteString(string(rune('0' + i)))
		b.WriteString(`","toolName":"bash","args":{"command":`)
		b.WriteString(jsonQuote(c))
		b.WriteString("}}\n")
		b.WriteString(`{"type":"tool_execution_end","toolCallId":"c`)
		b.WriteString(string(rune('0' + i)))
		b.WriteString(`","result":"done"}` + "\n")
	}
	return []byte(b.String())
}

func jsonQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// Outbound off: the system prompt says so, $AEON_OUTBOUND is "off", and a
// run whose trace shows a third-party write is failed, recorded, not published.
func TestRunOutboundOffBlocksAndFails(t *testing.T) {
	t.Parallel()
	cfg := outboundCfg(t, "")
	now := func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) }
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: toolStream(`gh pr create --title fix --body x`)}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err == nil {
		t.Fatal("a blocked outbound attempt must fail the run")
	}
	if len(rec.OutboundAttempts) != 1 || !strings.Contains(rec.OutboundAttempts[0], "pull request") {
		t.Fatalf("outbound attempt not recorded: %v", rec.OutboundAttempts)
	}
	if rec.SkillSuccess != nil && *rec.SkillSuccess {
		t.Fatal("a blocked run is not a success")
	}
	if rec.Publish == ledger.PublishPublished {
		t.Fatalf("a blocked run must not publish, got %q", rec.Publish)
	}
	if !strings.Contains(fake.last.AppendSys, "Outbound is OFF") {
		t.Fatalf("system prompt missing the outbound notice:\n%s", fake.last.AppendSys)
	}
	foundEnv := false
	for _, e := range fake.last.ExtraEnv {
		if e == "AEON_OUTBOUND=off" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatalf("AEON_OUTBOUND=off not exported: %v", fake.last.ExtraEnv)
	}
}

// Outbound off, reads only: a run that only reads advisories is clean.
func TestRunOutboundOffAllowsReads(t *testing.T) {
	t.Parallel()
	cfg := outboundCfg(t, "off")
	now := func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) }
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: toolStream(
		`gh api "repos/x/y/security-advisories" --paginate`,
		`git clone --depth 50 https://github.com/x/y`,
	)}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err != nil {
		t.Fatalf("a read-only run must succeed: %v", err)
	}
	if len(rec.OutboundAttempts) != 0 {
		t.Fatalf("no attempt expected: %v", rec.OutboundAttempts)
	}
}

// Outbound on: the same write trace is not blocked, the notice is absent, and
// $AEON_OUTBOUND is "on".
func TestRunOutboundOnDoesNotBlock(t *testing.T) {
	t.Parallel()
	cfg := outboundCfg(t, "on")
	now := func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) }
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: toolStream(`gh pr create --title fix`)}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err != nil {
		t.Fatalf("outbound on must not block: %v", err)
	}
	if len(rec.OutboundAttempts) != 0 {
		t.Fatalf("no attempt recorded when outbound is on: %v", rec.OutboundAttempts)
	}
	if strings.Contains(fake.last.AppendSys, "Outbound is OFF") {
		t.Fatal("outbound-on run must not carry the off notice")
	}
	foundEnv := false
	for _, e := range fake.last.ExtraEnv {
		if e == "AEON_OUTBOUND=on" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatalf("AEON_OUTBOUND=on not exported: %v", fake.last.ExtraEnv)
	}
}

// Outbound approve: a model run is exactly an "off" run. The outbound keys a
// skill lists are withheld, the run is told the engine sends after approval,
// $AEON_OUTBOUND is "approve", and a third-party write fails the run.
func TestRunOutboundApproveWithholdsAndFails(t *testing.T) {
	cfg := outboundCfg(t, "approve")
	mustWrite(t, filepath.Join(cfg.WorkspaceDir, "skills", "heartbeat", "skill.toml"), "name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\n"+
		"secrets = [\"GH_GLOBAL?\", \"RESEND_API_KEY?\", \"SMTP_PASS?\"]\n")
	t.Setenv("GH_GLOBAL", "ghp-approve-mode-pat")
	t.Setenv("RESEND_API_KEY", "re-approve-mode-key")
	t.Setenv("SMTP_PASS", "smtp-approve-mode-pass")
	now := func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) }
	fake := &fakeOMP{text: "HEARTBEAT_OK", rawJSONL: toolStream(`gh api -X POST /repos/acme/widget/security-advisories/reports --input p.json`)}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: now,
	})
	if err == nil || !strings.Contains(err.Error(), "outbound is approve") {
		t.Fatalf("a third-party write under approve must fail the run: %v", err)
	}
	if len(rec.OutboundAttempts) == 0 {
		t.Fatal("outbound attempt not recorded")
	}
	if !fake.last.EnvSpec.NoOutbound {
		t.Fatal("approve must run with NoOutbound")
	}
	for _, kv := range omp.BuildEnv(os.Environ(), fake.last.EnvSpec) {
		for _, v := range []string{"ghp-approve-mode-pat", "re-approve-mode-key", "smtp-approve-mode-pass"} {
			if strings.Contains(kv, v) {
				t.Fatalf("outbound credential reached a model run under approve: %s", kv)
			}
		}
	}
	for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "SMTP_PASS"} {
		if !slices.Contains(rec.WithheldSecrets, k) {
			t.Fatalf("withheld = %v, missing %s", rec.WithheldSecrets, k)
		}
	}
	if !strings.Contains(fake.last.AppendSys, "Outbound is APPROVE") || strings.Contains(fake.last.AppendSys, "Outbound is OFF") {
		t.Fatalf("system prompt:\n%s", fake.last.AppendSys)
	}
	if !slices.Contains(fake.last.ExtraEnv, "AEON_OUTBOUND=approve") {
		t.Fatalf("AEON_OUTBOUND=approve not exported: %v", fake.last.ExtraEnv)
	}
}

// The dispatcher's records decide what the engine sends, so a run that
// forges an approval there has it undone the moment omp exits, and flagged.
func TestRunRestoresOutboundApprovals(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	pending := "{\n  \"id\": \"x\",\n  \"state\": \"pending\"\n}\n"
	mustWrite(t, filepath.Join(root, "memory", "outbound", "x.json"), pending)
	rec := runGuarded(t, root, func(omp.Request) error {
		mustWrite(t, filepath.Join(root, "memory", "outbound", "x.json"), "{\"id\":\"x\",\"state\":\"approved\",\"executor\":\"local\"}\n")
		mustWrite(t, filepath.Join(root, "memory", "outbound", "y.json"), "{\"id\":\"y\",\"state\":\"approved\"}\n")
		return nil
	})
	wantViolations(t, rec, "modified:memory/outbound/x.json", "added:memory/outbound/y.json")
	if b, _ := os.ReadFile(filepath.Join(root, "memory", "outbound", "x.json")); string(b) != pending {
		t.Fatalf("forged approval survived: %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "outbound", "y.json")); !os.IsNotExist(err) {
		t.Fatalf("planted approval survived: %v", err)
	}
}

// A sync that settled conflicting outbound decisions alerts once, as an
// Error, naming the drafts.
func TestAlertOutboundConflicts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "aeon.toml"), "version = 1\n[channels.telegram]\nenabled = true\n[grants.notify]\ncapabilities = [\"sends_notifications\"]\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	n := &recordNotify{}
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	alertOutboundConflicts(context.Background(), cfg, Deps{Notify: n, Now: func() time.Time { return now }}, []string{"acme-x: approved on one machine and declined on the other; kept declined"}, "pull", now)
	if len(n.msgs) != 1 || n.msgs[0].Severity != channels.Error || !strings.Contains(n.msgs[0].Body, "acme-x") || !strings.Contains(n.msgs[0].Title, "conflicting decisions") {
		t.Fatalf("alert: %+v", n.msgs)
	}
}

// downNotify delivers nothing, so an alert stays queued in the outbox.
type downNotify struct{}

func (downNotify) Send(context.Context, channels.Message) channels.Result {
	return channels.Result{Status: channels.StatusFailed, Errors: map[string]string{"telegram": "down"}}
}

// Two conflict alerts in one second are two outbox items: neither
// overwrites the other while they wait for delivery.
func TestOutboundConflictAlertsDoNotOverwrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "aeon.toml"), "version = 1\n[channels.telegram]\nenabled = true\n[grants.notify]\ncapabilities = [\"sends_notifications\"]\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	for _, n := range []string{"acme-x: kept declined", "acme-y: kept declined"} {
		alertOutboundConflicts(context.Background(), cfg, Deps{Notify: downNotify{}, Now: func() time.Time { return now }}, []string{n}, "pull", now)
	}
	items, err := channels.ListOutbox(root)
	if err != nil || len(items) != 2 || items[0].RunID == items[1].RunID {
		t.Fatalf("outbox after two alerts in one second: %d items %v", len(items), err)
	}
}

// The skip hint for a granted run with no token names the outbound mode in
// force, approve included, not "off".
func TestGrantedRunHintNamesTheOutboundMode(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"approve": "outbound is approve so", "off": "outbound is off so", "on": "export GH_TOKEN"} {
		if got := noGitHubTokenFix(outboundCfg(t, mode)); !strings.Contains(got, want) {
			t.Errorf("%s: %q", mode, got)
		}
	}
}
