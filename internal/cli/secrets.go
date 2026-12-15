package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/skill"
	"github.com/aeonfun/diel/internal/update"
	"github.com/charmbracelet/x/term"
)

const secretsUsage = "usage: diel secrets status|init|set|sync|verify|push|workflow|pass-hook (see diel help)"

// ghTimeout bounds each gh call the secrets commands make.
const ghTimeout = 20 * time.Second

func cmdSecrets(args []string) int {
	// Flags with no subcommand ("secrets --json") belong to status.
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		args = append([]string{"status"}, args...)
	}
	if args[0] == "pass-hook" {
		return secretsPassHook(args[1:])
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch args[0] {
	case "status":
		return secretsStatus(cfg, args[1:], os.Stdout)
	case "push":
		return secretsPush(cfg, args[1:], os.Stdin, os.Stdout)
	case "set":
		return secretsSet(cfg, args[1:], os.Stdin)
	case "init":
		return secretsInit(cfg, args[1:], os.Stdin, os.Stdout)
	case "sync":
		return secretsSync(cfg, args[1:], os.Stdout)
	case "verify":
		return secretsVerify(cfg, args[1:], os.Stdout)
	case "workflow":
		return secretsWorkflow(cfg, args[1:], os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, secretsUsage)
		return 2
	}
}

// secretsRepo is the --repo value, else origin when it is a GitHub repo.
func secretsRepo(cfg *config.File, flag string) string {
	if flag != "" {
		return flag
	}
	if r := gitpub.OriginRepo(cfg.WorkspaceDir); setup.ValidRepoSlug(r) && strings.Contains(gitpub.OriginURL(cfg.WorkspaceDir), "github.com") {
		return r
	}
	return ""
}

// loadWorkflow parses the instance workflow, or nil when there is none.
func loadWorkflow(ws string) *secrets.Workflow {
	raw, err := os.ReadFile(secrets.WorkflowPath(ws))
	if err != nil {
		return nil
	}
	return secrets.ParseWorkflow(raw)
}

