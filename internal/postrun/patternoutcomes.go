package postrun

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// PatternOutcomesV1 holds a run's pattern-learning outcomes to the engine's own
// record. The skill writes them with a script it runs itself, so the script's
// run-id check is only a guard against mistakes. This check runs in the engine,
// after the run. It never fails the scan: a bad outcome log, or any write under
// the skill's security-patterns output that is not this run's own log, is
// quarantined on its own (UnbackedPatternPaths), so the ledger, coverage and
// drafts the run earned survive while nothing unverifiable reaches the shared
// library an operator later merges. It rejects a line for another run, a
// retrieval or outcome for a pattern the library does not hold or at a stale
// version, an outcome with no retrieval in this run, a helped or missed-known
// outcome whose evidence is not a confirmed finding in the run's ledger, and a
// candidate that is not a finding in the run's ledger. Next to the log, the run
// directory may hold the candidate records `patterns.py ingest` writes after a
// completed pass (<id>.json); each is kept only when it is an unreviewed
// candidate built by ingest from a confirmed finding in the run's ledger
// (candidateRecordProblem).
const PatternOutcomesV1 = "pattern-outcomes-v1"

type patternEvent struct {
	EventID        string `json:"event_id"`
	Kind           string `json:"kind"`
	PatternID      string `json:"pattern_id"`
	PatternVersion int    `json:"pattern_version"`
	Signature      string `json:"signature_sha256"`
	Result         string `json:"result"`
	RunID          string `json:"run_id"`
	Repo           string `json:"repo"`
	Commit         string `json:"commit"`
	Evidence       string `json:"evidence"`
	Candidate      string `json:"candidate"`
	RetrievedEvent string `json:"retrieved_event"`
}

// patternOutcomeResults are the results a verifier-backed outcome may carry.
var patternOutcomeResults = []string{"helped", "false-positive", "missed-known", "no-effect"}

// UnbackedPatternPaths returns the run's pattern-output paths the engine cannot
// back and the caller must quarantine: the run's own outcome log when any line
// fails the contract, a candidate record in the run's own directory that ingest
// could not have built from the run's ledger, and any other changed path under
// the skill's security-patterns output, since a run writes only its own
// directory there. The run's own directory, when it is a real directory, is not
// itself quarantined; a file or symlink bearing its name is. The log and each
// record must be regular files: a symlink is quarantined whatever its target
// holds. It runs on a successful and a failed run alike; a failed run still
// wrote whatever it wrote. The error carries why each path was rejected, for
// the caller's note; a run whose pattern output is all backed gets none.
func UnbackedPatternPaths(names []string, ctx Context) ([]string, error) {
	if !slices.Contains(names, PatternOutcomesV1) {
		return nil, nil
	}
	skill, err := runSkill(ctx)
	if err != nil {
		return nil, err
	}
	base := path.Join("output", skill, "security-patterns")
	ownDir := path.Join(base, ctx.RunID)
	ownLog := path.Join(ownDir, "outcomes.jsonl")
	if strings.HasPrefix(strings.TrimSpace(ctx.Var), shadowPrefix) {
		return shadowPatternPaths(base, ctx)
	}
	var unbacked, stray, reasons []string
	var ledger *candidateLedger
	for _, c := range ctx.Changed {
		if !strings.HasPrefix(c, base+"/") || c == ownLog {
			continue
		}
		// The scope diff lists the run's own new directory next to the files in
		// it. It is the place the run is meant to write, not a stray write, and
		// reverting it would take the log and records inside along with it; each
		// of those is judged on its own below.
		if ctx.RunID != "" && c == ownDir && isRealDir(ctx.Workspace, c) {
			continue
		}
		if ctx.RunID != "" && path.Dir(c) == ownDir && strings.HasSuffix(c, ".json") {
			if ledger == nil {
				ledger = loadCandidateLedger(ctx.Workspace)
			}
			problem := candidateRecordProblem(ctx.Workspace, c, ledger)
			if problem == "" {
				continue
			}
			reasons = append(reasons, c+": "+problem)
		} else {
			stray = append(stray, c)
		}
		unbacked = append(unbacked, c)
	}
	if slices.Contains(ctx.Changed, ownLog) {
		if problems := patternLogProblems(ctx.Workspace, ownLog, ctx.RunID); len(problems) > 0 {
			unbacked = append(unbacked, ownLog)
			reasons = append([]string{fmt.Sprintf("%s: %d bad line(s), first: %s", ownLog, len(problems), problems[0])}, reasons...)
		}
	}
	if len(stray) > 0 {
		reasons = append(reasons, fmt.Sprintf("writes under %s that are not this run's log or candidate records: %s", base, strings.Join(stray, ", ")))
	}
	var retErr error
	if len(reasons) > 0 {
		retErr = fmt.Errorf("%s", strings.Join(reasons, "; "))
	}
	slices.Sort(unbacked)
	return slices.Compact(unbacked), retErr
}

