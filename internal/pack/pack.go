package pack

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitsafe"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/version"
	"github.com/pelletier/go-toml/v2"
)

type CatalogItem struct {
	Name    string
	Path    string
	Summary string
}

// Catalog is the named optional pack set. Path is a vendored example in this repo.
var Catalog = []CatalogItem{
	{Name: "research", Path: "examples/research", Summary: "research-brief"},
	{Name: "integrations", Path: "examples/integrations", Summary: "brew-health via Homebrew MCP"},
	{Name: "security", Path: "examples/security", Summary: "vuln discovery + disclosure: vuln-tracker, repo-radar, pvr-triage, web-pentest, bounty-radar, injection-drill, variant-hunt, scanner-recall, patch-rewards, vuln-verify, native-fuzz, h1-scope-check"},
	{Name: "crypto", Path: "examples/crypto", Summary: "smart contract audit + onchain deploy: sc-audit, deploy-uni-hook"},
	{Name: "growth", Path: "examples/growth", Summary: "seo-generator, csv-metric-tracker, messaging-review"},
}

// ResolveSource turns a catalog pack name into its install source: the
// vendored examples/<name> when it sits in the workspace or the current
// directory, else that directory in the engine source the workspace pins
// (EnginePin). Any other source is returned as given.
func ResolveSource(src, workspace string) string {
	src = strings.TrimSpace(src)
	for _, c := range Catalog {
		if c.Name != src || c.Path == "" {
			continue
		}
		for _, base := range []string{workspace, "."} {
			p := filepath.Join(base, c.Path)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				return p
			}
		}
		repo, ref := EnginePin(workspace)
		return EngineSource{Repo: repo, Ref: ref, Dir: c.Path}.String()
	}
	return src
}

// EngineRepo is the engine source a catalog pack comes from when the workspace
// pins none in [actions] source_repo.
const EngineRepo = "aeonfun/aeon-next"

// EnginePin is the engine source a workspace pins: [actions] source_repo and
// source_ref in its aeon.toml, else EngineRepo and this binary's version tag.
func EnginePin(workspace string) (repo, ref string) {
	var f struct {
		Actions struct {
			SourceRepo string `toml:"source_repo"`
			SourceRef  string `toml:"source_ref"`
		} `toml:"actions"`
	}
	if raw, err := os.ReadFile(filepath.Join(workspace, "aeon.toml")); err == nil {
		_ = toml.Unmarshal(raw, &f)
	}
	return firstNonEmpty(strings.TrimSpace(f.Actions.SourceRepo), EngineRepo), firstNonEmpty(strings.TrimSpace(f.Actions.SourceRef), version.Tag())
}

// FetchEngine checks out an engine source repo at ref into a new temp dir and
// returns the dir and the commit it holds; the caller removes the dir. The
// update package sets it to its FetchSource, so a catalog pack is fetched with
// the same source token an engine update uses.
var FetchEngine func(ctx context.Context, repo, ref string) (dir, commit string, err error)

// EngineSource is a pack directory inside an engine source repo at one ref. Its
// lock form is owner/repo@ref#dir ("aeonfun/aeon-next@v0.7.1#examples/research").
type EngineSource struct {
	Repo, Ref, Dir string
}

func (e EngineSource) String() string { return e.Repo + "@" + e.Ref + "#" + e.Dir }

var engineSourceRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)@([^#\s]+)#(\S+)$`)

// ParseEngineSource reads the owner/repo@ref#dir form of a pack source.
func ParseEngineSource(src string) (EngineSource, bool) {
	m := engineSourceRe.FindStringSubmatch(strings.TrimSpace(src))
	if m == nil {
		return EngineSource{}, false
	}
	return EngineSource{Repo: m[1], Ref: m[2], Dir: m[3]}, true
}

// builtins are the skills a pack may not replace. monolith is one because its
// memory/<skill> dir is also the engine's monolith stream.
var builtins = map[string]bool{
	"heartbeat": true, "digest": true, "memory-flush": true,
	"github-monitor": true, "skill-health": true, "evolve": true,
	"monolith": true,
}

var secretRe = regexp.MustCompile(`(?i)(\bgh[pousr]_[A-Za-z0-9_.-]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-|BEGIN (RSA |OPENSSH )?PRIVATE KEY|AKIA[0-9A-Z]{16})`)

type Server struct {
	Name       string   `toml:"name"`
	Transport  string   `toml:"transport"`
	Command    string   `toml:"command"`
	Args       []string `toml:"args"`
	Scope      string   `toml:"scope"`
	Capability string   `toml:"capability"`
}

type Manifest struct {
	Name         string   `toml:"name"`
	Version      string   `toml:"version"`
	Skills       []string `toml:"skills"`
	Capabilities []string `toml:"capabilities"`
	Servers      []Server `toml:"servers"`
	// Permissions, keyed by skill name, are the state paths a skill writes
	// outside its write scope - a ledger its siblings also read, a cache it
	// reuses next run. They become the installed skill's [permissions] block,
	// which is the only place the runner reads them from. Without it the
	// runtime reverts those writes after every run and scores it down, so the
	// skill never remembers anything.
	Permissions map[string]Permission `toml:"permissions"`
}

// Permission is one skill's declared write paths.
type Permission struct {
	Write []string `toml:"write"`
}

// skillDefaults are the settings a pack skill declares in its own skill.toml.
// The installed [skills.<name>] block has to carry them: the instance block
// wins over the manifest at run time (skill.Load), so a block that hardcodes
// own-memory and the small model silently narrows a skill that asked for more.
type skillDefaults struct {
	Runtime    string   `toml:"runtime"`
	Model      string   `toml:"model"`
	Role       string   `toml:"role"`
	Risk       string   `toml:"risk"`
	WriteScope string   `toml:"write_scope"`
	Secrets    []string `toml:"secrets"`
}

// readSkillDefaults reads the settings a skill declares. A skill with no
// skill.toml gets the defaults; one whose skill.toml does not parse fails the
// install, since whatever half of it was read would land in aeon.toml.
func readSkillDefaults(dir string) (skillDefaults, error) {
	var d skillDefaults
	raw, err := os.ReadFile(filepath.Join(dir, "skill.toml"))
	if err != nil {
		if os.IsNotExist(err) {
			return d, nil
		}
		return d, err
	}
	if err := toml.Unmarshal(raw, &d); err != nil {
		return d, fmt.Errorf("skill.toml: %w", err)
	}
	return d, nil
}

// InstallOptions are operator choices for one install.
type InstallOptions struct {
	// AllowWideScope lets a pack skill install with the write scope or role it
	// declares even when that is more than a pack gets by default: a write
	// scope wider than shared-memory, or the verifier role (which skips the
	// usage gate on unattended runs).
	AllowWideScope bool
	// NonInteractive makes every git command a fetch runs fail rather than
	// ask for anything: no terminal or askpass credential prompt, ssh in batch
	// mode, and no controlling terminal at all. The TUI sets it, since a
	// prompt there would block forever behind the full-screen view; the CLI
	// leaves it off so an operator at a terminal can still answer git.
	NonInteractive bool
}

// wideScopes are the write scopes a pack skill may not declare on its own: each
// reaches the operator's config, skills, instructions or the whole workspace, so
// it needs InstallOptions.AllowWideScope. A pack may declare none, own-memory or
// shared-memory. An unknown scope is left to config validation, which names it
// as invalid.
var wideScopes = map[string]bool{
	"workspace": true, "skills": true, "config": true,
	"global-instructions": true, "external": true, "computer-use": true,
}

func checkSkillSettings(pack, skill string, d skillDefaults, opts InstallOptions) error {
	if opts.AllowWideScope {
		return nil
	}
	if wideScopes[strings.TrimSpace(d.WriteScope)] {
		return fmt.Errorf("pack %s: skill %s declares write_scope %q; a pack may install none, own-memory or shared-memory (pass --allow-wide-scope to install it as declared)", pack, skill, d.WriteScope)
	}
	if strings.TrimSpace(d.Role) == "verifier" {
		return fmt.Errorf("pack %s: skill %s declares role \"verifier\", which skips the usage gate; pass --allow-wide-scope to install it as declared", pack, skill)
	}
	return nil
}

// engineOwned are the memory/ paths the engine itself writes: the run ledger,
// logs, cron state, delivery outbox and threads, health rollups, proposals,
// grant usage, heartbeat intentions and wake time, the monolith stream, the
// computer-use audit log, trigger dedupe, RISE candidates, the shared memory
// files only the shared-memory scope may write, and memory/me.md (the retired
// operator profile, kept reserved so no pack skill claims the old path). It
// mirrors the publish list in runner.Run (internal/runner/runner.go) plus the stores that own
// memory/dedupe (internal/due), memory/candidates (internal/rise) and the sync
// conflict backups in memory/conflicts (internal/statesync), plus the evidence store (internal/evidence) and the campaign store (internal/campaign). A pack
// grant on any of them would let a third-party skill rewrite engine state.
var engineOwned = []string{
	"memory/events", "memory/logs", "memory/outbox", "memory/threads",
	"memory/proposals", "memory/intentions", "memory/monolith",
	"memory/computer-use", "memory/candidates", "memory/MEMORY.md",
	"memory/topics", "memory/me.md", "memory/skills", "memory/conflicts",
	"memory/evidence",
	"memory/campaigns",
}

// engineOwnedStems also cover sibling files (cron-state.json.tmp, a
// skill-health-*.json rollup, next-wake.lock).
var engineOwnedStems = []string{
	"memory/cron-state", "memory/grant-usage", "memory/next-wake",
	"memory/skill-health", "memory/dedupe", "memory/provider-pause",
	"memory/provider-alerts", "memory/outbound",
}

// checkPermissionPaths rejects a pack that asks for anything but its own state.
// A pack may grant its skills paths under memory/ and output/, but not either
// root, not a path the engine owns, and not another skill's own area
// (memory/skills/<skill>, memory/<skill>, output/<skill>) unless that skill is
// in the same pack. aeon.toml, soul/ and skills/ are the operator's, and a pack
// that names one fails to install rather than quietly getting less than it
// declared.
func checkPermissionPaths(pack, skill string, write []string, own, others map[string]bool) error {
	for _, w := range write {
		if err := checkPermissionPath(w, own, others); err != nil {
			return fmt.Errorf("pack %s: skill %s asks to write %q: %v", pack, skill, w, err)
		}
	}
	return nil
}

func checkPermissionPath(w string, own, others map[string]bool) error {
	raw := strings.TrimSpace(w)
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return fmt.Errorf("a pack may only grant plain relative paths under memory/ or output/")
		}
	}
	clean := path.Clean(raw)
	segs := strings.Split(clean, "/")
	if len(segs) < 2 || (segs[0] != "memory" && segs[0] != "output") {
		return fmt.Errorf("a pack may only grant paths under memory/ or output/, not a root itself")
	}
	for _, s := range segs {
		if s == ".." || s == "." || s == "" {
			return fmt.Errorf("a pack may only grant plain relative paths under memory/ or output/")
		}
	}
	for _, e := range engineOwned {
		if clean == e || strings.HasPrefix(clean, e+"/") {
			if e == "memory/skills" && len(segs) >= 3 && own[segs[2]] {
				return nil
			}
			return fmt.Errorf("%s is owned by the engine or another skill", e)
		}
	}
	for _, e := range engineOwnedStems {
		if strings.HasPrefix(clean, e) {
			return fmt.Errorf("%s is owned by the engine", e)
		}
	}
	if others[segs[1]] && !own[segs[1]] {
		return fmt.Errorf("%s/%s is skill %s's own area", segs[0], segs[1], segs[1])
	}
	return nil
}

