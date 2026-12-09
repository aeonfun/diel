package auth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// Aeon Next stores credentials in an isolated omp profile. It never reads the
// default ~/.omp/agent vault used by interactive omp.

const DefaultProfile = "aeon"

type Provider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Subscription struct {
	Provider string `json:"provider"`
	Name     string `json:"name,omitempty"`
	Plan     string `json:"plan,omitempty"`
	Account  string `json:"account,omitempty"`
}

type Model struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Selector string `json:"selector"`
	Name     string `json:"name"`
}

var aliases = map[string]string{
	"chatgpt": "openai-codex", "chatgpt-plus": "openai-codex", "chatgpt-pro": "openai-codex",
	"codex": "openai-codex", "openai": "openai-codex", "openai-codex": "openai-codex",
	"claude": "anthropic", "claude-pro": "anthropic", "claude-max": "anthropic",
	"anthropic": "anthropic",
	"glm":       "zai", "z.ai": "zai", "z-ai": "zai", "zai": "zai", "zhipu": "zai",
	"zai-coding-plan": "zai-coding-plan",
	"kimi":            "kimi-code", "kimi-code": "kimi-code",
	"cursor":  "cursor",
	"copilot": "github-copilot", "github-copilot": "github-copilot", "github": "github-copilot",
	"openrouter": "openrouter",
	"xai":        "xai-oauth", "grok": "xai-oauth", "supergrok": "xai-oauth", "xai-oauth": "xai-oauth",
	"gemini": "google-gemini-cli", "google": "google-gemini-cli", "google-gemini-cli": "google-gemini-cli",
	"antigravity": "google-antigravity", "google-antigravity": "google-antigravity",
	// Friendly synonyms for the wider omp /login catalog. Any exact omp id not
	// listed here still works: CanonicalProvider passes an unknown id through.
	"qwen": "qwen-portal", "qwen-code": "qwen-portal",
	"gitlab":  "gitlab-duo",
	"hf":      "huggingface",
	"minimax": "minimax-code",
	"pplx":    "perplexity",
	"devin":   "devin",
}

// ProviderChoice is one selectable omp provider for onboarding UIs (the TUI
// setup wizard, the init interview).
type ProviderChoice struct {
	ID   string
	Desc string
}

// ProviderChoices is the curated, ordered list of omp providers offered during
// setup: "auto" first (let omp pick from whatever credentials exist), then the
// canonical subscription/API providers. IDs are the canonical values from the
// alias table, so a chosen ID is a valid aeon.toml [omp] provider.
func ProviderChoices() []ProviderChoice {
	return []ProviderChoice{
		{"auto", "let omp pick from available credentials"},
		// Subscription / OAuth logins (aeon auth login <id>).
		{"anthropic", "Claude - Pro/Max subscription or API key"},
		{"openai-codex", "OpenAI / ChatGPT - Codex subscription"},
		{"openai-codex-device", "OpenAI / ChatGPT - Codex, headless device flow"},
		{"xai-oauth", "xAI Grok - SuperGrok or X Premium+"},
		{"cursor", "Cursor - Claude, GPT, etc."},
		{"github-copilot", "GitHub Copilot"},
		{"google-antigravity", "Antigravity - Gemini 3, Claude, GPT-OSS"},
		{"google-gemini-cli", "Google Cloud Code Assist - Gemini CLI"},
		{"zai", "Z.ai - GLM coding plan"},
		{"zai-coding-plan", "Z.ai - GLM coding plan (sign in)"},
		{"zhipu-coding-plan", "Zhipu coding plan (China)"},
		{"kimi-code", "Kimi Code - Moonshot"},
		{"qwen-portal", "Qwen Portal"},
		{"devin", "Devin"},
		{"gitlab-duo", "GitLab Duo"},
		{"alibaba-coding-plan", "Alibaba coding plan"},
		{"minimax-code", "MiniMax token plan"},
		{"firepass", "Fire Pass - Fireworks subscription"},
		{"cline-pass", "ClinePass"},
		{"muse-code", "Muse Code subscription"},
		{"perplexity", "Perplexity - Pro/Max"},
		// API-key providers.
		{"openrouter", "OpenRouter - many models, API key"},
		{"bankr", "Bankr LLM gateway - many models, API key"},
		{"deepseek", "DeepSeek"},
		{"moonshot", "Moonshot - Kimi API"},
		{"mistral", "Mistral"},
		{"cerebras", "Cerebras"},
		{"fireworks", "Fireworks"},
		{"together", "Together"},
		{"nvidia", "NVIDIA"},
		{"vercel-ai-gateway", "Vercel AI Gateway"},
	}
}

// KnownProviders is every canonical provider id Aeon Next can configure: the
// setup choices, the alias targets, the per-provider default models and omp's
// provider env table, sorted, with "auto" first.
func KnownProviders() []string {
	set := map[string]bool{}
	for _, c := range ProviderChoices() {
		set[c.ID] = true
	}
	for _, id := range aliases {
		set[id] = true
	}
	for id := range config.DefaultModels {
		set[id] = true
	}
	for _, id := range omp.ProviderIDs() {
		set[id] = true
	}
	delete(set, "auto")
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return append([]string{"auto"}, out...)
}

// KnownProvider reports whether s (an id or an alias) names a provider in
// KnownProviders.
func KnownProvider(s string) bool {
	id := CanonicalProvider(s)
	for _, k := range KnownProviders() {
		if k == id {
			return true
		}
	}
	return false
}

func CanonicalProvider(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "auto" {
		return "auto"
	}
	if id, ok := aliases[s]; ok {
		return id
	}
	return s
}

func Profile(cfg *config.File) string {
	if cfg != nil && strings.TrimSpace(cfg.OMP.Profile) != "" {
		return cfg.OMP.Profile
	}
	return DefaultProfile
}

func Binary(cfg *config.File) string {
	if cfg != nil && cfg.OMP.Binary != "" {
		return cfg.OMP.Binary
	}
	return "omp"
}

func ParseLoginCatalog(raw []byte) ([]Provider, error) {
	var out []Provider
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("auth-broker list: %w", err)
	}
	return out, nil
}

func ParseSubscriptions(raw []byte) ([]Subscription, error) {
	var payload struct {
		Capacity map[string]json.RawMessage `json:"capacity"`
		Reports  []struct {
			Provider string `json:"provider"`
			Metadata struct {
				PlanType  string `json:"planType"`
				Email     string `json:"email"`
				AccountID string `json:"accountId"`
			} `json:"metadata"`
		} `json:"reports"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("omp usage: %w", err)
	}
	seen := map[string]Subscription{}
	for id := range payload.Capacity {
		seen[id] = Subscription{Provider: id, Name: id}
	}
	for _, r := range payload.Reports {
		if r.Provider == "" {
			continue
		}
		s := seen[r.Provider]
		s.Provider = r.Provider
		if s.Name == "" {
			s.Name = r.Provider
		}
		if r.Metadata.PlanType != "" {
			s.Plan = r.Metadata.PlanType
		}
		if r.Metadata.Email != "" {
			s.Account = r.Metadata.Email
		} else if r.Metadata.AccountID != "" {
			s.Account = r.Metadata.AccountID
		}
		seen[r.Provider] = s
	}
	out := make([]Subscription, 0, len(seen))
	for _, s := range seen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out, nil
}

func ParseModels(raw []byte) ([]Model, error) {
	var payload struct {
		Models []Model `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("omp models: %w", err)
	}
	for i := range payload.Models {
		if payload.Models[i].Selector == "" && payload.Models[i].Provider != "" && payload.Models[i].ID != "" {
			payload.Models[i].Selector = payload.Models[i].Provider + "/" + payload.Models[i].ID
		}
	}
	return payload.Models, nil
}

