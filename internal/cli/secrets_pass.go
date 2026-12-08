package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/scaffold"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// applySecret sends one value where this instance reads it: daemon.env for
// local runs and, with push, the repo secret.
func applySecret(ctx context.Context, cfg *config.File, repo string, it secrets.Item, value string, push bool, out io.Writer) error {
	if it.Kind == secrets.KindLogin && auth.DurableTokenEnv(it.Note) == it.Name {
		if err := auth.ValidateToken(it.Note, value); err != nil {
			return err
		}
	}
	if err := daemon.MergeEnv(cfg.WorkspaceDir, map[string]string{it.Name: value}); err != nil {
		return err
	}
	where := []string{"daemon.env"}
	if push && repo != "" {
		sc := &sourceCheck{src: strings.TrimSpace(cfg.Actions.SourceRepo), repo: repo, sel: []secrets.Item{it}}
		sc.ok(ctx, it.Secret, value, true, out)
		if err := auth.GHSecretSet(it.Secret, repo, value); err != nil {
			return fmt.Errorf("daemon.env updated, %s not: %w", repo, err)
		}
		where = append(where, repo)
	}
	fmt.Fprintf(out, "%s -> %s\n", it.Secret, strings.Join(where, " and "))
	return nil
}

// askYes asks a yes/no question with a default. Off a terminal it answers yes
// only with --yes, so nothing outward happens unasked.
func askYes(r *bufio.Reader, out io.Writer, q string, def, yes bool) bool {
	if yes {
		return true
	}
	if r == nil {
		return false
	}
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	fmt.Fprintf(out, "%s %s ", q, hint)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(out)
		return false // input ended: no answer is not a yes
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		return def
	case "y", "yes":
		return true
	}
	return false
}

