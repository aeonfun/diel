package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestCollectAnswers(t *testing.T) {
	script := strings.Join([]string{
		"1",                         // Claude
		"devs", "ship", "no dashes", // strategy
		"", "", // soul
		"", "", // no Telegram, no Slack
		"y",            // advanced
		"", "smol", "", // models
		"2026-10-01", "70", "15", // usage
		"y", "y", "n", // maintenance/prs/evolve
		"owner/aeon", // github source
	}, "\n") + "\n"
	def := initAnswers{Provider: "auto", UsageTarget: 80, Reserve: 10, MaintenanceEnabled: false}
	a := collectAnswers(strings.NewReader(script), io.Discard, def)
	if a.Provider != "anthropic" || a.ModelSmall != "smol" {
		t.Fatalf("provider block: %+v", a)
	}
	// A blank answer takes the chosen provider's default.
	if a.ModelStandard != config.DefaultModel("anthropic", "standard") || a.ModelTop != config.DefaultModel("anthropic", "top") {
		t.Fatalf("blank model answers should take the anthropic defaults: %+v", a)
	}
	if a.RenewalDate != "2026-10-01" || a.UsageTarget != 70 || a.Reserve != 15 {
		t.Fatalf("usage: %+v", a)
	}
	if !a.MaintenanceEnabled || !a.AllowPRs || a.EnableEvolve {
		t.Fatalf("policy: %+v", a)
	}
	if a.SourceRepo != "owner/aeon" {
		t.Fatalf("source repo: %q", a.SourceRepo)
	}
	if !strings.Contains(a.Strategy, "ship") {
		t.Fatalf("strategy not built: %q", a.Strategy)
	}
}

// The first-run interview used to ask 17 questions in omp jargon. It now asks
// which AI in plain words, keeps the advanced ones behind one no-by-default
// question, and rejects answers that would break the config.
func TestCollectAnswersPlainAndValidated(t *testing.T) {
	def := initAnswers{Provider: "auto", UsageTarget: 80, Reserve: 10, MaintenanceEnabled: true, SourceRepo: "aeonfun/aeon-next", SourceRef: "v1"}
	var out strings.Builder
	// Enter everywhere: auto, no strategy, no channels, no advanced setup.
	a := collectAnswers(strings.NewReader(strings.Repeat("\n", 9)), &out, def)
	if a.Provider != "auto" || a.ModelTop != "" || a.UsageTarget != 80 || !a.MaintenanceEnabled || a.SourceRepo != "aeonfun/aeon-next" || a.SourceRef != "v1" {
		t.Fatalf("all defaults: %+v", a)
	}
	for _, jargon := range []string{"omp provider", "model selector", "reserve percent", "state-only"} {
		if strings.Contains(out.String(), jargon) {
			t.Errorf("the default interview still says %q:\n%s", jargon, out.String())
		}
	}
	if !strings.Contains(out.String(), "Which AI do you use?") || strings.Contains(out.String(), "model for most jobs") {
		t.Fatalf("interview:\n%s", out.String())
	}

	for _, c := range []struct{ in, want string }{
		{"3", "xai-oauth"},
		{"claude", "anthropic"},
		{"5\nclaud\nchatgpt", "openai-codex"},
		{"9\n4", "openrouter"},
	} {
		out.Reset()
		a := collectAnswers(strings.NewReader(c.in+strings.Repeat("\n", 9)), &out, def)
		if a.Provider != c.want {
			t.Errorf("%q: provider %q, want %q\n%s", c.in, a.Provider, c.want, out.String())
		}
	}
	if !strings.Contains(out.String(), "type a number from 1 to 6") {
		t.Fatalf("a bad choice is not explained:\n%s", out.String())
	}
	out.Reset()
	collectAnswers(strings.NewReader("5\nclaud\nchatgpt"+strings.Repeat("\n", 9)), &out, def)
	if !strings.Contains(out.String(), `"claud" is not a provider Aeon Next knows; did you mean claude?`) {
		t.Fatalf("an unknown provider gets no hint:\n%s", out.String())
	}

	// Advanced answers that do not parse are asked again.
	script := "\n\n\n\n\n\n\n\ny\n\n\n\n15/09/2026\n2026-09-15\n150\n70\n\n\n\n\nnot a repo\no/r\n"
	out.Reset()
	a = collectAnswers(strings.NewReader(script), &out, def)
	if a.RenewalDate != "2026-09-15" || a.UsageTarget != 70 || a.SourceRepo != "o/r" || a.SourceRef != "" {
		t.Fatalf("advanced: %+v\n%s", a, out.String())
	}
}

// Channel secrets used to be read with the echoing prompt and raw env names.
func TestCollectAnswersChannels(t *testing.T) {
	var out strings.Builder
	script := "\n\n\n\n\n\ny\n123:abc\n-100\ny\nhttps://hooks.slack.com/x\n\n"
	a := collectAnswers(strings.NewReader(script), &out, initAnswers{Provider: "auto"})
	if a.TelegramToken != "123:abc" || a.TelegramChat != "-100" || a.SlackWebhook != "https://hooks.slack.com/x" {
		t.Fatalf("channels: %+v", a)
	}
	if strings.Count(out.String(), "(hidden as you type)") != 2 || !strings.Contains(out.String(), "@BotFather") {
		t.Fatalf("channel prompts:\n%s", out.String())
	}
}
