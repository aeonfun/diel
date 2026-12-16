package secrets

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/skill"
)

// RunStep is the workflow step that runs skills.
const RunStep = "Run skill"

// DispatchStep is the step of the dispatch job that runs the outbound
// dispatcher under [security] outbound = "approve". That job (DispatchJob)
// is the only place the outbound credentials and the decision signing key
// are mapped; the run job (RunJob) maps none under "off" or "approve".
const (
	DispatchStep = "Send approved disclosures"
	RunJob       = "run"
	DispatchJob  = "dispatch"
)

// The managed outbound mode in the workflow's top-level env: `diel
// secrets workflow` writes [security] outbound (ModeEnv) between these
// markers. The run job gates the dispatch job on it, and on Actions the
// engine uses the stricter of it and diel.toml's (config.OutboundPinEnv).
// The engine pin beside it is scaffold's (scaffold.PinBegin).
const (
	ModeBegin = "# diel:outbound-mode begin"
	ModeEnd   = "# diel:outbound-mode end"
	ModeEnv   = config.OutboundPinEnv
)

// The managed block in the Run skill step's env: `diel secrets workflow`
// owns the lines between these markers and writes one
// `NAME: ${{ secrets.NAME }}` per skill secret the enabled skills need on
// Actions. Only named secrets ever reach the runner, never the whole store.
const (
	BlockBegin = "# diel:skill-secrets begin"
	BlockEnd   = "# diel:skill-secrets end"
)

// The managed schedule under the workflow's `on: schedule:`: `diel
// secrets workflow` writes one `- cron:` line per due.ActionsCrons entry
// between these markers, so the workflow ticks near the enabled skills'
// slots plus a catch-up tick every few hours, instead of every 15 minutes.
// A workflow without the markers (an older one, or a hand-written schedule
// the operator wants to keep) is left as it is.
const (
	ScheduleBegin = "# diel:schedule begin"
	ScheduleEnd   = "# diel:schedule end"
)

// The managed token block of the run job, where skills run: `diel secrets
// workflow` writes its permissions between these markers. The job's
// github.token only reads, whatever diel.toml says, and DIEL_PUBLISH=defer
// makes the engine commit without pushing: the publish job, where no skill
// runs, vets the commits and pushes them, and the prs job opens the pull
// requests the run staged ([maintenance] allow_prs) and merges or closes them
// on the operator's tap. A skill with a repository_write grant on this
// repository cannot push from there: writes to this repository go through
// the publish and prs jobs only.
const (
	TokenBegin = "# diel:run-token begin"
	TokenEnd   = "# diel:run-token end"
)

// CrossRepoSecret is the repo secret a skill granted repository access gets
// on Actions as GH_GLOBAL, for work on other repositories. It is never the
// operator's GH_GLOBAL: the CrossRepoCheckJob, where no skill runs, fails the
// tick before the run job starts when this token can push to (or admin) the
// instance's own repository, which only the publish and prs jobs write.
const CrossRepoSecret = "DIEL_CROSS_REPO_TOKEN"

// CrossRepoCheckJob is the workflow job that checks CrossRepoSecret.
const CrossRepoCheckJob = "cross-repo-check"

// runJobForbidden are the repo secrets the run job, where skills run, never
// names: tokens that write this repository or build the engine (the operator
// PAT, the update and source tokens) and keys only the dispatch or prs job
// holds (the outbound signing key, the outbound and approvals bots).
var runJobForbidden = []string{
	"GH_GLOBAL", "GH_OPERATOR_TOKEN", "DIEL_UPDATE_TOKEN", "DIEL_SOURCE_TOKEN",
	OutboundKeyName, "DIEL_OUTBOUND_BOT_TOKEN", ApprovalBotSecret,
}

// RunJobForbidden reports whether secret is one the run job never names.
func RunJobForbidden(secret string) bool {
	return slices.Contains(runJobForbidden, strings.TrimSpace(secret))
}

// blockSecret is the repo secret the managed block maps env name n from.
func blockSecret(n string) string {
	if n == "GH_GLOBAL" {
		return CrossRepoSecret
	}
	return n
}

