package cli

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestSubcommandHelp: `diel init --help` printed "unknown flag --help".
// Every command in the dispatch switch now answers -h/--help with its own
// usage lines and exits 0, without running.
func TestSubcommandHelp(t *testing.T) {
	src, err := os.ReadFile("cli.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	body = body[strings.Index(body, "func Main("):]
	body = body[:strings.Index(body, "\nfunc ")]
	var cmds []string
	for _, m := range regexp.MustCompile(`case ("[^:]+"):`).FindAllStringSubmatch(body, -1) {
		for _, c := range strings.Split(m[1], ",") {
			c = strings.Trim(strings.TrimSpace(c), `"`)
			if c != "" && !strings.HasPrefix(c, "-") && c != "help" && c != "version" {
				cmds = append(cmds, c)
			}
		}
	}
	if len(cmds) < 40 {
		t.Fatalf("parsed only %d commands from Main: %v", len(cmds), cmds)
	}
	for _, c := range cmds {
		for _, flag := range []string{"--help", "-h"} {
			var ok bool
			code, out := captureStdout(t, func() int {
				var code int
				code, ok = subcommandHelp([]string{c, flag})
				return code
			})
			if !ok || code != 0 {
				t.Fatalf("%s %s: handled=%v exit=%d", c, flag, ok, code)
			}
			if !strings.Contains(out, "diel "+c) {
				t.Fatalf("%s %s printed no usage for it:\n%s", c, flag, out)
			}
		}
	}

	// A wrapped command's own flags and a --var value are not help requests.
	for _, args := range [][]string{
		{"mcp", "proxy", "--", "server", "--help"},
		{"run", "digest", "--var", "--help"},
		{"init", "--force"},
	} {
		if _, ok := subcommandHelp(args); ok {
			t.Fatalf("%v was taken as a help request", args)
		}
	}
	// init --help shows init's line.
	_, out := captureStdout(t, func() int { c, _ := subcommandHelp([]string{"init", "--help"}); return c })
	if !strings.Contains(out, "diel init [--force] [--provider name]") || strings.Contains(out, "diel run ") {
		t.Fatalf("init --help:\n%s", out)
	}
}

// Asked-for help goes to stdout (so it pipes to a pager), "help <cmd>" shows
// only that command, and no usage line is listed twice.
func TestHelpStdoutAndPerCommand(t *testing.T) {
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("GH_GLOBAL", "x")
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		code, out := captureStdout(t, func() int { return Main(args) })
		if code != 0 || !strings.Contains(out, "diel run <skill>") {
			t.Fatalf("%v: exit %d, stdout missing the usage", args, code)
		}
	}
	code, out := captureStdout(t, func() int { return Main([]string{"help", "sync"}) })
	if code != 0 || strings.TrimSpace(out) != "Usage:\n"+strings.TrimRight(commandUsage("sync"), "\n") || strings.Count(out, "diel ") != 1 {
		t.Fatalf("help sync: exit %d\n%s", code, out)
	}
	if code := Main([]string{"help", "bogus"}); code != 2 {
		t.Fatalf("help bogus: exit %d, want 2", code)
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(usageText(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "diel ") && seen[l] {
			t.Errorf("usage line listed twice: %q", l)
		}
		seen[l] = true
	}
}

// `diel --help` used to be 85 flat lines of every command, CI plumbing
// included, and a typo printed all of it again. --help is now the everyday
// commands, `help all` the grouped full list, and a typo one suggestion.
func TestShortHelpAndTypos(t *testing.T) {
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("GH_GLOBAL", "x")
	_, short := captureStdout(t, func() int { return Main([]string{"--help"}) })
	if n := strings.Count(short, "\n  diel "); n < 10 || n > 14 {
		t.Fatalf("--help lists %d commands, want about 10:\n%s", n, short)
	}
	for _, plumbing := range []string{"run-event", "toolchain", "computer-use proxy", "mcp proxy", "auth seed"} {
		if strings.Contains(short, plumbing) {
			t.Errorf("--help shows %q", plumbing)
		}
	}
	if !strings.Contains(short, "diel help all") {
		t.Fatalf("--help does not point to help all:\n%s", short)
	}
	code, all := captureStdout(t, func() int { return Main([]string{"help", "all"}) })
	if code != 0 {
		t.Fatalf("help all: exit %d", code)
	}
	for _, group := range []string{"Everyday:", "Scheduling:", "Providers and auth:", "Security and grants:", "Operator and CI plumbing:"} {
		if !strings.Contains(all, "\n"+group+"\n") {
			t.Errorf("help all has no %q group", group)
		}
	}
	if !strings.Contains(all, "diel run-event") || !strings.Contains(all, "diel update migrate") {
		t.Fatal("help all lost a command")
	}
	for _, flag := range []string{"-h", "--help"} {
		code, out := captureStdout(t, func() int { return Main([]string{"help", flag}) })
		if code != 0 || out != short {
			t.Errorf("help %s: exit %d, want the short help", flag, code)
		}
	}

	for typo, want := range map[string]string{"statsu": "diel status", "enable": "diel pack enable", "providers": "diel auth providers", "lst": "diel skills", "bogus": ""} {
		code, stderr := captureStderr(t, func() int { return Main([]string{typo}) })
		first, _, _ := strings.Cut(stderr, "\n")
		if code != 2 || (want != "" && !strings.Contains(first, "Did you mean: "+want+"?")) || (want == "" && strings.Contains(first, "Did you mean")) {
			t.Errorf("%s: exit %d, first line %q", typo, code, first)
		}
		if strings.Contains(stderr, "run-event") || !strings.Contains(stderr, "diel help all") {
			t.Errorf("%s: a typo should print the short help, got:\n%s", typo, stderr)
		}
	}

	_, out := captureStdout(t, func() int { c, _ := subcommandHelp([]string{"init", "--help"}); return c })
	for _, flag := range []string{"--provider name", "--no-interactive", "--heartbeat", "--force"} {
		if !strings.Contains(out, "\n  "+flag) {
			t.Errorf("init --help does not explain %s:\n%s", flag, out)
		}
	}
}
