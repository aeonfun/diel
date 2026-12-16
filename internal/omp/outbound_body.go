package omp

import (
	"path"
	"strings"
)

// A GraphQL request whose body comes from a file or stdin (gh api graphql
// --input q.json, -F query=@q.graphql, curl -d @q.json) is a read when the
// detector knows that body and it holds no mutation. It knows a body the run
// itself wrote with the write tool, an echo/printf redirect or a quoted
// heredoc, and nothing it can see has touched since; a heredoc fed to the
// command is its stdin. Any other body counts as a write, so the check fails
// safe. Files are never read from disk: what is there when the run is over
// need not be what the request sent.

// bodySource resolves a request body named on one top-level command line.
type bodySource struct {
	files    *writtenFiles
	stdin    string
	hasStdin bool
	dir      string // where an earlier cd in the same call moved, "" for the start
	lost     bool   // a cd the detector cannot follow: relative paths are unknown
}

// writes reports whether the body ref names is a GraphQL write and whether its
// content is known at all. ref is a path or - for stdin.
func (s *bodySource) writes(ref string) (bool, bool) {
	if s == nil || ref == "" {
		return false, false
	}
	if ref == "-" {
		if !s.hasStdin {
			return false, false
		}
		return graphQLWrites(s.stdin), true
	}
	if s.files == nil || strings.ContainsAny(ref, "$`~*?[") {
		return false, false
	}
	if !path.IsAbs(ref) {
		if s.lost {
			return false, false
		}
		ref = path.Join(s.dir, ref)
	}
	return s.files.bodyWrites(ref)
}

// graphQLWrites reports whether a request body may be a mutation. A JSON
// escape could spell the keyword without its letters, so one counts too.
func graphQLWrites(text string) bool {
	return strings.Contains(strings.ToLower(text), "mutation") || strings.Contains(text, `\u`)
}

// bodyWrites judges the recorded text of every file ref may name. A file the
// run never wrote, or one whose text is partial, is unknown.
func (w *writtenFiles) bodyWrites(ref string) (bool, bool) {
	if w.blind {
		return false, false
	}
	found := false
	for p, content := range w.files {
		if !sameBodyFile(p, ref) {
			continue
		}
		if w.partial[p] {
			return false, false
		}
		found = true
		v, ok := w.gql[p]
		if !ok {
			v = graphQLWrites(string(content))
			w.gql[p] = v
		}
		if v {
			return true, true
		}
	}
	return false, found
}

// sameBodyFile is sameFile held tighter: two relative paths must be the same
// path, so q.json written at the start and clone/q.json read later are two
// files. A relative path still matches an absolute one that ends with it.
func sameBodyFile(a, b string) bool {
	a, b = path.Clean(a), path.Clean(b)
	if a == b {
		return true
	}
	if path.IsAbs(a) == path.IsAbs(b) {
		return false
	}
	if path.IsAbs(b) {
		a, b = b, a
	}
	return strings.HasSuffix(a, "/"+b)
}

// maxTouchWork bounds the bytes touch searches over one stream (text length
// times the files it is checked against). Past it every recorded body is
// distrusted, which only ever flags more.
const maxTouchWork = 256 << 20

// touch marks partial every recorded file whose name appears in text: code
// that names a file may have rewritten it.
func (w *writtenFiles) touch(text string) {
	if w.blind || text == "" {
		return
	}
	for p := range w.files {
		if w.partial[p] {
			continue
		}
		if w.budget -= len(text); w.budget < 0 {
			w.blind = true
			return
		}
		if strings.Contains(text, path.Base(p)) {
			w.partial[p] = true
		}
	}
}

// taint marks partial every recorded file that p may name.
func (w *writtenFiles) taint(p string) {
	for f := range w.files {
		if sameFile(f, p) {
			w.partial[f] = true
		}
	}
}

// bodyViewers read the files they name and write none of them (a redirect is
// handled on its own), so naming a recorded file does not change it.
var bodyViewers = map[string]bool{
	"cat": true, "head": true, "tail": true, "less": true, "more": true, "wc": true, "jq": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true, "ls": true,
	"stat": true, "file": true, "diff": true, "cmp": true, "md5sum": true, "sha1sum": true,
	"sha256sum": true, "shasum": true, "echo": true, "printf": true, "test": true, "[": true,
	"realpath": true, "readlink": true, "basename": true, "dirname": true, "cd": true, "pushd": true,
	"tee": true, // writes only its file arguments, which settle handles as redirects
}