// jobLines returns the [start, end) line range of job in lines, or -1, -1.
func jobLines(lines []string, job string) (int, int) {
	start := -1
	for i, l := range lines {
		if !jobRe.MatchString(l) {
			continue
		}
		if start >= 0 {
			return start, i
		}
		if strings.TrimSpace(l) == job+":" {
			start = i
		}
	}
	if start < 0 {
		return -1, -1
	}
	return start, len(lines)
}

// RunJobEngineSecrets lists the forbidden secrets (RunJobForbidden) the run
// job of raw names, sorted.
func RunJobEngineSecrets(raw []byte) []string {
	lines := strings.Split(string(raw), "\n")
	start, end := jobLines(lines, RunJob)
	var out []string
	for i := max(start, 0); i < end; i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "#") {
			continue
		}
		for _, r := range secretRefs.FindAllStringSubmatch(t, -1) {
			if RunJobForbidden(r[1]) {
				out = appendNew(out, r[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

// RunJobSecretsProblem says which forbidden secrets the run job names, ""
// when none.
func RunJobSecretsProblem(raw []byte) string {
	names := RunJobEngineSecrets(raw)
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("the run job, where skills run, names %s: a skill there can read it and write this repository past the publish and prs jobs; run `diel secrets workflow` (or `diel update`) to remove it", strings.Join(names, ", "))
}

// StripRunJobEngineSecrets returns raw without the run job's env lines that
// read a forbidden secret (RunJobForbidden), and whether it removed any.
func StripRunJobEngineSecrets(raw []byte) ([]byte, bool) {
	lines := strings.Split(string(raw), "\n")
	start, end := jobLines(lines, RunJob)
	if start < 0 {
		return raw, false
	}
	out := append([]string{}, lines[:start]...)
	removed := false
	for i := start; i < end; i++ {
		l := lines[i]
		t := strings.TrimSpace(l)
		if envKeyRe.MatchString(l) && !strings.HasPrefix(t, "#") {
			bad := false
			for _, r := range secretRefs.FindAllStringSubmatch(t, -1) {
				bad = bad || RunJobForbidden(r[1])
			}
			if bad {
				removed = true
				continue
			}
		}
		out = append(out, l)
	}
	out = append(out, lines[end:]...)
	if !removed {
		return raw, false
	}
	return []byte(strings.Join(out, "\n")), true
}

// InstanceRepo is the owner/name the run job's github.token belongs to: the
// workspace's origin on github.com, else GITHUB_REPOSITORY on Actions.
func InstanceRepo(workspace string) string {
	if r := gitpub.OriginRepo(workspace); strings.Count(r, "/") == 1 {
		return r
	}
	return os.Getenv("GITHUB_REPOSITORY")
}

// RunTokenLines is the body of the managed token block, at the job's indent.
func RunTokenLines(pad string) []string {
	return []string{
		pad + "permissions:",
		pad + "  contents: read",
		pad + "  actions: read",
		pad + "  issues: read",
		pad + "  pull-requests: read",
		pad + "env:",
		pad + "  DIEL_PUBLISH: defer",
	}
}

// SyncRunToken returns raw with the managed token block written (a block an
// older diel wrote with a write token becomes read-only), and whether anything
// changed. A workflow without the markers is returned as is.
func SyncRunToken(raw []byte) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case TokenBegin:
			begin = i
		case TokenEnd:
			end = i
		}
	}
	switch {
	case begin < 0 && end < 0:
		return raw, false, nil
	case begin < 0 || end <= begin:
		return raw, false, fmt.Errorf("the workflow has an unpaired %q marker", TokenBegin)
	}
	pad := lines[begin][:len(lines[begin])-len(strings.TrimLeft(lines[begin], " "))]
	out := append(append(append([]string{}, lines[:begin+1]...), RunTokenLines(pad)...), lines[end:]...)
	res := []byte(strings.Join(out, "\n"))
	return res, string(res) != string(raw), nil
}

// RunTokenProblem says what is wrong with the run job's token in the
// workflow raw, "" when nothing: a workflow without the managed token markers
// (an update that hit a conflict, a hand edit) keeps whatever token it had,
// which `diel secrets workflow` cannot fix. When that token can write
// contents, a skill can push past the publish job's checks, and the message
// says so. A workflow with the markers is checked by SyncRunToken.
func RunTokenProblem(raw []byte) string {
	if strings.Contains(string(raw), TokenBegin) {
		return ""
	}
	msg := fmt.Sprintf("the run job's token is not managed by diel (no %q markers)", TokenBegin)
	if RunJobCanWrite(raw) {
		msg += ", and it can write contents: a skill can push to the repository past the publish job's checks"
	}
	return msg + "; run `diel update` to get the workflow with the managed block (or copy the run job's # diel:run-token block from the template by hand)"
}

// PRsJob is the workflow job that opens the pull requests the run job stages.
const PRsJob = "prs"

// PRsJobProblem says, when [maintenance] allow_prs is on and the run job
// defers its pushes, that the workflow has no prs job, so a staged pull
// request is never opened; "" otherwise.
func PRsJobProblem(raw []byte, cfg *config.File) string {
	if cfg == nil || !cfg.Maintenance.AllowPRs || !strings.Contains(string(raw), "DIEL_PUBLISH: defer") {
		return ""
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if jobRe.MatchString(l) && strings.TrimSpace(l) == PRsJob+":" {
			return ""
		}
	}
	return "[maintenance] allow_prs is on, but the workflow has no prs job, so the pull requests the run job stages are never opened; run `diel update` to get it"
}

// ApprovalBotProblem says, when [maintenance] allow_prs and Telegram are on,
// that the workflow's prs job does not map the approvals bot
// (ApprovalBotSecret), so the pull requests it opens are never merged from
// Telegram; "" otherwise.
func ApprovalBotProblem(raw []byte, cfg *config.File) string {
	if cfg == nil || !cfg.Maintenance.AllowPRs || !cfg.Channels.Telegram.Enabled || !strings.Contains(string(raw), "DIEL_PUBLISH: defer") {
		return ""
	}
	lines := strings.Split(string(raw), "\n")
	start, end := jobLines(lines, PRsJob)
	if start < 0 {
		return ""
	}
	if strings.Contains(strings.Join(lines[start:end], "\n"), "secrets."+ApprovalBotSecret) {
		return ""
	}
	return fmt.Sprintf("the prs job does not map %s, so the pull requests it opens are not merged from Telegram on Actions (merge them on GitHub); run `diel update` to get the current prs job", ApprovalBotSecret)
}

// RunJobCanWrite reports whether the run job's github.token may write
// contents: its own permissions block, else the workflow's top-level one. A
// workflow with neither gets the repository's default token, which can
// write on many repositories, so it counts as writing.
func RunJobCanWrite(raw []byte) bool {
	lines := strings.Split(string(raw), "\n")
	perms := func(from, to, indent int) (string, bool) {
		for i := from; i < to; i++ {
			l := lines[i]
			ind := len(l) - len(strings.TrimLeft(l, " "))
			t := strings.TrimSpace(l)
			if ind != indent || !strings.HasPrefix(t, "permissions:") {
				continue
			}
			if v := strings.TrimSpace(strings.TrimPrefix(t, "permissions:")); v != "" && !strings.HasPrefix(v, "#") {
				return v, true
			}
			var body []string
			for j := i + 1; j < to; j++ {
				lj := lines[j]
				tj := strings.TrimSpace(lj)
				if tj == "" || strings.HasPrefix(tj, "#") {
					continue
				}
				if len(lj)-len(strings.TrimLeft(lj, " ")) <= indent {
					break
				}
				body = append(body, tj)
			}
			return strings.Join(body, "\n"), true
		}
		return "", false
	}
	writes := func(p string) bool {
		if p == "write-all" {
			return true
		}
		for _, l := range strings.Split(p, "\n") {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "contents" && strings.HasPrefix(strings.TrimSpace(v), "write") {
				return true
			}
		}
		return false
	}
	start, end, top := -1, len(lines), len(lines)
	for i, l := range lines {
		if strings.HasPrefix(l, "jobs:") && top == len(lines) {
			top = i
		}
		if start < 0 && jobRe.MatchString(l) && strings.TrimSpace(l) == RunJob+":" {
			start = i
			continue
		}
		if start >= 0 && i > start && jobRe.MatchString(l) {
			end = i
			break
		}
	}
	if start >= 0 {
		if p, ok := perms(start+1, end, 4); ok {
			return writes(p)
		}
	}
	if p, ok := perms(0, top, 0); ok {
		return writes(p)
	}
	return true
}

// WorkflowPath is the instance workflow, at the repository root (GitHub only
// runs workflows from there, which is above a workspace in a subdirectory).
func WorkflowPath(workspace string) string { return scaffold.WorkflowPath(workspace) }

// PlannedGap is the longest gap between the cron ticks the workspace's
// instance workflow plans (its managed schedule, or every `- cron:` line of a
// hand-written one), for tickwatch's silence threshold. Zero when there is no
// workflow or it has no cron schedule: the threshold is then not capped.
func PlannedGap(workspace string, now time.Time) time.Duration {
	raw, err := os.ReadFile(WorkflowPath(workspace))
	if err != nil {
		return 0
	}
	crons, _ := ScheduleLines(raw)
	return due.PlannedGap(crons, now)
}

// Workflow is what a workflow file maps from secrets into step env.
type Workflow struct {
	// Steps maps a step name ("" for job-level env and unnamed steps) to its
	// env: env name to the secrets its value reads.
	Steps map[string]map[string][]string
	// Managed are the Run skill env names inside the managed block.
	Managed map[string]bool
	// Job maps a step key to the job it is in. A step outside the run job
	// is keyed "<job>/<name>" (DispatchKey), so two jobs' steps of one name
	// never collide.
	Job map[string]string
	// Pin and Mode are the managed engine pin and outbound mode, "" when
	// unset.
	Pin, Mode string
}

// DispatchKey is the Steps and Job key of the dispatch job's send step.
var DispatchKey = DispatchJob + "/" + DispatchStep

var (
	stepRe     = regexp.MustCompile(`^(\s*)- ([A-Za-z_-]+):\s*(.*?)\s*$`)
	envRe      = regexp.MustCompile(`^(\s*)env:\s*$`)
	envKeyRe   = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*):\s*(.*)$`)
	secretRefs = regexp.MustCompile(`secrets\.([A-Za-z_][A-Za-z0-9_]*)`)
	jobRe      = regexp.MustCompile(`^  ([A-Za-z_][A-Za-z0-9_-]*):\s*$`)
	// onlyOnRef is a secret a step reads only under [security] outbound =
	// "on" (the run job's GH_GLOBAL fallbacks): not delivered otherwise.
	onlyOnRef = regexp.MustCompile(`outbound\s*==\s*'on'\s*&&\s*secrets\.[A-Za-z_][A-Za-z0-9_]*`)
)

// ParseWorkflow reads the env blocks of a workflow. It is a line scanner for
// the shape the scaffold writes, not a YAML parser.
func ParseWorkflow(raw []byte) *Workflow {
	w := &Workflow{Steps: map[string]map[string][]string{}, Managed: map[string]bool{}, Job: map[string]string{}}
	step, job := "", ""
	inJobs := false
	envIndent := -1
	managed := false
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if envIndent >= 0 && trim != "" && !strings.HasPrefix(trim, "#") && indent <= envIndent {
			envIndent = -1
		}
		if indent == 0 && trim != "" && !strings.HasPrefix(trim, "#") {
			inJobs, step, job = trim == "jobs:", "", ""
		}
		if m := jobRe.FindStringSubmatch(line); m != nil && inJobs {
			job, step, envIndent = m[1], "", -1
			continue
		}
		if m := stepRe.FindStringSubmatch(line); m != nil {
			step = ""
			if m[2] == "name" {
				step = strings.Trim(m[3], `"'`)
			}
			if job != "" && job != RunJob {
				step = job + "/" + step
			}
			w.Job[step] = job
			envIndent = -1
			continue
		}
		if m := envRe.FindStringSubmatch(line); m != nil {
			envIndent = len(m[1])
			continue
		}
		if envIndent < 0 {
			continue
		}
		switch trim {
		case BlockBegin:
			managed = true
			continue
		case BlockEnd:
			managed = false
			continue
		}
		if strings.HasPrefix(trim, "#") {
			continue
		}
		m := envKeyRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if job == "" && (m[1] == scaffold.PinEnv || m[1] == ModeEnv) {
			v := strings.Trim(strings.TrimSpace(m[2]), `"'`)
			if m[1] == scaffold.PinEnv {
				w.Pin = v
			} else {
				w.Mode = v
			}
		}
		var refs []string
		for _, r := range secretRefs.FindAllStringSubmatch(onlyOnRef.ReplaceAllString(m[2], ""), -1) {
			refs = append(refs, r[1])
		}
		if w.Steps[step] == nil {
			w.Steps[step] = map[string][]string{}
		}
		w.Steps[step][m[1]] = refs
		if managed && step == RunStep {
			w.Managed[m[1]] = true
		}
	}
	return w
}

