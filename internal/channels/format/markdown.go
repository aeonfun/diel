// Package format converts a skill's ordinary markdown into each channel's
// native format: Telegram's HTML subset (parse_mode HTML) and Slack's mrkdwn
// inside Block Kit. Skills write standard markdown and never format for a
// channel; docs/formatting.md lists what each construct becomes.
//
// Everything here is a pure function of its input. The output only ever holds
// markup this package generates, every run of literal text is escaped, and
// every tag it opens it closes in the same block, so a payload is valid for its
// channel whatever the markdown looked like.
package format

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TableMaxWidth is the widest a table may be, in characters per row, to render
// as an aligned monospace block. A wider table, or one with a link in a cell
// (a link cannot be followed inside a code block), is flattened to one line
// per row instead so it still reads on a phone.
const TableMaxWidth = 48

// rule is what a markdown horizontal rule becomes on every channel.
const rule = "────────"

type blockKind int

const (
	blankBlock blockKind = iota
	paraBlock
	headingBlock
	fenceBlock
	quoteBlock
	itemBlock
	tableBlock
	ruleBlock
)

// block is one parsed markdown block. Lines are kept as written: a chat message
// shows a newline where the skill wrote one, so paragraphs are not reflowed.
type block struct {
	kind   blockKind
	text   string     // paragraph, heading, or list item text
	depth  int        // list nesting depth, 0 for a top-level item
	level  int        // heading level, 1 to 6
	marker string     // ordered item number ("3."), empty for a bullet
	task   string     // "☐" or "☑" for a task-list item
	lang   string     // fence info string
	code   string     // fence body, verbatim
	inner  []block    // blockquote content
	rows   [][]string // table cells, rows[0] is the header
}

var (
	fenceRe   = regexp.MustCompile("^ *(`{3,}|~{3,})\\s*([^`\\s]*)")
	headingRe = regexp.MustCompile(`^ {0,3}(#{1,6})(?:\s+(.*?))?\s*$`)
	ruleRe    = regexp.MustCompile(`^ {0,3}([-*_])(?: *[-*_]){2,} *$`)
	quoteRe   = regexp.MustCompile(`^ {0,3}>`)
	bulletRe  = regexp.MustCompile(`^( *)[-*+]\s+(.*)$`)
	orderedRe = regexp.MustCompile(`^( *)(\d{1,9})[.)]\s+(.*)$`)
	tableSep  = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	taskRe    = regexp.MustCompile(`^\[([ xX])\]\s+`)
	langRe    = regexp.MustCompile(`[^A-Za-z0-9_+#.-]`)
)

// normalize unifies line endings and drops NUL bytes (the inline converter
// uses them as placeholders).
func normalize(md string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	md = strings.ReplaceAll(md, "\r", "\n")
	return strings.ReplaceAll(md, "\x00", "")
}

// expandIndent turns tabs in a line's leading whitespace into four spaces, so
// list nesting reads the same whichever the skill used. Code is never expanded.
func expandIndent(l string) string {
	j := 0
	for j < len(l) && (l[j] == ' ' || l[j] == '\t') {
		j++
	}
	if !strings.Contains(l[:j], "\t") {
		return l
	}
	return strings.ReplaceAll(l[:j], "\t", "    ") + l[j:]
}

func indentOf(l string) int {
	return len(l) - len(strings.TrimLeft(l, " "))
}

