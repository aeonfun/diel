// Package setup holds the workspace-configuration logic shared by the `aeon
// init` interview (package cli) and the TUI's first-run wizard (package tui).
// Both collect the same answers; this package owns turning those answers into the
// on-disk config (aeon.toml, STRATEGY.md, soul/, gitignored channel secrets) so
// the two front ends can never drift.
package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// Answers is the result of onboarding, whether collected by the CLI interview or
// the TUI wizard. Every field is optional: an empty value leaves the scaffolded
// default in place, so the same Apply step works for a full interview or a couple
// of answers.
type Answers struct {
	Provider           string
	ModelTop           string
	ModelStandard      string
	ModelSmall         string
	ModelScorer        string
	Strategy           string
	SoulIdentity       string
	SoulStyle          string
	TelegramToken      string
	TelegramChat       string
	SlackWebhook       string
	RenewalDate        string
	UsageTarget        int
	Reserve            int
	MaintenanceEnabled bool
	AllowPRs           bool
	EnableEvolve       bool
	RunHeartbeat       bool
	// SourceRepo is the owner/name slug Actions builds aeon from. Empty
	// keeps the co-located default (this repo must then carry the Go source).
	SourceRepo string
	SourceRef  string
}

// Apply writes the answers into the scaffolded workspace: it edits aeon.toml in
// place (section-aware so the layout and comments survive), writes STRATEGY.md
// and optional soul files, stores channel secrets in a 0600 daemon.env outside
// the workspace, and makes sure .gitignore protects the runtime dirs. It reloads
// aeon.toml at the end so a bad answer surfaces as an error, not a corrupt file.
func Apply(dir string, a Answers) error {
	path := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	t := string(raw)
	if a.Provider != "" {
		t = setInSection(t, "[omp]", "provider", quote(a.Provider))
		a = withDefaultModels(path, a)
	}
	if a.ModelTop != "" {
		t = setInSection(t, "[models]", "top", quote(a.ModelTop))
	}
	if a.ModelStandard != "" {
		t = setInSection(t, "[models]", "standard", quote(a.ModelStandard))
	}
	if a.ModelSmall != "" {
		t = setInSection(t, "[models]", "small", quote(a.ModelSmall))
	}
	if a.ModelScorer != "" {
		t = setInSection(t, "[models]", "scorer", quote(a.ModelScorer))
	}
	// The short aeon.toml has no subscription table: the code defaults (target
	// 80, reserve 10, no gate on unknown usage) apply until an answer differs.
	if !hasSection(t, "[subscriptions.primary]") && (a.RenewalDate != "" || (a.UsageTarget > 0 && a.UsageTarget != 80) || (a.Reserve > 0 && a.Reserve != 10)) {
		t = ensureSection(t, "[subscriptions.primary]")
		t = setInSection(t, "[subscriptions.primary]", "allow_unknown_usage", "true")
		t = setInSection(t, "[subscriptions.primary]", "provider", quote("auto"))
	}
	if a.RenewalDate != "" {
		t = setInSection(t, "[subscriptions.primary]", "renewal_date", quote(a.RenewalDate))
	}
	if a.UsageTarget > 0 {
		t = setInSection(t, "[subscriptions.primary]", "usage_target_percent", strconv.Itoa(a.UsageTarget))
	}
	if a.Reserve > 0 {
		t = setInSection(t, "[subscriptions.primary]", "reserve_percent", strconv.Itoa(a.Reserve))
	}
	t = setInSection(t, "[maintenance]", "enabled", boolStr(a.MaintenanceEnabled))
	t = setInSection(t, "[maintenance]", "allow_prs", boolStr(a.AllowPRs))
	if a.TelegramToken != "" {
		t = setInSection(t, "[channels.telegram]", "enabled", "true")
	}
	if a.SlackWebhook != "" {
		t = setInSection(t, "[channels.slack]", "enabled", "true")
	}
	t = setInSection(t, "[skills.evolve]", "enabled", boolStr(a.EnableEvolve))
	if err := os.WriteFile(path, []byte(t), 0o644); err != nil {
		return err
	}

	if a.Strategy != "" {
		if err := os.WriteFile(filepath.Join(dir, "STRATEGY.md"), []byte(a.Strategy), 0o644); err != nil {
			return err
		}
	}
	if a.SoulIdentity != "" {
		if err := writeFileMk(filepath.Join(dir, "soul", "SOUL.md"), "# Soul\n\n"+a.SoulIdentity+"\n"); err != nil {
			return err
		}
	}
	if a.SoulStyle != "" {
		if err := writeFileMk(filepath.Join(dir, "soul", "STYLE.md"), "# Style\n\n"+a.SoulStyle+"\n"); err != nil {
			return err
		}
	}
	if err := writeChannelSecrets(dir, a); err != nil {
		return err
	}
	if err := ensureGitignore(dir); err != nil {
		return err
	}
	if a.SourceRepo != "" {
		if err := SetActionsSource(dir, a.SourceRepo, a.SourceRef); err != nil {
			return err
		}
	}
	if _, err := config.Load(path); err != nil {
		return fmt.Errorf("setup produced an invalid aeon.toml: %w", err)
	}
	return nil
}

