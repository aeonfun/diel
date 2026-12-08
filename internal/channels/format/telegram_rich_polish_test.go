package format

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRichCompactFooter(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string
	}{
		{"subscription line fits by dropping quota",
			"📥 189.1k · 📤 3.9k · ♻️ 86% · 💵 $0.18 list (sub) · ⏳ sub 21% · 🏷️ example-bot",
			[]string{"📥 189k 📤 3.9k ♻️ 86% 💵 $0.18 example-bot"}},
		{"short line keeps everything", "📥 1.0k · 📤 0.2k · 💵 $0.02 · 🏷️ x",
			[]string{"📥 1.0k 📤 0.2k 💵 $0.02 x"}},
		{"missing fields", "💵 $0.02 · 🏷️ inst", []string{"💵 $0.02 inst"}},
		{"name only", "🏷️ inst", []string{"inst"}},
		{"api priced and estimated", "📥 12.3k · 📤 1.1k · 💵 $0.31 est · 🏷️ a",
			[]string{"📥 12.3k 📤 1.1k 💵 ~$0.31 a"}},
		{"api priced exact", "📥 12.3k · 💵 $0.31 · ⏳ sub 5% · 🏷️ a",
			[]string{"📥 12.3k 💵 $0.31 ⏳ 5% a"}},
		{"alert kept whole on its own line",
			"📥 189.1k · 📤 3.9k · 💵 $0.18 list (sub) · 🏷️ example-bot · ⚠️ ran on codex after rate limit; stripped web",
			[]string{"📥 189k 📤 3.9k 💵 $0.18 example-bot", "⚠️ ran on codex after rate limit; stripped web"}},
		{"long name keeps name, drops items", "📥 189.1k · 📤 3.9k · 💵 $0.18 · 🏷️ a-very-long-instance-name",
			[]string{"📥 189k 💵 $0.18 a-very-long-instance-name"}},
		{"unknown part is left as it came", "hello · 🏷️ x", []string{"hello · 🏷️ x"}},
		{"empty", "  ", nil},
	}
	for _, c := range cases {
		got := RichCompactFooter(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
		if len(got) > 0 && got[0] != c.in && !strings.HasPrefix(got[0], "⚠") && richWidth(got[0]) > RichFooterBudget {
			t.Errorf("%s: %q is %d wide", c.name, got[0], richWidth(got[0]))
		}
	}
}

func TestRichLinkify(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"bare url", "see https://docs.aws.amazon.com/a/b.html now",
			`[{"text":["see ",{"text":"docs.aws.amazon.com","type":"url","url":"https://docs.aws.amazon.com/a/b.html"}," now"],"type":"paragraph"}]`},
		{"trailing punctuation stays out", "go to https://a.io/x.",
			`[{"text":["go to ",{"text":"a.io","type":"url","url":"https://a.io/x"},"."],"type":"paragraph"}]`},
		{"in parens", "(https://a.io/x)",
			`[{"text":["(",{"text":"a.io","type":"url","url":"https://a.io/x"},")"],"type":"paragraph"}]`},
		{"markdown link untouched", "[https://a.io/x](https://a.io/x)",
			`[{"text":{"text":"https://a.io/x","type":"url","url":"https://a.io/x"},"type":"paragraph"}]`},
		{"code untouched", "`https://a.io/x`", `[{"text":{"text":"https://a.io/x","type":"code"},"type":"paragraph"}]`},
		{"no host stays text", "https:// nope", `[{"text":"https:// nope","type":"paragraph"}]`},
		{"inside bold", "**https://a.io/x**",
			`[{"text":{"text":{"text":"a.io","type":"url","url":"https://a.io/x"},"type":"bold"},"type":"paragraph"}]`},
	}
	for _, c := range cases {
		got, _ := richJSON(t, c.md)
		if got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestRichItemLead(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Alpha - did a thing", "**Alpha** - did a thing"},
		{"Alpha : did a thing", "**Alpha** : did a thing"},
		{"A : b - c", "**A** : b - c"},
		{"no separator", "no separator"},
		{"- starts with sep", "- starts with sep"},
		{"**Done** - x", "**Done** - x"},
		{"https://a.io/x - y", "https://a.io/x - y"},
		{"[l](https://a.io) - y", "[l](https://a.io) - y"},
		{strings.Repeat("w", 101) + " - y", strings.Repeat("w", 101) + " - y"},
	}
	for _, c := range cases {
		if got := richItemLead(c.in); got != c.want {
			t.Errorf("%q: got %q want %q", c.in, got, c.want)
		}
	}
	got, _ := richJSON(t, "1. Alpha - beta")
	if !strings.Contains(got, `{"text":"Alpha","type":"bold"}`) {
		t.Errorf("list item lead not bold: %s", got)
	}
}

func TestRichOutcomeQuote(t *testing.T) {
	b, _ := MarkdownToRich("# T\n\nOutcome line.\n\n- a")
	got, _ := json.Marshal(RichOutcomeQuote(b))
	if !strings.Contains(string(got), `{"blocks":[{"text":"Outcome line.","type":"paragraph"}],"type":"blockquote"}`) {
		t.Errorf("not quoted: %s", got)
	}
	// A lone paragraph, a first block that is a list, and a long paragraph stay.
	for _, md := range []string{"only one", "- a\n\npara", "p\n\n" + "x", "x\n\n- a"} {
		b, _ := MarkdownToRich(md)
		out := RichOutcomeQuote(b)
		quoted := out[0]["type"] == "blockquote"
		if want := md == "p\n\nx" || md == "x\n\n- a"; quoted != want {
			t.Errorf("%q: quoted=%v", md, quoted)
		}
	}
	b, _ = MarkdownToRich(strings.Repeat("w ", 300) + "\n\n- a")
	if RichOutcomeQuote(b)[0]["type"] != "paragraph" {
		t.Error("long paragraph was quoted")
	}
	if before, _ := json.Marshal(b); true {
		RichOutcomeQuote(b)
		if after, _ := json.Marshal(b); string(before) != string(after) {
			t.Error("input mutated")
		}
	}
}

func TestRichTitleEmoji(t *testing.T) {
	cases := []struct{ title, want string }{
		{"digest", "📰"}, {"Heartbeat", "💓"}, {"improve", "🛠️"}, {"memory-flush", "🧹"},
		{"digest · inst", "📰"}, {"unknown-skill", "🤖"}, {"📰 digest", ""}, {"", ""}, {"✅ done", ""},
	}
	for _, c := range cases {
		if got := RichTitleEmoji(c.title); got != c.want {
			t.Errorf("%q: got %q want %q", c.title, got, c.want)
		}
	}
	b, _ := MarkdownToRich("# Digest - 2026-11-10\n\nx")
	if got := RichPrefixHeading(b, "📰")[0]["text"]; got != "📰 Digest - 2026-11-10" {
		t.Errorf("prefix: %v", got)
	}
	b, _ = MarkdownToRich("# 📰 Digest")
	if got := RichPrefixHeading(b, "📰")[0]["text"]; got != "📰 Digest" {
		t.Errorf("doubled: %v", got)
	}
	b, _ = MarkdownToRich("para")
	if got := RichPrefixHeading(b, "📰"); !reflect.DeepEqual(got, b) {
		t.Errorf("non-heading changed: %v", got)
	}
}
