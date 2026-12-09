package auth

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/omp"
)

func TestCanonicalProvider(t *testing.T) {
	cases := map[string]string{
		"claude-pro": "anthropic",
		"chatgpt":    "openai-codex",
		"codex":      "openai-codex",
		"kimi":       "kimi-code",
		"glm":        "zai",
		"cursor":     "cursor",
		"auto":       "auto",
		"":           "auto",
	}
	for in, want := range cases {
		if got := CanonicalProvider(in); got != want {
			t.Fatalf("%q: got %s want %s", in, got, want)
		}
	}
}

func TestParseSubscriptions(t *testing.T) {
	raw := []byte(`{
  "capacity": {"anthropic": {}, "openai-codex": {}},
  "reports": [
    {"provider": "anthropic", "metadata": {"email": "a@example.com", "planType": "pro"}},
    {"provider": "openai-codex", "metadata": {"planType": "plus"}}
  ]
}`)
	subs, err := ParseSubscriptions(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 2 {
		t.Fatalf("len %d", len(subs))
	}
	by := map[string]Subscription{}
	for _, s := range subs {
		by[s.Provider] = s
	}
	if by["anthropic"].Account != "a@example.com" || by["anthropic"].Plan != "pro" {
		t.Fatalf("%+v", by["anthropic"])
	}
}

func TestParseEmptySubscriptions(t *testing.T) {
	subs, err := ParseSubscriptions([]byte(`{"capacity":{},"reports":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 0 {
		t.Fatalf("%v", subs)
	}
}

func TestPickSelector(t *testing.T) {
	models := []Model{
		{Provider: "anthropic", ID: "claude-3-opus-20240229", Selector: "anthropic/claude-3-opus-20240229"},
		{Provider: "anthropic", ID: "claude-3-5-haiku-20241022", Selector: "anthropic/claude-3-5-haiku-20241022"},
		{Provider: "anthropic", ID: "claude-sonnet-4-5", Selector: "anthropic/claude-sonnet-4-5"},
		{Provider: "openai-codex", ID: "gpt-5.4-mini", Selector: "openai-codex/gpt-5.4-mini"},
	}
	if got := PickSelector(models, "anthropic", "small"); got != "anthropic/claude-3-5-haiku-20241022" {
		t.Fatalf("small %s", got)
	}
	if got := PickSelector(models, "anthropic", "standard"); got != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("standard %s", got)
	}
	if got := PickSelector(models, "openai-codex", "small"); got != "openai-codex/gpt-5.4-mini" {
		t.Fatalf("codex %s", got)
	}
}

// A concrete model id must resolve to a real catalog entry or return "" - it must
// never fuzzily fall back to an unrelated default (finding 11: a bare
// `claude-sonnet-5` used to score against `sonnet` and win the retired
// `claude-3-5-sonnet-...`, silently running a dead model).
func TestPickSelectorConcreteIdNoFuzzyFallback(t *testing.T) {
	models := []Model{
		{Provider: "anthropic", ID: "claude-3-5-sonnet-20240620", Selector: "anthropic/claude-3-5-sonnet-20240620"},
		{Provider: "anthropic", ID: "claude-sonnet-4-5", Selector: "anthropic/claude-sonnet-4-5"},
	}
	// Absent concrete id -> "" (caller passes it through verbatim), NOT the stale
	// sonnet entry a substring score would otherwise pick.
	if got := PickSelector(models, "anthropic", "claude-sonnet-5"); got != "" {
		t.Fatalf("absent concrete id: want \"\", got %q", got)
	}
	// Present concrete id resolves, by bare id or by full selector.
	if got := PickSelector(models, "anthropic", "claude-sonnet-4-5"); got != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("present by id: got %q", got)
	}
	if got := PickSelector(models, "anthropic", "anthropic/claude-sonnet-4-5"); got != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("present by selector: got %q", got)
	}
	// Capability tiers keep fuzzy matching (unchanged behavior).
	if got := PickSelector(models, "anthropic", "standard"); got == "" {
		t.Fatal("tier word standard should still fuzzy-match")
	}
}

// TestPickSelectorTierDiversity pins the capability-tier axis of PickSelector,
// the resolution path the live suite's AEON_LIVE_MODEL pin otherwise bypasses
// (it forces one model for every tier). Two catalog shapes:
//
//   - A clean ladder (haiku/sonnet/opus) resolves small/standard/top to three
//     DISTINCT, capability-appropriate selectors. This is the anthropic case the
//     live A16 exercises against the real catalog.
//   - A catalog whose ids carry no tier keyword (openai-codex gpt-5.x, xai grok-4.x)
//     has no genuine "top" model, so scoreModel returns 0 for every entry and `best`
//     stays pool[0] - the first catalog row, regardless of capability. Requesting
//     `top` on such a backend therefore silently yields pool[0] (here a *mini* model).
//     This is the degeneration finding: only anthropic ships a real 3-tier ladder;
//     the tier axis is not honored for keyword-less catalogs (same failure family as
//     the finding-11 concrete-id remap). Left as documented behavior per the test-only
//     decision, pinned here so a future PickSelector change is a conscious one.
func TestPickSelectorTierDiversity(t *testing.T) {
	ladder := []Model{
		{Provider: "anthropic", ID: "claude-haiku-4-5", Selector: "anthropic/claude-haiku-4-5"},
		{Provider: "anthropic", ID: "claude-sonnet-5", Selector: "anthropic/claude-sonnet-5"},
		{Provider: "anthropic", ID: "claude-opus-4-1", Selector: "anthropic/claude-opus-4-1"},
	}
	small := PickSelector(ladder, "anthropic", "small")
	std := PickSelector(ladder, "anthropic", "standard")
	top := PickSelector(ladder, "anthropic", "top")
	if !strings.Contains(small, "haiku") {
		t.Errorf("small -> %q, want a haiku model", small)
	}
	if !strings.Contains(std, "sonnet") {
		t.Errorf("standard -> %q, want a sonnet model", std)
	}
	if !strings.Contains(top, "opus") {
		t.Errorf("top -> %q, want an opus model", top)
	}
	if small == std || std == top || small == top {
		t.Errorf("tiers must resolve to distinct models: small=%q standard=%q top=%q", small, std, top)
	}
	// Legacy tier aliases "smol" (small) and "slow" (top) still resolve the same
	// way. ResolveModel no longer emits them (it returns the clean tier name now),
	// but PickSelector keeps recognizing them defensively for any stored records.
	if got := PickSelector(ladder, "anthropic", "smol"); got != small {
		t.Errorf("smol should resolve like small: got %q want %q", got, small)
	}
	if got := PickSelector(ladder, "anthropic", "slow"); got != top {
		t.Errorf("slow should resolve like top: got %q want %q", got, top)
	}

	// A catalog with no top-keyword model: top used to fall to pool[0], here the
	// mini. A small mark now counts against top, so the plain model wins.
	flat := []Model{
		{Provider: "openai-codex", ID: "gpt-5.4-mini", Selector: "openai-codex/gpt-5.4-mini"},
		{Provider: "openai-codex", ID: "gpt-5.5", Selector: "openai-codex/gpt-5.5"},
	}
	if got := PickSelector(flat, "openai-codex", "top"); got != "openai-codex/gpt-5.5" {
		t.Errorf("top on a catalog with no top model should avoid the mini, got %q", got)
	}
}

// TestPickSelectorTierTieBreak pins the finding-14 fix: when several catalog entries
// score equally for a tier keyword, PickSelector must pick the NEWEST generation, not
// the first catalog entry. The real anthropic catalog lists retired models
// (claude-3-haiku-20240307, claude-3-5-sonnet-20240620) BEFORE current ones and they
// tie on the keyword, so before the fix a bare `small`/`standard`/`top` pin resolved
// to a dead model the provider 404s. Order matches the live catalog: retired first.
func TestPickSelectorTierTieBreak(t *testing.T) {
	cat := []Model{
		{Provider: "anthropic", ID: "claude-3-haiku-20240307", Selector: "anthropic/claude-3-haiku-20240307"},
		{Provider: "anthropic", ID: "claude-3-5-sonnet-20240620", Selector: "anthropic/claude-3-5-sonnet-20240620"},
		{Provider: "anthropic", ID: "claude-haiku-4-5-20251001", Selector: "anthropic/claude-haiku-4-5-20251001"},
		{Provider: "anthropic", ID: "claude-haiku-4-5", Selector: "anthropic/claude-haiku-4-5"},
		{Provider: "anthropic", ID: "claude-opus-4-0", Selector: "anthropic/claude-opus-4-0"},
		{Provider: "anthropic", ID: "claude-opus-4-8", Selector: "anthropic/claude-opus-4-8"},
		{Provider: "anthropic", ID: "claude-opus-5", Selector: "anthropic/claude-opus-5"},
		{Provider: "anthropic", ID: "claude-sonnet-5", Selector: "anthropic/claude-sonnet-5"},
	}
	if got := PickSelector(cat, "anthropic", "small"); got != "anthropic/claude-haiku-4-5" {
		t.Errorf("small tie-break -> %q, want the newest undated haiku (claude-haiku-4-5), not the retired claude-3-haiku", got)
	}
	if got := PickSelector(cat, "anthropic", "standard"); got != "anthropic/claude-sonnet-5" {
		t.Errorf("standard tie-break -> %q, want claude-sonnet-5, not the retired claude-3-5-sonnet", got)
	}
	if got := PickSelector(cat, "anthropic", "top"); got != "anthropic/claude-opus-5" {
		t.Errorf("top tie-break -> %q, want the newest opus (claude-opus-5)", got)
	}
}

// TestPickSelectorSmallPicksHaikuFiveFive: once the catalog carries
// claude-haiku-5-5 the small tier moves to it on its own. Every haiku ties on the
// keyword, so the newer version must win wherever it sits in the catalog order,
// over both the 4.5 rolling alias and its dated snapshot.
func TestPickSelectorSmallPicksHaikuFiveFive(t *testing.T) {
	five := Model{Provider: "anthropic", ID: "claude-haiku-5-5", Selector: "anthropic/claude-haiku-5-5"}
	older := []Model{
		{Provider: "anthropic", ID: "claude-3-haiku-20240307", Selector: "anthropic/claude-3-haiku-20240307"},
		{Provider: "anthropic", ID: "claude-haiku-4-5-20251001", Selector: "anthropic/claude-haiku-4-5-20251001"},
		{Provider: "anthropic", ID: "claude-haiku-4-5", Selector: "anthropic/claude-haiku-4-5"},
		{Provider: "anthropic", ID: "claude-sonnet-5", Selector: "anthropic/claude-sonnet-5"},
	}
	for name, cat := range map[string][]Model{
		"first": append([]Model{five}, older...),
		"last":  append(append([]Model{}, older...), five),
	} {
		if got := PickSelector(cat, "anthropic", "small"); got != five.Selector {
			t.Errorf("%s: small -> %q, want %q over claude-haiku-4-5", name, got, five.Selector)
		}
	}
}

func TestCmpVersionAndRecency(t *testing.T) {
	if cmpVersion([]int{4, 5}, []int{3}) <= 0 {
		t.Error("4.5 should outrank 3")
	}
	if cmpVersion([]int{5}, []int{4, 8}) <= 0 {
		t.Error("5 should outrank 4.8")
	}
	if cmpVersion([]int{5}, []int{5, 1}) >= 0 {
		t.Error("5 should rank below 5.1 (longer shared-prefix vector is newer)")
	}
	if v, dated := modelRecency(Model{ID: "claude-3-haiku-20240307"}); dated != true || len(v) != 1 || v[0] != 3 {
		t.Errorf("modelRecency(claude-3-haiku-20240307) = %v dated=%v, want [3] true", v, dated)
	}
	if v, dated := modelRecency(Model{ID: "claude-haiku-4-5"}); dated != false || len(v) != 2 || v[0] != 4 || v[1] != 5 {
		t.Errorf("modelRecency(claude-haiku-4-5) = %v dated=%v, want [4 5] false", v, dated)
	}
	if v, dated := modelRecency(Model{ID: "claude-haiku-5-5"}); dated != false || len(v) != 2 || v[0] != 5 || v[1] != 5 {
		t.Errorf("modelRecency(claude-haiku-5-5) = %v dated=%v, want [5 5] false", v, dated)
	}
}

// oatPfx / apiPfx are split so the fake test fixtures below do not match a
// secret scanner's Anthropic-key regex (the literal prefix never appears whole).
const oatPfx = "sk-ant-" + "oat01-"
const apiPfx = "sk-ant-" + "api03-"

func TestValidateToken(t *testing.T) {
	// anthropic requires the durable setup-token prefix; everything else is rejected.
	bad := map[string]string{
		"empty":           "",
		"whitespace":      oatPfx + "trailing withspace",
		"placeholder":     "PASTE_" + oatPfx + "TOKEN",
		"angle-template":  "<your-token>",
		"api-key-not-oat": apiPfx + "abc",
		"bare-access":     "eyJhbGciOi.rotating.access",
	}
	for name, tok := range bad {
		if err := ValidateToken("anthropic", tok); err == nil {
			t.Errorf("%s: expected rejection for %q", name, tok)
		}
	}
	if err := ValidateToken("anthropic", oatPfx+"realtokenvalue"); err != nil {
		t.Errorf("valid setup-token rejected: %v", err)
	}
	// A non-anthropic provider accepts any non-empty, whitespace-free, non-placeholder token.
	if err := ValidateToken("openai-codex", "codex-durable-token"); err != nil {
		t.Errorf("codex token rejected: %v", err)
	}
	if err := ValidateToken("openai-codex", ""); err == nil {
		t.Error("empty codex token should be rejected")
	}
}

func TestParseSetupToken(t *testing.T) {
	// Claude Code prints the token wrapped across lines, often after a preamble.
	out := "Log in to Claude Code\n\nYour setup token (valid 1 year):\n\n" + oatPfx + "AAAABBBBCCCC\nDDDDEEEEFFFF\nGGGGHHHH\n\nCopy it into CLAUDE_CODE_OAUTH_TOKEN.\n"
	tok, err := scanSetupToken(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if tok != oatPfx+"AAAABBBBCCCCDDDDEEEEFFFFGGGGHHHH" {
		t.Fatalf("reassembled wrong: %q", tok)
	}
	// Single-line token.
	if tok, err := scanSetupToken(strings.NewReader(oatPfx + "XYZ\n")); err != nil || tok != oatPfx+"XYZ" {
		t.Fatalf("single line: %q %v", tok, err)
	}
	// No token present.
	if _, err := scanSetupToken(strings.NewReader("browser opened; waiting...\n")); err == nil {
		t.Fatal("expected error when no sk-ant-oat present")
	}
}

func TestTokenSegment(t *testing.T) {
	cases := map[string]string{
		oatPfx + "abc": oatPfx + "abc",
		"abc def":      "abc", // stops at space
		"abc.def":      "abc", // stops at non-token char
		" leading":     "",    // leading space -> empty run (caller trims first)
		"":             "",
	}
	for in, want := range cases {
		if got := tokenSegment(in); got != want {
			t.Errorf("tokenSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTokenSecretName(t *testing.T) {
	if got := TokenSecretName("claude-max"); got != "CLAUDE_CODE_OAUTH_TOKEN" {
		t.Fatalf("anthropic secret name: %q", got)
	}
	if got := TokenSecretName("openai-codex"); got != "AEON_TOKEN_OPENAI_CODEX" {
		t.Fatalf("codex secret name: %q", got)
	}
	// Grok and Cursor logins: the alias resolves to the canonical id, and the
	// secret name must match the one the deploy workflow reads.
	if got := TokenSecretName("grok"); got != "AEON_TOKEN_XAI_OAUTH" {
		t.Fatalf("grok secret name: %q", got)
	}
	if got := TokenSecretName("cursor"); got != "AEON_TOKEN_CURSOR" {
		t.Fatalf("cursor secret name: %q", got)
	}
}

func TestDurableTokenEnv(t *testing.T) {
	if got := DurableTokenEnv("claude"); got != "ANTHROPIC_OAUTH_TOKEN" {
		t.Fatalf("anthropic durable env: %q", got)
	}
	if got := DurableTokenEnv("openrouter"); got != "" {
		t.Fatalf("openrouter has no durable-token env, got %q", got)
	}
	// Qwen also exposes a durable OAuth bearer omp reads; the alias resolves
	// before lookup (qwen -> qwen-portal). omp v18.8.3 reads no
	// ZAI_OAUTH_TOKEN, so zai (glm) has none.
	if got := DurableTokenEnv("glm"); got != "" {
		t.Fatalf("zai durable env: %q, want none", got)
	}
	if got := DurableTokenEnv("qwen"); got != "QWEN_OAUTH_TOKEN" {
		t.Fatalf("qwen durable env: %q", got)
	}
}

// TestNewLoginsResolveAndForward pins that logins added from omp's /login catalog
// canonicalize correctly and that BuildEnv forwards each one's credential env.
func TestNewLoginsResolveAndForward(t *testing.T) {
	cases := map[string]string{
		"qwen": "qwen-portal", "gitlab": "gitlab-duo", "hf": "huggingface",
		"minimax": "minimax-code", "pplx": "perplexity", "devin": "devin",
		"perplexity": "perplexity", "cerebras": "cerebras",
	}
	for in, want := range cases {
		if got := CanonicalProvider(in); got != want {
			t.Errorf("CanonicalProvider(%q) = %q, want %q", in, got, want)
		}
	}
	parent := []string{"PERPLEXITY_API_KEY=pplx-secretvalue", "GITLAB_TOKEN=glpat-secretvalue"}
	env := omp.BuildEnv(parent, omp.EnvSpec{Providers: []string{"perplexity", "gitlab-duo"}})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"PERPLEXITY_API_KEY=pplx-secretvalue", "GITLAB_TOKEN=glpat-secretvalue"} {
		if !strings.Contains(joined, want) {
			t.Errorf("BuildEnv dropped %q:\n%s", want, joined)
		}
	}
}

func TestFoldDurableAuthed(t *testing.T) {
	// A durable-authed provider not reported by usage is appended.
	subs := []Subscription{{Provider: "openai-codex", Name: "ChatGPT"}}
	out := foldDurableAuthed(subs, map[string]bool{"anthropic": true, "openai-codex": true})
	have := map[string]bool{}
	for _, s := range out {
		have[s.Provider] = true
	}
	if !have["anthropic"] || !have["openai-codex"] {
		t.Fatalf("expected both providers, got %+v", out)
	}
	if len(out) != 2 {
		t.Fatalf("codex should not be duplicated, got %d rows", len(out))
	}
}

func TestFinishAuthListAddsProfileCredentials(t *testing.T) {
	subs := []Subscription{{Provider: "openai-codex", Name: "ChatGPT"}}
	creds := []Subscription{
		{Provider: "openrouter", Name: "openrouter (profile credential)"},
		{Provider: "openai-codex", Name: "duplicate"},
	}
	got, err := finishAuthList(subs, map[string]bool{"anthropic": true}, creds, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"anthropic", "openai-codex", "openrouter"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, provider := range want {
		if got[i].Provider != provider {
			t.Fatalf("provider[%d]=%q, want %q; all=%+v", i, got[i].Provider, provider, got)
		}
	}
}

func TestFinishAuthListFailsClosedOnCredentialStoreError(t *testing.T) {
	wantErr := errors.New("credential store unreadable")
	if _, err := finishAuthList(nil, nil, nil, wantErr); !errors.Is(err, wantErr) {
		t.Fatalf("got %v, want %v", err, wantErr)
	}

	// A separately proven subscription remains usable even if optional profile
	// credential discovery fails.
	got, err := finishAuthList([]Subscription{{Provider: "openai-codex"}}, nil, nil, wantErr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Provider != "openai-codex" {
		t.Fatalf("got %+v", got)
	}
}

func TestParseLoginCatalog(t *testing.T) {
	raw := []byte(`[{"id":"anthropic","name":"Anthropic (Claude Pro/Max)"},{"id":"openai-codex","name":"ChatGPT Plus/Pro (Codex Subscription)"}]`)
	got, err := ParseLoginCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "anthropic" {
		t.Fatalf("%+v", got)
	}
}

// TestParseCyberPrograms reads omp's model cache rows the way sqlite3 -json
// prints them: each row's models column is itself a JSON array, and a model's
// cyber programs sit under the codex account it was fetched for.
func TestParseCyberPrograms(t *testing.T) {
	older := `[{"id":"gpt-6-sol","accountAccess":{"acct":{"cyberPrograms":["standard"]}}}]`
	newer := `[{"id":"gpt-6-sol","accountAccess":{"acct":{"cyberPrograms":["standard","daybreak_blue"]}}},` +
		`{"id":"gpt-6.1-sol","accountAccess":{"acct":{"cyberPrograms":["standard"]}}},` +
		`{"id":"gpt-image-2","accountAccess":null}]`
	rows, _ := json.Marshal([]map[string]string{{"models": older}, {"models": newer}})
	got, err := parseCyberPrograms(rows)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"openai-codex/gpt-6-sol":   {"daybreak_blue", "standard"},
		"openai-codex/gpt-6.1-sol": {"standard"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, err := parseCyberPrograms([]byte("\n")); err != nil || len(got) != 0 {
		t.Fatalf("empty result: got %v, %v", got, err)
	}
}

// TestClaudeCodeTokenDoesNotMoveAuto: a CLAUDE_CODE_OAUTH_TOKEN kept in the
// shell for Claude Code only makes anthropic usable. auto stays on the login or
// key the instance already has, and picks anthropic only when the token is the
// sole credential. An ANTHROPIC_OAUTH_TOKEN the operator set keeps its rank.
func TestClaudeCodeTokenDoesNotMoveAuto(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-shell")
	MapClaudeCodeToken()
	if !ClaudeCodeTokenMapped() {
		t.Fatal("ClaudeCodeTokenMapped = false after the mapping")
	}
	codex := []Subscription{{Provider: "openai-codex", Name: "ChatGPT"}}
	if got := preferredProvider(foldDurableAuthed(codex, DurableAuthed())); got != "openai-codex" {
		t.Fatalf("auto with a codex login and CLAUDE_CODE_OAUTH_TOKEN -> %q, want openai-codex", got)
	}
	if got := preferredProvider(foldDurableAuthed(nil, DurableAuthed())); got != "anthropic" {
		t.Fatalf("auto with only CLAUDE_CODE_OAUTH_TOKEN -> %q, want anthropic", got)
	}
	t.Setenv("OPENROUTER_API_KEY", "sk-or")
	if got := autoEnvProvider(os.Getenv); got != "openrouter" {
		t.Fatalf("auto env with OPENROUTER_API_KEY and CLAUDE_CODE_OAUTH_TOKEN -> %q, want openrouter", got)
	}
	t.Setenv("OPENROUTER_API_KEY", "")
	if got := autoEnvProvider(os.Getenv); got != "anthropic" {
		t.Fatalf("auto env with only CLAUDE_CODE_OAUTH_TOKEN -> %q, want anthropic", got)
	}
	// An operator's own ANTHROPIC_OAUTH_TOKEN is a real anthropic login.
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat01-own")
	if ClaudeCodeTokenMapped() {
		t.Fatal("an ANTHROPIC_OAUTH_TOKEN the operator set counts as the mapped one")
	}
	if got := preferredProvider(foldDurableAuthed(codex, DurableAuthed())); got != "anthropic" {
		t.Fatalf("auto with a codex login and ANTHROPIC_OAUTH_TOKEN -> %q, want anthropic", got)
	}
}

// TestMapClaudeCodeToken: a setup-token kept as CLAUDE_CODE_OAUTH_TOKEN signs
// in locally as ANTHROPIC_OAUTH_TOKEN (what omp reads), and one already set in
// ANTHROPIC_OAUTH_TOKEN wins.
func TestMapClaudeCodeToken(t *testing.T) {
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-local")
	MapClaudeCodeToken()
	if got := os.Getenv("ANTHROPIC_OAUTH_TOKEN"); got != "sk-ant-oat01-local" {
		t.Fatalf("ANTHROPIC_OAUTH_TOKEN = %q", got)
	}
	if !DurableAuthed()["anthropic"] {
		t.Fatal("anthropic not durable-authed after the mapping")
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat01-own")
	MapClaudeCodeToken()
	if got := os.Getenv("ANTHROPIC_OAUTH_TOKEN"); got != "sk-ant-oat01-own" {
		t.Fatalf("an explicit ANTHROPIC_OAUTH_TOKEN was replaced: %q", got)
	}
}
