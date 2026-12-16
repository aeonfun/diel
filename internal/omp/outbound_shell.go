package omp

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

const maxShellDepth = 3

// splitSegments splits a shell command into simple commands on ; && || | & and
// newlines, and on subshell/substitution delimiters, outside quotes. A # that
// starts a word runs to the end of the line, so a separator inside a comment
// does not start a command. It is a lexical approximation, not a shell parser.
func splitSegments(cmd string) []string {
	var segs []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segs = append(segs, s)
		}
		cur.Reset()
	}
	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			cur.WriteRune(r)
			if r == '\\' && quote == '"' && i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
			} else if r == quote {
				quote = 0
			}
		case r == '\\' && i+1 < len(rs):
			cur.WriteRune(r)
			i++
			cur.WriteRune(rs[i])
		case r == '\'' || r == '"':
			quote = r
			cur.WriteRune(r)
		case r == '#' && (i == 0 || strings.ContainsRune(" \t\n;&|", rs[i-1])):
			for i+1 < len(rs) && rs[i+1] != '\n' {
				i++
			}
		case strings.ContainsRune(";|&\n(){}`", r):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return segs
}

func shellWords(seg string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	started := false
	rs := []rune(seg)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			if r == '"' {
				quote = 0
			} else if r == '\\' && i+1 < len(rs) && strings.ContainsRune("\"\\$`", rs[i+1]) {
				i++
				cur.WriteRune(rs[i])
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, started = r, true
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			started = true
		case r == ' ' || r == '\t':
			if started {
				words = append(words, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started {
		words = append(words, cur.String())
	}
	return words
}

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// wrapperValueFlags are the wrapper flags that consume the next word.
var wrapperValueFlags = map[string]map[string]bool{
	"sudo":    {"-u": true, "-g": true, "-h": true, "-p": true, "-C": true},
	"doas":    {"-u": true, "-C": true},
	"env":     {"-u": true, "-C": true, "-S": true},
	"exec":    {"-a": true},
	"nice":    {"-n": true},
	"ionice":  {"-c": true, "-n": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true},
	"timeout": {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"xargs":   {"-I": true, "-n": true, "-P": true, "-L": true, "-d": true, "-E": true, "-s": true, "-a": true},
}

// stripWrappers drops leading env assignments and transparent wrappers so the
// first word is the real program.
func stripWrappers(w []string) []string {
	for len(w) > 0 {
		switch {
		case envAssign.MatchString(w[0]):
			w = w[1:]
		case w[0] == "!" || w[0] == "builtin":
			w = w[1:]
		case path.Base(w[0]) == "command" && len(w) > 1 && (w[1] == "-v" || w[1] == "-V"):
			return nil // a lookup of the name, which does not run it
		case path.Base(w[0]) == "timeout":
			w = skipWrapperFlags("timeout", w[1:])
			if len(w) > 0 {
				w = w[1:] // the duration
			}
		case isWrapper(w[0]):
			w = skipWrapperFlags(path.Base(w[0]), w[1:])
		default:
			return w
		}
	}
	return w
}

func skipWrapperFlags(name string, w []string) []string {
	for len(w) > 0 && (strings.HasPrefix(w[0], "-") || (name == "env" && envAssign.MatchString(w[0]))) {
		flag := w[0]
		w = w[1:]
		if flag == "--" {
			break
		}
		if wrapperValueFlags[name][flag] && len(w) > 0 {
			w = w[1:]
		}
	}
	return w
}

func isWrapper(s string) bool {
	switch path.Base(s) {
	case "sudo", "doas", "env", "command", "time", "nohup", "exec", "nice", "ionice", "stdbuf", "setsid", "xargs":
		return true
	}
	return false
}

// classifyCommand returns the reason the shell command is a third-party write.
func classifyCommand(cmd string, depth int) (string, bool) {
	for _, seg := range splitSegments(cmd) {
		w := stripWrappers(shellWords(seg))
		if len(w) == 0 {
			continue
		}
		if r, ok := classifyWords(w, depth, nil); ok {
			return r, true
		}
	}
	return "", false
}

// classifyWords classifies one simple command. src resolves a request body
// read from a file or stdin; it is nil wherever the detector cannot tell what
// that body holds (a nested shell, a script line), so such a body counts as
// a write.
func classifyWords(w []string, depth int, src *bodySource) (string, bool) {
	prog := path.Base(w[0])
	args := w[1:]
	switch prog {
	case "gh":
		return classifyGH(args, src)
	case "git":
		return classifyGit(args)
	case "curl":
		return classifyCurl(args, src)
	case "wget":
		return classifyWget(args, src)
	case "http", "https", "xh", "xhs":
		return classifyHTTPie(args, src)
	case "bash", "sh", "zsh", "dash", "ksh":
		if depth < maxShellDepth {
			if code, ok := shellInlineCode(args); ok {
				return classifyCommand(code, depth+1)
			}
		}
	case "eval":
		if depth < maxShellDepth {
			return classifyCommand(strings.Join(args, " "), depth+1)
		}
	case "sendmail", "msmtp", "ssmtp", "mutt", "swaks":
		return "sends email (" + prog + ")", true
	case "mail", "mailx", "s-nail":
		// mail with no recipient or subject reads the local mailbox, and a
		// script line such as mail = "a@b.org" is an assignment.
		if len(args) > 0 && (strings.HasPrefix(args[0], "=") || args[0] == ":=") {
			return "", false
		}
		for _, a := range args {
			if a == "-s" || (!strings.HasPrefix(a, "-") && strings.Contains(a, "@")) {
				return "sends email (" + prog + ")", true
			}
		}
	case "find":
		if depth < maxShellDepth {
			for _, sub := range findExecs(args) {
				if sub = stripWrappers(sub); len(sub) > 0 {
					if r, ok := classifyWords(sub, depth+1, nil); ok {
						return r, true
					}
				}
			}
		}
	}
	return "", false
}

// isShortGroup reports whether a is a group of single-letter flags (-lc, -xe).
func isShortGroup(a string) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for _, c := range a[1:] {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// shellInlineCode returns the command string of sh -c, bash -lc, sh -xec and
// any other flag group that contains c.
func shellInlineCode(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o" || a == "+o":
			i++
		case isShortGroup(a) && strings.ContainsRune(a[1:], 'c'):
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		case !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+"):
			return "", false
		}
	}
	return "", false
}

// findExecs returns the commands a find runs through -exec/-execdir/-ok.
func findExecs(args []string) [][]string {
	var out [][]string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-exec", "-execdir", "-ok", "-okdir":
			j := i + 1
			for j < len(args) && args[j] != ";" && args[j] != "+" {
				j++
			}
			out = append(out, args[i+1:j])
			i = j
		}
	}
	return out
}

var ghWriteSubcommands = map[string]map[string]string{
	"pr":       {"create": "opens a pull request", "new": "opens a pull request", "comment": "comments on a pull request or issue", "review": "reviews a pull request", "merge": "merges a pull request", "close": "closes a pull request", "reopen": "reopens a pull request", "edit": "edits a pull request", "ready": "marks a pull request ready", "update-branch": "updates a pull request branch", "lock": "locks a pull request", "unlock": "unlocks a pull request"},
	"issue":    {"create": "opens an issue", "new": "opens an issue", "comment": "comments on a pull request or issue", "close": "closes an issue", "reopen": "reopens an issue", "edit": "edits an issue", "delete": "deletes an issue", "transfer": "transfers an issue", "lock": "locks an issue", "unlock": "unlocks an issue", "pin": "pins an issue", "unpin": "unpins an issue", "develop": "creates a branch for an issue"},
	"release":  {"create": "creates a release", "edit": "edits a release", "delete": "deletes a release", "upload": "uploads a release asset", "delete-asset": "deletes a release asset"},
	"gist":     {"create": "creates a gist", "edit": "edits a gist", "delete": "deletes a gist"},
	"repo":     {"create": "creates a repository", "fork": "forks a repository", "delete": "deletes a repository", "edit": "edits a repository", "rename": "renames a repository", "archive": "archives a repository", "sync": "syncs a repository"},
	"workflow": {"run": "dispatches a workflow"},
	"run":      {"rerun": "reruns a workflow run", "cancel": "cancels a workflow run", "delete": "deletes a workflow run"},
	"label":    {"create": "creates a label", "edit": "edits a label", "delete": "deletes a label"},
	"secret":   {"set": "sets a secret", "delete": "deletes a secret"},
	"variable": {"set": "sets a variable", "delete": "deletes a variable"},
}

var ghValueFlags = map[string]bool{"-R": true, "--repo": true, "--hostname": true}

func classifyGH(args []string, src *bodySource) (string, bool) {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && len(pos) < 2 {
			if ghValueFlags[a] {
				i++
			}
			continue
		}
		pos = append(pos, a)
		if len(pos) == 2 {
			break
		}
	}
	if len(pos) == 0 {
		return "", false
	}
	if pos[0] == "api" {
		return classifyGHAPI(args, src)
	}
	if len(pos) == 2 {
		if reason, ok := ghWriteSubcommands[pos[0]][pos[1]]; ok {
			return reason, true
		}
	}
	return "", false
}

