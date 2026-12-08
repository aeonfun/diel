package format

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestConstructGolden pins what each markdown construct becomes on each
// channel. docs/formatting.md describes the same table in prose.
func TestConstructGolden(t *testing.T) {
	cases := []struct {
		name, md, telegram, slack string
	}{
		{"heading", "## Weekly *digest*", "<b>Weekly <i>digest</i></b>", "*Weekly digest*"},
		{"bold", "**a** and __b__", "<b>a</b> and <b>b</b>", "*a* and *b*"},
		{"italic", "*a* and _b_", "<i>a</i> and <i>b</i>", "_a_ and _b_"},
		{"strike", "~~gone~~", "<s>gone</s>", "~gone~"},
		{"nested emphasis", "**bold _and italic_**", "<b>bold <i>and italic</i></b>", "*bold _and italic_*"},
		{"snake case stays", "my_var_name and 2 * 3 * 4", "my_var_name and 2 * 3 * 4", "my_var_name and 2 * 3 * 4"},
		{"inline code", "run `a < b && **c**`", "run <code>a &lt; b &amp;&amp; **c**</code>", "run `a &lt; b &amp;&amp; **c**`"},
		{"fence with language", "```go\nif a < b {\n\t**x**\n}\n```", "<pre><code class=\"language-go\">if a &lt; b {\n\t**x**\n}</code></pre>", "```\nif a &lt; b {\n\t**x**\n}\n```"},
		{"fence without language", "```\nplain\n```", "<pre>plain</pre>", "```\nplain\n```"},
		{"blockquote", "> quoted **text**\n> second", "<blockquote>quoted <b>text</b>\nsecond</blockquote>", "> quoted *text*\n> second"},
		{"link", "see [PR #12](https://github.com/o/r/pull/12?a=1&b=2)", `see <a href="https://github.com/o/r/pull/12?a=1&amp;b=2">PR #12</a>`, "see <https://github.com/o/r/pull/12?a=1&amp;b=2|PR #12>"},
		{"bold link", "**[x](https://e.com)**", `<b><a href="https://e.com">x</a></b>`, "*<https://e.com|x>*"},
		{"relative link is text", "[notes](/memory/x.md)", "notes (/memory/x.md)", "notes (/memory/x.md)"},
		{"autolink", "<https://e.com/a>", `<a href="https://e.com/a">https://e.com/a</a>`, "<https://e.com/a|https://e.com/a>"},
		{"nested list", "- one\n  - two\n    - three\n- four", "• one\n   ◦ two\n      ◦ three\n• four", "• one\n   ◦ two\n      ◦ three\n• four"},
		{"ordered list", "1. first\n2. second", "1. first\n2. second", "1. first\n2. second"},
		{"task list", "- [ ] todo\n- [x] done", "☐ todo\n☑ done", "☐ todo\n☑ done"},
		{"table", "| Name | CI |\n|---|:-:|\n| foo | green |\n| a&b | <red> |", "<pre>Name  CI\n────  ─────\nfoo   green\na&amp;b   &lt;red&gt;</pre>", "```\nName  CI\n────  ─────\nfoo   green\na&amp;b   &lt;red&gt;\n```"},
		{"table with link flattens", "| PR | State |\n|---|---|\n| [#1](https://e.com/1) | **open** |", "<b>PR</b> | <b>State</b>\n<a href=\"https://e.com/1\">#1</a> | <b>open</b>", "*PR* | *State*\n<https://e.com/1|#1> | *open*"},
		{"rule", "a\n\n---\n\nb", "a\n\n" + rule + "\n\nb", "a\n\n" + rule + "\n\nb"},
		{"escaping", "1 < 2 & 3 > 2 <b>raw</b>", "1 &lt; 2 &amp; 3 &gt; 2 &lt;b&gt;raw&lt;/b&gt;", "1 &lt; 2 &amp; 3 &gt; 2 &lt;b&gt;raw&lt;/b&gt;"},
		{"backslash escape", `\*not italic\*`, "*not italic*", "*not italic*"},
		{"blank lines collapse", "a\n\n\n\nb", "a\n\nb", "a\n\nb"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MarkdownToTelegramHTML(c.md); got != c.telegram {
				t.Errorf("telegram:\n got %q\nwant %q", got, c.telegram)
			}
			if got := MarkdownToSlackMrkdwn(c.md); got != c.slack {
				t.Errorf("slack:\n got %q\nwant %q", got, c.slack)
			}
			checkTelegramHTML(t, MarkdownToTelegramHTML(c.md))
		})
	}
}

