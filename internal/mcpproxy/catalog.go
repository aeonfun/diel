package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aeonfun/aeon-next/internal/capability"
)

// omp's headless -p mode snapshots the MCP tool list about 250ms after it
// spawns a server (can1357/oh-my-pi#12188). A browser backend almost never
// starts that fast (a Python interpreter, an npm bin, a Chromium launch), so it
// is silently dropped from the run, and a strict --tools list naming its tools is
// rejected before the model runs (issue #189). The runner closes that gap by
// probing each wrapped backend BEFORE omp starts: Probe runs the MCP handshake
// and tools/list, and the resulting Catalog is handed to the interceptor, which
// answers omp's own initialize and tools/list from it instantly while it warms
// the real backend in the background. omp then discovers the tools inside its
// window and a strict per-tool --tools allowlist works again.

// Catalog is a backend MCP server's handshake result and tool list, captured by
// Probe before the run.
type Catalog struct {
	Init  json.RawMessage   `json:"initialize"`
	Tools []json.RawMessage `json:"tools"`
}

// ToolNames returns the backend's raw tool names in listing order.
func (c *Catalog) ToolNames() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, t := range c.Tools {
		var v struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(t, &v) == nil && v.Name != "" {
			out = append(out, v.Name)
		}
	}
	return out
}

// MountName is the name omp gives a server's tool (see capability.MountName).
func MountName(server, tool string) string {
	return capability.MountName(server, tool)
}

// WriteCatalog stores a catalog for the interceptor to load.
func WriteCatalog(path string, c *Catalog) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// ReadCatalog loads a catalog written by WriteCatalog.
func ReadCatalog(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Catalog
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse catalog %s: %w", path, err)
	}
	if len(c.Init) == 0 {
		return nil, fmt.Errorf("catalog %s has no initialize result", path)
	}
	return &c, nil
}

// Probe starts the backend MCP server with env, runs the initialize handshake
// and a paginated tools/list, then stops it. timeout bounds the whole exchange,
// so a backend that hangs on startup (an npx install prompt, a missing browser)
// fails the probe instead of the run hanging.
//
// The probe runs in the runner, outside any sandbox, so nothing a run can write
// may decide what it executes: the command is resolved by ResolveCommand, never
// from the workspace (dir), and it starts in an empty temp dir rather than the
// workspace, so a launcher such as npx does not pick up a planted
// node_modules/.bin there.
func Probe(ctx context.Context, dir, command string, args, env []string, timeout time.Duration) (*Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin, err := ResolveCommand(command, dir, env)
	if err != nil {
		return nil, err
	}
	cwd, err := os.MkdirTemp("", "aeon-probe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Dir = cwd
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %q: %w", command, err)
	}
	var waitOnce sync.Once
	waitDone := make(chan struct{})
	wait := func(kill bool) {
		if kill {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitOnce.Do(func() {
			go func() {
				_ = cmd.Wait()
				close(waitDone)
			}()
		})
		select {
		case <-waitDone:
		case <-ctx.Done():
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-waitDone
		}
	}
	defer func() {
		_ = in.Close()
		wait(true)
	}()

	type reply struct {
		result json.RawMessage
		err    error
	}
	r := bufio.NewReader(out)
	call := func(id, method, params string) (json.RawMessage, error) {
		msg := `{"jsonrpc":"2.0","id":"` + id + `","method":"` + method + `","params":` + params + "}\n"
		if _, err := io.WriteString(in, msg); err != nil {
			return nil, err
		}
		ch := make(chan reply, 1)
		go func() {
			for {
				line, err := r.ReadBytes('\n')
				if len(line) > 0 {
					var m struct {
						ID     json.RawMessage `json:"id"`
						Result json.RawMessage `json:"result"`
						Error  json.RawMessage `json:"error"`
					}
					if json.Unmarshal(bytes.TrimSpace(line), &m) == nil && string(m.ID) == `"`+id+`"` {
						if len(m.Error) > 0 {
							ch <- reply{err: fmt.Errorf("%s: %s", method, m.Error)}
						} else {
							ch <- reply{result: m.Result}
						}
						return
					}
				}
				if err != nil {
					ch <- reply{err: fmt.Errorf("%s: backend closed its output (%w)", method, err)}
					return
				}
			}
		}()
		select {
		case rep := <-ch:
			return rep.result, rep.err
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: no answer within %s", method, timeout)
		}
	}

	init, err := call("probe-init", "initialize",
		`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"aeon-probe","version":"1"}}`)
	if err != nil {
		// A closed stdout normally means the backend has exited. Wait for that
		// exit so os/exec finishes copying its stderr before reporting the
		// failure. If it only closed stdout and stayed alive, the probe timeout
		// still kills the process group and bounds the wait.
		wait(!errors.Is(err, io.EOF))
		return nil, withStderr(err, stderr.String())
	}
	if _, err := io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		return nil, err
	}
	c := &Catalog{Init: init}
	cursor := ""
	for page := 0; page < 50; page++ {
		params := `{}`
		if cursor != "" {
			b, _ := json.Marshal(map[string]string{"cursor": cursor})
			params = string(b)
		}
		res, err := call(fmt.Sprintf("probe-tools-%d", page), "tools/list", params)
		if err != nil {
			wait(!errors.Is(err, io.EOF))
			return nil, withStderr(err, stderr.String())
		}
		var lst struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &lst); err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		c.Tools = append(c.Tools, lst.Tools...)
		if lst.NextCursor == "" {
			return c, nil
		}
		cursor = lst.NextCursor
	}
	return nil, errors.New("tools/list: more than 50 pages")
}

