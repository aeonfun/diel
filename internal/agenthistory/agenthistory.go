// Package agenthistory reads the operator's local coding-agent history (Claude
// Code and Codex transcripts) and reduces it to a small, scrubbed digest of
// recurring work: session titles, opening prompts, normalised shell commands,
// MCP tools, slash commands and projects.
//
// The engine runs it before omp starts, for a skill that declares the
// local_history_read capability under an active grant, and hands the model only
// the digest. Raw transcripts (tool output, file contents, pasted secrets) never
// reach the model, the ledger or git. Roots resolve from the engine process's
// own home (or CLAUDE_CONFIG_DIR / CODEX_HOME), never a hardcoded path, so the
// same skill works for any operator; the omp child's isolated $HOME has no
// history in it.
package agenthistory

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Capability is the catalog capability a skill declares to receive the digest.
const Capability = "local_history_read"

// DigestRel is the workspace-relative path the runner writes the digest to.
// .aeon/ is gitignored and skipped by the write-scope snapshot, and the path
// is fixed (no run id) so the skill can name it and the prompt stays cacheable.
const DigestRel = ".aeon/history/agent-history.json"

// EnvFile is the env var that carries the digest's absolute path to the run.
const EnvFile = "AEON_HISTORY_FILE"

// Defaults for Options.
const (
	DefaultDays        = 60
	DefaultMinSessions = 2
	DefaultTop         = 25
	DefaultPrompts     = 150
	maxDays            = 365
)

// Options bounds one scan.
type Options struct {
	// Days is the window, by transcript mtime and session timestamp.
	Days int
	// Project keeps only sessions whose working directory contains it.
	Project string
	// IncludeHeadless keeps `claude -p` and `codex exec` sessions, which are
	// usually already-automated runs (Aeon Next, Aeon, benches), not operator work.
	IncludeHeadless bool
	MinSessions     int
	Top             int
	Prompts         int
	Now             time.Time
	// Home is the operator's home directory; empty uses os.UserHomeDir.
	Home string
	// Getenv reads CLAUDE_CONFIG_DIR and CODEX_HOME; nil uses os.Getenv.
	Getenv func(string) string
	// Redact masks exact secret values the engine knows about. Pattern-based
	// scrubbing always runs after it.
	Redact func(string) string
}

// Digest is what the skill reads.
type Digest struct {
	Version     int       `json:"version"`
	GeneratedAt time.Time `json:"generated_at"`
	WindowDays  int       `json:"window_days"`
	Project     string    `json:"project,omitempty"`
	Headless    bool      `json:"includes_headless"`
	Sources     []Source  `json:"sources"`
	Sessions    int       `json:"sessions"`
	ActiveDays  int       `json:"active_days"`
	// Themes are session titles grouped by their normalised words, ranked by
	// distinct sessions then distinct days: the strongest "I keep doing this".
	Themes []Theme `json:"themes"`
	// Commands are shell commands normalised to `binary subcommand`, universal
	// git plumbing dropped.
	Commands []Count   `json:"commands"`
	MCPTools []Count   `json:"mcp_tools"`
	Slash    []Count   `json:"slash_commands"`
	Projects []Project `json:"projects"`
	// Prompts is each session's opening request, newest first.
	Prompts []Prompt `json:"prompts"`
}

// Source reports one transcript store.
type Source struct {
	Name            string `json:"name"`
	Root            string `json:"root"`
	Found           bool   `json:"found"`
	Files           int    `json:"files"`
	Sessions        int    `json:"sessions"`
	SkippedHeadless int    `json:"skipped_headless,omitempty"`
	Unreadable      int    `json:"unreadable,omitempty"`
}

// Count is a recurring pattern.
type Count struct {
	Key      string `json:"key"`
	Runs     int    `json:"runs"`
	Sessions int    `json:"sessions"`
	Days     int    `json:"days"`
	Projects int    `json:"projects"`
}

// Theme is a group of near-identical session titles.
type Theme struct {
	Title    string   `json:"title"`
	Sessions int      `json:"sessions"`
	Days     int      `json:"days"`
	LastSeen string   `json:"last_seen"`
	Projects []string `json:"projects"`
}

// Project is where sessions ran, by directory name only.
type Project struct {
	Name     string `json:"name"`
	Sessions int    `json:"sessions"`
	LastSeen string `json:"last_seen"`
}

// Prompt is one session's opening request.
type Prompt struct {
	Date    string `json:"date"`
	Source  string `json:"source"`
	Project string `json:"project"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text"`
	Turns   int    `json:"turns"`
}

// session is one parsed transcript, before aggregation.
type session struct {
	id       string
	source   string
	cwd      string
	title    string
	first    string
	last     string
	prompts  []string
	cmds     []string
	mcp      []string
	slash    []string
	headless bool
	subagent bool
}