// tierWords are the abstract capability tiers PickSelector fuzzy-matches by
// capability. Anything else passed as `tier` is a concrete model id that must
// match a real catalog entry exactly - never a fuzzy substitution.
var tierWords = map[string]bool{
	"": true, "auto": true, "standard": true,
	"small": true, "smol": true, "scorer": true,
	"top": true, "slow": true,
}

// IsTierKeyword reports whether s is an abstract capability tier rather than a
// concrete model id. A value still equal to a tier keyword after model
// resolution means no concrete model was found for that tier.
func IsTierKeyword(s string) bool {
	return tierWords[strings.ToLower(strings.TrimSpace(s))]
}

func PickSelector(models []Model, provider, tier string) string {
	provider = CanonicalProvider(provider)
	var pool []Model
	for _, m := range models {
		if provider == "auto" || m.Provider == provider {
			pool = append(pool, m)
		}
	}
	if len(pool) == 0 {
		return ""
	}
	want := strings.ToLower(strings.TrimSpace(tier))
	// A concrete model id (not a capability tier) must resolve to a real catalog
	// entry. If it is absent, return "" so ResolveRunModel passes the operator's
	// id through to omp verbatim, rather than letting a substring score silently
	// swap in an unrelated default (e.g. a retired model the provider then 404s).
	// A provider-qualified id (anthropic/claude-sonnet-5-5) never reaches here -
	// ResolveRunModel short-circuits on the "/" - so this covers the bare-id pin.
	if !tierWords[want] {
		for _, m := range pool {
			if strings.ToLower(m.Selector) == want ||
				strings.ToLower(m.ID) == want ||
				strings.ToLower(m.Name) == want {
				return m.Selector
			}
		}
		return ""
	}
	best := pool[0]
	bestScore := scoreModel(best, want)
	for _, m := range pool[1:] {
		s := scoreModel(m, want)
		// On an equal capability score, prefer the newer-generation model. Without
		// this, PickSelector kept the FIRST catalog entry on a tie, which on the
		// anthropic catalog is a RETIRED model (claude-3-haiku-20240307 ties
		// claude-haiku-4-5 on the "haiku" keyword but comes first), so a bare tier
		// pin resolved to a dead model the provider 404s (finding 14). Gated on
		// s > 0 so a zero-keyword-match tier still falls to pool[0] (the documented
		// degeneration for catalogs with no model in that tier, e.g. codex `top`).
		if s > bestScore || (s == bestScore && s > 0 && newerModel(m, best)) {
			best, bestScore = m, s
		}
	}
	return best.Selector
}

// newerModel reports whether catalog model a is a newer generation than b. It only
// breaks ties between two entries that score equally for a capability tier: it
// compares the version numbers in the id (higher generation wins) and, on an equal
// version, prefers the undated rolling alias (claude-haiku-4-5) over a dated
// snapshot (claude-haiku-4-5-20251001), which tracks the provider's current pointer.
func newerModel(a, b Model) bool {
	va, da := modelRecency(a)
	vb, db := modelRecency(b)
	if c := cmpVersion(va, vb); c != 0 {
		return c > 0
	}
	return db && !da // a undated, b dated -> a is the rolling alias, prefer it
}

// modelRecency extracts a version vector and a dated flag from a model id, e.g.
// "claude-haiku-4-5" -> ([4 5], false); "claude-3-haiku-20240307" -> ([3], true).
// An 8-digit YYYYMMDD run is treated as a snapshot date: stripped from the version
// vector and recorded as the dated flag.
func modelRecency(m Model) (version []int, dated bool) {
	id := strings.ToLower(m.ID)
	if id == "" {
		id = strings.ToLower(m.Selector)
		if i := strings.LastIndex(id, "/"); i >= 0 {
			id = id[i+1:]
		}
	}
	for i := 0; i < len(id); {
		if id[i] < '0' || id[i] > '9' {
			i++
			continue
		}
		j := i
		for j < len(id) && id[j] >= '0' && id[j] <= '9' {
			j++
		}
		run := id[i:j]
		if len(run) == 8 { // YYYYMMDD snapshot date, not a version component
			dated = true
		} else if n, err := strconv.Atoi(run); err == nil {
			version = append(version, n)
		}
		i = j
	}
	return version, dated
}

// cmpVersion compares two version vectors element-wise, returning -1/0/1. A longer
// vector that shares a prefix is the newer one (5 vs 5.1 -> 5.1 newer).
func cmpVersion(a, b []int) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

// Tier marks are matched as whole words of a model's id and display name, never
// as substrings and never against the provider prefix: "mini" used to hit every
// gemini model, "max" hit minimax, and "codex" hit every openai-codex selector.
var (
	smallMarks    = []string{"haiku", "flash", "flashx", "mini", "nano", "air", "lite", "luna", "small", "highspeed", "lightning"}
	topMarks      = []string{"opus", "fable", "mythos", "max", "pro", "astra", "prime", "slow"}
	standardMarks = []string{"sonnet", "sol", "terra", "codex", "gpt", "gemini", "grok", "glm", "kimi", "k2", "deepseek", "qwen"}
)

// scoreModel rates how well m fits a capability tier. A small or top mark counts
// against the other tiers, so a "fast" flagship or a "pro" model is not taken for
// small, a "mini" is not taken for top, and standard prefers a plain family model
// over its flash or opus sibling.
func scoreModel(m Model, tier string) int {
	text := strings.ToLower(m.ID + " " + m.Name)
	small, top, std := countMarks(text, smallMarks), countMarks(text, topMarks), countMarks(text, standardMarks)
	switch tier {
	case "small", "smol", "scorer":
		return 3*small - 3*top
	case "top", "slow":
		return 3*top - 3*small
	default:
		return 2*std - small - top
	}
}

func countMarks(text string, marks []string) int {
	n := 0
	for _, k := range marks {
		if hasWord(text, k) {
			n++
		}
	}
	return n
}

// hasWord reports whether word appears in text bounded by a non-alphanumeric
// character or the end of text on both sides ("mini" in "gpt-5.4-mini", not in
// "gemini-3-flash"; "k2" in "kimi-k2.5").
func hasWord(text, word string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !isAlnum(text[start-1])) && (end == len(text) || !isAlnum(text[end])) {
			return true
		}
		i = start + 1
	}
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func LoginCatalog(cfg *config.File) ([]Provider, error) {
	raw, err := runOMP(cfg, "auth-broker", "list", "--json")
	if err != nil {
		return nil, err
	}
	return ParseLoginCatalog(raw)
}

func List(cfg *config.File) ([]Subscription, error) {
	durable := DurableAuthed()
	raw, err := runOMP(cfg, "usage", "--json")
	if err != nil {
		// A durable token authenticates omp without the vault, so `usage` can
		// fail (401/empty) while runs still work. Report the token-authed
		// providers rather than a hard error in that case.
		if len(durable) > 0 {
			return foldDurableAuthed(nil, durable), nil
		}
		return nil, err
	}
	subs, err := ParseSubscriptions(raw)
	if err != nil {
		if len(durable) > 0 {
			return foldDurableAuthed(nil, durable), nil
		}
		return nil, err
	}
	cat, _ := LoginCatalog(cfg)
	names := map[string]string{}
	for _, p := range cat {
		names[p.ID] = p.Name
	}
	for i := range subs {
		if n, ok := names[subs[i].Provider]; ok {
			subs[i].Name = n
		}
	}
	creds, credErr := profileCredentials(cfg)
	return finishAuthList(subs, durable, creds, credErr)
}

