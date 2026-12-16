package format

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Telegram's documented limits for one rich message (Bot API, "Rich Message
// Limits"). A message over any of them is not sent as a rich message.
const (
	RichMaxChars  = 32768
	RichMaxBlocks = 500
	RichMaxDepth  = 16
	RichMaxCols   = 20
)

// richCodeFold is how many lines a fenced block may have before it is wrapped
// in a collapsed details block, so a long listing does not push the rest of a
// card off screen.
const richCodeFold = 24

// Rich is a Telegram rich message as the sendRichMessage rich_message
// parameter's "blocks" array (InputRichBlock objects as plain maps).
type Rich []map[string]any

// Control characters carry inline structure from the shared inline converter
// to richText. They are stripped from every literal run, so text can never
// forge them.
const (
	richOpen  = "\x01"
	richArg   = "\x03"
	richClose = "\x02"
)

func richStrip(s string) string {
	return strings.Map(func(r rune) rune {
		if r == 1 || r == 2 || r == 3 {
			return -1
		}
		return r
	}, s)
}

func richWrap(kind, arg, s string) string {
	return richOpen + kind + arg + richArg + s + richClose
}

var richInline = dialect{
	esc:    richStrip,
	bold:   func(s string) string { return richWrap("b", "", s) },
	italic: func(s string) string { return richWrap("i", "", s) },
	strike: func(s string) string { return richWrap("s", "", s) },
	code:   func(s string) string { return richWrap("c", "", richStrip(s)) },
	link:   func(label, url string) string { return richWrap("u", richStrip(url), label) },
}

var richKinds = map[byte]string{'b': "bold", 'i': "italic", 's': "strikethrough", 'c': "code", 'u': "url"}

// richText converts one line of inline markdown to a Telegram RichText: a
// string, or an array of strings and typed objects. It returns nil for an
// empty line.
func richText(md string) any {
	type frame struct {
		kind byte
		arg  string
		kids []any
	}
	stack := []*frame{{}}
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			top := stack[len(stack)-1]
			if top.kind == 'u' || top.kind == 'c' {
				top.kids = append(top.kids, lit.String())
			} else {
				top.kids = append(top.kids, richLinkify(lit.String())...)
			}
			lit.Reset()
		}
	}
	pack := func(kids []any) any {
		switch len(kids) {
		case 0:
			return ""
		case 1:
			return kids[0]
		}
		return kids
	}
	s := inline(md, richInline)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case 1:
			j := strings.Index(s[i:], richArg)
			if j < 2 {
				lit.WriteByte(s[i])
				continue
			}
			flush()
			stack = append(stack, &frame{kind: s[i+1], arg: s[i+2 : i+j]})
			i += j
		case 2:
			if len(stack) < 2 {
				continue
			}
			flush()
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			o := map[string]any{"type": richKinds[f.kind], "text": pack(f.kids)}
			if f.kind == 'u' {
				o["url"] = f.arg
			}
			top := stack[len(stack)-1]
			top.kids = append(top.kids, o)
		default:
			lit.WriteByte(s[i])
		}
	}
	for len(stack) > 1 { // unreachable for converter output; stay total
		flush()
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		stack[len(stack)-1].kids = append(stack[len(stack)-1].kids, pack(f.kids))
	}
	flush()
	t := pack(stack[0].kids)
	if t == "" {
		return nil
	}
	return t
}

// MarkdownToRich converts markdown to rich message blocks: headings, paragraphs,
// nested lists, code, quotes, tables, rules, and a collapsed details block for
// a long code listing. It returns a non-empty reason when the result would not
// fit Telegram's rich message limits (see RichMax*), in which case the blocks
// must not be sent.
func MarkdownToRich(md string) (Rich, string) {
	out := Rich(richBlocks(parse(md)))
	return out, richOverLimit(out)
}

// Heading sizes (Bot API InputRichBlockSectionHeading: 1-6, 1 largest). The
// message title and a markdown "#" use richTitleSize; deeper markdown headings
// become a bold paragraph, so a card has one heading size and no oversized
// section labels.
const richTitleSize = 3

// RichHeading is a heading block for a message title.
func RichHeading(title string) map[string]any {
	return map[string]any{"type": "heading", "size": richTitleSize, "text": richStrip(title)}
}

// RichFooter is the closing block of a card: a divider, then the footer text as
// a footer block (small grey text). It is empty for a blank footer.
func RichFooter(text string) []map[string]any {
	out := []map[string]any{{"type": "divider"}}
	for _, ln := range RichCompactFooter(text) {
		if t := richText(ln); t != nil {
			out = append(out, map[string]any{"type": "footer", "text": t})
		}
	}
	if len(out) == 1 {
		return nil
	}
	return out
}

// RichFirstHeading returns the text of the first heading line of md ("" when
// the first non-blank line is not a heading), markdown markers removed.
func RichFirstHeading(md string) string {
	for _, ln := range strings.Split(md, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if !strings.HasPrefix(ln, "#") {
			return ""
		}
		return strings.TrimSpace(strings.TrimLeft(ln, "#"))
	}
	return ""
}

var richTrailingDate = regexp.MustCompile(`[\s:,\-|·]*\d{4}-\d{2}-\d{2}\s*$`)

// RichSameTitle reports whether a message title and a heading are the same
// words: case, emphasis markers and a trailing date are ignored.
func RichSameTitle(a, b string) bool {
	norm := func(s string) string {
		s = strings.NewReplacer("*", "", "_", "", "`", "").Replace(richStrip(s))
		s = richTrailingDate.ReplaceAllString(strings.TrimSpace(s), "")
		return strings.ToLower(strings.TrimSpace(s))
	}
	na := norm(a)
	return na != "" && na == norm(b)
}