// shadowPatternPaths holds a shadow run to the contract that it records nothing
// in the pattern library: it writes no ledger rows and no outcome, so a log line
// or candidate record it leaves has no backing and is quarantined, whatever it
// says. The run's own report and evidence are not under this directory.
func shadowPatternPaths(base string, ctx Context) ([]string, error) {
	var unbacked []string
	for _, c := range ctx.Changed {
		if strings.HasPrefix(c, base+"/") {
			unbacked = append(unbacked, c)
		}
	}
	if len(unbacked) == 0 {
		return nil, nil
	}
	slices.Sort(unbacked)
	unbacked = slices.Compact(unbacked)
	return unbacked, fmt.Errorf("a shadow run records no pattern outcomes, so these are unbacked: %s", strings.Join(unbacked, ", "))
}

// patternIDRe is the library id shape patterns.py enforces (ID_RE).
var patternIDRe = regexp.MustCompile(`^sp-[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Ingest's own history notes (patterns.py ingest): a record whose history holds
// any other change was edited by something else.
const (
	ingestCreated  = "candidate created by ingest"
	ingestExtended = "evidence or counterexamples added by ingest"
)

type candidateLedger struct {
	confirmed map[string]bool
	err       error
}

func loadCandidateLedger(workspace string) *candidateLedger {
	rows, _, err := ledgerFingerprints(filepath.Join(workspace, filepath.FromSlash(ledgerPath)))
	// ingest strips the fingerprint it links (patterns.py _text), so match it the same way.
	confirmed := map[string]bool{}
	for fp := range rows {
		confirmed[strings.TrimSpace(fp)] = true
	}
	return &candidateLedger{confirmed: confirmed, err: err}
}

type candidateRecord struct {
	ID         string `json:"id"`
	Version    int    `json:"version"`
	Status     string `json:"status"`
	Validation struct {
		Status string `json:"status"`
	} `json:"validation"`
	Evidence []struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	} `json:"evidence"`
	Outcomes []json.RawMessage `json:"outcomes"`
	History  []struct {
		Change string `json:"change"`
	} `json:"history"`
	Signature json.RawMessage `json:"signature"`
	Samples   json.RawMessage `json:"samples"`
}

// candidateRecordProblem says why a record in the run's directory is not one
// `patterns.py ingest` built from this run's ledger, or "" when it is. Ingest
// writes only unreviewed candidates (status candidate, validation unvalidated,
// no outcomes, signature or samples) whose evidence is ledger links to
// confirmed rows plus variant links seeded from them, with only its own history
// notes. A record that claims more (a promotion, an outcome, a signature that
// would make it a retrievable lead, evidence the ledger does not hold) never
// came from ingest and must not reach the operator's merge.
func candidateRecordProblem(workspace, rel string, ledger *candidateLedger) string {
	id := strings.TrimSuffix(path.Base(rel), ".json")
	if !patternIDRe.MatchString(id) {
		return fmt.Sprintf("file name %q is not a pattern id", path.Base(rel))
	}
	// readRegular does not follow a link: a record linked to a file elsewhere
	// could be rewritten after this check and still reach the operator's merge.
	raw, _, err := readRegular(filepath.Join(workspace, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Sprintf("cannot read the record: %v", err)
	}
	var rec candidateRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Sprintf("not a pattern record: %v", err)
	}
	switch {
	case rec.ID != id:
		return fmt.Sprintf("record id %q does not match its file name", rec.ID)
	case rec.Version < 1:
		return "version must be at least 1"
	case rec.Status != "candidate":
		return fmt.Sprintf("status %q: a scan only writes candidates", rec.Status)
	case rec.Validation.Status != "unvalidated":
		return fmt.Sprintf("validation %q: a scan never validates a pattern", rec.Validation.Status)
	case len(rec.Outcomes) > 0:
		return "holds outcomes: a scan records outcomes only in its outcome log"
	case !jsonAbsent(rec.Signature) || !jsonAbsent(rec.Samples):
		return "holds a signature or samples, which ingest never writes"
	case len(rec.History) == 0 || rec.History[0].Change != ingestCreated:
		return "history does not start with ingest creating the candidate"
	}
	for _, h := range rec.History[1:] {
		if h.Change != ingestExtended {
			return fmt.Sprintf("history holds a change ingest does not make: %q", h.Change)
		}
	}
	if ledger.err != nil {
		return ledger.err.Error()
	}
	backed := false
	for _, e := range rec.Evidence {
		switch e.Kind {
		case "ledger":
			fp, ok := strings.CutPrefix(e.Ref, "findings-ledger:")
			if !ok || !ledger.confirmed[fp] {
				return fmt.Sprintf("evidence %q is not a confirmed finding in the run's ledger", e.Ref)
			}
			backed = true
		case "variant-candidate":
			if !strings.HasPrefix(e.Ref, "variant-candidates:") {
				return fmt.Sprintf("variant evidence %q is not a variant-candidates link", e.Ref)
			}
		default:
			return fmt.Sprintf("evidence kind %q is not one ingest writes", e.Kind)
		}
	}
	if !backed {
		return "no evidence links a confirmed finding in the run's ledger"
	}
	return ""
}

func jsonAbsent(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// isRealDir reports whether rel is a directory in the workspace, not a file or
// a symlink that only bears the run directory's name.
func isRealDir(workspace, rel string) bool {
	info, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel)))
	return err == nil && info.IsDir()
}

func patternLogProblems(workspace, rel, runID string) []string {
	events, err := readPatternEvents(filepath.Join(workspace, filepath.FromSlash(rel)))
	if err != nil {
		return []string{err.Error()}
	}
	confirmed, inLedger, err := ledgerFingerprints(filepath.Join(workspace, filepath.FromSlash(ledgerPath)))
	if err != nil {
		return []string{err.Error()}
	}
	versions := map[string]int{}
	retrieved := map[string]bool{}
	for _, e := range events {
		if e.RunID != runID {
			return []string{fmt.Sprintf("holds a line for run %q, not %s", e.RunID, runID)}
		}
		if e.Kind == "retrieved" {
			retrieved[retrievalKey(e)] = true
		}
	}
	var problems []string
	for _, e := range events {
		if p := patternEventProblem(workspace, e, retrieved, confirmed, inLedger, versions); p != "" {
			problems = append(problems, p)
		}
	}
	return problems
}

func patternEventProblem(workspace string, e patternEvent, retrieved, confirmed, inLedger map[string]bool, versions map[string]int) string {
	if e.PatternID == "" || strings.ContainsAny(e.PatternID, `/\`) || e.PatternID == "." || e.PatternID == ".." {
		return fmt.Sprintf("pattern id %q is not a library id", e.PatternID)
	}
	switch e.Kind {
	case "retrieved", "outcome":
	default:
		return fmt.Sprintf("unknown event kind %q", e.Kind)
	}
	current, ok := patternVersion(workspace, e.PatternID, versions)
	if !ok {
		return fmt.Sprintf("pattern %s is not in the library", e.PatternID)
	}
	if e.PatternVersion != current {
		return fmt.Sprintf("%s event is for version %d, the library holds version %d", e.PatternID, e.PatternVersion, current)
	}
	if e.Kind == "retrieved" {
		return ""
	}
	if !slices.Contains(patternOutcomeResults, e.Result) {
		return fmt.Sprintf("result %q is not an outcome", e.Result)
	}
	if e.Result != "missed-known" && !retrieved[retrievalKey(e)] {
		return fmt.Sprintf("%s v%d was judged without a retrieval in this run", e.PatternID, e.PatternVersion)
	}
	if e.Result == "helped" || e.Result == "missed-known" {
		if !confirmed[e.Evidence] {
			return fmt.Sprintf("%s outcome cites evidence %q, which is not a confirmed finding in the run's ledger", e.Result, e.Evidence)
		}
	}
	if e.Candidate != "" && !inLedger[e.Candidate] {
		return fmt.Sprintf("candidate %q is not a finding in the run's ledger", e.Candidate)
	}
	return ""
}

// patternVersion returns the library pattern's current version, memoising reads.
// ok is false when the pattern file is absent or unreadable.
func patternVersion(workspace, id string, cache map[string]int) (int, bool) {
	if v, seen := cache[id]; seen {
		return v, v >= 0
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "memory", "security-patterns", id+".json"))
	if err != nil {
		cache[id] = -1
		return 0, false
	}
	var pat struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &pat); err != nil {
		cache[id] = -1
		return 0, false
	}
	cache[id] = pat.Version
	return pat.Version, true
}

func retrievalKey(e patternEvent) string {
	return fmt.Sprintf("%s|%d|%s|%s|%s|%s", e.PatternID, e.PatternVersion, e.RunID, e.Repo, e.Commit, e.Signature)
}

// readPatternEvents reads the run's outcome log, which must be a regular file:
// a log linked to a file elsewhere could be rewritten after this check, and the
// operator's merge would follow the link.
func readPatternEvents(file string) ([]patternEvent, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read the run's outcome log: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the run's outcome log is not a regular file")
	}
	fh, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read the run's outcome log: %w", err)
	}
	defer fh.Close()
	var events []patternEvent
	scanner := bufio.NewScanner(fh)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for line := 1; scanner.Scan(); line++ {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var e patternEvent
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("outcome log line %d is not a pattern event: %w", line, err)
		}
		events = append(events, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("cannot read the run's outcome log: %w", err)
	}
	return events, nil
}

// ledgerFingerprints returns two sets from the findings ledger: the fingerprints
// of confirmed rows, and the fingerprints of every row. helped and missed-known
// outcomes must cite a confirmed row; a candidate (a false-positive lead) may
// cite a rejected one, so it only has to be in the ledger.
func ledgerFingerprints(file string) (confirmed, all map[string]bool, err error) {
	confirmed, all = map[string]bool{}, map[string]bool{}
	raw, rerr := os.ReadFile(file)
	if os.IsNotExist(rerr) {
		return confirmed, all, nil
	}
	if rerr != nil {
		return nil, nil, fmt.Errorf("cannot read the findings ledger: %w", rerr)
	}
	var rows []struct {
		Fingerprint string `json:"fingerprint"`
		Verdict     string `json:"verdict"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, nil, fmt.Errorf("findings ledger is not a JSON list: %w", err)
	}
	for _, r := range rows {
		if r.Fingerprint == "" {
			continue
		}
		all[r.Fingerprint] = true
		if r.Verdict == "confirmed" {
			confirmed[r.Fingerprint] = true
		}
	}
	return confirmed, all, nil
}
