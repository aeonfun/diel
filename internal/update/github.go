package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/resumable"
)

// GitHub is the slice of the GitHub API an update needs: releases, the head
// of the default branch, a compare, and release asset downloads.
type GitHub struct {
	API   string
	Token string
	HTTP  *http.Client
}

// NewGitHub reads the API base (AEON_API_BASE, the same override
// install.sh takes) and a token that can read the source repo.
func NewGitHub() GitHub {
	api := strings.TrimRight(strings.TrimSpace(os.Getenv("AEON_API_BASE")), "/")
	if api == "" {
		api = "https://api.github.com"
	}
	return GitHub{API: api, Token: Token(), HTTP: &http.Client{Timeout: 2 * time.Minute}}
}

// Token is the first token that can read a private source repo, in the order
// the launcher and the workflow use: AEON_SOURCE_TOKEN, then (off Actions)
// the gh login, then GH_TOKEN, GITHUB_TOKEN and GH_GLOBAL.
func Token() string {
	if t := strings.TrimSpace(os.Getenv("AEON_SOURCE_TOKEN")); t != "" {
		return t
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		if _, err := exec.LookPath("gh"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output(); err == nil {
				if t := strings.TrimSpace(string(out)); t != "" {
					return t
				}
			}
		}
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_GLOBAL"} {
		if t := strings.TrimSpace(os.Getenv(k)); t != "" {
			return t
		}
	}
	return ""
}

// Release is one GitHub release.
type Release struct {
	Tag         string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// Asset is one release file.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

func (g GitHub) do(ctx context.Context, path, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.API+path, nil)
	if err != nil {
		return nil, err
	}
	return g.send(req, accept)
}

func (g GitHub) send(req *http.Request, accept string) (*http.Response, error) {
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	client := g.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if note := gitpub.RateLimitNote(resp.StatusCode, resp.Header, msg); note != "" {
			return nil, fmt.Errorf("GET %s: %s", req.URL.Path, note)
		}
		hint := ""
		if resp.StatusCode == http.StatusNotFound && g.Token == "" {
			hint = " (a private source repo needs AEON_SOURCE_TOKEN or a gh login)"
		}
		return nil, fmt.Errorf("GET %s: %s%s: %s", req.URL.Path, resp.Status, hint, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (g GitHub) getJSON(ctx context.Context, path string, v any) error {
	resp, err := g.do(ctx, path, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

// Releases lists the repo's published releases, newest first.
func (g GitHub) Releases(ctx context.Context, repo string) ([]Release, error) {
	var rs []Release
	err := g.getJSON(ctx, "/repos/"+repo+"/releases?per_page=50", &rs)
	return rs, err
}

// ReleaseByTag reads one release.
func (g GitHub) ReleaseByTag(ctx context.Context, repo, tag string) (Release, error) {
	var r Release
	err := g.getJSON(ctx, "/repos/"+repo+"/releases/tags/"+url.PathEscape(tag), &r)
	return r, err
}

// Commit resolves a ref (branch, tag, sha, or "" for the default branch) to
// its commit id.
func (g GitHub) Commit(ctx context.Context, repo, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	resp, err := g.do(ctx, "/repos/"+repo+"/commits/"+url.PathEscape(ref), "application/vnd.github.sha")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(b))
	if !IsSHA(sha) {
		return "", fmt.Errorf("commit %s: unexpected answer %q", ref, sha)
	}
	return sha, nil
}

// Compare reports how many commits head is ahead of base.
func (g GitHub) Compare(ctx context.Context, repo, base, head string) (ahead int, status string, err error) {
	var c struct {
		Status  string `json:"status"`
		AheadBy int    `json:"ahead_by"`
	}
	err = g.getJSON(ctx, "/repos/"+repo+"/compare/"+url.PathEscape(base)+"..."+url.PathEscape(head)+"?per_page=1", &c)
	return c.AheadBy, c.Status, err
}

// Download streams a release asset (private repos included) to w.
func (g GitHub) Download(ctx context.Context, a Asset, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	resp, err := g.send(req, "application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, io.LimitReader(resp.Body, 512<<20))
	return err
}

// DownloadFile streams a release asset to part and keeps what arrives, so a
// slow or cut connection resumes with a Range request instead of starting over
// (#580). Nothing bounds the whole transfer, only the wait for headers and any
// stretch with no bytes, which is why it does not use g.HTTP and its 2 minute
// whole-request timeout. Every attempt asks the API for the asset again, because
// the address it redirects to is signed and expires. The caller checks the
// finished file.
func (g GitHub) DownloadFile(ctx context.Context, a Asset, part string, opts resumable.Options, progress func(done, total int64)) error {
	newReq := func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/octet-stream")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if g.Token != "" {
			req.Header.Set("Authorization", "Bearer "+g.Token)
		}
		return req, nil
	}
	err := resumable.Download(ctx, opts, newReq, part, progress)
	var perm resumable.PermanentError
	if errors.As(err, &perm) && strings.HasPrefix(perm.Status, "404") && g.Token == "" {
		return fmt.Errorf("GET %s: %s (a private source repo needs AEON_SOURCE_TOKEN or a gh login)", a.URL, perm.Status)
	}
	return err
}

// webURL is the github.com page for a repo path.
func webURL(repo, path string) string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("AEON_GIT_BASE")), "/")
	if base == "" || !strings.HasPrefix(base, "http") {
		base = "https://github.com"
	}
	return base + "/" + repo + path
}
