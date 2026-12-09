package tui

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/setup"
	"github.com/aeonfun/aeon-next/internal/version"
)

// This file carries the TUI side of the CLI's auth / omp / version surface that
// the dashboard did not reach yet: `aeon omp [status|setup]`, `aeon
// version`, the `--repo` flag of `aeon auth token`, and the loginable
// provider catalog of `aeon auth providers`. Commands that print a secret or
// write the operator's profile out-of-band (auth export/seed/push-secret) are
// deliberately not wrapped here.

// ompEnsure is omp.Ensure, swappable so tests can drive the setup action without
// a download or a real omp binary.
var ompEnsure = omp.Ensure

// ompInspect is omp.Inspect, swappable for the same reason: setup re-inspects
// after Ensure to report the omp that actually resolves.
var ompInspect = omp.Inspect

// ompOverrideNote explains why /omp setup cannot help while the explicit-binary
// override is set: Ensure returns the override untouched and fetches nothing.
const ompOverrideNote = omp.PathEnv + " overrides the cache; unset it to use the pinned build"

// ompOverride is the explicit omp binary the override env names, or "".
func ompOverride() string { return strings.TrimSpace(os.Getenv(omp.PathEnv)) }

// ompBinary is the configured omp binary name, or "" (resolve "omp" from PATH).
// omp resolution does not need a workspace, so a nil cfg is fine.
func ompBinary(cfg *config.File) string {
	if cfg == nil {
		return ""
	}
	return cfg.OMP.Binary
}

// loadOMP renders the /omp overlay. omp.Inspect runs `omp --version`, so this
// only ever runs on the overlay goroutine, never on the 2s poll.
func loadOMP(cfg *config.File) string {
	return renderOMP(ompInspect(ompBinary(cfg)))
}

// renderOMP is the pure half of loadOMP, mirroring `aeon omp status`: the
// pin, what resolved and from where, its real version, and whether it matches.
// A mismatch or a missing omp names the fix (/omp setup) and the override env.
// When the override env chose the binary, /omp setup would change nothing, so
// the fix named is unsetting the override instead.
func renderOMP(r omp.Resolution) string {
	var b []string
	b = append(b, cfRow("pinned", r.Pinned, inkStyle))
	if r.Path == "" {
		b = append(b, cfRow("resolved", "(none)", errStyle))
		if r.Err != nil {
			b = append(b, cfRow("error", r.Err.Error(), errStyle))
		}
		b = append(b, "", errStyle.Render("omp is not installed. Run /omp setup to fetch the pinned build."))
		return strings.Join(append(b, ompPathHint()), "\n")
	}
	b = append(b, cfRow("resolved", r.Path, inkStyle))
	b = append(b, cfRow("source", r.Source, inkStyle))
	override := r.Source == "env"
	switch {
	case r.Err != nil:
		b = append(b, cfRow("version", "unknown", errStyle), cfRow("error", r.Err.Error(), errStyle))
		if override {
			b = append(b, "", errStyle.Render(ompOverrideNote+"."))
		}
	case r.Matches:
		b = append(b, cfRow("version", r.Version, okStyle), cfRow("match", "yes", okStyle))
	case override:
		b = append(b, cfRow("version", r.Version, errStyle), cfRow("match", "no", errStyle))
		b = append(b, "", errStyle.Render("mismatch: this build is pinned to "+r.Pinned+". "+ompOverrideNote+"."))
	default:
		b = append(b, cfRow("version", r.Version, errStyle), cfRow("match", "no", errStyle))
		b = append(b, "", errStyle.Render("mismatch: this build is pinned to "+r.Pinned+". Run /omp setup to install it."))
	}
	if override {
		return strings.Join(b, "\n")
	}
	return strings.Join(append(b, ompPathHint()), "\n")
}

// ompPathHint names the explicit-binary escape hatch, so an air-gapped host or a
// deliberate version test knows how to skip resolution entirely.
func ompPathHint() string {
	return "\n" + dimStyle.Render("set "+omp.PathEnv+" to use a specific omp binary and skip resolution")
}

