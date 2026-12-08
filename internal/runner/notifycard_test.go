package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFreshNotifyCard(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rel := filepath.Join("output", "sample", "card.md")
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "full", true); body != "full" || quiet {
		t.Fatalf("missing card: %q, %v", body, quiet)
	}
	if err := os.WriteFile(p, []byte("Short result\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if body, quiet := freshNotifyCard(root, rel, fi.ModTime(), "full", true); body != "full" || quiet {
		t.Fatalf("stale card: %q, %v", body, quiet)
	}
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "full", true); body != "Short result" || quiet {
		t.Fatalf("fresh card: %q, %v", body, quiet)
	}
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "failed result", false); body != "failed result" || quiet {
		t.Fatalf("failed run must use canonical result: %q, %v", body, quiet)
	}
	if err := os.WriteFile(p, []byte(noNotifyCard), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, quiet := freshNotifyCard(root, rel, time.Time{}, "full", true); !quiet {
		t.Fatal("successful quiet card should suppress notification")
	}
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "full", false); body != "full" || quiet {
		t.Fatalf("failed run must notify: %q, %v", body, quiet)
	}
	card := strings.Repeat("a", 590)
	if err := os.WriteFile(p, []byte(card), 0o644); err != nil {
		t.Fatal(err)
	}
	if body, _ := freshNotifyCard(root, rel, time.Time{}, "full", true); body != card {
		t.Fatalf("a card inside the slack must be sent whole: %d bytes", len(body))
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 1200)), 0o644); err != nil {
		t.Fatal(err)
	}
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "full", true); quiet || !strings.HasSuffix(body, "More: output/sample/latest.md") || len(body) > maxCardRunes {
		t.Fatalf("long card: %d bytes, quiet %v", len(body), quiet)
	}
}

// sentResult is a heartbeat result that still has something to show, for
// tests of the send path: a bare HEARTBEAT_OK is a quietResult and sends
// nothing.
const sentResult = "HEARTBEAT_OK\nall checks passed"

// TestQuietResult: a successful run whose whole message is one all-clear line
// (HEARTBEAT_OK, IMPROVE_QUIET - ..., DIGEST_OK - nothing new) sends nothing;
// a longer result, a failed run or ordinary text still does.
func TestQuietResult(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"HEARTBEAT_OK", " HEARTBEAT_OK\n", "IMPROVE_QUIET - 0 notes merged, 1 open items, nothing due", "DIGEST_OK - nothing new", "SKILL_HEALTH_OK", "CSV_OK - nothing new", "BD_RADAR_SKIP - no new leads"} {
		if !quietResult(s) {
			t.Errorf("quietResult(%q) = false, want quiet", s)
		}
	}
	for _, s := range []string{"", "SKILL_HEALTH_OK\n| skill | rank |", "1 thing needs you, nothing handed to evolve", "HEARTBEAT_OKAY", "ok HEARTBEAT_OK", "Heartbeat_OK", "OK"} {
		if quietResult(s) {
			t.Errorf("quietResult(%q) = true, want it sent", s)
		}
	}
	root := t.TempDir()
	rel := filepath.Join("output", "heartbeat", "card.md")
	if body, quiet := freshNotifyCard(root, rel, time.Time{}, "HEARTBEAT_OK", true); !quiet || body != "HEARTBEAT_OK" {
		t.Fatalf("all-clear result: %q, quiet %v, want quiet", body, quiet)
	}
	if _, quiet := freshNotifyCard(root, rel, time.Time{}, "HEARTBEAT_OK", false); quiet {
		t.Fatal("a failed run must notify even when its text reads all-clear")
	}
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("IMPROVE_QUIET - 0 notes merged, 1 open items, nothing due\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, quiet := freshNotifyCard(root, rel, time.Time{}, "full report", true); !quiet {
		t.Fatal("an all-clear card should be quiet")
	}
}