func (s *session) seen(ts string) {
	if ts == "" {
		return
	}
	if s.first == "" || ts < s.first {
		s.first = ts
	}
	if ts > s.last {
		s.last = ts
	}
}

type store struct {
	name    string
	display string
	dir     string
	// maxDepth is how many directory levels below dir sessions live. Claude
	// keeps top-level sessions one level down (projects/<cwd>/<id>.jsonl);
	// deeper files are subagent sidechains and must not count.
	maxDepth int
	parse    func(path string, titles map[string]string) (*session, error)
	titles   func() map[string]string
}

func (o Options) withDefaults() Options {
	if o.Days <= 0 {
		o.Days = DefaultDays
	}
	if o.Days > maxDays {
		o.Days = maxDays
	}
	if o.MinSessions <= 0 {
		o.MinSessions = DefaultMinSessions
	}
	if o.Top <= 0 {
		o.Top = DefaultTop
	}
	if o.Prompts <= 0 {
		o.Prompts = DefaultPrompts
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Home == "" {
		o.Home, _ = os.UserHomeDir()
	}
	if o.Redact == nil {
		o.Redact = func(s string) string { return s }
	}
	return o
}

func (o Options) stores() []store {
	claudeBase := strings.TrimSpace(o.Getenv("CLAUDE_CONFIG_DIR"))
	claudeShown := "$CLAUDE_CONFIG_DIR/projects"
	if claudeBase == "" {
		claudeBase = filepath.Join(o.Home, ".claude")
		claudeShown = "~/.claude/projects"
	}
	codexBase := strings.TrimSpace(o.Getenv("CODEX_HOME"))
	codexShown := "$CODEX_HOME/sessions"
	if codexBase == "" {
		codexBase = filepath.Join(o.Home, ".codex")
		codexShown = "~/.codex/sessions"
	}
	return []store{
		{
			name: "claude-code", display: claudeShown,
			dir: filepath.Join(claudeBase, "projects"), maxDepth: 1,
			parse: parseClaude,
		},
		{
			name: "codex", display: codexShown,
			dir: filepath.Join(codexBase, "sessions"), maxDepth: 8,
			parse:  parseCodex,
			titles: func() map[string]string { return codexTitles(filepath.Join(codexBase, "session_index.jsonl")) },
		},
	}
}

// Scan reads every store, keeps sessions inside the window, and aggregates
// them. A missing store is reported, not an error: most machines have one of
// the two, and a CI runner has neither.
func Scan(opts Options) *Digest {
	o := opts.withDefaults()
	cutoff := o.Now.Add(-time.Duration(o.Days) * 24 * time.Hour)
	d := &Digest{
		Version:     1,
		GeneratedAt: o.Now.UTC().Truncate(time.Second),
		WindowDays:  o.Days,
		Project:     o.Project,
		Headless:    o.IncludeHeadless,
	}
	var sessions []*session
	for _, st := range o.stores() {
		src := Source{Name: st.name, Root: st.display}
		if fi, err := os.Stat(st.dir); err == nil && fi.IsDir() {
			src.Found = true
			var titles map[string]string
			if st.titles != nil {
				titles = st.titles()
			}
			for _, path := range listFiles(st.dir, st.maxDepth, cutoff) {
				src.Files++
				s, err := st.parse(path, titles)
				if err != nil || s == nil {
					src.Unreadable++
					continue
				}
				if s.subagent {
					continue
				}
				if s.last != "" && s.last < cutoff.UTC().Format(time.RFC3339) {
					continue
				}
				if s.headless && !o.IncludeHeadless {
					src.SkippedHeadless++
					continue
				}
				if o.Project != "" && !strings.Contains(strings.ToLower(s.cwd), strings.ToLower(o.Project)) {
					continue
				}
				if len(s.prompts) == 0 && len(s.cmds) == 0 && s.title == "" {
					continue
				}
				s.source = st.name
				src.Sessions++
				sessions = append(sessions, s)
			}
		}
		d.Sources = append(d.Sources, src)
	}
	aggregate(d, sessions, o)
	return d
}

// listFiles returns the .jsonl files at most maxDepth levels below root whose
// mtime is inside the window. Symlinks are not followed.
func listFiles(root string, maxDepth int, cutoff time.Time) []string {
	var out []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if depth < maxDepth {
					walk(p, depth+1)
				}
				continue
			}
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			fi, err := e.Info()
			if err != nil || fi.ModTime().Before(cutoff) {
				continue
			}
			out = append(out, p)
		}
	}
	walk(root, 0)
	sort.Strings(out)
	return out
}

type acc struct {
	runs     int
	sessions map[string]bool
	days     map[string]bool
	projects map[string]bool
	last     string
	sample   string
}

func newAcc() *acc {
	return &acc{sessions: map[string]bool{}, days: map[string]bool{}, projects: map[string]bool{}}
}

