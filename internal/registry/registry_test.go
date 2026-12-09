package registry

import (
	"errors"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestBuildTwoAxes exercises every resource kind and both axes: health derives
// from real signals (a scored run, a circuit breaker, a credential, a command on
// PATH, a resolved model) and rating comes only from run scores.
func TestBuildTwoAxes(t *testing.T) {
	cfg := &config.File{}
	cfg.OMP.Provider = "anthropic"
	cfg.Cascade.Order = []string{"anthropic", "openrouter", "auto"}
	cfg.Models.Top = "anthropic/claude-opus-5"
	cfg.Scheduler.CircuitFails = 3
	cfg.Tools.Servers = []config.ToolServer{
		{Name: "github", Transport: "stdio", Command: "github-mcp"},
		{Name: "missing", Transport: "stdio", Command: "nope-mcp"},
	}

	sc := 4
	recs := []*ledger.Record{
		{ID: "r1", Skill: "digest", Status: ledger.StatusCompleted, SkillSuccess: ledger.Bool(true), Score: &sc},
	}
	cron := map[string]ledger.CronEntry{"broken": {ConsecutiveFails: 5}}
	skills := []SkillRef{
		{Name: "digest", Detail: "own-memory standard"},
		{Name: "fresh", Detail: "own-memory small"},
		{Name: "broken", Detail: "skills standard"},
	}
	lookPath := func(cmd string) (string, error) {
		if cmd == "github-mcp" {
			return "/usr/bin/github-mcp", nil
		}
		return "", errors.New("not found")
	}
	hasCred := func(p string) bool { return p == "anthropic" }

	rs := Build(Inputs{
		Cfg: cfg, Skills: skills, Records: recs, Cron: cron,
		Packs:    []PackRef{{Name: "research", Version: "1.0.0", Commit: "abcdef1234567890"}},
		LookPath: lookPath, HasCred: hasCred,
	})

	get := func(kind, name string) *Resource {
		for i := range rs {
			if rs[i].Kind == kind && rs[i].Name == name {
				return &rs[i]
			}
		}
		return nil
	}

	// Skill with a scored completed run: available, rating from the score.
	if r := get("skill", "digest"); r == nil || r.Health != Available || r.Rating == nil || *r.Rating != 4 {
		t.Fatalf("digest = %+v", r)
	}
	// Enabled but never run: verification-pending, no rating basis.
	if r := get("skill", "fresh"); r == nil || r.Health != VerificationPending || r.Rating != nil {
		t.Fatalf("fresh = %+v", r)
	}
	// Circuit breaker open: unavailable.
	if r := get("skill", "broken"); r == nil || r.Health != Unavailable {
		t.Fatalf("broken = %+v", r)
	}
	// Provider credential present vs absent.
	if r := get("provider", "anthropic"); r == nil || r.Health != Available {
		t.Fatalf("anthropic = %+v", r)
	}
	if r := get("provider", "openrouter"); r == nil || r.Health != ApprovalPending {
		t.Fatalf("openrouter = %+v", r)
	}
	// "auto" is not a concrete provider and must be filtered out.
	if r := get("provider", "auto"); r != nil {
		t.Fatalf("auto should not be listed, got %+v", r)
	}
	// Model tiers: configured, or the provider's default when unset (the
	// model a run actually gets).
	if r := get("model", "top"); r == nil || r.Health != Available || r.Detail != "anthropic/claude-opus-5" {
		t.Fatalf("top model = %+v", r)
	}
	if r := get("model", "standard"); r == nil || r.Health != Available || r.Detail != config.DefaultModel("anthropic", "standard")+" (anthropic default)" {
		t.Fatalf("standard model = %+v", r)
	}
	// Provider auto has no default table: an unset tier stays unresolved.
	cfg.OMP.Provider = "auto"
	for _, r := range Build(Inputs{Cfg: cfg}) {
		if r.Kind == "model" && r.Name == "standard" && r.Health != VerificationPending {
			t.Fatalf("auto standard model = %+v", r)
		}
	}
	// Tools: on-PATH vs missing command (a real LookPath check).
	if r := get("tool", "github"); r == nil || r.Health != Available {
		t.Fatalf("github tool = %+v", r)
	}
	if r := get("tool", "missing"); r == nil || r.Health != Unavailable {
		t.Fatalf("missing tool = %+v", r)
	}
	// Packs stay verification-pending until a lifecycle test proves them.
	if r := get("pack", "research"); r == nil || r.Health != VerificationPending {
		t.Fatalf("research pack = %+v", r)
	}
}

// TestVerifiedPackIsAvailable: a pack that passed the lifecycle contract is
// promoted to available; an unverified one stays verification-pending.
func TestVerifiedPackIsAvailable(t *testing.T) {
	rs := Build(Inputs{
		Packs: []PackRef{
			{Name: "proven", Version: "1.0.0", Verified: true},
			{Name: "unproven", Version: "1.0.0"},
		},
	})
	byName := map[string]Health{}
	for _, r := range rs {
		if r.Kind == "pack" {
			byName[r.Name] = r.Health
		}
	}
	if byName["proven"] != Available {
		t.Fatalf("verified pack health = %q, want available", byName["proven"])
	}
	if byName["unproven"] != VerificationPending {
		t.Fatalf("unverified pack health = %q, want verification-pending", byName["unproven"])
	}
}

// TestTableRenders sanity-checks the CLI renderer: a header plus one row per
// resource, ratings shown as "-" when absent.
func TestTableRenders(t *testing.T) {
	rating := 3.5
	rs := []Resource{
		{Kind: "skill", Name: "digest", Health: Available, Rating: &rating, Detail: "own-memory"},
		{Kind: "model", Name: "top", Health: VerificationPending},
	}
	out := Table(rs)
	if !strings.Contains(out, "KIND") || !strings.Contains(out, "HEALTH") {
		t.Fatalf("missing header:\n%s", out)
	}
	if !strings.Contains(out, "digest") || !strings.Contains(out, "3.5") {
		t.Fatalf("missing rated row:\n%s", out)
	}
	if !strings.Contains(out, "verification-pending") {
		t.Fatalf("missing unproven row:\n%s", out)
	}
}

// An alias provider ("claude") resolves unset tiers to its canonical
// provider's defaults, as a run does, and is listed under the canonical id.
func TestAliasProviderResolvesTierDefaults(t *testing.T) {
	cfg := &config.File{}
	cfg.OMP.Provider = "claude"
	rs := Build(Inputs{Cfg: cfg, HasCred: func(p string) bool { return p == "anthropic" }})
	for _, r := range rs {
		if r.Kind == "model" && r.Name == "standard" && (r.Health != Available || !strings.Contains(r.Detail, "anthropic default")) {
			t.Fatalf("standard tier = %+v", r)
		}
		if r.Kind == "provider" && (r.Name != "anthropic" || r.Health != Available) {
			t.Fatalf("provider = %+v", r)
		}
	}
	// The same tier on a provider with no login cannot run.
	for _, r := range Build(Inputs{Cfg: cfg, HasCred: func(string) bool { return false }}) {
		if r.Kind == "model" && r.Name == "standard" && (r.Health != ApprovalPending || !strings.Contains(r.Detail, "no anthropic login")) {
			t.Fatalf("standard tier without a login = %+v", r)
		}
	}
}