type Entry struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source"`
	// Ref is the branch, tag or commit the install asked for ("" = the
	// default branch). A branch (or "") is what `pack update` follows; a tag
	// or commit pins the pack.
	Ref          string   `json:"ref,omitempty"`
	Commit       string   `json:"commit,omitempty"`
	InstalledAt  string   `json:"installed_at"`
	Skills       []string `json:"skills"`
	Capabilities []string `json:"capabilities"`
	Scan         []string `json:"scan,omitempty"`
	// Verified is set once the pack has passed the lifecycle contract test
	// (§14); until then the registry keeps it verification-pending, never
	// available. VerifiedAt records when that pass happened.
	Verified   bool   `json:"verified,omitempty"`
	VerifiedAt string `json:"verified_at,omitempty"`
	// Installed is what this install put in aeon.toml for each skill, for the
	// install output. It is not persisted in the lock.
	Installed []InstalledSkill `json:"-"`
	// Tracked is set when the lock records what the install created.
	// OwnedDirs are the skills whose skills/<name> directory the pack put there
	// and OwnedBlocks the ones whose [skills.<name>] block it added; a skill the
	// operator already had is in neither, and Remove leaves it alone. A lock
	// written before this was recorded is not Tracked, and Remove then deletes a
	// skill only while it is still the pack's own unmodified copy.
	Tracked     bool     `json:"tracked,omitempty"`
	OwnedDirs   []string `json:"owned_dirs,omitempty"`
	OwnedBlocks []string `json:"owned_blocks,omitempty"`
}

// InstalledSkill is the aeon.toml settings one pack skill runs with after an
// install. Kept is set when [skills.<name>] was already there: an install never
// rewrites an existing block, so a reinstall or upgrade does not refresh the
// settings or grants and the operator edits them by hand.
type InstalledSkill struct {
	Name       string
	WriteScope string
	Role       string
	Risk       string
	Model      string
	Write      []string
	Kept       bool
	// DirCopied is set when this install created skills/<name>. A skill dir
	// that was already there is left as is, so it is not the install's to
	// commit.
	DirCopied bool
}

type Lock struct {
	Packs []Entry `json:"packs"`
}

func LockPath(workspace string) string {
	return filepath.Join(workspace, "packs", "lock.json")
}

func LoadLock(workspace string) (Lock, error) {
	raw, err := os.ReadFile(LockPath(workspace))
	if err != nil {
		if os.IsNotExist(err) {
			return Lock{}, nil
		}
		return Lock{}, err
	}
	var l Lock
	if err := json.Unmarshal(raw, &l); err != nil {
		return Lock{}, err
	}
	return l, nil
}