func secretsSet(cfg *config.File, args []string, in *os.File) int {
	const usage = "usage: aeon secrets set NAME [--from pass] [--pass-prefix P] [--repo owner/name] [--no-push] [--store daemon]   (without --from pass the value is read from stdin)"
	name, passPrefix, repoFlag := "", "", ""
	fromPass, noPush, toDaemon := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() (string, bool) {
			if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "--") {
				return v, true
			}
			if i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		switch {
		case a == "--from" || strings.HasPrefix(a, "--from="):
			v, ok := val()
			if !ok || v != secrets.FromPass {
				fmt.Fprintln(os.Stderr, "--from takes pass (without it the value is read from stdin)")
				return 2
			}
			fromPass = true
		case a == "--pass-prefix" || strings.HasPrefix(a, "--pass-prefix="):
			v, ok := val()
			if !ok || !config.PassPathOK(strings.Trim(v, "/")) {
				fmt.Fprintln(os.Stderr, "--pass-prefix needs a pass folder, e.g. api/myinstance")
				return 2
			}
			passPrefix, fromPass = v, true
		case a == "--store" || strings.HasPrefix(a, "--store="):
			v, ok := val()
			if !ok || (v != "daemon" && v != secrets.FromPass) {
				fmt.Fprintln(os.Stderr, "--store takes pass (the default) or daemon")
				return 2
			}
			toDaemon = v == "daemon"
		case a == "--repo" || strings.HasPrefix(a, "--repo="):
			v, ok := val()
			if !ok || !setup.ValidRepoSlug(v) {
				fmt.Fprintln(os.Stderr, "--repo needs owner/name")
				return 2
			}
			repoFlag = v
		case a == "--no-push":
			noPush = true
		case strings.HasPrefix(a, "-") || name != "" || !skill.ValidSecretName(a):
			fmt.Fprintln(os.Stderr, usage)
			return 2
		default:
			name = a
		}
	}
	if name == "" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	it, _ := findItem(items, name)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var value string
	path := secrets.PassPath(cfg, it, passPrefix)
	switch {
	case toDaemon:
		// The old store: daemon.env alone, nothing pushed.
		if fromPass {
			if path == "" {
				fmt.Fprintf(os.Stderr, "no pass entry for %s: map it under [secrets.pass] in aeon.toml or pass --pass-prefix\n", name)
				return 1
			}
			if value, err = secrets.PassShow(ctx, path); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		} else if value, err = readSecretValue(in, name); err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", name, err)
			return 1
		}
		if value == "" {
			fmt.Fprintln(os.Stderr, "empty value; nothing stored")
			return 1
		}
		if err := daemon.MergeEnv(cfg.WorkspaceDir, map[string]string{name: value}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "stored %s in %s (0600, outside the workspace); push it to the repo with: aeon secrets push %s\n", name, daemon.EnvPath(cfg.WorkspaceDir), name)
		return 0
	case path == "":
		fmt.Fprintf(os.Stderr, "no pass folder for this instance: run aeon secrets init (or map %s under [secrets.pass], or --store daemon)\n", name)
		return 1
	case fromPass:
		value, err = secrets.PassShow(ctx, path)
		if errors.Is(err, secrets.ErrNotInPass) {
			fmt.Fprintf(os.Stderr, "pass has no entry %s; store one with: aeon secrets set %s (value on stdin)\n", path, name)
			return 1
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if value == "" {
			fmt.Fprintf(os.Stderr, "pass entry %s is empty; nothing stored\n", path)
			return 1
		}
		fmt.Fprintf(os.Stderr, "read %s from pass %s\n", name, path)
	default:
		if p := secrets.PassProblem(); p != "" {
			fmt.Fprintf(os.Stderr, "%s: run aeon secrets init (or --store daemon)\n", p)
			return 1
		}
		if value, err = readSecretValue(in, name); err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", name, err)
			return 1
		}
		if value == "" {
			fmt.Fprintln(os.Stderr, "empty value; nothing stored")
			return 1
		}
		if err := secrets.PassInsert(ctx, path, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "stored %s in pass %s\n", name, path)
	}
	repo := ""
	if !noPush {
		repo = secretsRepo(cfg, repoFlag)
	}
	if err := applySecret(ctx, cfg, repo, it, value, !noPush, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

// secretsSync sends this instance's pass entries (everything under
// [secrets] pass_prefix plus [secrets.pass]) to daemon.env and the repo.
func secretsSync(cfg *config.File, args []string, out io.Writer) int {
	repoFlag, noPush := "", false
	var names []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--no-push":
			noPush = true
		case a == "--repo" && i+1 < len(args):
			i++
			repoFlag = args[i]
		case strings.HasPrefix(a, "--repo="):
			repoFlag = strings.TrimPrefix(a, "--repo=")
		case !strings.HasPrefix(a, "-") && skill.ValidSecretName(a):
			names = append(names, a)
		default:
			fmt.Fprintln(os.Stderr, "usage: aeon secrets sync [NAMES...] [--repo owner/name] [--no-push]")
			return 2
		}
	}
	if repoFlag != "" && !setup.ValidRepoSlug(repoFlag) {
		fmt.Fprintf(os.Stderr, "--repo %q is not owner/name\n", repoFlag)
		return 2
	}
	repo := ""
	if !noPush {
		if repo = secretsRepo(cfg, repoFlag); repo == "" {
			fmt.Fprintln(out, "no GitHub repo (origin is not one; pass --repo owner/name): updating daemon.env only")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	n, code := syncEntries(ctx, cfg, repo, names, out)
	fmt.Fprintf(out, "synced %d pass entr%s\n", n, map[bool]string{true: "y", false: "ies"}[n == 1])
	return code
}

// syncEntries applies every owned pass entry (only names, when given) and
// returns how many it applied.
func syncEntries(ctx context.Context, cfg *config.File, repo string, names []string, out io.Writer) (int, int) {
	if secrets.Prefix(cfg) == "" && len(cfg.Secrets.Pass) == 0 {
		fmt.Fprintln(out, "no pass folder for this instance: run aeon secrets init")
		return 0, 1
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 0, 1
	}
	owned := secrets.Owned(cfg)
	paths := make([]string, 0, len(owned))
	for p := range owned {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	n, code := 0, 0
	for _, p := range paths {
		name := owned[p]
		if len(names) > 0 && !slices.Contains(names, name) {
			continue
		}
		v, err := secrets.PassShow(ctx, p)
		if errors.Is(err, secrets.ErrNotInPass) {
			continue
		}
		if err == nil && v == "" {
			err = fmt.Errorf("pass entry %s is empty", p)
		}
		if err == nil {
			it, _ := findItem(items, name)
			err = applySecret(ctx, cfg, repo, it, v, repo != "", out)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			code = 1
			continue
		}
		n++
	}
	return n, code
}

// secretsPassHook is what the pass store's post-commit hook runs: it applies
// the entries the commit added or changed to every registered workspace that
// holds them. It never fails the pass command that committed.
func secretsPassHook(args []string) int {
	store := ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--store" && i+1 < len(args):
			i++
			store = args[i]
		case strings.HasPrefix(a, "--store="):
			store = strings.TrimPrefix(a, "--store=")
		}
	}
	if store == "" {
		store = secrets.PassStoreDir()
	}
	// No store (or one without git) has no commit to apply: skip with a
	// note. A git error on a real store is a failure; the installed hook
	// ends in `|| true`, so it never blocks the pass commit.
	if !secrets.PassIsGit(store) {
		fmt.Fprintf(os.Stderr, "aeon: pass hook: no git pass store at %s; nothing to apply\n", store)
		return 0
	}
	changes, err := secrets.Changes(store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aeon: pass hook: %v\n", err)
		return 1
	}
	if len(changes) == 0 {
		return 0
	}
	// The hook runs inside git with pass's environment: point pass at this
	// store and keep git's hook variables away from the workspace repos.
	_ = os.Setenv("PASSWORD_STORE_DIR", store)
	for _, k := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE", "GIT_PREFIX", "GIT_CEILING_DIRECTORIES"} {
		_ = os.Unsetenv(k)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out := &prefixWriter{w: os.Stderr, prefix: "aeon: "}
	for _, ws := range secrets.Workspaces() {
		cfg, err := config.Load(filepath.Join(ws, "aeon.toml"))
		if err != nil {
			continue
		}
		owned := secrets.Owned(cfg)
		var changed []string
		for _, c := range changes {
			name, ok := owned[c.Path]
			if c.Removed {
				if name = removedName(cfg, c.Path); name != "" {
					fmt.Fprintf(out, "%s left pass; %s keeps its copy (gh secret delete %s -R %s)\n", name, orNone(secretsRepo(cfg, "")), name, orNone(secretsRepo(cfg, "")))
				}
				continue
			}
			if ok {
				changed = append(changed, name)
			}
		}
		if len(changed) == 0 {
			continue
		}
		syncEntries(ctx, cfg, secretsRepo(cfg, ""), changed, out)
	}
	return 0
}

