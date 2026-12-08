package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

func TestSetInSectionIsBlockAware(t *testing.T) {
	txt := "[maintenance]\nenabled = false\n\n[channels.telegram]\nenabled = false\n"
	got := setInSection(txt, "[channels.telegram]", "enabled", "true")
	if !strings.Contains(got, "[channels.telegram]\nenabled = true") {
		t.Fatalf("telegram not set:\n%s", got)
	}
	if !strings.Contains(got, "[maintenance]\nenabled = false") {
		t.Fatalf("maintenance wrongly changed:\n%s", got)
	}
	// Inserting a key that is absent lands right after the header.
	ins := setInSection("[subscriptions.primary]\nprovider = \"auto\"\n", "[subscriptions.primary]", "renewal_date", "\"2026-10-01\"")
	if !strings.Contains(ins, "[subscriptions.primary]\nrenewal_date = \"2026-10-01\"") {
		t.Fatalf("renewal not inserted:\n%s", ins)
	}
}

func TestApplyWritesEverything(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	a := Answers{
		Provider: "anthropic", ModelSmall: "smol-x",
		RenewalDate: "2026-10-01", UsageTarget: 70, Reserve: 15,
		MaintenanceEnabled: true, AllowPRs: true, EnableEvolve: true,
		TelegramToken: "tok", TelegramChat: "chat", SlackWebhook: "hook",
		Strategy: "# Strategy\n\nship\n", SoulIdentity: "curious", SoulStyle: "terse",
	}
	if err := Apply(dir, a); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OMP.Provider != "anthropic" {
		t.Fatalf("omp not set: %+v", cfg.OMP)
	}
	if cfg.Models.Small != "smol-x" {
		t.Fatalf("model not set: %s", cfg.Models.Small)
	}
	// Tiers left blank are pinned to the provider's defaults.
	d := config.DefaultModels["anthropic"]
	if cfg.Models.Top != d.Top || cfg.Models.Standard != d.Standard || cfg.Models.Scorer != d.Scorer {
		t.Fatalf("blank tiers not filled from the defaults: %+v", cfg.Models)
	}
	sub := cfg.PrimarySubscription()
	// The short template has no subscription table: Apply adds one, keeping
	// unknown usage ungated as the old template did.
	if sub.RenewalDate != "2026-10-01" || sub.UsageTargetPercent != 70 || sub.ReservePercent != 15 || !sub.AllowUnknownUsage {
		t.Fatalf("subscription not set: %+v", sub)
	}
	if !cfg.Maintenance.Enabled || !cfg.Maintenance.AllowPRs {
		t.Fatalf("maintenance not set: %+v", cfg.Maintenance)
	}
	if !cfg.Channels.Telegram.Enabled || !cfg.Channels.Slack.Enabled {
		t.Fatal("channels not enabled")
	}
	if !cfg.Skill("evolve").Enabled {
		t.Fatal("evolve not enabled")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "STRATEGY.md")); !strings.Contains(string(b), "ship") {
		t.Fatal("STRATEGY.md not written")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "soul", "SOUL.md")); !strings.Contains(string(b), "curious") {
		t.Fatal("soul not written")
	}
	// Channel secrets land in a 0600 daemon.env outside the workspace, not in
	// aeon.toml and not under .aeon/ where a skill could read them.
	envPath := daemon.EnvPath(dir)
	if !strings.HasPrefix(envPath, home) {
		t.Fatalf("daemon.env %s is not under the user config dir", envPath)
	}
	if _, err := os.Stat(filepath.Join(dir, ".aeon", "daemon.env")); !os.IsNotExist(err) {
		t.Fatalf("daemon.env written inside the workspace: %v", err)
	}
	fi, err := os.Stat(envPath)
	if err != nil {
		t.Fatalf("daemon.env missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.env perm = %o, want 600", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(envPath); !strings.Contains(string(b), "TELEGRAM_BOT_TOKEN='tok'") {
		t.Fatal("token not in daemon.env")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "aeon.toml")); strings.Contains(string(b), "tok") {
		t.Fatal("secret must not be written into aeon.toml")
	}
	// .gitignore protects the secrets dir.
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); !containsLine(string(b), ".aeon/") {
		t.Fatal(".gitignore must ignore .aeon/")
	}
}