// profileCredentials covers providers such as OpenRouter whose valid profile
// credential does not appear in omp usage capacity/reports because it is
// pay-as-you-go rather than a subscription. The credential data is never read
// or returned; only the provider id is surfaced for auth detection and status.
func profileCredentials(cfg *config.File) ([]Subscription, error) {
	db, err := vaultDB(cfg)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, fmt.Errorf("sqlite3 is not installed, and Aeon Next needs it to read the omp login vault; install it: %s (%w)", omp.SQLiteInstall(), err)
	}
	const query = `SELECT provider, credential_type FROM auth_credentials WHERE trim(data) <> '' AND (disabled_cause IS NULL OR disabled_cause = '') GROUP BY provider, credential_type ORDER BY provider;`
	raw, err := exec.Command(sq, "-json", db, query).Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Errorf("query omp profile credentials: %w: %s", err, stderr)
	}
	// sqlite3 -json emits an empty string (not "[]") for a zero-row result, so
	// guard both before unmarshal - mirrors ExportCredential. A profile with no
	// usable credentials is "no creds", not an error, so callers fall back to
	// other auth instead of List() hard-failing in logged-out or all-disabled states.
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "[]" {
		return nil, nil
	}
	var rows []struct {
		Provider       string `json:"provider"`
		CredentialType string `json:"credential_type"`
	}
	if err := json.Unmarshal(trimmed, &rows); err != nil {
		return nil, fmt.Errorf("parse omp profile credential metadata: %w", err)
	}
	out := make([]Subscription, 0, len(rows))
	for _, row := range rows {
		p := CanonicalProvider(row.Provider)
		if p == "" || p == "auto" || strings.TrimSpace(row.CredentialType) == "" {
			return nil, fmt.Errorf("omp profile contains malformed credential metadata")
		}
		out = append(out, Subscription{Provider: p, Name: p + " (profile credential)"})
	}
	return out, nil
}

// HasLogin reports whether provider has a credential a run can use: a
// provider key or durable token in the environment, or an enabled row in the
// profile vault (a login seeded on a CI runner). Credential data is never read.
//
// A selector-only id (openai, google, minimax, from a model pinned as
// openai/...) counts its own API key (OPENAI_API_KEY...), the key such a run
// gets, before the alias maps it to the vendor's subscription login.
func HasLogin(cfg *config.File, provider string) bool {
	for _, k := range omp.SelectorEnvKeys(provider) {
		if os.Getenv(k) != "" {
			return true
		}
	}
	p := CanonicalProvider(provider)
	if p == "" || p == "auto" {
		return false
	}
	if len(omp.ProvidersWithCreds([]string{p}, nil)) > 0 {
		return true
	}
	creds, err := profileCredentials(cfg)
	if err != nil {
		return false
	}
	for _, c := range creds {
		if CanonicalProvider(c.Provider) == p {
			return true
		}
	}
	return false
}

// disabledCauseMax caps the omp cause DisabledLogin returns, so a long error
// body stays one short line in a skip message.
const disabledCauseMax = 160

// DisabledLogin returns why provider has no usable login when the profile
// vault still holds a row for it that omp disabled (a refresh token rotated
// or revoked elsewhere, so a seeded CI login is dead), or "" when it has a
// usable login or no row at all. Credential data is never read.
func DisabledLogin(cfg *config.File, provider string) string {
	p := CanonicalProvider(provider)
	if p == "" || p == "auto" || HasLogin(cfg, p) {
		return ""
	}
	db, err := vaultDB(cfg)
	if err != nil {
		return ""
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return ""
	}
	q := "SELECT disabled_cause FROM auth_credentials WHERE provider = " + sqlQuote(p) +
		" AND trim(data) <> '' AND disabled_cause IS NOT NULL AND disabled_cause <> '' ORDER BY updated_at DESC LIMIT 1;"
	raw, err := exec.Command(sq, "-json", db, q).Output()
	if err != nil {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "[]" {
		return ""
	}
	var rows []struct {
		Cause string `json:"disabled_cause"`
	}
	if json.Unmarshal(trimmed, &rows) != nil || len(rows) == 0 {
		return ""
	}
	return disabledCause(rows[0].Cause)
}

var causeMessage = regexp.MustCompile(`"(?:message|error_description)"\s*:\s*"([^"]+)`)

// disabledCause turns omp's disabled_cause into one short line. A cause that
// embeds a raw HTTP error body ("... failed: 401 { "error": { "message": ...")
// keeps the text before the body and the body's first message sentence, so
// no cut JSON reaches a doctor or skip line.
func disabledCause(raw string) string {
	cause := strings.Join(strings.Fields(raw), " ")
	if i := strings.IndexAny(cause, "{["); i > 0 {
		head := strings.TrimRight(strings.TrimSpace(strings.ReplaceAll(cause[:i], "OAuthError: ", "")), ":")
		cause = head
		if m := causeMessage.FindStringSubmatch(raw); m != nil {
			msg := strings.Join(strings.Fields(m[1]), " ")
			if j := strings.Index(msg, ". "); j > 0 {
				msg = msg[:j]
			}
			cause = head + " (" + strings.TrimSuffix(msg, ".") + ")"
		}
	}
	if r := []rune(cause); len(r) > disabledCauseMax {
		cause = strings.TrimRight(string(r[:disabledCauseMax]), " ") + "..."
	}
	return cause
}

func finishAuthList(subs []Subscription, durable map[string]bool, creds []Subscription, credErr error) ([]Subscription, error) {
	out := foldDurableAuthed(subs, durable)
	if credErr != nil {
		if len(out) == 0 {
			return nil, credErr
		}
		return out, nil
	}
	return foldProfileCredentials(out, creds), nil
}

func foldProfileCredentials(subs, creds []Subscription) []Subscription {
	have := map[string]bool{}
	for _, s := range subs {
		have[CanonicalProvider(s.Provider)] = true
	}
	for _, s := range creds {
		p := CanonicalProvider(s.Provider)
		if p == "" || p == "auto" || have[p] {
			continue
		}
		have[p] = true
		subs = append(subs, s)
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].Provider < subs[j].Provider })
	return subs
}

// foldDurableAuthed appends any durable-token-authed provider not already present
// in subs. A durable token (e.g. an anthropic setup-token in ANTHROPIC_OAUTH_TOKEN)
// authenticates omp without a vault grant, so `omp usage` never lists it; folding
// it in keeps auth status, preferred-provider, and cascade detection honest.
func foldDurableAuthed(subs []Subscription, durable map[string]bool) []Subscription {
	have := map[string]bool{}
	for _, s := range subs {
		have[CanonicalProvider(s.Provider)] = true
	}
	extra := make([]string, 0, len(durable))
	for p := range durable {
		if !have[p] {
			extra = append(extra, p)
		}
	}
	sort.Strings(extra)
	for _, p := range extra {
		name := p + " (durable token)"
		if p == "anthropic" && claudeCodeOnly(os.Getenv) {
			name = ClaudeCodeRowName
		}
		subs = append(subs, Subscription{Provider: p, Name: name})
	}
	return subs
}

// Models lists the omp model catalog. It asks the omp a run executes (the
// AEON_OMP_PATH override or the pinned cache, else PATH), because catalogs
// differ between omp versions and a model one lists the other may not.
func Models(cfg *config.File) ([]Model, error) {
	if p := omp.Preferred(Binary(cfg)); p != "" {
		c := config.File{}
		if cfg != nil {
			c = *cfg
		}
		c.OMP.Binary = p
		cfg = &c
	}
	raw, err := runOMP(cfg, "models", "--json")
	if err != nil {
		return nil, err
	}
	return ParseModels(raw)
}

