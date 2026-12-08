package capability

import "testing"

// TestValidRejectsTypos: the catalog is closed, so a misspelled capability is
// invalid while the empty string (none declared) is allowed.
func TestValidRejectsTypos(t *testing.T) {
	for _, c := range []string{"deploy", "sign", "payment", "refund", "onchain_transfer", "account_settings", ""} {
		if !Valid(c) {
			t.Fatalf("%q should be valid", c)
		}
	}
	for _, c := range []string{"deploi", "wallet", "trade", "sudo"} {
		if Valid(c) {
			t.Fatalf("%q should be rejected", c)
		}
	}
}

// TestIsWriteSplitsByReversibility: irreversible / high-blast capabilities are
// write-capable; read-only ones are not.
func TestIsWriteSplitsByReversibility(t *testing.T) {
	for _, c := range []string{"deploy", "sign", "payment", "refund", "onchain_transfer", "repository_write", "computer_use", "publish", "account_settings"} {
		if !IsWrite(c) {
			t.Fatalf("%q should be write-capable", c)
		}
	}
	for _, c := range []string{"public_web_read", "repository_read", "external_api", "sends_notifications"} {
		if IsWrite(c) {
			t.Fatalf("%q should not be write-capable", c)
		}
	}
}

// TestRequiredExplicitWinsThenInfers: a declared capability is authoritative;
// otherwise it is inferred from the tool-name prefix; an unknown prefix needs
// none.
func TestRequiredExplicitWinsThenInfers(t *testing.T) {
	if got := Required("anything", "deploy"); got != "deploy" {
		t.Fatalf("explicit capability should win, got %q", got)
	}
	cases := map[string]string{
		"deploy.vercel":          "deploy",
		"sign.permit":            "sign",
		"pay.invoice":            "payment",
		"payment.card":           "payment",
		"onchain.transfer":       "onchain_transfer",
		"wallet.send":            "onchain_transfer",
		"computer.browser":       "computer_use",
		"mcp__computer_run":      "computer_use",
		"mcp__browser_navigate":  "computer_use",
		"browser_click":          "computer_use",
		"browserbase_start":      "computer_use",
		"mcp__browserbase_start": "computer_use",
		"web.search":             "",
		"read.file":              "",
		// A hyphenated server keeps its whole name, and the common browser
		// servers are mapped by it.
		"mcp__browser-use_browser_navigate": "computer_use",
		"browser-use.browser_navigate":      "computer_use",
		"mcp__playwright_browser_click":     "computer_use",
		"playwright.browser_navigate":       "computer_use",
		"mcp__puppeteer_puppeteer_click":    "computer_use",
		"mcp__chrome-devtools_click":        "computer_use",
		"mcp__Playwright_browser_click":     "computer_use",
		"deploy-bot.run":                    "deploy",
		"web-search.query":                  "",
	}
	for tool, want := range cases {
		if got := Required(tool, ""); got != want {
			t.Fatalf("Required(%q) = %q, want %q", tool, got, want)
		}
	}
}

// TestServerNameCutsLikeTheRunner: the server segment is the text before the
// first "." of a dotted entry, else before the first "_", and "-" never splits a
// name, so inference sees the same server the runner mounts the tool on.
func TestServerNameCutsLikeTheRunner(t *testing.T) {
	cases := map[string]string{
		"vercel.deploy":                     "vercel",
		"mcp__vercel_deploy":                "vercel",
		"mcp__browser-use_browser_navigate": "browser-use",
		"browser_use.navigate":              "browser_use",
		"browser":                           "browser",
	}
	for tool, want := range cases {
		if got := ServerName(tool); got != want {
			t.Fatalf("ServerName(%q) = %q, want %q", tool, got, want)
		}
	}
	if got := Infer("chrome_devtools"); got != "computer_use" {
		t.Fatalf("Infer(chrome_devtools) = %q, want computer_use", got)
	}
}

// TestModelCredentialsIsGrantOnly: a grant may carry model_credentials, a
// skill manifest may not declare it.
func TestModelCredentialsIsGrantOnly(t *testing.T) {
	if !Valid("model_credentials") || !GrantOnly("model_credentials") {
		t.Fatal("model_credentials should be a valid, grant-only capability")
	}
	if GrantOnly("repository_read") || IsWrite("model_credentials") {
		t.Fatal("only model_credentials is grant-only, and it is not a write capability")
	}
}

// TestMountNameNormalizesLikeOMP pins omp's mounted-name rule (v18.8.3,
// packages/coding-agent mcp tool naming): both parts lowercased, any run of
// characters outside [a-z0-9_] becomes one "_", repeats collapse, the ends are
// trimmed, and the server prefix is de-duplicated. A hyphenated server
// ("browser-use") mounts as mcp__browser_use_<tool>; asking omp for
// mcp__browser-use_<tool> fails every run with "Unknown tools in --tools".
func TestMountNameNormalizesLikeOMP(t *testing.T) {
	cases := []struct{ server, tool, want string }{
		{"browser-use", "browser_navigate", "mcp__browser_use_browser_navigate"},
		{"browser", "browser_navigate", "mcp__browser_navigate"},
		{"chrome-devtools", "chrome_devtools_click", "mcp__chrome_devtools_click"},
		{"My.Server", "Get-Thing", "mcp__my_server_get_thing"},
		{"-a--b-", "x__y", "mcp__a_b_x_y"},
		{"---", "!!", "mcp__server_tool"},
	}
	for _, c := range cases {
		if got := MountName(c.server, c.tool); got != c.want {
			t.Errorf("MountName(%q, %q) = %q, want %q", c.server, c.tool, got, c.want)
		}
	}
	if got := MountPrefix("browser-use"); got != "mcp__browser_use_" {
		t.Fatalf("MountPrefix(browser-use) = %q", got)
	}
}
