package gitpub

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Merger applies or discards a held pull request in response to a human approval
// decision. Diel never merges on its own; runner.Approve calls this only after
// an operator explicitly approves (or rejects) the run. Git implements it over the
// GitHub REST API, which is also the documented way to merge agent-authored PRs
// whose commit bodies carry stray control characters that break `gh pr merge`.
type Merger interface {
	MergePR(workspace, prURL, method, headSHA string) (string, error)
	ClosePR(workspace, prURL string) error
}

// BranchDeleter removes a proposal's branch once its pull request is merged or
// closed. It is optional: runner.Approve uses it when the Merger also has it.
type BranchDeleter interface {
	DeleteBranch(workspace, prURL, branch, headSHA string) (bool, error)
}

// mergeMethods are the GitHub REST merge_method values. An empty or unknown
// method falls back to squash, the safe default for agent-authored PRs.
var mergeMethods = map[string]bool{"squash": true, "merge": true, "rebase": true}

// prTarget is a pull request addressed for a REST call: its owner/repo slug, its
// number, and the API base to reach it.
type prTarget struct {
	slug   string
	number int
	base   string
}

// parsePRURL turns a PR html_url (https://HOST/owner/repo/pull/N) into the slug,
// number, and REST API base. github.com maps to api.github.com; any other host is
// treated as GitHub Enterprise (HOST/api/v3), unless GITHUB_API_URL overrides it
// (an emulate base in tests, or a pinned GHE root).
func parsePRURL(prURL string) (prTarget, error) {
	s := strings.TrimSpace(prURL)
	scheme := "https://"
	if i := strings.Index(s, "://"); i >= 0 {
		scheme = s[:i+3]
		s = s[i+3:]
	}
	parts := strings.Split(strings.Trim(s, "/"), "/")
	// host / owner / repo / "pull" / N
	if len(parts) < 5 || parts[3] != "pull" {
		return prTarget{}, fmt.Errorf("not a pull-request URL: %q", prURL)
	}
	host, owner, repo, numStr := parts[0], parts[1], parts[2], parts[4]
	number, err := strconv.Atoi(numStr)
	if err != nil || number <= 0 {
		return prTarget{}, fmt.Errorf("bad PR number in %q", prURL)
	}
	base := githubAPIBase() // GITHUB_API_URL override (GHE / emulate) wins.
	if base == "" {
		if host == "github.com" || host == "www.github.com" {
			base = "https://api.github.com"
		} else {
			base = scheme + host + "/api/v3"
		}
	}
	return prTarget{slug: owner + "/" + repo, number: number, base: base}, nil
}