// ProviderModelCount is how many models the omp catalog lists for provider,
// or -1 when the catalog cannot be read. Zero with a login in place means omp
// could not use that login to list anything: a stale or mistyped credential.
func ProviderModelCount(cfg *config.File, provider string) int {
	models, err := Models(cfg)
	if err != nil {
		return -1
	}
	// omp's own ids, not aliases: "xai" (API) models do not make an
	// xai-oauth login usable.
	p := CanonicalProvider(provider)
	n := 0
	for _, m := range models {
		if strings.ToLower(m.Provider) == p {
			n++
		}
	}
	return n
}

// CodexAccessProgram is the codex cyber access program security work needs:
// codex refuses it without one (code=cyber_policy). omp sends
// access_programs.cyber by itself only when its model cache lists the
// program for the account and model; a skill's cyber_access_program sends it
// on every codex request (omp.WriteAccessProgramExtension).
const CodexAccessProgram = "daybreak_blue"

// CyberPrograms returns the codex cyber access programs each openai-codex
// model lists for the logged-in account, keyed by selector. `omp models --json`
// does not print them, so they are read from omp's model cache in the profile
// (~/.omp/profiles/<profile>/agent/models.db), the cache a run resolves against.
// A model with no account access entry is left out. Requires `sqlite3`.
func CyberPrograms(cfg *config.File) (map[string][]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	db := filepath.Join(home, ".omp", "profiles", Profile(cfg), "agent", "models.db")
	if _, err := os.Stat(db); err != nil {
		return nil, fmt.Errorf("no omp model cache for profile %q at %s: %w", Profile(cfg), db, err)
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, fmt.Errorf("sqlite3 is not installed, and Aeon Next needs it to read the omp model cache; install it: %s", omp.SQLiteInstall())
	}
	const query = `SELECT models FROM model_cache WHERE provider_id = 'openai-codex' OR provider_id LIKE 'openai-codex:%' ORDER BY updated_at;`
	raw, err := exec.Command(sq, "-json", db, query).Output()
	if err != nil {
		return nil, fmt.Errorf("query omp model cache: %w", err)
	}
	return parseCyberPrograms(raw)
}

// parseCyberPrograms reads sqlite3 -json rows of model_cache.models. Rows come
// oldest first, so a newer cache row replaces an older one's entry; a model's
// programs are the union over the accounts it lists.
func parseCyberPrograms(raw []byte) (map[string][]string, error) {
	out := map[string][]string{}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "[]" {
		return out, nil
	}
	var rows []struct {
		Models string `json:"models"`
	}
	if err := json.Unmarshal(trimmed, &rows); err != nil {
		return nil, fmt.Errorf("parse omp model cache rows: %w", err)
	}
	for _, row := range rows {
		var models []struct {
			ID            string `json:"id"`
			AccountAccess map[string]struct {
				CyberPrograms []string `json:"cyberPrograms"`
			} `json:"accountAccess"`
		}
		if err := json.Unmarshal([]byte(row.Models), &models); err != nil {
			return nil, fmt.Errorf("parse omp model cache: %w", err)
		}
		for _, m := range models {
			if m.ID == "" || m.AccountAccess == nil {
				continue
			}
			var progs []string
			for _, acct := range m.AccountAccess {
				for _, p := range acct.CyberPrograms {
					if !slices.Contains(progs, p) {
						progs = append(progs, p)
					}
				}
			}
			sort.Strings(progs)
			out["openai-codex/"+m.ID] = progs
		}
	}
	return out, nil
}

func HasAuth(cfg *config.File) bool {
	if omp.HasProviderKey() {
		return true
	}
	subs, err := List(cfg)
	return err == nil && len(subs) > 0
}

// Login hands the terminal to omp's sign-in for provider (omp's own picker when
// provider is empty or auto). An unknown provider is refused before omp runs,
// which otherwise crashes with its bundled source and a stack trace.
func Login(cfg *config.File, provider string) error {
	if err := CheckLoginProvider(cfg, provider); err != nil {
		return err
	}
	args := []string{"--profile", Profile(cfg), "auth-broker", "login"}
	if p := CanonicalProvider(provider); p != "" && p != "auto" {
		args = append(args, p)
	}
	return inheritOMP(cfg, args...)
}

// ErrNothingToLogout is Logout's error when the profile holds no login for
// the provider: omp reported "Logged out" for it anyway.
var ErrNothingToLogout = errors.New("nothing to log out")

// Logout removes provider's login from the profile (omp's picker when provider
// is empty or auto). An unknown provider, or one the profile holds no login
// for, is an error instead of omp's unconditional "Logged out".
func Logout(cfg *config.File, provider string) error {
	if err := CheckLoginProvider(cfg, provider); err != nil {
		return err
	}
	p := CanonicalProvider(provider)
	if p != "" && p != "auto" {
		if stored, known := StoredLogin(cfg, p); known && !stored {
			return fmt.Errorf("%w: profile %q has no %s login", ErrNothingToLogout, Profile(cfg), p)
		}
	}
	args := []string{"--profile", Profile(cfg), "auth-broker", "logout"}
	if p != "" && p != "auto" {
		args = append(args, p)
	}
	return inheritOMP(cfg, args...)
}

// loginCatalog is LoginCatalog, a var so tests stand in omp's catalog.
var loginCatalog = LoginCatalog

// CheckLoginProvider returns an error for a provider omp cannot sign in to:
// not in omp's login catalog (`aeon auth providers`), or, when the catalog
// cannot be read, not a provider Aeon Next knows. Empty and auto pass (omp
// opens its own picker). The CLI and the TUI (/login, /logout) both call it.
func CheckLoginProvider(cfg *config.File, provider string) error {
	p := CanonicalProvider(provider)
	if p == "" || p == "auto" {
		return nil
	}
	if cat, err := loginCatalog(cfg); err == nil && len(cat) > 0 {
		for _, c := range cat {
			if strings.EqualFold(c.ID, p) {
				return nil
			}
		}
	} else if KnownProvider(p) {
		return nil
	}
	return fmt.Errorf("unknown provider %q; see aeon auth providers for the ids", strings.TrimSpace(provider))
}

// CheckTokenProvider returns an error for a provider a durable CI token makes
// no sense for: one Aeon Next does not know and omp's login catalog does not
// list. The CLI (auth token) and the TUI (/token) both call it.
func CheckTokenProvider(cfg *config.File, provider string) error {
	p := CanonicalProvider(provider)
	if p == "" || p == "auto" || KnownProvider(p) {
		return nil
	}
	return CheckLoginProvider(cfg, provider)
}

// StoredLogins lists the providers the profile vault holds any row for, a
// disabled one included. known is false when the vault cannot be read (no
// vault file is a known empty set), so a caller then leaves the call to omp.
// Credential data is never read.
func StoredLogins(cfg *config.File) (stored map[string]bool, known bool) {
	stored = map[string]bool{}
	db, err := vaultDB(cfg)
	if err != nil {
		return stored, errors.Is(err, os.ErrNotExist)
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return stored, false
	}
	raw, err := exec.Command(sq, "-json", db, "SELECT DISTINCT provider FROM auth_credentials;").Output()
	if err != nil {
		return stored, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "[]" {
		return stored, true
	}
	var rows []struct {
		Provider string `json:"provider"`
	}
	if json.Unmarshal(trimmed, &rows) != nil {
		return stored, false
	}
	for _, r := range rows {
		stored[CanonicalProvider(r.Provider)] = true
	}
	return stored, true
}

// StoredLogin is StoredLogins for one provider.
func StoredLogin(cfg *config.File, provider string) (stored, known bool) {
	all, known := StoredLogins(cfg)
	return all[CanonicalProvider(provider)], known
}

// vaultDB returns the path to the omp credential vault (SQLite) for cfg's
// profile. omp stores it at ~/.omp/profiles/<profile>/agent/agent.db.
func vaultDB(cfg *config.File) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	db := filepath.Join(home, ".omp", "profiles", Profile(cfg), "agent", "agent.db")
	if _, err := os.Stat(db); err != nil {
		return "", fmt.Errorf("no omp credential vault for profile %q at %s (run `aeon auth login` first): %w", Profile(cfg), db, err)
	}
	return db, nil
}

