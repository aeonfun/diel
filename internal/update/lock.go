// Package update is `aeon update`: it finds the newest engine on the
// workspace's channel, brings the engine-owned workspace files, aeon.toml and
// installed packs up to it with a three-way merge, moves the engine pin, and
// swaps the local engine binaries with a way back. It also backs the update
// check that scheduled ticks, doctor and the TUI report.
package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/merge3"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/version"
)

// LockFile records, in the workspace, which engine version its engine-owned
// files came from and what each one looked like as shipped. That shipped copy
// is the base of the next update's three-way merge: a file still matching it
// was never edited and is simply replaced.
const LockFile = "aeon.lock"

// DefaultRepo is where the engine comes from when aeon.toml names no source.
const DefaultRepo = "aeonfun/aeon-next"

// Lock is aeon.lock.
type Lock struct {
	// Version is the tag or full commit the files came from; "" when unknown.
	Version string `json:"version"`
	Repo    string `json:"repo"`
	// BaseRepo is where Version's templates live when that is not Repo: a
	// lock migrated from MiniAeon keeps its last MiniAeon commit as the
	// merge base, and that commit is only in the old repo (now an archive).
	// The next update reads the base there and drops the field.
	BaseRepo  string            `json:"base_repo,omitempty"`
	Channel   string            `json:"channel,omitempty"`
	UpdatedAt string            `json:"updated_at,omitempty"`
	Files     map[string]string `json:"files"`
}

// ReadLock reads aeon.lock; ok is false when there is none.
func ReadLock(ws string) (Lock, bool, error) {
	raw, err := os.ReadFile(filepath.Join(ws, LockFile))
	if err != nil {
		if os.IsNotExist(err) {
			return Lock{}, false, nil
		}
		return Lock{}, false, err
	}
	var l Lock
	if err := json.Unmarshal(raw, &l); err != nil {
		return Lock{}, false, err
	}
	if l.Files == nil {
		l.Files = map[string]string{}
	}
	return l, true, nil
}

// WriteLock writes aeon.lock (map keys come out sorted).
func WriteLock(ws string, l Lock) error {
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(filepath.Join(ws, LockFile), append(raw, '\n'), 0o644)
}

// BuildRef is the version this binary is: its release tag, or the commit it
// was built from, or "" for a build of uncommitted source.
func BuildRef() string {
	if version.IsRelease() {
		return version.Tag()
	}
	if c := version.Commit(); c != "" {
		return c
	}
	return ""
}

// InitLock records the files `aeon init` just wrote as this engine's
// shipped copies. A workspace initialized by a release or a committed build
// can then be updated with a real merge base from the start.
func InitLock(ws string, cfg *config.File) error {
	files, err := scaffold.Managed(ws)
	if err != nil {
		return err
	}
	l := Lock{
		Version:   BuildRef(),
		Repo:      SourceRepo(ws, cfg, Lock{}),
		Channel:   channelOf(cfg),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Files:     map[string]string{},
	}
	for _, f := range files {
		// init keeps a file that was already there, so only a file that is
		// this build's template on disk is recorded as shipped. The workflow's
		// managed regions (engine pin, schedule, skill secrets) are written
		// from aeon.toml right after scaffolding, so they do not count: a
		// workflow left out here had no merge base, and its first update
		// conflicted on every line.
		if disk, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(f.Path))); err == nil && scaffold.SameOutsideRegions(disk, f.Content) {
			l.Files[f.Path] = merge3.Hash(f.Content)
		}
	}
	return WriteLock(ws, l)
}

// SourceRepo is the repo the engine comes from: the one the workspace's
// workflow pins, else the lock's, else [actions] source_repo, else
// DefaultRepo. aeon.toml comes after the pin and the lock: a skill run can
// push it (PinMismatch refuses an update while it disagrees with the pin).
func SourceRepo(ws string, cfg *config.File, l Lock) string {
	if pin, _, pinned := setup.WorkflowEnginePin(ws); pinned {
		if r := setup.PinRepo(pin); r != "" {
			return r
		}
	}
	if l.Repo != "" {
		return l.Repo
	}
	if cfg != nil {
		if r := strings.TrimSpace(cfg.Actions.SourceRepo); r != "" {
			return r
		}
	}
	return DefaultRepo
}

func channelOf(cfg *config.File) string {
	if cfg == nil {
		return "stable"
	}
	return cfg.UpdateChannel()
}

// SelfSource reports whether ws is the engine's own source checkout, which is
// updated with git, not with `aeon update`.
func SelfSource(ws string) bool {
	raw, err := os.ReadFile(filepath.Join(ws, "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "module github.com/aeonfun/aeon-next" {
			return true
		}
	}
	return false
}