// ResolveCommand resolves a tool server's command to the absolute binary the
// probe and omp both start. A bare name is looked up on the PATH in env (the
// one omp spawns the server with), then on this process's PATH, skipping every
// relative entry and every entry inside workspace: those are places a run can
// write (the staged .aeon/toolchain/bin among them), and the probe that
// runs the result is not sandboxed. A path is taken only when absolute and
// outside workspace.
func ResolveCommand(command, workspace string, env []string) (string, error) {
	if command == "" {
		return "", errors.New("tool server has no command")
	}
	if strings.ContainsRune(command, filepath.Separator) {
		if !filepath.IsAbs(command) {
			return "", fmt.Errorf("tool server command %q is relative, so it would run from the workspace a skill can write; give an absolute path outside the workspace or a name on PATH", command)
		}
		if insideDir(command, workspace) {
			return "", fmt.Errorf("tool server command %q is inside the workspace a skill can write; install it outside the workspace", command)
		}
		return filepath.Clean(command), nil
	}
	var paths []string
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, "PATH="); found {
			paths = []string{v} // the last one wins, as it does for exec
		}
	}
	paths = append(paths, os.Getenv("PATH"))
	for _, path := range paths {
		for _, d := range filepath.SplitList(path) {
			if d == "" || !filepath.IsAbs(d) || insideDir(d, workspace) {
				continue
			}
			p := filepath.Join(d, command)
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 && !insideDir(p, workspace) {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("tool server command %q is not on PATH outside the workspace", command)
}

// insideDir reports whether p is dir or under it, spelled or with symlinks
// resolved on either side.
func insideDir(p, dir string) bool {
	if dir == "" {
		return false
	}
	ps, ds := []string{filepath.Clean(p)}, []string{filepath.Clean(dir)}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		ps = append(ps, r)
	}
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		ds = append(ds, r)
	}
	for _, a := range ps {
		for _, d := range ds {
			if rel, err := filepath.Rel(d, a); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

// lockedBuffer collects the backend's stderr. exec writes it from a goroutine of
// its own while Probe reads it on an error path, before the process has been
// waited for, so the two are serialized.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func withStderr(err error, stderr string) error {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return err
	}
	if len(s) > 400 {
		s = s[len(s)-400:]
	}
	return fmt.Errorf("%w (backend stderr: %s)", err, s)
}
