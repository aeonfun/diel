package gitpub

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WorkflowRun is the part of a GitHub Actions workflow run the tick check reads:
// what started it and when it was created.
type WorkflowRun struct {
	ID         int64     `json:"id"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	CreatedAt  time.Time `json:"created_at"`
}

// RunLister reads one page of a workflow's run list, newest first. Git
// implements it over the REST API; tests fake it.
type RunLister interface {
	WorkflowRunsPage(ctx context.Context, repo, workflow string, page, perPage int) ([]WorkflowRun, error)
}

// runListBodyLimit bounds one page of the run list. Each run carries its
// repository and head commit, so 100 runs can pass the 1 MiB single-object
// limit githubJSON uses.
const runListBodyLimit = 16 << 20

// WorkflowRunsPage lists one page of runs of a workflow file (e.g.
// "aeon.yml") in owner/repo, newest first. It needs a token with
// actions: read (the instance template grants it to github.token). The call is
// bounded by ctx and by the client's own timeout.
func (Git) WorkflowRunsPage(ctx context.Context, repo, workflow string, page, perPage int) ([]WorkflowRun, error) {
	return workflowRunsPage(ctx, githubToken(), repo, workflow, page, perPage)
}

// TokenRuns is a RunLister that reads with its own token instead of the env
// ones: an operator machine's `gh auth token`, which doctor uses to read the
// Actions run list of a repo whose schedule Actions owns.
type TokenRuns struct{ Token string }

// WorkflowRunsPage is Git.WorkflowRunsPage with t.Token.
func (t TokenRuns) WorkflowRunsPage(ctx context.Context, repo, workflow string, page, perPage int) ([]WorkflowRun, error) {
	return workflowRunsPage(ctx, t.Token, repo, workflow, page, perPage)
}

func workflowRunsPage(ctx context.Context, token, repo, workflow string, page, perPage int) ([]WorkflowRun, error) {
	if strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return nil, fmt.Errorf("workflow runs: repo %q is not owner/name", repo)
	}
	if workflow == "" {
		return nil, fmt.Errorf("workflow runs: no workflow file")
	}
	if token == "" {
		return nil, fmt.Errorf("workflow runs: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	base := githubAPIBase()
	if base == "" {
		base = "https://api.github.com"
	}
	u := fmt.Sprintf("%s/repos/%s/actions/workflows/%s/runs?per_page=%d&page=%d&exclude_pull_requests=true",
		base, repo, url.PathEscape(workflow), perPage, page)
	var resp struct {
		WorkflowRuns []WorkflowRun `json:"workflow_runs"`
	}
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, u, token, nil, &resp, runListBodyLimit); err != nil {
		return nil, fmt.Errorf("workflow runs: %w", err)
	}
	return resp.WorkflowRuns, nil
}

// WorkflowRunByID reads one workflow run of owner/repo: when it was created
// (queued) and by what event. Same token and bounds as WorkflowRunsPage.
func (Git) WorkflowRunByID(ctx context.Context, repo string, id int64) (WorkflowRun, error) {
	if strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return WorkflowRun{}, fmt.Errorf("workflow run: repo %q is not owner/name", repo)
	}
	if id <= 0 {
		return WorkflowRun{}, fmt.Errorf("workflow run: no run id")
	}
	token := githubToken()
	if token == "" {
		return WorkflowRun{}, fmt.Errorf("workflow run: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	base := githubAPIBase()
	if base == "" {
		base = "https://api.github.com"
	}
	var run WorkflowRun
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/runs/%d", base, repo, id), token, nil, &run, runListBodyLimit); err != nil {
		return WorkflowRun{}, fmt.Errorf("workflow run: %w", err)
	}
	return run, nil
}