// resolveExportProvider canonicalizes provider, defaulting to the profile's sole
// subscription when empty.
func resolveExportProvider(cfg *config.File, provider string) (string, error) {
	if p := CanonicalProvider(provider); p != "" && p != "auto" {
		return p, nil
	}
	subs, err := List(cfg)
	if err != nil {
		return "", err
	}
	if len(subs) == 1 {
		return subs[0].Provider, nil
	}
	return "", fmt.Errorf("profile %q has %d subscriptions; pass an explicit provider (e.g. anthropic)", Profile(cfg), len(subs))
}

// vaultRow is one auth_credentials record - the omp vault's own row shape, moved
// verbatim so a re-inserted credential is identical to what an interactive login
// produced (omp's `import` expects a different CLIProxyAPI shape, not this row).
type vaultRow struct {
	Provider       string  `json:"provider"`
	CredentialType string  `json:"credential_type"`
	Data           string  `json:"data"`
	IdentityKey    *string `json:"identity_key"`
	DisabledCause  *string `json:"disabled_cause"`
}

// ExportCredential reads the stored credential row(s) for provider from the omp
// vault and returns them as a JSON array (the omp `auth_credentials` row shape).
// An empty provider exports the profile's sole subscription. Requires `sqlite3`.
//
// The returned bytes contain a live refresh token: the caller MUST treat them as
// a secret (base64 into a CI secret, never log). This is the capture half of the
// subscription-on-CI flow; SeedCredential is the restore half. The vault stores
// the row as plain JSON, so it moves verbatim to another machine.
func ExportCredential(cfg *config.File, provider string) ([]byte, error) {
	db, err := vaultDB(cfg)
	if err != nil {
		return nil, err
	}
	p, err := resolveExportProvider(cfg, provider)
	if err != nil {
		return nil, err
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, fmt.Errorf("sqlite3 is not installed, and Aeon Next needs it to read the omp login vault; install it: %s", omp.SQLiteInstall())
	}
	// p comes from CanonicalProvider's fixed id set, so it is a safe literal.
	q := "SELECT provider, credential_type, data, identity_key, disabled_cause FROM auth_credentials WHERE provider = '" + p + "' ORDER BY updated_at DESC;"
	out, err := exec.Command(sq, "-json", db, q).Output()
	if err != nil {
		return nil, fmt.Errorf("read vault: %w", err)
	}
	rows := bytes.TrimSpace(out)
	if len(rows) == 0 || string(rows) == "[]" {
		return nil, fmt.Errorf("no %s credential in the vault for profile %q (run `aeon auth login` first)", p, Profile(cfg))
	}
	if !json.Valid(rows) {
		return nil, fmt.Errorf("vault export for %s is not valid JSON", p)
	}
	return rows, nil
}

// SeedCredential restores credential rows captured by ExportCredential into the
// profile's omp vault, so a fresh machine - a CI runner with no interactive
// login - can run against the subscription. It first forces omp to create the
// vault with its full schema (`omp usage`), then replaces the provider's rows via
// sqlite. omp refreshes the imported token on use (the refresh token is durable).
func SeedCredential(cfg *config.File, provider string, blob []byte) error {
	p := CanonicalProvider(provider)
	if p == "" || p == "auto" {
		return fmt.Errorf("seed needs an explicit provider (e.g. anthropic)")
	}
	var rows []vaultRow
	if err := json.Unmarshal(bytes.TrimSpace(blob), &rows); err != nil {
		return fmt.Errorf("credential blob is not a vault export: %w", err)
	}
	if len(rows) == 0 {
		return fmt.Errorf("credential blob has no rows")
	}
	sq, err := exec.LookPath("sqlite3")
	if err != nil {
		return fmt.Errorf("sqlite3 is not installed, and Aeon Next needs it to write the omp login vault; install it: %s", omp.SQLiteInstall())
	}
	// Force omp to create the profile vault with its full schema before we write.
	_, _ = runOMP(cfg, "usage", "--json")
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	db := filepath.Join(home, ".omp", "profiles", Profile(cfg), "agent", "agent.db")
	if _, err := os.Stat(db); err != nil {
		return fmt.Errorf("omp did not create the vault at %s: %w", db, err)
	}
	var sb strings.Builder
	sb.WriteString("BEGIN;\n")
	sb.WriteString("DELETE FROM auth_credentials WHERE provider = " + sqlQuote(p) + ";\n")
	inserted := 0
	for _, r := range rows {
		if strings.TrimSpace(r.Data) == "" {
			continue
		}
		// Every row is seeded enabled (disabled_cause NULL). A cause in the blob
		// is the exporting machine's state, and copying it left a seeded login
		// that HasLogin never counts, so the usage gate never fell back to it.
		// If the token really is dead, omp disables the row again on first use.
		sb.WriteString("INSERT INTO auth_credentials (provider, credential_type, data, identity_key, disabled_cause, created_at, updated_at) VALUES (" +
			sqlQuote(p) + ", " + sqlQuote(r.CredentialType) + ", " + sqlQuote(r.Data) + ", " +
			sqlNullable(r.IdentityKey) + ", NULL, strftime('%s','now'), strftime('%s','now'));\n")
		inserted++
	}
	sb.WriteString("COMMIT;\n")
	if inserted == 0 {
		return fmt.Errorf("credential blob had no rows with data")
	}
	cmd := exec.Command(sq, db)
	cmd.Stdin = strings.NewReader(sb.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write vault: %s", execErrMsg(&stderr, err))
	}
	return nil
}

// execErrMsg is the human-readable message for a failed exec: the child's
// stderr, or the run error itself when stderr is empty.
func execErrMsg(stderr *bytes.Buffer, err error) string {
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return msg
	}
	return err.Error()
}

func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func sqlNullable(s *string) string {
	if s == nil {
		return "NULL"
	}
	return sqlQuote(*s)
}

// durableTokenEnv maps a canonical provider to the env var omp reads for a
// durable, refresh-free OAuth bearer, as opposed to the rotating /login grant
// stored in the vault. For anthropic this is a Claude Code setup-token
// (`claude setup-token` -> sk-ant-oat...), which omp uses directly and which
// does not expire for ~1yr. This is the CI/production login that does not rot:
// the vault seed carries a refresh token that gets revoked on rotation, so a
// stateless runner restoring an old refresh token eventually dies (invalid_grant).
// Only bearers the pinned omp reads are listed: omp v18.8.3 reads no
// ZAI_OAUTH_TOKEN, so zai has none.
var durableTokenEnv = map[string]string{
	"anthropic":    "ANTHROPIC_OAUTH_TOKEN",
	"openai-codex": "OPENAI_CODEX_OAUTH_TOKEN",
	"xai-oauth":    "XAI_OAUTH_TOKEN",
	"cursor":       "CURSOR_ACCESS_TOKEN",
	"qwen-portal":  "QWEN_OAUTH_TOKEN",
}