func saveLock(workspace string, l Lock) error {
	if err := os.MkdirAll(filepath.Join(workspace, "packs"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(LockPath(workspace), append(raw, '\n'), 0o644)
}

// InstallWith installs a pack. Every skill's settings and grants are checked,
// and the resulting aeon.toml is validated, before anything is written, so a
// refused pack leaves the workspace as it was.
func InstallWith(workspace, src, ref string, opts InstallOptions) (Entry, error) {
	src = strings.TrimSpace(src)
	if src == "" {
		return Entry{}, fmt.Errorf("pack install: missing source")
	}
	// An engine source carries its ref, so --ref moves that, and the lock
	// records the source the pack really came from.
	if es, ok := ParseEngineSource(src); ok && ref != "" {
		es.Ref = ref
		src, ref = es.String(), ""
	}
	root, commit, cleanup, err := fetch(src, ref, opts.NonInteractive)
	if err != nil {
		return Entry{}, err
	}
	defer cleanup()
	return installFrom(workspace, src, ref, root, commit, opts, nil)
}

// installFrom installs a pack already fetched to root. src and ref are what
// the lock records. A skill named in keepOut is not copied in even when its
// directory is missing: an update leaves a skill the operator deleted deleted.
func installFrom(workspace, src, ref, root, commit string, opts InstallOptions, keepOut map[string]bool) (Entry, error) {
	man, err := loadManifest(root)
	if err != nil {
		return Entry{}, err
	}
	skills := man.Skills
	if len(skills) == 0 {
		skills, err = listSkillDirs(filepath.Join(root, "skills"))
		if err != nil {
			return Entry{}, err
		}
	}
	if len(skills) == 0 {
		return Entry{}, fmt.Errorf("pack %s has no skills", man.Name)
	}
	for _, name := range skills {
		if !skill.ValidName(name) {
			return Entry{}, fmt.Errorf("pack %s: invalid skill name %q (lowercase letters, digits and inner hyphens)", man.Name, name)
		}
		if builtins[name] {
			return Entry{}, fmt.Errorf("pack %s cannot replace builtin skill %s", man.Name, name)
		}
		// Every skill is granted memory/<skill>; one named for an engine-owned
		// memory/ entry would be handed that engine state.
		if skill.Reserved(name) {
			return Entry{}, fmt.Errorf("pack %s: skill name %q is reserved for engine state under memory/", man.Name, name)
		}
	}
	cfgPath := filepath.Join(workspace, "aeon.toml")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return Entry{}, err
	}
	own := map[string]bool{}
	for _, name := range skills {
		own[name] = true
	}
	others := knownSkills(workspace, rawCfg)
	text := string(rawCfg)
	var installed []InstalledSkill
	var reserved []string
	for _, name := range skills {
		// An existing workspace skill dir is kept as is (below), so its
		// skill.toml is the one that will run.
		dir := filepath.Join(workspace, "skills", name)
		if _, err := os.Stat(dir); err != nil {
			dir = filepath.Join(root, "skills", name)
		}
		d, err := readSkillDefaults(dir)
		if err != nil {
			return Entry{}, fmt.Errorf("pack %s: skill %s: %w", man.Name, name, err)
		}
		if names := skill.ReservedSecrets(d.Secrets); len(names) > 0 {
			reserved = append(reserved, skill.ReservedSecretsWarning(name, names))
		}
		// An existing block is never rewritten, so a reinstall or upgrade
		// keeps the settings and grants already there (Kept); the install
		// output says so and the operator edits them by hand.
		if hasSkillTable(text, name) {
			installed = append(installed, InstalledSkill{Name: name, Kept: true})
			continue
		}
		if err := checkSkillSettings(man.Name, name, d, opts); err != nil {
			return Entry{}, err
		}
		perm := man.Permissions[name]
		if err := checkPermissionPaths(man.Name, name, perm.Write, own, others); err != nil {
			return Entry{}, err
		}
		inst := InstalledSkill{
			Name:       name,
			WriteScope: firstNonEmpty(d.WriteScope, "own-memory"),
			Role:       firstNonEmpty(d.Role, "worker"),
			Risk:       firstNonEmpty(d.Risk, "low"),
			Model:      firstNonEmpty(d.Model, "small"),
		}
		for _, w := range perm.Write {
			inst.Write = append(inst.Write, path.Clean(strings.TrimSpace(w)))
		}
		text += disabledSkillBlock(name, firstNonEmpty(d.Runtime, "any"), inst)
		installed = append(installed, inst)
	}
	for _, srv := range man.Servers {
		text = appendToolServer(text, srv)
	}
	if text != string(rawCfg) {
		if _, err := config.ParseBytes([]byte(text), workspace); err != nil {
			return Entry{}, fmt.Errorf("pack %s: aeon.toml would not load after install: %w", man.Name, err)
		}
	}
	scan := append(Scan(root), reserved...)
	staged, err := stagePack(workspace, man.Name, root)
	if err != nil {
		return Entry{}, err
	}
	defer os.RemoveAll(staged)
	// Each new skill is copied to a temp dir beside skills/<name> and renamed
	// into place only once every copy is whole, so a copy that fails part way
	// leaves no half skill for the next install to keep as is. An existing
	// skills/<name> is the operator's and is never written or removed here.
	type skillCopy struct {
		i       int
		tmp, to string
	}
	var copies []skillCopy
	defer func() {
		for _, c := range copies {
			_ = os.RemoveAll(c.tmp)
		}
	}()
	for i, name := range skills {
		to := filepath.Join(workspace, "skills", name)
		if keepOut[name] {
			continue
		}
		if _, err := os.Stat(to); err == nil {
			continue
		}
		tmp, err := stageCopy(filepath.Join(workspace, "skills"), name, filepath.Join(root, "skills", name))
		if err != nil {
			return Entry{}, fmt.Errorf("copy skill %s: %w", name, err)
		}
		copies = append(copies, skillCopy{i, tmp, to})
	}
	// placed are dirs this install just created, so taking them out again on a
	// later failure never touches one the operator had.
	var placed []string
	unplace := func() {
		for _, to := range placed {
			_ = os.RemoveAll(to)
		}
	}
	for _, c := range copies {
		if err := os.Rename(c.tmp, c.to); err != nil {
			unplace()
			return Entry{}, fmt.Errorf("copy skill %s: %w", skills[c.i], err)
		}
		placed = append(placed, c.to)
		installed[c.i].DirCopied = true
	}
	restorePack, err := swapPack(staged, filepath.Join(workspace, "packs", man.Name))
	if err != nil {
		unplace()
		return Entry{}, err
	}
	defer os.RemoveAll(staged + ".old")
	// aeon.toml is written last, once the skill dirs and the pack are in
	// place, so a failed install leaves the config as it was.
	if text != string(rawCfg) {
		if err := ledger.WriteFileAtomic(cfgPath, []byte(text), 0o644); err != nil {
			_ = ledger.WriteFileAtomic(cfgPath, rawCfg, 0o644)
			restorePack()
			unplace()
			return Entry{}, err
		}
	}
	ent := Entry{
		Name:         man.Name,
		Version:      man.Version,
		Source:       src,
		Ref:          ref,
		Commit:       commit,
		InstalledAt:  time.Now().UTC().Format(time.RFC3339),
		Skills:       skills,
		Capabilities: man.Capabilities,
		Scan:         scan,
		Installed:    installed,
	}
	lock, err := LoadLock(workspace)
	if err != nil {
		return ent, err
	}
	var prev *Entry
	for i := range lock.Packs {
		if lock.Packs[i].Name == ent.Name {
			prev = &lock.Packs[i]
			break
		}
	}
	// A reinstall finds the dirs and blocks its first install created already in
	// place, so what this install created is added to what the last one owned. A
	// previous entry that never recorded ownership starts recording it here,
	// judged once the way Remove judges such a lock: a skill still the pack's
	// unmodified copy is the pack's, and so is the block of one whose folder is
	// gone.
	ent.Tracked = true
	for i, name := range skills {
		pristine, gone := false, false
		if prev != nil && !prev.Tracked {
			dir := filepath.Join(workspace, "skills", name)
			_, err := os.Lstat(dir)
			gone = os.IsNotExist(err)
			pristine = !gone && sameTree(dir, filepath.Join(root, "skills", name))
		}
		if installed[i].DirCopied || pristine || (prev != nil && slices.Contains(prev.OwnedDirs, name)) {
			ent.OwnedDirs = append(ent.OwnedDirs, name)
		}
		if !installed[i].Kept || pristine || gone || (prev != nil && slices.Contains(prev.OwnedBlocks, name)) {
			ent.OwnedBlocks = append(ent.OwnedBlocks, name)
		}
	}
	replaced := false
	for i, p := range lock.Packs {
		if p.Name == ent.Name {
			lock.Packs[i] = ent
			replaced = true
			break
		}
	}
	if !replaced {
		lock.Packs = append(lock.Packs, ent)
	}
	return ent, saveLock(workspace, lock)
}

// Removed is what Remove actually deleted: the skills whose skills/<name> dir
// went and the ones whose [skills.<name>] block was stripped. A skill the pack
// lists but the operator owns is in neither, so callers commit and report only
// these. Kept lists the pack's own skills whose folder the operator edited
// since install: the folder and its block stay.
type Removed struct {
	Dirs   []string
	Blocks []string
	Kept   []string
}

func Remove(workspace, name string) (Removed, error) {
	// The name becomes a path under packs/, so one that is not a plain name
	// ("..", "a/b") is refused before anything is deleted.
	if !skill.ValidName(name) {
		return Removed{}, fmt.Errorf("invalid pack name %q", name)
	}
	lock, err := LoadLock(workspace)
	if err != nil {
		return Removed{}, err
	}
	var keep []Entry
	var removed *Entry
	for i := range lock.Packs {
		if lock.Packs[i].Name == name {
			removed = &lock.Packs[i]
			continue
		}
		keep = append(keep, lock.Packs[i])
	}
	if removed == nil {
		return Removed{}, fmt.Errorf("pack %s is not installed", name)
	}
	lock.Packs = keep
	if err := saveLock(workspace, lock); err != nil {
		return Removed{}, err
	}
	// What to delete is decided before the pack's own copy is removed, because
	// a lock that did not record ownership is judged against that copy.
	var dropDir, dropBlock, kept []string
	for _, sk := range removed.Skills {
		// A skill name from the lock is a path under skills/ too; one an
		// install could not have written is left alone rather than trusted.
		if builtins[sk] || !skill.ValidName(sk) {
			continue
		}
		if removed.Tracked {
			// Ownership says the install created the folder, not that it is
			// still the pack's copy: an edit since then is the operator's.
			if slices.Contains(removed.OwnedDirs, sk) {
				dir := filepath.Join(workspace, "skills", sk)
				if _, err := os.Lstat(dir); err == nil && !sameTree(dir, filepath.Join(workspace, "packs", name, "skills", sk)) {
					kept = append(kept, sk)
					continue
				}
				dropDir = append(dropDir, sk)
			}
			if slices.Contains(removed.OwnedBlocks, sk) {
				dropBlock = append(dropBlock, sk)
			}
			continue
		}
		// A folder the operator deleted leaves only the block, which goes as
		// it did before ownership was recorded.
		dir := filepath.Join(workspace, "skills", sk)
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			dropBlock = append(dropBlock, sk)
			continue
		}
		if sameTree(dir, filepath.Join(workspace, "packs", name, "skills", sk)) {
			dropDir = append(dropDir, sk)
			dropBlock = append(dropBlock, sk)
		}
	}
	_ = os.RemoveAll(filepath.Join(workspace, "packs", name))
	for _, sk := range dropDir {
		_ = os.RemoveAll(filepath.Join(workspace, "skills", sk))
	}
	res := Removed{Dirs: dropDir, Kept: kept}
	cfgPath := filepath.Join(workspace, "aeon.toml")
	if raw, err := os.ReadFile(cfgPath); err == nil {
		out := string(raw)
		for _, sk := range dropBlock {
			if next := stripSkillSection(out, sk); next != out {
				out = next
				res.Blocks = append(res.Blocks, sk)
			}
		}
		if out != string(raw) {
			if err := ledger.WriteFileAtomic(cfgPath, []byte(out), 0o644); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// copyFS is os.CopyFS; tests swap it to fail a copy part way.
var copyFS = os.CopyFS

// stagePack copies a fetched pack into a temp dir beside packs/<name>, so a
// copy that fails part way leaves the installed pack as it was. The caller
// swaps it in with swapPack and removes it either way.
func stagePack(workspace, name, root string) (string, error) {
	staged, err := stageCopy(filepath.Join(workspace, "packs"), name, root)
	if err != nil {
		return "", fmt.Errorf("copy pack: %w", err)
	}
	return staged, nil
}

// stageCopy copies from (less any .git) into a new hidden temp dir in dir,
// which it makes if missing. The temp dir sits beside the caller's target, on
// the same filesystem, so renaming it into place is atomic. A failed copy
// leaves nothing behind.
func stageCopy(dir, name, from string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	staged, err := os.MkdirTemp(dir, "."+name+".staged-")
	if err != nil {
		return "", err
	}
	// MkdirTemp makes the dir 0700; the rename keeps that mode, so match a
	// plain copy.
	if err := os.Chmod(staged, 0o755); err != nil {
		_ = os.RemoveAll(staged)
		return "", err
	}
	if err := copyFS(staged, noGitFS{os.DirFS(from)}); err != nil {
		_ = os.RemoveAll(staged)
		return "", err
	}
	return staged, nil
}

// swapPack replaces dst with staged. The old dst is moved aside to
// staged+".old" first and put back if the rename fails, so dst is never left
// half written or missing. On success the old copy stays aside for the caller
// to remove once the install is done; restore puts it back instead, for a later
// step that fails.
func swapPack(staged, dst string) (restore func(), err error) {
	old := staged + ".old"
	hadOld := false
	if err := os.Rename(dst, old); err == nil {
		hadOld = true
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("swap pack: %w", err)
	}
	if err := os.Rename(staged, dst); err != nil {
		if hadOld {
			_ = os.Rename(old, dst)
		}
		return nil, fmt.Errorf("swap pack: %w", err)
	}
	return func() {
		_ = os.RemoveAll(dst)
		if hadOld {
			_ = os.Rename(old, dst)
		}
	}, nil
}

// tableHeader matches a TOML table or array-of-tables header line and captures
// its dotted key.
var tableHeader = regexp.MustCompile(`^\s*\[\[?\s*([A-Za-z0-9_.-]+)\s*\]\]?\s*(#.*)?$`)

// skillTableOf reports whether a header key is [skills.<name>] or one of its
// sub-tables ([skills.<name>.permissions], [skills.<name>.review], ...). A
// skill whose name merely starts with <name> is someone else's.
func skillTableOf(key, name string) bool {
	k := "skills." + name
	return key == k || strings.HasPrefix(key, k+".")
}

// skillSection returns the byte range of the [skills.<name>] table in raw,
// from its header line up to the next table header of any kind. Only a real
// header line counts, so the name in a comment, a string or a longer skill
// name does not.
func skillSection(raw, name string) (start, end int, ok bool) {
	start = -1
	off := 0
	for _, line := range strings.SplitAfter(raw, "\n") {
		if m := tableHeader.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
			if start >= 0 {
				return start, off, true
			}
			if m[1] == "skills."+name {
				start = off
			}
		}
		off += len(line)
	}
	if start < 0 {
		return 0, 0, false
	}
	return start, len(raw), true
}

// enabledLine matches a table's enabled key with any spacing and captures its
// value.
var enabledLine = regexp.MustCompile(`(?m)^[ \t]*enabled[ \t]*=[ \t]*(true|false)\b`)

func hasSkillTable(raw, name string) bool {
	for _, line := range strings.Split(raw, "\n") {
		if m := tableHeader.FindStringSubmatch(line); m != nil && skillTableOf(m[1], name) {
			return true
		}
	}
	return false
}

// stripSkillSection removes [skills.<name>] and every [skills.<name>.*]
// sub-table. Leaving a sub-table behind makes a reinstall append a duplicate
// (a config that no longer loads) and leaks its grant to any later skill that
// reuses the name.
func stripSkillSection(raw, name string) string {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	dropping := false
	for _, line := range lines {
		if m := tableHeader.FindStringSubmatch(line); m != nil {
			dropping = skillTableOf(m[1], name)
			if dropping {
				for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
					out = out[:len(out)-1]
				}
			}
		}
		if !dropping {
			out = append(out, line)
		}
	}
	res := strings.Join(out, "\n")
	if strings.HasSuffix(raw, "\n") && !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

// knownSkills names every skill already in the workspace: its skills/ dirs,
// the [skills.*] tables in aeon.toml, and the builtins. A pack may not grant
// itself their own areas.
func knownSkills(workspace string, rawCfg []byte) map[string]bool {
	out := map[string]bool{}
	for b := range builtins {
		out[b] = true
	}
	if names, err := listSkillDirs(filepath.Join(workspace, "skills")); err == nil {
		for _, n := range names {
			out[n] = true
		}
	}
	var f struct {
		Skills map[string]any `toml:"skills"`
	}
	if err := toml.Unmarshal(rawCfg, &f); err == nil {
		for n := range f.Skills {
			out[n] = true
		}
	}
	return out
}

// Scan reports secret-like content in what an install copies. A .git entry is
// never copied (noGitFS), so it is not scanned either.
func Scan(root string) []string {
	var findings []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && path != root && d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if secretRe.Match(raw) {
			findings = append(findings, "secret-like content in "+filepath.ToSlash(rel))
		}
		return nil
	})
	return findings
}