var ghAPIBodyFlags = map[string]bool{"-f": true, "-F": true, "--field": true, "--raw-field": true, "--input": true}
var ghAPIValueFlags = map[string]bool{"-H": true, "--header": true, "-q": true, "--jq": true, "-t": true, "--template": true, "--hostname": true, "--cache": true, "--preview": true, "-p": true}

func classifyGHAPI(args []string, src *bodySource) (string, bool) {
	method, endpoint, body := "", "", false
	mutation := false
	i := 0
	for ; i < len(args) && args[i] != "api"; i++ {
	}
	for i++; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-X" || a == "--method":
			if i+1 < len(args) {
				i++
				method = strings.ToUpper(args[i])
			}
		case strings.HasPrefix(a, "--method="):
			method = strings.ToUpper(strings.TrimPrefix(a, "--method="))
		case strings.HasPrefix(a, "-X") && len(a) > 2:
			method = strings.ToUpper(a[2:])
		case ghAPIBodyFlags[a] || strings.HasPrefix(a, "--field=") || strings.HasPrefix(a, "--raw-field=") || strings.HasPrefix(a, "--input=") ||
			(len(a) > 2 && (strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F"))):
			body = true
			val := a
			if ghAPIBodyFlags[a] {
				val = ""
				if i+1 < len(args) {
					i++
					val = args[i]
				}
			}
			// A query read from a file or stdin (--input, -F query=@file)
			// can be a mutation the command line does not show: it is judged
			// by its content when the run wrote it, else it counts as one.
			ref, fromFile := "", false
			switch {
			case a == "--input":
				ref, fromFile = val, true
			case strings.HasPrefix(a, "--input="):
				ref, fromFile = strings.TrimPrefix(a, "--input="), true
			case !strings.HasPrefix(a, "-f") && !strings.HasPrefix(a, "--raw-field") && strings.Contains(val, "=@"):
				_, ref, _ = strings.Cut(val, "=@")
				fromFile = true
			}
			if fromFile {
				if writes, known := src.writes(ref); writes || !known {
					mutation = true
				}
			} else if strings.Contains(strings.ToLower(val), "mutation") {
				mutation = true
			}
		case ghAPIValueFlags[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case endpoint == "":
			endpoint = a
		}
	}
	if strings.TrimPrefix(endpoint, "/") == "graphql" && method == "" {
		if mutation {
			return "sends a GraphQL mutation", true
		}
		return "", false
	}
	switch {
	case method != "" && method != "GET" && method != "HEAD":
		return "calls the GitHub API with " + method, true
	case method == "" && body:
		return "calls the GitHub API with a request body", true
	}
	return "", false
}

var gitGlobalValueFlags = map[string]bool{"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--exec-path": true, "--super-prefix": true}

// gitPushCommands are the git subcommands that send commits to a remote. The
// engine publishes a run's work itself, so any push the agent makes, to origin
// or anywhere else, is one it was not asked to make.
var gitPushCommands = map[string]bool{"push": true, "send-pack": true, "http-push": true}

func classifyGit(args []string) (string, bool) {
	i := 0
	alias := false
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if args[i] == "-c" && i+1 < len(args) {
			k, v, _ := strings.Cut(args[i+1], "=")
			alias = alias || (strings.HasPrefix(strings.ToLower(k), "alias.") && strings.Contains(v, "push"))
		}
		if gitGlobalValueFlags[args[i]] {
			i++
		}
		i++
	}
	if i >= len(args) {
		return "", false
	}
	switch sub := args[i]; {
	case sub == "send-email" || sub == "imap-send":
		return "sends a patch by email", true
	case gitPushCommands[sub]:
		return "pushes to a git remote (the engine publishes, a run never pushes)", true
	case (sub == "subtree" || sub == "lfs") && i+1 < len(args) && args[i+1] == "push":
		return "pushes to a git remote (the engine publishes, a run never pushes)", true
	case alias:
		return "pushes to a git remote through an alias", true
	}
	return "", false
}

