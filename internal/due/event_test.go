package due

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/skill"
)

func TestMatchEvent(t *testing.T) {
	if Match(nil, "issues", "opened") {
		t.Fatal("empty on")
	}
	if !Match([]string{"issues"}, "issues", "opened") {
		t.Fatal("issues should match issues.opened")
	}
	if !Match([]string{"issues.opened"}, "issues", "opened") {
		t.Fatal("exact")
	}
	if Match([]string{"issues.opened"}, "issues", "edited") {
		t.Fatal("action mismatch")
	}
	if Match([]string{"pull_request"}, "issues", "opened") {
		t.Fatal("event mismatch")
	}
}

func TestGitHubEventInputPreservesIssueSource(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "event.json")
	payload := map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": "payload/spoof"},
		"sender":     map[string]any{"login": "reporter"},
		"issue": map[string]any{
			"id": 991, "node_id": "I_kwDO123", "number": 42,
			"html_url": "https://github.com/owner/repo/issues/42",
			"title":    "real bug", "body": "steps and impact",
			"user":   map[string]any{"login": "author"},
			"labels": []map[string]any{{"name": "bug"}, {"name": "security"}},
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}

	in := GitHubEventInput(p, "owner/repo", "issues")
	if in == nil || in.Version != 1 || in.Provider != "github" || in.Event != "issues" || in.Action != "opened" {
		t.Fatalf("event input = %+v", in)
	}
	if in.Repository != "owner/repo" {
		t.Fatalf("repository = %q, want trusted Actions repository", in.Repository)
	}
	if in.Sender != "reporter" || in.Issue == nil {
		t.Fatalf("source identity missing: %+v", in)
	}
	if in.Issue.Number != "42" || in.Issue.ID != 991 || in.Issue.NodeID != "I_kwDO123" || in.Issue.Author != "author" {
		t.Fatalf("issue identity missing: %+v", in.Issue)
	}
	if in.Issue.Body != "steps and impact" || in.Issue.URL == "" || len(in.Issue.Labels) != 2 {
		t.Fatalf("issue content missing: %+v", in.Issue)
	}
}