func secretsStatus(cfg *config.File, args []string, out io.Writer) int {
	repoFlag, asJSON := "", false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json":
			asJSON = true
		case a == "--repo" && i+1 < len(args):
			i++
			repoFlag = args[i]
		case strings.HasPrefix(a, "--repo="):
			repoFlag = strings.TrimPrefix(a, "--repo=")
		default:
			fmt.Fprintln(os.Stderr, "usage: diel secrets status [--repo owner/name] [--json]")
			return 2
		}
	}
	if repoFlag != "" && !setup.ValidRepoSlug(repoFlag) {
		fmt.Fprintf(os.Stderr, "--repo %q is not owner/name\n", repoFlag)
		return 2
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	repo := secretsRepo(cfg, repoFlag)
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()
	items = settleSource(ctx, items, cfg.Actions.SourceRepo)
	var names map[string]bool
	repoErr := ""
	if repo == "" {
		repoErr = "no GitHub repo (pass --repo owner/name)"
	} else if names, err = secrets.GHRepoSecrets(ctx, repo); err != nil {
		repoErr = err.Error()
	}
	wf := loadWorkflow(cfg.WorkspaceDir)
	var loggedIn map[string]bool
	if secrets.LoginUnsetHere(cfg.WorkspaceDir, items) {
		loggedIn = secrets.LoggedIn(cfg)
	}
	rows := secrets.Rows(secrets.StatusInput{Items: items, Workspace: cfg.WorkspaceDir, Repo: repo, RepoNames: names, Workflow: wf, LoggedIn: loggedIn})
	failing := secrets.Failing(rows)
	leftovers := secrets.Leftovers(names)
	if asJSON {
		doc := struct {
			Repo      string             `json:"repo"`
			RepoError string             `json:"repo_error,omitempty"`
			Workflow  bool               `json:"workflow"`
			OK        bool               `json:"ok"`
			Secrets   []secrets.Row      `json:"secrets"`
			Leftovers []secrets.Leftover `json:"leftovers,omitempty"`
		}{repo, repoErr, wf != nil, !failing, rows, leftovers}
		if doc.Secrets == nil {
			doc.Secrets = []secrets.Row{}
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		fmt.Fprintln(out, string(b))
	} else {
		printSecretsTable(out, rows, repo, repoErr, wf != nil, strings.TrimSpace(cfg.Actions.SourceRepo))
		printLeftovers(out, leftovers, repo)
	}
	if failing {
		return 1
	}
	return 0
}

// printLeftovers lists the MiniAeon and Aeon Next repo secrets Diel never reads, with
// the rename or removal each needs. They do not fail status: nothing reads
// them.
func printLeftovers(out io.Writer, ls []secrets.Leftover, repo string) {
	for _, l := range ls {
		art := "a"
		if l.Product == "Aeon Next" {
			art = "an"
		}
		if l.Renamed {
			fmt.Fprintf(out, "leftover: %s is %s %s secret Diel never reads, and %s is set: remove it with `gh secret delete %s --repo %s`\n", l.Name, art, l.Product, l.RenameTo, l.Name, repo)
			continue
		}
		fmt.Fprintf(out, "leftover: %s is %s %s secret Diel never reads: store the value as %s (`diel secrets set %s`), then `gh secret delete %s --repo %s`\n", l.Name, art, l.Product, l.RenameTo, l.RenameTo, l.Name, repo)
	}
}

func printSecretsTable(out io.Writer, rows []secrets.Row, repo, repoErr string, haveWorkflow bool, src string) {
	if len(rows) == 0 {
		fmt.Fprintln(out, "no secrets needed: no enabled skill, channel or login asks for one")
		return
	}
	// A workspace with no GitHub repo runs only here: the repo and workflow
	// columns, and the rows only an Actions run needs, do not apply to it.
	local := repo == ""
	hidden := 0
	repoCol := "REPO"
	if repo != "" {
		repoCol = "REPO " + repo
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	if local {
		fmt.Fprintln(tw, "NAME\tNEEDED BY\tSET HERE")
	} else {
		fmt.Fprintf(tw, "NAME\tNEEDED BY\tLOCAL\t%s\tWORKFLOW\n", repoCol)
	}
	for _, r := range rows {
		name := r.Name
		if r.Secret != r.Name {
			name += " (" + r.Secret + ")"
		}
		if r.Optional {
			name += "?"
		}
		if local {
			if r.LocalState == "-" || r.Kind == secrets.KindEngine {
				hidden++
				continue
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", name, r.NeededBy, r.LocalState)
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, r.NeededBy, r.LocalState, r.RepoState, r.WorkflowState)
	}
	tw.Flush()
	if local {
		fmt.Fprintln(out, "NAME? is optional. Values are never shown.")
		if hidden > 0 {
			fmt.Fprintf(out, "%d more only matter on GitHub Actions; once this folder has a GitHub repo, diel secrets (or --repo owner/name) shows them.\n", hidden)
		}
	} else {
		fmt.Fprintln(out, "NAME? is optional. Values are never shown; GitHub does not return them, so sync goes from here to the repo.")
	}
	if repoErr != "" && !local {
		fmt.Fprintf(out, "repo not checked: %s\n", repoErr)
	}
	if !haveWorkflow && !local {
		fmt.Fprintln(out, "no .github/workflows/diel.yml: the workflow column is unknown")
	}
	if local {
		var fix []string
		for _, r := range rows {
			if r.Optional || r.LocalState == "-" || r.Kind == secrets.KindEngine || !strings.HasPrefix(r.LocalState, "unset") {
				continue
			}
			fmt.Fprintf(out, "missing: %s\n", r.Name)
			if r.Kind == secrets.KindLogin {
				fix = appendUnique(fix, "diel auth login "+r.Note)
			} else {
				fix = appendUnique(fix, "diel secrets set "+r.Name+" (the value on stdin)")
			}
		}
		for _, f := range fix {
			fmt.Fprintln(out, "fix: "+f)
		}
		return
	}
	if slices.ContainsFunc(rows, func(r secrets.Row) bool { return r.Name == secrets.SourceToken }) {
		fmt.Fprintf(out, "%s builds the engine on Actions: %s\n", secrets.SourceToken, secrets.SourceHint(src))
	}
	var fix []string
	for _, r := range rows {
		if !r.Optional && len(r.Problems) > 0 {
			fmt.Fprintf(out, "missing: %s: %s\n", r.Name, strings.Join(r.Problems, "; "))
			for _, p := range r.Problems {
				switch {
				case strings.HasPrefix(p, "unset") && r.Kind == secrets.KindLogin:
					fix = appendUnique(fix, "diel auth login "+r.Note+" (or store a durable token with diel secrets set "+r.Name+")")
				case strings.HasPrefix(p, "unset"):
					fix = appendUnique(fix, "diel secrets set "+r.Name+" (value on stdin; it goes to pass, daemon.env and the repo)")
				case strings.HasPrefix(p, "missing on"):
					fix = appendUnique(fix, "diel secrets push --missing")
					for _, a := range r.Alt {
						if strings.HasPrefix(a, "DIEL_OAUTH_") {
							fix = appendUnique(fix, "or keep the "+r.Note+" login itself as "+a+": diel auth push-secret "+r.Note)
						}
					}
				case strings.HasPrefix(p, "the workflow"):
					fix = appendUnique(fix, "diel secrets workflow, then commit .github/workflows/diel.yml")
				}
			}
		}
	}
	for _, f := range fix {
		fmt.Fprintln(out, "fix: "+f)
	}
	// An optional login is a [cascade] fallback: not failing, but a run
	// that falls back to it on Actions fails until it is there.
	for _, r := range rows {
		if !r.Optional || r.Kind != secrets.KindLogin || r.RepoState != "missing" {
			continue
		}
		line := fmt.Sprintf("cascade fallback %s has no secret on %s: `diel secrets set %s`", r.Note, repo, r.Secret)
		if auth.DurableTokenEnv(r.Note) != "" {
			line = fmt.Sprintf("cascade fallback %s has no secret on %s: `diel auth token %s --repo %s` (%s)", r.Note, repo, r.Note, repo, r.Secret)
		}
		for _, a := range r.Alt {
			if strings.HasPrefix(a, "DIEL_OAUTH_") {
				line += fmt.Sprintf(", or `diel auth push-secret %s --repo %s` (%s)", r.Note, repo, a)
			}
		}
		fmt.Fprintln(out, line)
	}
}

func appendUnique(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// settleSource asks gh whether the engine source repo is private: a public
// one drops the source-token item, a private one makes it required, and an
// unknown answer (no gh, no access) keeps it advisory.
func settleSource(ctx context.Context, items []secrets.Item, src string) []secrets.Item {
	src = strings.TrimSpace(src)
	if src == "" || !setup.ValidRepoSlug(src) || !slices.ContainsFunc(items, func(it secrets.Item) bool { return it.Name == secrets.SourceToken }) {
		return items
	}
	private, known := secrets.RepoPrivate(ctx, src)
	return secrets.ApplySourceVisibility(items, src, private, known)
}

func secretsPush(cfg *config.File, args []string, in io.Reader, out io.Writer) int {
	var names []string
	repoFlag, from, passPrefix := "", "", ""
	missing, all, yes, channels, fromStdin, force := false, false, false, false, false, false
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
		case a == "--missing":
			missing = true
		case a == "--all":
			all = true
		case a == "--yes" || a == "-y":
			yes = true
		case a == "--channels":
			channels = true
		case a == "--stdin":
			fromStdin = true
		case a == "--force":
			force = true
		case a == "--repo" || strings.HasPrefix(a, "--repo="):
			v, ok := val()
			if !ok {
				fmt.Fprintln(os.Stderr, "--repo needs owner/name")
				return 2
			}
			repoFlag = v
		case a == "--from" || strings.HasPrefix(a, "--from="):
			v, ok := val()
			if !ok {
				fmt.Fprintln(os.Stderr, "--from needs env,daemon,pass")
				return 2
			}
			from = v
		case a == "--pass-prefix" || strings.HasPrefix(a, "--pass-prefix="):
			v, ok := val()
			if !ok || !config.PassPathOK(strings.Trim(v, "/")) {
				fmt.Fprintln(os.Stderr, "--pass-prefix needs a pass folder, e.g. api/myinstance")
				return 2
			}
			passPrefix = v
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(os.Stderr, "usage: diel secrets push [NAMES...|--missing|--all] [--repo owner/name] [--from env,daemon,pass] [--pass-prefix P] [--stdin] [--channels] [--force] [--yes]")
			return 2
		default:
			if !skill.ValidSecretName(a) {
				fmt.Fprintf(os.Stderr, "%q is not a secret name\n", a)
				return 2
			}
			names = append(names, a)
		}
	}
	if len(names) > 0 && (missing || all) {
		fmt.Fprintln(os.Stderr, "name secrets, or pass --missing or --all, not both")
		return 2
	}
	if fromStdin && (len(names) != 1 || from != "" || passPrefix != "") {
		fmt.Fprintln(os.Stderr, "--stdin takes exactly one NAME and no --from or --pass-prefix")
		return 2
	}
	if len(names) == 0 && !all {
		missing = true
	}
	sources := []string{secrets.FromEnv, secrets.FromDaemon}
	if from != "" {
		sources = nil
		for _, s := range strings.Split(from, ",") {
			s = strings.TrimSpace(s)
			if s != secrets.FromEnv && s != secrets.FromDaemon && s != secrets.FromPass {
				fmt.Fprintf(os.Stderr, "--from %q: use env, daemon and/or pass\n", s)
				return 2
			}
			sources = appendUnique(sources, s)
		}
	}
	if passPrefix != "" {
		sources = appendUnique(sources, secrets.FromPass)
	}
	if repoFlag != "" && !setup.ValidRepoSlug(repoFlag) {
		fmt.Fprintf(os.Stderr, "--repo %q is not owner/name\n", repoFlag)
		return 2
	}
	repo := secretsRepo(cfg, repoFlag)
	if repo == "" {
		fmt.Fprintln(os.Stderr, "no target repo: pass --repo owner/name (origin is not a GitHub repo)")
		return 1
	}
	interactive := !yes
	if interactive && !stdinIsTTY() {
		fmt.Fprintln(os.Stderr, "not a terminal, so push cannot ask before each secret: pass --yes to push without asking")
		return 1
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	wf := loadWorkflow(cfg.WorkspaceDir)
	var sel []secrets.Item
	var have map[string]bool
	code := 0
	if len(names) > 0 {
		for _, n := range names {
			it, ok := findItem(items, n)
			if !ok {
				fmt.Fprintf(out, "%s: no enabled skill, channel or login needs it; pushing it as named\n", n)
			}
			sel = append(sel, it)
		}
	} else {
		if missing {
			lctx, lcancel := context.WithTimeout(ctx, ghTimeout)
			have, err = secrets.GHRepoSecrets(lctx, repo)
			lcancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "cannot list the secrets on %s: %v\n", repo, err)
				return 1
			}
		}
		skippedChannels := 0
		for _, it := range items {
			if !it.Actions {
				continue
			}
			if missing && slices.ContainsFunc(wf.RepoSecrets(it), func(n string) bool { return have[n] }) {
				continue
			}
			if it.Kind == secrets.KindChannel && !channels {
				skippedChannels++
				continue
			}
			sel = append(sel, it)
		}
		if skippedChannels > 0 {
			fmt.Fprintf(out, "%d channel key(s) left out: pass --channels to include them\n", skippedChannels)
		}
	}
	var stdinValue string
	if fromStdin && len(sel) == 1 {
		v, err := readSecretValue(in, sel[0].Secret)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", sel[0].Secret, err)
			return 1
		}
		if v == "" {
			fmt.Fprintln(os.Stderr, "empty value on stdin; nothing pushed")
			return 1
		}
		stdinValue = v
	}
	var reader *bufio.Reader
	if interactive {
		reader = bufio.NewReader(in)
	}
	sc := &sourceCheck{src: strings.TrimSpace(cfg.Actions.SourceRepo), repo: repo, have: have, sel: sel}
	var noValue []string
	pushed := 0
	for _, it := range sel {
		value, src, notes, err := stdinValue, "stdin", []string(nil), error(nil)
		if !fromStdin {
			value, src, notes, err = secrets.Lookup(ctx, cfg, cfg.WorkspaceDir, it, sources, passPrefix)
		}
		for _, n := range notes {
			fmt.Fprintln(out, n)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", it.Name, err)
			code = 1
			continue
		}
		if value == "" {
			noValue = append(noValue, it.Secret)
			if !it.Optional || len(names) > 0 {
				code = 1
			}
			continue
		}
		if it.Kind == secrets.KindLogin && auth.DurableTokenEnv(it.Note) == it.Name {
			if err := auth.ValidateToken(it.Note, value); err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", it.Secret, err)
				code = 1
				continue
			}
		}
		if !sc.ok(ctx, it.Secret, value, force, out) {
			code = 1
			continue
		}
		if interactive {
			fmt.Fprintf(out, "push %s to %s (from %s)? [y/N] ", it.Secret, repo, src)
			line, _ := reader.ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
				fmt.Fprintf(out, "skipped %s\n", it.Secret)
				continue
			}
		}
		if err := auth.GHSecretSet(it.Secret, repo, value); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", it.Secret, err)
			code = 1
			continue
		}
		pushed++
		fmt.Fprintf(out, "set %s on %s (from %s)\n", it.Secret, repo, src)
	}
	if len(noValue) > 0 {
		hint := "env or daemon.env"
		if slices.Contains(sources, secrets.FromPass) {
			hint += " or pass"
		}
		fmt.Fprintf(out, "no value in %s for: %s\n", hint, strings.Join(noValue, ", "))
	}
	if len(sel) == 0 {
		fmt.Fprintf(out, "nothing to push: %s has every secret this instance needs on Actions\n", repo)
	} else {
		fmt.Fprintf(out, "pushed %d of %d\n", pushed, len(sel))
	}
	syncSkillSecretsWorkflow(cfg, items, out)
	return code
}

