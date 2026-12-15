package runner

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/gitsafe"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/scope"
	"github.com/aeonfun/diel/internal/skill"
)

// A self-evolution proposal made in a deferred publish (the Actions run job,
// whose github.token only reads) is not pushed from there. The run job writes
// what the pull request should be as a PRRequest beside the proposal's files
// (memory/proposals/<run>/request.json), and the workflow's prs job, which
// runs no skill, checks it (ValidatePRRequest), pushes the branch and opens the
// pull request with its own token (OpenStagedPRs). It also merges or closes
// those pull requests on an operator's approval tap (ApproveOpened), and only
// those: OpenedPRsFile, which only that job writes, says which pull requests
// the engine opened, with the head it pushed.
const (
	PRRequestFile = "request.json"
	// OpenedPRsFile lists the pull requests the prs job opened, and the
	// requests it refused. A run job bundle that touches it is refused
	// (mayPublish), so a skill cannot add a pull request of its own to it.
	OpenedPRsFile = "memory/opened-prs.json"
)

// Limits on a staged request, checked by the prs job.
const (
	maxPRFiles     = 100
	maxPRFileBytes = 1 << 20
	maxPRBytes     = 8 << 20
	maxPRBody      = 32 << 10
	// maxPROpens bounds how many valid requests one prs job opens, so a
	// flood of staged requests cannot open a flood of pull requests in one
	// tick. maxPRRefusals bounds the requests it refuses in one tick.
	maxPROpens    = 5
	maxPRRefusals = 50
)

// ApprovalBotEnv is the prs job's approvals bot (the DIEL_APPROVAL_BOT_TOKEN
// repo secret), mapped in no other job. It sends the approval card of each
// pull request the prs job opens, with buttons signed by a key derived from
// it (approvalKey), and only its taps merge. Without it the prs job opens the
// pull request and says so; it is merged on GitHub.
const ApprovalBotEnv = "DIEL_APPROVAL_BOT_TOKEN"

// signedRefPrefix marks a signed approval button's run reference.
const signedRefPrefix = "p."

// PRRequest is a staged pull request: the branch to push, the base it was cut
// from, and the files it changes, each with the sha256 of the bytes staged
// beside it (memory/proposals/<run>/<path>).
type PRRequest struct {
	Version     int      `json:"version"`
	Run         string   `json:"run"`
	Skill       string   `json:"skill"`
	Branch      string   `json:"branch"`
	Base        string   `json:"base"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	MergeMethod string   `json:"merge_method,omitempty"`
	Files       []PRFile `json:"files"`
}

// PRFile is one path a PRRequest changes. Kind is added, modified or deleted.
type PRFile struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256,omitempty"`
}

