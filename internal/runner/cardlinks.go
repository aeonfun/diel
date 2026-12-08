package runner

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

var cardPathRe = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_.-]+)+/?`)

// linkWorkspacePaths turns workspace paths a channel message names, like
// output/<skill>/latest.md, into links to that file on the instance's
// GitHub repository: a bare path opens nothing in a chat. A path is linked
// only when it exists and will be on origin (this run publishes it, or git
// already tracks it). Code blocks, longer code spans and existing links are
// left as they are, and with no GitHub origin the message is unchanged.
func linkWorkspacePaths(workspace string, published []string, body string) string {
	repo, branch := gitpub.WebBranch(workspace)
	if repo == "" {
		return body
	}
	link := func(p string) string {
		rel := strings.TrimSuffix(p, "/")
		for _, seg := range strings.Split(rel, "/") {
			if seg == "." || seg == ".." {
				return ""
			}
		}
		fi, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel)))
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return ""
		}
		if !underAny(rel, published) && !gitpub.Tracked(workspace, rel) {
			return ""
		}
		kind := "/blob/"
		if fi.IsDir() {
			kind = "/tree/"
		}
		esc := func(s string) string {
			parts := strings.Split(s, "/")
			for i := range parts {
				parts[i] = url.PathEscape(parts[i])
			}
			return strings.Join(parts, "/")
		}
		label := strings.NewReplacer("_", `\_`, "*", `\*`).Replace(p)
		return "[" + label + "](" + repo + kind + esc(branch) + "/" + esc(rel) + ")"
	}
	lines := strings.Split(body, "\n")
	fenced := false
	for i, line := range lines {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fenced = !fenced
			continue
		}
		if !fenced {
			lines[i] = linkLine(line, link)
		}
	}
	return strings.Join(lines, "\n")
}

// linkLine links the paths in one line of markdown. Text between backticks is
// a code span: it is linked only when the whole span is one path.
func linkLine(line string, link func(string) string) string {
	parts := strings.Split(line, "`")
	if len(parts)%2 == 0 {
		// An unclosed backtick: leave the line alone rather than guess.
		return line
	}
	var b strings.Builder
	for i, part := range parts {
		if i%2 == 1 {
			if p := strings.TrimSpace(part); cardPathRe.FindString(p) == p {
				if l := link(p); l != "" {
					b.WriteString(l)
					continue
				}
			}
			b.WriteString("`" + part + "`")
			continue
		}
		last := 0
		for _, m := range cardPathRe.FindAllStringIndex(part, -1) {
			start, end := m[0], m[1]
			p := strings.TrimRight(part[start:end], ".")
			end = start + len(p)
			// Part of a URL, an absolute path, a domain or an existing link.
			if start > 0 {
				prev := part[start-1]
				if isWordByte(prev) || strings.IndexByte(`/\:.@~-_[`, prev) >= 0 || strings.HasSuffix(part[:start], "](") {
					continue
				}
			}
			if strings.HasPrefix(part[end:], "](") {
				continue
			}
			l := link(p)
			if l == "" {
				continue
			}
			b.WriteString(part[last:start])
			b.WriteString(l)
			last = end
		}
		b.WriteString(part[last:])
	}
	return b.String()
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
