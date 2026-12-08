package pack

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSolcSelect is a solc-select that installs into $HOME/.solc-select the way
// the real one does, so stage-solc.sh runs without network.
const fakeSolcSelect = `#!/usr/bin/env bash
set -eu
art="$HOME/.solc-select/artifacts"
case "$1" in
versions)
	[ -d "$art" ] || exit 0
	for d in "$art"/solc-*; do [ -e "$d" ] && echo "${d##*/solc-}"; done ;;
install)
	[ "$2" = "0.0.1" ] && exit 1
	mkdir -p "$art/solc-$2"
	printf '#!/bin/sh\necho "Version: %s+commit.deadbeef.Linux.g++"\n' "$2" > "$art/solc-$2/solc-$2"
	chmod +x "$art/solc-$2/solc-$2"
	echo "$2" >> "$HOME/installs" ;;
use) echo "Switched global version to $2" ;;
esac
`

// TestScAuditStageSolc: sc-audit on deployed contracts never compiled because
// the pinned compiler (0.8.30, 0.8.36) was never installed and forge ran
// offline. stage-solc.sh installs the exact version and prints its binary.
func TestScAuditStageSolc(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "scripts", "stage-solc.sh"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "solc-select"), []byte(fakeSolcSelect), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command("bash", append([]string{script}, args...)...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + string(os.PathListSeparator) + "/usr/bin:/bin"}
		out, err := cmd.Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)), 0
	}
	want := filepath.Join(home, ".solc-select", "artifacts", "solc-0.8.30", "solc-0.8.30")
	if out, code := run("--no-install", "0.8.30"); code != 2 || out != "" {
		t.Fatalf("--no-install on a missing version: code=%d out=%q", code, out)
	}
	if out, code := run("v0.8.30+commit.73712a01"); code != 0 || out != want {
		t.Fatalf("install: code=%d out=%q want %q", code, out, want)
	}
	if out, code := run("--no-install", "0.8.30"); code != 0 || out != want {
		t.Fatalf("installed version with --no-install: code=%d out=%q", code, out)
	}
	if out, code := run("0.8.30"); code != 0 || out != want {
		t.Fatalf("second stage: code=%d out=%q", code, out)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "installs")); strings.Count(string(raw), "0.8.30") != 1 {
		t.Fatalf("installed more than once: %q", raw)
	}
	for _, bad := range []string{"", "latest", "0.8", "0.8.30; rm -rf /", "0.0.1"} {
		if out, code := run(bad); code != 2 || out != "" {
			t.Fatalf("version %q: code=%d out=%q, want compiler-unavailable", bad, code, out)
		}
	}
}

// The skill must tell the agent to stage the pinned compiler before building.
func TestScAuditSkillStagesPinnedSolc(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "crypto", "skills", "sc-audit", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"skills/sc-audit/scripts/stage-solc.sh <compilerVersion>",
		"`solc = \"$solc_bin\"`",
		"`--no-install`",
		"`compiler-unavailable`",
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("sc-audit SKILL.md lacks %q", want)
		}
	}
}