// A successful run with no fresh card.md sends its result under the card cap,
// not the whole digest (traces-improv aeon:uncapped-message-without-card).
// The cut ends on a whole line and points at the full result; a short result
// and a failed run's result are sent as they are.
func TestFreshNotifyCardCapsAResultWithoutACard(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rel := filepath.Join("output", "fetch-tweets", "card.md")
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "**Item** a tweet worth reading, with its link and why it matters")
	}
	digest := strings.Join(lines, "\n")
	body, quiet := freshNotifyCard(root, rel, time.Time{}, digest, true)
	if quiet || utf8.RuneCountInString(body) > maxCardRunes || !strings.HasSuffix(body, "\n\nMore: output/fetch-tweets/latest.md") {
		t.Fatalf("an uncarded long result was not capped: %d runes, quiet %v\n%s", utf8.RuneCountInString(body), quiet, body)
	}
	kept := strings.TrimSuffix(body, "\n\nMore: output/fetch-tweets/latest.md")
	if !strings.HasSuffix(kept, lines[0]) {
		t.Fatalf("the cut did not end on a whole line: %q", kept[len(kept)-40:])
	}
	// An empty fresh card falls back to the result, capped the same way.
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := freshNotifyCard(root, rel, time.Time{}, digest, true); got != body {
		t.Fatalf("an empty card did not cap the result: %d runes", utf8.RuneCountInString(got))
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	short := "Three new tweets.\n"
	if got, _ := freshNotifyCard(root, rel, time.Time{}, short, true); got != short {
		t.Fatalf("a short result was changed: %q", got)
	}
	if got, quiet := freshNotifyCard(root, rel, time.Time{}, digest, false); got != digest || quiet {
		t.Fatal("a failed run's result must be sent as it is")
	}
	// One long line with no break still gets cut to the cap.
	if got, _ := freshNotifyCard(root, rel, time.Time{}, strings.Repeat("x", 2000), true); utf8.RuneCountInString(got) > maxCardRunes {
		t.Fatalf("a long single line was not capped: %d runes", utf8.RuneCountInString(got))
	}
}

const digestResult = `# Digest - 2026-11-09

## Metrics
- stars: aeonfun/aeon 4,210 (+37), acme/agent 1,120 (+12), aeonfun/aeon-next 310 (+4)
- merged: 14 PRs, 62 CI runs (last 1d)
- traffic: 1,840 visits, 5,210 page views, 3.2% bounce

## Top
1. Anthropic ships a new agent SDK release with scheduled tasks - why: Aeon and Aeon Next both depend on its tool loop - https://example.com/anthropic-agent-sdk-release-notes
2. Telegram adds rich message blocks to the Bot API - why: the rich card path can drop its HTML split fallback - https://example.com/telegram-bot-api-rich-blocks-changelog
3. Uniswap v4 hook audit tooling gets a fuzz harness - why: the sc-audit skill could reuse it for hook invariants - https://example.com/uniswap-v4-hook-fuzz-harness
4. OpenRouter adds per-key spend caps - why: removes a custom budget guard we maintain - https://example.com/openrouter-per-key-spend-caps
5. Daytona cuts sandbox cold start under two seconds - why: bench cells start faster - https://example.com/daytona-fast-cold-start

## Watch
- none
`

