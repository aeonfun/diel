package omp

import (
	"slices"
	"strings"
	"testing"
)

// outboundSecrets is every outbound-capable key a security skill can list.
var outboundSecrets = []string{
	"GH_TOKEN?", "GH_GLOBAL?", "GITLAB_TOKEN?",
	"RESEND_API_KEY?", "RESEND_FROM?", "SENDGRID_API_KEY?", "POSTMARK_API_TOKEN?",
	"SMTP_URL?", "SMTP_USER?", "SMTP_PASS?", "SSH_AUTH_SOCK?",
}

func outboundParent(actions bool, extra ...string) []string {
	p := []string{
		"PATH=/bin", "HOME=/home/op",
		"ANTHROPIC_API_KEY=sk-ant-engine",
		"GH_TOKEN=gh-token-value", "GITHUB_TOKEN=gh-token-value",
		"GH_GLOBAL=ghp-global-pat",
		"GITLAB_TOKEN=glpat-value",
		"RESEND_API_KEY=re-key-value", "RESEND_FROM=sec@example.org",
		"SENDGRID_API_KEY=sg-key-value", "POSTMARK_API_TOKEN=pm-token-value",
		"SMTP_URL=smtp://mail.example.org:587", "SMTP_USER=user", "SMTP_PASS=smtp-pass-value",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
	}
	if actions {
		p = append(p, "GITHUB_ACTIONS=true")
	}
	return append(p, extra...)
}

func outboundSpec(off bool) EnvSpec {
	var extra []string
	for _, s := range outboundSecrets {
		extra = append(extra, strings.TrimSuffix(s, "?"))
	}
	return EnvSpec{Providers: []string{"anthropic"}, GitHub: true, Extra: extra, NoOutbound: off}
}

// The withholding matrix: outbound off or on, local or Actions, every key a
// security skill can ask for.
func TestBuildEnvOutboundMatrix(t *testing.T) {
	email := []string{"RESEND_API_KEY", "RESEND_FROM", "SENDGRID_API_KEY", "POSTMARK_API_TOKEN", "SMTP_URL", "SMTP_USER", "SMTP_PASS"}
	cases := []struct {
		name    string
		actions bool
		off     bool
		want    map[string]string // "" means absent
	}{
		{"on/local", false, false, map[string]string{"GH_TOKEN": "ghp-global-pat", "GH_GLOBAL": "ghp-global-pat", "RESEND_API_KEY": "re-key-value", "SSH_AUTH_SOCK": "/tmp/agent.sock", "GITLAB_TOKEN": "glpat-value"}},
		{"on/actions", true, false, map[string]string{"GH_TOKEN": "ghp-global-pat", "GH_GLOBAL": "ghp-global-pat", "SMTP_PASS": "smtp-pass-value"}},
		{"off/local", false, true, map[string]string{"GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_GLOBAL": "", "SSH_AUTH_SOCK": "", "GITLAB_TOKEN": "", "GIT_CONFIG_NOSYSTEM": "1"}},
		{"off/actions", true, true, map[string]string{"GH_TOKEN": "gh-token-value", "GITHUB_TOKEN": "gh-token-value", "GH_GLOBAL": "", "GITLAB_TOKEN": "", "GIT_CONFIG_NOSYSTEM": ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := envMap(BuildEnv(outboundParent(c.actions), outboundSpec(c.off)))
			for k, want := range c.want {
				if m[k] != want {
					t.Errorf("%s = %q, want %q", k, m[k], want)
				}
			}
			for _, k := range email {
				if _, ok := m[k]; ok == c.off {
					t.Errorf("email key %s present=%v with outbound off=%v", k, ok, c.off)
				}
			}
			if m["ANTHROPIC_API_KEY"] != "sk-ant-engine" {
				t.Errorf("the run's own provider key must reach omp either way: %q", m["ANTHROPIC_API_KEY"])
			}
		})
	}
}

