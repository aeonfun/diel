package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/mattn/go-isatty"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/setup"
)

// initAnswers is the result of the `aeon init` interview (§15). It is an
// alias for setup.Answers so the interview and the TUI first-run wizard share one
// apply path and can never drift.
type initAnswers = setup.Answers

// stdinIsTTY reports whether init is attached to an interactive terminal. When
// it is not (CI, a pipe, </dev/null), init stays non-interactive so automation
// is unchanged. A var so tests can stand in for a terminal.
var stdinIsTTY = func() bool { return isTTY(os.Stdin) }

// isTTY reports whether f is a terminal. A character device is not enough:
// /dev/null is one, and a script that redirects stdin from it must not get an
// interview.
func isTTY(f *os.File) bool {
	fd := f.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func ask(r *bufio.Reader, w io.Writer, prompt, def string) string {
	if def != "" {
		fmt.Fprintf(w, "%s [%s]: ", prompt, def)
	} else {
		fmt.Fprintf(w, "%s: ", prompt)
	}
	line, _ := r.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		return def
	}
	return line
}

// askValid is ask until check accepts the answer (check returns the value to
// keep, or a hint on why it is not one). Input that ends takes def.
func askValid(r *bufio.Reader, w io.Writer, prompt, def string, check func(string) (string, string)) string {
	for {
		if def != "" {
			fmt.Fprintf(w, "%s [%s]: ", prompt, def)
		} else {
			fmt.Fprintf(w, "%s: ", prompt)
		}
		line, err := r.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			if err != nil {
				fmt.Fprintln(w)
			}
			return def
		}
		v, hint := check(line)
		if hint == "" {
			return v
		}
		fmt.Fprintf(w, "  %s\n", hint)
		if err != nil {
			return def
		}
	}
}

func askYN(r *bufio.Reader, w io.Writer, prompt string, def bool) bool {
	d := "y/N"
	if def {
		d = "Y/n"
	}
	v := askValid(r, w, prompt+" ["+d+"]", "", func(s string) (string, string) {
		switch strings.ToLower(s) {
		case "y", "yes":
			return "y", ""
		case "n", "no":
			return "n", ""
		}
		return "", "please answer y or n"
	})
	if v == "" {
		return def
	}
	return v == "y"
}

// hiddenInput reports whether askHidden can read from a terminal with the
// echo off. A var so tests read answers from a plain reader.
var hiddenInput = func() bool { return initStdin == os.Stdin && isTTY(os.Stdin) }

