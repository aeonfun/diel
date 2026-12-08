package gitpub

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Artifact is the part of a GitHub Actions artifact that fetch and the
// unpublished re-ingest read.
type Artifact struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	SizeInBytes int64     `json:"size_in_bytes"`
	Expired     bool      `json:"expired"`
	CreatedAt   time.Time `json:"created_at"`
	WorkflowRun struct {
		ID int64 `json:"id"`
	} `json:"workflow_run"`
}

// RunProvenance is what produced an artifact: the workflow run it came from.
type RunProvenance struct {
	Event      string
	Path       string
	HeadBranch string
	HeadRepo   string
	Repo       string
}

// ArtifactLimit bounds one downloaded artifact zip.
const ArtifactLimit = 512 << 20

// artifactPages bounds how many pages of 100 artifacts a prefix listing reads.
const artifactPages = 5

func actionsAPI(repo string) (base, token string, err error) {
	if strings.Count(repo, "/") != 1 || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") {
		return "", "", fmt.Errorf("artifacts: repo %q is not owner/name", repo)
	}
	token = githubToken()
	if token == "" {
		return "", "", fmt.Errorf("artifacts: no GH_TOKEN/GITHUB_TOKEN/GH_GLOBAL in env")
	}
	base = githubAPIBase()
	if base == "" {
		base = "https://api.github.com"
	}
	return base, token, nil
}

// ListArtifacts lists the unexpired artifacts in owner/repo whose name is
// name, or starts with prefix when name ends in "*", newest first. It needs a
// token with actions: read.
func (Git) ListArtifacts(ctx context.Context, repo, name string) ([]Artifact, error) {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return nil, err
	}
	prefix, wild := strings.CutSuffix(name, "*")
	var out []Artifact
	for page := 1; page <= artifactPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/actions/artifacts?per_page=100&page=%d", base, repo, page)
		if !wild {
			u += "&name=" + url.QueryEscape(name)
		}
		var resp struct {
			Artifacts []Artifact `json:"artifacts"`
		}
		if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, u, token, nil, &resp, runListBodyLimit); err != nil {
			return nil, fmt.Errorf("artifacts: %w", err)
		}
		for _, a := range resp.Artifacts {
			if !a.Expired && strings.HasPrefix(a.Name, prefix) && (wild || a.Name == name) {
				out = append(out, a)
			}
		}
		if len(resp.Artifacts) < 100 {
			break
		}
	}
	return out, nil
}

// ArtifactRun looks up the workflow run with the given id in owner/repo. It
// needs a token with actions: read.
func (Git) ArtifactRun(ctx context.Context, repo string, runID int64) (RunProvenance, error) {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return RunProvenance{}, err
	}
	var run struct {
		Event      string `json:"event"`
		Path       string `json:"path"`
		HeadBranch string `json:"head_branch"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		HeadRepository struct {
			FullName string `json:"full_name"`
		} `json:"head_repository"`
	}
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/runs/%d", base, repo, runID), token, nil, &run, 1<<20); err != nil {
		return RunProvenance{}, fmt.Errorf("workflow run %d: %w", runID, err)
	}
	return RunProvenance{
		Event:      run.Event,
		Path:       run.Path,
		HeadBranch: run.HeadBranch,
		HeadRepo:   run.HeadRepository.FullName,
		Repo:       run.Repository.FullName,
	}, nil
}

// DefaultBranch returns owner/repo's default branch, the branch a trusted
// run executes on.
func (Git) DefaultBranch(ctx context.Context, repo string) (string, error) {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return "", err
	}
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodGet, fmt.Sprintf("%s/repos/%s", base, repo), token, nil, &info, 1<<20); err != nil {
		return "", fmt.Errorf("repository %s: %w", repo, err)
	}
	if info.DefaultBranch == "" {
		return "", fmt.Errorf("repository %s: no default branch", repo)
	}
	return info.DefaultBranch, nil
}

// DownloadArtifact returns an artifact's zip. GitHub answers with a redirect
// to blob storage; the client drops the Authorization header on that
// cross-host hop, so the token never leaves the API host.
func (Git) DownloadArtifact(ctx context.Context, repo string, id int64) ([]byte, error) {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/artifacts/%d/zip", base, repo, id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("artifact %d: %w", id, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ArtifactLimit+1))
	if err != nil {
		return nil, fmt.Errorf("artifact %d: %w", id, err)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("artifact %d: http %d: %s", id, resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 512)])))
	}
	if len(raw) > ArtifactLimit {
		return nil, fmt.Errorf("artifact %d: larger than %d bytes", id, ArtifactLimit)
	}
	return raw, nil
}

// DeleteArtifact deletes an artifact. It needs actions: write, which the
// instance workflow does not grant github.token; the caller treats a refusal
// as harmless.
func (Git) DeleteArtifact(ctx context.Context, repo string, id int64) error {
	base, token, err := actionsAPI(repo)
	if err != nil {
		return err
	}
	if err := githubJSONCtx(ctx, githubHTTP(), http.MethodDelete, fmt.Sprintf("%s/repos/%s/actions/artifacts/%d", base, repo, id), token, nil, nil, 1<<20); err != nil {
		return fmt.Errorf("delete artifact %d: %w", id, err)
	}
	return nil
}

// ExtractZip writes the regular files of an artifact zip under dest, keeping
// only the entries keep accepts (slash-separated names). An entry that would
// land outside dest, a link, or one past the size bound is refused.
func ExtractZip(data []byte, dest string, keep func(name string) bool) ([]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var written []string
	var total int64
	for _, f := range zr.File {
		name := path.Clean(strings.TrimPrefix(f.Name, "./"))
		if f.FileInfo().IsDir() || name == "." {
			continue
		}
		if !f.Mode().IsRegular() || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(f.Name, `\`) {
			return written, fmt.Errorf("artifact entry %q refused", f.Name)
		}
		if keep != nil && !keep(name) {
			continue
		}
		total += int64(f.UncompressedSize64)
		if total > ArtifactLimit {
			return written, fmt.Errorf("artifact unpacks past %d bytes", ArtifactLimit)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return written, err
		}
		rc, err := f.Open()
		if err != nil {
			return written, err
		}
		_ = os.Remove(target)
		w, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			rc.Close()
			return written, err
		}
		_, cerr := io.Copy(w, io.LimitReader(rc, int64(f.UncompressedSize64)+1))
		rc.Close()
		if err := w.Close(); cerr == nil {
			cerr = err
		}
		if cerr != nil {
			return written, cerr
		}
		written = append(written, name)
	}
	return written, nil
}
