//go:build emulated

// Package emulated drives Aeon Next's real outbound code against emulate
// (github.com/vercel-labs/emulate), a stateful, production-fidelity local
// replacement for third-party APIs. It sits between the offline e2e suite (which
// fakes every external call) and the live suite (which hits the real Slack): the
// HTTP path, payload shape, and status handling are exercised for real, but no
// token is spent and no message reaches a human.
//
// Today it covers the Slack channel: emulate's Slack service accepts an incoming
// webhook (POST /services/:team/:bot/:hook) exactly as the real hooks.slack.com
// does, so channels.HTTP.Send runs unmodified and the delivered, severity-labeled
// text is read back through the Web API to prove it transited.
//
// Build-tagged so `go test ./...` stays offline; the emulated workflow boots
// emulate first, then runs:  go test -tags emulated ./test/emulated/
// EMULATE_SLACK_URL points at the running Slack service; the suite skips when it
// is unset so a plain checkout without emulate does not fail.
package emulated

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
)

// emulate seeds #general as channel C000000001 and routes the default incoming
// webhook there; the suite reads history from that channel to confirm delivery.
const generalChannel = "C000000001"

func slackBase(t *testing.T) string {
	t.Helper()
	base := strings.TrimRight(os.Getenv("EMULATE_SLACK_URL"), "/")
	if base == "" {
		t.Skip("EMULATE_SLACK_URL unset; start emulate (npx emulate --service slack) to run the emulated suite")
	}
	return base
}

func slackToken() string {
	if t := os.Getenv("EMULATE_SLACK_TOKEN"); t != "" {
		return t
	}
	return "test_token_admin" // emulate's default admin token
}

// history reads the newest messages from a channel via emulate's Slack Web API.
func history(t *testing.T, base, channel string) []string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"channel": channel, "limit": 20})
	req, err := http.NewRequest(http.MethodPost, base+"/api/conversations.history", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+slackToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("read slack history: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		OK       bool   `json:"ok"`
		Error    string `json:"error"`
		Messages []struct {
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode slack history: %v", err)
	}
	if !out.OK {
		t.Fatalf("conversations.history not ok: %q", out.Error)
	}
	texts := make([]string, 0, len(out.Messages))
	for _, m := range out.Messages {
		texts = append(texts, m.Text)
	}
	return texts
}

func contains(texts []string, want string) bool {
	for _, tx := range texts {
		if tx == want {
			return true
		}
	}
	return false
}

// TestEmulatedSlackDelivery sends a warn-severity notification through the real
// channels.Send path to emulate and asserts both the local result (delivered, ok
// receipt) and that the exact rendered text - severity label included - landed in
// the Slack channel.
func TestEmulatedSlackDelivery(t *testing.T) {
	base := slackBase(t)
	// A unique title so the assertion survives a channel that already holds
	// messages from a prior test in the same emulate process.
	title := fmt.Sprintf("deploy failed %d", time.Now().UnixNano())
	t.Setenv("SLACK_WEBHOOK_URL", base+"/services/aeon/bot/hook")

	res := channels.New().Send(context.Background(), channels.Message{
		Slack:    true,
		Title:    title,
		Body:     "stack trace line one\nline two",
		Severity: channels.Warn,
	})

	if res.Status != "delivered" {
		t.Fatalf("status = %q, want delivered (errors: %v)", res.Status, res.Errors)
	}
	if res.Receipts["slack"] != "ok" {
		t.Fatalf("slack receipt = %q, want ok", res.Receipts["slack"])
	}
	want := res.Rendered.Slack
	if !strings.Contains(want, "*[WARN] "+title+"*") {
		t.Fatalf("rendered text missing severity-labeled title: %q", want)
	}
	if got := history(t, base, generalChannel); !contains(got, want) {
		t.Fatalf("rendered message not found in slack channel.\nwant: %q\nhave: %v", want, got)
	}
}

// TestEmulatedSlackInfoUnlabeled proves an info-severity message carries no label
// prefix (routine output stays quiet) and still delivers end to end.
func TestEmulatedSlackInfoUnlabeled(t *testing.T) {
	base := slackBase(t)
	title := fmt.Sprintf("digest %d", time.Now().UnixNano())
	t.Setenv("SLACK_WEBHOOK_URL", base+"/services/aeon/bot/hook")

	res := channels.New().Send(context.Background(), channels.Message{
		Slack:    true,
		Title:    title,
		Body:     "all green",
		Severity: channels.Info,
	})
	if res.Status != "delivered" {
		t.Fatalf("status = %q, want delivered (errors: %v)", res.Status, res.Errors)
	}
	if strings.Contains(res.Rendered.Slack, "[WARN]") || strings.Contains(res.Rendered.Slack, "[ERROR]") {
		t.Fatalf("info message should not carry a severity label: %q", res.Rendered.Slack)
	}
	if got := history(t, base, generalChannel); !contains(got, res.Rendered.Slack) {
		t.Fatalf("info message not delivered.\nwant: %q\nhave: %v", res.Rendered.Slack, got)
	}
}

// TestEmulatedSlackErrorPropagates points the webhook at a non-webhook path on the
// same emulate host: the request connects but returns a non-2xx, so Send must
// surface a failed status and a slack error rather than a false "delivered".
func TestEmulatedSlackErrorPropagates(t *testing.T) {
	base := slackBase(t)
	t.Setenv("SLACK_WEBHOOK_URL", base+"/definitely-not-a-webhook")

	res := channels.New().Send(context.Background(), channels.Message{
		Slack:    true,
		Title:    "should not deliver",
		Body:     "x",
		Severity: channels.Error,
	})
	if res.Status != "failed" {
		t.Fatalf("status = %q, want failed", res.Status)
	}
	if res.Errors["slack"] == "" {
		t.Fatal("expected a slack error on a non-2xx webhook response")
	}
}
