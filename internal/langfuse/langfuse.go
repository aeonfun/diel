// Package langfuse exports Aeon Next runs to Langfuse. A trace is built after a
// run from what the engine already recorded (the ledger record, the redacted
// omp stream, the scorer's report) and sent as OpenTelemetry spans over
// OTLP/HTTP JSON; scores go through Langfuse's scores API. Building it in the
// engine, not in omp, keeps the export key out of the model's environment and
// sends only text that has been through the run's secret redaction.
//
// Export is best effort: a failure is reported on stderr and in the run dir's
// langfuse.json, and never changes a run's outcome.
package langfuse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/version"
)

// The engine reads its Langfuse credential from these, never from the plain
// LANGFUSE_* names: an operator's shell often exports a key for another
// project, and a trace sent with it lands in the wrong place.
const (
	EnvPublicKey = "AEON_LANGFUSE_PUBLIC_KEY"
	EnvSecretKey = "AEON_LANGFUSE_SECRET_KEY"
	EnvHost      = "AEON_LANGFUSE_HOST"
	DefaultHost  = "https://us.cloud.langfuse.com"
	// envInTests lets a test binary export (the live suite, or a test that
	// points the host at a local server). Without it a test never sends, so a
	// developer's own keys never receive a test run.
	envInTests = "AEON_LANGFUSE_IN_TESTS"
)

// Client sends traces and scores to one Langfuse project.
type Client struct {
	Host        string
	PublicKey   string
	SecretKey   string
	Environment string // langfuse.environment on every span: github-actions or local
	Release     string // langfuse.release on every span: the engine version
	Repo        string // repo:<owner/name> tag on every trace: the instance repository, "" when unknown
	HTTP        *http.Client
}

// FromConfig returns the client for cfg's workspace, and false when export is
// off: [telemetry.langfuse] enabled = false, a key missing, or a test binary
// without AEON_LANGFUSE_IN_TESTS=1.
func FromConfig(cfg *config.File) (*Client, bool) {
	c, reason := resolve(cfg)
	return c, reason == ""
}

// Status says whether export is on and, when it is off, why.
func Status(cfg *config.File) string {
	c, reason := resolve(cfg)
	if reason != "" {
		return "off: " + reason
	}
	return "on: " + c.Host
}

func resolve(cfg *config.File) (*Client, string) {
	if cfg != nil && cfg.Telemetry.Langfuse.Enabled != nil && !*cfg.Telemetry.Langfuse.Enabled {
		return nil, "[telemetry.langfuse] enabled = false"
	}
	if testing.Testing() && os.Getenv(envInTests) != "1" {
		return nil, "test binary"
	}
	pk := strings.TrimSpace(os.Getenv(EnvPublicKey))
	sk := strings.TrimSpace(os.Getenv(EnvSecretKey))
	switch {
	case pk == "" && sk == "":
		return nil, EnvPublicKey + " and " + EnvSecretKey + " are not set"
	case pk == "":
		return nil, EnvPublicKey + " is not set"
	case sk == "":
		return nil, EnvSecretKey + " is not set"
	}
	host := DefaultHost
	if h := strings.TrimSpace(os.Getenv(EnvHost)); h != "" {
		host = h
	}
	if cfg != nil {
		if h := strings.TrimSpace(cfg.Telemetry.Langfuse.Host); h != "" {
			host = h
		}
	}
	env := "local"
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		env = "github-actions"
	}
	workspace := ""
	if cfg != nil {
		workspace = cfg.WorkspaceDir
	}
	return &Client{
		Host:        strings.TrimRight(host, "/"),
		PublicKey:   pk,
		SecretKey:   sk,
		Environment: env,
		Release:     version.Short(),
		Repo:        instanceRepo(workspace),
		HTTP:        &http.Client{Timeout: 15 * time.Second},
	}, ""
}

// instanceRepo is the GitHub repository (owner/name) the instance runs from,
// so traces from several instances sharing one Langfuse project split by repo:
// the job's own on Actions, else the workspace's github.com origin remote. ""
// when neither names one; a trace then goes without the tag.
func instanceRepo(workspace string) string {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if r := strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")); repoSlug.MatchString(r) {
			return r
		}
	}
	if workspace == "" || !strings.Contains(gitpub.OriginURL(workspace), "github.com") {
		return ""
	}
	if r := gitpub.OriginRepo(workspace); repoSlug.MatchString(r) {
		return r
	}
	return ""
}

var repoSlug = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// maxBatchBytes bounds one OTLP request. A run with long tool output can carry
// megabytes of text; Langfuse's ingestion limits a single request.
const maxBatchBytes = 2 << 20

// SendSpans posts spans as OTLP/HTTP JSON, split into requests under
// maxBatchBytes.
func (c *Client) SendSpans(ctx context.Context, spans []Span) error {
	var batch []Span
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		body, err := encodeOTLP(batch, c.Release)
		if err != nil {
			return err
		}
		batch, size = nil, 0
		return c.post(ctx, "/api/public/otel/v1/traces", body, true)
	}
	for _, s := range spans {
		n := s.approxSize()
		if size > 0 && size+n > maxBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, s)
		size += n
	}
	return flush()
}

// SendScores posts each score; the first failure is returned after all are
// tried.
func (c *Client) SendScores(ctx context.Context, scores []Score) error {
	var first error
	for _, s := range scores {
		if s.Environment == "" {
			s.Environment = c.Environment
		}
		body, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if err := c.post(ctx, "/api/public/scores", body, false); err != nil && first == nil {
			first = fmt.Errorf("score %s: %w", s.Name, err)
		}
	}
	return first
}

// Check reads the project the keys belong to, proving host and keys work.
func (c *Client) Check(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Host+"/api/public/projects", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", c.auth())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(raw))
	}
	var out struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Data) == 0 {
		return "", fmt.Errorf("unexpected projects reply: %s", snippet(raw))
	}
	return out.Data[0].Name, nil
}

func (c *Client) auth() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.PublicKey+":"+c.SecretKey))
}

// post sends body once more after a network error, a 429 or a 5xx.
func (c *Client) post(ctx context.Context, path string, body []byte, otel bool) error {
	var err error
	for try := 0; try < 2; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(time.Second):
			}
		}
		var retry bool
		retry, err = c.postOnce(ctx, path, body, otel)
		if err == nil || !retry {
			return err
		}
	}
	return err
}

func (c *Client) postOnce(ctx context.Context, path string, body []byte, otel bool) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Host+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", c.auth())
	req.Header.Set("Content-Type", "application/json")
	if otel {
		// Without it Langfuse v4 shows new spans only after a delay of minutes.
		req.Header.Set("x-langfuse-ingestion-version", "4")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 == 2 {
		return false, nil
	}
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500,
		fmt.Errorf("%s: HTTP %d: %s", path, resp.StatusCode, snippet(raw))
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
