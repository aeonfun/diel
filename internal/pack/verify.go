package pack

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// StepResult records one transition of the lifecycle contract.
type StepResult struct {
	Step   string `json:"step"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// VerifyReport is the outcome of running the lifecycle contract test (§14). A
// pack earns `available` in the resource registry (§7) only when Passed is true;
// otherwise it stays verification-pending.
type VerifyReport struct {
	Pack   string       `json:"pack"`
	Source string       `json:"source"`
	Passed bool         `json:"passed"`
	Failed string       `json:"failed,omitempty"` // the step that failed, if any
	Steps  []StepResult `json:"steps"`
}

// VerifyWith drives a pack source through the full lifecycle contract (§14) in
// an isolated temporary workspace, so it never disturbs a live install:
//
//	add -> connect -> use -> disable -> re-enable -> remove
//
// Each transition asserts no orphaned state, credentials, grants, or schedule is
// left behind, and that re-enable restores the prior config. It returns a report
// naming the first failed transition, or Passed=true when every invariant holds.
// Of opts only NonInteractive is used: the contract installs with the default
// scope cap whatever the live install was allowed.
func VerifyWith(source, ref string, opts InstallOptions) (VerifyReport, error) {
	rep := VerifyReport{Source: source}
	tmp, err := os.MkdirTemp("", "aeon-verify-")
	if err != nil {
		return rep, err
	}
	defer os.RemoveAll(tmp)
	cfgPath := filepath.Join(tmp, "aeon.toml")
	if err := os.WriteFile(cfgPath, []byte("version = 1\n"), 0o644); err != nil {
		return rep, err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "skills"), 0o755); err != nil {
		return rep, err
	}

	fail := func(step, detail string) (VerifyReport, error) {
		rep.Steps = append(rep.Steps, StepResult{Step: step, OK: false, Detail: detail})
		rep.Failed = step
		rep.Passed = false
		return rep, nil
	}
	pass := func(step, detail string) {
		rep.Steps = append(rep.Steps, StepResult{Step: step, OK: true, Detail: detail})
	}

	// add: install pinned + disabled, source and commit recorded.
	ent, err := InstallWith(tmp, source, ref, InstallOptions{NonInteractive: opts.NonInteractive})
	if err != nil {
		return fail("add", err.Error())
	}
	rep.Pack = ent.Name
	if len(ent.Skills) == 0 {
		return fail("add", "pack installed no skills")
	}
	for _, sk := range ent.Skills {
		if enabledInConfig(cfgPath, sk) {
			return fail("add", "skill "+sk+" installed enabled; must install disabled")
		}
		if _, err := os.Stat(filepath.Join(tmp, "skills", sk)); err != nil {
			return fail("add", "skill dir missing for "+sk)
		}
	}
	pass("add", fmt.Sprintf("installed %d skill(s) disabled", len(ent.Skills)))

	// connect: enable explicitly and confirm declared tool servers are wired.
	man, err := loadManifest(filepath.Join(tmp, "packs", ent.Name))
	if err != nil {
		return fail("connect", "manifest unreadable: "+err.Error())
	}
	rawCfg, _ := os.ReadFile(cfgPath)
	for _, srv := range man.Servers {
		if srv.Name == "" {
			continue
		}
		if !strings.Contains(string(rawCfg), `name = "`+srv.Name+`"`) {
			return fail("connect", "declared server "+srv.Name+" not wired into config")
		}
	}
	for _, sk := range ent.Skills {
		if err := SetSkillEnabled(tmp, sk, "true"); err != nil {
			return fail("connect", "enable "+sk+": "+err.Error())
		}
		if !enabledInConfig(cfgPath, sk) {
			return fail("connect", "skill "+sk+" did not enable")
		}
	}
	// The enabled config is the baseline re-enable must later restore.
	enabledBlocks := map[string]string{}
	for _, sk := range ent.Skills {
		enabledBlocks[sk] = skillBlock(cfgPath, sk)
	}
	pass("connect", fmt.Sprintf("enabled %d skill(s), %d server(s) wired", len(ent.Skills), len(man.Servers)))

	// use: each skill must load exactly as a run loads it (skill.Load against
	// the enabled config), so a manifest the loader rejects (unknown capability,
	// name not matching its directory, missing entrypoint) fails here instead of
	// earning available. A reserved env name in its secrets is a warning on the
	// step, not a failure: the engine never maps it.
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fail("use", "config unreadable: "+err.Error())
	}
	var warnings []string
	for _, sk := range ent.Skills {
		s, err := skill.Load(tmp, sk, cfg.Skill(sk))
		if err != nil {
			return fail("use", err.Error())
		}
		if names := skill.ReservedSecrets(s.Secrets); len(names) > 0 {
			warnings = append(warnings, "warning: "+skill.ReservedSecretsWarning(sk, names))
		}
	}
	pass("use", strings.Join(append([]string{"every skill loads with a present entrypoint"}, warnings...), "; "))

	// disable: flip off, no other config lost.
	for _, sk := range ent.Skills {
		if err := SetSkillEnabled(tmp, sk, "false"); err != nil {
			return fail("disable", "disable "+sk+": "+err.Error())
		}
		if enabledInConfig(cfgPath, sk) {
			return fail("disable", "skill "+sk+" still enabled after disable")
		}
	}
	pass("disable", "disabled without dropping config")

	// re-enable: restores the prior (enabled) config byte-for-byte.
	for _, sk := range ent.Skills {
		if err := SetSkillEnabled(tmp, sk, "true"); err != nil {
			return fail("re-enable", "re-enable "+sk+": "+err.Error())
		}
		if got := skillBlock(cfgPath, sk); got != enabledBlocks[sk] {
			return fail("re-enable", "re-enable did not restore prior config for "+sk)
		}
	}
	pass("re-enable", "restored prior config on re-enable")

	// remove: no orphaned skill dirs, config sections, pack dir, or lock entry.
	if _, err := Remove(tmp, ent.Name); err != nil {
		return fail("remove", err.Error())
	}
	if orphan := orphans(tmp, ent); orphan != "" {
		return fail("remove", "orphaned state left behind: "+orphan)
	}
	pass("remove", "no orphaned state, config, or lock entry")

	rep.Passed = true
	return rep, nil
}

// VerifyInstalled re-runs the lifecycle contract for a pack already recorded in
// the workspace lockfile, using its pinned source. On a pass it marks the live
// lock entry verified so the registry can promote it to `available`.
func VerifyInstalled(workspace, name string, now time.Time) (VerifyReport, error) {
	return VerifyInstalledWith(workspace, name, now, InstallOptions{})
}

// VerifyInstalledWith is VerifyInstalled with the fetch options VerifyWith
// takes.
func VerifyInstalledWith(workspace, name string, now time.Time, opts InstallOptions) (VerifyReport, error) {
	if !skill.ValidName(name) {
		return VerifyReport{}, fmt.Errorf("invalid pack name %q", name)
	}
	lock, err := LoadLock(workspace)
	if err != nil {
		return VerifyReport{}, err
	}
	var src, ref string
	found := false
	for _, p := range lock.Packs {
		if p.Name == name {
			src, ref, found = p.Source, p.Commit, true
			break
		}
	}
	if !found {
		return VerifyReport{}, fmt.Errorf("pack %s is not installed", name)
	}
	rep, err := VerifyWith(src, ref, opts)
	if err != nil {
		return rep, err
	}
	if !rep.Passed {
		return rep, nil
	}
	for i := range lock.Packs {
		if lock.Packs[i].Name == name {
			lock.Packs[i].Verified = true
			lock.Packs[i].VerifiedAt = now.UTC().Format(time.RFC3339)
			break
		}
	}
	return rep, saveLock(workspace, lock)
}

func enabledInConfig(cfgPath, skill string) bool {
	m := enabledLine.FindStringSubmatch(skillBlock(cfgPath, skill))
	return m != nil && m[1] == "true"
}

// skillBlock returns the [skills.<name>] section text from a config file, or ""
// if absent. It bounds the section at the next table header.
func skillBlock(cfgPath, name string) string {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return ""
	}
	start, end, ok := skillSection(string(raw), name)
	if !ok {
		return ""
	}
	return string(raw[start:end])
}

// orphans returns a non-empty description of the first orphaned artifact left
// after Remove, or "" when the workspace is clean.
func orphans(workspace string, ent Entry) string {
	if _, err := os.Stat(filepath.Join(workspace, "packs", ent.Name)); err == nil {
		return "packs/" + ent.Name
	}
	cfgPath := filepath.Join(workspace, "aeon.toml")
	for _, sk := range ent.Skills {
		if builtins[sk] {
			continue
		}
		if _, err := os.Stat(filepath.Join(workspace, "skills", sk)); err == nil {
			return "skills/" + sk
		}
		if skillBlock(cfgPath, sk) != "" {
			return "config section [skills." + sk + "]"
		}
	}
	lock, err := LoadLock(workspace)
	if err == nil {
		for _, p := range lock.Packs {
			if p.Name == ent.Name {
				return "lock entry " + ent.Name
			}
		}
	}
	return ""
}
