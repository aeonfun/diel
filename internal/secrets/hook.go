package secrets

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/daemon"
)

// The pass store's post-commit hook carries this block. pass commits every
// insert, edit, generate, mv and rm when the store is a git repo, so the
// block sees each change and hands it to `aeon secrets pass-hook`, which
// pushes the entries of registered workspaces to their repos.
const (
	hookBegin = "# aeon:pass-hook begin"
	hookEnd   = "# aeon:pass-hook end"
)

func hookBlock(bin string) string {
	return hookBegin + `
# Sends the pass entries of Aeon Next workspaces (aeon secrets init) to their
# GitHub repos and daemon.env when pass changes them. Remove this block to stop.
if [ "${AEON_PASS_HOOK:-}" != off ]; then
	aeon_bin=` + shQuote(bin) + `
	[ -x "$aeon_bin" ] || aeon_bin=$(command -v aeon 2>/dev/null) || aeon_bin=
	if [ -n "$aeon_bin" ]; then
		"$aeon_bin" secrets pass-hook --store "$(pwd)" || true
	fi
fi
` + hookEnd
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// passGit runs git in the pass store with pass's hook off.
func passGit(store string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", store}, args...)...)
	cmd.Env = append(os.Environ(), HookEnv+"=off")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], firstLine(stderr.String(), err))
	}
	return strings.TrimSpace(out.String()), nil
}

// PassIsGit reports whether the store is a git repo of its own.
func PassIsGit(store string) bool {
	st, err := os.Stat(filepath.Join(store, ".git"))
	return err == nil && st.IsDir()
}

// PassGitInit makes the store a git repo with `pass git init`, so pass commits
// each change and the hook sees it.
func PassGitInit() error {
	bin, err := exec.LookPath("pass")
	if err != nil {
		return errNoPass
	}
	cmd := exec.Command(bin, "git", "init")
	cmd.Env = append(os.Environ(), HookEnv+"=off")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pass git init: %s", firstLine(out.String(), err))
	}
	return nil
}

func hookPath(store string) (string, error) {
	p, err := passGit(store, "rev-parse", "--git-path", "hooks")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(store, p)
	}
	return filepath.Join(p, "post-commit"), nil
}

// HookInstalled reports whether the store's post-commit hook carries the
// block and can run.
func HookInstalled(store string) bool {
	if !PassIsGit(store) {
		return false
	}
	path, err := hookPath(store)
	if err != nil {
		return false
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode()&0o111 == 0 {
		return false
	}
	raw, _ := os.ReadFile(path)
	return strings.Contains(string(raw), hookBegin) && strings.Contains(string(raw), hookEnd)
}

// InstallHook writes the block into the store's post-commit hook, calling bin
// (falling back on aeon on PATH). A hook already there keeps its own
// lines: the block is replaced in place or appended to a shell script. A hook
// in another language is left alone and reported.
func InstallHook(store, bin string) error {
	if !PassIsGit(store) {
		return fmt.Errorf("the pass store %s is not a git repo (pass git init)", store)
	}
	path, err := hookPath(store)
	if err != nil {
		return err
	}
	block := hookBlock(bin)
	raw, err := os.ReadFile(path)
	var body string
	switch {
	case os.IsNotExist(err):
		body = "#!/bin/sh\n" + block + "\n"
	case err != nil:
		return err
	default:
		text := string(raw)
		i, j := strings.Index(text, hookBegin), strings.Index(text, hookEnd)
		switch {
		case i >= 0 && j > i:
			body = text[:i] + block + text[j+len(hookEnd):]
		case strings.HasPrefix(text, "#!/bin/sh") || strings.HasPrefix(text, "#!/bin/bash") ||
			strings.HasPrefix(text, "#!/usr/bin/env sh") || strings.HasPrefix(text, "#!/usr/bin/env bash"):
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			body = text + block + "\n"
		default:
			return fmt.Errorf("%s exists and is not a shell script; add a call to `aeon secrets pass-hook --store <store>` to it by hand", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o755)
}

// Change is one entry a pass commit touched. Path has no .gpg suffix.
type Change struct {
	Path    string
	Removed bool
}

// Changes lists the entries the store's HEAD commit added, changed or
// removed (a rename is a removal and an addition).
func Changes(store string) ([]Change, error) {
	out, err := passGit(store, "diff-tree", "--no-commit-id", "--name-status", "-r", "-M", "--root", "HEAD")
	if err != nil {
		return nil, err
	}
	return parseChanges(out), nil
}

func parseChanges(out string) []Change {
	var cs []Change
	add := func(p string, removed bool) {
		p, ok := strings.CutSuffix(filepath.ToSlash(p), ".gpg")
		if ok && !strings.HasPrefix(p, ".") {
			cs = append(cs, Change{Path: p, Removed: removed})
		}
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 2 || f[0] == "" {
			continue
		}
		switch f[0][0] {
		case 'D':
			add(f[1], true)
		case 'R':
			if len(f) == 3 {
				add(f[1], true)
				add(f[2], false)
			}
		default:
			add(f[len(f)-1], false)
		}
	}
	return cs
}

// The registry lists the workspaces whose pass entries the hook pushes, one
// absolute path per line, under daemon.EnvRoot (outside any workspace).
func registryPath() (string, error) {
	root, err := daemon.EnvRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "pass-workspaces"), nil
}

// Workspaces lists the registered workspaces.
func Workspaces() []string {
	path, err := registryPath()
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln = strings.TrimSpace(ln); ln != "" && !slices.Contains(out, ln) {
			out = append(out, ln)
		}
	}
	return out
}

// Registered reports whether workspace is in the registry.
func Registered(workspace string) bool {
	abs, err := filepath.Abs(daemon.OwnerWorkspace(workspace))
	if err != nil {
		return false
	}
	return slices.Contains(Workspaces(), abs)
}

// Register adds workspace to the registry, dropping entries whose
// directory is gone.
func Register(workspace string) error {
	abs, err := filepath.Abs(daemon.OwnerWorkspace(workspace))
	if err != nil {
		return err
	}
	path, err := registryPath()
	if err != nil {
		return err
	}
	var keep []string
	for _, w := range Workspaces() {
		if _, err := os.Stat(filepath.Join(w, "aeon.toml")); err == nil && w != abs {
			keep = append(keep, w)
		}
	}
	keep = append(keep, abs)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(keep, "\n")+"\n"), 0o600)
}
