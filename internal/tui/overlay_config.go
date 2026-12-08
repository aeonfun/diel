package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/capability"
	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// This file holds the read-only loaders for the auth, grants, and computer-use
// overlays, plus the provider list the in-TUI login picker draws from. Each loadX
// is a pure fetch-and-render run off the UI goroutine by overlayCmd: it may shell
// omp through the read-only auth accessors, but it never writes files or dirties
// git. A nil cfg or a fetch error becomes an errStyle line, never a panic, so a
// half-configured workspace still opens the overlay.

// cfLabelW is the gold-label column width shared by the config overlays, matching
// the kv helper so every row lines up the same way.
const cfLabelW = 18

// cfRow renders a "label value" detail line like kv, but with a caller-chosen
// value style so a row can flag a good (okStyle), bad (errStyle), or inert
// (dimStyle) reading. An empty value renders as a dash.
func cfRow(label, value string, vs lipgloss.Style) string {
	return cfRowW(label, value, vs, cfLabelW)
}

// cfRowW is cfRow with an explicit label column width, for a section whose
// labels run longer than cfLabelW (capability names like sends_notifications)
// and would otherwise knock their value out of line with the rest.
func cfRowW(label, value string, vs lipgloss.Style, labelW int) string {
	if strings.TrimSpace(value) == "" {
		value = "-"
	}
	pad := labelW - len([]rune(label))
	if pad < 1 {
		pad = 1
	}
	return labelStyle.Render(label) + strings.Repeat(" ", pad) + vs.Render(value)
}

// cfParts joins the non-empty fields with two spaces, so an omitted plan or
// account leaves no stray separator in the subscription line.
func cfParts(fields ...string) string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if strings.TrimSpace(f) != "" {
			out = append(out, f)
		}
	}
	return strings.Join(out, "  ")
}

// cfGrantExpired mirrors config.grantExpired (which is unexported) so the grants
// overlay can flag an expired grant without duplicating the RFC3339 / date-only
// parse rules elsewhere. An unparseable expiry is treated as expired, matching
// the runtime's fail-closed reading.
func cfGrantExpired(expires string, now time.Time) bool {
	expires = strings.TrimSpace(expires)
	if expires == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		t, err = time.Parse("2006-01-02", expires)
		if err != nil {
			return true
		}
	}
	return !now.Before(t)
}

// loadAuth renders the authentication overlay: the configured omp provider, the
// logged-in subscriptions omp reports, and the peak usage reading. usage under
// the subscription's target is gold, at or over it is red, and an undiscoverable
// reading is dim rather than assumed empty.
func loadAuth(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("no config loaded")
	}
	var b []string

	provider := strings.TrimSpace(cfg.OMP.Provider)
	if provider == "" {
		provider = "auto"
	}
	b = append(b, cfRow("provider", provider, inkStyle))

	b = append(b, "", titleStyle.Render("subscriptions"))
	subs, err := auth.List(cfg)
	switch {
	case err != nil:
		b = append(b, errStyle.Render("auth: "+err.Error()))
	case len(subs) == 0:
		b = append(b, dimStyle.Render("none logged in"))
	default:
		for _, s := range subs {
			b = append(b, cfRow(s.Provider, cfParts(s.Name, s.Plan, s.Account), inkStyle))
		}
	}

	b = append(b, "", titleStyle.Render("usage"))
	snap := auth.PeakUsage(cfg)
	if snap.Known {
		pct := int(snap.Percent + 0.5)
		target, _ := cfg.PrimarySubscription().Limits()
		vs := okStyle
		if pct >= target {
			vs = errStyle
		}
		val := fmt.Sprintf("%d%%", pct)
		if p := strings.TrimSpace(snap.Provider); p != "" {
			val += fmt.Sprintf("  (%s, target %d%%)", p, target)
		}
		b = append(b, cfRow("usage", val, vs))
	} else {
		b = append(b, cfRow("usage", "unknown", dimStyle))
	}

	return strings.Join(b, "\n")
}

