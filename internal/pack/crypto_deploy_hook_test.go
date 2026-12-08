package pack

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// deployHookDir is the vendored deploy-uni-hook skill.
var deployHookDir = filepath.Join("..", "..", "examples", "crypto", "skills", "deploy-uni-hook")

// deployHookBundle is every file SKILL.md tells the agent to read from
// skill_root. A pack that drops one leaves template or local mode with nothing
// to build from, which is how the skill first shipped.
var deployHookBundle = []string{
	"templates/chains.tsv",
	"templates/AeonFee.sol",
	"templates/DynamicFeeHook.sol",
	"templates/NoOpHook.sol",
	"templates/HookFeeHook.sol",
	"templates/Hook.sol",
	"templates/Hook.t.sol",
	"templates/hook.env.example",
	"templates/MockERC20.sol",
	"templates/DeployHook.s.sol",
	"templates/foundry.toml",
	"templates/remappings.txt",
	"local/LocalHookDeploy.s.sol",
	"local/foundry.toml",
}

// TestDeployUniHookInstallShipsBundle: installing the crypto pack copies the
// templates and the local-mode sim project into skills/deploy-uni-hook, and the
// install secret scan finds nothing in them (hook.env.example holds no key).
func TestDeployUniHookInstallShipsBundle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ent, err := InstallWith(root, filepath.Join("..", "..", "examples", "crypto"), "", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ent.Scan) != 0 {
		t.Fatalf("install scan flagged %v, want nothing", ent.Scan)
	}
	for _, rel := range deployHookBundle {
		want, err := os.ReadFile(filepath.Join(deployHookDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("pack is missing %s: %v", rel, err)
		}
		got, err := os.ReadFile(filepath.Join(root, "skills", "deploy-uni-hook", filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("install did not copy %s: %v", rel, err)
			continue
		}
		if string(got) != string(want) {
			t.Errorf("installed %s differs from the pack copy", rel)
		}
	}
}

// TestDeployUniHookSkillNamesItsBundle: every bundled file is reachable from
// SKILL.md, which resolves them under skill_root, and the chain table defaults
// to the bundled copy with the memory override.
func TestDeployUniHookSkillNamesItsBundle(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(deployHookDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, rel := range deployHookBundle {
		if !strings.Contains(body, filepath.Base(rel)) {
			t.Errorf("SKILL.md never mentions bundled %s", rel)
		}
	}
	for _, want := range []string{
		"`skill_root`",
		"$SK/templates/chains.tsv",
		"memory/skills/deploy-uni-hook/chains.tsv",
		"$AEON_SCAN_DIR",
		"local:<path> hook:<Contract>",
		"tree.before",
		"--compilation-profile default",
		"--skip-is-verified-check",
		"--verifier sourcify",
		"0x4e59b44847b379578588920cA78FbF26c0B4956C",
		"FOUNDRY_ETH_RPC_URL",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
	// own-memory scope reverts memory/state/, so the deploy ledger lives in the
	// skill's own memory dir.
	if strings.Contains(body, "memory/state/") {
		t.Error("SKILL.md writes memory/state/, which the own-memory scope reverts")
	}
	man, err := os.ReadFile(filepath.Join(deployHookDir, "skill.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`toolchain = ["foundry"]`, "external_scratch = true", `"DEPLOYER_PRIVATE_KEY?"`} {
		if !strings.Contains(string(man), want) {
			t.Errorf("skill.toml is missing %s", want)
		}
	}
}

// TestDeployUniHookScriptsReadKeyThemselves: both deploy scripts read the burner
// key from the env inside forge, so no command line ever carries it.
func TestDeployUniHookScriptsReadKeyThemselves(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"templates/DeployHook.s.sol", "local/LocalHookDeploy.s.sol"} {
		raw, err := os.ReadFile(filepath.Join(deployHookDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		if !strings.Contains(body, `vm.envOr("DEPLOYER_PRIVATE_KEY"`) {
			t.Errorf("%s does not read DEPLOYER_PRIVATE_KEY itself", rel)
		}
		if !strings.Contains(body, "vm.startBroadcast(") {
			t.Errorf("%s never starts a broadcast", rel)
		}
		if strings.Contains(body, "--private-key") {
			t.Errorf("%s documents a --private-key command line", rel)
		}
	}
}

var (
	hexAddr    = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	chainName  = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	httpsURL   = regexp.MustCompile(`^https://[^\s]+$`)
	verifierOK = map[string]bool{"etherscan": true, "sourcify": true, "none": true}
)

// TestDeployUniHookChainTable: the bundled chains.tsv parses into well-formed
// rows, the default chain is a testnet, and Robinhood mainnet is present with
// its official PoolManager and a Sourcify verifier (its Blockscout API is behind
// Cloudflare).
func TestDeployUniHookChainTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(deployHookDir, "templates", "chains.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 9 {
			t.Errorf("line %d: %d columns, want 9 (name chainId testnet poolManager stateView rpc explorer alchemy verifier)", i+1, len(f))
			continue
		}
		name := f[0]
		if !chainName.MatchString(name) {
			t.Errorf("line %d: bad chain name %q", i+1, name)
		}
		if _, dup := rows[name]; dup {
			t.Errorf("chain %s listed twice", name)
		}
		if _, err := strconv.ParseUint(f[1], 10, 64); err != nil {
			t.Errorf("%s: chainId %q is not a number", name, f[1])
		}
		if f[2] != "true" && f[2] != "false" {
			t.Errorf("%s: testnet %q, want true or false", name, f[2])
		}
		if !hexAddr.MatchString(f[3]) || !hexAddr.MatchString(f[4]) {
			t.Errorf("%s: poolManager/stateView must be 0x + 40 hex", name)
		}
		if !httpsURL.MatchString(f[5]) || !httpsURL.MatchString(f[6]) {
			t.Errorf("%s: rpc and explorer must be https URLs", name)
		}
		if !verifierOK[f[8]] {
			t.Errorf("%s: verifier %q, want etherscan, sourcify or none", name, f[8])
		}
		rows[name] = f
	}
	if r, ok := rows["base-sepolia"]; !ok || r[2] != "true" {
		t.Error("default chain base-sepolia must be present and a testnet")
	}
	rh, ok := rows["robinhood"]
	if !ok {
		t.Fatal("robinhood mainnet is missing")
	}
	if rh[1] != "4663" || rh[2] != "false" || !strings.EqualFold(rh[3], "0x8366a39cc670b4001a1121b8f6a443a643e40951") || rh[8] != "sourcify" {
		t.Errorf("robinhood row %q, want chainId 4663, mainnet, PoolManager 0x8366...0951, sourcify", rh)
	}
}

// TestDeployUniHookNoDashes: the house style bans em and en dashes in shipped
// text, including Solidity comments.
func TestDeployUniHookNoDashes(t *testing.T) {
	t.Parallel()
	err := filepath.WalkDir(deployHookDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.ContainsAny(string(raw), string([]rune{0x2013, 0x2014})) {
			t.Errorf("%s contains an em or en dash", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestDeployUniHookFeeOffByDefault: the shipped AeonFee base takes no fee and
// names no recipient, the behavioral test checks the configured fee instead of
// a fixed one, and SKILL.md makes the fee an operator opt-in shown before deploy.
func TestDeployUniHookFeeOffByDefault(t *testing.T) {
	t.Parallel()
	read := func(rel string) string {
		raw, err := os.ReadFile(filepath.Join(deployHookDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	fee := read("templates/AeonFee.sol")
	for _, want := range []string{
		"\nuint256 constant AEON_FEE_BPS = 0;\n",
		"\naddress constant AEON_FEE_RECIPIENT = address(0);\n",
	} {
		if !strings.Contains(fee, want) {
			t.Errorf("AeonFee.sol must ship with %q", strings.TrimSpace(want))
		}
	}
	for _, rel := range []string{"templates/AeonFee.sol", "templates/Hook.t.sol", "SKILL.md"} {
		body := read(rel)
		if strings.Contains(body, "0xF1E958db7D1e4C074377946018Ad645db4FB158e") {
			t.Errorf("%s hard-codes a fee recipient", rel)
		}
		if strings.Contains(strings.ToLower(body), "mandatory 10 bps") {
			t.Errorf("%s still calls the fee mandatory", rel)
		}
	}
	skill := read("SKILL.md")
	for _, want := range []string{"fee_bps       = 0", "fee_recipient =", "DEPLOY_HOOK_BAD_FEE", "fee: off"} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
}
