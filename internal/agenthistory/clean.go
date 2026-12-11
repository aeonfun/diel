package agenthistory

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxPrompt = 240
	maxTitle  = 100
)

// Redacted replaces anything the scrubber masks.
const Redacted = "[redacted]"

// secretPatterns catch credentials an operator pasted into a chat, which the
// engine's exact-value redaction cannot know about. They err toward masking:
// a digest that loses a long hash is fine, one that leaks a key is not.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{10,}|sk-(?:proj-|or-v1-|live_|test_)?[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9_.-]{19,}[A-Za-z0-9_-]|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|npm_[A-Za-z0-9]{30,}|hf_[A-Za-z0-9]{30,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{16,}`),
	regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`),
	regexp.MustCompile(`\b0x[0-9a-fA-F]{64}\b`),
	regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`),
	regexp.MustCompile(`[A-Za-z0-9+_=-]{40,}`),
	regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`),
}

// assignment masks the value of KEY=value / key: value pairs whose name says
// it is a credential, keeping the name so the prompt still reads.
var assignment = regexp.MustCompile(`(?i)\b([A-Za-z0-9_]*(?:api[_-]?key|secret|token|passw(?:or)?d|pwd|private[_-]?key|credential)[A-Za-z0-9_]*)(\s*[:=]\s*)["']?[^\s"',;]{6,}["']?`)

var (
	reminderBlock = regexp.MustCompile(`(?s)<(system-reminder|command-message|command-args|local-command-stdout|local-command-stderr|task-notification)>.*?</(?:system-reminder|command-message|command-args|local-command-stdout|local-command-stderr|task-notification)>`)
	spaces        = regexp.MustCompile(`\s+`)
)

// Scrub masks credential-shaped text.
func Scrub(s string) string {
	s = assignment.ReplaceAllString(s, "${1}${2}"+Redacted)
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, Redacted)
	}
	return s
}

// clean redacts, scrubs, hides the home directory, collapses whitespace and
// truncates. Every string that leaves the package goes through it.
func clean(o Options, s string, max int) string {
	s = o.Redact(s)
	if o.Home != "" && len(o.Home) > 1 {
		s = strings.ReplaceAll(s, o.Home, "~")
	}
	s = Scrub(s)
	s = strings.TrimSpace(spaces.ReplaceAllString(s, " "))
	return truncate(s, max)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

// operatorPrompt returns the operator-typed part of a user turn, or "" when the
// turn is harness-injected (command output, notifications, interrupts).
func operatorPrompt(s string) string {
	s = strings.TrimSpace(reminderBlock.ReplaceAllString(s, ""))
	switch {
	case len(s) <= 3,
		strings.HasPrefix(s, "<"),
		strings.HasPrefix(s, "[Request interrupted"),
		strings.HasPrefix(s, "Caveat:"),
		strings.HasPrefix(s, "This session is being continued"),
		strings.HasPrefix(s, "# AGENTS.md instructions"),
		strings.HasPrefix(s, "<environment_context>"):
		return ""
	}
	return s
}

var (
	commandName = regexp.MustCompile(`<command-name>/?([^<\s]+)</command-name>`)
	leadSlash   = regexp.MustCompile(`^/([A-Za-z][\w:.-]*)(?:\s|$)`)
)

// builtinSlash are harness commands (Claude Code, Codex) that manage the
// session itself, not work worth automating.
var builtinSlash = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`compact clear copy exit quit resume model config cost help status login
		logout memory permissions doctor fast effort vim theme plugin plugins mcp agents hooks ide bug
		release-notes upgrade statusline output-style add-dir context export rewind usage new approvals
		diff mention review-mode undo feedback init-config terminal-setup privacy-settings`) {
		builtinSlash[w] = true
	}
}

// slashName returns the slash command a user turn invokes, or "". A path the
// operator pasted ("/Users/...") is not a command.
func slashName(s string) string {
	name := ""
	if m := commandName.FindStringSubmatch(s); m != nil {
		name = m[1]
	} else if m := leadSlash.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		name = m[1]
	}
	return name
}

// workSlash reports whether a slash command is worth counting.
func workSlash(name string) bool { return name != "" && !builtinSlash[strings.ToLower(name)] }

// verbs are binaries kept even when they do not look like a tool name.
var verbs = map[string]bool{
	"gh": true, "git": true, "npm": true, "npx": true, "pnpm": true, "yarn": true, "bun": true,
	"node": true, "python": true, "python3": true, "uv": true, "pip": true, "pip3": true,
	"go": true, "cargo": true, "make": true, "forge": true, "cast": true, "docker": true,
	"kubectl": true, "vercel": true, "gcloud": true, "aws": true, "railway": true, "fly": true,
	"diel": true, "omp": true, "claude": true, "codex": true,
}

// noise are file pokers and shell keywords that say nothing about a workflow.
var noise = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`ls cd cat echo head tail grep rg find fd wc sed gsed sd awk sort uniq cut tr
		chmod mkdir rm cp mv touch pwd which true false export set jq yq gron tee xargs sleep read test source .
		do done then fi else elif esac while for if case in time env command sudo exec eval wait printf break
		continue local declare unset trap shift exit return printenv basename dirname seq date stat file less
		more open diff difft du df ps kill pkill lsof curl wget tar unzip zip ln realpath readlink nl rev
		const let var function import class await async console require module yield throw typeof new
		error warn warning note fail failed success ok base64 xxd od hexdump bc expr nohup type pgrep perl`) {
		noise[w] = true
	}
}

// plumbing is universal coding substrate: in nearly every session, so it tells
// nothing about what to automate.
var plumbing = map[string]bool{}

func init() {
	for _, c := range []string{"git log", "git status", "git diff", "git branch", "git checkout", "git switch",
		"git remote", "git pull", "git fetch", "git add", "git stash", "git rev-parse", "git config", "git show",
		"git reset", "git rebase", "git init", "git clone", "git restore", "git ls-files", "git worktree",
		"git commit", "git push", "git", "gh auth", "go build", "go vet", "go test", "go", "npm install",
		"npm run", "npm", "node", "python", "python3", "make"} {
		plumbing[c] = true
	}
}

// shells run whatever follows them; a bare `bash -c ...` says nothing itself.
var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "fish": true}

// lookPath is swapped in tests. An unknown binary counts only when it is
// really installed here, which drops heredoc and inline-script lines (def,
// assert, print) that the line split would otherwise read as commands.
var lookPath = exec.LookPath

var installed = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

func isInstalled(bin string) bool {
	installed.Lock()
	defer installed.Unlock()
	ok, seen := installed.m[bin]
	if !seen {
		_, err := lookPath(bin)
		ok = err == nil
		installed.m[bin] = ok
	}
	return ok
}

var heredocStart = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// stripHeredocs drops heredoc bodies, which are data or another language.
func stripHeredocs(cmd string) string {
	var out []string
	end := ""
	for _, l := range strings.Split(cmd, "\n") {
		if end != "" {
			if strings.TrimSpace(l) == end {
				end = ""
			}
			continue
		}
		out = append(out, l)
		if m := heredocStart.FindStringSubmatch(l); m != nil {
			end = m[1]
		}
	}
	return strings.Join(out, "\n")
}

var (
	segmentSep = regexp.MustCompile(`&&|\|\||[|;\n]|\bthen\b|\bdo\b`)
	toolName   = regexp.MustCompile(`^[a-z][a-z0-9._-]+$`)
	subName    = regexp.MustCompile(`^[A-Za-z0-9][\w.:-]*$`)
)

// normCmd splits a shell line into the binaries it runs and labels each
// `binary subcommand` (script basename for node/python).
func normCmd(cmd string) []string {
	var out []string
	for _, seg := range segmentSep.Split(stripHeredocs(cmd), -1) {
		seg = strings.TrimLeft(strings.TrimSpace(seg), `"'(`+"`")
		toks := strings.Fields(seg)
		if len(toks) == 0 {
			continue
		}
		bin := toks[0]
		if strings.HasPrefix(bin, "$") || strings.Contains(bin, "=") {
			continue
		}
		base := filepath.Base(bin)
		if noise[base] || noise[bin] {
			continue
		}
		if !verbs[base] {
			script := strings.ContainsRune(bin, '/')
			if !toolName.MatchString(base) || len(base) < 3 || (!script && strings.Contains(base, ".")) {
				continue
			}
			if !script && !isInstalled(base) {
				continue
			}
		}
		label := base
		for _, t := range toks[1:] {
			if t == "" || strings.HasPrefix(t, "-") {
				continue
			}
			sub := filepath.Base(t)
			if len(sub) <= 40 && subName.MatchString(sub) {
				label = base + " " + sub
			}
			break
		}
		if shells[label] {
			continue
		}
		out = append(out, label)
	}
	return out
}

// stop words never make a theme key.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the a an and or but of to in on for with at by from is are be it this that
		i you we can could should would do does did my your our me us its as if then else so what how why when
		where which who not no yes okay ok just get got make made need want please thanks lets let also more
		most some any all one two now new use using used via add update change into out up off over about like
		know see look try help run running runs file files repo pr prs session task they them these those their
		there here have has had been will was were only each good line page still such very much many than done
		work working works thing things stuff really actually maybe right left same other another every both
		again back down give take keep show tell find found well better best first last next current whole full
		part sure fine great nice cool`) {
		stop[w] = true
	}
}

var nonWord = regexp.MustCompile(`[^a-z0-9 ]+`)

// themeKey normalises a title so near-identical ones collapse together.
func themeKey(title string) string {
	t := nonWord.ReplaceAllString(strings.ToLower(title), " ")
	var words []string
	for _, w := range strings.Fields(t) {
		if stop[w] || w == strings.ToLower(Redacted) || w == "redacted" {
			continue
		}
		words = append(words, w)
		if len(words) == 6 {
			break
		}
	}
	return strings.Join(words, " ")
}
