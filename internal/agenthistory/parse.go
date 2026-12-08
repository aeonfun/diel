package agenthistory

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxLine caps one transcript line. Longer lines are tool results or pasted
// images (base64), never a prompt worth keeping, so they are skipped whole.
const maxLine = 4 << 20

// eachLine calls fn for every line of r up to maxLine bytes, skipping longer
// ones without buffering them.
func eachLine(r io.Reader, fn func([]byte)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	skipping := false
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !skipping {
			buf = append(buf, chunk...)
			if len(buf) > maxLine {
				skipping, buf = true, buf[:0]
			}
		}
		if isPrefix {
			continue
		}
		if !skipping && len(buf) > 0 {
			fn(buf)
		}
		skipping, buf = false, buf[:0]
	}
}

func readSession(path string, fn func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return eachLine(f, fn)
}

// Claude Code: ~/.claude/projects/<encoded-cwd>/<session>.jsonl, one record per
// line. Operator turns are type "user" with string content (array content is a
// tool result); "ai-title" carries the session title; headless `claude -p`
// sessions have an "sdk-*" entrypoint.
type claudeLine struct {
	Type        string `json:"type"`
	SessionID   string `json:"sessionId"`
	Cwd         string `json:"cwd"`
	Timestamp   string `json:"timestamp"`
	AITitle     string `json:"aiTitle"`
	Summary     string `json:"summary"`
	Entrypoint  string `json:"entrypoint"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeBlock struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input struct {
		Command string `json:"command"`
		Skill   string `json:"skill"`
	} `json:"input"`
}

func parseClaude(path string, _ map[string]string) (*session, error) {
	s := &session{id: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	summary := ""
	err := readSession(path, func(line []byte) {
		var l claudeLine
		if json.Unmarshal(line, &l) != nil {
			return
		}
		if l.Cwd != "" {
			s.cwd = l.Cwd
		}
		if l.SessionID != "" {
			s.id = l.SessionID
		}
		s.seen(l.Timestamp)
		switch l.Type {
		case "ai-title":
			if l.AITitle != "" {
				s.title = l.AITitle // the last one is the freshest
			}
		case "summary":
			if l.Summary != "" {
				summary = l.Summary
			}
		case "user":
			if l.IsSidechain {
				s.subagent = true
			}
			if strings.HasPrefix(l.Entrypoint, "sdk") {
				s.headless = true
			}
			if l.IsMeta {
				return
			}
			var text string
			if json.Unmarshal(l.Message.Content, &text) != nil {
				var blocks []claudeBlock
				if json.Unmarshal(l.Message.Content, &blocks) != nil {
					return
				}
				var parts []string
				for _, b := range blocks {
					if b.Type == "tool_result" {
						return
					}
					if b.Type == "text" {
						parts = append(parts, b.Text)
					}
				}
				text = strings.Join(parts, "\n")
			}
			if name := slashName(text); name != "" {
				if workSlash(name) {
					s.slash = append(s.slash, name)
				}
				return
			}
			if p := operatorPrompt(text); p != "" {
				s.prompts = append(s.prompts, p)
			}
		case "assistant":
			var blocks []claudeBlock
			if json.Unmarshal(l.Message.Content, &blocks) != nil {
				return
			}
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				switch {
				case b.Name == "Bash":
					s.cmds = append(s.cmds, normCmd(b.Input.Command)...)
				case b.Name == "Skill" && b.Input.Skill != "":
					s.slash = append(s.slash, b.Input.Skill)
				case strings.HasPrefix(b.Name, "mcp__"):
					s.mcp = append(s.mcp, strings.TrimPrefix(b.Name, "mcp__"))
				}
			}
		}
	})
	if s.title == "" {
		s.title = summary
	}
	return s, err
}

// Codex: ~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl. Each line is
// {timestamp, type, payload}. session_meta carries cwd and source (a subagent
// source is an object; "exec" is a headless `codex exec`); event_msg
// user_message is what the operator typed; shell work arrives as a function
// call (shell / exec_command) or a code-mode custom_tool_call "exec" whose
// input calls tools.exec_command({cmd: "..."}). Titles live in
// ~/.codex/session_index.jsonl.
type codexLine struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Cwd        string          `json:"cwd"`
	Source     json.RawMessage `json:"source"`
	Originator string          `json:"originator"`
	Message    string          `json:"message"`
	Name       string          `json:"name"`
	Arguments  string          `json:"arguments"`
	Input      string          `json:"input"`
	Action     struct {
		Command []string `json:"command"`
	} `json:"action"`
}

var codeModeCmd = regexp.MustCompile(`exec_command\(\s*\{\s*cmd\s*:\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`[^`]*`" + `)`)

func parseCodex(path string, titles map[string]string) (*session, error) {
	s := &session{id: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	err := readSession(path, func(line []byte) {
		var l codexLine
		if json.Unmarshal(line, &l) != nil {
			return
		}
		s.seen(l.Timestamp)
		var p codexPayload
		if len(l.Payload) == 0 || json.Unmarshal(l.Payload, &p) != nil {
			return
		}
		switch l.Type {
		case "session_meta":
			if p.ID != "" {
				s.id = p.ID
			}
			if p.Cwd != "" {
				s.cwd = p.Cwd
			}
			var src string
			if len(p.Source) > 0 && json.Unmarshal(p.Source, &src) != nil {
				s.subagent = true // {"subagent": {...}}
			}
			if src == "exec" || p.Originator == "codex_exec" {
				s.headless = true
			}
		case "turn_context":
			if p.Cwd != "" && s.cwd == "" {
				s.cwd = p.Cwd
			}
		case "event_msg":
			if p.Type != "user_message" {
				return
			}
			if name := slashName(p.Message); name != "" {
				if workSlash(name) {
					s.slash = append(s.slash, name)
				}
				return
			}
			if t := operatorPrompt(p.Message); t != "" {
				s.prompts = append(s.prompts, t)
			}
		case "response_item":
			switch p.Type {
			case "function_call":
				if strings.Contains(p.Name, "__") {
					s.mcp = append(s.mcp, p.Name)
					return
				}
				if p.Name == "shell" || p.Name == "exec_command" || p.Name == "shell_command" {
					s.cmds = append(s.cmds, normCmd(codexArgsCommand(p.Arguments))...)
				}
			case "local_shell_call":
				if n := len(p.Action.Command); n > 0 {
					s.cmds = append(s.cmds, normCmd(p.Action.Command[n-1])...)
				}
			case "custom_tool_call":
				for _, m := range codeModeCmd.FindAllStringSubmatch(p.Input, -1) {
					s.cmds = append(s.cmds, normCmd(unquoteJS(m[1]))...)
				}
			}
		}
	})
	if t := titles[s.id]; t != "" {
		s.title = t
	}
	return s, err
}

func codexArgsCommand(args string) string {
	var a struct {
		Command json.RawMessage `json:"command"`
		Cmd     string          `json:"cmd"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return ""
	}
	if a.Cmd != "" {
		return a.Cmd
	}
	var list []string
	if json.Unmarshal(a.Command, &list) == nil && len(list) > 0 {
		return list[len(list)-1] // ["bash", "-lc", "<script>"]
	}
	var one string
	_ = json.Unmarshal(a.Command, &one)
	return one
}

func unquoteJS(q string) string {
	if len(q) < 2 {
		return ""
	}
	if q[0] == '"' {
		var s string
		if json.Unmarshal([]byte(q), &s) == nil {
			return s
		}
	}
	return q[1 : len(q)-1]
}

// codexTitles maps session id to its thread name.
func codexTitles(path string) map[string]string {
	out := map[string]string{}
	_ = readSession(path, func(line []byte) {
		var e struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &e) == nil && e.ID != "" && e.Name != "" {
			out[e.ID] = e.Name
		}
	})
	return out
}

// ParseVar reads scan options out of an operator var: `days=N`, `project=X`
// and `headless=true` tokens. Everything else is left for the skill as focus
// text.
func ParseVar(v string, o Options) Options {
	for _, tok := range strings.Fields(v) {
		k, val, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "days":
			n := 0
			for _, c := range val {
				if c < '0' || c > '9' {
					n = 0
					break
				}
				n = n*10 + int(c-'0')
				if n > maxDays {
					n = maxDays
				}
			}
			if n > 0 {
				o.Days = n
			}
		case "project":
			o.Project = val
		case "headless":
			o.IncludeHeadless = val == "true" || val == "1" || val == "yes"
		}
	}
	return o
}