// OpenedPR is the prs job's record of one request: the pull request it opened
// and the head it pushed, or why it did not open one.
type OpenedPR struct {
	URL     string `json:"url,omitempty"`
	Branch  string `json:"branch,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
	// MergeMethod is the skill's merge method from its skill.toml when the
	// pull request was opened; the run's record copy is not trusted.
	MergeMethod string `json:"merge_method,omitempty"`
	// Nonce binds the approval card's signed buttons to this pull request
	// and head; cleared once a decision is applied, so a tap is not replayed.
	Nonce   string    `json:"nonce,omitempty"`
	Refused string    `json:"refused,omitempty"`
	At      time.Time `json:"at"`
}

func proposalDir(workspace, runID string) string {
	return filepath.Join(workspace, "memory", "proposals", runID)
}

// stagePRRequest writes the request for a proposal the gate passed, for the
// prs job to open. The files themselves are already staged (saveProposalFiles).
func stagePRRequest(workspace, runID, skillName, title, body, method string, files []mutationFile) error {
	req := PRRequest{
		Version: 1, Run: runID, Skill: skillName, Branch: proposalBranch(runID),
		Base: currentBranch(workspace), Title: title, Body: body, MergeMethod: method,
	}
	for _, f := range files {
		if f.IsDir {
			continue
		}
		pf := PRFile{Path: f.Path, Kind: f.Kind}
		if f.Kind != "deleted" {
			pf.SHA256 = sha256Hex(f.Bytes)
		}
		req.Files = append(req.Files, pf)
	}
	b, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(proposalDir(workspace, runID), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(proposalDir(workspace, runID), PRRequestFile), append(b, '\n'), 0o644)
}

func currentBranch(workspace string) string {
	b, err := exec.Command("git", gitsafe.With("-C", workspace, "rev-parse", "--abbrev-ref", "HEAD")...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ValidatePRRequest checks a staged request against what the engine itself
// would open for a proposal, and returns its files read from the staged copies.
// base is the branch the prs job checked out, which must be the repository's
// default branch. Nothing in the request is trusted: the run job, where it
// was written, is where skills run.
//   - [maintenance] allow_prs must be on, and the run id must be one Diel
//     issues, for the skill the request names, in the directory it is in;
//   - the branch is diel/evolve-<run>, the base the default branch;
//   - every path is a clean relative path that a proposal carries
//     (scope.IsMutation: diel.toml, AGENTS.md, STRATEGY.md, soul/, skills/,
//     scripts/), never .github/ or another .git* file, never through a symlink;
//   - each staged file is a regular file whose bytes match the request's
//     sha256, within the per-file, total and count limits;
//   - the proposal passes the same structural and crystallization checks the
//     run job ran (verifyProposal, crystallizeCheck). The maintenance gate is
//     not run again: it runs repository code, which this job never does.
func ValidatePRRequest(cfg *config.File, dir string, req PRRequest, base string) ([]mutationFile, error) {
	ws := cfg.WorkspaceDir
	switch {
	case !cfg.Maintenance.AllowPRs:
		return nil, errors.New("[maintenance] allow_prs is off")
	case req.Version != 1:
		return nil, fmt.Errorf("unknown request version %d", req.Version)
	case filepath.Base(dir) != req.Run:
		return nil, fmt.Errorf("request for run %q is in %s", req.Run, filepath.Base(dir))
	}
	sk, ok := ledger.SkillFromID(req.Run)
	if !ok || sk != req.Skill {
		return nil, fmt.Errorf("run id %q is not a run of skill %q", req.Run, req.Skill)
	}
	if req.Branch != proposalBranch(req.Run) {
		return nil, fmt.Errorf("branch %q is not %s", req.Branch, proposalBranch(req.Run))
	}
	if base == "" || req.Base != base {
		return nil, fmt.Errorf("base %q is not the default branch %q", req.Base, base)
	}
	if len(req.Files) == 0 || len(req.Files) > maxPRFiles {
		return nil, fmt.Errorf("%d files, want 1 to %d", len(req.Files), maxPRFiles)
	}
	if len(req.Body) > maxPRBody {
		return nil, fmt.Errorf("body is %d bytes, over %d", len(req.Body), maxPRBody)
	}
	var files []mutationFile
	seen := map[string]bool{}
	total := 0
	for _, f := range req.Files {
		p := f.Path
		switch {
		case p == "" || p != path.Clean(p) || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") ||
			strings.ContainsAny(p, "\\\x00") || p == PRRequestFile:
			return nil, fmt.Errorf("path %q is not a clean relative path", p)
		case seen[p]:
			return nil, fmt.Errorf("path %q is listed twice", p)
		case gitControlPath(p):
			return nil, fmt.Errorf("path %q is a git control file or CI; a proposal never changes those", p)
		case !scope.IsMutation(p):
			return nil, fmt.Errorf("path %q is not one a proposal changes (diel.toml, AGENTS.md, STRATEGY.md, soul/, skills/, scripts/)", p)
		case linkOnPath(ws, p):
			return nil, fmt.Errorf("path %q goes through a symlink in the checkout", p)
		}
		seen[p] = true
		mf := mutationFile{Path: p, Kind: f.Kind}
		switch f.Kind {
		case "deleted":
		case "added", "modified":
			src := filepath.Join(dir, filepath.FromSlash(p))
			if linkOnPath(dir, p) {
				return nil, fmt.Errorf("staged %q goes through a symlink", p)
			}
			fi, err := os.Lstat(src)
			if err != nil || !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("staged %q is missing or not a regular file", p)
			}
			if fi.Size() > maxPRFileBytes {
				return nil, fmt.Errorf("staged %q is %d bytes, over %d", p, fi.Size(), maxPRFileBytes)
			}
			if total += int(fi.Size()); total > maxPRBytes {
				return nil, fmt.Errorf("the staged files are over %d bytes", maxPRBytes)
			}
			b, err := os.ReadFile(src)
			if err != nil {
				return nil, err
			}
			if sha256Hex(b) != strings.ToLower(f.SHA256) {
				return nil, fmt.Errorf("staged %q does not match its sha256 in the request", p)
			}
			mf.Bytes, mf.regular = b, true
		default:
			return nil, fmt.Errorf("path %q has kind %q", p, f.Kind)
		}
		files = append(files, mf)
	}
	if reasons := verifyProposal(ws, files); len(reasons) > 0 {
		return nil, fmt.Errorf("verify: %s", strings.Join(reasons, "; "))
	}
	if reasons := crystallizeCheck(ws, req.Run, files); len(reasons) > 0 {
		return nil, fmt.Errorf("crystallize: %s", strings.Join(reasons, "; "))
	}
	return files, nil
}

// linkOnPath reports whether root/p, or any directory on the way to it, is a
// symlink (a missing part ends the walk: what is created later is a plain file).
func linkOnPath(root, p string) bool {
	cur := root
	for _, part := range strings.Split(p, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// requestCommitNamesRun reports whether the commit that last changed run's
// request names run in its subject, the way the engine's commit for a run
// does ("diel: <skill> <run id>"). The publish job refuses a commit that
// changes memory/proposals/<run>/ without naming run (mayPublish), so a
// skill's commit cannot stage a request for another skill's run.
func requestCommitNamesRun(ws, run string) bool {
	rel := filepath.ToSlash(filepath.Join("memory", "proposals", run, PRRequestFile))
	b, err := exec.Command("git", gitsafe.With("-C", ws, "log", "-1", "--format=%s", "--", rel)...).Output()
	if err != nil {
		return false
	}
	return slices.Contains(commitRuns(strings.TrimSpace(string(b))), run)
}

// prBody is the pull request body the prs job writes: what it checked
// itself, then the run job's text, quoted and marked as not verified.
func prBody(req PRRequest, files []mutationFile, base string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Diel self-evolution proposal from skill %s.\n\nRun: %s\nBase: %s\n\n", req.Skill, req.Run, base)
	b.WriteString("Checked by the prs job, where no skill runs: the branch, the base, that every path is one a proposal changes, the sha256 of every file, size limits, and the structural checks. The maintenance gate ran in the run job and was not run again.\n\nFiles:\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- %s %s\n", f.Kind, f.Path)
	}
	b.WriteString("\nAuto-merge is off. Review the diff and merge or close.\n")
	if body := strings.TrimSpace(req.Body); body != "" {
		b.WriteString("\n<details><summary>Reported by the run job (not verified)</summary>\n\n")
		for _, l := range strings.Split(body, "\n") {
			b.WriteString("> " + l + "\n")
		}
		b.WriteString("\n</details>\n")
	}
	return b.String()
}

// LoadOpenedPRs reads OpenedPRsFile, run id to record.
func LoadOpenedPRs(workspace string) (map[string]OpenedPR, error) {
	b, err := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(OpenedPRsFile)))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]OpenedPR{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]OpenedPR{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", OpenedPRsFile, err)
	}
	return m, nil
}

func saveOpenedPRs(workspace string, m map[string]OpenedPR) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(workspace, filepath.FromSlash(OpenedPRsFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o644)
}

// PROpener is what the prs job needs from git to open staged requests: push
// a proposal branch and open its pull request, read the branch head it
// pushed, find the repository's default branch, and find and check a pull
// request an earlier attempt already opened for the branch.
type PROpener interface {
	gitpub.Proposer
	gitpub.BranchHeader
	DefaultBranch(ctx context.Context, repo string) (string, error)
	FindOpenPR(ctx context.Context, repo, branch string) (gitpub.OpenPR, bool, error)
	BranchMatches(workspace, branch, headSHA string, want map[string][]byte) error
}

// StagedPRs lists the run ids with a staged request that OpenedPRsFile does
// not name yet, oldest first, and apart the directories with a request that
// are not named for a run id at all (junk, never opened).
func StagedPRs(workspace string) (runs, junk []string, err error) {
	opened, err := LoadOpenedPRs(workspace)
	if err != nil {
		return nil, nil, err
	}
	ents, err := os.ReadDir(filepath.Join(workspace, "memory", "proposals"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, done := opened[e.Name()]; done {
			continue
		}
		if _, err := os.Lstat(filepath.Join(workspace, "memory", "proposals", e.Name(), PRRequestFile)); err != nil {
			continue
		}
		if _, ok := ledger.SkillFromID(e.Name()); !ok {
			junk = append(junk, e.Name())
			continue
		}
		runs = append(runs, e.Name())
	}
	sort.Strings(runs)
	sort.Strings(junk)
	return runs, junk, nil
}

// OpenStagedPRs is the prs job's first half: it opens the pull request of each
// staged request (StagedPRs, at most maxPROpens) that ValidatePRRequest
// accepts, records it in OpenedPRsFile, marks the run's record pending
// approval with the head it pushed, sends the approval card, and commits that.
// A refused request, or one whose pull request could not be opened, is
// recorded too (so it is not tried again every tick) and noted on the run's
// record. The caller pushes. repo is this instance's owner/name.
func OpenStagedPRs(ctx context.Context, cfg *config.File, deps Deps, opener PROpener, repo string) (opened int, problems []string, err error) {
	deps = deps.withDefaults().withChannels(cfg)
	ws := cfg.WorkspaceDir
	runs, junk, err := StagedPRs(ws)
	if err != nil {
		return 0, nil, err
	}
	if len(junk) > 0 {
		// Not named for a run: no run of the engine staged it. Dropped, not
		// recorded, so it neither waits nor grows OpenedPRsFile.
		var paths []string
		for _, j := range junk {
			if err := os.RemoveAll(proposalDir(ws, j)); err != nil {
				return 0, nil, err
			}
			paths = append(paths, filepath.ToSlash(filepath.Join("memory", "proposals", j)))
		}
		if _, err := deps.Git.Commit(ws, paths, "diel: drop staged requests named for no run"); err != nil {
			return 0, nil, fmt.Errorf("prs: drop junk requests: %w", err)
		}
		problems = append(problems, fmt.Sprintf("dropped %d staged request(s) not named for a run: %s", len(junk), strings.Join(junk, ", ")))
	}
	if len(runs) == 0 {
		return 0, problems, nil
	}
	state, err := LoadOpenedPRs(ws)
	if err != nil {
		return 0, nil, err
	}
	base := currentBranch(ws)
	if def, derr := opener.DefaultBranch(ctx, repo); derr != nil {
		return 0, nil, fmt.Errorf("prs: default branch of %s: %w", repo, derr)
	} else if def != base {
		return 0, nil, fmt.Errorf("prs: the checkout is on %q, not the default branch %q; pull requests are opened only from the default branch", base, def)
	}
	store := ledger.New(ws)
	tried, refused := 0, 0
	for i, run := range runs {
		if tried >= maxPROpens || refused >= maxPRRefusals {
			problems = append(problems, fmt.Sprintf("%d more staged request(s) wait for the next tick", len(runs)-i))
			break
		}
		entry, note, valid := openOne(ctx, cfg, deps, opener, store, repo, run, base)
		if valid {
			tried++
		} else {
			refused++
		}
		entry.At = deps.Now().UTC()
		state[run] = entry
		if note != "" {
			problems = append(problems, run+": "+note)
		} else {
			opened++
		}
		if err := saveOpenedPRs(ws, state); err != nil {
			return opened, problems, err
		}
		paths := []string{OpenedPRsFile, filepath.ToSlash(filepath.Join("memory", "events", run+".json")), "memory/threads", "memory/outbox"}
		if _, err := deps.Git.Commit(ws, paths, "diel: open proposal "+run); err != nil {
			return opened, problems, fmt.Errorf("prs: commit %s: %w", run, err)
		}
	}
	return opened, problems, nil
}

// openOne validates and opens one staged request. note is "" when the pull
// request was opened (or adopted), else why not (also recorded on the run's
// record). valid is whether the request passed validation, so a refused one
// does not use up a tick's opens.
func openOne(ctx context.Context, cfg *config.File, deps Deps, opener PROpener, store *ledger.Store, repo, run, base string) (OpenedPR, string, bool) {
	ws := cfg.WorkspaceDir
	dir := proposalDir(ws, run)
	rec, _ := store.Load(run)
	valid := false
	fail := func(entry OpenedPR, msg string) (OpenedPR, string, bool) {
		if rec != nil {
			rec.Error = appendErr(rec.Error, "propose: "+msg)
			_ = store.Save(rec)
		}
		return entry, msg, valid
	}
	raw, err := os.ReadFile(filepath.Join(dir, PRRequestFile))
	if err != nil {
		return fail(OpenedPR{Refused: err.Error()}, "request not readable: "+err.Error())
	}
	var req PRRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fail(OpenedPR{Refused: "bad request: " + err.Error()}, "staged pull request refused: bad request: "+err.Error())
	}
	files, err := ValidatePRRequest(cfg, dir, req, base)
	if err != nil {
		return fail(OpenedPR{Refused: err.Error()}, "staged pull request refused: "+err.Error())
	}
	if !requestCommitNamesRun(ws, run) {
		msg := "the commit that staged the request does not name run " + run
		return fail(OpenedPR{Refused: msg}, "staged pull request refused: "+msg)
	}
	method := ledger.MergeSquash
	if sk, lerr := skill.Load(ws, req.Skill, cfg.Skill(req.Skill)); lerr == nil && sk.MergeMethod != "" {
		method = sk.MergeMethod
	}
	title := "diel: " + req.Skill + " " + req.Run
	var url, sha string
	found, have, ferr := opener.FindOpenPR(ctx, repo, req.Branch)
	switch {
	case ferr != nil:
		return fail(OpenedPR{Refused: ferr.Error()}, "find an open pull request: "+ferr.Error())
	case have:
		// An earlier attempt opened it, and its records never reached
		// origin (a failed push, a cancelled job, a re-run): adopt it when
		// it is exactly this request.
		want := map[string][]byte{}
		for _, f := range files {
			want[f.Path] = f.Bytes
			if f.Kind == "deleted" {
				want[f.Path] = nil
			}
		}
		switch {
		case !strings.EqualFold(found.BaseRepo, repo) || found.BaseRef != base:
			err = fmt.Errorf("the open pull request %s merges into %s %s, not %s %s", found.URL, found.BaseRepo, found.BaseRef, repo, base)
		case rec == nil || rec.Skill != req.Skill || rec.Approval != nil && (rec.Approval.State != ledger.ApprovalPending || rec.Approval.Ref != found.URL):
			err = errors.New("no run record awaiting this proposal")
		default:
			err = opener.BranchMatches(ws, req.Branch, found.HeadSHA, want)
		}
		if err != nil {
			valid = true
			return fail(OpenedPR{URL: found.URL, Branch: req.Branch, Refused: err.Error()}, "not adopting the open pull request: "+err.Error())
		}
		url, sha = found.URL, found.HeadSHA
	default:
		if rec == nil || rec.Skill != req.Skill || rec.Approval != nil {
			return fail(OpenedPR{Refused: "no run record awaiting this proposal"}, "staged pull request refused: no run record awaiting this proposal")
		}
	}
	valid = true
	if url == "" {
		var paths []string
		for _, f := range files {
			paths = append(paths, f.Path)
		}
		if err := applyMutations(ws, files); err != nil {
			restoreCheckout(ws, paths)
			return fail(OpenedPR{Refused: err.Error()}, "apply: "+err.Error())
		}
		var perr error
		url, perr = opener.Propose(ws, gitpub.Proposal{
			Branch: req.Branch,
			Title:  title,
			Body:   prBody(req, files, base),
			Paths:  paths,
		})
		restoreCheckout(ws, paths)
		if perr != nil || !strings.HasPrefix(url, "http") {
			msg := "the pull request was not opened"
			if perr != nil {
				msg = perr.Error()
			}
			rec.ProposalURL = url
			return fail(OpenedPR{URL: url, Branch: req.Branch, Refused: msg}, msg)
		}
		sha, _ = opener.BranchSHA(ws, req.Branch)
	}
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !registeredSHA.MatchString(sha) {
		sha = ""
	}
	entry := OpenedPR{URL: url, Branch: req.Branch, HeadSHA: sha, MergeMethod: method, Nonce: newNonce()}
	rec.ProposalURL = url
	rec.ProposalSHA = sha
	rec.Approval = &ledger.Approval{
		State:       ledger.ApprovalPending,
		Kind:        ledger.ApprovalProposal,
		Ref:         url,
		Prompt:      fmt.Sprintf("Merge the %s self-evolution PR?", req.Skill),
		MergeMethod: method,
		PinHead:     true,
	}
	if err := store.Save(rec); err != nil {
		return entry, "save record: " + err.Error(), valid
	}
	exec := Executor()
	notify := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, deps.Now()) != ""
	tg := cfg.Channels.Telegram.Enabled && notify
	sl := cfg.Channels.Slack.Enabled && notify
	// Slack has no buttons: its card links the pull request and the commands.
	sendApprovalCard(ctx, deps, cfg, &skill.Skill{Name: req.Skill}, rec, false, sl, false)
	if tg {
		if note := sendSignedCard(ctx, deps, cfg, req.Skill, rec, entry); note != "" {
			return entry, note, valid
		}
	}
	return entry, "", valid
}

func newNonce() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// approvalKey is the key the prs job signs approval buttons with, derived
// from the approvals bot token, which only that job holds.
func approvalKey(token string) []byte {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("diel approval card key"))
	return m.Sum(nil)
}

// signedRef is a signed button's run reference: the nonce and an HMAC over
// the decision, the run, the pull request, its head and the nonce. It fits
// Telegram's 64 byte callback data with the approve:/reject: prefix.
func signedRef(key []byte, decision, run string, o OpenedPR) string {
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s\x00%s\x00%s\x00%s\x00%s", decision, run, o.URL, o.HeadSHA, o.Nonce)
	return signedRefPrefix + o.Nonce + "." + hex.EncodeToString(m.Sum(nil)[:12])
}

// sendSignedCard sends rec's approval card from the approvals bot with signed
// buttons, or, with no approvals bot, a note that the pull request merges on
// GitHub. It returns "" or why the card was not delivered.
func sendSignedCard(ctx context.Context, deps Deps, cfg *config.File, skillName string, rec *ledger.Record, o OpenedPR) string {
	token := strings.TrimSpace(os.Getenv(ApprovalBotEnv))
	if token == "" {
		res := deps.Notify.Send(ctx, channels.Message{
			Title:     withInstance(cfg, skillName+": pull request opened"),
			Body:      "Opened " + o.URL + " for review. Merge or close it on GitHub: Approve buttons on Actions need the approvals bot (" + ApprovalBotEnv + ").",
			Telegram:  true,
			Severity:  channels.Warn,
			ThreadKey: skillName,
			Workspace: cfg.WorkspaceDir,
		})
		if res.Status == channels.StatusFailed {
			return "pull request note not delivered"
		}
		return ""
	}
	key := approvalKey(token)
	msg := approvalCardMessage(cfg, skillName, rec, true, false)
	msg.ThreadKey = "" // another bot's chat: no reply threading
	msg.Workspace = ""
	msg.Approval.ApproveData = channels.CBApprovePrefix + signedRef(key, "approve", rec.ID, o)
	msg.Approval.RejectData = channels.CBRejectPrefix + signedRef(key, "reject", rec.ID, o)
	n := deps.Notify
	if h, ok := n.(channels.HTTP); ok {
		h.TelegramToken = token
		n = h
	}
	if res := n.Send(ctx, msg); res.Status == channels.StatusFailed {
		var errs []string
		for _, e := range res.Errors {
			errs = append(errs, e)
		}
		sort.Strings(errs)
		return "approval card not delivered: " + strings.Join(errs, "; ")
	}
	return ""
}

// ResolveSignedApproval maps a signed button's reference (signedRef) back to
// its run, checking the HMAC for decision with the approvals bot's key, and
// that the nonce is still live in OpenedPRsFile (not yet decided).
func ResolveSignedApproval(workspace, token, decision, ref string) (string, error) {
	rest, ok := strings.CutPrefix(ref, signedRefPrefix)
	nonce, _, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 || nonce == "" || strings.TrimSpace(token) == "" {
		return "", errors.New("this button is not signed by this instance's approvals bot")
	}
	opened, err := LoadOpenedPRs(workspace)
	if err != nil {
		return "", err
	}
	key := approvalKey(strings.TrimSpace(token))
	for run, o := range opened {
		if o.Nonce == "" || o.Nonce != nonce || o.Refused != "" {
			continue
		}
		if hmac.Equal([]byte(signedRef(key, decision, run, o)), []byte(ref)) {
			return run, nil
		}
		return "", errors.New("the button's signature does not match this pull request")
	}
	return "", errors.New("no pull request awaiting a decision matches this button (already decided?)")
}

// ApproveSigned is the prs job's apply for a tap on the approvals bot: it
// resolves the signed reference (ResolveSignedApproval), applies the decision
// with ApproveOpened, and retires the nonce so the tap cannot be replayed.
func ApproveSigned(ctx context.Context, cfg *config.File, token, ref, decision, operator string, now time.Time, merger gitpub.Merger, git gitpub.Publisher, repo, defaultBranch string) (*ledger.Record, error) {
	run, err := ResolveSignedApproval(cfg.WorkspaceDir, token, decision, ref)
	if err != nil {
		return nil, err
	}
	rec, err := ApproveOpened(ctx, cfg, run, decision, operator, now, merger, git, repo, defaultBranch)
	if err != nil || rec == nil || rec.Approval == nil || rec.Approval.State == ledger.ApprovalPending {
		return rec, err
	}
	opened, lerr := LoadOpenedPRs(cfg.WorkspaceDir)
	if lerr != nil {
		return rec, lerr
	}
	o := opened[run]
	o.Nonce = ""
	opened[run] = o
	if err := saveOpenedPRs(cfg.WorkspaceDir, opened); err != nil {
		return rec, err
	}
	if git != nil {
		if _, err := git.Commit(cfg.WorkspaceDir, []string{OpenedPRsFile}, "diel: decided "+run); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// restoreCheckout puts paths back as HEAD has them, after a proposal's files
// were written into the checkout for Propose to copy.
func restoreCheckout(ws string, paths []string) {
	for _, p := range paths {
		if gitpub.Tracked(ws, p) {
			_ = exec.Command("git", gitsafe.With("-C", ws, "checkout", "HEAD", "--", p)...).Run()
		} else {
			_ = os.RemoveAll(filepath.Join(ws, filepath.FromSlash(p)))
		}
	}
}

// ApproveOpened is Approve for the prs job: it merges or closes only a pull
// request this engine opened (OpenedPRsFile names it for runID, with the same
// URL and head as the run's record) and that GitHub still shows on the
// proposal branch of this repository, at that head, into the default branch.
// For any other pull request (one a skill opened and registered, or a record
// a skill edited) an approve is refused with how to merge it instead, and a
// reject is recorded without closing anything.
func ApproveOpened(ctx context.Context, cfg *config.File, runID, decision, operator string, now time.Time, merger gitpub.Merger, git gitpub.Publisher, repo, defaultBranch string) (*ledger.Record, error) {
	why := openedMismatch(cfg, runID, merger, repo, defaultBranch)
	if why == "" {
		if err := pinMergeMethod(cfg.WorkspaceDir, runID); err != nil {
			return nil, err
		}
		return Approve(cfg, runID, decision, operator, now, merger, git, false)
	}
	d := strings.ToLower(strings.TrimSpace(decision))
	if slices.Contains([]string{"reject", "rejected", "no", "down"}, d) {
		return Approve(cfg, runID, decision, operator, now, nil, git, false)
	}
	return nil, fmt.Errorf("not merged here: %s; merge it on GitHub or with diel approve %s on your machine", why, runID)
}

// pinMergeMethod sets the run's record to merge with the method the prs job
// recorded when it opened the pull request (from the skill's skill.toml), not
// whatever the record, which the run job can write, says.
func pinMergeMethod(ws, runID string) error {
	opened, err := LoadOpenedPRs(ws)
	if err != nil {
		return err
	}
	method := opened[runID].MergeMethod
	if method == "" {
		method = ledger.MergeSquash
	}
	store := ledger.New(ws)
	rec, err := store.Load(runID)
	if err != nil || rec.Approval == nil || rec.Approval.MergeMethod == method {
		return err
	}
	rec.Approval.MergeMethod = method
	return store.Save(rec)
}

// openedMismatch says why runID's approval is not a pull request this engine
// opened, "" when it is.
func openedMismatch(cfg *config.File, runID string, merger gitpub.Merger, repo, defaultBranch string) string {
	opened, err := LoadOpenedPRs(cfg.WorkspaceDir)
	if err != nil {
		return err.Error()
	}
	o, ok := opened[runID]
	if !ok || o.URL == "" || o.Refused != "" {
		return "this instance did not open a pull request for " + runID
	}
	rec, err := ledger.New(cfg.WorkspaceDir).Load(runID)
	if err != nil {
		return err.Error()
	}
	if rec.Approval == nil || rec.Approval.Ref != o.URL || rec.ProposalSHA == "" || rec.ProposalSHA != o.HeadSHA {
		return "the run's record does not match the pull request this instance opened"
	}
	in, ok := merger.(gitpub.PRInspector)
	if !ok {
		return "cannot read the pull request"
	}
	info, err := in.InspectPR(cfg.WorkspaceDir, o.URL)
	switch {
	case err != nil:
		return err.Error()
	case info.State != "open" || info.Merged:
		return "the pull request is not open"
	case !strings.EqualFold(info.BaseRepo, repo) || !strings.EqualFold(info.HeadRepo, repo):
		return fmt.Sprintf("the pull request is not from %s into %s", repo, repo)
	case info.HeadRef != o.Branch || info.HeadRef != proposalBranch(runID):
		return "the pull request's branch is " + info.HeadRef + ", not " + proposalBranch(runID)
	case info.BaseRef != defaultBranch:
		return "the pull request merges into " + info.BaseRef + ", not " + defaultBranch
	case info.HeadSHA != o.HeadSHA:
		return "the pull request's head moved from " + o.HeadSHA + " to " + info.HeadSHA
	}
	return ""
}
