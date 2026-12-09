package omp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// foreignProjectCode are the workspace paths outside .omp/ that omp loads
// from the run's cwd as code or as a replacement system prompt (checked
// against omp v18.6.3 and v18.8.3 discovery). A custom tool under a tools dir
// is imported and run inside omp's own process, and a SYSTEM.md replaces
// omp's base prompt, so either one in the workspace runs or speaks in every
// skill with that skill's credentials. The run overlay disables the providers
// that read them (disabledProviders), but omp reads its project settings
// before that switch is bound, so a run also refuses to start while one
// exists. .omp/ itself is engine-owned and cleared around every run instead.
var foreignProjectCode = []string{
	".claude/tools",
	".codex/tools",
	".claude/SYSTEM.md",
	".claude/SYSTEM_TEMPLATE.md",
	".codex/SYSTEM.md",
	".codex/SYSTEM_TEMPLATE.md",
	".gemini/system.md",
	".gemini/SYSTEM_TEMPLATE.md",
	".agent/SYSTEM.md",
	".agent/SYSTEM_TEMPLATE.md",
	".agents/SYSTEM.md",
	".agents/SYSTEM_TEMPLATE.md",
}

// ForeignProjectCode returns the foreignProjectCode paths present in
// workspace, slash-separated. Present means anything at the path, a symlink
// included, since omp follows one.
func ForeignProjectCode(workspace string) []string {
	var out []string
	for _, rel := range foreignProjectCode {
		if _, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel))); err == nil {
			out = append(out, rel)
		}
	}
	return out
}

// unpackTimeout bounds `omp agents unpack`, which only renders the agents
// compiled into the binary.
const unpackTimeout = time.Minute

// UnpackAgents writes the task agents bundled in the omp binary req would run
// into dir, one <name>.md each, as omp itself serializes them. Asking the
// binary keeps the set and the prompts in step with whichever omp version is
// pinned. It runs with the run's environment and isolated $HOME but in dir,
// so no workspace config is read.
func UnpackAgents(ctx context.Context, req Request, dir string) error {
	path, err := resolveBinary(req.Binary)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, unpackTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "agents", "unpack", "--dir", dir, "--force", "--json")
	cmd.Dir = dir
	var cleanupEnv func()
	cmd.Env, cleanupEnv, err = ChildEnvWithCleanup(req)
	if err != nil {
		return err
	}
	defer cleanupEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("omp agents unpack: %w: %s", err, msg)
	}
	return nil
}