// TestWideTableFlattens: a table wider than TableMaxWidth is not laid out in a
// code block, where it would wrap into an unreadable grid on a phone.
func TestWideTableFlattens(t *testing.T) {
	md := "| Repository | Description |\n|---|---|\n| aeonfun/aeon-next | " + strings.Repeat("long ", 10) + "|"
	got := MarkdownToTelegramHTML(md)
	if strings.Contains(got, "<pre>") || !strings.HasPrefix(got, "<b>Repository</b> | <b>Description</b>\naeonfun/aeon-next | long") {
		t.Fatalf("wide table should flatten to rows: %q", got)
	}
}

// TestCrossedEmphasisStaysBalanced: markers that cross or never close still
// produce markup Telegram accepts.
func TestCrossedEmphasisStaysBalanced(t *testing.T) {
	for _, md := range []string{
		"**a *b** c*", "*a **b* c**", "**unclosed", "_a __b_ c__", "~~a **b~~ c**",
		"[x](https://e.com) **[y](https://e.com)", "`unclosed code **x**", "> **q\n> r**",
		"```\nunterminated fence <b>", "| a |\n|---|\n| **x |",
	} {
		checkTelegramHTML(t, MarkdownToTelegramHTML(md))
	}
}

// TestTelegramPlainUnescapes: the plain-text fallback drops tags and decodes
// entities, so the reader never sees markup.
func TestTelegramPlainUnescapes(t *testing.T) {
	h := MarkdownToTelegramHTML("**a < b** & [c](https://e.com)")
	if got := TelegramPlain(h); got != "a < b & c" {
		t.Fatalf("plain = %q", got)
	}
}

// TestSplitTelegramHTMLBalanced: a long converted message splits into parts
// under the limit, each with balanced tags, and a code block cut across a part
// is closed at the cut and reopened (with its language) in the next part.
func TestSplitTelegramHTMLBalanced(t *testing.T) {
	var md strings.Builder
	md.WriteString("# Report\n\n> **quoted " + strings.Repeat("_nested_ words ", 40) + "**\n\n")
	md.WriteString("```python\n" + strings.Repeat("print('x < y')  # 🚀 code line\n", 200) + "```\n\n")
	md.WriteString(strings.Repeat("- **bold** item with [a link](https://e.com/x?a=1&b=2) é\n", 80))
	h := MarkdownToTelegramHTML(md.String())
	parts := SplitTelegramHTML(h, 3900)
	if len(parts) < 3 {
		t.Fatalf("expected several parts, got %d", len(parts))
	}
	codeParts := 0
	var plain strings.Builder
	for i, p := range parts {
		if len(p) > 3900 {
			t.Fatalf("part %d is %d bytes", i, len(p))
		}
		if !utf8.ValidString(p) {
			t.Fatalf("part %d cut inside a rune", i)
		}
		marker := fmt.Sprintf("\n(%d/%d)", i+1, len(parts))
		if !strings.HasSuffix(p, marker) {
			t.Fatalf("part %d lacks marker %q", i, marker)
		}
		body := strings.TrimSuffix(p, marker)
		checkTelegramHTML(t, body)
		if strings.Contains(body, "print(") {
			codeParts++
			if !strings.Contains(body, `<pre><code class="language-python">`) {
				t.Fatalf("part %d holds code but does not open the code block: %q", i, body[:80])
			}
		}
		plain.WriteString(TelegramPlain(body))
	}
	if codeParts < 2 {
		t.Fatalf("the code block should span parts, got %d", codeParts)
	}
	if got := strings.Count(plain.String(), "print('x < y')"); got != 200 {
		t.Fatalf("code lines after split = %d, want 200", got)
	}
	if got := strings.Count(plain.String(), "item with a link"); got != 80 {
		t.Fatalf("list items after split = %d, want 80", got)
	}
}