// parse splits markdown into blocks. It covers the constructs skills use:
// headings, fences, blockquotes, bullet/ordered/task lists, GFM tables, rules,
// and plain lines.
func parse(md string) []block {
	lines := strings.Split(normalize(md), "\n")
	var out []block
	var stack []int // indent columns of the open list levels
	for i := 0; i < len(lines); i++ {
		l := expandIndent(lines[i])
		if strings.TrimSpace(l) == "" {
			if len(out) > 0 && out[len(out)-1].kind != blankBlock {
				out = append(out, block{kind: blankBlock})
			}
			continue
		}
		if mark, lang, ok := fenceOpen(l); ok {
			indent := indentOf(l)
			var code []string
			for i++; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if strings.HasPrefix(t, mark) && strings.Trim(t, mark[:1]) == "" {
					break
				}
				c := lines[i]
				if n := min(indent, indentOf(c)); n > 0 {
					c = c[n:]
				}
				code = append(code, c)
			}
			out = append(out, block{kind: fenceBlock, lang: lang, code: strings.Join(code, "\n")})
			stack = nil
			continue
		}
		if strings.Contains(l, "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "-") && tableSep.MatchString(lines[i+1]) &&
			(strings.Contains(lines[i+1], "|") || strings.HasPrefix(strings.TrimSpace(l), "|")) {
			header := splitRow(l)
			rows := [][]string{header}
			for i += 2; i < len(lines) && strings.Contains(lines[i], "|") && strings.TrimSpace(lines[i]) != ""; i++ {
				rows = append(rows, fitRow(splitRow(lines[i]), len(header)))
			}
			i--
			out = append(out, block{kind: tableBlock, rows: rows})
			stack = nil
			continue
		}
		if m := headingRe.FindStringSubmatch(l); m != nil {
			text := strings.TrimSpace(strings.TrimRight(m[2], "#"))
			out = append(out, block{kind: headingBlock, text: text, level: len(m[1])})
			stack = nil
			continue
		}
		if ruleRe.MatchString(l) {
			out = append(out, block{kind: ruleBlock})
			stack = nil
			continue
		}
		if quoteRe.MatchString(l) {
			var q []string
			for ; i < len(lines) && quoteRe.MatchString(lines[i]); i++ {
				s := strings.TrimLeft(lines[i], " ")
				for strings.HasPrefix(s, ">") {
					s = strings.TrimPrefix(strings.TrimPrefix(s, ">"), " ")
				}
				q = append(q, s)
			}
			i--
			out = append(out, block{kind: quoteBlock, inner: parse(strings.Join(q, "\n"))})
			stack = nil
			continue
		}
		indent, text, marker, ok := listItem(l)
		if ok {
			for len(stack) > 0 && stack[len(stack)-1] > indent {
				stack = stack[:len(stack)-1]
			}
			if len(stack) == 0 || stack[len(stack)-1] < indent {
				stack = append(stack, indent)
			}
			b := block{kind: itemBlock, text: text, depth: len(stack) - 1, marker: marker}
			if m := taskRe.FindStringSubmatch(text); m != nil {
				b.task, b.text = "☐", text[len(m[0]):]
				if m[1] != " " {
					b.task = "☑"
				}
			}
			out = append(out, b)
			continue
		}
		if len(stack) > 0 && indentOf(l) > 0 {
			// An indented line under a list item continues that item.
			out = append(out, block{kind: paraBlock, text: strings.TrimSpace(l), depth: len(stack)})
			continue
		}
		stack = nil
		out = append(out, block{kind: paraBlock, text: strings.TrimSpace(l)})
	}
	for len(out) > 0 && out[len(out)-1].kind == blankBlock {
		out = out[:len(out)-1]
	}
	return out
}

// fenceOpen reports whether l opens a code fence, returning its marker and info
// string. A backtick fence whose line holds another backtick is inline code.
func fenceOpen(l string) (mark, lang string, ok bool) {
	m := fenceRe.FindStringSubmatchIndex(l)
	if m == nil {
		return "", "", false
	}
	mark = l[m[2]:m[3]]
	if mark[0] == '`' && strings.Contains(l[m[3]:], "`") {
		return "", "", false
	}
	return mark, l[m[4]:m[5]], true
}

func listItem(l string) (indent int, text, marker string, ok bool) {
	if m := bulletRe.FindStringSubmatch(l); m != nil {
		return len(m[1]), m[2], "", true
	}
	if m := orderedRe.FindStringSubmatch(l); m != nil {
		return len(m[1]), m[3], m[2] + ".", true
	}
	return 0, "", "", false
}

// splitRow splits a table row into trimmed cells, honoring \| as a literal pipe.
func splitRow(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, `\|`) {
		row = row[:len(row)-1]
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row) && row[i+1] == '|':
			cur.WriteByte('|')
			i++
		case row[i] == '|':
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(row[i])
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func fitRow(r []string, n int) []string {
	for len(r) < n {
		r = append(r, "")
	}
	return r[:n]
}

// dialect is one channel's inline markup. esc escapes literal text; the wrap
// functions receive already-converted, already-escaped content.
type dialect struct {
	esc    func(string) string
	bold   func(string) string
	italic func(string) string
	strike func(string) string
	code   func(string) string            // receives the raw code span text
	link   func(label, url string) string // label converted, url raw and safe
}

// safeURL reports whether a link target can be sent as a clickable link.
// Relative paths and other schemes are shown as text instead: Telegram rejects
// a message whose link it cannot open, and a relative repo path means nothing
// in a chat.
func safeURL(u string) bool {
	l := strings.ToLower(u)
	for _, p := range []string{"https://", "http://", "mailto:", "tg://"} {
		if strings.HasPrefix(l, p) && len(l) > len(p) {
			return true
		}
	}
	return false
}