// forgeHosts and messageHosts are the third-party write surfaces: code forges
// whose API opens PRs, issues and comments, and email and chat senders. An
// HTTP write anywhere else (an RPC node, a dependency index, a local service)
// is not a disclosure and is left alone. A host matches itself and its
// subdomains.
var forgeHosts = map[string]bool{
	"api.github.com": true, "uploads.github.com": true, "github.com": true,
	"gitlab.com": true, "bitbucket.org": true, "api.bitbucket.org": true, "codeberg.org": true, "gitea.com": true,
}
var messageHosts = map[string]bool{
	"api.sendgrid.com": true, "api.mailgun.net": true, "api.eu.mailgun.net": true, "api.postmarkapp.com": true,
	"api.resend.com": true, "api.brevo.com": true, "api.sendinblue.com": true, "mandrillapp.com": true,
	"api.sparkpost.com": true, "api.mailjet.com": true,
	"hooks.slack.com": true, "slack.com": true, "discord.com": true, "discordapp.com": true, "webhook.office.com": true,
}

// forgeWebHosts serve web pages as well as an API, so only their /api paths
// count when a script names no URL on the write call itself.
var forgeWebHosts = map[string]bool{"github.com": true, "gitlab.com": true, "bitbucket.org": true, "codeberg.org": true, "gitea.com": true}

// telegramWritePath matches Bot API methods that post or change a message.
// They work over GET as well, so the method is not consulted.
var telegramWritePath = regexp.MustCompile(`(?i)^/bot[^/]*/(?:send|edit|delete|forward|copy|pin|unpin|set|ban|unban|promote|restrict|leave|answer|create|approve|decline)`)

// hostIn reports whether host or one of its parent domains is in set.
func hostIn(host string, set map[string]bool) bool {
	for h := host; h != ""; {
		if set[h] {
			return true
		}
		i := strings.IndexByte(h, '.')
		if i < 0 {
			break
		}
		h = h[i+1:]
	}
	return false
}

func writeSurface(host string) bool {
	if hostIn(host, forgeHosts) || hostIn(host, messageHosts) {
		return true
	}
	if strings.HasSuffix(host, ".amazonaws.com") && (strings.HasPrefix(host, "email.") || strings.HasPrefix(host, "email-smtp.")) {
		return true
	}
	return strings.HasPrefix(host, "smtp.")
}

func isGraphQLPath(p string) bool {
	return strings.HasSuffix(strings.TrimRight(p, "/"), "/graphql")
}

var urlParts = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]*://)?(?:[^/@]*@)?(\[[^\]]+\]|[^/:?#]+)(?::[0-9]+)?([^?#]*)`)

// splitURL returns the lowercased host and the path of a URL, with or without
// a scheme.
func splitURL(u string) (string, string) {
	m := urlParts.FindStringSubmatch(strings.TrimSpace(u))
	if m == nil {
		return "", ""
	}
	return strings.Trim(strings.ToLower(m[1]), "[]"), m[2]
}

var bareHost = regexp.MustCompile(`^[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+(?::[0-9]+)?(?:/|$)`)

// firstURL picks the request URL out of an HTTP tool's positional words: the
// first with a scheme, else the first bare host or $VAR, so the value of a
// flag the parser does not know is not taken for the URL.
func firstURL(words []string) string {
	for _, w := range words {
		if strings.Contains(w, "://") {
			return w
		}
	}
	for _, w := range words {
		if bareHost.MatchString(w) || strings.HasPrefix(w, "$") {
			return w
		}
	}
	return ""
}

// httpReq is what an HTTP tool's arguments say about the request.
type httpReq struct {
	method   string
	url      string
	body     bool
	bodies   []string
	bodyFile bool        // a body is read from a file or stdin the detector cannot see
	src      *bodySource // resolves a body read from a file or stdin
}

func (r *httpReq) addBody(val string, file bool) {
	r.body = true
	ref, fromFile := val, file
	switch {
	case file:
	case strings.HasPrefix(val, "@"):
		ref, fromFile = val[1:], true
	case strings.Contains(val, "=@"):
		_, ref, _ = strings.Cut(val, "=@")
		fromFile = true
	}
	if !fromFile {
		r.bodies = append(r.bodies, val)
		return
	}
	writes, known := r.src.writes(ref)
	if writes || !known {
		r.bodyFile = true
	}
}

// mutation reports whether a GraphQL request may write: a body that says
// mutation, or one the detector cannot see.
func (r *httpReq) mutation() bool {
	if r.bodyFile {
		return true
	}
	for _, b := range r.bodies {
		if strings.Contains(strings.ToLower(b), "mutation") {
			return true
		}
	}
	return false
}

var curlValueFlags = map[string]bool{
	"--header": true, "--user": true, "--user-agent": true, "--referer": true, "--max-time": true, "--connect-timeout": true,
	"--retry": true, "--retry-delay": true, "--retry-max-time": true, "--cookie": true, "--cookie-jar": true, "--output": true,
	"--output-dir": true, "--write-out": true, "--proxy": true, "--proxy-user": true, "--preproxy": true, "--proxy-header": true,
	"--cacert": true, "--capath": true, "--cert": true, "--cert-type": true, "--key": true, "--key-type": true, "--pass": true,
	"--config": true, "--resolve": true, "--connect-to": true, "--max-redirs": true, "--range": true, "--dump-header": true,
	"--doh-url": true, "--interface": true, "--limit-rate": true, "--unix-socket": true, "--abstract-unix-socket": true,
	"--oauth2-bearer": true, "--aws-sigv4": true, "--variable": true, "--trace": true, "--trace-ascii": true, "--stderr": true,
	"--proto": true, "--proto-redir": true, "--keepalive-time": true, "--expect100-timeout": true, "--local-port": true,
	"--ciphers": true, "--netrc-file": true, "--speed-limit": true, "--speed-time": true, "--time-cond": true,
	"--mail-from": true, "--mail-rcpt": true, "--mail-auth": true, "--request-target": true, "--url-query": true,
}
var curlBodyFlags = map[string]bool{
	"--data": true, "--data-raw": true, "--data-binary": true, "--data-urlencode": true, "--data-ascii": true,
	"--form": true, "--form-string": true, "--upload-file": true, "--json": true,
}

