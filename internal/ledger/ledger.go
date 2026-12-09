package ledger

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/usage"
)

const (
	StatusPlanned      = "planned"
	StatusDispatched   = "dispatched"
	StatusAcknowledged = "acknowledged"
	StatusRunning      = "running"
	StatusCompleted    = "completed"
	StatusLost         = "lost"
	// StatusPartial marks a run that died while the engine was already running,
	// so a side effect may have landed. It is terminal and, unlike lost, is never
	// auto-replayed by reconciliation: replaying could duplicate that side effect.
	// An operator resolves it explicitly: inspect it (aeon logs|trace
	// <run-id>) and, once any landed side effect is accounted for, re-run the
	// skill by hand (aeon run <skill>).
	StatusPartial = "partial"

	PublishPending   = "pending"
	PublishPublished = "published"
	PublishSkipped   = "skipped"

	NotifyPending   = "pending"
	NotifyDelivered = "delivered"
	NotifySkipped   = "skipped"
	NotifyFailed    = "failed"
	// NotifyPartial: at least one channel accepted the notification and at
	// least one failed; the failed channels stay queued in the outbox.
	NotifyPartial = "partial"

	ScorePending = "pending"
	ScoreScored  = "scored"
	ScoreFailed  = "failed"
	ScoreSkipped = "skipped"

	// ScoreFlagQuiet marks a skipped score on a successful run whose result was
	// one quiet line (a verifier's HEARTBEAT_OK, or one line under a
	// AEON_NOTIFY: none card): nothing to grade, so no judge call.
	ScoreFlagQuiet = "quiet"

	// Approval states (decision surface, borrowed from browser-use/agency): a run
	// that produced work needing a human go/no-go before it lands sits in
	// ApprovalPending until an operator approves or rejects it. Absent Approval
	// means the run needed no gate.
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"

	// ApprovalProposal is the kind of approval a held self-evolution/maintenance
	// PR carries: approving it merges the PR, rejecting it closes it.
	ApprovalProposal = "proposal"

	// MergeSquash is the default merge method for an approved PR when a skill sets
	// none.
	MergeSquash = "squash"
)

// Usage aliases the shared token/cost accounting type. The JSON tags that
// define the on-disk ledger wire format live on usage.Usage.
type Usage = usage.Usage

// NestedRun is one engine run a skill started from its own shell (a nested
// `aeon run` in a throwaway sub-workspace), as the nested run reported it
// to its parent when it finished. Usage is everything it spent, its scorer
// included; BilledUSD is the part an API key paid for (Record.BilledCostUSD of
// the nested run), so a nested run on a subscription login counts toward a
// billed cost cap the way the parent's own attempts do.
type NestedRun struct {
	RunID     string    `json:"run_id"`
	Skill     string    `json:"skill"`
	Status    string    `json:"status,omitempty"`
	Error     string    `json:"error,omitempty"`
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Usage     Usage     `json:"usage"`
	BilledUSD float64   `json:"billed_cost_usd,omitempty"`
}

// Billed is the part of the nested run's cost an API key paid for, never
// more than its whole cost and never negative: the row comes from a file the
// parent's skill can also write.
func (n NestedRun) Billed() float64 {
	return min(max(n.BilledUSD, 0), max(n.Usage.CostUSD, 0))
}

type Attempt struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// CatalogRefresh is why the OpenRouter catalog refresh before this attempt
	// failed; the attempt ran on omp's cached catalog.
	CatalogRefresh string `json:"catalog_refresh,omitempty"`
	// Usage is what this one attempt consumed, priced at its own model. A
	// run's Usage is the sum of its attempts, so a cascade's failed attempts
	// still count. Nil on records written before attempts were metered.
	Usage *Usage `json:"usage,omitempty"`
	// Billing is how the attempt's credential pays: BillingAPIKey (per
	// token) or BillingSubscription (a login or durable token, no per-token
	// charge). Empty on older records and for an "auto" provider, and then
	// counted as billed.
	Billing string `json:"billing,omitempty"`
}

// Billing kinds an attempt records (Attempt.Billing).
const (
	BillingAPIKey       = "api_key"
	BillingSubscription = "subscription"
)

// Quota is the subscription usage the usage gate read before a run, kept on the
// record so history shows how much of each plan was spent at the time.
// Providers maps each provider to its peak used percent across its limits.
type Quota struct {
	At        time.Time          `json:"at"`
	Providers map[string]float64 `json:"providers"`
}

// Peak returns the highest used percent across providers and its provider.
func (q *Quota) Peak() (provider string, pct float64, ok bool) {
	if q == nil {
		return "", 0, false
	}
	for p, v := range q.Providers {
		if !ok || v > pct || (v == pct && p < provider) {
			provider, pct, ok = p, v, true
		}
	}
	return provider, pct, ok
}

// RunEvent is the normalized, bounded source object for an event-triggered
// run. It lives on the run record so the worker and later reviewers use the
// same input instead of reconstructing it from a lossy prompt summary.
type RunEvent struct {
	Version    int         `json:"version"`
	Provider   string      `json:"provider"`
	Event      string      `json:"event"`
	Action     string      `json:"action,omitempty"`
	Repository string      `json:"repository,omitempty"`
	Sender     string      `json:"sender,omitempty"`
	Issue      *IssueInput `json:"issue,omitempty"`
}

// IssueInput is the GitHub issue subset a reactive skill needs for intake.
// User-authored fields remain explicitly data; the runner repeats that trust
// boundary in the system prompt before exposing this object to omp. Body is set
// only on the gitignored run-dir copy; the committed record carries BodySHA256
// and BodyBytes instead (see ForLedger).
type IssueInput struct {
	ID            int64    `json:"id,omitempty"`
	NodeID        string   `json:"node_id,omitempty"`
	Number        string   `json:"number"`
	URL           string   `json:"url,omitempty"`
	Title         string   `json:"title,omitempty"`
	Body          string   `json:"body,omitempty"`
	BodySHA256    string   `json:"body_sha256,omitempty"`
	BodyBytes     int      `json:"body_bytes,omitempty"`
	BodyTruncated bool     `json:"body_truncated,omitempty"`
	Author        string   `json:"author,omitempty"`
	Labels        []string `json:"labels,omitempty"`
}

