package skill

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/capability"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/postrun"
	"github.com/pelletier/go-toml/v2"
)

type Manifest struct {
	Name            string   `toml:"name"`
	Entrypoint      string   `toml:"entrypoint"`
	Runtime         string   `toml:"runtime"`
	Role            string   `toml:"role"`
	Risk            string   `toml:"risk"`
	Model           string   `toml:"model"`
	WriteScope      string   `toml:"write_scope"`
	FeedbackMode    string   `toml:"feedback_mode"`
	ReviewMode      string   `toml:"review_mode"`
	Approval        string   `toml:"approval"`
	MergeMethod     string   `toml:"merge_method"`
	ChooseDimension string   `toml:"choose_dimension"`
	OnMissedRun     string   `toml:"on_missed_run"`
	On              []string `toml:"on"`
	When            string   `toml:"when"`
	Variants        int      `toml:"variants"`
	Capabilities    []string `toml:"capabilities"`
	Tools           []string `toml:"tools"`
	// RequiredToolWork maps declared tools to the minimum work that must appear
	// in the completed omp trace. The runner fails the run, and publishes none of
	// its state, when the trace falls short, so a skill cannot narrate around a
	// load-bearing tool.
	//
	// The unit depends on the tool. A tool that takes a batch - omp's `task`,
	// whose one call starts every sub-agent in its `tasks` array - is measured by
	// its largest successful batch, so separate calls do not add up. Any other
	// tool is measured by its number of successful calls. A call that errored or
	// that omp backgrounded counts for nothing. See internal/runner/required_tools.go.
	RequiredToolWork map[string]int `toml:"required_tool_work"`
	// ViolationKeep lists workspace-relative paths that survive the revert of a
	// run that missed its RequiredToolWork. It exists for state that cannot
	// overstate what the run did, such as a ledger of skipped targets, so the
	// next run learns what was skipped. Everything else the run wrote is
	// reverted. A run that wrote one of these paths and failed only the
	// requirement is recorded as a policy skip ("skill skip:"): it exits 0,
	// commits the kept paths, and does not count toward the circuit breaker.
	ViolationKeep []string `toml:"violation_keep"`
	// RefusalKeep lists workspace-relative paths a run the provider refused
	// (a usage-policy refusal, such as Anthropic's cyber classifier) still
	// commits with its record, even when it fails closed: state that records
	// the attempt itself, such as which input the run was on, so the next run
	// can stop retrying an input that is refused every time. Everything else
	// the refused run wrote is handled as before.
	RefusalKeep []string `toml:"refusal_keep"`
	// SkipIfUnchanged lists workspace-relative files or directories that are
	// the skill's whole input. A scheduled run is skipped (a policy skip, "skill
	// skip:") when none of them changed since the skill's last successful run,
	// up to IdleMaxAge. The engine's own log entries and the skill's own
	// "### <name>" log sections never count as a change. See
	// internal/runner/idle.go.
	SkipIfUnchanged []string `toml:"skip_if_unchanged"`
	// Toolchain lists external CLI tools (foundry, slither, semgrep, echidna,
	// medusa, trufflehog, osv-scanner) the runner stages onto the omp child's
	// PATH before the run, best-effort. It is intrinsic to the skill, so it is
	// declared here in the manifest, not overridable per instance.
	Toolchain []string `toml:"toolchain"`
	// ExternalScratch asks the runner to provision a fresh directory outside the
	// workspace and expose it as AEON_SCAN_DIR for the duration of the run.
	// The runner removes the directory when the run ends.
	ExternalScratch bool `toml:"external_scratch"`
	// PostRunChecks are host-side state contracts evaluated after omp exits and
	// scope enforcement settles, but before Aeon Next accepts the result.
	PostRunChecks  []string `toml:"post_run_checks"`
	Requires       []string `toml:"requires"`
	Secrets        []string `toml:"secrets"`
	MinScore       int      `toml:"min_score"`
	TimeoutMinutes int      `toml:"timeout_minutes"`
	AllowDowngrade *bool    `toml:"allow_downgrade"`

	// ModelHints maps an omp provider id to the model ("provider/model") the
	// skill runs on there in place of that provider's default for its tier.
	// It is for a skill that the default cannot run, such as security work that
	// the default openai-codex models refuse. See Skill.HintedModel.
	ModelHints map[string]string `toml:"model_hints"`

	// CyberAccessProgram, when set, is the codex cyber access program every
	// openai-codex request of the skill's runs asks for: standard,
	// daybreak_blue or daybreak_red (OpenAI Daybreak, which the account must
	// hold). It is a request field, not a model: the skill keeps its codex
	// model. Unset leaves the request to omp, which adds daybreak_blue only
	// when its model cache lists it for the account and model. See
	// omp.WriteAccessProgramExtension.
	CyberAccessProgram string `toml:"cyber_access_program"`
}

