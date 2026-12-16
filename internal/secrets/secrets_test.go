package secrets

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/skill"
)

func testCfg(t *testing.T, toml string) *config.File {
	t.Helper()
	cfg, err := config.ParseBytes([]byte("version = 1\n"+toml), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func sk(name, runtime string, caps []string, secrets ...string) *skill.Skill {
	return &skill.Skill{Name: name, Enabled: true, Runtime: runtime, Capabilities: caps, Secrets: secrets}
}

func byName(items []Item) map[string]Item {
	out := map[string]Item{}
	for _, it := range items {
		out[it.Name] = it
	}
	return out
}

// Required is the union over enabled skills: a secret is required when any
// declaring skill requires it, needed where any of them runs, with the gate
// the runner applies.
func TestRequiredUnionsEnabledSkills(t *testing.T) {
	// outbound on: the grant gates alone decide; off and approve withhold
	// outbound keys on top (TestOutboundKeysStayOutOfRunSkill).
	cfg := testCfg(t, `
[security]
outbound = "on"
[omp]
provider = "anthropic"
[channels.telegram]
enabled = true
[actions]
source_repo = "acme/diel"
[grants.repo]
capabilities = ["repository_read"]
[grants.models]
capabilities = ["model_credentials"]
targets = ["openrouter"]
`)
	list := []*skill.Skill{
		sk("scanner", "any", []string{"repository_read"}, "GH_TOKEN?", "GITLAB_TOKEN?", "ETHERSCAN_API_KEY?", "POSTHOG_KEY", "OPENROUTER_API_KEY?", "XAI_API_KEY?", "TELEGRAM_BOT_TOKEN"),
		sk("mailer", "actions", nil, "POSTHOG_KEY?", "RESEND_API_KEY?", "GITLAB_TOKEN?"),
		sk("brew", "local", nil, "BREW_TOKEN"),
		{Name: "off", Enabled: false, Runtime: "any", Secrets: []string{"NEVER_KEY"}},
	}
	items := byName(RequiredFor(cfg, list, "acme/inst", time.Now().UTC()))

	if it := items["POSTHOG_KEY"]; it.Optional || !it.Local || !it.Actions || !slices.Equal(it.Skills, []string{"mailer", "scanner"}) || it.Gate != GatePlain {
		t.Fatalf("POSTHOG_KEY = %+v", it)
	}
	if it := items["BREW_TOKEN"]; !it.Local || it.Actions {
		t.Fatalf("a local-only skill's secret is needed only locally: %+v", it)
	}
	if _, ok := items["NEVER_KEY"]; ok {
		t.Fatal("a disabled skill's secret is listed")
	}
	if _, ok := items["GH_TOKEN"]; ok {
		t.Fatal("GH_TOKEN is github.token on Actions and gh auth locally, never a repo secret")
	}
	if it := items["GH_GLOBAL"]; !it.Actions || it.Local || it.Gate != GateRepository || !it.Optional || !slices.Equal(it.Skills, []string{"scanner"}) {
		t.Fatalf("GH_GLOBAL = %+v", it)
	}
	// scanner holds the grant, mailer does not: GITLAB_TOKEN reaches scanner's
	// runs and is withheld from mailer's on Actions.
	if it := items["GITLAB_TOKEN"]; it.Gate != GateRepository || !it.Local || !it.Actions {
		t.Fatalf("GITLAB_TOKEN = %+v", it)
	}
	if it := items["OPENROUTER_API_KEY"]; it.Gate != GateModel || !it.Actions || len(it.Withheld) != 0 {
		t.Fatalf("OPENROUTER_API_KEY with a model grant = %+v", it)
	}
	if it := items["XAI_API_KEY"]; it.Gate != GateModel || it.Local || it.Actions || !slices.Equal(it.Withheld, []string{Actions, Local}) {
		t.Fatalf("XAI_API_KEY without a model grant = %+v", it)
	}
	if it := items["TELEGRAM_BOT_TOKEN"]; it.Kind != KindChannel || it.Optional || len(it.Skills) != 0 {
		t.Fatalf("a channel key comes from the channel, not a skill's secrets: %+v", it)
	}
	if it := items["TELEGRAM_APPROVER_IDS"]; !it.Optional {
		t.Fatalf("TELEGRAM_APPROVER_IDS = %+v", it)
	}
	if _, ok := items["SLACK_WEBHOOK_URL"]; ok {
		t.Fatal("slack is off")
	}
	login := items["ANTHROPIC_OAUTH_TOKEN"]
	if login.Kind != KindLogin || login.Secret != "CLAUDE_CODE_OAUTH_TOKEN" || login.Optional || login.Local || !slices.Contains(login.Alt, "ANTHROPIC_API_KEY") {
		t.Fatalf("login = %+v", login)
	}
	if it := items["DIEL_SOURCE_TOKEN"]; it.Kind != KindEngine || !it.Optional || !slices.Contains(it.Alt, "GH_OPERATOR_TOKEN") || slices.Contains(it.Alt, "GH_GLOBAL") {
		t.Fatalf("source token = %+v", it)
	}
	for _, k := range []string{"DIEL_UPDATE_TOKEN", "DIEL_LANGFUSE_PUBLIC_KEY", "DIEL_LANGFUSE_SECRET_KEY"} {
		if it, ok := items[k]; !ok || !it.Optional || it.Kind != KindEngine {
			t.Fatalf("%s = %+v", k, it)
		}
	}
}

func TestRequiredGitHubTokenWithoutGrantNeedsNoPAT(t *testing.T) {
	cfg := testCfg(t, "[omp]\nprovider = \"openrouter\"\n[telemetry.langfuse]\nenabled = false\n")
	items := byName(RequiredFor(cfg, []*skill.Skill{sk("triage", "any", []string{"repository_read"}, "GH_TOKEN?")}, "acme/inst", time.Now().UTC()))
	if _, ok := items["GH_GLOBAL"]; ok {
		t.Fatal("GH_GLOBAL listed for a skill with no repository grant")
	}
	if it := items["OPENROUTER_API_KEY"]; it.Kind != KindLogin || it.Secret != "OPENROUTER_API_KEY" {
		t.Fatalf("api-key login = %+v", it)
	}
	if _, ok := items["DIEL_LANGFUSE_PUBLIC_KEY"]; ok {
		t.Fatal("langfuse is off")
	}
	if _, ok := items["DIEL_SOURCE_TOKEN"]; ok {
		t.Fatal("no source_repo, no source token")
	}
	// A local-only instance needs no Actions login or engine tokens.
	items = byName(RequiredFor(cfg, []*skill.Skill{sk("brew", "local", nil)}, "", time.Now().UTC()))
	if len(items) != 0 {
		t.Fatalf("local-only instance needs %v", items)
	}
}

func templateWorkflow(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scaffold", "templates", "workflows-diel.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The template maps the logins, channels and engine keys by name, and the
// managed block starts empty: no skill secret is delivered until a skill that
// needs one on Actions is enabled.
func TestParseTemplateWorkflow(t *testing.T) {
	raw := templateWorkflow(t)
	if regexp.MustCompile(`toJSON\(\s*secrets\s*\)`).Match(raw) {
		t.Fatal("the workflow hands the whole secret store to a step; map secrets by name")
	}
	w := ParseWorkflow(raw)
	cases := []struct {
		it   Item
		want bool
	}{
		{Item{Name: "ANTHROPIC_OAUTH_TOKEN", Secret: "CLAUDE_CODE_OAUTH_TOKEN", Kind: KindLogin}, true},
		{Item{Name: "TELEGRAM_BOT_TOKEN", Secret: "TELEGRAM_BOT_TOKEN", Kind: KindChannel}, true},
		{Item{Name: "DIEL_SOURCE_TOKEN", Secret: "DIEL_SOURCE_TOKEN", Kind: KindEngine}, true},
		{Item{Name: "DIEL_LANGFUSE_SECRET_KEY", Secret: "DIEL_LANGFUSE_SECRET_KEY", Kind: KindEngine}, true},
		// The update step reads it into GH_TOKEN.
		{Item{Name: "DIEL_UPDATE_TOKEN", Secret: "DIEL_UPDATE_TOKEN", Kind: KindEngine}, true},
		{Item{Name: "RESEND_API_KEY", Secret: "RESEND_API_KEY", Kind: KindSkill}, false},
		{Item{Name: "GH_GLOBAL", Secret: "GH_GLOBAL", Kind: KindSkill}, false},
		// The update step maps DIEL_SOURCE_TOKEN; the Run skill step never does.
		{Item{Name: "DIEL_SOURCE_TOKEN", Secret: "DIEL_SOURCE_TOKEN", Kind: KindSkill}, false},
	}
	for _, c := range cases {
		if got := w.Delivers(c.it); got != c.want {
			t.Errorf("Delivers(%s/%s) = %v, want %v", c.it.Kind, c.it.Name, got, c.want)
		}
	}
	if got := w.RepoSecrets(Item{Name: "ANTHROPIC_OAUTH_TOKEN", Secret: "CLAUDE_CODE_OAUTH_TOKEN", Kind: KindLogin}); !slices.Equal(got, []string{"CLAUDE_CODE_OAUTH_TOKEN"}) {
		t.Fatalf("login repo secrets = %v", got)
	}
	if got := w.RepoSecrets(Item{Name: "DIEL_SOURCE_TOKEN", Secret: "DIEL_SOURCE_TOKEN", Kind: KindEngine}); !slices.Equal(got, []string{"DIEL_SOURCE_TOKEN", "GH_OPERATOR_TOKEN"}) {
		t.Fatalf("source token repo secrets = %v", got)
	}
	if len(w.Managed) != 0 {
		t.Fatalf("template block is not empty: %v", w.Managed)
	}
}

var blockLine = regexp.MustCompile(`^ *([A-Z][A-Z0-9_]*): \$\{\{ secrets\.([A-Z][A-Z0-9_]*) \}\}$`)

// The managed block maps exactly the named skill secrets, one named line
// each, never the whole store, and rewriting it is idempotent.
func TestSyncWorkflowWritesNamedLinesOnly(t *testing.T) {
	raw := templateWorkflow(t)
	items := []Item{
		{Name: "RESEND_API_KEY", Secret: "RESEND_API_KEY", Kind: KindSkill, Actions: true},
		{Name: "GH_GLOBAL", Secret: "GH_GLOBAL", Kind: KindSkill, Actions: true},
		{Name: "ANTHROPIC_OAUTH_TOKEN", Secret: "ANTHROPIC_OAUTH_TOKEN", Kind: KindSkill, Actions: true},
		{Name: "BREW_TOKEN", Secret: "BREW_TOKEN", Kind: KindSkill, Local: true},
		{Name: "TELEGRAM_BOT_TOKEN", Secret: "TELEGRAM_BOT_TOKEN", Kind: KindChannel, Actions: true},
		{Name: "DIEL_UPDATE_TOKEN", Secret: "DIEL_UPDATE_TOKEN", Kind: KindEngine, Actions: true},
	}
	names := BlockNames(items, ParseWorkflow(raw))
	if !slices.Equal(names, []string{"GH_GLOBAL", "RESEND_API_KEY"}) {
		t.Fatalf("BlockNames = %v (already mapped, local-only, channel and engine keys stay out)", names)
	}
	next, changed, err := SyncWorkflow(raw, names)
	if err != nil || !changed {
		t.Fatalf("sync: changed=%v err=%v", changed, err)
	}
	w := ParseWorkflow(next)
	for _, n := range names {
		if !w.Delivers(Item{Name: n, Secret: n, Kind: KindSkill}) || !w.Managed[n] {
			t.Fatalf("%s not delivered by the managed block", n)
		}
	}
	s := string(next)
	if strings.Contains(s, "toJSON(secrets)") {
		t.Fatal("the workflow hands the whole secret store to a step")
	}
	b, e := strings.Index(s, BlockBegin), strings.Index(s, BlockEnd)
	if b < 0 || e < b || e > strings.Index(s, "        run: |\n          set -euo pipefail\n          BIN=") {
		t.Fatal("managed block is not inside the Run skill env")
	}
	for _, l := range strings.Split(strings.TrimSpace(s[b+len(BlockBegin):e]), "\n") {
		m := blockLine.FindStringSubmatch(l)
		if m == nil || m[2] != blockSecret(m[1]) {
			t.Fatalf("block line %q is not NAME: ${{ secrets.NAME }}", l)
		}
	}
	if _, again, _ := SyncWorkflow(next, names); again {
		t.Fatal("second sync changed the file")
	}
	empty, changed, err := SyncWorkflow(next, nil)
	if err != nil || !changed || string(empty) != string(raw) {
		t.Fatalf("emptying the block does not restore the template (changed=%v err=%v)", changed, err)
	}
}

// A workflow from before the block gets one at the end of the Run skill env.
func TestSyncWorkflowAddsMissingBlock(t *testing.T) {
	raw := strings.Replace(string(templateWorkflow(t)), "          "+BlockBegin+"\n          "+BlockEnd+"\n", "", 1)
	if strings.Contains(raw, BlockBegin) {
		t.Fatal("fixture still has the block")
	}
	next, changed, err := SyncWorkflow([]byte(raw), []string{"ETHERSCAN_API_KEY"})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if !strings.Contains(string(next), "          GITHUB_EVENT_NAME: ${{ github.event_name }}\n") ||
		!strings.Contains(string(next), "          "+BlockBegin+"\n          ETHERSCAN_API_KEY: ${{ secrets.ETHERSCAN_API_KEY }}\n          "+BlockEnd+"\n        run: |") {
		t.Fatalf("block not placed at the end of the env:\n%s", next)
	}
	if _, _, err := SyncWorkflow([]byte("jobs:\n  x:\n    steps:\n      - name: Other\n"), nil); err == nil {
		t.Fatal("a workflow with no Run skill step was accepted")
	}
}

func isolateConfig(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
}

func TestRowsReportWhereEachSecretIs(t *testing.T) {
	isolateConfig(t)
	ws := t.TempDir()
	if err := daemon.MergeEnv(ws, map[string]string{"POSTHOG_KEY": "placeholder-local"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESEND_API_KEY", "placeholder-env")
	t.Setenv("BREW_TOKEN", "")
	items := []Item{
		{Name: "POSTHOG_KEY", Secret: "POSTHOG_KEY", Kind: KindSkill, Skills: []string{"a"}, Local: true, Actions: true},
		{Name: "RESEND_API_KEY", Secret: "RESEND_API_KEY", Kind: KindSkill, Skills: []string{"b"}, Optional: true, Local: true, Actions: true},
		{Name: "BREW_TOKEN", Secret: "BREW_TOKEN", Kind: KindSkill, Skills: []string{"c"}, Local: true},
		{Name: "ANTHROPIC_OAUTH_TOKEN", Secret: "CLAUDE_CODE_OAUTH_TOKEN", Alt: []string{"ANTHROPIC_API_KEY"}, Kind: KindLogin, Actions: true, Note: "anthropic"},
	}
	w := ParseWorkflow(templateWorkflow(t))
	rows := Rows(StatusInput{Items: items, Workspace: ws, Repo: "acme/inst", RepoNames: map[string]bool{"ANTHROPIC_API_KEY": true, "RESEND_API_KEY": true}, Workflow: w})
	got := map[string]Row{}
	for _, r := range rows {
		got[r.Name] = r
	}
	if r := got["POSTHOG_KEY"]; r.LocalState != "set (daemon.env)" || r.RepoState != "missing" || r.WorkflowState != "no" || len(r.Problems) != 2 {
		t.Fatalf("POSTHOG_KEY row = %+v", r)
	}
	if r := got["RESEND_API_KEY"]; r.LocalState != "set (env)" || r.RepoState != "set" {
		t.Fatalf("RESEND_API_KEY row = %+v", r)
	}
	if r := got["BREW_TOKEN"]; r.LocalState != "unset" || r.RepoState != "-" || r.WorkflowState != "-" || len(r.Problems) != 1 {
		t.Fatalf("BREW_TOKEN row = %+v", r)
	}
	if r := got["ANTHROPIC_OAUTH_TOKEN"]; r.LocalState != "-" || r.RepoState != "set (ANTHROPIC_API_KEY)" || r.WorkflowState != "yes" || len(r.Problems) != 0 {
		t.Fatalf("login row = %+v", r)
	}
	if !Failing(rows) {
		t.Fatal("a required secret is missing but status passes")
	}
	for _, r := range rows {
		for _, v := range []string{"placeholder-local", "placeholder-env"} {
			if strings.Contains(r.LocalState+r.RepoState+r.WorkflowState+r.NeededBy+strings.Join(r.Problems, ""), v) {
				t.Fatalf("a value leaked into the status row %+v", r)
			}
		}
	}
	// Repo not checked: nothing fails on it.
	rows = Rows(StatusInput{Items: items[3:], Workspace: ws, Workflow: w})
	if rows[0].RepoState != "?" || Failing(rows) {
		t.Fatalf("unchecked repo row = %+v", rows[0])
	}
}

// fakeBin writes an executable shell script named name into a fresh dir and
// puts that dir first on PATH.
func fakeBin(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// [secrets.pass] maps a name to a pass entry; --pass-prefix covers the rest.
// Only the first line of the entry is the value.
func TestLookupFromPass(t *testing.T) {
	isolateConfig(t)
	dir := fakeBin(t, "pass", `echo "$@" >> "$(dirname "$0")/argv"
case "$2" in
  api/resend) printf 'placeholder-pass-resend\nuser: someone\n' ;;
  inst/ETHERSCAN_API_KEY) printf 'placeholder-pass-etherscan\n' ;;
  inst/BROKEN_KEY) echo "gpg: decryption failed: No secret key" >&2; exit 2 ;;
  *) echo "Error: $2 is not in the password store." >&2; exit 1 ;;
esac
`)
	cfg := testCfg(t, "[secrets.pass]\nRESEND_API_KEY = \"api/resend\"\n")
	ctx := context.Background()
	resend := Item{Name: "RESEND_API_KEY", Secret: "RESEND_API_KEY"}
	v, from, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, resend, []string{FromEnv, FromDaemon, FromPass}, "inst")
	if err != nil || v != "placeholder-pass-resend" || from != "pass api/resend" {
		t.Fatalf("Lookup = %q, %q, %v", v, from, err)
	}
	v, from, _, err = Lookup(ctx, cfg, cfg.WorkspaceDir, Item{Name: "ETHERSCAN_API_KEY", Secret: "ETHERSCAN_API_KEY"}, []string{FromPass}, "inst/")
	if err != nil || v != "placeholder-pass-etherscan" || from != "pass inst/ETHERSCAN_API_KEY" {
		t.Fatalf("prefix Lookup = %q, %q, %v", v, from, err)
	}
	// An entry pass does not have is no value (the next source is tried); a
	// store that cannot decrypt is an error.
	if v, _, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, Item{Name: "MISSING_KEY", Secret: "MISSING_KEY"}, []string{FromPass}, "inst"); err != nil || v != "" {
		t.Fatalf("missing entry = %q, %v", v, err)
	}
	if _, _, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, Item{Name: "BROKEN_KEY", Secret: "BROKEN_KEY"}, []string{FromPass}, "inst"); err == nil || !strings.Contains(err.Error(), "decryption failed") {
		t.Fatalf("broken entry err = %v", err)
	}
	// Without pass in the sources it is never run, and env wins when listed first.
	t.Setenv("RESEND_API_KEY", "placeholder-env-resend")
	if err := os.Remove(filepath.Join(dir, "argv")); err != nil {
		t.Fatal(err)
	}
	if v, from, _, _ := Lookup(ctx, cfg, cfg.WorkspaceDir, resend, []string{FromEnv, FromDaemon}, ""); v != "placeholder-env-resend" || from != "env" {
		t.Fatalf("env Lookup = %q, %q", v, from)
	}
	if _, err := os.Stat(filepath.Join(dir, "argv")); !os.IsNotExist(err) {
		t.Fatal("pass ran without being asked for")
	}
	if PassPath(cfg, Item{Name: "X_KEY", Secret: "X_KEY"}, "") != "" {
		t.Fatal("no mapping and no prefix should mean no pass path")
	}
	if _, err := PassShow(ctx, "../etc/passwd"); err == nil {
		t.Fatal("a path escaping the store was accepted")
	}
}

// Under outbound off no outbound key a skill lists is needed by a run, so
// none is mapped into Run skill; under on they still are.
func TestOutboundKeysStayOutOfRunSkill(t *testing.T) {
	list := []*skill.Skill{
		sk("scanner", "actions", []string{"repository_read"}, "GH_TOKEN?", "SMTP_PASS?", "POSTHOG_KEY?"),
		sk("mailer", "any", nil, "RESEND_API_KEY?"),
	}
	grant := "[grants.repo]\ncapabilities = [\"repository_read\"]\n"
	w := ParseWorkflow(templateWorkflow(t))
	for mode, want := range map[string][]string{
		"off": {"POSTHOG_KEY"},
		"on":  {"GH_GLOBAL", "POSTHOG_KEY", "RESEND_API_KEY", "SMTP_PASS"},
	} {
		items := RequiredFor(testCfg(t, "[security]\noutbound = \""+mode+"\"\n"+grant), list, "acme/inst", time.Now().UTC())
		if names := BlockNames(items, w); !slices.Equal(names, want) {
			t.Fatalf("%s: BlockNames = %v, want %v", mode, names, want)
		}
		if mode == "off" {
			by := byName(items)
			for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "SMTP_PASS"} {
				if it := by[k]; it.Actions || it.Local || !slices.Contains(it.Withheld, Actions) || it.Kind != KindSkill {
					t.Fatalf("off: %s = %+v", k, it)
				}
			}
		}
	}
}

// Under outbound = "approve" no outbound key belongs in the Run skill step:
// the dispatcher's keys become engine keys the template maps only in its
// "Send approved disclosures" step, and other outbound keys a skill lists
// are withheld, since the runner never hands them to a run.
func TestApproveMapsOutboundKeysOnlyForTheDispatcher(t *testing.T) {
	cfg := testCfg(t, `
[security]
outbound = "approve"
[scheduler]
owner = "actions"
[grants.repo]
capabilities = ["repository_read"]
`)
	list := []*skill.Skill{
		sk("scanner", "actions", []string{"repository_read"}, "GH_TOKEN?", "SMTP_PASS?", "POSTHOG_KEY?"),
		sk("mailer", "actions", nil, "RESEND_API_KEY?"),
	}
	items := RequiredFor(cfg, list, "acme/inst", time.Now().UTC())
	by := byName(items)
	for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "RESEND_FROM"} {
		if it := by[k]; it.Kind != KindEngine || !it.Actions || !strings.Contains(it.Note, "outbound dispatcher") {
			t.Fatalf("%s = %+v", k, it)
		}
	}
	if it := by["SMTP_PASS"]; it.Actions || !slices.Contains(it.Withheld, Actions) {
		t.Fatalf("SMTP_PASS = %+v", it)
	}
	w := ParseWorkflow(templateWorkflow(t))
	if names := BlockNames(items, w); !slices.Equal(names, []string{"POSTHOG_KEY"}) {
		t.Fatalf("BlockNames = %v, want only the non-outbound skill secret", names)
	}
	for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "RESEND_FROM"} {
		if !w.Delivers(by[k]) {
			t.Fatalf("%s is not mapped by the workflow", k)
		}
		if _, inRun := w.Steps[RunStep][k]; inRun {
			t.Fatalf("%s is mapped into the Run skill step", k)
		}
		if _, ok := w.Steps[DispatchKey][k]; !ok {
			t.Fatalf("%s is not mapped into the %s step", k, DispatchStep)
		}
	}
}