// mapping is the env entry that delivers it: the Run skill step's for a
// skill, channel or login secret, any step's for an engine key.
func (w *Workflow) mapping(it Item) ([]string, bool) {
	if w == nil {
		return nil, false
	}
	if it.Kind != KindEngine {
		refs, ok := w.Steps[RunStep][it.Name]
		return refs, ok
	}
	// The run job's steps first: an engine key is a run-job credential
	// unless only the dispatch job maps it.
	steps := make([]string, 0, len(w.Steps))
	for s := range w.Steps {
		steps = append(steps, s)
	}
	sort.Slice(steps, func(a, b int) bool {
		da, db := w.Job[steps[a]] == DispatchJob, w.Job[steps[b]] == DispatchJob
		if da != db {
			return db
		}
		return steps[a] < steps[b]
	})
	for _, s := range steps {
		if refs, ok := w.Steps[s][it.Name]; ok {
			return refs, true
		}
	}
	// An engine key can feed an env of another name (the update step reads
	// DIEL_UPDATE_TOKEN into GH_TOKEN).
	for _, s := range steps {
		for _, refs := range w.Steps[s] {
			if slices.Contains(refs, it.Secret) {
				return refs, true
			}
		}
	}
	return nil, false
}

// Delivers reports whether the workflow hands it to the run.
func (w *Workflow) Delivers(it Item) bool {
	_, ok := w.mapping(it)
	return ok
}