// sourceCheck makes sure a token the workflow checks the engine source repo
// out with can read it before push stores it: DIEL_SOURCE_TOKEN always,
// and GH_OPERATOR_TOKEN when the repo has no secret ahead of it
// in the workflow's fallback order.
type sourceCheck struct {
	src, repo string
	// have are the repo's secret names, nil until listed (or when they
	// cannot be).
	have   map[string]bool
	listed bool
	sel    []secrets.Item
}

// ok reports whether pushing value as secret may go on. A token that cannot
// read the source is refused unless force; when the repo's secrets cannot be
// listed to tell whether a fallback token is the one in use, it only warns.
func (c *sourceCheck) ok(ctx context.Context, secret, value string, force bool, out io.Writer) bool {
	if c.src == "" || !setup.ValidRepoSlug(c.src) || strings.EqualFold(c.src, c.repo) {
		return true
	}
	strict := secret == secrets.SourceToken
	if !strict {
		i := slices.Index(secrets.SourceFallbacks, secret)
		if i < 0 {
			return true
		}
		ahead := append([]string{secrets.SourceToken}, secrets.SourceFallbacks[:i]...)
		if slices.ContainsFunc(c.sel, func(it secrets.Item) bool { return slices.Contains(ahead, it.Secret) }) {
			return true
		}
		if c.have == nil && !c.listed {
			c.listed = true
			lctx, cancel := context.WithTimeout(ctx, ghTimeout)
			c.have, _ = secrets.GHRepoSecrets(lctx, c.repo)
			cancel()
		}
		if slices.ContainsFunc(ahead, func(n string) bool { return c.have[n] }) {
			return true
		}
		strict = c.have != nil
	}
	err := secrets.CanReadRepo(ctx, value, c.src)
	if err == nil {
		fmt.Fprintf(out, "%s can read the engine source repo %s\n", secret, c.src)
		return true
	}
	role := "the Actions build checks out " + c.src + " with it"
	if secret != secrets.SourceToken {
		role = c.repo + " has no " + secrets.SourceToken + ", so the Actions build checks out " + c.src + " with " + secret
	}
	msg := fmt.Sprintf("%s cannot read the engine source repo %s (%v): %s, so %s", secret, c.src, err, role, secrets.SourceHint(c.src))
	switch {
	case !strict:
		fmt.Fprintf(out, "warning: %s (could not list the secrets on %s to tell whether it is the one used)\n", msg, c.repo)
		return true
	case force:
		fmt.Fprintf(os.Stderr, "warning: %s; pushing it anyway (--force)\n", msg)
		return true
	}
	fmt.Fprintf(os.Stderr, "%s; not pushed (pass --force to push it anyway)\n", msg)
	return false
}

