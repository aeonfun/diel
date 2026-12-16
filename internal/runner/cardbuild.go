package runner

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// cardItemsKept is how many items of one list (or rows of one table) a
// structured card keeps; the rest become a "+N more" line.
const cardItemsKept = 3

// cardItemMin is the least a list item is trimmed to (in runes) when the card
// shortens it to let more items fit.
const cardItemMin = 60

type cardBlockKind int

const (
	blockHeading cardBlockKind = iota
	blockPara
	blockList  // items hold one list item each (with its indented lines)
	blockTable // items hold the rows, header and separator first
	blockFence
)

type cardBlock struct {
	kind  cardBlockKind
	level int      // heading level
	text  string   // heading, paragraph or fence text
	items []string // list items or table rows
}

var (
	headingLineRe = regexp.MustCompile(`^(#{1,6})\s+(\S.*)$`)
	listLineRe    = regexp.MustCompile(`^\s{0,3}(?:[-*+]|\d+[.)])\s+\S`)
	// boldItemRe starts a paragraph written as a numbered item in bold
	// ("**1. x.com/a/status/1**" then its what, link and draft lines).
	boldItemRe  = regexp.MustCompile(`^\*\*\d+[.)]\s`)
	fenceLineRe = regexp.MustCompile("^\\s{0,3}(```|~~~)")
	tableSepRe  = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$`)
	bareURLRe   = regexp.MustCompile(`https?://[^\s<>()\[\]]+`)
	noneWords   = map[string]bool{"none": true, "n/a": true, "na": true, "nil": true, "nothing": true, "no items": true, "nothing new": true, "no new items": true, "none found": true, "no findings": true}
)

func isNoneLike(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	t = listLineMarker(t)
	t = strings.Trim(t, " \t*_`~.:-")
	return noneWords[t]
}

func listLineMarker(s string) string {
	loc := regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`).FindStringIndex(s)
	if loc == nil {
		return s
	}
	return s[loc[1]:]
}

func isTableLine(l string) bool {
	return strings.HasPrefix(strings.TrimSpace(l), "|")
}

// parseCardBlocks splits markdown into headings, paragraphs, lists, tables
// and fenced code blocks, dropping empty lines and "none" items.
func parseCardBlocks(text string) []cardBlock {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []cardBlock
	for i := 0; i < len(lines); {
		l := lines[i]
		if strings.TrimSpace(l) == "" {
			i++
			continue
		}
		if m := fenceLineRe.FindStringSubmatch(l); m != nil {
			j := i + 1
			for j < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[j]), m[1]) {
				j++
			}
			if j < len(lines) {
				j++
			}
			out = append(out, cardBlock{kind: blockFence, text: strings.Join(lines[i:j], "\n")})
			i = j
			continue
		}
		if m := headingLineRe.FindStringSubmatch(l); m != nil {
			out = append(out, cardBlock{kind: blockHeading, level: len(m[1]), text: strings.TrimRight(l, " \t")})
			i++
			continue
		}
		if isTableLine(l) {
			j := i
			for j < len(lines) && isTableLine(lines[j]) {
				j++
			}
			out = append(out, cardBlock{kind: blockTable, items: lines[i:j]})
			i = j
			continue
		}
		if listLineRe.MatchString(l) {
			var items []string
			j := i
			for j < len(lines) {
				if listLineRe.MatchString(lines[j]) && !strings.HasPrefix(lines[j], "    ") && !strings.HasPrefix(lines[j], "\t") && !strings.HasPrefix(lines[j], "  ") || len(items) == 0 {
					items = append(items, strings.TrimRight(lines[j], " \t"))
				} else if strings.TrimSpace(lines[j]) != "" && (strings.HasPrefix(lines[j], "  ") || strings.HasPrefix(lines[j], "\t")) {
					items[len(items)-1] += "\n" + strings.TrimRight(lines[j], " \t")
				} else {
					break
				}
				j++
			}
			kept := items[:0]
			for _, it := range items {
				if !isNoneLike(it) {
					kept = append(kept, it)
				}
			}
			if len(kept) > 0 {
				out = append(out, cardBlock{kind: blockList, items: kept})
			}
			i = j
			continue
		}
		j := paraEnd(lines, i)
		para := strings.TrimSpace(strings.Join(lines[i:j], "\n"))
		// Paragraphs that each open with a bold number are items of one list,
		// so the card keeps whole items and a "+N more" line instead of
		// cutting the first item's lines.
		if boldItemRe.MatchString(para) {
			items := []string{para}
			for {
				n := j
				for n < len(lines) && strings.TrimSpace(lines[n]) == "" {
					n++
				}
				if n == len(lines) || !boldItemRe.MatchString(lines[n]) {
					break
				}
				j = paraEnd(lines, n)
				items = append(items, strings.TrimSpace(strings.Join(lines[n:j], "\n")))
			}
			out = append(out, cardBlock{kind: blockList, items: items})
			i = j
			continue
		}
		if !isNoneLike(para) {
			out = append(out, cardBlock{kind: blockPara, text: para})
		}
		i = j
	}
	return out
}

// paraEnd is the index just past the paragraph that starts at lines[i].
func paraEnd(lines []string, i int) int {
	j := i
	for j < len(lines) && strings.TrimSpace(lines[j]) != "" && !fenceLineRe.MatchString(lines[j]) &&
		!headingLineRe.MatchString(lines[j]) && !isTableLine(lines[j]) && !listLineRe.MatchString(lines[j]) {
		j++
	}
	return j
}

func runes(s string) int { return utf8.RuneCountInString(s) }

// markdownOpen reports whether s ends inside a code span, emphasis or link.
func markdownOpen(s string) bool {
	if strings.Count(s, "`")%2 == 1 {
		return true
	}
	if strings.Count(s, "**")%2 == 1 || strings.Count(s, "__")%2 == 1 || strings.Count(s, "~~")%2 == 1 {
		return true
	}
	single := regexp.MustCompile(`(^|[^*\s])\*([^*\s]|$)|(^|[\s])\*([^*\s])`).FindAllString(strings.ReplaceAll(s, "**", ""), -1)
	if len(single)%2 == 1 {
		return true
	}
	if strings.Count(s, "[") > strings.Count(s, "]") {
		return true
	}
	if i := strings.LastIndex(s, "]("); i >= 0 && !strings.Contains(s[i:], ")") {
		return true
	}
	return false
}