// TestSplitTelegramHTMLEntityAndEmoji: a cut never lands inside an entity or an
// emoji, even with no newline or space to break at.
func TestSplitTelegramHTMLEntityAndEmoji(t *testing.T) {
	h := "<b>" + strings.Repeat("&amp;🚀&lt;", 800) + "</b>"
	for i, p := range SplitTelegramHTML(h, 3900) {
		if !utf8.ValidString(p) || len(p) > 3900 {
			t.Fatalf("part %d invalid (%d bytes)", i, len(p))
		}
		body := p[:strings.LastIndexByte(p, '\n')]
		checkTelegramHTML(t, body)
		trimmed := strings.TrimSuffix(strings.TrimPrefix(body, "<b>"), "</b>")
		if strings.NewReplacer("&amp;", "", "&lt;", "", "🚀", "").Replace(trimmed) != "" {
			t.Fatalf("part %d split an entity or rune: %q", i, trimmed[len(trimmed)-20:])
		}
	}
	if got := SplitTelegramHTML("<b>short</b>", 3900); len(got) != 1 || got[0] != "<b>short</b>" {
		t.Fatalf("a short message must go out unchanged: %q", got)
	}
}

// TestSplitTelegramHTMLPrefersParagraph: with a blank line in the back half of
// a part, the cut lands there rather than at a later newline.
func TestSplitTelegramHTMLPrefersParagraph(t *testing.T) {
	para := strings.Repeat("word ", 500)                       // 2500 bytes
	h := para + "\n\n" + strings.Repeat("line\n", 400) + "end" // forces a split
	parts := SplitTelegramHTML(h, 3900)
	if len(parts) != 2 || strings.TrimSuffix(parts[0], "\n(1/2)") != para {
		t.Fatalf("first part should be the whole first paragraph, got %q", parts[0][len(parts[0])-30:])
	}
}

// TestSlackSectionsUnderLimit: a long body becomes sections of at most 3000
// bytes, and a code block split between sections is closed and reopened.
func TestSlackSectionsUnderLimit(t *testing.T) {
	md := strings.Repeat("Paragraph with **bold** text and a [link](https://e.com).\n\n", 60) +
		"```\n" + strings.Repeat("code line < here\n", 300) + "```\n\n" + strings.Repeat("tail line\n", 50)
	p := SlackBlocks("digest", "", md)
	if p.Blocks[0]["type"] != "header" {
		t.Fatalf("first block = %v, want a header", p.Blocks[0]["type"])
	}
	sections := 0
	for _, b := range p.Blocks[1:] {
		text := b["text"].(map[string]any)["text"].(string)
		sections++
		if len(text) > SlackSectionLimit {
			t.Fatalf("section is %d bytes, over %d", len(text), SlackSectionLimit)
		}
		if fences(text)%2 != 0 {
			t.Fatalf("section leaves a code block open: %q", text[len(text)-40:])
		}
	}
	if sections < 3 {
		t.Fatalf("expected the body split into several sections, got %d", sections)
	}
	if !strings.HasPrefix(p.Text, "*digest*\n") || !strings.Contains(p.Text, "<https://e.com|link>") {
		t.Fatalf("fallback text = %q", p.Text[:60])
	}
	if _, err := json.Marshal(p); err != nil {
		t.Fatal(err)
	}
}

// TestSlackBlocksCap: a body too long for 50 blocks keeps the first sections,
// ends with a truncation note, and leaves room for the tail blocks.
func TestSlackBlocksCap(t *testing.T) {
	md := strings.Repeat(strings.Repeat("x", 2900)+"\n\n", 80)
	tail := []map[string]any{{"type": "context"}, {"type": "actions"}}
	p := SlackBlocks("big", "[WARN] ", md, tail...)
	if len(p.Blocks) != SlackMaxBlocks {
		t.Fatalf("blocks = %d, want %d", len(p.Blocks), SlackMaxBlocks)
	}
	note := p.Blocks[len(p.Blocks)-3]["text"].(map[string]any)["text"].(string)
	if !strings.Contains(note, "truncated: 34 more section(s)") {
		t.Fatalf("last section should be the truncation note, got %q", note)
	}
	if p.Blocks[len(p.Blocks)-2]["type"] != "context" || p.Blocks[len(p.Blocks)-1]["type"] != "actions" {
		t.Fatal("tail blocks must close the message")
	}
	if h := p.Blocks[0]["text"].(map[string]any)["text"]; h != "[WARN] big" {
		t.Fatalf("header = %q", h)
	}
}