// RepoSecrets are the repo secrets that satisfy it: the ones its workflow
// mapping reads, and its own Secret and Alt.
func (w *Workflow) RepoSecrets(it Item) []string {
	refs, _ := w.mapping(it)
	out := append([]string(nil), refs...)
	for _, n := range it.SecretNames() {
		out = appendNew(out, n)
	}
	return out
}

// BlockNames are the env names the managed block should map: every skill
// secret a run on Actions gets, and every provider API key login (the [omp]
// provider's and each [cascade] entry's, read from the secret of the same
// name), that the Run skill step does not already map outside the block. A
// reserved env name (omp.ReservedEnvName) is never mapped, whatever the items
// say.
func BlockNames(items []Item, w *Workflow) []string {
	var out []string
	for _, it := range items {
		login := it.Kind == KindLogin && it.Secret == it.Name
		if !it.Actions || (it.Kind != KindSkill && !login) || it.Name == OutboundKeyName || omp.ReservedEnvName(it.Name) ||
			RunJobForbidden(blockSecret(it.Name)) {
			continue
		}
		if w != nil {
			if refs, ok := w.Steps[RunStep][it.Name]; ok && !w.Managed[it.Name] && !slices.ContainsFunc(refs, RunJobForbidden) {
				continue
			}
		}
		out = appendNew(out, it.Name)
	}
	sort.Strings(out)
	return out
}