// cutAtWord cuts s to at most n runes at a word boundary, never inside a code
// span, emphasis or link, and adds an ellipsis.
func cutAtWord(s string, n int) string {
	if n < 2 {
		n = 2
	}
	if runes(s) <= n {
		return s
	}
	r := []rune(s)[:n-1]
	cut := string(r)
	if i := strings.LastIndexAny(cut, " \n\t"); i >= len(cut)/3 {
		cut = cut[:i]
	}
	for markdownOpen(cut) {
		i := strings.LastIndexAny(cut, " \n\t")
		if i < 0 {
			cut = ""
			break
		}
		cut = cut[:i]
	}
	cut = strings.TrimRight(cut, " \t\n,;:-(")
	if cut == "" {
		cut = strings.TrimSpace(string(r))
	}
	return cut + "…"
}

// hostOnlyURLs replaces each bare URL in s with its host, for the card only
// (the full result keeps the URL). A URL that is a link target, link text, an
// autolink or inside a code span is left alone.
func hostOnlyURLs(s string) string {
	var b strings.Builder
	last := 0
	for _, loc := range bareURLRe.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		raw := strings.TrimRight(s[start:end], ".,;:!?'\"*_")
		end = start + len(raw)
		if start > 0 && (s[start-1] == '<' || s[start-1] == '[') || strings.HasSuffix(s[:start], "](") ||
			strings.Count(s[:start], "`")%2 == 1 || strings.HasPrefix(s[end:], "](") {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || raw == u.Host {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(u.Host)
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

// shortenCardItem makes a list item or table row fit in limit runes, aiming
// for target. Bare URLs become their host first; a list item is then trimmed at
// a word (never inside a link, code span or emphasis), keeping at least
// cardItemMin runes. A table row is never trimmed. It reports false when the
// item cannot be made to fit.
func shortenCardItem(it string, target, limit int, trim bool) (string, bool) {
	if runes(it) <= target {
		return it, true
	}
	s := hostOnlyURLs(it)
	if runes(s) <= target {
		return s, true
	}
	if trim {
		if cut := cutAtWord(s, target); runes(cut) <= limit {
			return cut, true
		}
	}
	if runes(s) <= limit {
		return s, true
	}
	return "", false
}

// structuredCard builds a short card from markdown without a model: the
// title and outcome paragraph whole, then whole blocks in order while they fit
// in budget runes, at most cardItemsKept items per list or table with a "+N
// more" line for the rest. A heading is only emitted with content under it.
func structuredCard(text string, budget int) string {
	blocks := parseCardBlocks(text)
	var out []string
	used := 0
	add := func(s string) bool {
		n := runes(s)
		if len(out) > 0 {
			n += 2
		}
		if used+n > budget {
			return false
		}
		used += n
		out = append(out, s)
		return true
	}
	var pending []cardBlock
	i := 0
	if i < len(blocks) && blocks[i].kind == blockHeading {
		out = append(out, blocks[i].text)
		used = runes(blocks[i].text)
		i++
	}
	first := true
	stopped := false
	for ; i < len(blocks) && !stopped; i++ {
		b := blocks[i]
		if b.kind == blockHeading {
			for len(pending) > 0 && pending[len(pending)-1].level >= b.level {
				pending = pending[:len(pending)-1]
			}
			pending = append(pending, b)
			continue
		}
		heads := make([]string, len(pending))
		hn := 0
		for k, h := range pending {
			heads[k] = h.text
			hn += runes(h.text) + 2
		}
		var body string
		switch b.kind {
		case blockPara:
			body = b.text
			if room := budget - used - hn - 2; runes(body) > room {
				// Whole lines first; one long line is cut at a word.
				kept := ""
				for _, l := range strings.Split(body, "\n") {
					if next := strings.TrimSpace(kept + "\n" + l); runes(next) <= room {
						kept = next
						continue
					}
					break
				}
				switch {
				case kept != "":
					body = kept
				case first && room >= 20:
					body = cutAtWord(body, room)
				default:
					stopped = true
					continue
				}
				stopped = true
			}
		case blockFence:
			body = b.text
		case blockList, blockTable:
			rows := b.items
			head := 0
			if b.kind == blockTable {
				head = 1
				if len(rows) > 1 && tableSepRe.MatchString(rows[1]) {
					head = 2
				}
				if len(rows) <= head {
					continue
				}
			}
			data := rows[head:]
			room := budget - used - hn - 2
			var keep []string
			keepLen := 0
			if head > 0 {
				keep = append(keep, rows[:head]...)
				for _, r := range rows[:head] {
					keepLen += runes(r) + 1
				}
			}
			taken := 0
			for idx, it := range data {
				reserve := 0
				if idx+1 < len(data) {
					reserve = len("\n+99 more")
				}
				if taken >= cardItemsKept {
					break
				}
				limit := room - keepLen - reserve - 1
				rem := min(cardItemsKept-taken, len(data)-idx)
				target := min(max((limit+1)/rem-1, cardItemMin), limit)
				// A whole item stays whole when the items after it still
				// get their minimum room.
				if runes(it) <= limit && limit-runes(it) >= (rem-1)*cardItemMin {
					target = runes(it)
				}
				short, ok := shortenCardItem(it, target, limit, b.kind == blockList)
				if !ok {
					break
				}
				keep = append(keep, short)
				keepLen += runes(short) + 1
				taken++
			}
			if taken == 0 {
				stopped = true
				continue
			}
			if rest := len(data) - taken; rest > 0 {
				keep = append(keep, "+"+strconv.Itoa(rest)+" more")
			}
			body = strings.Join(keep, "\n")
			if taken < len(data) {
				stopped = true
			}
		}
		prefix := strings.Join(heads, "\n\n")
		piece := body
		if prefix != "" {
			piece = prefix + "\n\n" + body
		}
		if !add(piece) {
			break
		}
		pending = nil
		first = false
	}
	return strings.TrimSpace(strings.Join(out, "\n\n"))
}