// withDefaultModels fills the model tiers neither answered nor already set in
// aeon.toml from config.DefaultModels for the chosen provider, so a new
// workspace starts on pinned ids doctor can check against the omp catalog. A
// provider the table does not cover (or auto) leaves them empty: an empty tier
// takes the run provider's default at run time.
func withDefaultModels(path string, a Answers) Answers {
	d, ok := config.DefaultModels[auth.CanonicalProvider(a.Provider)]
	if !ok {
		return a
	}
	var cur config.Models
	if c, err := config.Load(path); err == nil {
		cur = c.Models
	}
	fill := func(ans *string, have, def string) {
		if *ans == "" && strings.TrimSpace(have) == "" {
			*ans = def
		}
	}
	fill(&a.ModelTop, cur.Top, d.Top)
	fill(&a.ModelStandard, cur.Standard, d.Standard)
	fill(&a.ModelSmall, cur.Small, d.Small)
	fill(&a.ModelScorer, cur.Scorer, d.Scorer)
	return a
}

// SetActionsSource points the generated Actions workflow at a source repo to
// build aeon from (an "owner/name" slug), or clears it (empty repo) so the
// workflow builds from the workspace repo itself. It edits [actions] in
// aeon.toml in place, preserving layout and comments, adding the section on an
// older workspace that predates it, and reloads to reject a corrupt write. The
// repo and ref are validated before anything is written, and a write that does
// not reload cleanly is rolled back to the original bytes, so a failed call
// never leaves a broken aeon.toml behind.
func SetActionsSource(dir, repo, ref string) error {
	if repo != "" && !ValidRepoSlug(repo) {
		return fmt.Errorf("invalid repo %q (want owner/name)", repo)
	}
	if ref != "" && !ValidSourceRef(ref) {
		return fmt.Errorf("invalid ref %q (want a git ref: letters, digits, . _ / -, no leading -, no ..)", ref)
	}
	path := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	t := ActionsSourceText(string(raw), repo, ref)
	if err := os.WriteFile(path, []byte(t), 0o644); err != nil {
		return err
	}
	if _, err := config.Load(path); err != nil {
		if rerr := os.WriteFile(path, raw, 0o644); rerr != nil {
			return fmt.Errorf("source edit produced an invalid aeon.toml (%v) and restoring the original failed: %w", err, rerr)
		}
		return fmt.Errorf("source edit produced an invalid aeon.toml, left unchanged: %w", err)
	}
	if _, err := SyncEnginePin(dir, EnginePin(repo, ref)); err != nil {
		return fmt.Errorf("aeon.toml updated, but not the workflow's engine pin: %w", err)
	}
	return nil
}

// ActionsSourceText is aeon.toml text with [actions] source_repo and
// source_ref set, in place (the section added when missing). It neither
// validates nor writes: SetActionsSource does both.
func ActionsSourceText(text, repo, ref string) string {
	t := ensureSection(text, "[actions]")
	t = setInSection(t, "[actions]", "source_repo", quote(repo))
	return setInSection(t, "[actions]", "source_ref", quote(ref))
}

// UpdateChannelText is aeon.toml text with [update] channel set, in place
// (the section added when missing).
func UpdateChannelText(text, channel string) string {
	t := ensureSection(text, "[update]")
	return setInSection(t, "[update]", "channel", quote(channel))
}

// SetUpdateChannel sets [update] channel in aeon.toml, in place, adding the
// section when it is missing. A write that does not reload cleanly is rolled
// back.
func SetUpdateChannel(dir, channel string) error {
	path := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	t := UpdateChannelText(string(raw), channel)
	if err := os.WriteFile(path, []byte(t), 0o644); err != nil {
		return err
	}
	if _, err := config.Load(path); err != nil {
		if rerr := os.WriteFile(path, raw, 0o644); rerr != nil {
			return fmt.Errorf("channel edit produced an invalid aeon.toml (%v) and restoring the original failed: %w", err, rerr)
		}
		return fmt.Errorf("channel edit produced an invalid aeon.toml, left unchanged: %w", err)
	}
	return nil
}

