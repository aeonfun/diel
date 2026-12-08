package runner

import (
	"strings"
	"testing"
	"unicode/utf8"
)

const longDigest = `# Digest - 2026-11-09

Quiet day with five stories worth a look.

## Metrics
- stars: 1,204 (+31)
- forks: 88 (+2)
- open PRs: 14

## Top
1. Anthropic ships a new agent SDK with streaming tool calls - https://docs.anthropic.com/en/docs/agents-and-tools/agent-sdk/release-notes/2026/11/streaming-tool-calls
2. AWS adds sandboxed code execution to Bedrock agents - https://docs.aws.amazon.com/bedrock/latest/userguide/agents-code-interpreter-sandboxed-execution.html
3. Daytona cuts sandbox cold start under two seconds - https://www.daytona.io/dotfiles/how-we-cut-sandbox-cold-start-time-under-two-seconds-in-production
4. Vercel changes the fluid compute pricing again - https://vercel.com/changelog/fluid-compute-pricing-update-for-the-hobby-and-pro-plans
5. Railway ships private networking for every service - https://blog.railway.com/p/private-networking-for-every-service-by-default
`

func TestStructuredCardLongItems(t *testing.T) {
	t.Parallel()
	got := structuredCard(longDigest, 520)
	t.Logf("\n%s", got)
	if n := runes(got); n > 520 {
		t.Fatalf("%d runes over budget", n)
	}
	items := 0
	for _, l := range strings.Split(got, "\n") {
		if len(l) > 1 && l[0] >= '1' && l[0] <= '9' && l[1] == '.' {
			items++
		}
	}
	if items < 2 || !strings.Contains(got, "+"+string(rune('0'+5-items))+" more") {
		t.Errorf("want at least 2 Top items and a matching +N more, got %d:\n%s", items, got)
	}
	// The first item fits whole and stays whole; later ones fall back to the host.
	if !strings.Contains(got, "- docs.aws.amazon.com\n") || strings.Contains(got, "agents-code-interpreter") {
		t.Errorf("second item not shortened to its host:\n%s", got)
	}
}

func TestHostOnlyURLs(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in, want string }{
		{"bare", "see https://docs.aws.amazon.com/a/b?c=1 now", "see docs.aws.amazon.com now"},
		{"trailing dot", "read https://example.com/x/y.", "read example.com."},
		{"link target kept", "[post](https://example.com/very/long/path)", "[post](https://example.com/very/long/path)"},
		{"link text kept", "[https://example.com/a/b](https://example.com/a/b)", "[https://example.com/a/b](https://example.com/a/b)"},
		{"autolink kept", "<https://example.com/a/b>", "<https://example.com/a/b>"},
		{"code span kept", "run `curl https://example.com/a/b` then https://example.org/q", "run `curl https://example.com/a/b` then example.org"},
		{"no path", "https://example.com", "example.com"},
		{"two urls", "https://a.io/x and https://b.io/y", "a.io and b.io"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostOnlyURLs(tc.in); got != tc.want {
				t.Errorf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestShortenCardItem(t *testing.T) {
	t.Parallel()
	long := "1. " + strings.Repeat("alpha beta gamma ", 20)
	t.Run("short unchanged", func(t *testing.T) {
		in := "- stars: 12 - https://example.com/a/b/c"
		got, ok := shortenCardItem(in, 200, 200, true)
		if !ok || got != in {
			t.Errorf("changed: %q", got)
		}
	})
	t.Run("url to host", func(t *testing.T) {
		in := "1. A story - https://docs.aws.amazon.com/bedrock/latest/userguide/some-very-long-page-name.html"
		got, ok := shortenCardItem(in, 50, 80, true)
		if !ok || got != "1. A story - docs.aws.amazon.com" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("word boundary", func(t *testing.T) {
		got, ok := shortenCardItem(long, 100, 100, true)
		if !ok || runes(got) > 100 || !strings.HasSuffix(got, "…") || strings.HasSuffix(strings.TrimSuffix(got, "…"), "alph") {
			t.Errorf("bad trim %q", got)
		}
		if !utf8.ValidString(got) || runes(got) < cardItemMin {
			t.Errorf("too short or invalid %q", got)
		}
	})
	t.Run("not inside a link", func(t *testing.T) {
		in := "1. " + strings.Repeat("word ", 12) + "[a long link label here](https://example.com/some/path) and `a code span here` and **bold words here** tail"
		for n := 62; n < runes(in); n += 3 {
			got, ok := shortenCardItem(in, n, n, true)
			if !ok {
				continue
			}
			if markdownOpen(strings.TrimSuffix(got, "…")) {
				t.Fatalf("n=%d cut inside markup: %q", n, got)
			}
		}
	})
	t.Run("table row not trimmed", func(t *testing.T) {
		row := "| digest | " + strings.Repeat("note ", 30) + "|"
		if got, ok := shortenCardItem(row, 40, 60, false); ok {
			t.Errorf("trimmed a row: %q", got)
		}
	})
}

func TestStructuredCardShortItemsUnchanged(t *testing.T) {
	t.Parallel()
	in := "# T\n\nOutcome line.\n\n## L\n- one\n- two\n- three\n- four\n" + strings.Repeat("\nfiller text. ", 60)
	got := structuredCard(in, 520)
	want := "# T\n\nOutcome line.\n\n## L\n\n- one\n- two\n- three\n+1 more"
	if !strings.HasPrefix(got, want) {
		t.Errorf("short items changed:\n%s", got)
	}
}

// A message whose items are bold numbered paragraphs (engagement-act: no card,
// a 1,344-char result) was cut inside its first item, on an empty "draft:"
// line. The paragraphs are list items now: whole or trimmed items, then
// "+N more" (traces-improv aeon:uncapped-message-without-card).
func TestStructuredCardBoldNumberedParagraphs(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("Engagement drafts: 6 replies ready.\n")
	for i := 1; i <= 6; i++ {
		n := string(rune('0' + i))
		b.WriteString("\n**" + n + ". x.com/someone" + n + "/status/19876543210" + n + "**\n")
		b.WriteString("what: a thread about agent sandboxes and why cold start matters for evals\n")
		b.WriteString("link: https://x.com/someone" + n + "/status/19876543210" + n + "\n")
		b.WriteString("draft: \"we hit the same wall, cutting cold start to under 2s changed how often we could rerun\"\n")
	}
	text := b.String()
	if runes(text) <= maxCardRunes {
		t.Fatalf("fixture too short: %d runes", runes(text))
	}
	blocks := parseCardBlocks(text)
	if len(blocks) != 2 || blocks[1].kind != blockList || len(blocks[1].items) != 6 {
		t.Fatalf("blocks = %+v, want the outcome and one list of 6 items", blocks)
	}
	got := structuredCard(text, cardCutRunes)
	t.Logf("\n%s", got)
	if n := runes(got); n > cardCutRunes {
		t.Fatalf("%d runes over budget", n)
	}
	if !strings.HasPrefix(got, "Engagement drafts: 6 replies ready.") || !strings.Contains(got, "**2. ") {
		t.Errorf("want the outcome and at least two items:\n%s", got)
	}
	if !strings.Contains(got, " more") {
		t.Errorf("want a +N more line:\n%s", got)
	}
	if strings.HasSuffix(strings.TrimSpace(got), "draft:") {
		t.Errorf("card ends on an empty draft line:\n%s", got)
	}
}
