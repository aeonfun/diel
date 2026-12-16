package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/pack"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/update"
	"github.com/aeonfun/diel/internal/version"
)

const updateUsage = `usage: diel update [--to <version>] [--pr | --here] [--dry-run] [--yes] [--no-packs]
       diel update check [--json] [--quiet] [--auto]
       diel update continue | abort | rollback
       diel update migrate [--dry-run]   (an Aeon Next or MiniAeon instance: move it to today's names first)`

// cmdUpdate is `diel update`: look at what the workspace's channel offers
// and bring the engine, the engine-owned files, diel.toml and the packs up to
// it, as a pull request when origin is on GitHub, else as a commit here.
func cmdUpdate(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "check":
			return cmdUpdateCheck(args[1:])
		case "apply":
			return cmdUpdateApply(args[1:])
		case "verify":
			cfg, err := loadCfg()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Printf("ok: %s reads %s\n", version.Short(), cfg.Path)
			return 0
		case "migrate":
			return cmdUpdateMigrate(args[1:])
		case "continue", "abort", "rollback":
			cfg, err := loadCfg()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			return underRunLock(cfg.WorkspaceDir, "update "+args[0], 1, func() int { return updateFinish(cfg, args[0]) })
		case "-h", "--help", "help":
			fmt.Println(updateUsage)
			return 0
		}
	}
	var to, mode string
	var dry, yes, noPacks bool
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--to":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--to needs a version")
				return 2
			}
			i++
			to = args[i]
		case "--pr", "--here":
			m := update.ModePR
			if a == "--here" {
				m = update.ModeHere
			}
			if mode != "" && mode != m {
				fmt.Fprintf(os.Stderr, "--pr and --here conflict\n%s\n", updateUsage)
				return 2
			}
			mode = m
		case "--dry-run":
			dry = true
		case "--yes", "-y":
			yes = true
		case "--no-packs":
			noPacks = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n%s\n", a, updateUsage)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ws := cfg.WorkspaceDir
	if found := update.Legacy(ws, cfg); len(found) > 0 {
		fmt.Fprintln(os.Stderr, update.LegacyAdvice(found))
		return 1
	}
	if msg := update.PinMismatch(ws, cfg); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		return 1
	}
	if p, ok := update.LoadPending(ws); ok {
		fmt.Fprintf(os.Stderr, "the update to %s is waiting on conflicts in %s: fix them, then run `diel update continue` (or `diel update abort`)\n", update.Display(p.To), strings.Join(p.Conflicts, ", "))
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	gh := update.NewGitHub()
	st := update.Check(ctx, ws, cfg, gh, time.Now())
	_ = update.SaveCache(ws, st)
	if st.SelfSource {
		fmt.Println("this workspace is the engine's own source: update it with git pull")
		return 0
	}
	target := st.Latest
	if to != "" {
		target, err = resolveTarget(ctx, gh, st.Repo, to)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	} else if st.Error != "" {
		fmt.Fprintf(os.Stderr, "update check: %s\n", st.Error)
		return 1
	}
	if target == "" {
		fmt.Fprintf(os.Stderr, "%s has no release on the stable channel yet: pass --to <version>, or set [update] channel = \"edge\" to follow the newest commit\n", st.Repo)
		return 1
	}
	lock, _, _ := update.ReadLock(ws)
	engineDue := target != st.Current || st.CurrentFrom == "unpinned" || lock.Version != target
	if to == "" && st.PastLatest {
		// The channel's newest release is older than the commit this
		// workspace runs; only an explicit --to goes back to it.
		engineDue = false
	}
	packsDue := !noPacks && len(st.PacksBehind()) > 0
	self, selfLine := selfBinaryBehind(target)
	selfDue := selfLine != ""
	if !engineDue && !packsDue && !selfDue {
		fmt.Printf("up to date: %s (%s channel)\n", update.Display(st.Current), st.Channel)
		return 0
	}
	if mode == "" {
		mode = update.AutoMode(ws)
	}
	fmt.Printf("Diel update (%s channel, %s)\n", st.Channel, st.Repo)
	fmt.Printf("  now:  %s\n", update.NowLabel(st.Current, lock))
	downgrade := engineDue && update.IsTag(target) && update.IsTag(st.Current) && update.Compare(target, st.Current) < 0
	if downgrade {
		fmt.Printf("  older: %s (a downgrade from %s)", update.Display(target), update.Display(st.Current))
		fmt.Println()
	} else if engineDue {
		fmt.Printf("  new:  %s", update.Display(target))
		if st.LatestURL != "" && target == st.Latest {
			fmt.Printf("  %s", st.LatestURL)
		}
		fmt.Println()
		if st.Notes != "" && target == st.Latest {
			for _, l := range strings.Split(st.Notes, "\n") {
				fmt.Println("        " + l)
			}
		}
	}
	if packsDue {
		fmt.Printf("  packs: %s\n", strings.Join(st.PacksBehind(), ", "))
	}
	if engineDue || packsDue {
		if mode == update.ModePR {
			fmt.Println("  lands as: a pull request (origin is on GitHub; --here commits in this checkout)")
		} else {
			fmt.Println("  lands as: a commit in this checkout")
		}
	}
	if selfDue {
		fmt.Println("  " + selfLine)
	}
	if downgrade && !dry {
		fmt.Printf("  note: %s is older than %s, so this is a downgrade (`diel update rollback` undoes it)\n", update.Display(target), update.Display(st.Current))
	}
	if !dry && !yes {
		if !stdinIsTTY() {
			fmt.Fprintln(os.Stderr, "not a terminal: pass --yes to apply")
			return 1
		}
		fmt.Print("Go ahead? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Println("nothing changed")
			return 0
		}
	}
	return underRunLock(ws, "update", 1, func() int {
		if !engineDue && !packsDue {
			// The workspace is current; only this machine's binary is behind.
			bin, src, err := update.Obtain(ctx, gh, st.Repo, target, filepath.Join(ws, ".diel", "update"), os.Stdout)
			if src != "" {
				defer os.RemoveAll(src)
			}
			if err == nil && !dry {
				_, err = update.SwapEngines(ws, bin, version.Tag(), target, "", self, os.Stdout)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			return 0
		}
		rep, err := update.Run(ctx, update.RunOptions{
			WS: ws, Repo: st.Repo, Channel: st.Channel, From: st.Current, To: target,
			Mode: mode, DryRun: dry, NoPacks: noPacks, Out: os.Stdout, GitHub: gh,
		})
		// A dry run that failed has nothing to report: "nothing would change"
		// before the error would read as a clean check.
		if err == nil || !dry || update.Summary(rep) != "" {
			printReport(rep, dry, ws)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		return updateExit(rep, err)
	})
}

// updateExit is an update's exit code: 1 when it failed, and when it stopped
// on conflicts too (the files hold conflict markers until `diel update
// continue`), so `diel update --here && git push` does not push them.
func updateExit(rep update.Report, err error) int {
	if err != nil || rep.Pending {
		return 1
	}
	return 0
}

// cmdUpdateMigrate is `diel update migrate`: a MiniAeon-era workspace gets
// today's names (lock, launcher, workflows, diel.toml source and channel,
// pass names), committed in one commit, so `diel update` can then bring it to
// the current templates.
func cmdUpdateMigrate(args []string) int {
	dry := false
	for _, a := range args {
		switch a {
		case "--dry-run":
			dry = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n%s\n", a, updateUsage)
			return 2
		}
	}
	var ws string
	if cfg, err := loadCfg(); err == nil {
		ws = cfg.WorkspaceDir
	} else {
		// An Aeon Next instance has only aeon.toml, which loadCfg does not read.
		wd, _ := os.Getwd()
		legacy, ok := update.LegacyWorkspace(wd)
		if !ok {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		ws = legacy
	}
	return underRunLock(ws, "update migrate", 1, func() int {
		if !dry {
			if err := update.RefuseDirty(ws); err != nil {
				fmt.Fprintln(os.Stderr, "migrate: "+err.Error())
				return 1
			}
		}
		rep, err := update.Migrate(ws, dry)
		if err != nil {
			// Migrate changes nothing (or puts it all back) when it fails.
			fmt.Fprintln(os.Stderr, "migrate:", err)
			return 1
		}
		update.PrintMigrate(os.Stdout, rep, dry)
		return 0
	})
}

// resolveTarget turns --to into a tag or commit: a tag or full sha is taken
// as is, anything else (a branch, a short sha) is looked up.
func resolveTarget(ctx context.Context, gh update.GitHub, repo, to string) (string, error) {
	if update.IsTag(to) || update.IsSHA(to) {
		return to, nil
	}
	sha, err := gh.Commit(ctx, repo, to)
	if err != nil {
		return "", fmt.Errorf("--to %s: %w", to, err)
	}
	return sha, nil
}

func printReport(rep update.Report, dry bool, ws string) {
	if s := update.Summary(rep); s != "" {
		if dry {
			fmt.Println("would change:")
		}
		fmt.Print(s)
	} else if dry {
		fmt.Println("nothing would change in the workspace")
	}
	switch {
	case rep.PR != "":
		fmt.Printf("update PR: %s\n", rep.PR)
		if len(rep.Conflicts) > 0 {
			fmt.Println("it is a draft: settle the conflicts on the branch, then mark it ready and merge")
		} else {
			fmt.Println("merge it to move the engine; after merging, `diel update` again updates this machine's binary if it is a release install")
		}
	case rep.Pending:
		fmt.Printf("conflicts in %s: fix the <<<<<<< sections, then run `diel update continue` (or `diel update abort`)\n", strings.Join(rep.Conflicts, ", "))
	case rep.Committed:
		fmt.Println(committedHint(rep, ws))
	}
}

func updateFinish(cfg *config.File, sub string) int {
	ws := cfg.WorkspaceDir
	ctx, stop := interruptible()
	defer stop()
	switch sub {
	case "continue":
		rep, err := update.Continue(ctx, ws, update.NewGitHub(), os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printReport(rep, false, ws)
		return 0
	case "abort":
		if err := update.Abort(ws); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("update dropped; the files are back as they were")
		return 0
	}
	reverted, err := update.Rollback(ws, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if reverted != "" {
		fmt.Println("rolled back; the revert goes out with the next sync (`diel sync`)")
	}
	return 0
}

func cmdUpdateCheck(args []string) int {
	asJSON, quiet, auto := false, false, false
	for _, a := range args {
		switch a {
		case "--auto":
			// The workflow's scheduled check: off when [update] check = false.
			auto = true
		case "--json":
			asJSON = true
		case "--quiet", "-q":
			quiet = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n%s\n", a, updateUsage)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if auto && (!cfg.UpdateCheck() || update.AutoCheckOff()) {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st := update.Check(ctx, cfg.WorkspaceDir, cfg, update.NewGitHub(), time.Now())
	_ = update.SaveCache(cfg.WorkspaceDir, st)
	if asJSON {
		raw, _ := json.MarshalIndent(st, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	if st.Error != "" {
		fmt.Fprintf(os.Stderr, "update check: %s\n", st.Error)
		if quiet {
			return 0
		}
		return 1
	}
	writeCheck(os.Stdout, st, quiet)
	return 0
}

// writeCheck prints an update check's result. A workspace already on the
// newest release can still run on an older binary on this machine (an update
// PR merged elsewhere), so that is reported the same way `update --dry-run`
// reports it, instead of "up to date".
func writeCheck(w io.Writer, st update.Status, quiet bool) {
	selfLine := ""
	if !st.SelfSource && !st.PastLatest {
		_, selfLine = selfBinaryBehind(st.Latest)
	}
	switch {
	case st.SelfSource:
		fmt.Fprintln(w, "this workspace is the engine's own source: update it with git pull")
	case st.Pending():
		fmt.Fprintln(w, st.Summary())
		if st.LatestURL != "" && st.Behind {
			fmt.Fprintln(w, st.LatestURL)
		}
		if selfLine != "" {
			fmt.Fprintln(w, selfLine)
		}
		fmt.Fprintln(w, "run `diel update` to apply")
	case selfLine != "":
		fmt.Fprintf(w, "workspace up to date: %s (%s channel)\n", update.Display(st.Current), st.Channel)
		fmt.Fprintln(w, selfLine)
		fmt.Fprintln(w, "run `diel update` to update it")
	case !quiet:
		fmt.Fprintf(w, "up to date: %s (%s channel)\n", update.Display(st.Current), st.Channel)
	}
	if st.CurrentFrom == "unpinned" && !quiet {
		fmt.Fprintln(w, "note: [actions] source_ref pins no version, so every Actions run builds the newest commit; `diel update` pins it")
	}
}

// selfBinary is this machine's release binary (empty when it is not a
// release install the updater may replace) and the tag it was built as. A
// seam for tests.
var selfBinary = func() (path, tag string) {
	return update.SelfTarget(version.IsRelease()), version.Tag()
}

// selfBinaryBehind returns this machine's release binary and the line saying
// it moves to target, or "" for the line when it is already there, is not a
// release install, or target is not a release tag.
func selfBinaryBehind(target string) (self, line string) {
	self, tag := selfBinary()
	if self == "" || !update.IsTag(target) || tag == target {
		return self, ""
	}
	return self, fmt.Sprintf("this machine's binary: %s -> %s (%s)", update.Display(tag), update.Display(target), self)
}

// cmdUpdateApply is the second half of an update, run by the engine being
// updated to. It reads diel.toml raw (an older version would not load) and
// hands its report back through --report.
func cmdUpdateApply(args []string) int {
	o := update.ApplyOptions{Out: os.Stdout}
	report := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch a {
		case "--protocol":
			fmt.Println(update.Protocol)
			return 0
		case "--from":
			o.From = val()
		case "--to":
			o.To = val()
		case "--repo":
			o.Repo = val()
		case "--channel":
			o.Channel = val()
		case "--mode":
			o.Mode = val()
		case "--source":
			o.SourceDir = val()
		case "--report":
			report = val()
		case "--dry-run":
			o.DryRun = true
		case "--no-packs":
			o.NoPacks = true
		default:
			fmt.Fprintf(os.Stderr, "update apply: unknown flag %s\n", a)
			return 2
		}
	}
	if o.To == "" || o.Repo == "" {
		fmt.Fprintln(os.Stderr, "update apply: --to and --repo are required")
		return 2
	}
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	path, err := config.Find(wd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	o.WS = filepath.Dir(path)
	rep, err := update.Apply(context.Background(), o)
	if report != "" {
		if werr := update.WriteReport(report, rep); werr != nil && err == nil {
			err = werr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err)
		return 1
	}
	return 0
}

// packUpdate is `diel pack update [name] [--dry-run]`: packs alone, in
// place, for the operator to review and commit like an install.
func packUpdate(cfg *config.File, args []string) int {
	dry := false
	var names []string
	for _, a := range args {
		if a == "--dry-run" {
			dry = true
		} else {
			names = append(names, a)
		}
	}
	lock, err := pack.LoadLock(cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(names) == 0 {
		for _, p := range lock.Packs {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		fmt.Println("no packs installed")
		return 0
	}
	// A pack fetched from the engine source follows the engine this workspace
	// pins now.
	repo, ref := pack.EnginePin(cfg.WorkspaceDir)
	rc := 0
	for _, n := range names {
		res, err := pack.Update(context.Background(), cfg.WorkspaceDir, n, pack.UpdateOptions{DryRun: dry, EngineRepo: repo, EngineRef: ref})
		if err != nil {
			if msg := err.Error(); strings.HasPrefix(msg, "pack "+n+":") {
				fmt.Fprintln(os.Stderr, msg)
			} else {
				fmt.Fprintf(os.Stderr, "pack %s: %s\n", n, msg)
			}
			rc = 1
			continue
		}
		if !res.Changed {
			fmt.Printf("pack %s: up to date\n", n)
			continue
		}
		verb := "updated"
		if dry {
			verb = "would update"
		}
		fmt.Printf("pack %s: %s %s -> %s\n", n, verb, shortRef(res.From), shortRef(res.To))
		for _, f := range res.Files {
			fmt.Printf("  %-12s %s\n", f.Action, f.Path)
		}
		for _, s := range res.NewSkills {
			fmt.Printf("  new skill    skills/%s (disabled)\n", s)
		}
		for _, note := range res.Notes {
			fmt.Printf("  note: %s\n", note)
		}
		if len(res.Conflicts) > 0 {
			fmt.Printf("  conflicts: fix the <<<<<<< sections in %s before committing\n", strings.Join(res.Conflicts, ", "))
		}
	}
	return rc
}

func shortRef(c string) string {
	if update.IsSHA(c) {
		return c[:7]
	}
	if c == "" {
		return "local"
	}
	return c
}

var _ = merge3.Hash

// hasEngineSource reports whether ws is a checkout of the engine itself.
func hasEngineSource(ws string) bool {
	st, err := os.Stat(filepath.Join(ws, "cmd", "diel"))
	return err == nil && st.IsDir()
}

// initUpdateLock records the files init wrote as this engine's shipped copies,
// so the first update has its merge base. It also pins the engine Actions
// builds to this build's release, so a pushed workspace builds a real engine.
// A source build pins the same way unless the workspace holds the engine
// source itself (cmd/diel), the one case the "self" pin builds. An
// existing lock is kept unless --force rewrote the files.
func initUpdateLock(dir string, force bool) error {
	ws, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if _, ok, _ := update.ReadLock(ws); ok && !force {
		return nil
	}
	cfg, err := config.Load(filepath.Join(ws, "diel.toml"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Actions.SourceRepo) == "" && (version.IsRelease() || !hasEngineSource(ws)) {
		if err := setup.SetActionsSource(ws, update.DefaultRepo, version.Tag()); err != nil {
			return err
		}
		if cfg, err = config.Load(filepath.Join(ws, "diel.toml")); err != nil {
			return err
		}
	}
	if err := update.InitLock(ws, cfg); err != nil {
		return err
	}
	// After the lock, so it keeps the template as shipped: the pin is the
	// operator's, like the skill-secrets block.
	_, err = setup.SyncEnginePin(ws, setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef))
	return err
}

// committedHint is the next step after an update committed in this checkout:
// with origin on GitHub, Actions runs what the default branch pins, so the
// commit has to reach it (a branch and pull request, as `diel update` without
// --here makes, or a push); elsewhere the next sync carries it.
func committedHint(rep update.Report, ws string) string {
	done := "committed " + update.UpdateCommitPrefix + update.Display(rep.To)
	if update.AutoMode(ws) == update.ModePR {
		return done + "; origin is on GitHub, so push it for Actions to run it: on a branch with a pull request (`git push -u origin HEAD`, then `gh pr create`), or straight to the default branch"
	}
	return done + "; it goes out with the next sync (`diel sync`)"
}