type Skill struct {
	Name             string
	Dir              string
	Manifest         Manifest
	Body             string
	WriteScope       string
	Model            string
	ModelHints       map[string]string
	Tools            []string
	RequiredToolWork map[string]int
	ViolationKeep    []string
	RefusalKeep      []string
	SkipIfUnchanged  []string
	Schedule         string
	Enabled          bool
	Runtime          string
	Role             string
	Risk             string
	OnMissed         string
	Capabilities     []string
	Requires         []string
	Secrets          []string
	MinScore         int
	TimeoutMinutes   int
	FeedbackMode     string
	ReviewMode       string
	Approval         string
	MergeMethod      string
	ChooseDimension  string
	On               []string
	When             string
	Variants         int
	AllowDowngrade   bool

	// CyberAccessProgram is Manifest.CyberAccessProgram.
	CyberAccessProgram string
}

// HintedModel is the model the skill runs on provider when the engine picked
// sel for it there: its model_hints entry for provider while the skill asks
// for a tier, else sel. The hint beats a [models] tier pin (init writes the
// provider defaults there); a skill model the operator pinned to an id
// ([skills.x] model = "provider/model") is kept.
func (s *Skill) HintedModel(provider, sel string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	hint := s.ModelHints[p]
	if hint == "" || sel == "" || config.DefaultModel(p, s.Model) == "" {
		return sel
	}
	return hint
}

func ValidName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0 && i < len(name)-1:
		default:
			return false
		}
	}
	return true
}

// reservedNames are the memory/ entries the engine itself owns. scope.Allowed
// grants every skill memory/<skill>, so a skill with one of these names would
// be handed the run ledger (events), the delivery outbox, every skill's state
// (skills), the proposal queue, the outbound approvals, or another piece of
// engine state, and could forge or erase it. The file stems are reserved too, as pack's
// engineOwnedStems are, so no skill dir sits beside the engine's counters.
// monolith, skill-health and verify are absent on purpose: each is a builtin
// skill that owns the memory dir of its name.
var reservedNames = map[string]bool{
	"events": true, "logs": true, "outbox": true, "threads": true,
	"proposals": true, "intentions": true, "computer-use": true,
	"candidates": true, "topics": true, "skills": true, "dedupe": true,
	"me": true, "cron-state": true, "grant-usage": true, "next-wake": true,
	"provider-pause": true, "provider-alerts": true, "outbound": true,
	"evidence": true, "campaigns": true,
}

// Reserved reports whether name is an engine-owned memory/ entry no skill may
// be named (see reservedNames).
func Reserved(name string) bool { return reservedNames[name] }

