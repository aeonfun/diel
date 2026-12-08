// Package configtrust holds back a pulled change to the security settings in
// aeon.toml on the operator's own machine. A skill run on Actions can push
// aeon.toml (its github.token can write the repository), and a local daemon
// pulls before every tick and would then run under what the push says:
// outbound on, a sandbox switched off, a new grant, a local runtime, a
// different maintenance gate. Those settings decide which of the operator's
// own keys a run gets, so a pull that changes them is held until the operator
// accepts it (`aeon daemon trust-config`); until then no run starts. The
// hold lives beside daemon.env, outside the workspace, where no run writes.
package configtrust

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
)

// skillView is the part of a [skills.<name>] table that decides what a run
// of it may reach.
type skillView struct {
	Runtime     string                  `json:"runtime,omitempty"`
	Sandbox     string                  `json:"sandbox,omitempty"`
	Risk        string                  `json:"risk,omitempty"`
	WriteScope  string                  `json:"write_scope,omitempty"`
	Approval    string                  `json:"approval,omitempty"`
	Permissions config.SkillPermissions `json:"permissions"`
	Delegate    config.SkillDelegate    `json:"delegate"`
}

// view is every security-relevant setting of aeon.toml, by section.
func view(f *config.File) map[string]any {
	skills := map[string]skillView{}
	for name, s := range f.Skills {
		skills[name] = skillView{s.Runtime, s.Sandbox, s.Risk, s.WriteScope, s.Approval, s.Permissions, s.Delegate}
	}
	return map[string]any{
		"security":     f.Security,
		"sandbox":      f.Sandbox,
		"grants":       f.Grants,
		"secrets":      f.Secrets,
		"scheduler":    f.Scheduler.Owner,
		"maintenance":  f.Maintenance,
		"tools":        f.Tools,
		"computer_use": f.ComputerUse,
		"actions":      f.Actions,
		"skills":       skills,
	}
}

// Fingerprint is a digest of each security-relevant section of f.
func Fingerprint(f *config.File) map[string]string {
	out := map[string]string{}
	for k, v := range view(f) {
		b, _ := json.Marshal(v)
		sum := sha256.Sum256(b)
		out[k] = hex.EncodeToString(sum[:])
	}
	return out
}

// Changed lists the sections whose digest differs between a and b.
func Changed(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if b[k] != v {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Hold is the held state: the settings the operator last ran under and the
// sections a pull changed.
type Hold struct {
	Trusted map[string]string `json:"trusted"`
	Changed []string          `json:"changed"`
}

// HoldPath is the workspace's hold file, beside daemon.env.
func HoldPath(workspace string) string {
	return filepath.Join(filepath.Dir(daemon.EnvPath(workspace)), "config.hold")
}

// ErrHeld is returned while a pulled security change waits for the operator.
var ErrHeld = errors.New("aeon.toml security settings changed by a pull")

// Load reads the workspace's aeon.toml.
func Load(workspace string) (*config.File, error) {
	return config.Load(filepath.Join(workspace, "aeon.toml"))
}

// AfterPull compares the settings before a pull with aeon.toml after it. A
// change records a hold (the first one: a later pull does not move what is
// trusted). It then reports whether a hold blocks runs.
func AfterPull(workspace string, before map[string]string) error {
	if before != nil {
		if f, err := Load(workspace); err == nil {
			if changed := Changed(before, Fingerprint(f)); len(changed) > 0 {
				if _, err := os.Lstat(HoldPath(workspace)); os.IsNotExist(err) {
					if err := write(workspace, Hold{Trusted: before, Changed: changed}); err != nil {
						return fmt.Errorf("%w (%s) and the hold could not be recorded: %v", ErrHeld, strings.Join(changed, ", "), err)
					}
				}
			}
		}
	}
	return Check(workspace)
}

// Check returns ErrHeld (wrapped with the sections) while a hold exists and
// aeon.toml's settings differ from the trusted ones. A config that cannot be
// read while held is held too.
func Check(workspace string) error {
	raw, err := os.ReadFile(HoldPath(workspace))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read hold: %v", ErrHeld, err)
	}
	var h Hold
	if err := json.Unmarshal(raw, &h); err != nil {
		return fmt.Errorf("%w: unreadable hold %s: %v", ErrHeld, HoldPath(workspace), err)
	}
	f, err := Load(workspace)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrHeld, err)
	}
	changed := Changed(h.Trusted, Fingerprint(f))
	if len(changed) == 0 {
		return os.Remove(HoldPath(workspace))
	}
	return fmt.Errorf("%w: %s; review `git log -p aeon.toml`, then run `aeon daemon trust-config` to accept it (or revert it)", ErrHeld, strings.Join(changed, ", "))
}

// Trust accepts the current aeon.toml: the hold is removed. It returns the
// sections that were held.
func Trust(workspace string) ([]string, error) {
	raw, err := os.ReadFile(HoldPath(workspace))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var h Hold
	_ = json.Unmarshal(raw, &h)
	var changed []string
	if f, err := Load(workspace); err == nil {
		changed = Changed(h.Trusted, Fingerprint(f))
	}
	return changed, os.Remove(HoldPath(workspace))
}

func write(workspace string, h Hold) error {
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	p := HoldPath(workspace)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}