// execOMP handles `/omp [status|setup]`: no argument (or status, as in aeon omp
// status) opens the read-only status overlay, `setup` asks before fetching the
// pinned build (it downloads from GitHub).
func (m model) execOMP(fields []string) (tea.Model, tea.Cmd) {
	if len(fields) < 2 || (len(fields) == 2 && strings.ToLower(fields[1]) == "status") {
		return m.openOverlay(overlayOMP, "omp - pinned binary", "")
	}
	if len(fields) != 2 || strings.ToLower(fields[1]) != "setup" {
		m.logErr("usage: /omp [status|setup]")
		m.refreshChatVP()
		return m, nil
	}
	m.refreshChatVP()
	return m.askOMPSetup()
}

// askOMPSetup arms the confirm modal for the pinned-omp fetch, shared by /omp
// setup and the palette item. With the override env set there is nothing to
// fetch (Ensure would return the override as is), so it declines up front and
// says why instead of confirming a setup that cannot change the binary.
func (m model) askOMPSetup() (tea.Model, tea.Cmd) {
	if ompOverride() != "" {
		m.status = "omp setup skipped: " + ompOverrideNote
		m.statusErr = true
		return m, nil
	}
	return m.askConfirm("omp-setup", "", "Download the pinned omp "+omp.PinnedVersion+" into the cache?")
}

// ompSetupCmd runs omp.Ensure with fetching allowed, the same as `aeon omp
// setup`. An omp that already matches the pin resolves without a download. It
// then inspects again and reports the omp that actually resolves and its real
// version, so the status never claims a pinned build it did not deliver. The
// override env is refused here too (the confirm may have been armed before it
// was set).
func ompSetupCmd(cfg *config.File) tea.Cmd {
	binary := ompBinary(cfg)
	return func() tea.Msg {
		if ompOverride() != "" {
			return actionMsg{status: "omp setup skipped: " + ompOverrideNote, isErr: true}
		}
		path, err := ompEnsure(binary, true)
		if err != nil {
			return actionMsg{status: "omp setup: " + err.Error(), isErr: true}
		}
		r := ompInspect(binary)
		switch {
		case r.Path == "" || r.Err != nil:
			reason := "nothing resolves"
			if r.Err != nil {
				reason = r.Err.Error()
			}
			return actionMsg{status: fmt.Sprintf("omp setup: installed %s but it does not resolve: %s", path, reason), isErr: true}
		case !r.Matches:
			return actionMsg{status: fmt.Sprintf("omp setup: %s resolves omp %s (%s), not the pinned %s", r.Path, r.Version, r.Source, r.Pinned), isErr: true}
		}
		return actionMsg{status: fmt.Sprintf("omp %s ready at %s (%s)", r.Version, r.Path, r.Source)}
	}
}

// ompArgSuggestions offers the one /omp argument, like /react's fixed set. ok is
// false when the input is not an /omp argument, so chatSuggestions falls through.
func ompArgSuggestions(v string) ([]suggestion, bool) {
	if !strings.HasPrefix(v, "/omp ") {
		return nil, false
	}
	arg := strings.TrimPrefix(v, "/omp ")
	var out []suggestion
	if strings.HasPrefix("setup", arg) {
		out = append(out, suggestion{insert: "/omp setup", label: "setup", desc: "fetch the pinned omp build"})
	}
	return out, true
}

// versionLine is the /version transcript line: the build (release + short SHA),
// its commit time, and the omp version this build is pinned to.
func versionLine() string {
	built := version.BuildTime()
	if built == "" {
		built = "unstamped"
	}
	// version.Short() already carries the revision ("0.7.3 (a1b2c3d)"), so no
	// separate "rev" field repeats it.
	return inkStyle.Render(fmt.Sprintf("  aeon %s  built %s  omp pin %s",
		version.Short(), built, omp.PinnedVersion))
}

// tokenTarget is the repo a /token push lands on: the explicit owner/name when
// given, else the workspace origin (what the CLI derives). "" when neither.
func tokenTarget(cfg *config.File, explicit string) string {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit
	}
	if cfg == nil {
		return ""
	}
	return gitpub.OriginRepo(cfg.WorkspaceDir)
}

// githubSlug is the owner/name shape of a GitHub repo: an owner of letters,
// digits and hyphens, a name of letters, digits, '.', '_' and '-'.
var githubSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// pushableRepo reports whether a /token target is a GitHub owner/name that gh
// can set a secret on. For a remote that is not on github.com, OriginRepo
// returns the whole remote URL, which can carry credentials; that never
// passes.
func pushableRepo(target string) bool {
	return setup.ValidRepoSlug(target) && githubSlug.MatchString(target)
}

