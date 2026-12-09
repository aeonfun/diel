package omp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// StreamEvent is one incremental signal from a running omp turn, surfaced to the
// caller as it arrives so a UI can render live. Kind is "text" (assistant output,
// possibly a delta), "tool" (a tool the agent invoked), or "error".
type StreamEvent struct {
	Kind string
	Text string
}

// StreamRequest configures an interactive, session-backed omp turn. Unlike the
// one-shot Request, sessions are persisted (SessionDir) so a chat can continue
// across turns with -c, and stdout is consumed as a live stream rather than
// buffered whole.
type StreamRequest struct {
	Binary       string
	Workspace    string
	Model        string
	Thinking     string // --thinking when set, as Request.Thinking
	Profile      string
	AppendSys    string
	ConfigPath   string
	Tools        []string
	NoPTY        bool
	ApprovalMode string // omp --approval-mode: always-ask | write | yolo
	SessionDir   string
	Continue     bool // pass -c to continue the previous session
	MaxTime      time.Duration
	EnvSpec      EnvSpec
	ExtraEnv     []string
	Prompt       string
}

// Streamer is the injection point so the chat controller can be unit-tested with
// a fake that never launches omp.
type Streamer interface {
	Stream(ctx context.Context, req StreamRequest, emit func(StreamEvent)) (Result, error)
}

// Stream launches omp for one interactive turn and forwards assistant text and
// tool activity through emit as the JSONL stream arrives, then parses the full
// stream at the end for the authoritative Result. It mirrors Exec.Run's process
// hygiene (isolated HOME, own process group, SIGKILL on cancel) but keeps the
// session (no --no-session) so the conversation can continue.
func (Exec) Stream(ctx context.Context, req StreamRequest, emit func(StreamEvent)) (Result, error) {
	if emit == nil {
		emit = func(StreamEvent) {}
	}
	// The chat transcript is saved to disk, so mask the credentials this turn
	// injects in everything surfaced from the stream, as Exec.Run does (#344).
	// omp can refresh an OAuth token mid-turn, and a turn that ends without a
	// final answer is saved from these streamed events, so the set is re-read
	// from the vault as the turn goes (at most every refreshEvery) rather than
	// fixed before it starts (#397).
	secrets, err := RedactionValuesStrict(os.Environ(), req.EnvSpec)
	if err != nil {
		return Result{}, err
	}
	inner := emit
	textRedactor := newStreamRedactor(secrets)
	var lastRefresh time.Time
	refresh := func() {
		if time.Since(lastRefresh) < refreshEvery {
			return
		}
		lastRefresh = time.Now()
		if more := unionValues(secrets, refreshRedactionValues(os.Environ(), req.EnvSpec)); len(more) != len(secrets) {
			secrets = more
			textRedactor.setValues(secrets)
		}
	}
	emit = func(ev StreamEvent) {
		refresh()
		if ev.Kind == "text" {
			ev.Text = textRedactor.Push(ev.Text)
			if ev.Text == "" {
				return
			}
		} else {
			ev.Text = RedactString(secrets, ev.Text)
		}
		inner(ev)
	}
	flushText := func() {
		if text := textRedactor.Flush(); text != "" {
			inner(StreamEvent{Kind: "text", Text: text})
		}
	}
	path, err := resolveBinary(req.Binary)
	if err != nil {
		return Result{}, err
	}

	args := []string{
		"-p",
		"--mode", "json",
		"--no-skills",
		"--no-title",
		"--no-extensions",
		"--no-lsp", // as Exec.Run: no language server per edited file
		"--no-rules",
	}
	if req.SessionDir != "" {
		args = append(args, "--session-dir", req.SessionDir)
	}
	if req.Continue {
		args = append(args, "-c")
	}
	if req.Profile != "" {
		args = append(args, "--profile", req.Profile)
	}
	if req.Workspace != "" {
		args = append(args, "--cwd", req.Workspace)
	}
	if ext := attributionExtension(); ext != "" { // as Exec.Run
		args = append(args, "--extension", ext)
	}
	if modelArg(req.Model) {
		args = append(args, "--model", req.Model)
	}
	if req.Thinking != "" {
		args = append(args, "--thinking", req.Thinking)
	}
	if len(req.Tools) > 0 {
		args = append(args, "--tools", strings.Join(req.Tools, ","))
	}
	if req.NoPTY {
		args = append(args, "--no-pty")
	}
	if req.ApprovalMode != "" {
		args = append(args, "--approval-mode", req.ApprovalMode)
	}
	if req.AppendSys != "" {
		args = append(args, "--append-system-prompt", req.AppendSys)
	}
	if req.ConfigPath != "" {
		args = append(args, "--config", req.ConfigPath)
	}
	if req.MaxTime > 0 {
		args = append(args, "--max-time", formatDuration(req.MaxTime))
	}
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = req.Workspace
	cmd.Env = BuildEnv(os.Environ(), req.EnvSpec)
	cmd.Env = append(cmd.Env, req.ExtraEnv...)
	home, scrubHome, err := isolatedHome(req.Profile, req.Workspace)
	if err != nil {
		return Result{}, err
	}
	defer scrubHome()
	if home != "" {
		cmd.Env = setEnv(cmd.Env, "HOME", home)
	}
	cmd.Env = withNativesDir(cmd.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("start omp: %w", err)
	}
	groups := newGroupTracker()
	groups.Start(cmd.Process.Pid)

	var raw bytes.Buffer
	st := &streamState{}
	readErr := readStream(stdout, func(line []byte) {
		raw.Write(line)
		raw.WriteByte('\n')
		emitFromLine(line, emit, st)
		groups.Poke()
	})
	flushText()
	waitErr := cmd.Wait()
	elapsed := time.Since(started)
	groups.Stop()
	reapProcessGroup(cmd, groups)
	// omp can refresh an OAuth token during the turn, so the vault now holds a
	// value the pre-turn list never saw. Recompute and union before anything is
	// kept, as the runner does after a run.
	secrets = unionValues(secrets, RedactionValues(os.Environ(), req.EnvSpec))
	sessionErr := redactSessionFiles(req.SessionDir, secrets)

	rawJSONL := RedactJSONL(secrets, raw.Bytes())
	res, perr := Parse(rawJSONL)
	res.RawJSONL = rawJSONL
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	if ver := version(path); ver != "" {
		res.OMPVersion = ver
	}
	if sessionErr != nil {
		return res, fmt.Errorf("redact omp chat session: %w", sessionErr)
	}
	if readErr != nil {
		return res, fmt.Errorf("read omp stream: %w", readErr)
	}
	if waitErr != nil {
		// The stream's own stop reason is the cause when it has one, as in
		// Exec.Run; stderr is kept beside it.
		var cause error
		if res.StopReason != "" {
			cause = errors.New(res.StopReason)
		}
		return res, runError(secrets, res, stderr.String(), waitErr, cause)
	}
	// As in Exec.Run: an exit 0 is a success only when the turn ended on a
	// final answer (#473).
	return res, finalAnswerError(secrets, res, perr, stderr.String(), req.MaxTime, elapsed)
}