// TestApplyLeavesTiersForAuto: auto (or a provider without defaults) keeps
// [models] empty, so each run takes the default of the provider it lands on;
// an already-set tier is never overwritten.
func TestApplyLeavesTiersForAuto(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dir, Answers{Provider: "auto"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models != (config.Models{}) {
		t.Fatalf("auto should leave tiers empty: %+v", cfg.Models)
	}
	if err := Apply(dir, Answers{Provider: "openai-codex", ModelTop: "openai-codex/gpt-6.1-sol"}); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dir, Answers{Provider: "claude"}); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models.Top != "openai-codex/gpt-6.1-sol" || cfg.Models.Small != config.DefaultModel("openai-codex", "small") {
		t.Fatalf("a set tier must survive a later provider change: %+v", cfg.Models)
	}
}

func TestSetActionsSourceRoundTrips(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := SetActionsSource(dir, "aeonfun/aeon-next", "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Actions.SourceRepo != "aeonfun/aeon-next" || f.Actions.SourceRef != "v1.2.3" {
		t.Fatalf("source not set: %+v", f.Actions)
	}
	// Clearing reverts to the co-located default (empty repo).
	if err := SetActionsSource(dir, "", ""); err != nil {
		t.Fatal(err)
	}
	f, err = config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Actions.SourceRepo != "" || f.Actions.SourceRef != "" {
		t.Fatalf("source not cleared: %+v", f.Actions)
	}
}

func TestSetActionsSourceAddsSectionWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	// A workspace predating the [actions] section: setInSection alone would leave
	// it untouched, so ensureSection must append the header first.
	if err := os.WriteFile(path, []byte("version = 1\n\n[omp]\nprovider = \"auto\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetActionsSource(dir, "owner/repo", ""); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Actions.SourceRepo != "owner/repo" {
		t.Fatalf("source not written into appended section: %+v", f.Actions)
	}
}

func TestApplySetsActionsSource(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dir, Answers{SourceRepo: "owner/aeon"}); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Actions.SourceRepo != "owner/aeon" {
		t.Fatalf("source not applied: %+v", f.Actions)
	}
}

func TestSetActionsSourceRejectsBadSlug(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := SetActionsSource(dir, "not a slug", ""); err == nil {
		t.Fatal("expected invalid slug to fail")
	}
}