// ForLedger returns the copy of e that is safe to commit on the run record. The
// issue body is attacker-controlled free text (up to 64 KiB), so committing it
// would store a prompt injection that later readers of memory/events (monolith,
// the scorer) ingest, and would publish it into git history. The record keeps
// only the body's SHA-256 and byte length; the full body stays in the gitignored
// run-dir file handed to the worker as AEON_EVENT_FILE.
func (e *RunEvent) ForLedger() *RunEvent {
	if e == nil {
		return nil
	}
	c := *e
	if e.Issue != nil {
		issue := *e.Issue
		issue.Labels = append([]string(nil), e.Issue.Labels...)
		if issue.Body != "" {
			sum := sha256.Sum256([]byte(issue.Body))
			issue.BodySHA256 = hex.EncodeToString(sum[:])
			issue.BodyBytes = len(issue.Body)
		}
		issue.Body = ""
		c.Issue = &issue
	}
	return &c
}

// CurrentExecutor names the kind of machine this process runs on, the value a
// Record's Executor holds: "actions" inside a GitHub Actions job, else "local".
func CurrentExecutor() string {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return "actions"
	}
	return "local"
}

type Record struct {
	ID           string    `json:"run_id"`
	Skill        string    `json:"skill"`
	Status       string    `json:"status"`
	Executor     string    `json:"executor"`
	TriggerKind  string    `json:"trigger_kind,omitempty"`
	TriggerRef   string    `json:"trigger_ref,omitempty"`
	EventInput   *RunEvent `json:"event_input,omitempty"`
	ParentRunID  string    `json:"parent_run_id,omitempty"`
	Shadow       bool      `json:"shadow,omitempty"`
	DelegatePerm string    `json:"delegate_permission,omitempty"`
	Handoff      *Handoff  `json:"handoff,omitempty"`
	// FollowUp is the child run this run asked the engine to start after it
	// finished, via output/<skill>/followup.json (var redacted). Error is set
	// when the request was refused; the child's own record carries the edge.
	FollowUp          *FollowUp  `json:"follow_up,omitempty"`
	RequestedProvider string     `json:"requested_provider,omitempty"`
	RequestedModel    string     `json:"requested_model"`
	ModelOverride     bool       `json:"model_override,omitempty"`
	ActualModel       string     `json:"actual_model"`
	ModelSwap         string     `json:"model_swap,omitempty"` // set when omp ran a different model than the explicit provider/model pin; ActualModel is the one it ran
	Provider          string     `json:"provider"`
	AttemptLog        []Attempt  `json:"attempt_log,omitempty"`
	OMPVersion        string     `json:"omp_version,omitempty"`
	WriteScope        string     `json:"write_scope"`
	SkillSuccess      *bool      `json:"skill_success"`
	ScopeOK           *bool      `json:"scope_ok"`
	Publish           string     `json:"publish"`
	Notify            string     `json:"notify"`
	ScoreStatus       string     `json:"score_status"`
	Score             *int       `json:"score"`
	ScoreFlags        []string   `json:"score_flags,omitempty"`
	Usage             Usage      `json:"usage"`
	ScoreUsage        *Usage     `json:"score_usage,omitempty"`   // what the scorer spent grading this run, kept apart from the run's own Usage
	ScoreBilling      string     `json:"score_billing,omitempty"` // how the scorer's credential pays, as Attempt.Billing
	ScoreModel        string     `json:"score_model,omitempty"`   // the judge model, so a score can be told apart from a self-judged one
	Quota             *Quota     `json:"quota,omitempty"`         // subscription usage read by the usage gate before the run
	Error             string     `json:"error,omitempty"`
	ScopeViolations   []string   `json:"scope_violations,omitempty"`
	ResultPath        string     `json:"result_path,omitempty"` // workspace-relative (StorePath); older records hold an absolute path (LocalPath reads both)
	ResultHash        string     `json:"result_hash,omitempty"`
	InputFingerprint  string     `json:"input_fingerprint,omitempty"` // hash of the skill's skip_if_unchanged inputs after a successful run (runner/idle.go)
	CommitSHA         string     `json:"commit_sha,omitempty"`
	ToolCalls         []ToolStat `json:"tool_calls,omitempty"`
	StrippedCaps      []string   `json:"stripped_caps,omitempty"`
	Sandbox           string     `json:"sandbox,omitempty"`           // the OS sandbox omp ran in ("macos"), or "unsupported: <why>" when [sandbox] asked for one that could not apply
	WithheldSecrets   []string   `json:"withheld_secrets,omitempty"`  // secrets= keys the run asked for but did not get: GitHub, git and ssh credentials need a repository grant
	OutboundAttempts  []string   `json:"outbound_attempts,omitempty"` // tool calls that tried to reach a third party while [security] outbound = "off"
	Unmasked          string     `json:"unmasked,omitempty"`          // why saved omp logins could not be masked from the run's output (no sqlite3)
	FallbackReason    string     `json:"fallback_reason,omitempty"`
	Remedy            string     `json:"remedy,omitempty"`         // what the operator should do about a provider failure the run hit
	ConfigEdit        string     `json:"config_edit,omitempty"`    // an aeon.toml edit made during the run: reverted and held for the operator, and who it was blamed on
	ScrubbedFiles     []string   `json:"scrubbed_files,omitempty"` // kept files the engine rewrote with a credential masked before the commit
	Caveat            string     `json:"caveat,omitempty"`         // partial-coverage note a skill self-reported (AEON_STATUS: partial): a declared tool was missing or a scan truncated, so the result is not full coverage
	Attempts          int        `json:"attempts,omitempty"`
	ProposalURL       string     `json:"proposal_url,omitempty"`
	ProposalSHA       string     `json:"proposal_sha,omitempty"`     // head of ProposalURL when a skill registered it for approval
	MutationsStaged   int        `json:"mutations_staged,omitempty"` // source files the run wrote that were staged as a proposal instead of kept
	MutationsPath     string     `json:"mutations_path,omitempty"`   // where those staged files are kept, memory/proposals/<run id>
	LimitStop         string     `json:"limit_stop,omitempty"`       // the limit that stopped the run mid-flight, as its aeon.toml key
	IdempotencyKey    string     `json:"idempotency_key,omitempty"`
	Choice            string     `json:"choice,omitempty"`
	Reaction          *Reaction  `json:"reaction,omitempty"`
	Approval          *Approval  `json:"approval,omitempty"`
	VariantAPath      string     `json:"variant_a,omitempty"`
	VariantBPath      string     `json:"variant_b,omitempty"`
	VariantAScore     *int       `json:"variant_a_score,omitempty"`
	VariantBScore     *int       `json:"variant_b_score,omitempty"`
	ScheduledAt       *time.Time `json:"scheduled_at,omitempty"`
	Deadline          *time.Time `json:"deadline,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	CompletedAt       *time.Time `json:"completed_at,omitempty"`
	// ActionsRunID and ActionsRunAttempt name the GitHub Actions job that ran
	// this record, so `aeon fetch` can find the run dir it uploaded.
	ActionsRunID      int64 `json:"actions_run_id,omitempty"`
	ActionsRunAttempt int   `json:"actions_run_attempt,omitempty"`
	// NestedRuns are the engine runs this run's skill started from its own
	// shell in a throwaway sub-workspace (scanner-recall and injection-drill
	// drive a scanner skill that way). Their ledgers die with that sub-workspace,
	// so their spend is kept here and already counted in Usage.
	NestedRuns []NestedRun `json:"nested_runs,omitempty"`
	// CyberAccessProgram is the codex cyber access program the run asked for
	// on its openai-codex requests (skill.toml cyber_access_program); empty
	// when the skill sets none.
	CyberAccessProgram string `json:"cyber_access_program,omitempty"`
	// FailedAfterNotify marks a run its own message reported as a success
	// before a later check (the result hash, a late write) failed it, so the
	// failure alert is still sent. It is not stored: only the process that ran
	// the run alerts on it.
	FailedAfterNotify bool `json:"-"`
}

// ToolStat is one tool the run invoked and how many times, recorded so the run
// trace (§11) shows tool evidence rather than reconstructing it from logs.
//
// Subtasks is set for a batching tool (omp's task): the sub-agents its calls
// launched in total, since one task call can start several at once and Count
// alone would show a batch of reviewers as one.
type ToolStat struct {
	Name     string `json:"name"`
	Count    int    `json:"count"`
	Subtasks int    `json:"subtasks,omitempty"`
}

// Reaction is the single reward record (decision 2): one human reaction that does
// three jobs at once - it picks the choose-best winner, it is the rating that
// gates skill crystallization, and it is the ground-truth the scorer reads. One
// record type, one path. Rank is the human verdict ("up"/"down"); Pick is set
// only for a choose-best selection ("a"/"b"/"neither"); Operator credits the
// actual person who reacted (E4).
type Reaction struct {
	Rank     string    `json:"rank"`
	Pick     string    `json:"pick,omitempty"`
	Operator string    `json:"operator,omitempty"`
	At       time.Time `json:"at"`
}

// Approval is a human go/no-go on a run that prepared work needing consent before
// it lands (borrowed from browser-use/agency's card approvals). Aeon Next never
// auto-merges a self-evolution or maintenance change; this records the operator's
// explicit decision and, once approved, what applying it produced. State is one of
// ApprovalPending/ApprovalApproved/ApprovalRejected. Kind names what is gated
// (ApprovalProposal). Ref is the target the decision acts on (a PR URL, or the
// held proposal path). Detail carries the applier's result or error. Operator
// credits who decided; At is when. Prompt is the one-line question shown on the
// approval card and in the channel message. PinHead marks a PR approval that
// must merge exactly the record's ProposalSHA: approving it with no recorded sha
// is refused rather than merging whatever the branch head is at tap time.
// Records written before the pin existed lack it and keep merging unpinned.
// MergeSHA is the merge commit an approved pull request landed as; the
// record's CommitSHA stays the commit the run itself published.
type Approval struct {
	State       string    `json:"state"`
	Kind        string    `json:"kind,omitempty"`
	Ref         string    `json:"ref,omitempty"`
	Prompt      string    `json:"prompt,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	MergeMethod string    `json:"merge_method,omitempty"`
	PinHead     bool      `json:"pin_head,omitempty"`
	MergeSHA    string    `json:"merge_sha,omitempty"`
	Operator    string    `json:"operator,omitempty"`
	At          time.Time `json:"at,omitzero"`
}