// refreshEvery bounds how often a streaming turn re-reads the vault; the read
// is cached on the database's size and mtime, so most refreshes are a stat.
var refreshEvery = 500 * time.Millisecond

// unionValues merges two redaction sets, keeping order and dropping repeats.
func unionValues(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, set := range [][]string{a, b} {
		for _, v := range set {
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// readStream hands each line of omp's stdout to onLine (without its newline)
// until EOF. It has no line cap: one tool result or page frame can run to many
// MB, and a capped scanner stops at such a line, after which omp blocks on a
// full pipe until the deadline kills it. On a read error the rest of the pipe
// is drained so omp can still exit, and the error is returned.
func readStream(r io.Reader, onLine func([]byte)) error {
	rd := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSuffix(line, []byte("\n"))
			onLine(bytes.TrimSuffix(line, []byte("\r")))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			_, _ = io.Copy(io.Discard, r)
			return err
		}
	}
}

// redactSessionFiles masks the turn's credentials in everything omp saved under
// the session dir: the session *.jsonl files and the <session-stem>/ folders
// beside them, which hold subagent transcripts, tool output logs and notes.
// JSONL goes through RedactJSONL (deltas split across events); any other file
// is masked as text. Symlinks are refused, never followed.
func redactSessionFiles(dir string, secrets []string) error {
	if dir == "" || len(secrets) == 0 {
		return nil
	}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refuse symlinked session file %s", path)
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		return redactSessionFile(path, secrets)
	})
}