// SyncWorkflow returns raw with the managed block in the Run skill step's env
// holding exactly names, adding the block at the end of that env when it is
// missing, and whether anything changed.
func SyncWorkflow(raw []byte, names []string) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	stepAt, stepIndent := -1, 0
	for i, l := range lines {
		if m := stepRe.FindStringSubmatch(l); m != nil && m[2] == "name" && strings.Trim(m[3], `"'`) == RunStep {
			stepAt, stepIndent = i, len(m[1])
			break
		}
	}
	if stepAt < 0 {
		return raw, false, fmt.Errorf("workflow has no %q step", RunStep)
	}
	envAt, envIndent := -1, 0
	for i := stepAt + 1; i < len(lines); i++ {
		l := lines[i]
		trim := strings.TrimSpace(l)
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if trim != "" && !strings.HasPrefix(trim, "#") && indent <= stepIndent {
			break
		}
		if m := envRe.FindStringSubmatch(l); m != nil {
			envAt, envIndent = i, len(m[1])
			break
		}
	}
	if envAt < 0 {
		return raw, false, fmt.Errorf("the %q step has no env block", RunStep)
	}
	begin, end, after := -1, -1, len(lines)
	keyIndent := envIndent + 2
	for i := envAt + 1; i < len(lines); i++ {
		l := lines[i]
		trim := strings.TrimSpace(l)
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if trim != "" && !strings.HasPrefix(trim, "#") && indent <= envIndent {
			after = i
			break
		}
		switch {
		case trim == BlockBegin:
			begin, keyIndent = i, indent
		case trim == BlockEnd:
			end = i
		case begin < 0 && envKeyRe.MatchString(l) && !strings.HasPrefix(trim, "#"):
			keyIndent = indent
		}
	}
	pad := strings.Repeat(" ", keyIndent)
	sorted := slices.Clone(names)
	sort.Strings(sorted)
	block := []string{pad + BlockBegin}
	for _, n := range sorted {
		block = append(block, pad+n+": ${{ secrets."+blockSecret(n)+" }}")
	}
	block = append(block, pad+BlockEnd)
	var out []string
	switch {
	case begin >= 0 && end > begin:
		out = append(append(append(out, lines[:begin]...), block...), lines[end+1:]...)
	case begin >= 0 || end >= 0:
		return raw, false, fmt.Errorf("the %q env has an unpaired %q marker", RunStep, BlockBegin)
	default:
		at := after
		for at > envAt+1 && strings.TrimSpace(lines[at-1]) == "" {
			at--
		}
		out = append(append(append(out, lines[:at]...), block...), lines[at:]...)
	}
	res := []byte(strings.Join(out, "\n"))
	return res, string(res) != string(raw), nil
}