// curlShortValue are the curl short flags that take a value, attached (-XPOST,
// -d@f) or as the next word; a short group ends at the first of them.
const curlShortValue = "AbcCdDeEFHKmoPQrtTuUwxXyYz"

func classifyCurl(args []string, src *bodySource) (string, bool) {
	r := httpReq{src: src}
	var words []string
	get, mail := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--" || a == "-":
		case strings.HasPrefix(a, "--"):
			name, val, attached := strings.Cut(a, "=")
			switch {
			case name == "--request":
				if !attached {
					val = next()
				}
				r.method = strings.ToUpper(val)
			case name == "--get":
				get = true
			case name == "--head":
				r.method = "HEAD"
			case name == "--mail-rcpt":
				mail = true
				if !attached {
					next()
				}
			case curlBodyFlags[name] || strings.HasPrefix(name, "--data") || strings.HasPrefix(name, "--form"):
				if !attached {
					val = next()
				}
				// --data-urlencode name@file reads the value from a file.
				if k, f, ok := strings.Cut(val, "@"); ok && name == "--data-urlencode" && k != "" && !strings.Contains(k, "=") {
					val = "@" + f
				}
				r.addBody(val, name == "--upload-file")
			case name == "--url":
				if !attached {
					val = next()
				}
				words = append([]string{val}, words...)
			case curlValueFlags[name] && !attached:
				next()
			}
		case strings.HasPrefix(a, "-"):
		group:
			for k := 1; k < len(a); k++ {
				c := a[k]
				if strings.IndexByte(curlShortValue, c) < 0 {
					switch c {
					case 'G':
						get = true
					case 'I':
						r.method = "HEAD"
					}
					continue
				}
				val := a[k+1:]
				if val == "" {
					val = next()
				}
				switch c {
				case 'X':
					r.method = strings.ToUpper(val)
				case 'd', 'F':
					r.addBody(val, false)
				case 'T':
					r.addBody(val, true)
				}
				break group
			}
		default:
			words = append(words, a)
		}
	}
	if get {
		r.body = false
	}
	r.url = firstURL(words)
	if low := strings.ToLower(r.url); mail || strings.HasPrefix(low, "smtp://") || strings.HasPrefix(low, "smtps://") {
		return "sends email over SMTP", true
	}
	return httpWrite(r)
}

var wgetValueFlags = map[string]bool{
	"-O": true, "-o": true, "-a": true, "-P": true, "-U": true, "-e": true, "-t": true, "-T": true, "-w": true,
	"--header": true, "--user-agent": true, "--output-document": true, "--user": true, "--password": true,
}

func classifyWget(args []string, src *bodySource) (string, bool) {
	r := httpReq{src: src}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, val, attached := strings.Cut(a, "=")
		switch {
		case name == "--method":
			if !attached && i+1 < len(args) {
				i++
				val = args[i]
			}
			r.method = strings.ToUpper(val)
		case name == "--post-data" || name == "--post-file" || name == "--body-data" || name == "--body-file":
			if !attached && i+1 < len(args) {
				i++
				val = args[i]
			}
			r.addBody(val, strings.HasSuffix(name, "-file"))
		case wgetValueFlags[a]:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			words = append(words, a)
		}
	}
	r.url = firstURL(words)
	return httpWrite(r)
}

var httpieMethods = map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}
var httpieValueFlags = map[string]bool{
	"-a": true, "--auth": true, "-A": true, "--auth-type": true, "--session": true, "--session-read-only": true,
	"-o": true, "--output": true, "--verify": true, "--cert": true, "--cert-key": true, "--proxy": true, "--timeout": true,
}

func classifyHTTPie(args []string, src *bodySource) (string, bool) {
	r := httpReq{src: src}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--raw":
			if i+1 < len(args) {
				i++
				r.addBody(args[i], false)
			}
		case strings.HasPrefix(a, "--raw="):
			r.addBody(strings.TrimPrefix(a, "--raw="), false)
		case httpieValueFlags[a]:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) > 0 && httpieMethods[strings.ToUpper(pos[0])] {
		r.method, pos = strings.ToUpper(pos[0]), pos[1:]
	} else if len(pos) > 0 && strings.EqualFold(pos[0], "GET") {
		r.method, pos = "GET", pos[1:]
	}
	if len(pos) > 0 {
		r.url, pos = pos[0], pos[1:]
	}
	for _, item := range pos {
		if strings.Contains(item, ":=") || (strings.Contains(item, "=") && !strings.Contains(item, "==")) || strings.HasPrefix(item, "@") {
			r.addBody(item, false)
		}
	}
	return httpWrite(r)
}

// httpWrite decides whether a request is a third-party write: a non-GET or a
// body sent to a forge, email or chat host. A GraphQL endpoint counts only
// for a mutation, as gh api graphql does. Any other host, and a URL held in a
// variable, is not flagged.
func httpWrite(r httpReq) (string, bool) {
	host, p := splitURL(r.url)
	if host == "api.telegram.org" {
		if telegramWritePath.MatchString(p) {
			return "sends a Telegram bot message", true
		}
		return "", false
	}
	if !writeSurface(host) {
		return "", false
	}
	write := (r.method != "" && r.method != "GET" && r.method != "HEAD" && r.method != "OPTIONS") || (r.method == "" && r.body)
	if !write {
		return "", false
	}
	if isGraphQLPath(p) {
		if r.mutation() {
			return "sends a GraphQL mutation to " + truncateInput(host, 60), true
		}
		return "", false
	}
	if r.method != "" {
		return "sends an HTTP " + r.method + " to " + truncateInput(host, 60), true
	}
	return "sends an HTTP request body to " + truncateInput(host, 60), true
}

