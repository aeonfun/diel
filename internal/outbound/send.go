package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Request is one send, fully built before any credential is read, so a dry
// run can show exactly what would go out.
type Request struct {
	Method  string
	URL     string
	Payload map[string]any
}

// Sender performs a built request with a credential and returns the
// reference the receiver gave it (a GHSA id or a message id).
// The dispatcher calls it at most once per approval.
type Sender interface {
	Send(ctx context.Context, req Request, credential string) (string, error)
}

// HTTPSender is the production Sender: GitHub's REST API for a PVR, Resend's
// API for email.
type HTTPSender struct {
	Client *http.Client
}

// API bases; tests point them at a fake server.
var (
	githubAPI = "https://api.github.com"
	resendAPI = "https://api.resend.com"
)

// BuildRequest is the request the draft turns into. from and replyTo are the
// email sender settings (RESEND_FROM, RESEND_REPLY_TO), unused otherwise.
func BuildRequest(d *Draft, from, replyTo string) Request {
	switch d.Channel {
	case ChannelPVR:
		eco := d.Ecosystem
		if eco == "" {
			eco = "other"
		}
		pkg := d.Package
		if pkg == "" {
			pkg = d.Repo[strings.LastIndex(d.Repo, "/")+1:]
		}
		p := map[string]any{
			"summary":     d.Title,
			"description": d.Body,
			// GitHub answers a report without a vulnerabilities array with an
			// empty HTTP 500, so it always carries one.
			"vulnerabilities": []map[string]any{{"package": map[string]string{"ecosystem": eco, "name": pkg}}},
		}
		// GitHub takes either a vector it scores or a severity word, not both.
		if d.CVSS != "" {
			p["cvss_vector_string"] = d.CVSS
		} else {
			switch d.Severity {
			case "low", "medium", "high", "critical":
				p["severity"] = d.Severity
			}
		}
		if len(d.CWEs) > 0 {
			p["cwe_ids"] = d.CWEs
		}
		return Request{Method: http.MethodPost, URL: githubAPI + "/repos/" + d.Repo + "/security-advisories/reports", Payload: p}
	case ChannelEmail:
		p := map[string]any{"from": from, "to": []string{d.To}, "subject": d.Title, "text": d.Body}
		if replyTo != "" {
			p["reply_to"] = replyTo
		}
		return Request{Method: http.MethodPost, URL: resendAPI + "/emails", Payload: p}
	}
	return Request{}
}

// Send posts req. The credential goes only in the Authorization header and
// never into an error.
func (s HTTPSender) Send(ctx context.Context, req Request, credential string) (string, error) {
	body, err := json.Marshal(req.Payload)
	if err != nil {
		return "", err
	}
	hr, err := http.NewRequestWithContext(ctx, req.Method, req.URL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	hr.Header.Set("Authorization", "Bearer "+credential)
	hr.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(req.URL, githubAPI) {
		hr.Header.Set("Accept", "application/vnd.github+json")
		hr.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	client := http.Client{Timeout: 30 * time.Second}
	if s.Client != nil {
		client = *s.Client
	}
	// Never follow a redirect: it would carry the credential and the report
	// to wherever the Location says. A 3xx is answered as a failure below.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(hr)
	if err != nil {
		// The send may have reached the receiver; the caller records it as
		// failed with an unknown outcome and never retries on its own.
		return "", fmt.Errorf("%s %s: %w", req.Method, req.URL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", fmt.Errorf("%s %s: HTTP %d redirect to %q refused, not followed", req.Method, req.URL, resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return "", fmt.Errorf("%s %s: HTTP %d: %s", req.Method, req.URL, resp.StatusCode, msg)
	}
	var out struct {
		GHSA    string `json:"ghsa_id"`
		HTMLURL string `json:"html_url"`
		ID      string `json:"id"`
	}
	_ = json.Unmarshal(raw, &out)
	for _, ref := range []string{out.GHSA, out.HTMLURL, out.ID} {
		if ref != "" {
			return ref, nil
		}
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}