func Load(workspace, name string, inst config.SkillConfig) (*Skill, error) {
	dir := filepath.Join(workspace, "skills", name)
	manPath := filepath.Join(dir, "skill.toml")
	raw, err := os.ReadFile(manPath)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("no skill %s: skills/%s/skill.toml not found (list skills: aeon skills)", name, name)
	}
	if err != nil {
		return nil, fmt.Errorf("skill %s: %w", name, err)
	}
	var man Manifest
	if err := toml.Unmarshal(raw, &man); err != nil {
		return nil, fmt.Errorf("skill %s skill.toml: %w", name, err)
	}
	if err := man.validate(name); err != nil {
		return nil, err
	}
	man.Entrypoint = man.entryPath()
	body, err := os.ReadFile(filepath.Join(dir, man.Entrypoint))
	if err != nil {
		return nil, fmt.Errorf("skill %s entrypoint: %w", name, err)
	}
	s := &Skill{
		Name:             name,
		Dir:              dir,
		Manifest:         man,
		Body:             string(body),
		WriteScope:       first(inst.WriteScope, man.WriteScope, "own-memory"),
		Model:            first(inst.Model, man.Model, "standard"),
		ModelHints:       man.ModelHints,
		Tools:            man.Tools,
		RequiredToolWork: man.RequiredToolWork,
		ViolationKeep:    man.ViolationKeep,
		RefusalKeep:      man.RefusalKeep,
		SkipIfUnchanged:  man.SkipIfUnchanged,
		Schedule:         inst.Schedule,
		Enabled:          inst.Enabled,
		Runtime:          first(inst.Runtime, man.Runtime, "any"),
		Role:             first(inst.Role, man.Role, "worker"),
		Risk:             StricterRisk(first(inst.Risk, "low"), first(man.Risk, "low")),
		OnMissed:         first(inst.OnMissedRun, man.OnMissedRun, "catch_up"),
		Capabilities:     man.Capabilities,
		Requires:         inst.Requires,
		Secrets:          man.Secrets,
		MinScore:         inst.MinScore,
		TimeoutMinutes:   man.TimeoutMinutes,
		FeedbackMode:     first(man.FeedbackMode, "none"),
		// Blind by default (§10): the scorer judges the artifact without the
		// producer's tool trace unless a skill explicitly opts into informed.
		// Computer-use skills flip that default to informed (see defaultReviewMode).
		ReviewMode:      first(inst.Review.Mode, man.ReviewMode, defaultReviewMode(man.Capabilities)),
		Approval:        first(inst.Approval, man.Approval),
		MergeMethod:     first(inst.MergeMethod, man.MergeMethod),
		ChooseDimension: first(man.ChooseDimension, "approach"),
		On:              man.On,
		When:            first(inst.When, man.When),
		Variants:        man.Variants,
		// Default is no automatic downgrade (spec section 7): a skill keeps its
		// requested tier unless it opts in with allow_downgrade = true.
		AllowDowngrade:     false,
		CyberAccessProgram: man.CyberAccessProgram,
	}
	if len(inst.On) > 0 {
		s.On = inst.On
	}
	if inst.AllowDowngrade != nil {
		s.AllowDowngrade = *inst.AllowDowngrade
	} else if man.AllowDowngrade != nil {
		s.AllowDowngrade = *man.AllowDowngrade
	}
	if len(s.Requires) == 0 {
		s.Requires = man.Requires
	}
	if s.MinScore == 0 {
		s.MinScore = man.MinScore
	}
	if s.TimeoutMinutes < 0 {
		s.TimeoutMinutes = 0
	}
	return s, nil
}

