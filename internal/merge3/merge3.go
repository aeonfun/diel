// Package merge3 does the three-way file merge behind `aeon update` and
// `aeon pack update`: the operator's copy, the copy Aeon Next shipped last
// time (the base) and the new one. It decides per file whether the new copy can
// simply replace the old, whether the operator's edit wins, or whether both
// changed and the two need a real merge, which `git merge-file` does.
package merge3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Hash is the sha256 hex of b, the form aeon.lock records.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Action is what an update does to one file.
type Action string

const (
	// Same: the file already matches the new version.
	Same Action = "same"
	// Update: the operator never changed the file, so the new copy replaces it.
	Update Action = "update"
	// Add: a file the new version ships that is not there yet.
	Add Action = "add"
	// Remove: the new version drops a file the operator never changed.
	Remove Action = "remove"
	// Keep: the operator changed the file and the new version did not, so the
	// operator's copy stays as it is.
	Keep Action = "keep"
	// Merged: both changed it and the edits merged cleanly.
	Merged Action = "merged"
	// Conflict: both changed the same lines; the file carries conflict markers.
	Conflict Action = "conflict"
	// KeptDeleted: the operator deleted a shipped file; it stays deleted.
	KeptDeleted Action = "kept-deleted"
	// KeptChanged: the new version drops a file the operator changed; it stays.
	KeptChanged Action = "kept-changed"
)

// Changes reports whether the action writes or deletes the file.
func (a Action) Changes() bool {
	switch a {
	case Update, Add, Remove, Merged, Conflict:
		return true
	}
	return false
}

// Input is one file's three sides. Ours and Theirs are nil when the file is
// absent on that side. BaseHash is the lock's record of what was shipped ("" =
// never shipped or no record). Base is loaded only when both sides changed,
// so a caller passes a func that may fetch it; it returns ok=false when the
// base cannot be had, and the merge then runs against an empty base.
type Input struct {
	Ours     []byte
	Theirs   []byte
	BaseHash string
	Base     func() ([]byte, bool)
	// Labels name the sides in conflict markers.
	OursLabel, BaseLabel, TheirsLabel string
}

// Result is the decision and, for actions that write, the new content.
type Result struct {
	Action  Action
	Content []byte
}

// Decide picks the action for one file and, for a merge, runs it.
func Decide(ctx context.Context, in Input) (Result, error) {
	ours, theirs := in.Ours, in.Theirs
	switch {
	case ours == nil && theirs == nil:
		return Result{Action: Same}, nil
	case ours == nil:
		if in.BaseHash == "" {
			return Result{Action: Add, Content: theirs}, nil
		}
		if Hash(theirs) == in.BaseHash {
			// Deleted by the operator and unchanged upstream: nothing to say.
			return Result{Action: Same}, nil
		}
		return Result{Action: KeptDeleted}, nil
	case theirs == nil:
		if in.BaseHash != "" && Hash(ours) == in.BaseHash {
			return Result{Action: Remove}, nil
		}
		if in.BaseHash == "" {
			// Not shipped before and not shipped now: the operator's own file.
			return Result{Action: Same}, nil
		}
		return Result{Action: KeptChanged}, nil
	}
	if bytes.Equal(ours, theirs) {
		return Result{Action: Same}, nil
	}
	if in.BaseHash != "" {
		if Hash(ours) == in.BaseHash {
			return Result{Action: Update, Content: theirs}, nil
		}
		if Hash(theirs) == in.BaseHash {
			return Result{Action: Keep}, nil
		}
	}
	var base []byte
	if in.Base != nil && in.BaseHash != "" {
		if b, ok := in.Base(); ok && Hash(b) == in.BaseHash {
			base = b
		}
	}
	out, clean, err := File(ctx, ours, base, theirs, in.OursLabel, in.BaseLabel, in.TheirsLabel)
	if err != nil {
		return Result{}, err
	}
	if clean {
		return Result{Action: Merged, Content: out}, nil
	}
	return Result{Action: Conflict, Content: out}, nil
}

// mergeTimeout bounds one git merge-file.
const mergeTimeout = 30 * time.Second

// File three-way merges ours and theirs over base with git merge-file and
// reports whether it was clean. A nil base merges against an empty file, which
// leaves every differing region as a conflict for the operator to settle.
func File(ctx context.Context, ours, base, theirs []byte, oursLabel, baseLabel, theirsLabel string) ([]byte, bool, error) {
	dir, err := os.MkdirTemp("", "aeon-merge-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	write := func(name string, b []byte) (string, error) {
		p := filepath.Join(dir, name)
		return p, os.WriteFile(p, b, 0o600)
	}
	po, err := write("ours", ours)
	if err != nil {
		return nil, false, err
	}
	pb, err := write("base", base)
	if err != nil {
		return nil, false, err
	}
	pt, err := write("theirs", theirs)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, mergeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "merge-file", "-p",
		"-L", or(oursLabel, "yours"), "-L", or(baseLabel, "base"), "-L", or(theirsLabel, "new"),
		po, pb, pt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if err == nil {
		return stdout.Bytes(), true, nil
	}
	// merge-file exits with the number of conflicts (capped at 127), and a
	// negative status on a real error.
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 && ee.ExitCode() < 128 {
		return stdout.Bytes(), false, nil
	}
	return nil, false, fmt.Errorf("git merge-file: %v: %s", err, bytes.TrimSpace(stderr.Bytes()))
}

// HasMarkers reports whether b carries a git conflict: a "<<<<<<<" line, then
// a "=======" line, then a ">>>>>>>" line, each marker exactly seven
// characters at a line start. A lone marker-like line (prose about git, a
// banner of eight) is not one.
func HasMarkers(b []byte) bool {
	isMarker := func(line []byte, c byte) bool {
		line = bytes.TrimRight(line, "\r")
		if len(line) < 7 || !bytes.Equal(line[:7], bytes.Repeat([]byte{c}, 7)) {
			return false
		}
		if c == '=' {
			return len(line) == 7
		}
		return len(line) == 7 || line[7] == ' '
	}
	state := 0
	for _, line := range bytes.Split(b, []byte("\n")) {
		switch {
		case isMarker(line, '<'):
			state = 1
		case state == 1 && isMarker(line, '='):
			state = 2
		case state == 2 && isMarker(line, '>'):
			return true
		}
	}
	return false
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