func (a *acc) add(sid, day, proj, ts string) {
	a.runs++
	a.sessions[sid] = true
	if day != "" {
		a.days[day] = true
	}
	if proj != "" {
		a.projects[proj] = true
	}
	if ts > a.last {
		a.last = ts
	}
}

func (a *acc) rank() int { return len(a.sessions)*1000 + len(a.days)*10 + a.runs }

func ranked(m map[string]*acc, min int) []string {
	var keys []string
	for k, a := range m {
		if len(a.sessions) >= min {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := m[keys[i]].rank(), m[keys[j]].rank()
		if ri != rj {
			return ri > rj
		}
		return keys[i] < keys[j]
	})
	return keys
}

func counts(m map[string]*acc, min, top int) []Count {
	out := []Count{}
	for _, k := range ranked(m, min) {
		if len(out) == top {
			break
		}
		a := m[k]
		out = append(out, Count{Key: k, Runs: a.runs, Sessions: len(a.sessions), Days: len(a.days), Projects: len(a.projects)})
	}
	return out
}

func aggregate(d *Digest, sessions []*session, o Options) {
	cmds, mcp, slash := map[string]*acc{}, map[string]*acc{}, map[string]*acc{}
	themes, projects := map[string]*acc{}, map[string]*acc{}
	days := map[string]bool{}
	bump := func(m map[string]*acc, key, sid, day, proj, ts string) {
		a := m[key]
		if a == nil {
			a = newAcc()
			m[key] = a
		}
		a.add(sid, day, proj, ts)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].last > sessions[j].last })
	for _, s := range sessions {
		sid := s.source + ":" + s.id
		day := dayOf(s.last)
		if day == "" {
			day = dayOf(s.first)
		}
		if day != "" {
			days[day] = true
		}
		proj := projectName(s.cwd, o.Home)
		title := clean(o, s.title, maxTitle)
		for _, c := range s.cmds {
			if !plumbing[c] {
				bump(cmds, clean(o, c, maxTitle), sid, day, proj, s.last)
			}
		}
		for _, t := range s.mcp {
			bump(mcp, t, sid, day, proj, s.last)
		}
		for _, t := range s.slash {
			bump(slash, clean(o, t, maxTitle), sid, day, proj, s.last)
		}
		bump(projects, proj, sid, day, proj, s.last)
		if key := themeKey(title); key != "" {
			bump(themes, key, sid, day, proj, s.last)
			if a := themes[key]; a.sample == "" {
				a.sample = title // sessions are newest first: the freshest wording
			}
		}
		if len(d.Prompts) < o.Prompts {
			text := clean(o, openingPrompt(s.prompts), maxPrompt)
			if text != "" || title != "" {
				d.Prompts = append(d.Prompts, Prompt{
					Date: day, Source: s.source, Project: proj, Title: title, Text: text, Turns: len(s.prompts),
				})
			}
		}
	}
	d.Sessions = len(sessions)
	d.ActiveDays = len(days)
	d.Commands = counts(cmds, o.MinSessions, o.Top)
	d.MCPTools = counts(mcp, 1, o.Top)
	d.Slash = counts(slash, 1, o.Top)
	d.Themes = []Theme{}
	for _, k := range ranked(themes, o.MinSessions) {
		if len(d.Themes) == o.Top {
			break
		}
		a := themes[k]
		var projs []string
		for p := range a.projects {
			projs = append(projs, p)
		}
		sort.Strings(projs)
		d.Themes = append(d.Themes, Theme{Title: a.sample, Sessions: len(a.sessions), Days: len(a.days), LastSeen: dayOf(a.last), Projects: projs})
	}
	d.Projects = []Project{}
	for _, k := range ranked(projects, 1) {
		if len(d.Projects) == o.Top {
			break
		}
		a := projects[k]
		d.Projects = append(d.Projects, Project{Name: k, Sessions: len(a.sessions), LastSeen: dayOf(a.last)})
	}
	if d.Prompts == nil {
		d.Prompts = []Prompt{}
	}
}

// openingPrompt is the first prompt that states a request. A session resumed
// with a bare "go" or "1. yes" keeps its real ask a few turns in.
func openingPrompt(prompts []string) string {
	for _, p := range prompts {
		if len(strings.Fields(p)) >= 4 {
			return p
		}
	}
	if len(prompts) > 0 {
		return prompts[0]
	}
	return ""
}

func dayOf(ts string) string {
	if len(ts) < 10 {
		return ""
	}
	return ts[:10]
}

// projectName is the working directory's last element: enough to tell repos
// apart, without the operator's username or directory layout.
func projectName(cwd, home string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "unknown"
	}
	if home != "" && filepath.Clean(cwd) == filepath.Clean(home) {
		return "~"
	}
	return filepath.Base(filepath.Clean(cwd))
}