// SyncMode returns raw with the managed outbound mode set to mode, and
// whether anything changed. A workflow without the markers (from before the
// mode) is returned as is.
func SyncMode(raw []byte, mode string) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case ModeBegin:
			begin = i
		case ModeEnd:
			end = i
		}
	}
	switch {
	case begin < 0 && end < 0:
		return raw, false, nil
	case begin < 0 || end <= begin:
		return raw, false, fmt.Errorf("the workflow has an unpaired %q marker", ModeBegin)
	}
	pad := lines[begin][:len(lines[begin])-len(strings.TrimLeft(lines[begin], " "))]
	out := append(append(append([]string{}, lines[:begin+1]...), pad+ModeEnv+`: "`+mode+`"`), lines[end:]...)
	res := []byte(strings.Join(out, "\n"))
	return res, string(res) != string(raw), nil
}

// SyncSchedule returns raw with the managed schedule holding exactly crons,
// and whether anything changed. A workflow without the markers is returned
// as is.
func SyncSchedule(raw []byte, crons []string) ([]byte, bool, error) {
	lines := strings.Split(string(raw), "\n")
	begin, end := -1, -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case ScheduleBegin:
			begin = i
		case ScheduleEnd:
			end = i
		}
	}
	switch {
	case begin < 0 && end < 0:
		return raw, false, nil
	case begin < 0 || end <= begin:
		return raw, false, fmt.Errorf("the workflow has an unpaired %q marker", ScheduleBegin)
	}
	pad := lines[begin][:len(lines[begin])-len(strings.TrimLeft(lines[begin], " "))]
	block := make([]string, 0, len(crons))
	for _, c := range crons {
		block = append(block, pad+`- cron: "`+c+`"`)
	}
	out := append(append(append([]string{}, lines[:begin+1]...), block...), lines[end:]...)
	res := []byte(strings.Join(out, "\n"))
	return res, string(res) != string(raw), nil
}

var cronLineRe = regexp.MustCompile(`^\s*- cron:\s*["']([^"']+)["']`)