// MergePR merges the pull request at prURL with the given method ("squash",
// "merge", or "rebase"; empty/unknown falls back to squash) and returns the merge
// commit sha. It uses the REST merge endpoint rather than the gh CLI so an
// agent-authored PR with control characters in its commit body still merges. A
// non-empty headSHA pins the merge to that head: GitHub refuses it if the branch
// has moved since, so an approval never lands commits the operator did not see.
// An unmergeable PR (conflict, failing required check, already merged, moved
// head) surfaces the API error to the caller, which records it on the approval.
func (Git) MergePR(workspace, prURL, method, headSHA string) (string, error) {
	t, err := parsePRURL(prURL)
	if err != nil {
		return "", err
	}
	token := githubToken()
	if token == "" {
		return "", fmt.Errorf("merge pr: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	if !mergeMethods[method] {
		method = "squash"
	}
	url := fmt.Sprintf("%s/repos/%s/pulls/%d/merge", t.base, t.slug, t.number)
	payload, err := json.Marshal(struct {
		MergeMethod string `json:"merge_method"`
		SHA         string `json:"sha,omitempty"`
	}{method, headSHA})
	if err != nil {
		return "", fmt.Errorf("merge pr: %w", err)
	}
	var resp struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if err := githubJSON(githubHTTP(), http.MethodPut, url, token, payload, &resp); err != nil {
		return "", fmt.Errorf("merge pr: %w", err)
	}
	if !resp.Merged {
		return "", fmt.Errorf("merge pr: not merged (%s)", resp.Message)
	}
	return resp.SHA, nil
}

// ClosePR closes the pull request at prURL without merging, the action a rejected
// approval takes so the held change does not linger open.
func (Git) ClosePR(workspace, prURL string) error {
	t, err := parsePRURL(prURL)
	if err != nil {
		return err
	}
	token := githubToken()
	if token == "" {
		return fmt.Errorf("close pr: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	url := fmt.Sprintf("%s/repos/%s/pulls/%d", t.base, t.slug, t.number)
	return githubJSON(githubHTTP(), http.MethodPatch, url, token, []byte(`{"state":"closed"}`), nil)
}

// DeleteBranch deletes branch from the repository of the pull request at
// prURL, only while its head is still headSHA, so a commit pushed to the
// branch after review is never thrown away. It reports false with no error
// when the branch is already gone (GitHub's delete-on-merge, or by hand).
func (Git) DeleteBranch(workspace, prURL, branch, headSHA string) (bool, error) {
	if strings.TrimSpace(headSHA) == "" {
		return false, fmt.Errorf("delete branch: no reviewed head to check %s against", branch)
	}
	t, err := parsePRURL(prURL)
	if err != nil {
		return false, err
	}
	token := githubToken()
	if token == "" {
		return false, fmt.Errorf("delete branch: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := githubJSON(githubHTTP(), http.MethodGet, fmt.Sprintf("%s/repos/%s/git/ref/heads/%s", t.base, t.slug, branch), token, nil, &ref); err != nil {
		if strings.HasPrefix(err.Error(), "http 404") {
			return false, nil
		}
		return false, fmt.Errorf("delete branch: %w", err)
	}
	if ref.Object.SHA != headSHA {
		return false, fmt.Errorf("delete branch: %s moved to %s after the reviewed head %s; left in place", branch, ref.Object.SHA, headSHA)
	}
	if err := githubJSON(githubHTTP(), http.MethodDelete, fmt.Sprintf("%s/repos/%s/git/refs/heads/%s", t.base, t.slug, branch), token, nil, nil); err != nil {
		if strings.HasPrefix(err.Error(), "http 404") || strings.HasPrefix(err.Error(), "http 422") {
			return false, nil
		}
		return false, fmt.Errorf("delete branch: %w", err)
	}
	return true, nil
}

// PRInfo is what a merge guard checks on a pull request before it merges it:
// where its head and base are, and whether it is still open.
type PRInfo struct {
	State    string // "open" or "closed"
	Merged   bool
	HeadRef  string // the head branch name
	HeadRepo string // owner/name of the head branch's repository
	HeadSHA  string
	BaseRef  string
	BaseRepo string // owner/name of the repository it merges into
}

// PRInspector reads a pull request's PRInfo.
type PRInspector interface {
	InspectPR(workspace, prURL string) (PRInfo, error)
}

// InspectPR reads the pull request at prURL over the REST API.
func (Git) InspectPR(workspace, prURL string) (PRInfo, error) {
	t, err := parsePRURL(prURL)
	if err != nil {
		return PRInfo{}, err
	}
	token := githubToken()
	if token == "" {
		return PRInfo{}, fmt.Errorf("inspect pr: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	type side struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var resp struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Head   side   `json:"head"`
		Base   side   `json:"base"`
	}
	url := fmt.Sprintf("%s/repos/%s/pulls/%d", t.base, t.slug, t.number)
	if err := githubJSON(githubHTTP(), http.MethodGet, url, token, nil, &resp); err != nil {
		return PRInfo{}, fmt.Errorf("inspect pr: %w", err)
	}
	info := PRInfo{State: resp.State, Merged: resp.Merged, HeadRef: resp.Head.Ref, HeadSHA: strings.ToLower(resp.Head.SHA), BaseRef: resp.Base.Ref}
	if resp.Head.Repo != nil {
		info.HeadRepo = resp.Head.Repo.FullName
	}
	if resp.Base.Repo != nil {
		info.BaseRepo = resp.Base.Repo.FullName
	}
	return info, nil
}

// OpenPR is an open pull request found by its head branch.
type OpenPR struct {
	URL string
	PRInfo
}

// FindOpenPR returns the open pull request whose head is branch of repo
// (owner/name), found false when there is none.
func (Git) FindOpenPR(ctx context.Context, repo, branch string) (OpenPR, bool, error) {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return OpenPR{}, false, err
	}
	owner, _, _ := strings.Cut(repo, "/")
	type side struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var resp []struct {
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Head    side   `json:"head"`
		Base    side   `json:"base"`
	}
	q := url.Values{"state": {"open"}, "head": {owner + ":" + branch}}
	u := fmt.Sprintf("%s/repos/%s/pulls?%s", base, repo, q.Encode())
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, u, token, nil, &resp, 1<<20); err != nil {
		return OpenPR{}, false, fmt.Errorf("find pr: %w", err)
	}
	for _, r := range resp {
		if r.Head.Ref != branch || r.Head.Repo == nil || !strings.EqualFold(r.Head.Repo.FullName, repo) {
			continue
		}
		o := OpenPR{URL: r.HTMLURL, PRInfo: PRInfo{State: r.State, HeadRef: r.Head.Ref, HeadRepo: r.Head.Repo.FullName, HeadSHA: strings.ToLower(r.Head.SHA), BaseRef: r.Base.Ref}}
		if r.Base.Repo != nil {
			o.BaseRepo = r.Base.Repo.FullName
		}
		return o, true, nil
	}
	return OpenPR{}, false, nil
}

// BranchMatches checks that origin's branch is at headSHA, one commit-range
// from HEAD that changes exactly the paths in want and nothing else, each with
// the bytes want holds (a nil value: the path is deleted).
func (Git) BranchMatches(workspace, branch, headSHA string, want map[string][]byte) error {
	if err := run(workspace, "fetch", "--no-tags", "--quiet", "origin", "refs/heads/"+branch); err != nil {
		return err
	}
	got, err := out(workspace, "rev-parse", "--verify", "--quiet", "FETCH_HEAD^{commit}")
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, headSHA) {
		return fmt.Errorf("branch %s is at %s, not %s", branch, got, headSHA)
	}
	changed, err := outLines(workspace, "diff", "--no-renames", "--name-only", "HEAD..."+got)
	if err != nil {
		return err
	}
	for _, p := range changed {
		if _, ok := want[p]; !ok {
			return fmt.Errorf("branch %s also changes %s", branch, p)
		}
	}
	for p, b := range want {
		blob, err := out(workspace, "rev-parse", "--verify", "--quiet", got+":"+p)
		switch {
		case b == nil && err == nil:
			return fmt.Errorf("branch %s keeps %s, which the request deletes", branch, p)
		case b == nil:
		case err != nil:
			return fmt.Errorf("branch %s has no %s", branch, p)
		case !strings.EqualFold(blob, blobID(b, len(blob))):
			return fmt.Errorf("branch %s has other bytes in %s", branch, p)
		}
	}
	return nil
}

// blobID is git's object id of a blob holding b, sha1 or (for a 64 hex id
// repository) sha256.
func blobID(b []byte, hexLen int) string {
	head := []byte("blob " + strconv.Itoa(len(b)) + "\x00")
	if hexLen == 64 {
		h := sha256.New()
		h.Write(head)
		h.Write(b)
		return hex.EncodeToString(h.Sum(nil))
	}
	h := sha1.New()
	h.Write(head)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