type CronEntry struct {
	LastRunID        string     `json:"last_run_id,omitempty"`
	LastDispatch     *time.Time `json:"last_dispatch,omitempty"`
	LastStatus       string     `json:"last_status,omitempty"`
	LastSuccess      *time.Time `json:"last_success,omitempty"`
	LastFailed       *time.Time `json:"last_failed,omitempty"`
	TotalRuns        int        `json:"total_runs"`
	TotalSuccess     int        `json:"total_successes"`
	TotalFailures    int        `json:"total_failures"`
	ConsecutiveFails int        `json:"consecutive_fails,omitempty"`
	// LastCompleted is the latest completion counted into the totals. It lets
	// the reducer count a late (stale) run's outcome exactly once.
	LastCompleted *time.Time `json:"last_completed,omitempty"`
	// LastPolicySkip is the dispatch stamp of the newest run a policy refused
	// (spend cap, usage gate, provider limit). A run_latest_only skill treats
	// it like a success for that slot, so a skip is not re-dispatched every
	// tick. An interrupted run is not recorded here: it retries.
	LastPolicySkip *time.Time `json:"last_policy_skip,omitempty"`
}

type Store struct {
	Root string
}

func New(workspace string) *Store {
	return &Store{Root: workspace}
}

func (s *Store) EventsDir() string { return filepath.Join(s.Root, "memory", "events") }
func (s *Store) CronPath() string  { return filepath.Join(s.Root, "memory", "cron-state.json") }

func NewID(skill string, now time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("run_%s_%s_%s", now.UTC().Format("20060102T150405Z"), sanitize(skill), hex.EncodeToString(b[:]))
}

// SkillFromID returns the skill a run ID from NewID was issued for. A skill
// name never contains "_", so it is everything between the timestamp and the
// random suffix. ok is false for an ID NewID could not have produced.
func SkillFromID(id string) (skill string, ok bool) {
	rest, found := strings.CutPrefix(id, "run_")
	if !found {
		return "", false
	}
	stamp, rest, found := strings.Cut(rest, "_")
	if !found {
		return "", false
	}
	if _, err := time.Parse("20060102T150405Z", stamp); err != nil {
		return "", false
	}
	i := strings.LastIndex(rest, "_")
	if i <= 0 {
		return "", false
	}
	suffix := rest[i+1:]
	if len(suffix) != 6 {
		return "", false
	}
	if _, err := hex.DecodeString(suffix); err != nil {
		return "", false
	}
	return rest[:i], true
}