// ScheduleLines are the workflow's `- cron:` schedules, and whether they sit
// between the managed schedule markers (then only those are returned).
func ScheduleLines(raw []byte) (crons []string, managed bool) {
	var all, inBlock []string
	in := false
	for _, l := range strings.Split(string(raw), "\n") {
		switch strings.TrimSpace(l) {
		case ScheduleBegin:
			in, managed = true, true
			continue
		case ScheduleEnd:
			in = false
			continue
		}
		if m := cronLineRe.FindStringSubmatch(l); m != nil {
			all = append(all, m[1])
			if in {
				inBlock = append(inBlock, m[1])
			}
		}
	}
	if managed {
		return inBlock, true
	}
	return all, false
}

// WorkflowCrons is the schedule the workflow should tick on for cfg's
// enabled skills (due.ActionsCrons).
func WorkflowCrons(cfg *config.File) ([]string, error) {
	var list []*skill.Skill
	if cfg.WorkspaceDir != "" {
		var err error
		if list, err = skill.List(cfg.WorkspaceDir, cfg); err != nil {
			return nil, err
		}
	}
	return due.ActionsCrons(cfg, list, time.Now().UTC())
}

// Sync brings raw in line with cfg: the Run skill step's managed block maps
// exactly the skill secrets items need there (BlockNames), the outbound
// mode is cfg's, and the managed schedule ticks for cfg's enabled skills
// (WorkflowCrons). It never touches the engine pin (see setup.SyncEnginePin).
func Sync(raw []byte, cfg *config.File, items []Item) (out []byte, names []string, changed bool, err error) {
	out, names, ch, err := SyncParts(raw, cfg, items)
	return out, names, ch.Any(), err
}

// SyncChanges says which managed parts of the workflow a sync changed: the
// Run skill step's skill-secrets block, the outbound mode, the schedule, the
// run job's token block.
type SyncChanges struct {
	Secrets, Mode, Schedule, Token bool
	// EngineSecrets: the run job named a secret it never may
	// (RunJobForbidden), now removed.
	EngineSecrets bool
}

// Any reports whether any part changed.
func (c SyncChanges) Any() bool {
	return c.Secrets || c.Mode || c.Schedule || c.Token || c.EngineSecrets
}

// SyncParts is Sync, saying which parts changed.
func SyncParts(raw []byte, cfg *config.File, items []Item) (out []byte, names []string, ch SyncChanges, err error) {
	names = BlockNames(items, ParseWorkflow(raw))
	out, ch.Secrets, err = SyncWorkflow(raw, names)
	if err != nil {
		return raw, names, SyncChanges{}, err
	}
	out, ch.Mode, err = SyncMode(out, cfg.Outbound())
	if err != nil {
		return raw, names, SyncChanges{}, err
	}
	out, ch.Token, err = SyncRunToken(out)
	if err != nil {
		return raw, names, SyncChanges{}, err
	}
	out, ch.EngineSecrets = StripRunJobEngineSecrets(out)
	if strings.Contains(string(out), ScheduleBegin) {
		crons, err := WorkflowCrons(cfg)
		if err != nil {
			return raw, names, SyncChanges{}, err
		}
		if out, ch.Schedule, err = SyncSchedule(out, crons); err != nil {
			return raw, names, SyncChanges{}, err
		}
	}
	return out, names, ch, nil
}

// SyncFile applies Sync to the workspace's workflow file and writes it when
// it changed. A missing workflow changes nothing.
func SyncFile(cfg *config.File, items []Item) (names []string, changed bool, err error) {
	names, ch, err := SyncFileParts(cfg, items)
	return names, ch.Any(), err
}

// SyncFileParts is SyncFile, saying which parts changed.
func SyncFileParts(cfg *config.File, items []Item) (names []string, ch SyncChanges, err error) {
	path := WorkflowPath(cfg.WorkspaceDir)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, SyncChanges{}, nil
	}
	if err != nil {
		return nil, SyncChanges{}, err
	}
	next, names, ch, err := SyncParts(raw, cfg, items)
	if err != nil || !ch.Any() {
		return names, SyncChanges{}, err
	}
	return names, ch, os.WriteFile(path, next, 0o644)
}