// SetPassPrefix sets [secrets] pass_prefix in aeon.toml, in place. A file with
// [secrets.pass] but no [secrets] gets the header just above it. A write that
// does not reload cleanly is rolled back.
func SetPassPrefix(dir, prefix string) error {
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if !config.PassPathOK(prefix) {
		return fmt.Errorf("invalid pass folder %q", prefix)
	}
	path := filepath.Join(dir, "aeon.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	t := string(raw)
	if !hasSection(t, "[secrets]") {
		lines := strings.Split(t, "\n")
		at := -1
		for i, ln := range lines {
			if strings.HasPrefix(strings.TrimSpace(ln), "[secrets.") {
				at = i
				break
			}
		}
		if at >= 0 {
			lines = append(lines[:at], append([]string{"[secrets]", ""}, lines[at:]...)...)
			t = strings.Join(lines, "\n")
		} else {
			t = ensureSection(t, "[secrets]")
		}
	}
	t = setInSection(t, "[secrets]", "pass_prefix", quote(prefix))
	if err := os.WriteFile(path, []byte(t), 0o644); err != nil {
		return err
	}
	if _, err := config.Load(path); err != nil {
		if rerr := os.WriteFile(path, raw, 0o644); rerr != nil {
			return fmt.Errorf("pass_prefix edit produced an invalid aeon.toml (%v) and restoring the original failed: %w", err, rerr)
		}
		return fmt.Errorf("pass_prefix edit produced an invalid aeon.toml, left unchanged: %w", err)
	}
	return nil
}

func hasSection(text, section string) bool {
	for _, ln := range strings.Split(text, "\n") {
		if strings.TrimSpace(ln) == section {
			return true
		}
	}
	return false
}

var pinRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// EnginePin is the workflow's engine pin for [actions] source_repo and
// source_ref: "owner/name" (its default branch) or "owner/name@ref",
// scaffold.PinSelf with no source repo, and "" when either is not valid.
func EnginePin(repo, ref string) string {
	repo, ref = strings.TrimSpace(repo), strings.TrimSpace(ref)
	switch {
	case repo == "":
		return scaffold.PinSelf
	case !pinRepoRe.MatchString(repo), ref != "" && !ValidSourceRef(ref):
		return ""
	case ref == "":
		return repo
	}
	return repo + "@" + ref
}

// SyncEnginePin writes pin into the workspace's workflow and reports whether
// the file changed. A workspace with no workflow, or one from before the pin
// (no markers), is left alone.
func SyncEnginePin(dir, pin string) (bool, error) {
	path := scaffold.WorkflowPath(dir)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	next, changed, err := scaffold.SyncPin(raw, pin)
	if err != nil || !changed {
		return false, err
	}
	return true, os.WriteFile(path, next, 0o644)
}

// WorkflowEnginePin reads the engine pin of the workspace's workflow. exists
// is false when there is no workflow, pinned is false when it has no pin
// markers (a workflow from before the pin).
func WorkflowEnginePin(dir string) (pin string, exists, pinned bool) {
	raw, err := os.ReadFile(scaffold.WorkflowPath(dir))
	if err != nil {
		return "", false, false
	}
	pin, pinned = scaffold.WorkflowPin(raw)
	return pin, true, pinned
}

// ValidSourceRef reports whether s is a plausible git ref for the Actions
// source (a branch, tag, or SHA): only [A-Za-z0-9._/-], no leading "-" (it
// would read as a flag to git), and no ".." (never valid in a ref). It is
// deliberately narrower than git's own rules so the value drops safely into
// a quoted toml string and a workflow checkout.
func ValidSourceRef(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, "..") {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// ensureSection returns text with a [section] header appended when it is absent,
// so a later setInSection can populate it. A workspace scaffolded before the
// section existed has no header, and setInSection leaves such a file untouched.
func ensureSection(text, section string) string {
	for _, ln := range strings.Split(text, "\n") {
		if strings.TrimSpace(ln) == section {
			return text
		}
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + "\n" + section + "\n"
}

// RenderStrategy composes STRATEGY.md from the three onboarding prompts. It
// returns "" when all three are blank so Apply leaves the scaffolded file alone.
func RenderStrategy(audience, priority, constraint string) string {
	if audience == "" && priority == "" && constraint == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Strategy\n\n")
	if audience != "" {
		b.WriteString("## Audience\n\n" + audience + "\n\n")
	}
	if priority != "" {
		b.WriteString("## Priority\n\n" + priority + "\n\n")
	}
	if constraint != "" {
		b.WriteString("## Hard constraints\n\n- " + constraint + "\n")
	}
	return b.String()
}

func writeChannelSecrets(dir string, a Answers) error {
	set := map[string]string{}
	if a.TelegramToken != "" {
		set["TELEGRAM_BOT_TOKEN"] = a.TelegramToken
	}
	if a.TelegramChat != "" {
		set["TELEGRAM_CHAT_ID"] = a.TelegramChat
	}
	if a.SlackWebhook != "" {
		set["SLACK_WEBHOOK_URL"] = a.SlackWebhook
	}
	if len(set) == 0 {
		return nil
	}
	// daemon.env lives outside the workspace (daemon.EnvPath), out of reach of
	// a skill's relative reads. It is merged, so keys set before are kept.
	return daemon.MergeEnv(dir, set)
}

// ensureGitignore guarantees the workspace ignores the runtime dirs that hold
// secrets (run state and a legacy daemon.env under .aeon/, omp's isolated home under .omp/) and
// scanner scratch under .scan/, so a
// configured repo never commits them. It adds nothing else: the scaffold's
// .gitignore template owns the rest, and the root ./aeon launcher is
// committed, so ignoring /aeon would drop it from the next `git add -A`.
// On a workspace that already ignores both, it leaves .gitignore untouched.
func ensureGitignore(dir string) error {
	path := filepath.Join(dir, ".gitignore")
	want := []string{".aeon/", ".omp/", ".scan/"}
	existing := ""
	if b, err := os.ReadFile(path); err == nil {
		existing = string(b)
	}
	var add []string
	for _, w := range want {
		if !containsLine(existing, w) {
			add = append(add, w)
		}
	}
	if len(add) == 0 {
		return nil
	}
	out := existing
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	out += strings.Join(add, "\n") + "\n"
	return os.WriteFile(path, []byte(out), 0o644)
}

func containsLine(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

// setInSection sets key = val inside the given [section] header, replacing the
// existing key if present or inserting it right after the header otherwise. It
// is section-aware so ambiguous keys (enabled, default) are set in the intended
// block only.
func setInSection(text, section, key, val string) string {
	lines := strings.Split(text, "\n")
	cur := ""
	headerIdx := -1
	for i, ln := range lines {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "[") && strings.HasSuffix(tr, "]") {
			cur = tr
			if cur == section {
				headerIdx = i
			}
			continue
		}
		if cur == section && keyMatches(tr, key) {
			lines[i] = key + " = " + val
			return strings.Join(lines, "\n")
		}
	}
	if headerIdx < 0 {
		return text // section absent; leave the file untouched
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:headerIdx+1]...)
	out = append(out, key+" = "+val)
	out = append(out, lines[headerIdx+1:]...)
	return strings.Join(out, "\n")
}

func keyMatches(line, key string) bool {
	rest := strings.TrimPrefix(line, key)
	if rest == line {
		return false
	}
	rest = strings.TrimSpace(rest)
	return strings.HasPrefix(rest, "=")
}

func quote(s string) string { return "\"" + s + "\"" }

// ValidRepoSlug reports whether s is a plain "owner/name" GitHub slug: exactly
// one slash, both halves non-empty, and no whitespace (so it drops safely into a
// clone URL and a sed-parsed toml value).
func ValidRepoSlug(s string) bool {
	if strings.ContainsAny(s, " \t\"") {
		return false
	}
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func writeFileMk(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

// PinRepo is the source repo a pin names, "" for PinSelf or no pin.
func PinRepo(pin string) string {
	if pin == scaffold.PinSelf {
		return ""
	}
	repo, _, _ := strings.Cut(pin, "@")
	return repo
}

// PinAdvice explains a workflow engine pin that differs from [actions] in
// aeon.toml (toml, as EnginePin gives it). aeon.toml is what a skill run can
// push, so the difference may be its edit: nothing takes the new source until
// the operator names it themselves, with `aeon source set`.
func PinAdvice(pin, toml string) string {
	accept := "aeon source clear"
	if repo := PinRepo(toml); repo != "" {
		accept = "aeon source set " + repo
		if _, ref, ok := strings.Cut(toml, "@"); ok {
			accept += " --ref " + ref
		}
	}
	if toml == "" {
		accept = "aeon source set <owner/repo> --ref <ref>"
	}
	return fmt.Sprintf("the workflow builds engine %q but [actions] in aeon.toml names %q. A skill run can push aeon.toml, so this may be its edit, and nothing builds aeon.toml's source. If you made the change, run `%s` and push aeon.toml with the workflow; if you did not, put [actions] back to %q", pin, toml, accept, pin)
}