// DurableTokenEnv returns the env var carrying a provider's durable OAuth bearer,
// or "" if the provider has no known durable-token path.
func DurableTokenEnv(provider string) string {
	return durableTokenEnv[CanonicalProvider(provider)]
}

// ClaudeCodeTokenEnv is where `claude setup-token` users and the Actions
// workflow keep the Claude subscription setup-token. omp reads only
// ANTHROPIC_OAUTH_TOKEN, so MapClaudeCodeToken copies it across.
const ClaudeCodeTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// claudeCodeMapped is set once MapClaudeCodeToken has copied
// CLAUDE_CODE_OAUTH_TOKEN into ANTHROPIC_OAUTH_TOKEN in this process.
var claudeCodeMapped atomic.Bool

// MapClaudeCodeToken sets ANTHROPIC_OAUTH_TOKEN from CLAUDE_CODE_OAUTH_TOKEN
// when only the latter is set (the shell or daemon.env), the same mapping the
// Actions workflow makes, so a headless machine signs in to Claude with a
// setup-token the way a runner does. An ANTHROPIC_OAUTH_TOKEN already set wins.
//
// The mapped token only makes anthropic usable: a run on provider anthropic
// (or claude), or auto when it is the only credential. It does not move auto
// off a login or key the instance already runs on (many people keep the var in
// their shell for Claude Code itself), see ClaudeCodeTokenMapped.
func MapClaudeCodeToken() {
	if strings.TrimSpace(os.Getenv("ANTHROPIC_OAUTH_TOKEN")) != "" {
		return
	}
	if v := strings.TrimSpace(os.Getenv(ClaudeCodeTokenEnv)); v != "" {
		_ = os.Setenv("ANTHROPIC_OAUTH_TOKEN", v)
		claudeCodeMapped.Store(true)
	}
}

// ClaudeCodeTokenMapped reports whether this process's ANTHROPIC_OAUTH_TOKEN
// is the copy MapClaudeCodeToken made of CLAUDE_CODE_OAUTH_TOKEN, not one the
// operator set.
func ClaudeCodeTokenMapped() bool {
	if !claudeCodeMapped.Load() {
		return false
	}
	v := strings.TrimSpace(os.Getenv("ANTHROPIC_OAUTH_TOKEN"))
	return v != "" && v == strings.TrimSpace(os.Getenv(ClaudeCodeTokenEnv))
}

// claudeCodeOnly reports whether anthropic's only env credential is the
// mapped CLAUDE_CODE_OAUTH_TOKEN (no ANTHROPIC_API_KEY): auto then ranks it
// after every other login and key.
func claudeCodeOnly(getenv func(string) string) bool {
	return ClaudeCodeTokenMapped() && strings.TrimSpace(getenv("ANTHROPIC_API_KEY")) == ""
}

// ClaudeCodeRowName names the auth list row of an anthropic login that is only
// the mapped CLAUDE_CODE_OAUTH_TOKEN.
const ClaudeCodeRowName = "anthropic (CLAUDE_CODE_OAUTH_TOKEN)"

// DurableAuthed reports providers whose durable OAuth-token env var is set in the
// current process environment. These authenticate omp without a vault grant.
func DurableAuthed() map[string]bool {
	out := map[string]bool{}
	for p, env := range durableTokenEnv {
		if strings.TrimSpace(os.Getenv(env)) != "" {
			out[p] = true
		}
	}
	return out
}

// ValidateToken rejects an empty, whitespace-bearing, or obviously-placeholder
// token before it is stored as a CI secret. It exists because a real footgun
// shipped: a shell `||` fallback wrote the literal "PASTE_sk-ant-oat_TOKEN" into
// the secret, which then failed every run with "No API key found for anthropic".
// For anthropic it also requires the Claude Code setup-token prefix (sk-ant-oat),
// the only durable, refresh-free anthropic credential - an sk-ant-api key is a
// paid API key (against policy), and a bare OAuth access token expires in minutes.
func ValidateToken(provider, token string) error {
	t := strings.TrimSpace(token)
	if t == "" {
		return fmt.Errorf("empty token")
	}
	if strings.ContainsAny(t, " \t\r\n") {
		return fmt.Errorf("token contains whitespace; paste the token alone")
	}
	up := strings.ToUpper(t)
	if strings.Contains(up, "PASTE") || strings.Contains(t, "<") || strings.Contains(t, ">") {
		return fmt.Errorf("token looks like an unfilled placeholder (%q); paste the real token", t)
	}
	if CanonicalProvider(provider) == "anthropic" && !strings.HasPrefix(t, "sk-ant-oat") {
		return fmt.Errorf("anthropic durable token must be a Claude Code setup-token (sk-ant-oat...); run `claude setup-token`. An sk-ant-api key is a paid API key, not the subscription")
	}
	return nil
}

// MintSetupToken mints a durable Claude Code setup-token by running
// `claude setup-token` and capturing the sk-ant-oat token it prints. That CLI
// runs the Claude Code OAuth flow (same OAuth client omp's anthropic login uses)
// and issues a long-lived (~1yr), refresh-free token - the credential omp login
// does NOT produce (omp stores the short access+refresh grant instead). This is
// the same approach aeon uses (apps/dashboard/lib/auth.ts): shell out to
// `claude setup-token`, not extract from an OAuth login. The browser opens for
// sign-in; the token is read from stdout, provider prompts pass through stderr.
func MintSetupToken() (string, error) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("claude CLI not found on PATH; needed to mint a setup-token (install Claude Code, or pipe an sk-ant-oat token on stdin)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// 5-min budget: setup-token opens a browser and blocks on sign-in + approval,
	// which routinely exceeds a minute on a first login.
	cmd := exec.CommandContext(ctx, claude, "setup-token")
	// Inherit the real terminal for stdin (some flows want a TTY) and pass provider
	// prompts / the browser URL through on stderr. stdout is a pipe we scan.
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("claude setup-token: %w", err)
	}
	tok, perr := scanSetupToken(stdout)
	if tok != "" {
		// Token in hand. Do not wait for a lingering setup-token process (it can
		// stay alive after printing); kill it and move on so we never hang.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return tok, nil
	}
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("claude setup-token timed out after 5m (sign-in not completed)")
	}
	if perr != nil {
		return "", perr
	}
	if waitErr != nil {
		return "", fmt.Errorf("claude setup-token: %w", waitErr)
	}
	return "", fmt.Errorf("no sk-ant-oat token in claude setup-token output")
}

// scanSetupToken reads `claude setup-token` output as it streams and returns the
// sk-ant-oat token as soon as it is complete, without waiting for the process to
// exit. It reassembles a token Claude Code prints wrapped across multiple lines
// (mirrors aeon's dashboard/lib/auth.ts): from the first "sk-ant-oat", join the
// leading [A-Za-z0-9_-] run of each line until a line has none.
func scanSetupToken(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var b strings.Builder
	started := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !started {
			i := strings.Index(line, "sk-ant-oat")
			if i < 0 {
				continue
			}
			line = line[i:]
			started = true
		}
		seg := tokenSegment(line)
		if seg == "" {
			break
		}
		b.WriteString(seg)
	}
	if err := sc.Err(); err != nil && b.Len() == 0 {
		return "", err
	}
	tok := b.String()
	if !strings.HasPrefix(tok, "sk-ant-oat") {
		return "", fmt.Errorf("could not extract a valid sk-ant-oat token from claude setup-token output")
	}
	return tok, nil
}

// tokenSegment returns the leading run of token characters ([A-Za-z0-9_-]) in s.
func tokenSegment(s string) string {
	for idx, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return s[:idx]
		}
	}
	return s
}