// inline converts one line of inline markdown. Code spans, links, and
// backslash escapes are converted first and parked behind placeholders so
// their contents are never read as emphasis; the remaining text is escaped,
// emphasis is matched recursively (so tags always nest), and the parked pieces
// are put back.
func inline(s string, d dialect) string {
	var park []string
	hold := func(frag string) string {
		park = append(park, frag)
		return "\x00" + strconv.Itoa(len(park)-1) + "\x00"
	}
	var w strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]):
			w.WriteString(hold(d.esc(s[i+1 : i+2])))
			i += 2
			continue
		case c == '`':
			n := runLen(s, i, '`')
			if j := findRun(s, i+n, '`', n); j >= 0 {
				body := s[i+n : j]
				if strings.TrimSpace(body) != "" && body[0] == ' ' && body[len(body)-1] == ' ' {
					body = body[1 : len(body)-1]
				}
				w.WriteString(hold(d.code(body)))
				i = j + n
				continue
			}
			w.WriteString(s[i : i+n])
			i += n
			continue
		case c == '[' || (c == '!' && i+1 < len(s) && s[i+1] == '['):
			start := i
			if c == '!' {
				start++
			}
			if label, url, end, ok := parseLink(s, start); ok {
				lab := inline(label, d)
				if strings.TrimSpace(label) == "" {
					lab = d.esc(url)
				}
				if safeURL(url) {
					w.WriteString(hold(d.link(lab, url)))
				} else {
					w.WriteString(hold(lab + d.esc(" ("+url+")")))
				}
				i = end
				continue
			}
		case c == '<':
			if j := strings.IndexByte(s[i:], '>'); j > 0 {
				u := s[i+1 : i+j]
				if safeURL(u) && !strings.ContainsAny(u, " \t<") {
					w.WriteString(hold(d.link(d.esc(u), u)))
					i += j + 1
					continue
				}
			}
		}
		w.WriteByte(c)
		i++
	}
	out := emphasis(d.esc(w.String()), d)
	if len(park) == 0 {
		return out
	}
	var r strings.Builder
	for i := 0; i < len(out); i++ {
		if out[i] == 0 {
			j := strings.IndexByte(out[i+1:], 0)
			n, _ := strconv.Atoi(out[i+1 : i+1+j])
			r.WriteString(park[n])
			i += j + 1
			continue
		}
		r.WriteByte(out[i])
	}
	return r.String()
}

// parseLink reads "[label](url)" or "[label](url "title")" at s[i] == '['.
func parseLink(s string, i int) (label, url string, end int, ok bool) {
	depth := 0
	j := i
	for ; j < len(s); j++ {
		if s[j] == '\\' {
			j++
			continue
		}
		if s[j] == '[' {
			depth++
		} else if s[j] == ']' {
			depth--
			if depth == 0 {
				break
			}
		}
	}
	if j >= len(s) || j+1 >= len(s) || s[j+1] != '(' {
		return "", "", 0, false
	}
	label = s[i+1 : j]
	k := j + 2
	paren := 0
	for ; k < len(s); k++ {
		if s[k] == '(' {
			paren++
		} else if s[k] == ')' {
			if paren == 0 {
				break
			}
			paren--
		}
	}
	if k >= len(s) {
		return "", "", 0, false
	}
	target := strings.TrimSpace(s[j+2 : k])
	if sp := strings.IndexAny(target, " \t"); sp >= 0 {
		target = target[:sp] // drop an optional "title"
	}
	target = strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">")
	if target == "" {
		return "", "", 0, false
	}
	return label, target, k + 1, true
}

func runLen(s string, i int, c byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	return n
}

// findRun returns the start of the next run of exactly n c bytes at or after i.
func findRun(s string, i int, c byte, n int) int {
	for i < len(s) {
		if s[i] != c {
			i++
			continue
		}
		m := runLen(s, i, c)
		if m == n {
			return i
		}
		i += m
	}
	return -1
}

// span is one emphasis delimiter. A word-bound delimiter (underscores) must not
// touch a letter or digit on its outer side, so snake_case stays literal.
type span struct {
	mark      string
	wordBound bool
	wrap      func(dialect, string) string
}

var spans = []span{
	{"**", false, func(d dialect, s string) string { return d.bold(s) }},
	{"__", true, func(d dialect, s string) string { return d.bold(s) }},
	{"~~", false, func(d dialect, s string) string { return d.strike(s) }},
	{"*", false, func(d dialect, s string) string { return d.italic(s) }},
	{"_", true, func(d dialect, s string) string { return d.italic(s) }},
}