// readSecretValue reads one value for name from in: hidden at a prompt on a
// terminal, else all of in (up to 64 KiB), trimmed. It is never echoed.
func readSecretValue(in io.Reader, name string) (string, error) {
	if f, ok := in.(*os.File); ok {
		if fi, _ := f.Stat(); fi != nil && fi.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintf(os.Stderr, "value for %s (hidden): ", name)
			raw, err := term.ReadPassword(f.Fd())
			fmt.Fprintln(os.Stderr)
			return strings.TrimSpace(string(raw)), err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(in, 64<<10))
	return strings.TrimSpace(string(raw)), err
}

// findItem resolves a name given on the command line to the item it belongs
// to, by env name or by repo secret name. An unknown name is a plain secret
// stored under that name.
func findItem(items []secrets.Item, name string) (secrets.Item, bool) {
	for _, it := range items {
		if it.Name == name || it.Secret == name {
			return it, true
		}
	}
	return secrets.Item{Name: name, Secret: name, Kind: secrets.KindSkill, Gate: secrets.GatePlain}, false
}

// syncSkillSecretsWorkflow brings the managed parts of the workspace
// workflow up to date (the Run skill step's skill-secrets block, the
// outbound mode and the schedule; never the engine pin) and says so. It is quiet when there is no
// workflow or nothing changed.
func syncSkillSecretsWorkflow(cfg *config.File, items []secrets.Item, out io.Writer) {
	names, ch, err := secrets.SyncFileParts(cfg, items)
	if err != nil {
		fmt.Fprintf(out, "workflow not updated: %v\n", err)
		return
	}
	if !ch.Any() {
		return
	}
	fmt.Fprintf(out, "updated %s: %s; commit and push it\n", secrets.WorkflowPath(cfg.WorkspaceDir), workflowChanges(ch, names, cfg.Outbound()))
}