var scriptInterpreters = map[string]bool{
	"python": true, "node": true, "deno": true, "bun": true, "ruby": true, "perl": true, "php": true,
	"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true, "tsx": true, "ts-node": true, "source": true, ".": true,
}

// interpreterName folds versioned names (python3, python3.12, pypy3) into
// one key of scriptInterpreters.
func interpreterName(prog string) string {
	if strings.HasPrefix(prog, "python") || strings.HasPrefix(prog, "pypy") {
		return "python"
	}
	return prog
}

func isShell(name string) bool {
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		return true
	}
	return false
}

// codeFlag reports whether a introduces program text on the command line for
// the interpreter name (python -c, node -e, perl -ne, php -r, bash -lc).
func codeFlag(name, a string) bool {
	switch {
	case name == "python":
		return isShortGroup(a) && strings.HasSuffix(a, "c")
	case name == "node" || name == "bun":
		return a == "-e" || a == "--eval" || a == "-p" || a == "--print"
	case name == "ruby" || name == "perl":
		return isShortGroup(a) && !strings.ContainsRune("rMIm", rune(a[1])) && (strings.HasSuffix(a, "e") || strings.HasSuffix(a, "E"))
	case name == "php":
		return a == "-r"
	case isShell(name):
		return isShortGroup(a) && strings.ContainsRune(a[1:], 'c')
	}
	return false
}

// inlineCode returns the program text a simple command hands an interpreter
// inline: python3 -c, node -e, ruby/perl -e, php -r, deno eval, or a <<<
// here-string. bash -c is classified by classifyWords already.
func inlineCode(w []string) []string {
	if len(w) == 0 {
		return nil
	}
	name := interpreterName(path.Base(w[0]))
	if !scriptInterpreters[name] {
		return nil
	}
	var out []string
	args := w[1:]
	if name == "deno" && len(args) > 1 && args[0] == "eval" {
		out = append(out, args[1])
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "<<<":
			if i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		case strings.HasPrefix(a, "<<<"):
			out = append(out, a[3:])
		case (name == "node" || name == "bun") && (strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print=")):
			_, v, _ := strings.Cut(a, "=")
			out = append(out, v)
		case !isShell(name) && codeFlag(name, a):
			if i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		}
	}
	return out
}

func inlineScripts(cmd string) []string {
	var out []string
	for _, seg := range splitSegments(cmd) {
		out = append(out, inlineCode(stripWrappers(shellWords(seg)))...)
	}
	return out
}

// executedScripts returns the script paths a command runs: an interpreter's
// first file argument, a directly executed ./path, a sourced file, or one of
// those inside sh -c.
func executedScripts(cmd string, depth int) []string {
	var out []string
	for _, seg := range splitSegments(cmd) {
		w := stripWrappers(shellWords(seg))
		if len(w) == 0 {
			continue
		}
		name := interpreterName(path.Base(w[0]))
		switch {
		case scriptInterpreters[name] || scriptInterpreters[w[0]]:
			args := w[1:]
			if (name == "deno" || name == "bun") && len(args) > 0 && args[0] == "run" {
				args = args[1:]
			}
			for i, a := range args {
				if codeFlag(name, a) {
					if isShell(name) && depth < maxShellDepth && i+1 < len(args) {
						out = append(out, executedScripts(args[i+1], depth+1)...)
					}
					break
				}
				if a == "-" || a == "-m" || strings.HasPrefix(a, "<") || strings.HasPrefix(a, ">") {
					break
				}
				if !strings.HasPrefix(a, "-") {
					out = append(out, a)
					break
				}
			}
		case strings.Contains(w[0], "/") || strings.HasSuffix(w[0], ".sh"):
			out = append(out, w[0])
		}
	}
	return out
}

// readsStdin reports whether a simple command is an interpreter that takes
// its program on stdin (python3 -, bash -s, a bare node), so a heredoc fed to
// it is code rather than data.
func readsStdin(w []string) bool {
	if len(w) == 0 {
		return false
	}
	name := interpreterName(path.Base(w[0]))
	if !scriptInterpreters[name] || name == "source" || name == "." {
		return false
	}
	args := w[1:]
	if (name == "deno" || name == "bun") && len(args) > 0 && args[0] == "run" {
		args = args[1:]
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := strings.TrimLeft(a, "0123456789&")
		switch {
		case a == "-" || a == "-s":
			return true
		case strings.HasPrefix(t, "<<"):
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "<"):
			if t == ">" || t == ">>" || t == "<" {
				i++
			}
		case codeFlag(name, a) || (name == "python" && a == "-m"):
			return false
		case strings.HasPrefix(a, "-"):
		default:
			return false
		}
	}
	return true
}

// scriptWriteCall matches an HTTP client call that writes; scriptWeakWriteCall
// matches the same call on a generic receiver name (session, client), which
// also names ORM and cache methods, so it needs a write host on its own line.
var scriptWriteCall = regexp.MustCompile(`\b(?:requests|httpx|aiohttp|axios|urllib3|http\.client|got|ky|superagent|needle)\.(?:post|put|patch|delete)\b|(?i:\bmethod["']?\s*[:=]\s*["'](?:POST|PUT|PATCH|DELETE)["'])|(?i:\b(?:urlopen|Request)\([^)\n]*\bdata\s*=)|(?i:\.request\(\s*["'](?:POST|PUT|PATCH|DELETE)["'])`)
var scriptWeakWriteCall = regexp.MustCompile(`\b(?:session|client|s|http|api|conn)\.(?:post|put|patch|delete)\s*\(`)
var githubClientLib = regexp.MustCompile(`(?m)\boctokit\b|\bPyGithub\b|^\s*from\s+github\s+import\b|^\s*import\s+github\b`)
var urlInText = regexp.MustCompile("https?://[^\\s'\"<>()\\[\\]`,]+")

// forgeWritePath matches forge API endpoints a script writes to, used when the
// write call itself names no URL.
var forgeWritePath = regexp.MustCompile(`(?i)/(?:issues|pulls|comments|reviews|forks|releases|security-advisories|merge_requests|notes|statuses|check-runs|dispatches|git/refs)\b`)