// fetchTimeout bounds every git command one pack fetch runs, so a stalled
// remote fails the install instead of hanging the CLI or the TUI.
var fetchTimeout = 5 * time.Minute

// commitRef matches a full commit SHA (sha1 or sha256), the form the lock
// records and VerifyInstalled passes back as the ref.
var commitRef = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// fetch resolves a pack source to a local dir, with a cleanup for whatever it
// fetched. A git source is cloned into a temp dir and its .git dropped once
// HEAD is read: the pack is installed as plain files, and a nested repo left
// under packs/<name> would be committed as a gitlink instead of its content. A
// git URL may end in #<dir>, the pack's directory inside the repo; an engine
// source (owner/repo@ref#dir) is fetched through FetchEngine. batch is
// InstallOptions.NonInteractive.
func fetch(src, ref string, batch bool) (root, commit string, cleanup func(), err error) {
	cleanup = func() {}
	st, err := os.Stat(src)
	if err == nil && st.IsDir() {
		return src, "", cleanup, nil
	}
	if es, ok := ParseEngineSource(src); ok {
		return fetchEngine(es)
	}
	if err := CheckSourceShape(src); err != nil {
		return "", "", cleanup, err
	}
	url, sub := src, ""
	if RemoteSource(src) {
		url, sub, _ = strings.Cut(src, "#")
	}
	if err := refuseGitOption(url, ref); err != nil {
		return "", "", cleanup, err
	}
	parent, err := os.MkdirTemp("", "aeon-pack-")
	if err != nil {
		return "", "", cleanup, err
	}
	fail := func(err error) (string, string, func(), error) {
		_ = os.RemoveAll(parent)
		return "", "", func() {}, err
	}
	dst := filepath.Join(parent, "src")
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	if commitRef.MatchString(ref) {
		err = fetchCommit(ctx, batch, url, ref, dst)
	} else {
		args := []string{"clone", "--depth", "1"}
		if ref != "" {
			args = append(args, "--branch", ref)
		}
		_, err = runGit(ctx, batch, "", append(args, "--", url, dst)...)
	}
	if err != nil {
		return fail(err)
	}
	head, err := runGit(ctx, batch, dst, "rev-parse", "HEAD")
	if err != nil {
		return fail(err)
	}
	if err := os.RemoveAll(filepath.Join(dst, ".git")); err != nil {
		return fail(err)
	}
	root = dst
	if sub != "" {
		if root, err = subdir(dst, sub, src); err != nil {
			return fail(err)
		}
	}
	return root, head, func() { _ = os.RemoveAll(parent) }, nil
}