// TokenSecretName is the CI secret a durable token is stored under. anthropic
// uses CLAUDE_CODE_OAUTH_TOKEN (the established name the workflows map into
// ANTHROPIC_OAUTH_TOKEN); other providers use AEON_TOKEN_<PROVIDER>.
func TokenSecretName(provider string) string {
	if CanonicalProvider(provider) == "anthropic" {
		return "CLAUDE_CODE_OAUTH_TOKEN"
	}
	return "AEON_TOKEN_" + strings.ToUpper(strings.ReplaceAll(CanonicalProvider(provider), "-", "_"))
}

// PushToken validates a durable provider token and stores it as the CI secret
// (TokenSecretName) via `gh secret set`, the token passed on the child's stdin so
// it never appears in argv, stdout, or logs. Unlike PushSecret (which exports the
// rotating vault grant), this stores a refresh-free token that does not rot
// between runs. Returns the secret name that was set.
func PushToken(provider, token, repo string) (string, error) {
	if err := ValidateToken(provider, token); err != nil {
		return "", err
	}
	if strings.TrimSpace(repo) == "" {
		return "", fmt.Errorf("no target repo: pass --repo owner/name (no origin remote found)")
	}
	name := TokenSecretName(provider)
	if err := GHSecretSet(name, repo, strings.TrimSpace(token)); err != nil {
		return "", err
	}
	return name, nil
}

// GHSecretSet stores value as the GitHub Actions secret name on repo via
// `gh secret set`, passing value on the child's stdin so it never appears in
// argv, stdout, or logs. Requires an authenticated `gh` CLI on PATH.
func GHSecretSet(name, repo, value string) error {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return fmt.Errorf("gh CLI not found on PATH; needed to set the secret")
	}
	cmd := exec.Command(gh, "secret", "set", name, "--repo", repo)
	cmd.Stdin = strings.NewReader(value)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh secret set: %s", execErrMsg(&stderr, err))
	}
	return nil
}

// OAuthEnvKey is the environment variable a CI seed reads the base64 credential
// blob from, e.g. AEON_OAUTH_ANTHROPIC.
func OAuthEnvKey(provider string) string {
	p := CanonicalProvider(provider)
	if p == "" {
		p = provider
	}
	return "AEON_OAUTH_" + strings.ToUpper(strings.ReplaceAll(p, "-", "_"))
}

// PushSecret exports the provider credential and stores it as a GitHub Actions
// secret named AEON_OAUTH_<PROVIDER> on repo (owner/name) via `gh secret
// set`. The base64 credential is passed on the child's stdin, so the live token
// never appears in argv, stdout, or logs. Requires an authenticated `gh` CLI.
// Returns the secret name that was set.
func PushSecret(cfg *config.File, provider, repo string) (string, error) {
	if strings.TrimSpace(repo) == "" {
		return "", fmt.Errorf("no target repo: pass --repo owner/name (no origin remote found)")
	}
	p, err := resolveExportProvider(cfg, provider)
	if err != nil {
		return "", err
	}
	cred, err := ExportCredential(cfg, p)
	if err != nil {
		return "", err
	}
	key := OAuthEnvKey(p)
	if err := GHSecretSet(key, repo, base64.StdEncoding.EncodeToString(cred)); err != nil {
		return "", err
	}
	return key, nil
}

// ResolveRunModel picks the provider and omp selector a run of tier uses. An
// explicit [models] pin is kept verbatim. An unset tier runs on the provider's
// entry in config.DefaultModels; the fuzzy catalog match is the last resort, for
// a provider the table does not cover or a default the installed omp does not
// list. The returned provider is the one the selector actually names, so a
// pinned "anthropic/..." id is recorded (and paused, and cascaded away from)
// under anthropic even when [omp] provider is auto.
func ResolveRunModel(cfg *config.File, tier string) (provider, selector string, err error) {
	provider = CanonicalProvider(cfg.OMP.Provider)
	concrete := cfg.ResolveModel(tier)
	if strings.Contains(concrete, "/") {
		return selectorProviderOr(concrete, provider), concrete, nil
	}
	// An unset tier (concrete is still a tier word) takes the table default. The
	// lookup keeps the asked-for tier: an unset scorer comes back from
	// ResolveModel as "small" but has its own default.
	unset := IsTierKeyword(concrete)
	if provider == "auto" {
		if p := AutoProvider(cfg); p != "" {
			provider = p
		}
	}
	models, merr := Models(cfg)
	if merr != nil {
		if unset {
			if d := config.DefaultModel(provider, tier); d != "" {
				return selectorProviderOr(d, provider), d, nil
			}
		}
		if concrete == "standard" || concrete == "auto" {
			return provider, "", nil
		}
		return provider, concrete, nil
	}
	if unset {
		if d := DefaultFor(models, provider, tier); d != "" {
			return selectorProviderOr(d, provider), d, nil
		}
	}
	if sel := PickSelector(models, provider, concrete); sel != "" {
		return selectorProviderOr(sel, provider), sel, nil
	}
	if concrete == "standard" || concrete == "small" || concrete == "top" || concrete == "smol" || concrete == "slow" {
		return provider, "", nil
	}
	return provider, concrete, nil
}

// DefaultFor returns provider's config.DefaultModels selector for tier when the
// omp catalog lists it, else "". An omp that does not list a model runs a near
// match in its place without saying so (v18.6.3 runs claude-haiku-4-5 for
// claude-haiku-5-5), so a default the catalog lacks is left to PickSelector,
// which at least picks something omp knows.
func DefaultFor(models []Model, provider, tier string) string {
	d := config.DefaultModel(CanonicalProvider(provider), tier)
	if d == "" || omp.DeclaresProvider(CanonicalProvider(provider)) {
		return d
	}
	for _, m := range models {
		if m.Selector == d {
			return d
		}
	}
	return ""
}

// SelectorProvider returns the omp provider a "provider/model" selector names,
// or "" for a bare id. The prefix is omp's own provider id, so it is returned
// as written rather than through the alias table.
func SelectorProvider(selector string) string {
	p, _, ok := strings.Cut(strings.TrimSpace(selector), "/")
	if !ok {
		return ""
	}
	return strings.ToLower(p)
}

func selectorProviderOr(selector, fallback string) string {
	if p := SelectorProvider(selector); p != "" {
		return p
	}
	return fallback
}

// AutoProvider is the provider [omp] provider = "auto" runs on: the preferred
// login (a subscription, durable token or profile credential), else the only
// provider whose API key is in the environment, else the env key provider the
// default model table covers first. "" when nothing is signed in. An env key
// counts too: with only OPENROUTER_API_KEY set, auto runs the openrouter tier
// defaults, the same ones doctor reports, not omp's own pick.
func AutoProvider(cfg *config.File) string {
	if subs, _ := List(cfg); len(subs) > 0 {
		if len(subs) == 1 {
			return CanonicalProvider(subs[0].Provider)
		}
		return CanonicalProvider(preferredProvider(subs))
	}
	return autoEnvProvider(os.Getenv)
}

// AutoProviderLocal is AutoProvider without the live `omp usage` call, for
// views that must not run omp (the TUI): a durable token or provider key in the
// environment, else an enabled login row in the profile vault.
func AutoProviderLocal(cfg *config.File) string {
	p := autoEnvProvider(os.Getenv)
	if p != "" && (p != "anthropic" || !claudeCodeOnly(os.Getenv)) {
		return p
	}
	// Only the mapped CLAUDE_CODE_OAUTH_TOKEN (or nothing) in the environment:
	// a vault login the instance already has wins over it.
	creds, _ := profileCredentials(cfg)
	switch len(creds) {
	case 0:
		return p
	case 1:
		return CanonicalProvider(creds[0].Provider)
	}
	return CanonicalProvider(preferredProvider(creds))
}

