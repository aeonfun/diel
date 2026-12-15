package runner

import (
	"bytes"
	"context"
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
	// maxPROpens bounds how many requests one prs job opens, so a flood of
	// staged requests cannot open a flood of pull requests in one tick.
	maxPROpens = 5
)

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
	URL     string    `json:"url,omitempty"`
	Branch  string    `json:"branch,omitempty"`
	HeadSHA string    `json:"head_sha,omitempty"`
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
// pushed, and find the repository's default branch.
type PROpener interface {
	gitpub.Proposer
	gitpub.BranchHeader
	DefaultBranch(ctx context.Context, repo string) (string, error)
}

// StagedPRs lists the run ids with a staged request that OpenedPRsFile does
// not name yet, oldest first.
func StagedPRs(workspace string) ([]string, error) {
	opened, err := LoadOpenedPRs(workspace)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(workspace, "memory", "proposals"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, done := opened[e.Name()]; done {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(workspace, "memory", "proposals", e.Name(), PRRequestFile)); err == nil && fi.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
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
	runs, err := StagedPRs(ws)
	if err != nil || len(runs) == 0 {
		return 0, nil, err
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
	for i, run := range runs {
		if i >= maxPROpens {
			problems = append(problems, fmt.Sprintf("%d more staged request(s) wait for the next tick", len(runs)-i))
			break
		}
		entry, note := openOne(ctx, cfg, deps, opener, store, run, base)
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
// request was opened, else why not (also recorded on the run's record).
func openOne(ctx context.Context, cfg *config.File, deps Deps, opener PROpener, store *ledger.Store, run, base string) (OpenedPR, string) {
	ws := cfg.WorkspaceDir
	dir := proposalDir(ws, run)
	rec, _ := store.Load(run)
	fail := func(entry OpenedPR, msg string) (OpenedPR, string) {
		if rec != nil {
			rec.Error = appendErr(rec.Error, "propose: "+msg)
			_ = store.Save(rec)
		}
		return entry, msg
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
	if rec == nil || rec.Skill != req.Skill || rec.Approval != nil {
		return fail(OpenedPR{Refused: "no run record awaiting this proposal"}, "staged pull request refused: no run record awaiting this proposal")
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if err := applyMutations(ws, files); err != nil {
		restoreCheckout(ws, paths)
		return fail(OpenedPR{Refused: err.Error()}, "apply: "+err.Error())
	}
	url, perr := opener.Propose(ws, gitpub.Proposal{
		Branch: req.Branch,
		Title:  "diel: " + req.Skill + " " + req.Run,
		Body:   req.Body,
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
	sha, _ := opener.BranchSHA(ws, req.Branch)
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !registeredSHA.MatchString(sha) {
		sha = ""
	}
	method := ledger.MergeSquash
	if sk, lerr := skill.Load(ws, req.Skill, cfg.Skill(req.Skill)); lerr == nil && sk.MergeMethod != "" {
		method = sk.MergeMethod
	}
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
		return OpenedPR{URL: url, Branch: req.Branch, HeadSHA: sha}, "save record: " + err.Error()
	}
	exec := Executor()
	notify := cfg.FindGrant(config.GrantWant{Cap: "sends_notifications", Runtime: exec}, deps.Now()) != ""
	tg := cfg.Channels.Telegram.Enabled && notify
	sl := cfg.Channels.Slack.Enabled && notify
	sendApprovalCard(ctx, deps, cfg, &skill.Skill{Name: req.Skill}, rec, tg, sl, false)
	return OpenedPR{URL: url, Branch: req.Branch, HeadSHA: sha}, ""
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
		return Approve(cfg, runID, decision, operator, now, merger, git, false)
	}
	d := strings.ToLower(strings.TrimSpace(decision))
	if slices.Contains([]string{"reject", "rejected", "no", "down"}, d) {
		return Approve(cfg, runID, decision, operator, now, nil, git, false)
	}
	return nil, fmt.Errorf("not merged here: %s; merge it on GitHub or with diel approve %s on your machine", why, runID)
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
