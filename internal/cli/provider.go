package cli

import (
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/providerpause"
	"github.com/aeonfun/aeon-next/internal/remedy"
)

// cmdProvider shows the providers the engine has paused after a failure, with
// what to do about each, and lifts a pause once the operator fixed its cause
// (a new key, a fresh login) so the next tick does not wait it out.
func cmdProvider(args []string) int {
	const providerUsage = "usage: aeon provider [status] | aeon provider unpause <provider> [--no-git]"
	status := len(args) == 0 || (args[0] == "status" && len(args) == 1)
	var pos []string
	var set map[string]bool
	if !status {
		var err error
		if pos, set, err = splitArgs(args[1:], "--no-git"); err != nil || args[0] != "unpause" || len(pos) != 1 {
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			fmt.Fprintln(os.Stderr, providerUsage)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	now := time.Now().UTC()
	if status {
		active := providerpause.Active(cfg.WorkspaceDir, now)
		if len(active) == 0 {
			fmt.Println("no provider is paused")
			return 0
		}
		names := make([]string, 0, len(active))
		for p := range active {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			e := active[p]
			fmt.Printf("%s: %s until %s\n", p, e.Reason, e.Until.Format("2006-01-02 15:04 MST"))
			if r := remedy.For(remedy.Failure{Class: e.Reason, Provider: p, Until: e.Until}, remedy.Current()); r != "" {
				fmt.Println("  what to do: " + r)
			}
		}
		return 0
	}
	p := auth.CanonicalProvider(pos[0])
	noGit := set["--no-git"]
	// The run guard restores the record around every omp call, so a clear made
	// while a run is live would be undone: hold the run lock.
	return underRunLock(cfg.WorkspaceDir, "provider", 1, func() int {
		_, paused := providerpause.Check(cfg.WorkspaceDir, p, now)
		if err := providerpause.Clear(cfg.WorkspaceDir, p, now); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := providerpause.ClearAlerts(cfg.WorkspaceDir, p); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !paused {
			fmt.Printf("%s was not paused\n", p)
			return 0
		}
		fmt.Printf("%s unpaused; the next run tries it again\n", p)
		if noGit {
			return 0
		}
		committed, err := (gitpub.Git{}).Commit(cfg.WorkspaceDir, []string{providerpause.File, providerpause.AlertFile}, "aeon: unpause "+p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "commit:", err)
			return 1
		}
		if committed {
			fmt.Println("committed; run `aeon sync` so an Actions runner sees it")
		}
		return 0
	})
}

// withEnvKeys adds a row for each provider whose API key is in the
// environment and that subs does not list yet: a run uses that key (doctor
// counts it as a login), so auth status must not say "Not signed in".
func withEnvKeys(subs []auth.Subscription, getenv func(string) string) []auth.Subscription {
	have := map[string]bool{}
	for i, s := range subs {
		have[auth.CanonicalProvider(s.Provider)] = true
		// The anthropic row that is only the mapped Claude Code setup-token
		// names the var it came from and where it was set.
		if s.Name == auth.ClaudeCodeRowName {
			subs[i].Name = envSourceLabel(auth.ClaudeCodeTokenEnv)
		}
	}
	ids := omp.ProviderIDs()
	sort.Strings(ids)
	for _, id := range omp.ProvidersWithCreds(ids, getenv) {
		p := auth.CanonicalProvider(id)
		if have[p] {
			continue
		}
		have[p] = true
		key := ""
		for _, k := range omp.ProviderEnvKeys(id) {
			if getenv(k) != "" {
				key = k
				break
			}
		}
		if key == "ANTHROPIC_OAUTH_TOKEN" && auth.ClaudeCodeTokenMapped() {
			key = auth.ClaudeCodeTokenEnv
		}
		subs = append(subs, auth.Subscription{Provider: p, Name: envSourceLabel(key)})
	}
	return subs
}

// envSourceLabel is "KEY (daemon.env)" for a key the workspace daemon.env
// set, else "KEY (environment)".
func envSourceLabel(key string) string {
	from := "environment"
	if daemon.FromDaemonEnv(key) {
		from = "daemon.env"
	}
	return key + " (" + from + ")"
}