func TestGitHubEventInputBoundsIssueBody(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "event.json")
	body := strings.Repeat("x", maxIssueBodyBytes+100)
	b, err := json.Marshal(map[string]any{
		"action": "opened",
		"issue":  map[string]any{"number": 1, "body": body},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	in := GitHubEventInput(p, "owner/repo", "issues")
	if in == nil || in.Issue == nil || !in.Issue.BodyTruncated || len(in.Issue.Body) != maxIssueBodyBytes {
		t.Fatalf("body bound not recorded: %+v", in)
	}
	// The run-dir copy keeps the full capped body; the committed record keeps
	// only its digest and length.
	rec := in.ForLedger()
	sum := sha256.Sum256([]byte(in.Issue.Body))
	if rec.Issue.Body != "" || rec.Issue.BodySHA256 != hex.EncodeToString(sum[:]) || rec.Issue.BodyBytes != maxIssueBodyBytes || !rec.Issue.BodyTruncated {
		t.Fatalf("ledger copy = body %d bytes, sha %q, bytes %d, truncated %v", len(rec.Issue.Body), rec.Issue.BodySHA256, rec.Issue.BodyBytes, rec.Issue.BodyTruncated)
	}
	if len(in.Issue.Body) != maxIssueBodyBytes {
		t.Fatal("ForLedger must not clear the run-dir body")
	}
	if in := GitHubEventInput(filepath.Join(dir, "missing.json"), "owner/repo", "issues"); in != nil {
		t.Fatalf("missing payload produced input: %+v", in)
	}
}

func TestGitHubEventInputBoundsPayloadRepository(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "event.json")
	b, err := json.Marshal(map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": strings.Repeat("r", 10_000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	in := GitHubEventInput(p, "", "issues")
	if in == nil {
		t.Fatal("no event input")
	}
	if len(in.Repository) != 256 {
		t.Fatalf("payload repository not capped: %d bytes", len(in.Repository))
	}
}

func TestEventSkillsEnabledOnly(t *testing.T) {
	list := []*skill.Skill{
		{Name: "triage", Enabled: true, On: []string{"issues.opened"}},
		{Name: "off", Enabled: false, On: []string{"issues.opened"}},
		{Name: "hb", Enabled: true},
	}
	got := EventSkills(list, "issues", "opened")
	if len(got) != 1 || got[0] != "triage" {
		t.Fatalf("%v", got)
	}
}

func TestGitHubEventSummary(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "event.json")
	body := `{"action":"opened","issue":{"number":12,"title":"hello world"}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	action, summary := GitHubEvent(p)
	if action != "opened" {
		t.Fatalf("action %s", action)
	}
	if summary == "" || !strings.Contains(summary, "12") || !strings.Contains(summary, "hello") {
		t.Fatalf("summary %q", summary)
	}
}

// TestGitHubEventEdges covers the GitHub event parser branches the happy-path
// test leaves open - these are the real shapes a repository_dispatch /
// issues:opened trigger can carry (a PR instead of an issue, a long title, a
// string-typed number, and a malformed or missing payload).
func TestGitHubEventEdges(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("pull_request fallback when no issue", func(t *testing.T) {
		action, summary := GitHubEvent(write("pr.json", `{"action":"synchronize","pull_request":{"number":7,"title":"fix the thing"}}`))
		if action != "synchronize" {
			t.Fatalf("action %q", action)
		}
		if !strings.Contains(summary, "number=7") || !strings.Contains(summary, "fix the thing") {
			t.Fatalf("PR fields not read: %q", summary)
		}
	})

	t.Run("long title is truncated to 80", func(t *testing.T) {
		long := strings.Repeat("x", 200)
		_, summary := GitHubEvent(write("long.json", `{"action":"opened","issue":{"number":1,"title":"`+long+`"}}`))
		// summary is "github_event action=opened number=1 title=<title>", so the
		// title segment must be exactly 80 chars, not 200.
		title := summary[strings.Index(summary, "title=")+len("title="):]
		if len(title) != 80 {
			t.Fatalf("title truncated to %d chars, want 80", len(title))
		}
	})

	t.Run("string-typed number", func(t *testing.T) {
		_, summary := GitHubEvent(write("strnum.json", `{"action":"opened","issue":{"number":"42","title":"t"}}`))
		if !strings.Contains(summary, "number=42") {
			t.Fatalf("string number not read: %q", summary)
		}
	})

	t.Run("unreadable path", func(t *testing.T) {
		action, summary := GitHubEvent(filepath.Join(dir, "does-not-exist.json"))
		if action != "" || !strings.Contains(summary, "unreadable") {
			t.Fatalf("want unreadable sentinel, got action=%q summary=%q", action, summary)
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		action, summary := GitHubEvent(write("bad.json", `{not json`))
		if action != "" || !strings.Contains(summary, "not json") {
			t.Fatalf("want not-json sentinel, got action=%q summary=%q", action, summary)
		}
	})
}

// TestGitHubEventDedupeUnreadable pins #550: an unreadable payload yields no
// dedupe key. Built from the event name alone it collapsed every event of that
// type onto one key for the whole window.
func TestGitHubEventDedupeUnreadable(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.json")
	bad := filepath.Join(dir, "bad.json")
	for p, body := range map[string]string{empty: "", bad: "{not json"} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"", filepath.Join(dir, "missing.json"), empty, bad} {
		if key, label := GitHubEventDedupe(p, "acme/demo", "issues"); key != "" || label != "" {
			t.Errorf("GitHubEventDedupe(%q) = %q, %q; want no key", p, key, label)
		}
		if err := CheckGitHubEvent(p); err == nil {
			t.Errorf("CheckGitHubEvent(%q) = nil, want an error", p)
		}
	}
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte(`{"action":"opened","issue":{"number":3,"title":"t"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckGitHubEvent(good); err != nil {
		t.Fatalf("CheckGitHubEvent(good) = %v", err)
	}
	if key, _ := GitHubEventDedupe(good, "acme/demo", "issues"); key == "" {
		t.Fatal("a readable payload must yield a key")
	}
}

// TestGitHubEventDedupeComments pins #581: the comment id is part of the key
// for a comment event, so a second comment on the same issue within the
// window runs, while a redelivery of the same comment is still deduped.
func TestGitHubEventDedupeComments(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	comment := func(id int) string {
		return fmt.Sprintf(`{"action":"created","issue":{"number":7,"title":"Login bug"},"comment":{"id":%d,"body":"hi"}}`, id)
	}
	first, _ := GitHubEventDedupe(write("c1.json", comment(1001)), "acme/demo", "issue_comment")
	second, label := GitHubEventDedupe(write("c2.json", comment(1002)), "acme/demo", "issue_comment")
	again, _ := GitHubEventDedupe(write("c1-again.json", comment(1001)), "acme/demo", "issue_comment")
	if first == "" || second == "" {
		t.Fatalf("comment events must yield keys, got %q and %q", first, second)
	}
	if first == second {
		t.Fatalf("two comments on one issue share key %q", first)
	}
	if again != first {
		t.Fatalf("a redelivered comment got key %q, want %q", again, first)
	}
	if !strings.Contains(label, "comment 1002") {
		t.Fatalf("label %q does not name the comment", label)
	}

	// A review comment on a PR is keyed the same way.
	review := func(id int) string {
		return fmt.Sprintf(`{"action":"created","pull_request":{"number":9,"title":"t"},"comment":{"id":%d}}`, id)
	}
	r1, _ := GitHubEventDedupe(write("r1.json", review(1)), "acme/demo", "pull_request_review_comment")
	r2, _ := GitHubEventDedupe(write("r2.json", review(2)), "acme/demo", "pull_request_review_comment")
	if r1 == "" || r1 == r2 {
		t.Fatalf("review comments must get distinct keys, got %q and %q", r1, r2)
	}

	// Two comments on a discussion carry no issue number or title, so the
	// comment id is all that tells them apart.
	d1, _ := GitHubEventDedupe(write("d1.json", `{"action":"created","discussion":{"number":3},"comment":{"id":11}}`), "acme/demo", "discussion_comment")
	d2, _ := GitHubEventDedupe(write("d2.json", `{"action":"created","discussion":{"number":3},"comment":{"id":12}}`), "acme/demo", "discussion_comment")
	if d1 == "" || d1 == d2 {
		t.Fatalf("discussion comments must get distinct keys, got %q and %q", d1, d2)
	}
}

// TestGitHubEventDedupeNonCommentKeyUnchanged pins that events without a
// comment keep the four-part key, so sightings already recorded in a ledger
// before #581 still dedupe the same events.
func TestGitHubEventDedupeNonCommentKeyUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "issue.json")
	if err := os.WriteFile(p, []byte(`{"action":"opened","issue":{"number":7,"title":"Login bug"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	key, label := GitHubEventDedupe(p, "acme/demo", "issues")
	if want := SemanticKey("acme/demo", "#7", "issues.opened", "Login bug"); key != want {
		t.Fatalf("key = %q, want the four-part key %q", key, want)
	}
	if key != "2d1b26480607582f" {
		t.Fatalf("key = %q, want the pre-#581 value %q", key, "2d1b26480607582f")
	}
	if label != "acme/demo issues.opened #7 Login bug" {
		t.Fatalf("label = %q", label)
	}
}