// Off, a local run reads GitHub only with the operator's read-only token.
func TestBuildEnvOutboundOffLocalReadToken(t *testing.T) {
	t.Parallel()
	parent := outboundParent(false, ReadTokenEnv+"=github_pat_readonly")
	m := envMap(BuildEnv(parent, outboundSpec(true)))
	if m["GH_TOKEN"] != "github_pat_readonly" {
		t.Fatalf("GH_TOKEN = %q, want the read-only token", m["GH_TOKEN"])
	}
	if m["GITHUB_TOKEN"] != "" || m[ReadTokenEnv] != "" {
		t.Fatalf("read token must reach the run only as GH_TOKEN: %v", m)
	}
	// No repository grant: no token at all, read-only or not.
	spec := outboundSpec(true)
	spec.GitHub = false
	if v := envMap(BuildEnv(parent, spec))["GH_TOKEN"]; v != "" {
		t.Fatalf("ungranted run got GH_TOKEN %q", v)
	}
	// A skill cannot list the read token under its own name.
	spec = outboundSpec(false)
	spec.Extra = append(spec.Extra, ReadTokenEnv)
	if v := envMap(BuildEnv(parent, spec))[ReadTokenEnv]; v != "" {
		t.Fatalf("%s forwarded through secrets", ReadTokenEnv)
	}
}

// A workflow that sets GH_TOKEN to the PAT on Actions does not slip it past
// outbound off.
func TestBuildEnvOutboundOffActionsPATAsToken(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "GITHUB_ACTIONS=true", "GH_TOKEN=ghp-global-pat", "GH_GLOBAL=ghp-global-pat"}
	m := envMap(BuildEnv(parent, EnvSpec{GitHub: true, NoOutbound: true}))
	if m["GH_TOKEN"] != "" {
		t.Fatalf("GH_TOKEN carried the PAT: %q", m["GH_TOKEN"])
	}
}

// gitlab-duo's provider key shares GITLAB_TOKEN's name; the run's own model
// credential is not withheld.
func TestBuildEnvOutboundOffKeepsOwnProviderKey(t *testing.T) {
	t.Parallel()
	parent := []string{"PATH=/bin", "GITLAB_TOKEN=glpat-model"}
	m := envMap(BuildEnv(parent, EnvSpec{Providers: []string{"gitlab-duo"}, GitHub: true, NoOutbound: true}))
	if m["GITLAB_TOKEN"] != "glpat-model" {
		t.Fatalf("own provider key withheld: %v", m)
	}
}

func TestOutboundWithheld(t *testing.T) {
	t.Parallel()
	if got := OutboundWithheld(outboundParent(false), outboundSpec(false)); got != nil {
		t.Fatalf("outbound on withheld %v", got)
	}
	local := OutboundWithheld(outboundParent(false), outboundSpec(true))
	for _, k := range []string{"GH_GLOBAL", "GITLAB_TOKEN", "RESEND_API_KEY", "SENDGRID_API_KEY", "POSTMARK_API_TOKEN", "SMTP_PASS", "SSH_AUTH_SOCK"} {
		if !slices.Contains(local, k) {
			t.Errorf("local withheld %v lacks %s", local, k)
		}
	}
	if !slices.IsSorted(local) {
		t.Errorf("not sorted: %v", local)
	}
	// With no PAT the operator's gh token is what a local run loses.
	got := OutboundWithheld([]string{"PATH=/bin", "GH_TOKEN=gho-login"}, EnvSpec{GitHub: true, NoOutbound: true})
	if !slices.Equal(got, []string{"GH_TOKEN"}) {
		t.Errorf("local gh login withheld = %v, want [GH_TOKEN]", got)
	}
	actions := OutboundWithheld(outboundParent(true), outboundSpec(true))
	if slices.Contains(actions, "GH_TOKEN") || slices.Contains(actions, "GITHUB_TOKEN") {
		t.Errorf("Actions keeps github.token, but withheld lists it: %v", actions)
	}
	if !slices.Contains(actions, "GH_GLOBAL") || !slices.Contains(actions, "RESEND_API_KEY") {
		t.Errorf("Actions withheld %v lacks GH_GLOBAL or RESEND_API_KEY", actions)
	}
}

func TestOutboundKey(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"GH_GLOBAL", "RESEND_API_KEY", "SMTP_PASS", "SENDGRID_API_KEY", "POSTMARK_API_TOKEN", "GITLAB_TOKEN"} {
		if !OutboundKey(k, true) || !OutboundKey(k, false) {
			t.Errorf("%s is outbound everywhere", k)
		}
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "SSH_AUTH_SOCK", "GIT_ASKPASS"} {
		if OutboundKey(k, true) || !OutboundKey(k, false) {
			t.Errorf("%s is outbound only off Actions", k)
		}
	}
	for _, k := range []string{"OPENROUTER_API_KEY", "PATH", "ETHERSCAN_API_KEY"} {
		if OutboundKey(k, false) {
			t.Errorf("%s is not outbound", k)
		}
	}
}