// scpHost is git's scp form, [user@]host:path, with the user optional (scpLike
// needs it), the shape of an ssh host alias like gh-work:org/repo. A slash
// before the colon makes it a path, as git reads it.
var scpHost = regexp.MustCompile(`^([\w.-]+@)?[\w.-]+:`)

// driveLetter is a Windows drive (C:\ or C:/): a path, not an ssh host named C.
var driveLetter = regexp.MustCompile(`^[A-Za-z]:([\\/]|$)`)

// CheckSourceShape refuses a source that is neither a git remote nor a path,
// before git is run on it, so a mistyped pack name is not reported as
// "repository 'Research' does not exist". A remote or an existing non-directory
// goes on to git, which owns the error for a clone that really fails. The
// errors carry no "pack install:" prefix: the TUI adds its own.
func CheckSourceShape(src string) error {
	if RemoteSource(src) {
		return nil
	}
	names := make([]string, len(Catalog))
	for i, c := range Catalog {
		names[i] = c.Name
	}
	if strings.HasPrefix(src, ".") || strings.HasPrefix(src, "~") || filepath.IsAbs(src) || driveLetter.MatchString(src) {
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("path %q does not exist", src)
		}
		return nil
	}
	if scpHost.MatchString(src) {
		return nil
	}
	if _, err := os.Stat(src); err == nil {
		return nil
	}
	hint := ""
	for _, n := range names {
		if strings.EqualFold(n, src) {
			hint = fmt.Sprintf("; did you mean %s?", n)
		}
	}
	return fmt.Errorf("%q is not a catalog pack (%s), an existing path or a git url; list the catalog with aeon pack catalog%s", src, strings.Join(names, ", "), hint)
}