// loadGrants renders the capability-grants overlay in two sections: the grants
// configured in this workspace (with their expiry and daily cap; revoked or
// expired ones in red), and the closed capability catalog marked granted (gold)
// or ungranted (dim). A read-only capability never carries a grant, so it is
// labelled "read-only" rather than "missing" to avoid implying a gap.
func loadGrants(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("no config loaded")
	}
	now := time.Now().UTC()
	var b []string

	b = append(b, titleStyle.Render("grants"))
	if len(cfg.Grants) == 0 {
		b = append(b, dimStyle.Render("none configured"))
	} else {
		names := make([]string, 0, len(cfg.Grants))
		for name := range cfg.Grants {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			g := cfg.Grants[name]
			vs := inkStyle
			status := ""
			switch {
			case g.Revoked:
				vs, status = errStyle, "  (revoked)"
			case cfGrantExpired(g.Expires, now):
				vs, status = errStyle, "  (expired)"
			}
			caps := strings.Join(g.Capabilities, ", ")
			if caps == "" {
				caps = "-"
			}
			exp := strings.TrimSpace(g.Expires)
			if exp == "" {
				exp = "no expiry"
			}
			val := fmt.Sprintf("%s  exp: %s", caps, exp)
			if g.MaxDailyActions > 0 {
				val += fmt.Sprintf("  max/day: %d", g.MaxDailyActions)
			}
			b = append(b, cfRow(name, val+status, vs))
		}
	}

	b = append(b, "", titleStyle.Render("capabilities"))
	capW := cfLabelW
	for _, cap := range capability.All() {
		capW = max(capW, len([]rune(cap))+2)
	}
	for _, cap := range capability.All() {
		switch {
		case cfg.HasGrant(cap, now):
			b = append(b, cfRowW(cap, "granted", okStyle, capW))
		case capability.IsWrite(cap), capability.GrantOnly(cap):
			b = append(b, cfRowW(cap, "missing", dimStyle, capW))
		default:
			b = append(b, cfRowW(cap, "read-only", dimStyle, capW))
		}
	}

	return strings.Join(b, "\n")
}

// loadCompute renders the computer-use overlay: whether the subsystem is enabled,
// the backend resolved for this executor, the emergency-stop state (red when
// engaged), the domain allowlist and confirm-action set, the action-log path, and
// the preflight verdict - the skip reason when a run would be refused, or a dim
// "runnable" when every guardrail is satisfied.
func loadCompute(cfg *config.File) string {
	if cfg == nil {
		return errStyle.Render("no config loaded")
	}
	cu := cfg.ComputerUse
	executor := runner.Executor()
	var b []string

	if cu.Enabled {
		b = append(b, cfRow("enabled", "yes", okStyle))
	} else {
		b = append(b, cfRow("enabled", "no", dimStyle))
	}
	b = append(b, cfRow("executor", executor, inkStyle))
	b = append(b, cfRow("backend", computeruse.EffectiveBackend(cu, executor), inkStyle))

	localVal := "no (remote browser)"
	if computeruse.Local(cu, executor) {
		localVal = "yes (operator machine)"
	}
	b = append(b, cfRow("local backend", localVal, inkStyle))
	b = append(b, cfRow("profile", cu.ProfileDir, inkStyle))

	if computeruse.Stopped(cfg.WorkspaceDir) {
		b = append(b, cfRow("emergency stop", "ENGAGED", errStyle))
	} else {
		b = append(b, cfRow("emergency stop", "clear", dimStyle))
	}

	b = append(b, cfRow("allow_domains", strings.Join(cu.AllowDomains, ", "), inkStyle))
	b = append(b, cfRow("confirm_actions", strings.Join(computeruse.ConfirmActions(cu), ", "), inkStyle))
	channel := "terminal only"
	if strings.TrimSpace(cu.ConfirmChannel) == "telegram" {
		channel = "telegram, " + cu.ConfirmTimeout().String() + " then deny"
	}
	b = append(b, cfRow("confirm_channel", channel, inkStyle))
	b = append(b, cfRow("action log", computeruse.LogPath(cfg.WorkspaceDir), inkStyle))

	if err := computeruse.Preflight(cu, cfg.WorkspaceDir, executor); err != nil {
		b = append(b, cfRow("preflight", err.Error(), inkStyle))
	} else {
		b = append(b, cfRow("preflight", "runnable", dimStyle))
	}

	return strings.Join(b, "\n")
}

// loginCatalog is auth.LoginCatalog, swappable so tests can fail the fetch.
var loginCatalog = auth.LoginCatalog

// loginProviderList returns the loginable providers for the in-TUI login picker,
// each as an "id  name" string (bare id when omp reports no name). It fetches the
// omp auth-broker catalog on demand; a nil cfg, a fetch error, or an empty catalog
// yields nil so the picker simply shows nothing rather than a stale guess.
func loginProviderList(cfg *config.File) []string {
	out, _ := fetchLoginProviders(cfg)
	return out
}

// fetchLoginProviders is loginProviderList with the fetch error kept, so the
// login picker can say why its list holds only "(let omp choose)".
func fetchLoginProviders(cfg *config.File) ([]string, error) {
	if cfg == nil {
		return nil, nil
	}
	cat, err := loginCatalog(cfg)
	if err != nil {
		return nil, err
	}
	if len(cat) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(cat))
	for _, p := range cat {
		id := strings.TrimSpace(p.ID)
		if id == "" {
			continue
		}
		if name := strings.TrimSpace(p.Name); name != "" {
			out = append(out, id+"  "+name)
		} else {
			out = append(out, id)
		}
	}
	return out, nil
}