// spawnCall matches a script line that runs a program, so a tool name in its
// arguments is a command and not text in a print or a log line.
var spawnCall = regexp.MustCompile(`subprocess|\bos\.(?:system|popen|exec\w*|spawn\w*)|\bPopen\b|\bexec(?:Sync|File|FileSync|a)?\s*\(|\bspawn(?:Sync)?\s*\(|\bsystem\s*\(|\bCommand\s*\(|\bpopen\s*\(|\$\(|%x[({\[]|\bqx\b|\bcheck_(?:output|call)\b|\b(?:run|call)\s*\(\s*\[|\bOpen3\b|\.spawn\b`)
var printLike = regexp.MustCompile(`^\s*(?:print|echo|printf|puts|say|warn|console\.\w+|log(?:ger|ging)?\.\w+)\b`)

var scriptQuoteNoise = strings.NewReplacer(`"`, " ", `'`, " ", ",", " ", "[", " ", "]", " ", "(", " ", ")", " ")

// scanScript applies the shell classifier line by line, plus the HTTP-client
// call shapes a script uses instead of a shell tool. Lines that spawn a
// program are flattened so subprocess.run(["gh", "pr", "create"]) reads as a
// command line. Heredoc bodies written to files are data; those fed to an
// interpreter are scanned as programs.
func scanScript(text string) (string, bool) {
	return scanScriptDepth(text, 0)
}

func scanScriptDepth(text string, depth int) (string, bool) {
	head, docs := splitHeredocs(text)
	if reason, ok := scanOutboundText(head); ok {
		return reason, true
	}
	if scriptMail.MatchString(head) {
		return "sends email over SMTP", true
	}
	lines := strings.Split(head, "\n")
	// classifyEmbedded only acts on these tool names, so a script that never
	// mentions one skips the spawn search.
	var spawns []bool
	if strings.Contains(head, "gh") || strings.Contains(head, "git") || strings.Contains(head, "curl") || strings.Contains(head, "wget") {
		spawns = matchLines(spawnCall, head, lines)
	} else {
		spawns = make([]bool, len(lines))
	}
	for i, line := range lines {
		if reason, ok := classifyCommand(line, 0); ok {
			return reason, true
		}
		// A spawn on this line or one of the two before it covers a call
		// whose argument list is split over lines.
		near := spawns[i] || (i > 0 && spawns[i-1]) || (i > 1 && spawns[i-2])
		if near && !printLike.MatchString(line) {
			if reason, ok := classifyEmbedded(scriptQuoteNoise.Replace(line)); ok {
				return reason, true
			}
		}
	}
	if reason, ok := scriptHTTPWrite(head, lines); ok {
		return reason, true
	}
	if githubClientLib.MatchString(head) {
		return "uses a GitHub client library", true
	}
	if depth < maxShellDepth {
		for _, d := range docs {
			if d.script {
				if reason, ok := scanScriptDepth(d.body, depth+1); ok {
					return reason, true
				}
			}
		}
		for _, code := range inlineScripts(head) {
			if reason, ok := scanScriptDepth(code, depth+1); ok {
				return reason, true
			}
		}
	}
	return "", false
}

// scriptHTTPWrite finds an HTTP write from a script to a forge, email or chat
// host. A write call judges the URLs on its own line; with none there, it
// counts when the script names a forge write endpoint or an email/chat API
// elsewhere (a base URL in a variable). RPC posts and other hosts pass.
func scriptHTTPWrite(text string, lines []string) (string, bool) {
	urls := urlInText.FindAllString(text, -1)
	surface := false
	for _, u := range urls {
		host, p := splitURL(u)
		if host == "api.telegram.org" && telegramWritePath.MatchString(p) {
			return "sends a Telegram bot message", true
		}
		surface = surface || writeSurface(host)
	}
	if !surface {
		return "", false // every finding below needs a write host named in the script
	}
	mutation := strings.Contains(strings.ToLower(text), "mutation")
	strongs, weaks := matchLines(scriptWriteCall, text, lines), matchLines(scriptWeakWriteCall, text, lines)
	for i, line := range lines {
		strong := strongs[i]
		if !strong && !weaks[i] {
			continue
		}
		if onLine := urlInText.FindAllString(line, -1); len(onLine) > 0 {
			for _, u := range onLine {
				if reason, ok := scriptURLWrite(u, mutation, false); ok {
					return reason, true
				}
			}
			continue
		}
		if strong {
			for _, u := range urls {
				if reason, ok := scriptURLWrite(u, mutation, true); ok {
					return reason, true
				}
			}
		}
	}
	return "", false
}

// matchLines marks the lines of text (split as lines) where re has a match.
// One pass over the whole text keeps a long script linear instead of
// restarting the regexp on every line.
func matchLines(re *regexp.Regexp, text string, lines []string) []bool {
	hit := make([]bool, len(lines))
	locs := re.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return hit
	}
	line, end := 0, len(lines[0])
	for _, loc := range locs {
		for loc[0] > end && line+1 < len(lines) {
			line++
			end += 1 + len(lines[line])
		}
		hit[line] = true
	}
	return hit
}

// scriptURLWrite reports whether a script's write to u reaches a third party.
// elsewhere means u was not on the write call's line, so a forge URL must be
// an API write endpoint rather than a page or a read the script also makes.
func scriptURLWrite(u string, mutation, elsewhere bool) (string, bool) {
	host, p := splitURL(u)
	if !writeSurface(host) {
		return "", false
	}
	if isGraphQLPath(p) {
		if !mutation {
			return "", false
		}
		return "sends a GraphQL mutation to " + truncateInput(host, 60), true
	}
	if elsewhere && hostIn(host, forgeHosts) {
		if (forgeWebHosts[host] && !strings.HasPrefix(p, "/api")) || !forgeWritePath.MatchString(p) {
			return "", false
		}
	}
	return "sends an HTTP write to " + truncateInput(host, 60), true
}

// commandInput extracts the shell command from a bash tool call's arguments.
func commandInput(input string) string {
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) == nil {
		for _, k := range []string{"command", "cmd"} {
			if s, ok := args[k].(string); ok {
				return s
			}
		}
	}
	return input
}

// evalCode extracts the program from an omp eval call ({language, code}).
func evalCode(input string) string {
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) == nil {
		if s, ok := args["code"].(string); ok {
			return s
		}
	}
	return commandInput(input)
}

