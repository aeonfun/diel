package format

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Slack limits (https://api.slack.com/reference/block-kit). A section's mrkdwn
// text caps at 3000 characters and a header's plain text at 150; a message
// carries at most 50 blocks. Text is the notification fallback, kept under the
// 40000 characters Slack accepts. Sizes here are bytes, which never undercounts
// characters.
const (
	SlackSectionLimit = 3000
	SlackHeaderLimit  = 150
	SlackMaxBlocks    = 50
	SlackTextLimit    = 39000
)

// EscapeSlack escapes the three characters Slack's mrkdwn treats as control
// characters. Everything else is sent as written.
func EscapeSlack(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

var slackInline = dialect{
	esc:    EscapeSlack,
	bold:   func(s string) string { return "*" + s + "*" },
	italic: func(s string) string { return "_" + s + "_" },
	strike: func(s string) string { return "~" + s + "~" },
	code:   func(s string) string { return "`" + EscapeSlack(s) + "`" },
	link: func(label, url string) string {
		url = strings.ReplaceAll(EscapeSlack(url), "|", "%7C")
		return "<" + url + "|" + strings.ReplaceAll(label, "|", "¦") + ">"
	},
}

// slackHeading is slackInline without emphasis, since a heading is already
// wrapped in bold and Slack does not nest a bold inside a bold.
var slackHeading = func() dialect {
	d := slackInline
	id := func(s string) string { return s }
	d.bold, d.italic, d.strike = id, id, id
	return d
}()

// MarkdownToSlackMrkdwn converts markdown to Slack mrkdwn: **x** and __x__
// become *x*, *x* and _x_ become _x_, ~~x~~ becomes ~x~, [t](u) becomes <u|t>,
// headings bold lines, bullets "•" (nested "◦", indented), and tables an aligned
// code block (or one line per row when too wide, see TableMaxWidth). Code spans
// and fences keep their text; only & < > are escaped, as Slack requires.
func MarkdownToSlackMrkdwn(md string) string {
	return slackBlocks(parse(md), false)
}

func slackBlocks(blocks []block, quoted bool) string {
	var out []string
	for _, b := range blocks {
		switch b.kind {
		case blankBlock:
			out = append(out, "")
		case paraBlock:
			out = append(out, indent(b.depth)+inline(b.text, slackInline))
		case headingBlock:
			if b.text != "" {
				out = append(out, "*"+inline(b.text, slackHeading)+"*")
			}
		case ruleBlock:
			out = append(out, rule)
		case itemBlock:
			out = append(out, indent(b.depth)+bullet(b)+" "+inline(b.text, slackInline))
		case fenceBlock:
			if quoted {
				out = append(out, EscapeSlack(b.code))
				continue
			}
			// Slack shows a fence's language tag as code text, so it is dropped.
			out = append(out, "```\n"+EscapeSlack(b.code)+"\n```")
		case quoteBlock:
			inner := slackBlocks(b.inner, true)
			if quoted {
				out = append(out, inner)
				continue
			}
			lines := strings.Split(inner, "\n")
			for i, l := range lines {
				lines[i] = "> " + l
			}
			out = append(out, strings.Join(lines, "\n"))
		case tableBlock:
			if !quoted {
				if t, ok := alignedTable(b.rows, func(c string) string { return inline(c, plain(EscapeSlack)) }, unescapeSlack); ok {
					out = append(out, "```\n"+t+"\n```")
					continue
				}
			}
			out = append(out, flatTable(b.rows, slackInline)...)
		}
	}
	return strings.Join(out, "\n")
}

func unescapeSlack(s string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(s)
}

// SlackPayload is an incoming-webhook body: Block Kit blocks plus the text Slack
// shows in notifications and in clients that cannot render blocks.
type SlackPayload struct {
	Text   string           `json:"text"`
	Blocks []map[string]any `json:"blocks,omitempty"`
}

// SlackText is the mrkdwn fallback text for a message: the labeled title in
// bold, then the converted body, cut to SlackTextLimit.
func SlackText(title, label, md string) string {
	head := strings.TrimSpace(label + strings.TrimSpace(title))
	text := MarkdownToSlackMrkdwn(md)
	if head != "" {
		text = "*" + EscapeSlack(head) + "*\n" + text
	}
	text = strings.TrimSpace(text)
	if len(text) > SlackTextLimit {
		text = text[:runeCut(text, SlackTextLimit)] + "\n[truncated]"
	}
	return text
}

// SlackBlocks builds the Block Kit payload for a message: a header block with
// the labeled title, the converted body as mrkdwn sections of at most
// SlackSectionLimit split on paragraphs (a code block cut between sections is
// closed and reopened), then tail (for example an approval card's buttons). The
// whole stays within SlackMaxBlocks; sections that do not fit are replaced by a
// note saying how many were left out.
func SlackBlocks(title, label, md string, tail ...map[string]any) SlackPayload {
	p := SlackPayload{Text: SlackText(title, label, md)}
	if head := strings.TrimSpace(label + strings.TrimSpace(title)); head != "" {
		if utf8.RuneCountInString(head) > SlackHeaderLimit {
			r := []rune(head)
			head = string(r[:SlackHeaderLimit-3]) + "..."
		}
		p.Blocks = append(p.Blocks, map[string]any{
			"type": "header",
			"text": map[string]any{"type": "plain_text", "text": head, "emoji": true},
		})
	}
	chunks := SplitSlackSections(MarkdownToSlackMrkdwn(md), SlackSectionLimit)
	if room := SlackMaxBlocks - len(p.Blocks) - len(tail); room < 1 {
		chunks = nil
	} else if len(chunks) > room {
		left := len(chunks) - (room - 1)
		chunks = append(chunks[:room-1], fmt.Sprintf("_[truncated: %d more section(s) not shown; the full result is in the run output]_", left))
	}
	for _, c := range chunks {
		p.Blocks = append(p.Blocks, map[string]any{
			"type": "section",
			"text": map[string]any{"type": "mrkdwn", "text": c},
		})
	}
	p.Blocks = append(p.Blocks, tail...)
	return p
}

// SplitSlackSections splits mrkdwn into chunks of at most limit bytes, packing
// whole paragraphs, then whole lines, and cutting a single overlong line last
// (at a space when it can, never inside a rune). A chunk that ends inside a
// ``` code block gets a closing fence and the next chunk reopens it, so every
// chunk renders on its own.
func SplitSlackSections(text string, limit int) []string {
	text = strings.Trim(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	// Headroom for the "\n```" and "```\n" a fence rebalance adds.
	pack := max(1, limit-8)
	var raw []string
	if len(text) <= pack {
		raw = []string{text}
	} else {
		raw = packParts(strings.Split(text, "\n\n"), "\n\n", pack)
	}
	var out []string
	open := false
	for _, c := range raw {
		if open {
			c = "```\n" + c
		}
		if fences(c)%2 == 1 {
			c += "\n```"
			open = true
		} else {
			open = false
		}
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return out
}

func fences(s string) int {
	n := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			n++
		}
	}
	return n
}

// packParts greedily joins parts with sep into chunks of at most limit bytes,
// recursing from paragraphs to lines and hard-cutting a line as a last resort.
func packParts(parts []string, sep string, limit int) []string {
	var out []string
	cur := ""
	for _, p := range parts {
		glue := sep
		if cur == "" {
			glue = ""
		}
		if len(cur)+len(glue)+len(p) <= limit {
			cur += glue + p
			continue
		}
		if cur != "" {
			out = append(out, cur)
			cur = ""
		}
		switch {
		case len(p) <= limit:
			cur = p
		case sep == "\n\n":
			out = append(out, packParts(strings.Split(p, "\n"), "\n", limit)...)
		default:
			for len(p) > limit {
				cut := runeCut(p, limit)
				if sp := strings.LastIndexByte(p[:cut], ' '); sp >= limit/2 {
					cut = sp
				}
				out = append(out, p[:cut])
				p = strings.TrimLeft(p[cut:], " ")
			}
			cur = p
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func runeCut(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}