func TestCapCardStructured(t *testing.T) {
	t.Parallel()
	const more = "\n\nMore: output/x/latest.md"
	bigPara := strings.Repeat("word ", 400)
	under := "# Title\n\nShort result with **bold** and a [link](https://example.com/x).\n\n- a\n- b\n"
	cases := []struct {
		name  string
		in    string
		check func(t *testing.T, got string)
	}{
		{"digest", digestResult, func(t *testing.T, got string) {
			for _, w := range []string{"# Digest - 2026-11-09", "## Metrics", "- stars:", "## Top", "1. Anthropic", "+2 more"} {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in\n%s", w, got)
				}
			}
			if strings.Contains(got, "## Watch") || strings.Contains(got, "none") {
				t.Errorf("an empty section was kept:\n%s", got)
			}
		}},
		{"table", "# Rank\n\nSkill health this week.\n\n## Table\n| skill | rank | note |\n|---|---|---|\n" + strings.Repeat("| digest | 1 | fine and quick to read |\n", 30), func(t *testing.T, got string) {
			if !strings.Contains(got, "|---|---|---|") || !strings.Contains(got, "+27 more") || strings.Count(got, "| digest |") != 3 {
				t.Errorf("table not kept as header + 3 rows + more:\n%s", got)
			}
		}},
		{"fence", "# Scan\n\nFound one issue.\n\n```\n" + strings.Repeat("line of output\n", 80) + "```\n\n- next item\n", func(t *testing.T, got string) {
			if strings.Count(got, "```")%2 != 0 {
				t.Errorf("cut inside a fence:\n%s", got)
			}
		}},
		{"small fence kept whole", "# Scan\n\nFound one issue.\n\n```\nfoo --bar\n```\n\n" + strings.Repeat("filler text here. ", 50), func(t *testing.T, got string) {
			if !strings.Contains(got, "```\nfoo --bar\n```") {
				t.Errorf("fence lost:\n%s", got)
			}
		}},
		{"unicode", "# Résumé 📰\n\n" + strings.Repeat("Ünïcödé 日本語 text ", 5) + "\n\n- " + strings.Repeat("日本語のとても長い項目 ", 12) + "\n- two\n- three\n- four\n- five\n" + strings.Repeat("\nplain filler 😀", 40), func(t *testing.T, got string) {
			if !utf8.ValidString(got) || !strings.Contains(got, "+2 more") {
				t.Errorf("bad unicode card:\n%s", got)
			}
		}},
		{"empty sections", "# Report\n\nAll good.\n\n## Findings\n\nnone\n\n## Notes\n- n/a\n\n## Todo\n- ship it\n\n" + strings.Repeat("padding text. ", 60), func(t *testing.T, got string) {
			if strings.Contains(got, "## Findings") || strings.Contains(got, "## Notes") || !strings.Contains(got, "## Todo\n\n- ship it") {
				t.Errorf("empty sections not dropped:\n%s", got)
			}
		}},
		{"one huge paragraph", "# T\n\nLead [a link with words](https://example.com) and `code span` " + bigPara, func(t *testing.T, got string) {
			if !strings.Contains(got, "…") || strings.Contains(got, "wor…") {
				t.Errorf("not cut at a word:\n%s", got)
			}
		}},
		{"link not cut", strings.Repeat("x ", 255) + "[a long link label here](https://example.com/path) tail " + strings.Repeat("y ", 100), func(t *testing.T, got string) {
			if strings.Contains(got, "[a long") {
				t.Errorf("link cut:\n%s", got)
			}
		}},
		{"trailing heading", "# T\n\nOutcome.\n\n## A\n" + strings.Repeat("- an item that takes room in the card\n", 3) + "\n" + strings.Repeat("filler sentence. ", 40) + "\n\n## Last\n\nfinal words", func(t *testing.T, got string) {
			lines := strings.Split(strings.TrimSuffix(got, more), "\n")
			if strings.HasPrefix(lines[len(lines)-1], "#") {
				t.Errorf("ends on a heading:\n%s", got)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := capCard(tc.in, "output/x/card.md")
			if n := utf8.RuneCountInString(got); n > maxCardRunes {
				t.Fatalf("%d runes over the cap:\n%s", n, got)
			}
			if !strings.HasSuffix(got, more) {
				t.Fatalf("no More pointer:\n%s", got)
			}
			if !utf8.ValidString(got) {
				t.Fatal("invalid utf8")
			}
			trimmed := strings.TrimSuffix(got, more)
			if lines := strings.Split(trimmed, "\n"); strings.HasPrefix(lines[len(lines)-1], "#") && len(lines) > 1 {
				t.Errorf("ends on a heading:\n%s", got)
			}
			tc.check(t, trimmed)
		})
	}
	if got := capCard(under, "output/x/card.md"); got != under {
		t.Errorf("under-limit result changed: %q", got)
	}
	exact := strings.Repeat("é", maxCardRunes)
	if got := capCard(exact, "output/x/card.md"); got != exact {
		t.Error("a result of exactly the limit was changed")
	}
}

func TestCapCardDigestSnapshot(t *testing.T) {
	t.Parallel()
	got := capCard(digestResult, "output/digest/card.md")
	t.Logf("\n%s", got)
	if strings.Contains(strings.TrimSuffix(got, "\n\nMore: output/digest/latest.md"), "## Top\n\nMore") {
		t.Fatal("empty Top heading")
	}
}

// The card rule skills read names the engine's own cap: a skill told "under
// 500" as a hard limit rewrote a 504-character card twice (traces-improv
// aeon:card-rewrite-loop) though the engine sends up to maxCardRunes.
func TestAgentsCardRuleStatesTheEngineCap(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "scaffold", "templates", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("up to %d characters as written", maxCardRunes); !strings.Contains(string(b), want) {
		t.Fatalf("AGENTS.md card rule does not say %q", want)
	}
}