// fetchEngine fetches a pack out of an engine source repo.
func fetchEngine(es EngineSource) (root, commit string, cleanup func(), err error) {
	cleanup = func() {}
	name := path.Base(es.Dir)
	if FetchEngine == nil {
		return "", "", cleanup, fmt.Errorf("pack %s is not vendored here and this build cannot fetch it from %s@%s; install it by path or git URL", name, es.Repo, es.Ref)
	}
	dir, commit, err := FetchEngine(context.Background(), es.Repo, es.Ref)
	if err != nil {
		return "", "", cleanup, fmt.Errorf("pack %s is not vendored here and fetching it from %s@%s failed: %v%s; install it by path or git URL (aeon pack install <path to a copy of %s>)", name, es.Repo, es.Ref, err, fetchAuthHint(err), es.Dir)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	if root, err = subdir(dir, es.Dir, es.String()); err != nil {
		cleanup()
		return "", "", func() {}, err
	}
	return root, commit, cleanup, nil
}

// fetchAuthHint names the likely cause when git failed for want of a login:
// the source repo is private, or the URL points at a repo this machine cannot read.
func fetchAuthHint(err error) string {
	msg := strings.ToLower(err.Error())
	for _, m := range []string{"could not read username", "authentication failed", "repository not found", "terminal prompts disabled", "403"} {
		if strings.Contains(msg, m) {
			return "; the source repo is private or needs a login: run gh auth login, or set [actions] source_repo to a repo you can read"
		}
	}
	return ""
}

// subdir is the pack directory sub inside a fetched tree. sub must be a plain
// relative path that stays inside the tree, through symlinks too.
func subdir(tree, sub, src string) (string, error) {
	clean := path.Clean(sub)
	if sub == "" || strings.Contains(sub, "\\") || path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains("/"+clean+"/", "/.git/") {
		return "", fmt.Errorf("pack source %s: %q is not a directory inside the repo", src, sub)
	}
	p := filepath.Join(tree, filepath.FromSlash(clean))
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("pack source %s: no %s in the repo", src, sub)
	}
	base, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, base+string(filepath.Separator)) {
		return "", fmt.Errorf("pack source %s: %s leaves the repo", src, sub)
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return "", fmt.Errorf("pack source %s: %s is not a directory", src, sub)
	}
	return p, nil
}

// fetchCommit checks out one exact commit. git clone --branch takes only a
// branch or tag name, so a pinned SHA is fetched into a fresh repo by object id
// instead. A server that refuses a fetch by id (uploadpack.allowReachableSHA1InWant
// off) gets a full fetch, and the checkout then finds the commit in history.
func fetchCommit(ctx context.Context, batch bool, src, sha, dst string) error {
	initArgs := []string{"init", "-q"}
	if len(sha) == 64 {
		initArgs = append(initArgs, "--object-format=sha256")
	}
	if _, err := runGit(ctx, batch, "", append(initArgs, dst)...); err != nil {
		return err
	}
	if _, err := runGit(ctx, batch, dst, "remote", "add", "origin", "--", src); err != nil {
		return err
	}
	if _, err := runGit(ctx, batch, dst, "fetch", "-q", "--depth", "1", "origin", sha); err != nil {
		if _, ferr := runGit(ctx, batch, dst, "fetch", "-q", "origin"); ferr != nil {
			return err
		}
	}
	// No "--" before the sha: checkout --detach rejects a "--" terminator, which
	// it would read as starting a pathspec. A sha reaching here is a hex commit
	// id (commitRef) and fetch's refuseGitOption refuses any dash-leading ref, so
	// git cannot parse this positional as an option.
	_, err := runGit(ctx, batch, dst, "checkout", "-q", "--detach", sha)
	return err
}

// refuseGitOption rejects a pack source URL or ref that begins with "-". git
// reads such a value as an option rather than a positional, so a crafted
// lock.json source like "--upload-pack=touch /tmp/pwned" would run a command
// when VerifyInstalled re-fetches the pack unattended. clone and remote add
// also put a "--" before the URL; checkout --detach takes no "--", so this
// up-front check is what guards it. A real repo URL or ref never begins "-".
func refuseGitOption(url, ref string) error {
	if strings.HasPrefix(url, "-") {
		return fmt.Errorf("pack source %q begins with a dash; git would read it as an option", url)
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("pack ref %q begins with a dash; git would read it as an option", ref)
	}
	return nil
}

// batchEnv makes git fail instead of asking for anything. GIT_TERMINAL_PROMPT=0
// stops the terminal credential prompt, an empty GIT_ASKPASS (which git reads
// as set) skips any askpass helper, and GCM_INTERACTIVE=never keeps Git
// Credential Manager from opening its own UI. ssh gets BatchMode=yes (no host
// key, passphrase or password prompt) unless the operator already chose an ssh
// command, and SSH_ASKPASS_REQUIRE=never keeps it off any askpass program.
func batchEnv(env []string) []string {
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GCM_INTERACTIVE=never", "SSH_ASKPASS_REQUIRE=never")
	if os.Getenv("GIT_SSH_COMMAND") == "" && os.Getenv("GIT_SSH") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return env
}

// hasTTY reports whether this process has a controlling terminal git could
// prompt on. A var so tests can pin it.
var hasTTY = func() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// gitProcAttr places a fetch's git where the timeout can kill it together with
// its helpers (git-remote-https, ssh), which a kill of git alone would orphan.
// In batch mode git gets its own session: its own process group, and no
// controlling terminal for ssh or a credential helper to open. Otherwise it
// gets its own process group, unless there is a terminal: a process outside
// the terminal's foreground group is stopped (SIGTTIN) the moment it reads a
// prompt answer, so a CLI git that may prompt stays in the foreground group,
// and a timeout there kills git alone, as before. It returns whether git leads
// its own group.
func gitProcAttr(batch bool) (*syscall.SysProcAttr, bool) {
	switch {
	case batch:
		return &syscall.SysProcAttr{Setsid: true}, true
	case !hasTTY():
		return &syscall.SysProcAttr{Setpgid: true}, true
	}
	return nil, false
}

