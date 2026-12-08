package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestToolGrantNamesResolvesEachWriteGrant: every grant behind an approved
// write-capable tool is named once, read-only tools and the repository grant
// (counted by githubGranted) are not, and a grant at its max_daily_actions no
// longer resolves.
func TestToolGrantNamesResolvesEachWriteGrant(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	cfg := &config.File{WorkspaceDir: ws, Grants: map[string]config.Grant{
		"ship":  {Capabilities: []string{"deploy", "publish"}, MaxDailyActions: 2},
		"payer": {Capabilities: []string{"payment"}},
		"repo":  {Capabilities: []string{"repository_write"}},
	}}
	cfg.OMP.Provider = "auto"
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	approved := []string{"web.search", "deploy.vercel", "deploy.netlify", "pay.invoice", "git.push"}
	got := toolGrantNames(cfg, approved, "local", now)
	if len(got) != 2 || !contains(got, "ship") || !contains(got, "payer") {
		t.Fatalf("grants = %v, want ship and payer once each", got)
	}

	sk := &skill.Skill{}
	chargeToolGrants(cfg, sk, approved, "local", now)
	if used := config.DailyUsed(ws, "ship", now); used != 1 {
		t.Fatalf("ship used = %d, want 1 (one run, two deploy tools)", used)
	}
	if used := config.DailyUsed(ws, "payer", now); used != 1 {
		t.Fatalf("payer used = %d, want 1", used)
	}
	chargeToolGrants(cfg, sk, approved, "local", now)
	if contains(toolGrantNames(cfg, approved, "local", now), "ship") {
		t.Fatal("a grant at its max_daily_actions must stop resolving")
	}
	if _, stripped := enforceToolCaps(cfg, &skill.Skill{Tools: []string{"deploy.vercel"}}, "local", now); !contains(stripped, "deploy") {
		t.Fatalf("a spent deploy grant must strip the tool, stripped=%v", stripped)
	}
}

// TestRunChargesToolGrant: a run that starts with a granted deploy tool spends
// one of that grant's daily actions, so max_daily_actions bounds it.
func TestRunChargesToolGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	manifest := filepath.Join(root, "skills", "heartbeat", "skill.toml")
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(strings.Replace(string(b), `tools = ["read", "write"]`, `tools = ["read", "write", "deploy.vercel"]`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Grants = map[string]config.Grant{"ship": {Capabilities: []string{"deploy"}, MaxDailyActions: 1}}
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return now }}
	opts := Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}
	if _, err := Run(context.Background(), cfg, opts, deps); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(fake.last.Tools, ","), "deploy_vercel") {
		t.Fatalf("the granted tool should reach omp, tools=%v", fake.last.Tools)
	}
	if used := config.DailyUsed(root, "ship", now); used != 1 {
		t.Fatalf("ship used = %d, want 1", used)
	}
	rec, err := Run(context.Background(), cfg, opts, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(rec.StrippedCaps, "deploy") {
		t.Fatalf("once the daily cap is spent the deploy tool must be stripped, stripped=%v", rec.StrippedCaps)
	}
}

// TestHeartbeatShareUsesNotificationGrant: the heartbeat wiring resolves a
// share's grant like a run's notification and charges it, so a spent
// max_daily_actions stops the next share.
func TestHeartbeatShareUsesNotificationGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.File{WorkspaceDir: root, Grants: map[string]config.Grant{
		"notify": {Capabilities: []string{"sends_notifications"}, MaxDailyActions: 1},
	}}
	_, deps := HeartbeatWiring(cfg)
	now := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	g := deps.ShareGrant(now)
	if g != "notify" {
		t.Fatalf("share grant = %q, want notify", g)
	}
	deps.ChargeGrant(g, now)
	if got := deps.ShareGrant(now); got != "" {
		t.Fatalf("a spent notification grant must not authorize another share, got %q", got)
	}
	cfg.Grants = nil
	if got := deps.ShareGrant(now); got != "" {
		t.Fatalf("no grant must not authorize a share, got %q", got)
	}
}