// askHidden reads a secret answer: on a terminal it is not shown as it is
// typed, so a token does not stay on screen or in the scrollback.
func askHidden(r *bufio.Reader, w io.Writer, prompt string) string {
	fmt.Fprintf(w, "%s (hidden as you type): ", prompt)
	if r.Buffered() == 0 && hiddenInput() {
		raw, err := term.ReadPassword(os.Stdin.Fd())
		fmt.Fprintln(w)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

// aiChoices are the interview's answers to "Which AI do you use?", each the
// provider id it writes. "" is the free-form choice.
var aiChoices = []struct{ label, provider string }{
	{"Claude subscription (Pro or Max)", "anthropic"},
	{"ChatGPT subscription (Plus or Pro, through Codex)", "openai-codex"},
	{"Grok subscription (SuperGrok or X Premium+)", "xai-oauth"},
	{"OpenRouter API key (many models, pay as you go)", "openrouter"},
	{"Another one (you type its name)", ""},
	{"Not sure yet: use whichever I sign in to", "auto"},
}

// checkProvider accepts a provider id or a common name for one ("claude",
// "chatgpt", "grok") and returns the id aeon.toml takes; an unknown one gets
// the nearest id as a hint.
func checkProvider(s string) (string, string) {
	if auth.KnownProvider(s) {
		return auth.CanonicalProvider(s), ""
	}
	best, bestD := "", 4
	for _, id := range append([]string{"claude", "chatgpt", "codex", "grok", "gemini", "copilot"}, auth.KnownProviders()...) {
		if d := editDistance(strings.ToLower(s), id); d < bestD {
			best, bestD = id, d
		}
	}
	if best != "" {
		return "", fmt.Sprintf("%q is not a provider Aeon Next knows; did you mean %s? (aeon auth providers lists them all)", s, best)
	}
	return "", fmt.Sprintf("%q is not a provider Aeon Next knows; try claude, chatgpt, grok or openrouter (aeon auth providers lists them all)", s)
}

// askProvider asks which AI runs the skills and returns its provider id.
func askProvider(r *bufio.Reader, w io.Writer, def string) string {
	def = auth.CanonicalProvider(def)
	defIdx := 5
	for i, c := range aiChoices {
		if c.provider == def {
			defIdx = i + 1
		}
	}
	for i, c := range aiChoices {
		fmt.Fprintf(w, "  %d) %s\n", i+1, c.label)
	}
	pick := askValid(r, w, "  your choice", strconv.Itoa(defIdx), func(s string) (string, string) {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(aiChoices) {
			return s, ""
		}
		// A provider name typed here is taken as is.
		if id, hint := checkProvider(s); hint == "" {
			return id, ""
		}
		return "", fmt.Sprintf("type a number from 1 to %d", len(aiChoices))
	})
	n, err := strconv.Atoi(pick)
	if err != nil {
		return pick
	}
	if p := aiChoices[n-1].provider; p != "" {
		return p
	}
	other := def
	if other == "auto" {
		other = ""
	}
	if p := askValid(r, w, "  its name (for example zai, kimi-code, github-copilot)", other, checkProvider); p != "" {
		return p
	}
	return "auto"
}

// collectAnswers runs the onboarding interview against r/w. It is separated from
// file writes so the flow is driven by a plain reader and stays testable.
func collectAnswers(r io.Reader, w io.Writer, def initAnswers) initAnswers {
	br := bufio.NewReader(r)
	a := def
	fmt.Fprintln(w, "Aeon Next setup. Press Enter to keep the answer in [brackets].")

	fmt.Fprintln(w, "\n1. Which AI do you use?")
	a.Provider = askProvider(br, w, def.Provider)

	fmt.Fprintln(w, "\n2. What is this agent for? (goes in STRATEGY.md; blank keeps the default)")
	audience := ask(br, w, "  who is it for (for example: me, my team, my users)", "")
	priority := ask(br, w, "  its top priority", "")
	constraint := ask(br, w, "  one rule it must never break", "")
	a.Strategy = setup.RenderStrategy(audience, priority, constraint)

	fmt.Fprintln(w, "\n3. Its voice (goes in soul/; blank = plain and neutral)")
	a.SoulIdentity = ask(br, w, "  its personality or point of view", "")
	a.SoulStyle = ask(br, w, "  how it writes", "")

	fmt.Fprintln(w, "\n4. Where should it send results? (kept in a private file outside this folder, never committed)")
	if askYN(br, w, "  Telegram?", false) {
		fmt.Fprintln(w, "  Make a bot: message @BotFather on Telegram, send /newbot, copy the token.")
		a.TelegramToken = askHidden(br, w, "  bot token")
		if a.TelegramToken != "" {
			fmt.Fprintln(w, "  Send your bot a message, then open https://api.telegram.org/bot<token>/getUpdates and copy chat.id.")
			a.TelegramChat = ask(br, w, "  chat id", "")
		}
	}
	if askYN(br, w, "  Slack?", false) {
		fmt.Fprintln(w, "  In Slack: create an app, turn on Incoming Webhooks, add one to a channel, copy its URL.")
		a.SlackWebhook = askHidden(br, w, "  webhook URL")
	}

	fmt.Fprintln(w, "\n5. Advanced setup")
	if !askYN(br, w, "  change models, usage limits, self-maintenance or the GitHub engine source?", false) {
		return a
	}
	fmt.Fprintln(w, "  Models: each job size runs on the model shown. Enter keeps it; blank uses the provider's default.")
	d := config.DefaultModels[auth.CanonicalProvider(a.Provider)]
	a.ModelStandard = ask(br, w, "  model for most jobs", firstNonEmpty(def.ModelStandard, d.Standard))
	a.ModelSmall = ask(br, w, "  model for small, quick jobs", firstNonEmpty(def.ModelSmall, d.Small))
	a.ModelTop = ask(br, w, "  model for the hardest jobs", firstNonEmpty(def.ModelTop, d.Top))

	fmt.Fprintln(w, "  Usage: scheduled skills hold back so your subscription lasts until it renews.")
	a.RenewalDate = askValid(br, w, "  date your subscription renews (YYYY-MM-DD, blank = none)", def.RenewalDate, func(s string) (string, string) {
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return "", "write the date as YYYY-MM-DD, for example 2026-09-15"
		}
		return s, ""
	})
	a.UsageTarget = askPercent(br, w, "  pause scheduled skills at this percent of your plan used", def.UsageTarget)
	a.Reserve = askPercent(br, w, "  always leave this percent unused for your own work", def.Reserve)

	a.MaintenanceEnabled = askYN(br, w, "  let skills that maintain this agent run on their schedule?", def.MaintenanceEnabled)
	a.AllowPRs = askYN(br, w, "  let them open pull requests for you to review?", def.AllowPRs)
	a.EnableEvolve = askYN(br, w, "  turn on evolve (it proposes fixes to failing skills)?", def.EnableEvolve)

	fmt.Fprintln(w, "  GitHub Actions builds the Aeon Next engine from this repo. Enter keeps it.")
	a.SourceRepo = askValid(br, w, "  engine repo (owner/name)", def.SourceRepo, func(s string) (string, string) {
		if !setup.ValidRepoSlug(s) {
			return "", "write it as owner/name, for example aeonfun/aeon-next"
		}
		return s, ""
	})
	if a.SourceRepo != def.SourceRepo {
		// The default's ref belongs to the default's repo.
		a.SourceRef = ""
	}
	return a
}

// askPercent asks for a whole percent from 1 to 99.
func askPercent(r *bufio.Reader, w io.Writer, prompt string, def int) int {
	s := askValid(r, w, prompt, strconv.Itoa(def), func(s string) (string, string) {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "%")); err == nil && n >= 1 && n <= 99 {
			return strconv.Itoa(n), ""
		}
		return "", "type a whole number from 1 to 99"
	})
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// reviewInit prints the closing summary: config files, grants, enabled skills,
// and what runs next.
func reviewInit(w io.Writer, cfg *config.File, enabled []string, due []string) {
	fmt.Fprintln(w, "\nReview")
	fmt.Fprintf(w, "  config: %s\n", cfg.Path)
	fmt.Fprintf(w, "  files: AGENTS.md, STRATEGY.md, soul/, memory/\n")
	if repo := strings.TrimSpace(cfg.Actions.SourceRepo); repo != "" {
		fmt.Fprintf(w, "  GitHub Actions engine: %s\n", repo)
	} else {
		fmt.Fprintln(w, "  GitHub Actions engine: built from this repo")
	}
	if len(cfg.Grants) == 0 {
		fmt.Fprintln(w, "  grants: none")
	} else {
		names := make([]string, 0, len(cfg.Grants))
		for n := range cfg.Grants {
			names = append(names, n)
		}
		fmt.Fprintf(w, "  grants: %s\n", strings.Join(names, ", "))
	}
	if len(enabled) == 0 {
		fmt.Fprintln(w, "  enabled skills: none")
	} else {
		fmt.Fprintf(w, "  enabled skills: %s\n", strings.Join(enabled, ", "))
	}
	if len(due) == 0 {
		fmt.Fprintln(w, "  next runs: nothing due now")
	} else {
		fmt.Fprintf(w, "  next runs (due now): %s\n", strings.Join(due, ", "))
	}
}