// emphasis converts **bold**, __bold__, *italic*, _italic_ and ~~strike~~. It
// takes the leftmost delimiter that has a valid closer, converts what is
// between recursively, and continues after the closer, so the result always
// nests properly even for crossed markers like "**a *b** c*".
func emphasis(s string, d dialect) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		matched := false
		for _, sp := range spans {
			if !strings.HasPrefix(s[i:], sp.mark) || !opens(s, i, sp) {
				continue
			}
			j := closer(s, i+len(sp.mark), sp)
			if j < 0 {
				continue
			}
			b.WriteString(sp.wrap(d, emphasis(s[i+len(sp.mark):j], d)))
			i = j + len(sp.mark)
			matched = true
			break
		}
		if !matched {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

func opens(s string, i int, sp span) bool {
	after := i + len(sp.mark)
	if after >= len(s) {
		return false
	}
	next, _ := utf8.DecodeRuneInString(s[after:])
	if unicode.IsSpace(next) {
		return false
	}
	if len(sp.mark) == 1 && s[after] == sp.mark[0] {
		return false
	}
	if sp.wordBound && i > 0 {
		prev, _ := utf8.DecodeLastRuneInString(s[:i])
		if isWord(prev) {
			return false
		}
	}
	return true
}

// closer finds the closing delimiter for sp at or after i. A single-character
// delimiter skips over doubled ones so "*a **b** c*" closes at the last star.
func closer(s string, i int, sp span) int {
	for j := i; j < len(s); j++ {
		if !strings.HasPrefix(s[j:], sp.mark) {
			continue
		}
		if len(sp.mark) == 1 && j+1 < len(s) && s[j+1] == sp.mark[0] {
			j++
			continue
		}
		if j == i {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(s[:j])
		if unicode.IsSpace(prev) {
			continue
		}
		end := j + len(sp.mark)
		if sp.wordBound && end < len(s) {
			next, _ := utf8.DecodeRuneInString(s[end:])
			if isWord(next) {
				continue
			}
		}
		return j
	}
	return -1
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isASCIIPunct(c byte) bool {
	return c < 0x80 && unicode.IsPunct(rune(c)) || strings.IndexByte("$+<=>^`|~", c) >= 0
}

// plain is a dialect that drops emphasis and keeps code and link text, for
// cells of an aligned table inside a code block where markup cannot render.
func plain(esc func(string) string) dialect {
	id := func(s string) string { return s }
	return dialect{
		esc:    esc,
		bold:   id,
		italic: id,
		strike: id,
		code:   esc,
		link:   func(label, _ string) string { return label },
	}
}

// bullet is the list marker for a nesting depth.
func bullet(b block) string {
	if b.task != "" {
		return b.task
	}
	if b.marker != "" {
		return b.marker
	}
	if b.depth > 0 {
		return "◦"
	}
	return "•"
}

// indent is the leading space for a nesting depth.
func indent(depth int) string { return strings.Repeat("   ", depth) }

var linkInCell = regexp.MustCompile(`\]\(|<(?i:https?|mailto|tg):`)

// alignedTable lays a table out in fixed-width columns, or reports false when
// it is too wide or links somewhere (see TableMaxWidth). Cells are converted
// with cell, which must return plain escaped text; widths are measured on the
// unescaped text so an escaped "&amp;" still counts as one character.
func alignedTable(rows [][]string, cell func(string) string, unesc func(string) string) (string, bool) {
	widths := make([]int, len(rows[0]))
	conv := make([][]string, len(rows))
	for r, row := range rows {
		conv[r] = make([]string, len(row))
		for c, v := range row {
			if linkInCell.MatchString(v) {
				return "", false
			}
			conv[r][c] = cell(v)
			widths[c] = max(widths[c], utf8.RuneCountInString(unesc(conv[r][c])))
		}
	}
	total := 2 * (len(widths) - 1)
	for c := range widths {
		widths[c] = max(widths[c], 1) // room for the header rule
		total += widths[c]
	}
	if total > TableMaxWidth {
		return "", false
	}
	var lines []string
	line := func(cells []string) {
		var b strings.Builder
		for c, v := range cells {
			if c > 0 {
				b.WriteString("  ")
			}
			b.WriteString(v)
			if c < len(cells)-1 {
				b.WriteString(strings.Repeat(" ", widths[c]-utf8.RuneCountInString(unesc(v))))
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	line(conv[0])
	sep := make([]string, len(widths))
	for c, w := range widths {
		sep[c] = strings.Repeat("─", w)
	}
	line(sep)
	for _, row := range conv[1:] {
		line(row)
	}
	return strings.Join(lines, "\n"), true
}