// workflowChanges says in words what a workflow sync changed, naming only
// the parts that did.
func workflowChanges(ch secrets.SyncChanges, names []string, mode string) string {
	var parts []string
	if ch.Secrets {
		list := "no skill secrets"
		if len(names) > 0 {
			list = strings.Join(names, ", ")
		}
		parts = append(parts, "the Run skill step now maps "+list)
	}
	if ch.Mode {
		parts = append(parts, fmt.Sprintf("the outbound mode is now %q", mode))
	}
	if ch.Schedule {
		parts = append(parts, "the schedule now follows diel.toml")
	}
	if ch.Token {
		parts = append(parts, "the run job's token now follows [maintenance] allow_prs and the repository_write grants")
	}
	switch len(parts) {
	case 0:
		return "nothing changed"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func secretsWorkflow(cfg *config.File, args []string, out io.Writer) int {
	check := false
	for _, a := range args {
		if a != "--check" {
			fmt.Fprintln(os.Stderr, "usage: diel secrets workflow [--check]")
			return 2
		}
		check = true
	}
	items, err := secrets.Required(cfg, cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	path := secrets.WorkflowPath(cfg.WorkspaceDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if found := update.Legacy(cfg.WorkspaceDir, cfg); len(found) > 0 {
				fmt.Fprintln(os.Stderr, update.LegacyAdvice(found))
				return 1
			}
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// A MiniAeon workflow (renamed by hand) has "# miniaeon:" markers this
	// command does not know: it used to add a second, empty secrets block
	// and leave the old engine pin in place without a word.
	if bytes.Contains(raw, []byte("# miniaeon:")) {
		fmt.Fprintln(os.Stderr, update.LegacyAdvice(update.Legacy(cfg.WorkspaceDir, cfg)))
		return 1
	}
	if _, pinned := scaffold.WorkflowPin(raw); !pinned {
		fmt.Fprintf(os.Stderr, "note: %s predates the engine pin (no %q markers), so its engine is not kept in step with [actions]; `diel update` brings the current workflow (your schedule and secrets are written back into it)\n", path, scaffold.PinBegin)
	}
	if !check {
		ownerHint(cfg, out)
	}
	next, names, ch, err := secrets.SyncParts(raw, cfg, items)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	changed := ch.Any()
	repo := secrets.InstanceRepo(cfg.WorkspaceDir)
	tokenProblem := secrets.RunTokenProblem(raw, cfg, repo, time.Now())
	if why := secrets.RunTokenWriteReason(cfg, repo, time.Now()); why != "" && tokenProblem == "" {
		fmt.Fprintf(out, "note: the run job, where skills run, gets a token that can write to this repository because of %s\n", why)
	}
	if tokenProblem != "" {
		if check {
			fmt.Fprintf(out, "workflow is stale: %s\n", tokenProblem)
		} else {
			fmt.Fprintf(os.Stderr, "note: %s\n", tokenProblem)
		}
	}
	// The engine pin: Actions builds what the workflow names, never what
	// diel.toml says at run time. This command only fills an empty pin; it
	// never moves one, since diel.toml is what a skill run can push. Moving it
	// takes `diel source set` (or an update), where the operator names
	// the engine.
	want := setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
	pin, pinned := scaffold.WorkflowPin(next)
	if pinned && want == "" {
		fmt.Fprintf(os.Stderr, "[actions] source_repo %q / source_ref %q in diel.toml is not a valid engine source; fix it, then run diel secrets workflow\n", cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
		return 1
	}
	fill := pinned && pin == ""
	differs := pinned && pin != "" && pin != want
	switch {
	case check && (changed || fill || differs):
		if changed {
			var stale []string
			if ch.Secrets {
				stale = append(stale, fmt.Sprintf("the Run skill step should map exactly [%s]", strings.Join(names, ", ")))
			}
			if ch.Mode {
				stale = append(stale, fmt.Sprintf("the outbound mode should be %q", cfg.Outbound()))
			}
			if ch.Schedule {
				stale = append(stale, "the schedule should tick for the enabled skills")
			}
			if ch.Token {
				stale = append(stale, "the run job's token should follow [maintenance] allow_prs and the repository_write grants")
			}
			fmt.Fprintf(out, "workflow is stale: %s; run diel secrets workflow\n", strings.Join(stale, ", "))
		}
		if fill {
			fmt.Fprintf(out, "workflow is stale: it has no engine pin; run diel secrets workflow\n")
		}
		if differs {
			fmt.Fprintln(out, setup.PinAdvice(pin, want))
		}
		return 1
	case check && tokenProblem != "":
		return 1
	case !changed && !fill && !differs:
		fmt.Fprintln(out, "workflow up to date")
		return 0
	}
	if changed {
		syncSkillSecretsWorkflow(cfg, items, out)
	}
	if fill {
		if _, err := setup.SyncEnginePin(cfg.WorkspaceDir, want); err != nil {
			fmt.Fprintf(out, "workflow engine pin not written: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "updated %s: the workflow now builds engine %s, from [actions] in diel.toml; check that is the engine you want, then commit and push it\n", secrets.WorkflowPath(cfg.WorkspaceDir), want)
	}
	if differs {
		fmt.Fprintln(out, "engine pin left as it is: "+setup.PinAdvice(pin, want))
		return 1
	}
	return 0
}

// ownerHint tells the operator setting up the Actions workflow that this
// machine will not hand the schedule to Actions on its own: with [scheduler]
// owner unset, a machine defers to Actions only when origin is recognized as
// GitHub, and an Actions tick always owns, so an unrecognized host (a
// self-hosted GitHub Enterprise Server) has both run the schedule (#513).
func ownerHint(cfg *config.File, out io.Writer) {
	if cfg.Scheduler.Owner != "" {
		return
	}
	origin := gitpub.OriginURL(cfg.WorkspaceDir)
	if host := gitpub.RemoteHost(origin); host != "" && !gitpub.IsGitHubRemote(origin) {
		fmt.Fprintf(out, "note: origin host %s is not recognized as GitHub, so this machine also runs the schedule; if Actions ticks this repo, set [scheduler] owner = \"actions\" in diel.toml (or \"local\")\n", host)
	}
}