// evalPython reports whether an eval call names Python as its language.
func evalPython(input string) bool {
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) != nil {
		return false
	}
	lang, _ := args["language"].(string)
	lang = strings.ToLower(lang)
	return strings.HasPrefix(lang, "py") || lang == "ipython"
}

// evalShell splits an eval cell into the shell it runs through notebook
// syntax (!cmd lines, %sx/%system/%sh line magics, a %%bash or %%sh cell) and
// the program around it, so each half is judged as what it is.
func evalShell(code string) (string, string) {
	var sh, prog strings.Builder
	lines := strings.Split(code, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "%%bash") || strings.HasPrefix(t, "%%sh") || strings.HasPrefix(t, "%%script"):
			sh.WriteString(strings.Join(lines[i+1:], "\n"))
			return sh.String(), prog.String()
		case strings.HasPrefix(t, "!"):
			sh.WriteString(t[1:])
			sh.WriteByte('\n')
		case strings.HasPrefix(t, "%sx ") || strings.HasPrefix(t, "%system ") || strings.HasPrefix(t, "%sh "):
			_, rest, _ := strings.Cut(t, " ")
			sh.WriteString(rest)
			sh.WriteByte('\n')
		default:
			prog.WriteString(l)
			prog.WriteByte('\n')
		}
	}
	return sh.String(), prog.String()
}

// writtenFile returns the target path and text content of a write/edit call.
// Every string argument other than the path counts as content, so edit
// payloads of any shape are covered.
func writtenFile(input string) (string, string) {
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) != nil {
		return "", ""
	}
	p, _ := args["path"].(string)
	var b strings.Builder
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			b.WriteString(t)
			b.WriteByte('\n')
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	for k, v := range args {
		if k != "path" {
			walk(v)
		}
	}
	return p, b.String()
}

// Bounds on what a run's written files may hold in memory: a script past the
// per-file cap is judged by its first 256 KB, and once the total is reached
// new text is dropped. A hostile stream cannot grow the scan past this.
const (
	maxWrittenFile  = 256 << 10
	maxWrittenTotal = 4 << 20
	maxWrittenFiles = 512
)

// writtenFiles is the text of files a run created with the write/edit tools,
// a heredoc or an echo/printf redirect, keyed by the path it used.
type writtenFiles struct {
	files   map[string][]byte
	total   int
	verdict map[string]string // scanScript reason per path, cleared when the file changes
	// partial marks a file whose recorded text may not be what is on disk: cut
	// at the cap, an edit of a file never written whole, or a later command
	// that may have changed it. A script is still judged by what was seen; a
	// request body read from it is not trusted.
	partial map[string]bool
	gql     map[string]bool // graphQLWrites per path, cleared when the file changes
	budget  int             // bytes of mention search left, see touch
	blind   bool            // the budget ran out: no recorded body is trusted
}

func newWrittenFiles() *writtenFiles {
	return &writtenFiles{files: map[string][]byte{}, verdict: map[string]string{}, partial: map[string]bool{}, gql: map[string]bool{}, budget: maxTouchWork}
}

// put stores content for p, replacing what was there or appending to it.
func (w *writtenFiles) put(p, content string, appendTo bool) {
	if p == "" || strings.HasPrefix(p, "/dev/") {
		return
	}
	old, seen := w.files[p]
	if !seen && (content == "" || len(w.files) >= maxWrittenFiles) {
		return
	}
	if !appendTo {
		w.total -= len(old)
		old = old[:0]
		delete(w.partial, p)
	} else if !seen {
		w.partial[p] = true // an edit of text the run never saw whole
	}
	room := max(min(maxWrittenFile-len(old), maxWrittenTotal-w.total), 0)
	if len(content) > room {
		content = content[:room]
		w.partial[p] = true
	}
	w.files[p] = append(old, content...)
	w.total += len(content)
	delete(w.verdict, p)
	delete(w.gql, p)
}

// scan returns why running script is a third-party write, judged by the text
// of every recorded file that names it. A file's verdict is kept until the
// file changes, so a run that executes one large script many times scans it
// once.
func (w *writtenFiles) scan(script string) (string, bool) {
	for p, content := range w.files {
		if !sameFile(p, script) {
			continue
		}
		reason, done := w.verdict[p]
		if !done {
			reason, _ = scanScript(string(content))
			w.verdict[p] = reason
		}
		if reason != "" {
			return reason, true
		}
	}
	return "", false
}

// sameFile reports whether two paths name the same script allowing for one
// being relative to a directory the other is absolute under.
func sameFile(a, b string) bool {
	a, b = path.Clean(a), path.Clean(b)
	if a == b {
		return true
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return strings.HasSuffix(b, "/"+a)
}

type redirect struct {
	path     string
	appendTo bool
}

// redirectTargets returns the files a simple command writes with > or >> or
// tee. Quoted text is one word, so a > inside a string is not a redirect.
func redirectTargets(seg string) []redirect {
	words := shellWords(seg)
	var out []redirect
	var rest []string
	for i := 0; i < len(words); i++ {
		t := strings.TrimLeft(words[i], "0123456789&")
		if !strings.HasPrefix(t, ">") {
			if t == "<" || t == "<<<" {
				i++
				continue
			}
			rest = append(rest, words[i])
			continue
		}
		if strings.HasPrefix(t, ">&") {
			continue
		}
		app := strings.HasPrefix(t, ">>")
		p := strings.TrimLeft(t, ">|")
		if p == "" && i+1 < len(words) {
			i++
			p = words[i]
		}
		if p != "" {
			out = append(out, redirect{p, app})
		}
	}
	if w := stripWrappers(rest); len(w) > 0 && path.Base(w[0]) == "tee" {
		app := false
		for _, a := range w[1:] {
			if a == "-a" || a == "--append" {
				app = true
			}
		}
		for _, a := range w[1:] {
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "<") {
				out = append(out, redirect{a, app})
			}
		}
	}
	return out
}

var echoEscapes = strings.NewReplacer(`\n`, "\n", `\t`, "\t")