// tokenTargetLabel renders a resolved target for the operator. Only a
// pushable owner/name is shown as is: anything else OriginRepo returned may be
// a full remote URL with a token in it, and the label lands in the persisted
// transcript, so it gets a neutral placeholder instead.
func tokenTargetLabel(target string) string {
	switch {
	case pushableRepo(target):
		return target
	case target == "":
		return "this repo's origin (none found - set a remote or pass owner/name)"
	}
	return "this repo's origin (not a GitHub owner/name - pass owner/name)"
}

// execToken handles `/token [provider] [owner/name]`. No provider opens the
// picker; a provider that looks like a flag is refused (the CLI would parse
// it as one), and an explicit repo must be an owner/name slug before anything
// launches.
func (m model) execToken(fields []string) (tea.Model, tea.Cmd) {
	if len(fields) < 2 {
		m.refreshChatVP()
		return m.openLoginPick("token")
	}
	if strings.HasPrefix(fields[1], "-") {
		m.logErr("invalid provider " + fields[1] + " - usage: /token <provider> [owner/name]")
		m.refreshChatVP()
		return m, nil
	}
	repo := ""
	if len(fields) >= 3 {
		repo = fields[2]
		if !pushableRepo(repo) {
			m.logErr("invalid repo " + repo + " - usage: /token <provider> [owner/name]")
			m.refreshChatVP()
			return m, nil
		}
	}
	if err := tuiCheckToken(m.cfg, fields[1]); err != nil {
		m.logErr(err.Error())
		m.refreshChatVP()
		return m, nil
	}
	m.refreshChatVP()
	return m.startToken(fields[1], repo)
}

// tuiCheckAuth and tuiCheckToken are the CLI's provider checks (shared in
// auth), vars so tests skip the omp catalog and vault.
var (
	tuiCheckAuth = func(cfg *config.File, action, provider string) error {
		if err := auth.CheckLoginProvider(cfg, provider); err != nil {
			return err
		}
		p := auth.CanonicalProvider(provider)
		if action == "logout" && p != "auto" {
			if stored, known := auth.StoredLogin(cfg, p); known && !stored {
				return fmt.Errorf("%w: no %s login in profile %q", auth.ErrNothingToLogout, p, auth.Profile(cfg))
			}
		}
		return nil
	}
	tuiCheckToken = auth.CheckTokenProvider
)

// authArgs is the argv for a re-exec of `aeon auth <action> [provider]`, with
// `--repo owner/name` appended when a repo is given (token only takes one).
func authArgs(action, provider, repo string) []string {
	args := []string{"auth", action}
	if strings.TrimSpace(provider) != "" {
		args = append(args, provider)
	}
	if strings.TrimSpace(repo) != "" {
		args = append(args, "--repo", repo)
	}
	return args
}

// authProcessRepo is authProcess with an optional --repo, so the /token mint
// handoff can target an explicit repo. The terminal handoff is unchanged.
func (m model) authProcessRepo(action, provider, repo string) (tea.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cannot locate the aeon binary: %v", err)
	}
	c := exec.Command(self, authArgs(action, provider, repo)...)
	if m.cfg != nil {
		c.Dir = m.cfg.WorkspaceDir
	}
	return tea.ExecProcess(c, func(err error) tea.Msg {
		return loginDoneMsg{action: action, err: err}
	}), nil
}

// authLoginable renders the /auth "loginable providers" section from the cached
// catalog, fetching it when the cache is still empty (the loader runs off the UI
// goroutine, so the omp call is safe there).
func authLoginable(cfg *config.File, cached []string) string {
	if len(cached) == 0 {
		cached = loginProviderList(cfg)
	}
	return renderLoginable(cached)
}

// renderLoginable lists the providers `/login <provider>` accepts, "id  name"
// rows as the catalog gives them, with the commands that act on one.
func renderLoginable(providers []string) string {
	b := []string{"", titleStyle.Render("loginable providers")}
	if len(providers) == 0 {
		b = append(b, dimStyle.Render("catalog unavailable (omp auth-broker list failed)"))
		return strings.Join(b, "\n")
	}
	for _, p := range providers {
		b = append(b, inkStyle.Render(p))
	}
	b = append(b, "", dimStyle.Render("/login <provider> to add one   /token <provider> [owner/name] to push a CI secret"))
	return strings.Join(b, "\n")
}