// RichOverLimit reports why blocks do not fit one rich message, or "".
func RichOverLimit(b Rich) string { return richOverLimit(b) }

func richBlocks(bs []block) []map[string]any {
	var out []map[string]any
	for i := 0; i < len(bs); {
		b := bs[i]
		switch b.kind {
		case blankBlock:
		case paraBlock:
			if t := richText(b.text); t != nil {
				out = append(out, map[string]any{"type": "paragraph", "text": t})
			}
		case headingBlock:
			if t := richText(b.text); t != nil {
				if b.level <= 1 {
					out = append(out, map[string]any{"type": "heading", "size": richTitleSize, "text": t})
				} else {
					out = append(out, map[string]any{"type": "paragraph", "text": map[string]any{"type": "bold", "text": t}})
				}
			}
		case ruleBlock:
			out = append(out, map[string]any{"type": "divider"})
		case fenceBlock:
			pre := map[string]any{"type": "pre", "text": richStrip(b.code)}
			if lang := langRe.ReplaceAllString(b.lang, ""); lang != "" {
				pre["language"] = lang
			}
			if n := strings.Count(b.code, "\n") + 1; n > richCodeFold {
				out = append(out, map[string]any{
					"type":    "details",
					"summary": "Code (" + strconv.Itoa(n) + " lines)",
					"blocks":  []map[string]any{pre},
				})
			} else {
				out = append(out, pre)
			}
		case quoteBlock:
			out = append(out, map[string]any{"type": "blockquote", "blocks": richBlocks(b.inner)})
		case tableBlock:
			out = append(out, richTable(b.rows))
		case itemBlock:
			var l map[string]any
			l, i = richList(bs, i)
			out = append(out, l)
			continue
		}
		i++
	}
	return out
}

// richList builds the list that starts at bs[i] (an item) and returns it with
// the index after it. Deeper items become nested lists inside their parent
// item; an indented line under an item continues that item.
func richList(bs []block, i int) (map[string]any, int) {
	base := bs[i].depth
	var items []map[string]any
	for i < len(bs) && bs[i].kind == itemBlock && bs[i].depth == base {
		b := bs[i]
		it := map[string]any{}
		var kids []map[string]any
		if t := richText(richItemLead(b.text)); t != nil {
			kids = append(kids, map[string]any{"type": "paragraph", "text": t})
		}
		if b.task != "" {
			it["has_checkbox"] = true
			if b.task == "☑" {
				it["is_checked"] = true
			}
		}
		if b.marker != "" {
			if n, err := strconv.Atoi(strings.TrimRight(b.marker, ".)")); err == nil {
				it["value"] = n
				it["type"] = "1"
			}
		}
		i++
		for i < len(bs) && bs[i].depth > base && (bs[i].kind == itemBlock || bs[i].kind == paraBlock) {
			if bs[i].kind == itemBlock {
				var l map[string]any
				l, i = richList(bs, i)
				kids = append(kids, l)
				continue
			}
			if t := richText(bs[i].text); t != nil {
				kids = append(kids, map[string]any{"type": "paragraph", "text": t})
			}
			i++
		}
		it["blocks"] = kids
		items = append(items, it)
	}
	return map[string]any{"type": "list", "items": items}, i
}

func richTable(rows [][]string) map[string]any {
	cells := make([][]map[string]any, len(rows))
	for r, row := range rows {
		cells[r] = make([]map[string]any, len(row))
		for c, v := range row {
			cell := map[string]any{}
			if t := richText(v); t != nil {
				cell["text"] = t
			}
			if r == 0 {
				cell["is_header"] = true
			}
			cells[r][c] = cell
		}
	}
	return map[string]any{"type": "table", "cells": cells, "is_bordered": true}
}

var richBlockTypes = map[string]bool{
	"paragraph": true, "heading": true, "footer": true, "pre": true, "divider": true, "list": true,
	"blockquote": true, "table": true, "details": true,
}

type richMeasure struct{ chars, blocks, depth, cols int }

func (m *richMeasure) walk(v any, depth int) {
	switch x := v.(type) {
	case string:
		m.chars += utf8.RuneCountInString(x)
	case []any:
		for _, e := range x {
			m.walk(e, depth)
		}
	case []map[string]any:
		for _, e := range x {
			m.walk(e, depth)
		}
	case [][]map[string]any:
		for _, row := range x {
			m.blocks++ // a table row counts as a block
			m.cols = max(m.cols, len(row))
			for _, c := range row {
				m.walk(c, depth)
			}
		}
	case map[string]any:
		depth++
		m.depth = max(m.depth, depth)
		if t, _ := x["type"].(string); richBlockTypes[t] {
			m.blocks++
		} else if _, item := x["blocks"]; item {
			m.blocks++ // a list item
		}
		for _, k := range []string{"text", "summary", "blocks", "items", "cells"} {
			if e, ok := x[k]; ok {
				m.walk(e, depth)
			}
		}
	}
}

func richOverLimit(b Rich) string {
	var m richMeasure
	m.walk([]map[string]any(b), 0)
	switch {
	case m.chars > RichMaxChars:
		return "over the text limit"
	case m.blocks > RichMaxBlocks:
		return "over the block limit"
	case m.depth > RichMaxDepth:
		return "nested too deep"
	case m.cols > RichMaxCols:
		return "table too wide"
	}
	return ""
}