// runGit runs one git command for a pack fetch and returns its trimmed output.
// batch (InstallOptions.NonInteractive) makes it fail rather than prompt (see
// batchEnv and gitProcAttr); without it git may prompt, as an operator at the
// CLI expects. ctx bounds it.
func runGit(ctx context.Context, batch bool, dir string, args ...string) (string, error) {
	cmd := gitsafe.Command(ctx, args...)
	cmd.Dir = dir
	if batch {
		cmd.Env = batchEnv(cmd.Env)
	}
	attr, group := gitProcAttr(batch)
	cmd.SysProcAttr = attr
	if group {
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	// A helper outside git's group can still hold the output pipe after the
	// kill; WaitDelay stops CombinedOutput from waiting on it.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("git %s: timed out after %s", args[0], fetchTimeout)
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return strings.TrimSpace(string(out)), nil
}

func loadManifest(root string) (Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(root, "pack.toml"))
	if err != nil {
		return Manifest{}, fmt.Errorf("pack.toml: %w", err)
	}
	var m Manifest
	if err := toml.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("pack.toml: %w", err)
	}
	if strings.TrimSpace(m.Name) == "" {
		return Manifest{}, fmt.Errorf("pack.toml: missing name")
	}
	// The name is a path under packs/ (the copy, and the RemoveAll on
	// reinstall and remove), so it must be a plain name: ".." would be the
	// workspace itself.
	if !skill.ValidName(m.Name) {
		return Manifest{}, fmt.Errorf("pack.toml: invalid name %q (lowercase letters, digits and inner hyphens)", m.Name)
	}
	if m.Version == "" {
		m.Version = "0.0.0"
	}
	return m, nil
}

// noGitFS hides every .git entry, dir or file, from a pack or skill copy. A
// .git under packs/<name> or skills/<name> would make the workspace record a
// gitlink (mode 160000) there instead of the files.
type noGitFS struct{ fs.FS }

func (f noGitFS) Open(name string) (fs.File, error) {
	for _, seg := range strings.Split(name, "/") {
		if seg == ".git" {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
	}
	return f.FS.Open(name)
}

func (f noGitFS) ReadDir(name string) ([]fs.DirEntry, error) {
	ents, err := fs.ReadDir(f.FS, name)
	out := ents[:0]
	for _, e := range ents {
		if e.Name() != ".git" {
			out = append(out, e)
		}
	}
	return out, err
}

func listSkillDirs(root string) ([]string, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// SetSkillEnabled sets enabled in [skills.<name>] and writes aeon.toml only
// once the edited config parses and reads the skill back with that value.
func SetSkillEnabled(workspace, name, want string) error {
	on := want == "true" || want == "enable" || want == "on"
	path := filepath.Join(workspace, "aeon.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := string(raw)
	start, end, ok := skillSection(text, name)
	if !ok {
		return fmt.Errorf("skill %s is not in aeon.toml", name)
	}
	loc := enabledLine.FindStringSubmatchIndex(text[start:end])
	if loc == nil {
		return fmt.Errorf("skill %s has no enabled line to flip", name)
	}
	val := strconv.FormatBool(on)
	from, to := start+loc[2], start+loc[3]
	if text[from:to] == val {
		return nil
	}
	out := text[:from] + val + text[to:]
	f, err := config.ParseBytes([]byte(out), workspace)
	if err != nil {
		return fmt.Errorf("aeon.toml would not load after setting skill %s enabled = %s: %w", name, val, err)
	}
	if f.Skills[name].Enabled != on {
		return fmt.Errorf("aeon.toml does not read back skill %s enabled = %s; left unchanged", name, val)
	}
	return ledger.WriteFileAtomic(path, []byte(out), 0o644)
}

func appendToolServer(text string, s Server) string {
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Command) == "" {
		return text
	}
	if strings.Contains(text, "[[tools.servers]]") && strings.Contains(text, "name = "+tomlString(s.Name)) {
		return text
	}
	var b strings.Builder
	b.WriteString("\n[[tools.servers]]\n")
	b.WriteString("name = " + tomlString(s.Name) + "\n")
	b.WriteString("command = " + tomlString(s.Command) + "\n")
	if s.Transport != "" {
		b.WriteString("transport = " + tomlString(s.Transport) + "\n")
	}
	if s.Scope != "" {
		b.WriteString("scope = " + tomlString(s.Scope) + "\n")
	}
	if s.Capability != "" {
		b.WriteString("capability = " + tomlString(s.Capability) + "\n")
	}
	if len(s.Args) > 0 {
		quoted := make([]string, 0, len(s.Args))
		for _, a := range s.Args {
			quoted = append(quoted, tomlString(a))
		}
		b.WriteString("args = [" + strings.Join(quoted, ", ") + "]\n")
	}
	return text + b.String()
}

// disabledSkillBlock renders a pack skill's [skills.<name>] block, and its
// [skills.<name>.permissions] grant when there is one. The skill installs
// disabled.
func disabledSkillBlock(name, runtime string, inst InstalledSkill) string {
	block := fmt.Sprintf("\n[skills.%s]\nenabled = false\nruntime = %s\nmodel = %s\nrole = %s\nrisk = %s\nwrite_scope = %s\n",
		name, tomlString(runtime), tomlString(inst.Model), tomlString(inst.Role), tomlString(inst.Risk), tomlString(inst.WriteScope))
	if len(inst.Write) > 0 {
		quoted := make([]string, 0, len(inst.Write))
		for _, w := range inst.Write {
			quoted = append(quoted, tomlString(w))
		}
		block += fmt.Sprintf("\n[skills.%s.permissions]\nwrite = [%s]\n", name, strings.Join(quoted, ", "))
	}
	return block
}

// tomlString quotes s as a TOML basic string. Go's %q is not TOML: it writes
// escapes like \a and \x07 that TOML rejects, so a control character in pack
// content would leave aeon.toml unloadable.
func tomlString(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
