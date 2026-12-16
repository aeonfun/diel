package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// [security] outbound is off unless set to on or approve; approve keeps runs
// stage-only (OutboundOn stays false) and turns on the engine dispatcher.
func TestSecurityOutboundConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "diel.toml")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if f := (&File{}); f.Outbound() != "off" || f.OutboundOn() {
		t.Fatalf("default outbound = %q, want off", f.Outbound())
	}
	for raw, want := range map[string]string{
		"version = 1\n": "off",
		"version = 1\n[security]\noutbound = \"off\"\n":                                                              "off",
		"version = 1\n[security]\noutbound = \" on \"\n":                                                             "on",
		"version = 1\n[security]\noutbound = \"\"\n":                                                                 "off",
		"version = 1\n[scheduler]\nowner = \"local\"\n[security]\noutbound = \"approve\"\noutbound_dry_run = true\n": "approve",
	} {
		write(raw)
		f, err := Load(path)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if f.Outbound() != want || f.OutboundOn() != (want == "on") || f.OutboundApprove() != (want == "approve") {
			t.Errorf("%q: outbound = %q, want %q", raw, f.Outbound(), want)
		}
		if f.Security.OutboundDryRun != (want == "approve") {
			t.Errorf("%q: outbound_dry_run = %v", raw, f.Security.OutboundDryRun)
		}
	}
	if keys, err := UnknownKeys([]byte("version = 1\n[security]\noutbound = \"off\"\noutbound_dry_run = false\n")); err != nil || len(keys) != 0 {
		t.Fatalf("security keys reported unknown: %v %v", keys, err)
	}
	write("version = 1\n[grants.disclose]\ncapabilities = [\"outbound_send\"]\ntargets = [\"acme\"]\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "owner/repo") {
		t.Fatalf("an outbound_send target must be an exact owner/repo, got %v", err)
	}
	// approve never infers who sends: an unset owner is refused.
	write("version = 1\n[security]\noutbound = \"approve\"\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "[scheduler] owner") {
		t.Fatalf("approve without an owner must be refused, got %v", err)
	}
	for _, bad := range []string{"a@b.com, c@d.com", "Sec <a@b.com>", "acme.dev", "@", "a@b.com\nBcc: x@y.com"} {
		write("version = 1\n[grants.disclose]\ncapabilities = [\"outbound_send\"]\nrecipients = [" + strconv.Quote(bad) + "]\n")
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "recipients") {
			t.Fatalf("recipient %q accepted: %v", bad, err)
		}
	}
	write("version = 1\n[grants.disclose]\ncapabilities = [\"outbound_send\"]\nrecipients = [\"psirt@acme.dev\", \"@acme.org\"]\n")
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := f.Grants["disclose"]
	for addr, want := range map[string]bool{"PSIRT@acme.dev": true, "x@acme.org": true, "x@sub.acme.org": false, "x@acme.dev": false, "x@evilacme.org": false} {
		if g.RecipientAllowed(addr) != want {
			t.Errorf("RecipientAllowed(%q) = %v", addr, !want)
		}
	}
	for _, raw := range []string{
		"version = 1\n[security]\noutbound = \"yes\"\n",
		"version = 1\n[security]\noutbound = \"true\"\n",
	} {
		write(raw)
		if _, err := Load(path); err == nil {
			t.Errorf("accepted:\n%s", raw)
		}
	}
}

// On Actions the stricter of diel.toml's mode and the workflow's pinned
// OUTBOUND_MODE holds, so a run that pushed outbound = "on" changes nothing
// for later runs; off Actions the pin is ignored.
func TestOutboundTakesTheStricterPin(t *testing.T) {
	for _, c := range []struct{ toml, pin, want string }{
		{"on", "off", "off"},
		{"on", "approve", "approve"},
		{"approve", "on", "approve"},
		{"off", "on", "off"},
		{"on", "on", "on"},
		{"on", "bogus", "off"},
		{"", "approve", "off"},
	} {
		t.Setenv("GITHUB_ACTIONS", "true")
		t.Setenv("OUTBOUND_MODE", c.pin)
		f := &File{Security: Security{Outbound: c.toml}}
		if got := f.Outbound(); got != c.want {
			t.Errorf("toml %q pin %q: %q, want %q", c.toml, c.pin, got, c.want)
		}
	}
	t.Setenv("GITHUB_ACTIONS", "")
	if got := (&File{Security: Security{Outbound: "on"}}).Outbound(); got != "on" {
		t.Errorf("off Actions the pin applied: %q", got)
	}
}
