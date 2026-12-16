package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestFormatPreview: `diel format` prints the Telegram HTML parts or the
// Slack webhook payload for a markdown file, and rejects a missing channel.
func TestFormatPreview(t *testing.T) {
	md := "## Top\n\n**Merge** [#1](https://e.com/1)\n"
	var out bytes.Buffer
	if code := runFormat([]string{"--channel", "telegram", "--json", "-"}, strings.NewReader(md), &out); code != 0 {
		t.Fatalf("telegram exit %d", code)
	}
	var parts []string
	if err := json.Unmarshal(out.Bytes(), &parts); err != nil || len(parts) != 1 {
		t.Fatalf("telegram --json = %q (%v)", out.String(), err)
	}
	if want := "<b>Top</b>\n\n<b>Merge</b> <a href=\"https://e.com/1\">#1</a>"; parts[0] != want {
		t.Fatalf("telegram part = %q, want %q", parts[0], want)
	}

	out.Reset()
	if code := runFormat([]string{"--channel", "slack", "--title", "digest", "-"}, strings.NewReader(md), &out); code != 0 {
		t.Fatalf("slack exit %d", code)
	}
	var p struct {
		Text   string           `json:"text"`
		Blocks []map[string]any `json:"blocks"`
	}
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || len(p.Blocks) != 2 || p.Blocks[0]["type"] != "header" {
		t.Fatalf("slack payload = %q (%v)", out.String(), err)
	}
	if !strings.Contains(p.Text, "<https://e.com/1|#1>") {
		t.Fatalf("slack text = %q", p.Text)
	}

	if code := runFormat([]string{"-"}, strings.NewReader(md), &out); code != 2 {
		t.Fatalf("a missing --channel should be a usage error, got %d", code)
	}
}

// TestFormatRichPreview: --rich prints the rich message blocks, or says why the
// message goes out as HTML instead.
func TestFormatRichPreview(t *testing.T) {
	var out bytes.Buffer
	if code := runFormat([]string{"--channel", "telegram", "--rich", "--json", "--title", "t", "-"}, strings.NewReader("## Top\n\n- a\n"), &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var p struct {
		RichMessage struct {
			Blocks []map[string]any `json:"blocks"`
		} `json:"rich_message"`
	}
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || len(p.RichMessage.Blocks) != 3 || p.RichMessage.Blocks[2]["type"] != "list" {
		t.Fatalf("rich --json = %q (%v)", out.String(), err)
	}
	out.Reset()
	if code := runFormat([]string{"--channel", "telegram", "--rich", "-"}, strings.NewReader(strings.Repeat("x", 40000)), &out); code != 0 || !strings.Contains(out.String(), "over the text limit") {
		t.Fatalf("over-limit = %d %q", code, out.String())
	}
	if code := runFormat([]string{"--channel", "slack", "--rich", "-"}, strings.NewReader("x"), &out); code != 2 {
		t.Fatalf("--rich is Telegram only, got %d", code)
	}
}