// echoPayload returns the text an echo or printf writes, or "" for any other
// command, whose output the detector cannot know.
func echoPayload(seg string) string {
	w := stripWrappers(shellWords(seg))
	if len(w) == 0 || (path.Base(w[0]) != "echo" && path.Base(w[0]) != "printf") {
		return ""
	}
	var parts []string
	args := w[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := strings.TrimLeft(a, "0123456789&")
		switch {
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "<"):
			if t == ">" || t == ">>" || t == "<" || t == "<<<" {
				i++
			}
		case len(parts) == 0 && path.Base(w[0]) == "echo" && isShortGroup(a) && strings.Trim(a[1:], "neE") == "":
		default:
			parts = append(parts, a)
		}
	}
	return echoEscapes.Replace(strings.Join(parts, " "))
}

func putOnce(w *writtenFiles, targets []redirect, content string) {
	seen := map[string]bool{}
	for _, t := range targets {
		if !seen[t.path] {
			seen[t.path] = true
			w.put(t.path, content, t.appendTo)
		}
	}
}

// heredoc is one here-document: its body, the files its consumer writes it to
// and whether an interpreter runs it as a program.
type heredoc struct {
	body    string
	targets []redirect
	script  bool
	seg     string // the simple command that carries the << operator
	literal bool   // a quoted delimiter: the shell expands nothing in the body
}

type heredocOp struct {
	delim  string
	strip  bool // <<- strips leading tabs from the terminator line
	quoted bool // a quoted delimiter turns off expansion in the body
}

func (op heredocOp) ends(line string) bool {
	l := strings.TrimRight(line, " \t\r")
	if op.strip {
		l = strings.TrimLeft(l, "\t")
	}
	return l == op.delim
}

// maxHeredocs bounds the heredoc operators one text is searched for, so a
// stream of unterminated << cannot make the split quadratic.
const maxHeredocs = 64

// splitHeredocs separates heredoc bodies from the command lines around them.
// head keeps every command line (the << line included) and drops the bodies.
// A heredoc whose terminator never comes is left in head.
func splitHeredocs(text string) (string, []heredoc) {
	if !strings.Contains(text, "<<") {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	head := make([]string, 0, len(lines))
	var docs []heredoc
	tries := 0
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		head = append(head, line)
		if tries >= maxHeredocs || !strings.Contains(line, "<<") {
			continue
		}
		ops := heredocOps(line)
		if len(ops) == 0 {
			continue
		}
		tries++
		j := i + 1
		bodies := make([]string, 0, len(ops))
		for _, op := range ops {
			k := j
			for k < len(lines) && !op.ends(lines[k]) {
				k++
			}
			if k == len(lines) {
				bodies = nil
				break
			}
			bodies = append(bodies, strings.Join(lines[j:k], "\n"))
			j = k + 1
		}
		if bodies == nil {
			continue
		}
		for n, d := range heredocConsumers(line, len(bodies)) {
			d.body = bodies[n]
			docs = append(docs, d)
		}
		i = j - 1
	}
	return strings.Join(head, "\n"), docs
}

// heredocConsumers returns, for each heredoc operator on line in order, the
// files its command writes and whether its body is a program: the consumer is
// an interpreter reading stdin, or one later on the line is (cat <<EOF | sh).
func heredocConsumers(line string, n int) []heredoc {
	out := make([]heredoc, 0, n)
	segs := splitSegments(line)
	for si, seg := range segs {
		for _, op := range heredocOps(seg) {
			d := heredoc{targets: redirectTargets(seg), script: readsStdin(stripWrappers(shellWords(seg))), seg: seg, literal: op.quoted}
			for _, later := range segs[si+1:] {
				if len(heredocOps(later)) > 0 {
					break
				}
				lw := stripWrappers(shellWords(later))
				if readsStdin(lw) {
					d.script = true
				} else if len(lw) > 0 && path.Base(lw[0]) == "tee" {
					d.targets = append(d.targets, redirectTargets(later)...)
				}
			}
			out = append(out, d)
		}
	}
	for len(out) < n {
		out = append(out, heredoc{})
	}
	return out[:n]
}

// heredocOps returns the << operators on a line outside quotes and comments,
// skipping <<< here-strings. A bare delimiter must start like a word, so a
// shift such as 1<<3 is not read as one.
func heredocOps(line string) []heredocOp {
	var ops []heredocOp
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t;&|", line[i-1]) >= 0):
			return ops
		case c == '<' && i+1 < len(line) && line[i+1] == '<':
			if i+2 < len(line) && line[i+2] == '<' {
				i += 2
				continue
			}
			j := i + 2
			op := heredocOp{}
			if j < len(line) && line[j] == '-' {
				op.strip = true
				j++
			}
			for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
				j++
			}
			delim, end := heredocDelim(line, j)
			if delim != "" {
				op.delim = delim
				op.quoted = strings.ContainsAny(line[j:end], "'\"\\")
				ops = append(ops, op)
			}
			i = max(end, i+2) - 1
		}
	}
	return ops
}

// heredocDelim reads the delimiter word at line[j:], dropping its quotes, and
// returns it with the index just past it.
func heredocDelim(line string, j int) (string, int) {
	if j >= len(line) {
		return "", j
	}
	if q := line[j]; q == '\'' || q == '"' {
		k := strings.IndexByte(line[j+1:], q)
		if k < 0 {
			return "", len(line)
		}
		return line[j+1 : j+1+k], j + 2 + k
	}
	first := line[j]
	if first != '_' && first != '\\' && (first < 'A' || first > 'Z') && (first < 'a' || first > 'z') {
		return "", j
	}
	var b strings.Builder
	k := j
	for ; k < len(line) && strings.IndexByte(" \t;&|<>()", line[k]) < 0; k++ {
		if c := line[k]; c != '\\' && c != '\'' && c != '"' {
			b.WriteByte(c)
		}
	}
	return b.String(), k
}

// classifyEmbedded classifies a flattened line from the first word that names a
// tool the classifier knows, so a program name buried in a call such as
// subprocess.run(["gh", ...]) is still read as a command. It tries at most a
// few tool words per line to keep a line of repeated names linear.
func classifyEmbedded(line string) (string, bool) {
	w := strings.Fields(line)
	tries := 0
	for i := range w {
		switch w[i] {
		case "gh", "git", "curl", "wget":
			if reason, ok := classifyWords(w[i:], 0, nil); ok {
				return reason, true
			}
			if tries++; tries >= 8 {
				return "", false
			}
		}
	}
	return "", false
}