// removedName is the secret a removed pass entry held for cfg: its
// [secrets.pass] name, or its name when it sat directly under the prefix.
func removedName(cfg *config.File, path string) string {
	for name, p := range cfg.Secrets.Pass {
		if strings.TrimSpace(p) == path {
			return name
		}
	}
	if pre := secrets.Prefix(cfg); pre != "" {
		if name, ok := strings.CutPrefix(path, pre+"/"); ok && skill.ValidSecretName(name) {
			return name
		}
	}
	return ""
}

func orNone(s string) string {
	if s == "" {
		return "the repo"
	}
	return s
}

// prefixWriter starts each line with prefix.
type prefixWriter struct {
	w      io.Writer
	prefix string
	mid    bool
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	for _, line := range bytes.SplitAfter(b, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		if !p.mid {
			if _, err := io.WriteString(p.w, p.prefix); err != nil {
				return 0, err
			}
		}
		if _, err := p.w.Write(line); err != nil {
			return 0, err
		}
		p.mid = !bytes.HasSuffix(line, []byte("\n"))
	}
	return len(b), nil
}

// secretsInit makes pass this instance's secret store: pass and gpg
// installed, a store with a key and git history, [secrets] pass_prefix set,
// the store's hook sending changes to the repo, existing daemon.env keys
// copied in, and everything synced once.
func secretsInit(cfg *config.File, args []string, in io.Reader, out io.Writer) int {
	prefix := ""
	yes, noHook, noSync := false, false, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--yes" || a == "-y":
			yes = true
		case a == "--no-hook":
			noHook = true
		case a == "--no-sync":
			noSync = true
		case a == "--prefix" && i+1 < len(args):
			i++
			prefix = args[i]
		case strings.HasPrefix(a, "--prefix="):
			prefix = strings.TrimPrefix(a, "--prefix=")
		default:
			fmt.Fprintln(os.Stderr, "usage: aeon secrets init [--prefix P] [--yes] [--no-hook] [--no-sync]")
			return 2
		}
	}
	if prefix = strings.Trim(prefix, "/"); prefix != "" && !config.PassPathOK(prefix) {
		fmt.Fprintf(os.Stderr, "--prefix %q is not a pass folder\n", prefix)
		return 2
	}
	var r *bufio.Reader
	if f, ok := in.(*os.File); !ok || isTTY(f) {
		r = bufio.NewReader(in)
	}
	if err := ensurePassTools(r, out, yes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := secrets.PassStoreDir()
	if _, err := os.Stat(filepath.Join(store, ".gpg-id")); err != nil {
		if err := initPassStore(r, out, yes); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if !secrets.PassIsGit(store) {
		if err := secrets.PassGitInit(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(out, "made %s a git repo (pass git init), so pass records each change\n", store)
	}
	if prefix == "" {
		prefix = secrets.Prefix(cfg)
	}
	if prefix == "" {
		prefix = secrets.DefaultPrefix(cfg.WorkspaceDir)
	}
	if prefix != secrets.Prefix(cfg) {
		if err := setup.SetPassPrefix(cfg.WorkspaceDir, prefix); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fresh, err := config.Load(cfg.Path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg = fresh
		fmt.Fprintf(out, "set [secrets] pass_prefix = %q in aeon.toml: this instance's secrets live in pass under %s/<NAME>\n", prefix, prefix)
	} else {
		fmt.Fprintf(out, "this instance's secrets live in pass under %s/<NAME>\n", prefix)
	}
	if !noHook {
		bin, err := os.Executable()
		if err == nil {
			if real, rerr := filepath.EvalSymlinks(bin); rerr == nil {
				bin = real
			}
		}
		if err := secrets.InstallHook(store, bin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := secrets.Register(cfg.WorkspaceDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintln(out, "pass now sends each change under that folder to this instance's repo and daemon.env")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var move []string
	for _, k := range daemon.EnvFileKeys(cfg.WorkspaceDir) {
		if !skill.ValidSecretName(k) {
			continue
		}
		it, _ := findItem(items, k)
		if p := secrets.PassPath(cfg, it, ""); p != "" && !secrets.PassHas(p) {
			move = append(move, k)
		}
	}
	if len(move) > 0 && askYes(r, out, fmt.Sprintf("copy %d key(s) from daemon.env into pass (%s)?", len(move), strings.Join(move, ", ")), true, yes) {
		for _, k := range move {
			it, _ := findItem(items, k)
			p := secrets.PassPath(cfg, it, "")
			if err := secrets.PassInsert(ctx, p, daemon.EnvFileValue(cfg.WorkspaceDir, k)); err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", k, err)
				continue
			}
			fmt.Fprintf(out, "copied %s into pass %s\n", k, p)
		}
	}
	if noSync {
		return 0
	}
	repo := secretsRepo(cfg, "")
	owned := secrets.OwnedNames(cfg)
	if len(owned) == 0 {
		fmt.Fprintf(out, "pass has no entries for this instance yet; add one with: aeon secrets set NAME\n")
		return 0
	}
	target := "daemon.env"
	if repo != "" {
		target += " and " + repo
	}
	if !askYes(r, out, fmt.Sprintf("send %d pass entr%s (%s) to %s now?", len(owned), map[bool]string{true: "y", false: "ies"}[len(owned) == 1], strings.Join(owned, ", "), target), true, yes) {
		fmt.Fprintln(out, "not sent; run aeon secrets sync when ready")
		return 0
	}
	_, code := syncEntries(ctx, cfg, repo, nil, out)
	return code
}

// ensurePassTools installs pass and gnupg with Homebrew when one is missing
// (macOS), else says how.
func ensurePassTools(r *bufio.Reader, out io.Writer, yes bool) error {
	var missing []string
	for _, t := range []string{"pass", "gpg"} {
		if _, err := exec.LookPath(t); err != nil {
			missing = append(missing, t)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	brew, err := exec.LookPath("brew")
	if err != nil || runtime.GOOS != "darwin" {
		return fmt.Errorf("%s not installed: install pass and gnupg with your package manager (e.g. sudo apt install pass gnupg), then rerun aeon secrets init", strings.Join(missing, " and "))
	}
	pkgs := []string{"pass", "gnupg", "pinentry-mac"}
	if !askYes(r, out, "install "+strings.Join(pkgs, ", ")+" with Homebrew?", true, yes) {
		return fmt.Errorf("pass is needed: brew install %s, then rerun aeon secrets init", strings.Join(pkgs, " "))
	}
	cmd := exec.Command(brew, append([]string{"install"}, pkgs...)...)
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("brew install %s: %v", strings.Join(pkgs, " "), err)
	}
	return nil
}

var fprLine = regexp.MustCompile(`(?m)^fpr:+([0-9A-F]{40,64}):`)

// firstSecretKey is the fingerprint of the first gpg secret key, or "".
func firstSecretKey() string {
	raw, err := exec.Command("gpg", "--list-secret-keys", "--with-colons").Output()
	if err != nil {
		return ""
	}
	if m := fprLine.FindSubmatch(raw); m != nil {
		return string(m[1])
	}
	return ""
}

// initPassStore gives the store a key: the first gpg secret key, or a new
// one made here (gpg asks for its passphrase).
func initPassStore(r *bufio.Reader, out io.Writer, yes bool) error {
	key := firstSecretKey()
	if key == "" {
		if r == nil {
			return errors.New("no gpg key for pass: create one with gpg --quick-generate-key \"Your Name <you@example.com>\", then rerun aeon secrets init")
		}
		if !askYes(r, out, "pass needs a gpg key and there is none; create one now (gpg asks for a passphrase)?", true, yes) {
			return errors.New("no gpg key for pass: create one with gpg --quick-generate-key, then rerun aeon secrets init")
		}
		uid := "Aeon Next"
		if email := gitConfig("user.email"); email != "" {
			name := gitConfig("user.name")
			if name == "" {
				name = "Aeon Next"
			}
			uid = name + " <" + email + ">"
		}
		cmd := exec.Command("gpg", "--quick-generate-key", uid, "default", "default", "never")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("gpg --quick-generate-key: %v", err)
		}
		if key = firstSecretKey(); key == "" {
			return errors.New("gpg made no key")
		}
	}
	cmd := exec.Command("pass", "init", key)
	cmd.Env = append(os.Environ(), secrets.HookEnv+"=off")
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pass init: %v: %s", err, strings.TrimSpace(buf.String()))
	}
	fmt.Fprintf(out, "made a pass store at %s for gpg key %s\n", secrets.PassStoreDir(), key)
	return nil
}

func gitConfig(key string) string {
	raw, err := exec.Command("git", "config", "--global", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// verifyRow is one line of `secrets verify`.
type verifyRow struct {
	Name    string `json:"name"`
	Here    string `json:"here"`
	Verdict string `json:"result"`
}

var runURL = regexp.MustCompile(`/actions/runs/(\d+)`)

// secretsVerify compares this machine's values with the repo's secrets by
// fingerprint: it dispatches the verify workflow with a one-time key and
// reads the fingerprints from its log.
func secretsVerify(cfg *config.File, args []string, out io.Writer) int {
	repoFlag, fix, asJSON := "", false, false
	var names []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--fix":
			fix = true
		case a == "--json":
			asJSON = true
		case a == "--repo" && i+1 < len(args):
			i++
			repoFlag = args[i]
		case strings.HasPrefix(a, "--repo="):
			repoFlag = strings.TrimPrefix(a, "--repo=")
		case !strings.HasPrefix(a, "-") && skill.ValidSecretName(a):
			names = append(names, a)
		default:
			fmt.Fprintln(os.Stderr, "usage: aeon secrets verify [NAMES...] [--repo owner/name] [--fix] [--json]")
			return 2
		}
	}
	if repoFlag != "" && !setup.ValidRepoSlug(repoFlag) {
		fmt.Fprintf(os.Stderr, "--repo %q is not owner/name\n", repoFlag)
		return 2
	}
	repo := secretsRepo(cfg, repoFlag)
	if repo == "" {
		fmt.Fprintln(os.Stderr, "no GitHub repo: pass --repo owner/name (origin is not a GitHub repo)")
		return 1
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(names) == 0 {
		for _, it := range items {
			if it.Actions {
				names = appendUnique(names, it.Secret)
			}
		}
		for _, n := range secrets.OwnedNames(cfg) {
			it, _ := findItem(items, n)
			names = appendUnique(names, it.Secret)
		}
		sort.Strings(names)
	}
	if len(names) == 0 {
		fmt.Fprintln(out, "nothing to verify: no secret is needed on Actions and pass holds none for this instance")
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	sources := []string{secrets.FromPass, secrets.FromEnv, secrets.FromDaemon}
	local := map[string]string{}
	here := map[string]string{}
	byName := map[string]secrets.Item{}
	anyLocal := false
	for _, n := range names {
		it, _ := findItem(items, n)
		byName[n] = it
		v, src, _, err := secrets.Lookup(ctx, cfg, cfg.WorkspaceDir, it, sources, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", n, err)
		}
		local[n], here[n] = v, src
		anyLocal = anyLocal || v != ""
	}
	// A verify run only compares fingerprints: with no value here there is
	// nothing to compare, so it would spend a workflow run to say so.
	if !anyLocal {
		fmt.Fprintf(os.Stderr, "nothing to compare: no value here for %s (looked in pass, the environment and daemon.env); set one first, or see which exist on GitHub with aeon secrets status\n", strings.Join(names, ", "))
		return 1
	}
	if wrote, err := scaffold.EnsureSecretsWorkflow(cfg.WorkspaceDir); err == nil && wrote {
		fmt.Fprintf(out, "wrote %s: commit and push it, then rerun aeon secrets verify\n", scaffold.SecretsWorkflowPath(cfg.WorkspaceDir))
		return 1
	}
	var rows []verifyRow
	code := 0
	for start := 0; start < len(names); start += secrets.VerifySlots {
		chunk := names[start:min(start+secrets.VerifySlots, len(names))]
		nonce, err := secrets.NewNonce()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		remote, err := runVerify(ctx, repo, nonce, chunk, out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, n := range chunk {
			r, ok := remote[n]
			v := secrets.Compare(nonce, local[n], r, ok)
			if fix && local[n] != "" && (v == secrets.VerdictDifferent || v == secrets.VerdictMissingRepo) {
				if err := applySecret(ctx, cfg, repo, byName[n], local[n], true, io.Discard); err != nil {
					fmt.Fprintf(os.Stderr, "%s: %v\n", n, err)
					v = secrets.VerdictFixFailed
				} else {
					v = secrets.VerdictFixed
				}
			}
			if v == secrets.VerdictMissingBoth && byName[n].Optional {
				continue // an optional key nobody set is not news
			}
			switch v {
			case secrets.VerdictDifferent, secrets.VerdictFixFailed, secrets.VerdictNotReported:
				code = 1
			case secrets.VerdictMissingRepo:
				if !byName[n].Optional {
					code = 1
				}
			}
			src := here[n]
			if src == "" {
				src = "-"
			}
			rows = append(rows, verifyRow{Name: n, Here: src, Verdict: v})
		}
	}
	if asJSON {
		b, _ := json.MarshalIndent(struct {
			Repo    string      `json:"repo"`
			OK      bool        `json:"ok"`
			Secrets []verifyRow `json:"secrets"`
		}{repo, code == 0, rows}, "", "  ")
		fmt.Fprintln(out, string(b))
		return code
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintf(tw, "NAME\tHERE\tGITHUB %s\n", repo)
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Name, r.Here, r.Verdict)
	}
	tw.Flush()
	fmt.Fprintln(out, "Compared by one-time fingerprints; no value left either side.")
	if code != 0 && !fix {
		fmt.Fprintln(out, "fix: aeon secrets verify --fix pushes this machine's value over each DIFFERENT or missing one")
	}
	return code
}

// runVerify dispatches one verify run for names and returns what it
// reported.
func runVerify(ctx context.Context, repo, nonce string, names []string, out io.Writer) (map[string]secrets.Remote, error) {
	gh := func(args ...string) ([]byte, error) {
		cctx, cancel := context.WithTimeout(ctx, ghTimeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, "gh", args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if err != nil {
			return stdout.Bytes(), fmt.Errorf("gh %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return append(stdout.Bytes(), stderr.Bytes()...), nil
	}
	started := time.Now()
	raw, err := gh("workflow", "run", secrets.VerifyWorkflow, "-R", repo, "-f", "nonce="+nonce, "-f", "names="+secrets.VerifyNames(names))
	if err != nil {
		if strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "could not find") {
			return nil, fmt.Errorf("%s has no %s on its default branch: commit and push .github/workflows/%s (aeon update ships it), then rerun", repo, secrets.VerifyWorkflow, secrets.VerifyWorkflow)
		}
		return nil, err
	}
	id := ""
	if m := runURL.FindSubmatch(raw); m != nil {
		id = string(m[1])
	}
	for id == "" && time.Since(started) < time.Minute {
		time.Sleep(2 * time.Second)
		list, err := gh("run", "list", "-R", repo, "-w", secrets.VerifyWorkflow, "-L", "20", "--json", "databaseId,displayTitle")
		if err != nil {
			continue
		}
		var runs []struct {
			ID    int64  `json:"databaseId"`
			Title string `json:"displayTitle"`
		}
		if json.Unmarshal(list, &runs) == nil {
			for _, r := range runs {
				if r.Title == "verify secrets "+nonce {
					id = fmt.Sprint(r.ID)
				}
			}
		}
	}
	if id == "" {
		return nil, fmt.Errorf("the verify run on %s did not show up", repo)
	}
	fmt.Fprintf(out, "checking %d secret(s) on %s: https://github.com/%s/actions/runs/%s\n", len(names), repo, repo, id)
	for {
		raw, err := gh("run", "view", id, "-R", repo, "--json", "status,conclusion")
		if err == nil {
			var st struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			}
			if json.Unmarshal(raw, &st) == nil && st.Status == "completed" {
				if st.Conclusion != "success" {
					return nil, fmt.Errorf("the verify run ended %s: https://github.com/%s/actions/runs/%s", st.Conclusion, repo, id)
				}
				break
			}
		}
		if time.Since(started) > 5*time.Minute {
			return nil, fmt.Errorf("the verify run did not finish in 5 minutes: https://github.com/%s/actions/runs/%s", repo, id)
		}
		time.Sleep(3 * time.Second)
	}
	var log []byte
	for tries := 0; tries < 5; tries++ {
		if log, err = gh("run", "view", id, "-R", repo, "--log"); err == nil && bytes.Contains(log, []byte("aeon-fp ")) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if err != nil {
		return nil, err
	}
	return secrets.ParseVerifyLog(string(log)), nil
}