func TestValidSourceRef(t *testing.T) {
	for _, ok := range []string{"main", "v1.2.3", "release/2026-09", "feat_x", "abc1234"} {
		if !ValidSourceRef(ok) {
			t.Errorf("ValidSourceRef(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "-main", "--upload-pack=x", "a..b", "has space", `q"uote`, "x;rm", "a\nb", "v1~1", "ref^"} {
		if ValidSourceRef(bad) {
			t.Errorf("ValidSourceRef(%q) = true, want false", bad)
		}
	}
}

// TestSetActionsSourceRejectsBadRefBeforeWriting: an invalid ref is refused
// before aeon.toml is touched, so the file is byte-for-byte unchanged.
func TestSetActionsSourceRejectsBadRefBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "aeon.toml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetActionsSource(dir, "owner/repo", "-bad..ref"); err == nil || !strings.Contains(err.Error(), "invalid ref") {
		t.Fatalf("expected invalid ref error, got %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("aeon.toml changed despite the rejected ref")
	}
}

// TestSetActionsSourceRestoresOnInvalidResult: when the edited file does not
// reload (here the original was already unparseable), the original bytes are
// written back instead of leaving the half-edited file behind.
func TestSetActionsSourceRestoresOnInvalidResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aeon.toml")
	orig := "this is = = not toml [[[\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	err := SetActionsSource(dir, "owner/repo", "main")
	if err == nil || !strings.Contains(err.Error(), "invalid aeon.toml") {
		t.Fatalf("expected an invalid-result error, got %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != orig {
		t.Fatalf("aeon.toml not restored:\n%s", got)
	}
}

func TestRenderStrategyBlankIsEmpty(t *testing.T) {
	if s := RenderStrategy("", "", ""); s != "" {
		t.Fatalf("blank strategy should be empty, got %q", s)
	}
	s := RenderStrategy("devs", "ship", "no dashes")
	for _, want := range []string{"## Audience", "devs", "## Priority", "ship", "no dashes"} {
		if !strings.Contains(s, want) {
			t.Fatalf("strategy missing %q:\n%s", want, s)
		}
	}
}

func TestEnginePin(t *testing.T) {
	for _, c := range []struct{ repo, ref, want string }{
		{"", "", scaffold.PinSelf},
		{"", "v1.2.3", scaffold.PinSelf},
		{"acme/engine", "", "acme/engine"},
		{" acme/engine ", "v1.2.3", "acme/engine@v1.2.3"},
		{"acme/engine", "0123456789abcdef0123456789abcdef01234567", "acme/engine@0123456789abcdef0123456789abcdef01234567"},
		{"acme/en$gine", "", ""},
		{"acme/engine", "--upload-pack=x", ""},
		{"acme/engine", "a..b", ""},
		{"acme", "", ""},
	} {
		if got := EnginePin(c.repo, c.ref); got != c.want {
			t.Errorf("EnginePin(%q, %q) = %q, want %q", c.repo, c.ref, got, c.want)
		}
	}
}

// Every [actions] edit the operator makes goes through SetActionsSource, so it
// moves the workflow's engine pin with it.
func TestSetActionsSourceMovesTheWorkflowPin(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if pin, exists, pinned := WorkflowEnginePin(dir); !exists || !pinned || pin != "" {
		t.Fatalf("fresh workflow pin = %q (exists %v, pinned %v)", pin, exists, pinned)
	}
	if err := SetActionsSource(dir, "acme/engine", "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if pin, _, _ := WorkflowEnginePin(dir); pin != "acme/engine@v1.2.3" {
		t.Fatalf("pin after source set = %q", pin)
	}
	if err := SetActionsSource(dir, "", ""); err != nil {
		t.Fatal(err)
	}
	if pin, _, _ := WorkflowEnginePin(dir); pin != scaffold.PinSelf {
		t.Fatalf("pin after source clear = %q", pin)
	}
	// A workflow from before the pin is left alone.
	wf := scaffold.WorkflowPath(dir)
	if err := os.WriteFile(wf, []byte("jobs:\n  run:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetActionsSource(dir, "acme/engine", ""); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(wf); string(raw) != "jobs:\n  run:\n" {
		t.Fatalf("an unpinned workflow was rewritten:\n%s", raw)
	}
}

// SetPassPrefix writes [secrets] pass_prefix in place: a new section at the
// end, or just above an existing [secrets.pass], and a second call replaces
// the value.
func TestSetPassPrefix(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"no secrets section", ""},
		{"secrets.pass only", "\n[secrets.pass]\nGH_GLOBAL = \"api/gh\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "aeon.toml"), []byte("version = 1\n"+tc.extra), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := SetPassPrefix(dir, "aeon/one"); err != nil {
				t.Fatal(err)
			}
			if err := SetPassPrefix(dir, "/aeon/two/"); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Secrets.PassPrefix != "aeon/two" {
				t.Fatalf("pass_prefix = %q", cfg.Secrets.PassPrefix)
			}
			if tc.extra != "" && cfg.Secrets.Pass["GH_GLOBAL"] != "api/gh" {
				t.Fatalf("[secrets.pass] lost: %v", cfg.Secrets.Pass)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "aeon.toml"))
			if strings.Count(string(raw), "pass_prefix") != 1 {
				t.Fatalf("aeon.toml:\n%s", raw)
			}
		})
	}
	if err := SetPassPrefix(t.TempDir(), "../x"); err == nil {
		t.Fatal("a bad folder was accepted")
	}
}

// The default answers (Enter everywhere) must not grow the short aeon.toml
// with a subscription table that only repeats the code defaults.
func TestApplyDefaultsKeepConfigShort(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dir, Answers{Provider: "auto", UsageTarget: 80, Reserve: 10, MaintenanceEnabled: true}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "[subscriptions.") {
		t.Fatalf("default answers added a subscription table:\n%s", b)
	}
}