// validate runs the structural checks Load enforces on a manifest independent of
// disk: name present, matching its directory, and valid; and only known
// capabilities. It does not read the entrypoint - callers resolve that against
// their own file source (disk for Load, the proposal set for CheckProposal).
func (m *Manifest) validate(name string) error {
	if m.Name == "" {
		return fmt.Errorf("skill %s: skill.toml is missing the required 'name' field", name)
	}
	if m.Name != name {
		return fmt.Errorf("skill %s: skill.toml name %q does not match its directory", name, m.Name)
	}
	if !ValidName(m.Name) {
		return fmt.Errorf("skill %s: skill.toml name %q is not a valid skill name", name, m.Name)
	}
	if Reserved(m.Name) {
		return fmt.Errorf("skill %s: name %q is reserved for engine state under memory/", name, m.Name)
	}
	for _, check := range m.PostRunChecks {
		if !postrun.Valid(check) {
			return fmt.Errorf("skill %s: %q is not a known post-run check", name, check)
		}
	}
	for p, sel := range m.ModelHints {
		if p == "" || p != strings.ToLower(p) || !strings.HasPrefix(sel, p+"/") || len(sel) == len(p)+1 {
			return fmt.Errorf("skill %s: model_hints %s = %q must name a model of that provider (%s/<model>)", name, p, sel, p)
		}
	}
	if !omp.ValidCyberAccessProgram(m.CyberAccessProgram) {
		return fmt.Errorf("skill %s: skill.toml cyber_access_program %q is not valid (%s)", name, m.CyberAccessProgram, strings.Join(omp.CyberAccessPrograms, "|"))
	}
	for _, c := range m.Capabilities {
		if !capability.Valid(c) {
			return fmt.Errorf("skill %s: %q is not a known capability", name, c)
		}
		if capability.GrantOnly(c) {
			return fmt.Errorf("skill %s: %q is a grant capability; list the credentials in secrets and grant them in aeon.toml", name, c)
		}
	}
	if computeruse.Wants(m.Capabilities) {
		if bad := capability.CodeExecTools(m.Tools); len(bad) > 0 {
			return fmt.Errorf("skill %s: a computer_use skill may not declare tools that run code (%s): a computer-use run is not sandboxed, so a shell there could bypass every browser gate", name, strings.Join(bad, ", "))
		}
	}
	declared := make(map[string]bool, len(m.Tools))
	for _, tool := range m.Tools {
		declared[tool] = true
	}
	for tool, count := range m.RequiredToolWork {
		if tool == "" || !declared[tool] {
			return fmt.Errorf("skill %s: required tool %q is not listed in tools", name, tool)
		}
		if count < 1 {
			return fmt.Errorf("skill %s: required tool %q count must be positive", name, tool)
		}
	}
	for _, p := range m.ViolationKeep {
		if clean := path.Clean(p); p == "" || clean != p || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("skill %s: violation_keep path %q must be a clean workspace-relative path", name, p)
		}
	}
	for _, p := range m.RefusalKeep {
		if clean := path.Clean(p); p == "" || clean != p || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("skill %s: refusal_keep path %q must be a clean workspace-relative path", name, p)
		}
	}
	for _, p := range m.SkipIfUnchanged {
		if clean := path.Clean(p); p == "" || clean != p || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("skill %s: skip_if_unchanged path %q must be a clean workspace-relative path", name, p)
		}
	}
	// The gates compare these by exact string (risk == "critical", a mutating
	// write_scope, approval == "per_action", ...), so an unchecked value like
	// risk = "Critical" or write_scope = "Skills" would silently bypass them.
	// Hold the manifest to the same closed sets aeon.toml uses.
	for _, f := range []struct{ key, val string }{
		{"write_scope", m.WriteScope},
		{"role", m.Role},
		{"risk", m.Risk},
		{"runtime", m.Runtime},
		{"on_missed_run", m.OnMissedRun},
		{"review_mode", m.ReviewMode},
		{"approval", m.Approval},
		{"merge_method", m.MergeMethod},
	} {
		if !config.SkillFieldValid(f.key, f.val) {
			return fmt.Errorf("skill %s: skill.toml %s %q is not valid", name, f.key, f.val)
		}
	}
	if !feedbackModes[m.FeedbackMode] {
		return fmt.Errorf("skill %s: skill.toml feedback_mode %q is not valid (none|choose-best|autoresearch)", name, m.FeedbackMode)
	}
	return nil
}

