// Package gate runs a self-evolution proposal through the SAME check a human PR
// runs, as a subprocess, and fingerprints that check so a proposal cannot loosen
// the gate and still ride a stale approval (spec: Direction, Phase B).
//
// The point is integrity, not convenience. A reimplemented, in-process
// approximation of the CI gate would drift from the real one over time and let a
// bad change through; running the operator's actual gate command as a subprocess
// cannot drift. And because a proposal may edit the gate itself, Hash fingerprints
// the gate definition (command plus the files that define it): if a proposal
// changes that fingerprint it is flagged, so a loosened gate can never be merged
// on the authority of an approval granted against the old one.
package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/procgroup"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// Spec is the human-PR gate: a shell command to run and the files whose content
// defines it. Both are optional; an empty Command means no gate is configured
// and Run reports Skipped so the caller can fall back to structural checks only.
//
// The gate runs against files the model just wrote (a test, a Makefile, a
// script the command collects), so it runs as untrusted code: Env replaces
// the engine's environment (nil keeps it, for callers that own the command
// and its inputs) and SandboxProfile, when set, is a sandbox-exec profile it
// runs under.
type Spec struct {
	Command        string
	Files          []string
	Env            []string
	SandboxProfile string
}

// Result is the outcome of running the gate subprocess.
type Result struct {
	Skipped bool   // no gate configured
	Passed  bool   // exited zero
	Output  string // tail of combined stdout+stderr, for the proposal record
	Err     string // non-empty when the process could not run at all
}

// Run executes the gate command as a subprocess in workspace and reports whether
// it passed. It never reimplements the check: the command is exactly what a human
// PR would trigger. A missing command is reported as Skipped, not a pass.
func Run(ctx context.Context, workspace string, spec Spec, timeout time.Duration) Result {
	cmd := strings.TrimSpace(spec.Command)
	if cmd == "" {
		return Result{Skipped: true}
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name, argv := "sh", []string{"-c", cmd}
	if spec.SandboxProfile != "" {
		name, argv = sandbox.Command(spec.SandboxProfile, "/bin/sh", argv)
	}
	c := exec.CommandContext(ctx, name, argv...)
	c.Dir = workspace
	if spec.Env != nil {
		c.Env = spec.Env
	}
	procgroup.Bound(c)
	out, err := procgroup.CombinedOutput(c)
	res := Result{Output: tail(string(out), 4000)}
	if ctx.Err() == context.DeadlineExceeded {
		res.Err = "gate timed out after " + timeout.String()
		return res
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			res.Passed = false
			return res
		}
		res.Err = err.Error()
		return res
	}
	res.Passed = true
	return res
}

// Hash fingerprints the gate definition: the command plus the content of each
// gate file, resolved against workspace. A missing file contributes an empty
// digest rather than an error, so a gate file a proposal has not yet created and
// one it deleted both change the hash. The result is stable across runs (files
// are sorted) and prefixed "sha256:".
func Hash(workspace string, spec Spec) string {
	h := sha256.New()
	fmt.Fprintf(h, "cmd\x00%s\n", strings.TrimSpace(spec.Command))
	files := append([]string(nil), spec.Files...)
	sort.Strings(files)
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		digest := ""
		if b, err := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(f))); err == nil {
			sum := sha256.Sum256(b)
			digest = hex.EncodeToString(sum[:])
		}
		fmt.Fprintf(h, "file\x00%s\x00%s\n", f, digest)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Modifies reports whether any proposed path is part of the gate definition (a
// gate file). Such a proposal edits the very check that guards it, so it must be
// re-approved against its new hash and can never ride a prior approval.
func Modifies(spec Spec, paths []string) bool {
	set := map[string]bool{}
	for _, f := range spec.Files {
		set[strings.TrimSpace(filepath.ToSlash(f))] = true
	}
	for _, p := range paths {
		if set[strings.TrimSpace(filepath.ToSlash(p))] {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