// TestSlackHeaderCapped: a header longer than Slack's 150 characters is cut.
func TestSlackHeaderCapped(t *testing.T) {
	p := SlackBlocks(strings.Repeat("é", 400), "", "body")
	h := p.Blocks[0]["text"].(map[string]any)["text"].(string)
	if utf8.RuneCountInString(h) != SlackHeaderLimit || !strings.HasSuffix(h, "...") {
		t.Fatalf("header is %d characters: %q", utf8.RuneCountInString(h), h)
	}
	if empty := SlackBlocks("", "", ""); len(empty.Blocks) != 0 {
		t.Fatalf("an empty message has no blocks: %+v", empty.Blocks)
	}
}

// checkTelegramHTML fails when s holds a tag Telegram does not support or tags
// that do not nest and close properly.
func checkTelegramHTML(t *testing.T, s string) {
	t.Helper()
	allowed := map[string]bool{"b": true, "i": true, "s": true, "code": true, "pre": true, "a": true, "blockquote": true}
	var stack []string
	for _, tok := range tokenize(s) {
		switch {
		case tok.tag == "":
			if strings.ContainsAny(tok.s, "<>") {
				t.Fatalf("unescaped %q in %q", tok.s, s)
			}
			if tok.s == "&" {
				t.Fatalf("bare & in %q", s)
			}
		case tok.tag[0] == '/':
			if len(stack) == 0 || "/"+stack[len(stack)-1] != tok.tag {
				t.Fatalf("misnested %s in %q", tok.s, s)
			}
			stack = stack[:len(stack)-1]
		default:
			if !allowed[tok.tag] {
				t.Fatalf("unsupported tag %s in %q", tok.s, s)
			}
			stack = append(stack, tok.tag)
		}
	}
	if len(stack) > 0 {
		t.Fatalf("unclosed %v in %q", stack, s)
	}
}

// FuzzTelegramHTML: whatever the markdown, the Telegram HTML uses only
// supported tags, nests and closes them, and splits into balanced parts, and
// the Slack sections stay under their limit with every code block closed.
func FuzzTelegramHTML(f *testing.F) {
	for _, s := range []string{
		"# h\n**b** _i_ ~~s~~ `c` [l](https://e.com)", "> q\n> - a\n>   - b", "```go\nx < y\n```",
		"| a | b |\n|---|---|\n| **1** | [2](https://e.com) |", "**a *b** c*", "<b>&amp;</b>", "- [x] t\n1. o",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, md string) {
		h := MarkdownToTelegramHTML(md)
		checkTelegramHTML(t, h)
		parts := SplitTelegramHTML(h, 200)
		for i, p := range parts {
			if len(parts) == 1 {
				checkTelegramHTML(t, p)
				continue
			}
			if len(p) > 200 && !strings.Contains(p, "href") {
				t.Fatalf("part %d is %d bytes, over 200: %q", i, len(p), p)
			}
			checkTelegramHTML(t, strings.TrimSuffix(p, fmt.Sprintf("\n(%d/%d)", i+1, len(parts))))
		}
		for _, sec := range SplitSlackSections(MarkdownToSlackMrkdwn(md), 100) {
			if len(sec) > 100 || fences(sec)%2 != 0 {
				t.Fatalf("slack section %d bytes, fences %d: %q", len(sec), fences(sec), sec)
			}
		}
	})
}

// TestFooterLineRendersAsIs: the run footer (usage, then the instance name)
// reaches both channels unchanged, a hyphen or underscore in the name
// included.
func TestFooterLineRendersAsIs(t *testing.T) {
	line := "📥 1.0k · 📤 10 · 💵 $0.02 · 🏷️ my_lab-instance"
	if got := MarkdownToTelegramHTML("result\n\n" + line); got != "result\n\n"+line {
		t.Fatalf("telegram: %q", got)
	}
	if got := MarkdownToSlackMrkdwn("result\n\n" + line); got != "result\n\n"+line {
		t.Fatalf("slack: %q", got)
	}
}