// redactSessionFile rewrites one session file in place (temp file + rename,
// same mode) when masking changes it.
func redactSessionFile(path string, secrets []string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse symlinked session file %s", path)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var redacted []byte
	if filepath.Ext(path) == ".jsonl" {
		redacted = RedactJSONL(secrets, raw)
	} else {
		redacted = []byte(RedactString(secrets, string(raw)))
	}
	if bytes.Equal(raw, redacted) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".session-redact-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(redacted); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// streamState is what emitFromLine has already surfaced during one turn.
type streamState struct {
	seen  string          // current assistant message text already emitted, for delta dedupe
	tools map[string]bool // tool calls already announced, by toolCallId
}

// emitFromLine decodes one JSONL event and forwards a live signal. In --mode
// json omp prints message_update as the bare delta (assistantMessageEvent), not
// the growing message, so text_delta is streamed as it arrives. The full
// message on message_end, turn_end and agent_end is authoritative: only the
// part the deltas did not already cover is emitted. Older builds that re-send
// the whole message on each update read as incremental the same way.
func emitFromLine(line []byte, emit func(StreamEvent), st *streamState) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	var ev map[string]any
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	typ, _ := ev["type"].(string)
	switch typ {
	case "message_start":
		// A new assistant message starts its own text, so a later message is
		// never compared against (and re-sent as a suffix of) an earlier one.
		if msg, ok := ev["message"].(map[string]any); ok && roleOf(msg) == "assistant" {
			st.seen = ""
		}
	case "message_update":
		if ame, ok := ev["assistantMessageEvent"].(map[string]any); ok {
			if t, _ := ame["type"].(string); t == "text_delta" {
				if d, _ := ame["delta"].(string); d != "" {
					emit(StreamEvent{Kind: "text", Text: d})
					st.seen += d
				}
			}
		}
		if msg, ok := ev["message"].(map[string]any); ok && roleOf(msg) == "assistant" {
			emitText(messageText(msg), emit, &st.seen)
		}
	case "message_end", "turn_end":
		if msg, ok := ev["message"].(map[string]any); ok && roleOf(msg) == "assistant" {
			emitText(messageText(msg), emit, &st.seen)
		}
	case "agent_end":
		if msgs, ok := ev["messages"].([]any); ok {
			for i := len(msgs) - 1; i >= 0; i-- {
				msg, _ := msgs[i].(map[string]any)
				if roleOf(msg) == "assistant" {
					emitText(messageText(msg), emit, &st.seen)
					break
				}
			}
		}
	case "tool_execution_start":
		id, _ := ev["toolCallId"].(string)
		if id != "" && st.tools[id] {
			return
		}
		if name := toolLabel(ev); name != "" {
			if id != "" {
				if st.tools == nil {
					st.tools = map[string]bool{}
				}
				st.tools[id] = true
			}
			emit(StreamEvent{Kind: "tool", Text: name})
		}
	case "error", "auto_retry_end":
		if m := errorEventText(ev); m != "" {
			emit(StreamEvent{Kind: "error", Text: m})
		}
	}
}

// emitText forwards only the portion of assistant text not already emitted, so a
// stream that re-sends the full message on each update reads as incremental.
// The final text is trimmed (messageText) while streamed deltas are not, so the
// comparison ignores the whitespace at either end of what was already sent.
func emitText(text string, emit func(StreamEvent), seen *string) {
	if text == "" {
		return
	}
	sent := strings.TrimSpace(*seen)
	if strings.HasPrefix(text, sent) {
		delta := text[len(sent):]
		if delta != "" {
			emit(StreamEvent{Kind: "text", Text: delta})
			*seen = text
		}
		return
	}
	emit(StreamEvent{Kind: "text", Text: text})
	*seen = text
}

// toolLabel names a tool_execution_start for the live view: the tool, plus the
// path, pattern or command it was given when there is one, on one line. It is
// not cut short: the label is masked after this, and a cut could leave a
// credential prefix the mask no longer matches.
func toolLabel(ev map[string]any) string {
	name, _ := ev["toolName"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	args, _ := ev["args"].(map[string]any)
	for _, k := range []string{"path", "pattern", "command"} {
		v, _ := args[k].(string)
		if v = strings.Join(strings.Fields(v), " "); v != "" {
			return name + " " + v
		}
	}
	return name
}