// autoEnvProvider picks among the providers with a key in the environment:
// the one in the preferred order first, then one with a default model table
// entry, then the first by id.
func autoEnvProvider(getenv func(string) string) string {
	ids := omp.ProviderIDs()
	sort.Strings(ids)
	env := omp.ProvidersWithCreds(ids, getenv)
	if len(env) == 0 {
		return ""
	}
	have := map[string]bool{}
	for _, p := range env {
		have[CanonicalProvider(p)] = true
	}
	// A Claude Code setup-token alone does not take auto off another key.
	if len(have) > 1 && have["anthropic"] && claudeCodeOnly(getenv) {
		delete(have, "anthropic")
		env = slices.DeleteFunc(env, func(p string) bool { return CanonicalProvider(p) == "anthropic" })
	}
	for _, p := range providerOrder {
		if have[p] {
			return p
		}
	}
	for _, p := range env {
		if _, ok := config.DefaultModels[CanonicalProvider(p)]; ok {
			return CanonicalProvider(p)
		}
	}
	return CanonicalProvider(env[0])
}

// providerOrder is the order auto prefers when several providers are signed in.
var providerOrder = []string{"anthropic", "openai-codex", "cursor", "kimi-code", "zai", "xai-oauth"}

func preferredProvider(subs []Subscription) string {
	have := map[string]bool{}
	for _, s := range subs {
		// The mapped CLAUDE_CODE_OAUTH_TOKEN ranks after every other login.
		if s.Name == ClaudeCodeRowName && len(subs) > 1 {
			continue
		}
		have[s.Provider] = true
	}
	for _, p := range providerOrder {
		if have[p] {
			return p
		}
	}
	for _, s := range subs {
		if have[s.Provider] {
			return s.Provider
		}
	}
	return subs[0].Provider
}

// discoveryEnv is the filtered environment for omp discovery calls: base keys
// plus every known provider key, but not channel secrets or arbitrary parent
// variables. It mirrors the isolation a skill run gets via omp.BuildEnv.
func discoveryEnv() []string {
	return omp.BuildEnv(os.Environ(), omp.EnvSpec{})
}

// EnsureLocalGitHubToken fills GH_TOKEN and GH_GLOBAL from `gh auth token` on a
// local (non-Actions) run when neither is set, so a skill that needs a GitHub
// token or declares the GH_GLOBAL PAT works after a plain `git clone` without
// the operator exporting anything. On Actions the token comes from job secrets,
// so this is a no-op there. Best effort: a missing or unauthenticated gh CLI is
// silently skipped, and the run's own gates still report a genuinely absent
// token. It only fills a var that is unset, so an explicitly exported token or
// a scoped GH_GLOBAL always wins.
func EnsureLocalGitHubToken() {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return
	}
	if os.Getenv("GH_TOKEN") != "" && os.Getenv("GH_GLOBAL") != "" {
		return
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return
	}
	out, err := exec.Command("gh", "auth", "token").Output()
	if err != nil {
		return
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		return
	}
	for _, k := range []string{"GH_TOKEN", "GH_GLOBAL"} {
		if os.Getenv(k) == "" {
			_ = os.Setenv(k, tok)
			filledFromGH[k] = true
		}
	}
}

// filledFromGH names the vars EnsureLocalGitHubToken filled from `gh auth
// token` in this process.
var filledFromGH = map[string]bool{}

// FilledFromGH reports whether k holds the operator's own gh login, filled by
// EnsureLocalGitHubToken, rather than a token the operator set. `secrets push`
// never stores that login as a repo secret: it reaches every repo the
// operator can.
func FilledFromGH(k string) bool {
	return filledFromGH[k] && os.Getenv(k) != ""
}

// runOMP and inheritOMP resolve omp the way a skill run does (the
// AEON_OMP_PATH override, then the pinned cache, then PATH). Looking it up
// on PATH alone read usage, models and logins from whatever omp was installed
// while runs used the pinned one.
func runOMP(cfg *config.File, args ...string) ([]byte, error) {
	path, err := omp.ResolveBinary(Binary(cfg))
	if err != nil {
		return nil, err
	}
	all := append([]string{"--profile", Profile(cfg)}, args...)
	cmd := exec.Command(path, all...)
	// Filter the environment the same way a skill run does (omp.BuildEnv), so
	// these discovery calls (usage/models/auth-broker) do not inherit the full
	// parent environment. Provider keys are needed to query usage; channel
	// secrets and unrelated variables are dropped.
	cmd.Env = discoveryEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("omp %s: %s", strings.Join(args, " "), execErrMsg(&stderr, err))
	}
	return stdout.Bytes(), nil
}

func inheritOMP(cfg *config.File, args ...string) error {
	path, err := omp.ResolveBinary(Binary(cfg))
	if err != nil {
		return err
	}
	cmd := exec.Command(path, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	f := &crashFilter{w: os.Stderr}
	cmd.Stderr = f
	err = cmd.Run()
	f.Flush()
	if err != nil && f.msg != "" {
		return fmt.Errorf("%s", f.msg)
	}
	return err
}

// crashFilter passes an interactive omp's stderr through but drops the crash
// dump bun prints on an uncaught error (the bundled source excerpt, the caret
// and the "at ..." stack), keeping its one "error: ..." line as msg so the
// caller reports it once instead of a page of minified source.
type crashFilter struct {
	w   io.Writer
	buf []byte
	msg string
}

var (
	ansiRE       = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	crashLineRE  = regexp.MustCompile(`^\s*(\d+ \||at \S|\^\s*$)`)
	crashErrorRE = regexp.MustCompile(`^\s*error:\s*(.+)$`)
)

func (f *crashFilter) Write(p []byte) (int, error) {
	f.buf = append(f.buf, p...)
	for {
		i := bytes.IndexByte(f.buf, '\n')
		if i < 0 {
			break
		}
		f.line(f.buf[:i+1])
		f.buf = f.buf[i+1:]
	}
	// A prompt without a newline must show now; only text that could be the
	// start of a crash line waits for the rest of its line.
	if len(f.buf) > 0 && !crashPrefix(f.buf) {
		_, _ = f.w.Write(f.buf)
		f.buf = f.buf[:0]
	}
	return len(p), nil
}

// Flush writes what is left of an unfinished line.
func (f *crashFilter) Flush() {
	if len(f.buf) > 0 {
		f.line(f.buf)
		f.buf = nil
	}
}

func (f *crashFilter) line(l []byte) {
	plain := strings.TrimRight(ansiRE.ReplaceAllString(string(l), ""), "\r\n")
	if crashLineRE.MatchString(plain) {
		return
	}
	if m := crashErrorRE.FindStringSubmatch(plain); m != nil {
		f.msg = strings.TrimSpace(m[1])
		return
	}
	_, _ = f.w.Write(l)
}

// crashPrefix reports whether an unfinished line could still become a crash
// dump line (digits of a source excerpt, an "at" frame, "error:").
func crashPrefix(b []byte) bool {
	t := strings.TrimLeft(ansiRE.ReplaceAllString(string(b), ""), " \t")
	// An escape sequence still arriving: judge the text before it.
	if i := strings.IndexByte(t, '\x1b'); i >= 0 {
		t = t[:i]
	}
	if t == "" {
		return true
	}
	return (t[0] >= '0' && t[0] <= '9') || t[0] == '^' ||
		strings.HasPrefix("at ", t[:min(len(t), 3)]) || strings.HasPrefix("error:", t[:min(len(t), 6)])
}