// The cross-repo token is never read from the operator's GH_GLOBAL (env,
// daemon.env or [secrets.pass]): that token can push to this repo.
func TestLookupCrossRepoIgnoresGHGlobal(t *testing.T) {
	isolateConfig(t)
	fakeBin(t, "pass", `case "$2" in
  api/gh-global) printf 'placeholder-pass-global\n' ;;
  api/cross) printf 'placeholder-pass-cross\n' ;;
  *) echo "Error: $2 is not in the password store." >&2; exit 1 ;;
esac
`)
	ctx := context.Background()
	it := Item{Name: "GH_GLOBAL", Secret: CrossRepoSecret}
	all := []string{FromEnv, FromDaemon, FromPass}

	cfg := testCfg(t, "[secrets.pass]\nGH_GLOBAL = \"api/gh-global\"\n")
	t.Setenv("GH_GLOBAL", "placeholder-env-global")
	if err := daemon.MergeEnv(cfg.WorkspaceDir, map[string]string{"GH_GLOBAL": "placeholder-daemon-global"}); err != nil {
		t.Fatal(err)
	}
	if v, from, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, it, all, ""); err != nil || v != "" {
		t.Fatalf("GH_GLOBAL leaked as %s: %q from %q, %v", CrossRepoSecret, v, from, err)
	}

	cfg = testCfg(t, "[secrets.pass]\nGH_GLOBAL = \"api/gh-global\"\nDIEL_CROSS_REPO_TOKEN = \"api/cross\"\n")
	if v, from, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, it, []string{FromPass}, ""); err != nil || v != "placeholder-pass-cross" || from != "pass api/cross" {
		t.Fatalf("pass Lookup = %q, %q, %v", v, from, err)
	}
	t.Setenv(CrossRepoSecret, "placeholder-env-cross")
	if v, _, _, err := Lookup(ctx, cfg, cfg.WorkspaceDir, it, all, ""); err != nil || v != "placeholder-env-cross" {
		t.Fatalf("env Lookup = %q, %v", v, err)
	}
}