func sanitize(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "skill"
	}
	return out
}

func (s *Store) Path(id string) string {
	return filepath.Join(s.EventsDir(), id+".json")
}

// validID reports whether id names one file in the events dir: a run id
// typed by an operator (react, choose, approve, status) must not reach
// another memory file through a separator or "..".
func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\\`)
}

func (s *Store) Save(r *Record) error {
	if !validID(r.ID) {
		return fmt.Errorf("invalid run id %q", r.ID)
	}
	if err := os.MkdirAll(s.EventsDir(), 0o755); err != nil {
		return err
	}
	s.applyVerifierVerdict(r)
	r.UpdatedAt = time.Now().UTC()
	raw, err := encodeRecord(r)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(s.Path(r.ID), raw, 0o644); err != nil {
		return err
	}
	// A record Compact archived that changes again (a late reaction or
	// approval) moves back to the hot ledger, so it is never in both places.
	if err := os.Remove(s.archivePath(r.ID)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Encode renders r as Save would write it to memory/events/<id>.json at this
// moment, without writing the file or mutating r. The scorer reads it so it
// grades the run's current record, not the stale "running" event still on
// disk from the start of the run (issue #332).
func (s *Store) Encode(r *Record) ([]byte, error) {
	c := *r
	s.applyVerifierVerdict(&c)
	c.UpdatedAt = time.Now().UTC()
	return encodeRecord(&c)
}

func encodeRecord(r *Record) ([]byte, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

var verdictLine = regexp.MustCompile(`(?im)^\s*(?:-\s*)?(?:\*\*)?(status|verdict)(?:\*\*)?\s*:\s*(?:\*\*|\x60)?(PASSED|FAILED|INCONCLUSIVE|ACCEPTED|REJECTED)\b`)

// applyVerifierVerdict makes a verify/proof run's recorded success derive from
// its actual verdict, fail-closed. A run may keep skill_success=true ONLY when
// its result carries the explicit pass token for the skill (verify -> PASSED,
// proof -> ACCEPTED). A negative verdict (FAILED/INCONCLUSIVE/REJECTED), an
// unrecognized token, a missing result path, or an unreadable/verdict-less file
// all force it to false (issue #219) - a non-passing or silent verification can
// never bank a success. A run already recorded as a failure is left untouched;
// this only downgrades an unbacked claimed success, so it never invents a true.
func (s *Store) applyVerifierVerdict(r *Record) {
	if r.Skill != "verify" && r.Skill != "proof" {
		return
	}
	if r.SkillSuccess == nil || !*r.SkillSuccess {
		return
	}
	if !passingVerdict(s.Root, r) {
		r.SkillSuccess = Bool(false)
	}
}

// passingVerdict reports whether the run's result markdown carries the explicit
// pass token for its skill. It reads the LAST matching verdict line, so a
// trailing final verdict wins over any earlier example/echo line, and treats a
// missing path, unreadable file, or no match as not-passing (fail-closed).
func passingVerdict(ws string, r *Record) bool {
	if r.ResultPath == "" {
		return false
	}
	raw, err := os.ReadFile(r.ResultFile(ws))
	if err != nil {
		return false
	}
	ms := verdictLine.FindAllSubmatch(raw, -1)
	if len(ms) == 0 {
		return false
	}
	verdict := strings.ToUpper(string(ms[len(ms)-1][2]))
	switch r.Skill {
	case "verify":
		return verdict == "PASSED"
	case "proof":
		return verdict == "ACCEPTED"
	}
	return false
}

// StorePath is how a record keeps a file the run wrote under workspace: a
// workspace-relative, slash-separated path, so the record reads the same on
// the Actions runner that wrote it and on the operator's checkout. A path
// outside workspace is kept as given.
func StorePath(workspace, path string) string {
	if path == "" || !filepath.IsAbs(path) {
		return filepath.ToSlash(path)
	}
	rel, err := filepath.Rel(workspace, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return filepath.ToSlash(rel)
}

// LocalPath turns a path a record stored back into a file in workspace. A
// relative path is joined to workspace. An absolute one (every record written
// before paths were stored relative) is used when it exists; one that does not
// (written on another machine, such as an Actions runner) is mapped onto this
// workspace's output/ dir, where the same file lives in this checkout.
func LocalPath(workspace, stored string) string {
	if stored == "" {
		return ""
	}
	if !filepath.IsAbs(stored) {
		return filepath.Join(workspace, filepath.FromSlash(stored))
	}
	if _, err := os.Stat(stored); err == nil {
		return stored
	}
	slash := filepath.ToSlash(stored)
	if i := strings.LastIndex(slash, "/output/"); i >= 0 {
		local := filepath.Join(workspace, filepath.FromSlash(slash[i+1:]))
		if _, err := os.Stat(local); err == nil {
			return local
		}
	}
	return stored
}

// ResultFile is the run's canonical result file in workspace (see LocalPath),
// or "" when the run recorded none.
func (r *Record) ResultFile(workspace string) string {
	return LocalPath(workspace, r.ResultPath)
}

// WriteFileAtomic writes data to path via a temp file in the same directory
// followed by an atomic rename, so a crash mid-write never leaves a truncated
// or corrupt state file. The temp name is prefixed with a dot so directory
// listers that filter by suffix (List, cron load) ignore any stray remnant.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func (s *Store) Load(id string) (*Record, error) {
	if !validID(id) {
		return nil, fmt.Errorf("invalid run id %q", id)
	}
	raw, err := os.ReadFile(s.Path(id))
	if os.IsNotExist(err) {
		if archived, aerr := os.ReadFile(s.archivePath(id)); aerr == nil {
			raw, err = archived, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, badRecordError(s.Path(id), err)
	}
	return &r, nil
}

// badRecordError names the file a run record failed to decode from, so a
// truncated or garbled record is not just "unexpected end of JSON input".
func badRecordError(path string, err error) error {
	return fmt.Errorf("run record %s is unreadable (%w); restore it from git or delete it", path, err)
}

// BadRecordsWarning is one plain line naming the run records ListWithErrors
// could not decode, for the footer of a listing (aeon status, usage) and
// doctor, or "" when there are none. A corrupt record used to drop its run
// from every listing without a word.
func (s *Store) BadRecordsWarning(bad []BadRecord) string {
	if len(bad) == 0 {
		return ""
	}
	parts := make([]string, 0, len(bad))
	for i, b := range bad {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("and %d more", len(bad)-3))
			break
		}
		rel, err := filepath.Rel(s.Root, s.Path(b.ID))
		if err != nil {
			rel = s.Path(b.ID)
		}
		parts = append(parts, fmt.Sprintf("%s (%v)", filepath.ToSlash(rel), b.Err))
	}
	return fmt.Sprintf("%d run record(s) could not be read and are left out: %s; restore them from git or delete them", len(bad), strings.Join(parts, ", "))
}

// Resolve finds the run an operator named on the command line: the exact id
// first, else the one run whose hash tail is what was typed (the short id the
// TUI shows), else the one run whose id or tail starts with it, so a copied
// short form still works. An ambiguous prefix and an unknown id are errors
// that say what to do next. Engine callers keep Load, which never guesses.
func (s *Store) Resolve(id string) (*Record, error) {
	r, err := s.Load(id)
	if err == nil || !os.IsNotExist(err) {
		return r, err
	}
	ents, err := os.ReadDir(s.EventsDir())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	// The TUI shows a run by its hash tail (f9bd7b): a whole tail wins, else a
	// prefix of the full id or of the tail.
	var exact, matches []string
	for _, e := range ents {
		name := e.Name()
		// A dot name is a WriteFileAtomic temp file, never a run.
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		run := strings.TrimSuffix(name, ".json")
		tail := run
		if i := strings.LastIndex(run, "_"); i >= 0 {
			tail = run[i+1:]
		}
		switch {
		case tail == id:
			exact = append(exact, run)
		case strings.HasPrefix(run, id) || strings.HasPrefix(tail, id):
			matches = append(matches, run)
		}
	}
	if len(exact) > 0 {
		matches = exact
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no run %q (list runs: aeon status)", id)
	case 1:
		return s.Load(matches[0])
	}
	return nil, fmt.Errorf("run %q matches %d runs; give more of the id (list runs: aeon status)", id, len(matches))
}

// BadRecord is a ledger file that failed to decode. Surfacing it lets a reader
// tell a corrupt ledger from an empty one instead of silently dropping the run.
type BadRecord struct {
	ID  string
	Err error
}

// ListWithErrors returns every record that decodes cleanly (newest-first) plus one
// BadRecord per file that failed to load. A single corrupt file no longer hides the
// rest of the run history: the caller keeps the valid records and can surface the
// bad ones. List stays the lossy wrapper for the many callers that only need clean
// records and must not fail closed on one bad file.
//
// Records Compact archived are not listed (see ListAll). Each record is decoded
// once and kept while its file is unchanged (recordCache), so repeated listings
// in one run cost a directory read and a stat per record.
func (s *Store) ListWithErrors() ([]*Record, []BadRecord, error) {
	out, bad, err := listDir(s.EventsDir())
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, bad, nil
}

// listDir decodes every record file in dir, unsorted.
func listDir(dir string) ([]*Record, []BadRecord, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var out []*Record
	var bad []BadRecord
	present := make(map[string]bool, len(ents))
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !validID(id) {
			bad = append(bad, BadRecord{ID: id, Err: fmt.Errorf("invalid run id %q", id)})
			continue
		}
		info, err := e.Info()
		if err != nil {
			if !os.IsNotExist(err) {
				bad = append(bad, BadRecord{ID: id, Err: err})
			}
			continue
		}
		present[name] = true
		r, err := loadCached(dir, name, info)
		if err != nil {
			bad = append(bad, BadRecord{ID: id, Err: err})
			continue
		}
		out = append(out, r)
	}
	forgetMissing(dir, present)
	return out, bad, nil
}

func (s *Store) List() ([]*Record, error) {
	recs, _, err := s.ListWithErrors()
	return recs, err
}

// PeekCron reads the cron rollup for display only: a missing file is empty,
// and one that does not parse is an error, never rebuilt here (LoadCron
// rewrites it), so a read-only command such as doctor or `aeon skills`
// changes nothing on disk.
func (s *Store) PeekCron() (map[string]CronEntry, error) {
	m, _, err := s.readCron()
	return m, err
}

// ErrCronUnparseable wraps the error for a cron-state.json that exists but is
// not valid JSON, the one case LoadCron rebuilds.
var ErrCronUnparseable = errors.New("cron-state is not valid JSON")

// LoadCron returns the cron rollup. A file that does not parse (git conflict
// markers from a bad merge, an empty or truncated write) is derived state, so
// it is rebuilt from the run records rather than failing every caller: the
// error used to stop run-due and every run before any skill started.
func (s *Store) LoadCron() (map[string]CronEntry, error) {
	m, raw, err := s.readCron()
	if err == nil {
		return m, nil
	}
	if raw == nil {
		return nil, err
	}
	if err := s.healCron(raw, err); err != nil {
		return nil, err
	}
	m, _, err = s.readCron()
	return m, err
}

// CheckCron reports why cron-state.json cannot be parsed, or nil when it is
// absent or valid. It never rewrites the file, so doctor can diagnose a file
// that LoadCron would rebuild.
func (s *Store) CheckCron() error {
	_, _, err := s.readCron()
	return err
}

// readCron returns raw only when the file was read but did not parse, which is
// the one failure LoadCron repairs.
func (s *Store) readCron() (map[string]CronEntry, []byte, error) {
	raw, err := os.ReadFile(s.CronPath())
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]CronEntry{}, nil, nil
		}
		return nil, nil, err
	}
	var m map[string]CronEntry
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, raw, fmt.Errorf("%s: %w: %v", s.CronPath(), ErrCronUnparseable, err)
	}
	if m == nil {
		m = map[string]CronEntry{}
	}
	return m, nil, nil
}

// healCron keeps the unparseable bytes, then regenerates the file from the
// ledger. The copy goes under .aeon, which scope never records and git
// ignores, so it can neither be reverted as a stray write nor published. If
// the copy cannot be written the file is left alone: nothing is overwritten
// without being kept.
func (s *Store) healCron(raw []byte, parseErr error) error {
	dir := filepath.Join(s.Root, ".aeon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%w (keeping a copy failed: %v)", parseErr, err)
	}
	keep := filepath.Join(dir, "cron-state.corrupt-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json")
	if err := WriteFileAtomic(keep, raw, 0o644); err != nil {
		return fmt.Errorf("%w (keeping a copy failed: %v)", parseErr, err)
	}
	if err := s.RebuildCron(); err != nil {
		return fmt.Errorf("%w (rebuild from run records failed: %v)", parseErr, err)
	}
	fmt.Fprintf(os.Stderr, "aeon: %s did not parse (%v); rebuilt it from the run records, unparseable copy kept at %s\n", s.CronPath(), parseErr, keep)
	return nil
}

func (s *Store) TouchCron(skill string, rec *Record) error {
	m, err := s.LoadCron()
	if err != nil {
		return err
	}
	m[skill] = applyCronEntry(m[skill], rec)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.CronPath(), append(raw, '\n'), 0o644)
}

// EngineLogMarker ends the heading of the entry the engine appends to
// memory/logs/<date>.md for each run, so the scorer and a reader can tell it
// from an entry the skill wrote itself.
const EngineLogMarker = "<!-- engine -->"

// EngineLogEntry is the engine's daily log entry for a finished run. status is
// the run's real outcome: completed, failed or skipped.
func EngineLogEntry(skill, runID, status string) string {
	return fmt.Sprintf("\n### %s %s\n- run_id: %s\n- status: %s\n", skill, EngineLogMarker, runID, status)
}

// TickBudgetPrefix starts the error of a run deferred because the Actions job
// had too little time left to start it (runner.DeferForBudget). It never
// started and stays due, so the cron rollup leaves it out entirely.
const TickBudgetPrefix = "tick budget:"

// IsTickDeferral reports whether rec is a tick-budget deferral.
func IsTickDeferral(rec *Record) bool {
	return rec != nil && strings.HasPrefix(rec.Error, TickBudgetPrefix)
}

// InterruptedPrefix starts the error of a run the operator or host stopped
// (SIGTERM from a restart, a cancelled job). It is not the skill's failure.
const InterruptedPrefix = "interrupted:"

// CircuitOpenPrefix starts the error of an event run skipped because the
// circuit breaker has paused its skill (runner.Run). The scheduler never starts
// a paused skill; an event that names it is recorded as this skip instead.
const CircuitOpenPrefix = "circuit open:"

// IsPolicySkip reports whether a run's error records a deliberate skip, or a
// limit that is the provider's rather than the skill's. Such a run is counted
// but is not a skill failure. The cron reducer and the health ranking both use
// it, so they cannot disagree.
func IsPolicySkip(errText string) bool {
	for _, p := range []string{"usage gate:", "score gate:", "maintenance disabled", "spend cap:", "provider paused:", "provider limited:", "provider auth:", "provider refused:", "skill skip:", "runtime:", "critical skill never runs unattended", "critical skill requires --confirm", CircuitOpenPrefix, InterruptedPrefix, TickBudgetPrefix} {
		if strings.HasPrefix(errText, p) {
			return true
		}
	}
	return false
}

// SlotTrigger reports whether rec was started by the scheduler for a slot it
// owns: a scheduled slot, a reactive condition or the heartbeat tick. A record
// with no trigger kind predates the field and was scheduled. Every other
// trigger (an event, a run by hand, a resume, a delegated child) runs off the
// schedule and attempts no slot.
func SlotTrigger(rec *Record) bool {
	switch rec.TriggerKind {
	case "", "schedule", "reactive", "heartbeat":
		return true
	}
	return false
}

// RefusedOffSchedule reports whether rec is a run started off the schedule
// that a policy refused before it started. runner.Run sets Deadline the moment
// a run has passed its gates, so a record without one never started. Such a
// run attempted no slot, so it must not move the skill's schedule anchors:
// the cron reducer leaves the entry exactly as it was, and the runner does not
// touch cron-state for it at dispatch (issues #579, #585).
func RefusedOffSchedule(rec *Record) bool {
	return !SlotTrigger(rec) && rec.Deadline == nil && IsPolicySkip(rec.Error)
}

// StatusSkipped is the status shown, never stored, for a run a gate refused
// before it started (NotStarted).
const StatusSkipped = "skipped"

// NotStarted reports whether rec finished without ever starting: a gate (no
// login, a missing secret, a policy) refused it, so its Error is the reason
// and nothing ran. runner.Run sets Deadline once every gate has passed.
func NotStarted(rec *Record) bool {
	return rec != nil && rec.Status == StatusCompleted && rec.Deadline == nil && rec.Error != "" &&
		rec.ActualModel == "" && len(rec.AttemptLog) == 0
}

// StatusInterrupted is the status shown, never stored, for a settled run the
// operator or host stopped mid-flight (Interrupted).
const StatusInterrupted = "interrupted"

// Interrupted reports a settled run that was stopped mid-flight: the runner
// settles it with skill_success false and an "interrupted" error (a cancelled
// context), which reads as a plain failure under the raw status.
func Interrupted(rec *Record) bool {
	if rec == nil || (rec.SkillSuccess != nil && *rec.SkillSuccess) {
		return false
	}
	switch rec.Status {
	case StatusCompleted, StatusLost, StatusPartial:
	default:
		return false
	}
	e := strings.ToLower(rec.Error)
	return strings.Contains(e, "interrupt") || strings.Contains(e, "cancel")
}

// StatusFailed is the status shown, never stored, for a run the engine
// finished whose skill did not succeed (skill_success false, not a skip).
const StatusFailed = "failed"

// DisplayStatus is rec's status for a person to read: StatusInterrupted for a
// run that was stopped, StatusSkipped for one that never started or that a
// policy skipped (a refusal, a provider limit or pause, a gate), StatusFailed
// for one that finished with skill_success false, else the stored status. The
// stored status stays completed (the engine finished the run), which the cron
// reducer and health ranking read; a refused or provider-failed run used to
// show as "completed" beside its error. The CLI and the TUI show the same
// word, and `aeon run --json` / `aeon status <id>` print it as
// display_status.
func DisplayStatus(rec *Record) string {
	if Interrupted(rec) {
		return StatusInterrupted
	}
	if NotStarted(rec) {
		return StatusSkipped
	}
	if rec.Status == StatusCompleted && rec.SkillSuccess != nil && !*rec.SkillSuccess {
		if IsPolicySkip(rec.Error) {
			return StatusSkipped
		}
		return StatusFailed
	}
	return rec.Status
}

// applyCronEntry folds one record into a skill's cron entry. TouchCron uses it
// live at each lifecycle transition; RebuildCron replays the whole ledger
// through it so a regenerated cron-state matches accumulated state exactly.
// Keeping both paths on one reducer is what makes the rebuild lossless: the
// counters, ok-definition, and policy-skip classification cannot drift apart.
//
// Runs are ordered by dispatch: cronStamp, then run ID. LastDispatch is the
// dispatch stamp of the newest run applied, so it is also the ordering mark. A
// record older than that is stale: a stuck run reconciled after a newer run
// already started, or a late re-touch of an old run. Its outcome still counts
// toward the totals once, but it never overwrites LastRunID, LastStatus,
// LastDispatch, LastSuccess, LastFailed or ConsecutiveFails, which describe the
// newest run only. A failed run the operator started by hand counts in the
// totals but not in the streak (MovesCircuit).
//
// A run started off the schedule (SlotTrigger false) that a policy refused
// before it started is left out entirely (RefusedOffSchedule): it would move
// LastDispatch past a missed slot and drop it from catch-up. Once such a run
// has started it folds in like any other, except that its policy skip (a
// provider limit, a declared skip) never stamps LastPolicySkip: only the
// scheduler's own runs use up a run_latest_only slot.
func applyCronEntry(e CronEntry, rec *Record) CronEntry {
	if IsTickDeferral(rec) {
		// Never dispatched: moving LastDispatch would drop the skill from the
		// due list it was left on for the next tick.
		return e
	}
	if RefusedOffSchedule(rec) {
		// Never started and attempted no slot: the schedule anchors, the
		// ordering mark and the totals stay as they were.
		return e
	}
	same := e.LastRunID == rec.ID
	stale := !same && cronOlder(rec, e)
	alreadyDone := same && cronTerminal(e.LastStatus)
	done := rec.UpdatedAt
	if rec.CompletedAt != nil {
		done = *rec.CompletedAt
	}
	if stale {
		// Terminal touches arrive in completion order, so a stale record whose
		// completion is not after the newest one counted was already counted
		// (a re-touch after it finished).
		alreadyDone = e.LastCompleted != nil && !done.After(*e.LastCompleted)
	} else {
		stamp := cronStamp(rec)
		e.LastRunID = rec.ID
		e.LastStatus = rec.Status
		e.LastDispatch = &stamp
	}
	if !cronTerminal(rec.Status) || alreadyDone {
		return e
	}
	if e.LastCompleted == nil || done.After(*e.LastCompleted) {
		e.LastCompleted = &done
	}
	e.TotalRuns++
	circuit := MovesCircuit(rec)
	if rec.Status == StatusLost || rec.Status == StatusPartial {
		e.TotalFailures++
		if !stale && circuit {
			e.ConsecutiveFails++
			e.LastFailed = &done
		}
		return e
	}
	ok := rec.Succeeded()
	switch {
	case IsPolicySkip(rec.Error):
		// policy skip: counted, not a circuit failure. A provider rate limit
		// or paused provider is the provider's state, not the skill's. It
		// still uses up the slot it was dispatched for, unless the run was
		// interrupted, which should retry. A run started off the schedule
		// attempted no slot, so it uses none up.
		if !stale && SlotTrigger(rec) && !strings.HasPrefix(rec.Error, InterruptedPrefix) {
			stamp := cronStamp(rec)
			e.LastPolicySkip = &stamp
		}
	case ok:
		e.TotalSuccess++
		if !stale {
			e.ConsecutiveFails = 0
			e.LastSuccess = &done
		}
	default:
		e.TotalFailures++
		if !stale && circuit {
			e.ConsecutiveFails++
			e.LastFailed = &done
		}
	}
	return e
}

// cronTerminal reports whether a status is a finished run's outcome.
func cronTerminal(status string) bool {
	return status == StatusCompleted || status == StatusLost || status == StatusPartial
}

// cronStamp is a record's dispatch time: its creation, which never changes over
// the record's life. A record with no creation time falls back to its last
// update.
func cronStamp(rec *Record) time.Time {
	if !rec.CreatedAt.IsZero() {
		return rec.CreatedAt
	}
	return rec.UpdatedAt
}

// cronOlder reports whether rec was dispatched before the newest run already
// applied to e. An entry with no dispatch stamp has nothing to order against,
// so rec counts as newer.
func cronOlder(rec *Record, e CronEntry) bool {
	if e.LastDispatch == nil {
		return false
	}
	stamp := cronStamp(rec)
	if !stamp.Equal(*e.LastDispatch) {
		return stamp.Before(*e.LastDispatch)
	}
	return rec.ID < e.LastRunID
}

// RebuildCron regenerates cron-state.json by folding the entire event ledger
// through the same reducer TouchCron uses. It lets a diverged workspace rebuild
// the derived cron rollup from the immutable per-run records instead of
// git-merging it, so a bidirectional sync converges without a manual conflict
// resolution.
//
// The live path touches each run at dispatch (its creation) and again when it
// finishes (its completion). A record keeps only its final state, so the
// rebuild replays both moments for every record in time order, as the live path
// saw them: a dispatched copy at the creation stamp, then the record as stored
// at its completion (or its last update, for a run still in flight). Folding
// only the final state lost LastDispatch for every finished run and applied
// overlapping runs in the wrong order. Each `aeon circuit reset` is
// replayed at its own time too, after any run step at the same instant.
//
// The dispatched copy keeps the record's final Error and Deadline, so a run
// started off the schedule that a gate refused (RefusedOffSchedule) is left
// out at both steps, as the live path never touched cron-state for it.
func (s *Store) RebuildCron() error {
	recs, _, err := s.ListAll()
	if err != nil {
		return err
	}
	resets, err := s.CircuitResets()
	if err != nil {
		return err
	}
	type step struct {
		at    time.Time
		final bool
		rec   *Record
		reset *CircuitReset
	}
	steps := make([]step, 0, 2*len(recs))
	for _, rec := range recs {
		stamp := cronStamp(rec)
		d := *rec
		d.Status = StatusDispatched
		d.CompletedAt = nil
		steps = append(steps, step{at: stamp, rec: &d})
		at := rec.UpdatedAt
		if cronTerminal(rec.Status) && rec.CompletedAt != nil {
			at = *rec.CompletedAt
		}
		if at.Before(stamp) {
			at = stamp
		}
		steps = append(steps, step{at: at, final: true, rec: rec})
	}
	for i := range resets {
		steps = append(steps, step{at: resets[i].At, reset: &resets[i]})
	}
	sort.SliceStable(steps, func(i, j int) bool {
		a, b := steps[i], steps[j]
		if !a.at.Equal(b.at) {
			return a.at.Before(b.at)
		}
		if (a.reset == nil) != (b.reset == nil) {
			return b.reset != nil
		}
		if a.reset != nil {
			return false
		}
		if sa, sb := cronStamp(a.rec), cronStamp(b.rec); !sa.Equal(sb) {
			return sa.Before(sb)
		}
		if a.rec.ID != b.rec.ID {
			return a.rec.ID < b.rec.ID
		}
		return !a.final && b.final
	})
	m := map[string]CronEntry{}
	for _, st := range steps {
		if st.reset != nil {
			if e, ok := m[st.reset.Skill]; ok {
				m[st.reset.Skill] = applyCircuitReset(e)
			}
			continue
		}
		m[st.rec.Skill] = applyCronEntry(m[st.rec.Skill], st.rec)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.CronPath(), append(raw, '\n'), 0o644)
}

func (s *Store) ByIdempotency(key string) (*Record, error) {
	if key == "" {
		return nil, nil
	}
	list, err := s.List()
	if err != nil {
		// The caller uses this to decide whether a twin run already exists. A
		// swallowed listing error would report "no twin" and let a duplicate run
		// dispatch; surface it so the caller can defer and retry instead.
		return nil, err
	}
	for _, rec := range list {
		if rec == nil || rec.IdempotencyKey != key {
			continue
		}
		switch rec.Status {
		case StatusRunning, StatusDispatched, StatusAcknowledged:
			return rec, nil
		case StatusPartial:
			// A run that died mid-engine may have landed a side effect, so it
			// keeps its slot: replaying the slot could duplicate that effect. An
			// operator resolves it by hand (see StatusPartial). A lost run does
			// not occupy its slot; it never entered the engine and is safe to
			// re-dispatch.
			return rec, nil
		case StatusCompleted:
			if rec.SkillSuccess != nil && *rec.SkillSuccess {
				return rec, nil
			}
		}
	}
	return nil, nil
}

func Bool(v bool) *bool { return &v }

// Succeeded reports whether the run's skill did its job: it finished, the skill
// said it succeeded and it stayed inside its write scope. A record with no
// verdict yet did not succeed. Status completed only means the engine finished
// the run, not that the skill's work holds.
func (r *Record) Succeeded() bool {
	return r.SkillSuccess != nil && *r.SkillSuccess && (r.ScopeOK == nil || *r.ScopeOK)
}

// Cost bases for [scheduler] cost_cap_basis: what a daily cost cap counts.
const (
	// CostBilled counts only what an API key paid for. A run on a subscription
	// login costs nothing per token, so its list-price estimate is left out.
	CostBilled = "billed"
	// CostList counts every run at list price, subscription runs included.
	CostList = "list"
)

// SpendSince sums the dollar cost of every run completed at or after t, its
// scorer's included, on basis (CostBilled or CostList). It is the basis for
// the scheduler's hard daily spend cap: once today's spend reaches the cap,
// scheduled work stops. A run whose cost omp did not report carries the
// runner's conservative estimate (pricing.Apply), so it still counts; only a
// run that never invoked a model (a skip) adds zero.
func SpendSince(recs []*Record, t time.Time, basis string) float64 {
	var sum float64
	for _, r := range recs {
		if r == nil || r.CompletedAt == nil || r.CompletedAt.Before(t) {
			continue
		}
		sum += r.CapCostUSD(basis)
	}
	return sum
}

// CapCostUSD is what the run counts toward a daily cost cap on basis: its
// whole cost at list price (CostList), or by default only what an API key
// paid for (BilledCostUSD).
func (r *Record) CapCostUSD(basis string) float64 {
	if basis == CostList {
		return r.TotalCostUSD()
	}
	return r.BilledCostUSD()
}

// BilledCostUSD is the part of TotalCostUSD an API key paid for: every attempt
// and the scorer, less those on a subscription login. A record written before
// billing was recorded counts in full.
func (r *Record) BilledCostUSD() float64 {
	// Usage includes the nested runs' spend; their billed part is their own
	// (NestedRun.Billed), so take them out before pricing the run's attempts.
	var nestedCost, nestedBilled float64
	for _, n := range r.NestedRuns {
		nestedCost += n.Usage.CostUSD
		nestedBilled += n.Billed()
	}
	c := max(r.Usage.CostUSD-nestedCost, 0)
	if len(r.AttemptLog) > 0 {
		metered := false
		var billed float64
		for _, a := range r.AttemptLog {
			if a.Usage == nil {
				continue
			}
			metered = true
			if a.Billing != BillingSubscription {
				billed += a.Usage.CostUSD
			}
		}
		switch {
		case metered:
			c = billed
		case r.attemptsOnSubscription():
			c = 0
		}
	}
	c += nestedBilled
	if r.ScoreUsage != nil && r.ScoreBilling != BillingSubscription {
		c += r.ScoreUsage.CostUSD
	}
	return c
}

// OnSubscription reports whether every attempt of the run, and every nested
// run it started, ran on a subscription login, so its cost is a list-price
// estimate nobody was charged.
func (r *Record) OnSubscription() bool {
	if !r.attemptsOnSubscription() {
		return false
	}
	for _, n := range r.NestedRuns {
		if n.Billed() > 0 {
			return false
		}
	}
	return true
}

// attemptsOnSubscription reports whether the run's own attempts all ran on a
// subscription login.
func (r *Record) attemptsOnSubscription() bool {
	if len(r.AttemptLog) == 0 {
		return false
	}
	for _, a := range r.AttemptLog {
		if a.Billing != BillingSubscription {
			return false
		}
	}
	return true
}

// TotalCostUSD is everything the run cost: its own model calls plus the
// scorer's.
func (r *Record) TotalCostUSD() float64 {
	c := r.Usage.CostUSD
	if r.ScoreUsage != nil {
		c += r.ScoreUsage.CostUSD
	}
	return c
}

// HashResult returns the content address of a canonical result: sha256 over the
// exact bytes written to the result file, prefixed by algorithm. Storing it on
// the record lets a later read refuse a result whose bytes no longer match
// (tamper or corruption between run and publish).
func HashResult(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
