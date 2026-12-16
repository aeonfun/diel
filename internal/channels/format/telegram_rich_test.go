package format

import (
	"encoding/json"
	"strings"
	"testing"
)

func richJSON(t *testing.T, md string) (string, string) {
	t.Helper()
	b, reason := MarkdownToRich(md)
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), reason
}

// TestRichConstructs pins what each markdown construct becomes as rich blocks.
func TestRichConstructs(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"heading", "# Top", `[{"size":3,"text":"Top","type":"heading"}]`},
		{"deep heading is bold", "## Top\n### Sub", `[{"text":{"text":"Top","type":"bold"},"type":"paragraph"},{"text":{"text":"Sub","type":"bold"},"type":"paragraph"}]`},
		{"paragraph inline", "a **b** *c* ~~d~~ `e` [f](https://e.com)",
			`[{"text":["a ",{"text":"b","type":"bold"}," ",{"text":"c","type":"italic"}," ",{"text":"d","type":"strikethrough"}," ",{"text":"e","type":"code"}," ",{"text":"f","type":"url","url":"https://e.com"}],"type":"paragraph"}]`},
		{"nested emphasis", "**a _b_**", `[{"text":{"text":["a ",{"text":"b","type":"italic"}],"type":"bold"},"type":"paragraph"}]`},
		{"relative link is text", "[n](/x.md)", `[{"text":"n (/x.md)","type":"paragraph"}]`},
		{"raw html stays text", "<b>x</b> & y", `[{"text":"\u003cb\u003ex\u003c/b\u003e \u0026 y","type":"paragraph"}]`},
		{"nested list", "- one\n  - two\n- three",
			`[{"items":[{"blocks":[{"text":"one","type":"paragraph"},{"items":[{"blocks":[{"text":"two","type":"paragraph"}]}],"type":"list"}]},{"blocks":[{"text":"three","type":"paragraph"}]}],"type":"list"}]`},
		{"ordered and task", "3. a\n4. b\n\n- [x] done",
			`[{"items":[{"blocks":[{"text":"a","type":"paragraph"}],"type":"1","value":3},{"blocks":[{"text":"b","type":"paragraph"}],"type":"1","value":4}],"type":"list"},{"items":[{"blocks":[{"text":"done","type":"paragraph"}],"has_checkbox":true,"is_checked":true}],"type":"list"}]`},
		{"code", "```go\nx < 1\n```", `[{"language":"go","text":"x \u003c 1","type":"pre"}]`},
		{"quote", "> q **b**", `[{"blocks":[{"text":["q ",{"text":"b","type":"bold"}],"type":"paragraph"}],"type":"blockquote"}]`},
		{"table keeps links", "| A | B |\n|---|---|\n| [x](https://e.com) | 2 |",
			`[{"cells":[[{"is_header":true,"text":"A"},{"is_header":true,"text":"B"}],[{"text":{"text":"x","type":"url","url":"https://e.com"}},{"text":"2"}]],"is_bordered":true,"type":"table"}]`},
		{"rule", "a\n\n---\n\nb", `[{"text":"a","type":"paragraph"},{"type":"divider"},{"text":"b","type":"paragraph"}]`},
	}
	for _, c := range cases {
		got, reason := richJSON(t, c.md)
		if got != c.want || reason != "" {
			t.Errorf("%s:\n got  %s (%q)\n want %s", c.name, got, reason, c.want)
		}
	}
}

// TestRichLongCodeFolds: a long listing is wrapped in a collapsed details block.
func TestRichLongCodeFolds(t *testing.T) {
	got, _ := richJSON(t, "```\n"+strings.Repeat("l\n", 40)+"```")
	if !strings.Contains(got, `"type":"details"`) || !strings.Contains(got, `"summary":"Code (40 lines)"`) {
		t.Fatalf("long code should fold: %s", got)
	}
}

// TestRichControlCharsCannotForgeFormatting: the converter's internal markers
// in the input are dropped, never read as formatting.
func TestRichControlCharsCannotForgeFormatting(t *testing.T) {
	got, _ := richJSON(t, "a\x01b\x03evil\x02 c")
	if got != `[{"text":"abevil c","type":"paragraph"}]` {
		t.Fatalf("got %s", got)
	}
}

// TestRichLimits: a message over a documented limit reports why, so the caller
// sends HTML instead.
func TestRichLimits(t *testing.T) {
	cases := []struct{ name, md, reason string }{
		{"text", strings.Repeat("x", RichMaxChars+1), "over the text limit"},
		{"blocks", strings.Repeat("line\n\n", RichMaxBlocks+1), "over the block limit"},
		{"columns", "|" + strings.Repeat(" a |", RichMaxCols+1) + "\n|" + strings.Repeat("---|", RichMaxCols+1), "table too wide"},
		{"depth", deepList(RichMaxDepth), "nested too deep"},
		{"under", strings.Repeat("x", RichMaxChars), ""},
	}
	for _, c := range cases {
		if _, reason := MarkdownToRich(c.md); reason != c.reason {
			t.Errorf("%s: reason %q, want %q", c.name, reason, c.reason)
		}
	}
}

// deepList is a list nested n levels, each level indented two more columns.
func deepList(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(strings.Repeat("  ", i) + "- x\n")
	}
	return b.String()
}

func TestRichFooterAndTitles(t *testing.T) {
	b, _ := json.Marshal(RichFooter(" a **b** "))
	if want := `[{"type":"divider"},{"text":["a ",{"text":"b","type":"bold"}],"type":"footer"}]`; string(b) != want {
		t.Fatalf("footer %s", b)
	}
	if RichFooter("  ") != nil {
		t.Fatal("blank footer should be empty")
	}
	same := [][2]string{{"digest", "Digest - 2026-11-10"}, {"Digest", "**digest**"}, {"Digest 2026-11-10", "digest"}}
	for _, c := range same {
		if !RichSameTitle(c[0], c[1]) {
			t.Errorf("%q should equal %q", c[0], c[1])
		}
	}
	if RichSameTitle("digest", "Digest of things") || RichSameTitle("", "") {
		t.Error("different or empty titles must not match")
	}
	if got := RichFirstHeading("\n## Digest - 1\ntext"); got != "Digest - 1" {
		t.Errorf("first heading %q", got)
	}
	if got := RichFirstHeading("text\n# H"); got != "" {
		t.Errorf("first heading %q", got)
	}
}