// feedbackModes are the feedback_mode values the runner acts on; anything else
// would silently run as "none".
var feedbackModes = map[string]bool{"": true, "none": true, "choose-best": true, "autoresearch": true}

// entryPath is the manifest entrypoint, defaulting to SKILL.md. It is always a
// path relative to the skill's own directory (see Load, which joins it onto dir).
func (m *Manifest) entryPath() string {
	if m.Entrypoint == "" {
		return "SKILL.md"
	}
	return m.Entrypoint
}

// CheckProposal verifies that a proposed skill.toml resolves to a runnable skill
// before it is opened as a PR: it must parse, pass the same structural checks
// Load enforces, and its entrypoint must resolve to a real file. A manifest that
// only parses can still name an entrypoint that does not exist -
// e.g. entrypoint = "<name>/SKILL.md" inside skills/<name>/, which Load joins to
// skills/<name>/<name>/SKILL.md - and then fail at run time, after review. dirName
// is the skill's directory name (skills/<dirName>/); entryExists reports whether a
// path relative to that directory is present, so a proposal can be checked before
// its files are written to disk.
func CheckProposal(raw []byte, dirName string, entryExists func(relToDir string) bool) error {
	var man Manifest
	if err := toml.Unmarshal(raw, &man); err != nil {
		return err
	}
	if err := man.validate(dirName); err != nil {
		return err
	}
	if entry := man.entryPath(); !entryExists(entry) {
		return fmt.Errorf("skill %s: entrypoint %q does not resolve to a file (it is joined onto the skill's own directory, not the repo root)", dirName, entry)
	}
	return nil
}

func List(workspace string, cfg *config.File) ([]*Skill, error) {
	root := filepath.Join(workspace, "skills")
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Skill
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		inst := cfg.Skill(e.Name())
		s, err := Load(workspace, e.Name(), inst)
		if err != nil {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// Problem is a skill List leaves out: a skills/<name> directory that does not
// load, or an [skills.<name>] entry with no directory at all.
type Problem struct {
	Name string
	Err  error
}

// LoadProblems reports every skill List silently drops, so doctor and run-due
// can name it instead of the skill just never running (#546): each skills/*
// directory whose Load fails, and each configured skill with no skills/<name>
// directory. The result is sorted by name.
func LoadProblems(workspace string, cfg *config.File) []Problem {
	root := filepath.Join(workspace, "skills")
	ents, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		// List returns this same error, and its callers report it.
		return nil
	}
	var out []Problem
	dirs := map[string]bool{}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dirs[e.Name()] = true
		if _, err := Load(workspace, e.Name(), cfg.Skill(e.Name())); err != nil {
			out = append(out, Problem{Name: e.Name(), Err: err})
		}
	}
	for name := range cfg.Skills {
		if !dirs[name] {
			out = append(out, Problem{Name: name, Err: fmt.Errorf("no skills/%s directory", name)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// defaultReviewMode picks the review fallback for a skill that sets none. Most
// capabilities stay blind (§10). Computer-use skills default to informed: blind
// review withholds the tool trace, the one signal that proves the domain
// allowlist and confirm-gate were actually exercised rather than a bash echo/curl
// faking the interaction. That trace is the single most load-bearing question for
// a computer-use run, so it must reach the scorer unless an author opts out (#210).
func defaultReviewMode(capabilities []string) string {
	if computeruse.Wants(capabilities) {
		return "informed"
	}
	return "blind"
}

func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

var riskRank = map[string]int{"low": 0, "medium": 1, "high": 2, "critical": 3}

// StricterRisk is the stricter of two risk levels. aeon.toml can raise a
// skill's risk above its skill.toml, never lower it: the pack install copies
// the manifest's risk into aeon.toml, so a skill whose new version asks for
// more (web-pentest went to critical) kept the old, looser value on every
// updated workspace, and a skill run can push aeon.toml.
func StricterRisk(a, b string) string {
	if riskRank[b] > riskRank[a] {
		return b
	}
	return a
}