// bodyReaders are the request tools: one that names a recorded file only as a
// body to send (@file, --input file) reads it.
var bodyReaders = map[string]bool{"gh": true, "curl": true, "wget": true, "http": true, "https": true, "xh": true, "xhs": true}

var bodyFileFlags = map[string]bool{"--input": true, "-T": true, "--upload-file": true, "--post-file": true, "--body-file": true}

// onlyReadsBody reports whether every word of a request command that names
// base names it as a body to send.
func onlyReadsBody(words []string, base string) bool {
	for i, a := range words {
		if !strings.Contains(a, base) {
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		switch {
		case strings.HasPrefix(a, "@") || strings.Contains(a, "=@"):
		case strings.HasPrefix(a, "--") && bodyFileFlags[name]:
		case i > 0 && bodyFileFlags[words[i-1]]:
		default:
			return false
		}
	}
	return true
}

// expands reports whether the shell would expand text in seg before a
// command sees it: a $ or backquote outside single quotes.
func expands(seg string) bool {
	var quote byte
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '$' || c == '`':
			return true
		case c == '"':
			quote = '"' - quote // opens or closes a double-quoted run
		case c == '\'' && quote == 0:
			quote = c
		}
	}
	return false
}

// settle applies what one top-level simple command does to the recorded
// files, after it has been classified: the text its echo, printf or heredoc
// writes, and doubt over any file it may have changed otherwise. docs are the
// heredocs this command carries; fromDocs holds the paths heredocs of the
// same call wrote, so a tee later in their pipeline keeps that text.
func (w *writtenFiles) settle(seg string, docs []heredoc, fromDocs map[string]bool) {
	words := stripWrappers(shellWords(seg))
	targets := redirectTargets(seg)
	for _, d := range docs {
		putOnce(w, d.targets, d.body)
		for _, t := range d.targets {
			fromDocs[t.path] = true
			if !d.literal && strings.ContainsAny(d.body, "$`\\") {
				w.taint(t.path)
			}
		}
		if d.script {
			w.touch(d.body)
		}
	}
	if len(docs) == 0 && len(targets) > 0 {
		content := ""
		if !strings.Contains(seg, "<<") {
			content = echoPayload(seg)
		}
		if content != "" {
			putOnce(w, targets, content)
		}
		// printf formats, echo -e escapes and $ expansion make the bytes on
		// disk differ from the words, so only plain literal text is known.
		exact := content != "" && !expands(seg) && !strings.Contains(content, `\`) &&
			(len(words) == 0 || path.Base(words[0]) != "printf" || !strings.Contains(content, "%"))
		for _, t := range targets {
			if !exact && !fromDocs[t.path] {
				w.taint(t.path)
			}
		}
	}
	if len(words) == 0 {
		return
	}
	prog := path.Base(words[0])
	for _, script := range executedScripts(seg, 0) {
		for p, content := range w.files {
			if sameFile(p, script) {
				w.touch(string(content))
			}
		}
	}
	if bodyViewers[prog] {
		return
	}
	if !bodyReaders[prog] {
		w.touch(seg)
		return
	}
	for p := range w.files {
		if !w.partial[p] && strings.Contains(seg, path.Base(p)) && !onlyReadsBody(words[1:], path.Base(p)) {
			w.partial[p] = true
		}
	}
}

// chdir follows a cd or pushd for the commands after it in the same call.
func (s *bodySource) chdir(words []string) {
	if len(words) == 0 {
		return
	}
	switch path.Base(words[0]) {
	case "cd", "pushd":
		args := words[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
			args = args[1:]
		}
		switch {
		case len(args) == 0 || args[0] == "-" || strings.ContainsAny(args[0], "$`~*?["):
			s.lost = true
		case path.IsAbs(args[0]):
			s.dir = args[0]
		default:
			s.dir = path.Join(s.dir, args[0])
		}
	case "popd":
		s.lost = true
	}
}
