package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

func entry(k Kind, run, model string) Entry {
	e := Entry{Kind: k, Run: run, Model: model, Summary: "s", At: t0}
	if k != Assertion && k != UnverifiableKind {
		e.Refs = []string{"output/x.md"}
	}
	if k == Verification {
		e.Outcome = Pass
	}
	return e
}

func claimWith(t *testing.T, es ...Entry) *Claim {
	t.Helper()
	c := &Claim{ID: "c1", Title: "t"}
	for _, e := range es {
		if err := c.Add(e); err != nil {
			t.Fatalf("add %s: %v", e.Kind, err)
		}
	}
	return c
}

func TestDeriveStatusLadder(t *testing.T) {
	fail := entry(Verification, "run_v", "m3")
	fail.Outcome = Fail
	cases := []struct {
		name string
		es   []Entry
		want Status
	}{
		{"nothing", nil, Hypothesis},
		{"asserted", []Entry{entry(Assertion, "run_a", "m1")}, Hypothesis},
		{"asserted many times by one model", []Entry{entry(Assertion, "run_a", "m1"), entry(Assertion, "run_b", "m1"), entry(Assertion, "run_c", "m1")}, Hypothesis},
		{"reproduced", []Entry{entry(Assertion, "run_a", "m1"), entry(Reproduction, "run_a", "m1")}, Observed},
		{"agreement without a reproduction", []Entry{entry(Assertion, "run_a", "m1"), entry(Agreement, "run_b", "m2")}, Hypothesis},
		{"agreement from the same model", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m1")}, Observed},
		{"agreement from another run and model", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2")}, Corroborated},
		{"agreement with no model recorded", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "")}, Observed},
		{"second reproduction on another model", []Entry{entry(Reproduction, "run_a", "m1"), entry(Reproduction, "run_b", "m2")}, Corroborated},
		{"one outside reproduction is only observed", []Entry{entry(Assertion, "run_a", "m1"), entry(Reproduction, "run_b", "m2")}, Observed},
		{"verified", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m3")}, Verified},
		{"verification without corroboration", []Entry{entry(Reproduction, "run_a", "m1"), entry(Verification, "run_v", "m3")}, Observed},
		{"self verification is ignored", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_a", "m1")}, Corroborated},
		{"rebuttal of a bare hypothesis", []Entry{entry(Assertion, "run_a", "m1"), entry(Rebuttal, "run_b", "m2")}, Contradicted},
		{"own rebuttal retracts an unreproduced claim", []Entry{entry(Assertion, "run_a", "m1"), entry(Rebuttal, "run_a", "m1")}, Contradicted},
		{"own rebuttal of a reproduced claim needs a person", []Entry{entry(Reproduction, "run_a", "m1"), entry(Rebuttal, "run_a", "m1")}, NeedsValidation},
		{"one model through two providers is one family", []Entry{entry(Reproduction, "run_a", "openai-codex/gpt-6-sol"), entry(Agreement, "run_b", "openrouter/openai/gpt-6-sol")}, Observed},
		{"first reproduction without a model does not block corroboration", []Entry{entry(Reproduction, "run_a", ""), entry(Reproduction, "run_b", "m1"), entry(Reproduction, "run_c", "m2")}, Corroborated},
		{"the corroborator cannot verify", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_b", "m2")}, Corroborated},
		{"a verifier on a model already used", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m1")}, Corroborated},
		{"a verifier with no recorded model", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "")}, Corroborated},
		{"failed verification of a hypothesis", []Entry{entry(Assertion, "run_a", "m1"), fail}, Contradicted},
		{"rebuttal of an observed claim", []Entry{entry(Reproduction, "run_a", "m1"), entry(Rebuttal, "run_b", "m2")}, NeedsValidation},
		{"rebuttal of a verified claim", []Entry{entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m3"), entry(Rebuttal, "run_r", "m4")}, NeedsValidation},
		{"unverifiable", []Entry{entry(Assertion, "run_a", "m1"), entry(UnverifiableKind, "run_b", "m2")}, Unverifiable},
		{"unverifiable cannot hide a reproduction", []Entry{entry(Reproduction, "run_a", "m1"), entry(UnverifiableKind, "run_b", "m2")}, Observed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := claimWith(t, tc.es...).Derive(); got != tc.want {
				t.Fatalf("status = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestOneRunCannotVerifyAndFail(t *testing.T) {
	c := claimWith(t, entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m3"))
	fail := entry(Verification, "run_v", "m3")
	fail.Outcome = Fail
	if err := c.Add(fail); err == nil {
		t.Fatal("one run recorded both a passing and a failing verification")
	}
	if got := c.Derive(); got != Verified {
		t.Fatalf("status = %s after the refused entry, want verified", got)
	}
}

func TestEntryValidation(t *testing.T) {
	cases := map[string]struct {
		edit func(*Entry)
		want string
	}{
		"unknown kind":            {func(e *Entry) { e.Kind = "belief" }, "unknown kind"},
		"no run":                  {func(e *Entry) { e.Run = "" }, "no run"},
		"no summary":              {func(e *Entry) { e.Summary = " " }, "no summary"},
		"reproduction no ref":     {func(e *Entry) { e.Kind = Reproduction; e.Refs = nil }, "artifact ref"},
		"verification no ref":     {func(e *Entry) { e.Kind = Verification; e.Outcome = Pass; e.Refs = nil }, "artifact ref"},
		"verification no verdict": {func(e *Entry) { e.Kind = Verification; e.Outcome = "" }, "pass or fail"},
		"outcome on agreement":    {func(e *Entry) { e.Kind = Agreement; e.Outcome = Pass }, "only applies"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := entry(Assertion, "run_a", "m1")
			e.Refs = []string{"output/x.md"}
			tc.edit(&e)
			c := &Claim{ID: "c1", Title: "t"}
			if err := c.Add(e); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestAddRefusesTheSameRunTwice(t *testing.T) {
	c := claimWith(t, entry(Reproduction, "run_a", "m1"))
	if err := c.Add(entry(Reproduction, "run_a", "m1")); err == nil {
		t.Fatal("one run was counted twice as a reproduction")
	}
	if err := c.Add(entry(Agreement, "run_a", "m1")); err != nil {
		t.Fatalf("a different kind from the same run was refused: %v", err)
	}
}

func TestFileValidation(t *testing.T) {
	ok := func() *File {
		return &File{Scope: "sweep", Claims: []Claim{{ID: "a", Title: "t"}, {ID: "b", Title: "t"}}}
	}
	if err := ok().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*File){
		"bad scope": func(f *File) { f.Scope = "../x" },
		"bad id":    func(f *File) { f.Claims[0].ID = "A!" },
		"dup id":    func(f *File) { f.Claims[1].ID = "a" },
		"no title":  func(f *File) { f.Claims[0].Title = "" },
		"bad entry": func(f *File) { f.Claims[0].Entries = []Entry{{Kind: Agreement, Run: "run_a", Summary: "s"}} },
	} {
		f := ok()
		edit(f)
		if err := f.Validate(); err == nil {
			t.Errorf("%s: validate accepted it", name)
		}
	}
}

func TestStoreRoundTripAndGuards(t *testing.T) {
	s := New(t.TempDir())
	f, err := s.Load("sweep")
	if err != nil || len(f.Claims) != 0 {
		t.Fatalf("a missing scope should load empty: %v %v", f, err)
	}
	f.Claims = append(f.Claims, Claim{ID: "c1", Title: "t", Entries: []Entry{entry(Reproduction, "run_a", "m1")}})
	if err := s.Save(f); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("sweep")
	if err != nil || got.Claim("c1").Derive() != Observed {
		t.Fatalf("round trip: %v %+v", err, got)
	}
	if scopes, _ := s.Scopes(); len(scopes) != 1 || scopes[0] != "sweep" {
		t.Fatalf("scopes = %v", scopes)
	}
	if _, err := s.Load("../evil"); err == nil {
		t.Fatal("loaded a path-shaped scope")
	}
	if err := os.WriteFile(filepath.Join(s.Dir(), "Not A Scope.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if scopes, _ := s.Scopes(); len(scopes) != 1 {
		t.Fatalf("scopes listed a name that is not a valid id: %v", scopes)
	}
	raw, _ := os.ReadFile(s.Path("sweep"))
	if err := os.WriteFile(s.Path("sweep"), []byte(strings.Replace(string(raw), `"version": 1`, `"version": 99`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("sweep"); err == nil || !strings.Contains(err.Error(), "newer aeon") {
		t.Fatalf("a newer schema was read: %v", err)
	}
	zero := strings.Replace(string(raw), `"version": 1`, `"version": 0`, 1)
	if err := os.WriteFile(s.Path("sweep"), []byte(zero), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("sweep"); err == nil || !strings.Contains(err.Error(), "at least 1") {
		t.Fatalf("schema version 0 was read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir(), "other.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("other"); err == nil {
		t.Fatal("a file holding another scope was accepted")
	}
	bad := &File{Scope: "sweep", Claims: []Claim{{ID: "c1"}}}
	if err := s.Save(bad); err == nil {
		t.Fatal("saved an invalid file")
	}
}

func TestOneModelUnderItsRealProviderSpellingsIsOneVendor(t *testing.T) {
	spellings := []string{
		"anthropic/claude-opus-5-5",
		"openrouter/anthropic/claude-opus-5.5",
		"bankr/claude-opus-5.5",
		"cursor/claude-opus-5-5-fast",
		"anthropic/claude-sonnet-5-5",
		"anthropic/claude-haiku-5-5",
		"anthropic/claude-opus-5-5-20261101",
		"openrouter/anthropic/claude-opus-5.5:thinking",
	}
	for _, s := range spellings {
		if got := family(s); got != "anthropic" {
			t.Errorf("family(%q) = %q, want anthropic", s, got)
		}
	}
	for want, models := range map[string][]string{
		"openai":   {"openai-codex/gpt-6-sol", "openrouter/openai/gpt-6-sol", "openai/gpt-5.5"},
		"deepseek": {"deepseek/deepseek-v4-pro", "deepseek/deepseek-flash", "openrouter/deepseek/deepseek-v4-pro"},
		"xai":      {"xai-oauth/grok-4.20-0309-non-reasoning", "openrouter/x-ai/grok-4.7"},
		"meta":     {"openrouter/meta/muse-spark-1.3"},
		"particle": {"openrouter/particle-ai/particle-1"},
	} {
		for _, m := range models {
			if got := family(m); got != want {
				t.Errorf("family(%q) = %q, want %s", m, got, want)
			}
		}
	}
	if family("acme/novel-model-2-fast") != family("other/novel-model-2") {
		t.Error("an unknown model's spelling variants were not folded")
	}
	if family("acme/novel-model-2") == family("acme/novel-model-3") {
		t.Error("two different unknown models collapsed into one")
	}
}

func TestOneVendorAloneNeverReachesVerified(t *testing.T) {
	opus, sonnet, haiku := "anthropic/claude-opus-5-5", "openrouter/anthropic/claude-sonnet-5.5", "bankr/claude-haiku-5.5"
	c := claimWith(t, entry(Reproduction, "run_a", opus), entry(Agreement, "run_b", sonnet), entry(Verification, "run_v", haiku))
	if got := c.Derive(); got != Observed {
		t.Fatalf("three Claude models reached %s, want observed", got)
	}
	d := claimWith(t, entry(Reproduction, "run_a", opus), entry(Agreement, "run_b", "openai-codex/gpt-6-sol"), entry(Verification, "run_v", "bankr/claude-opus-5.5"))
	if got := d.Derive(); got != Corroborated {
		t.Fatalf("a verifier from the observer's vendor reached %s, want corroborated", got)
	}
	e := claimWith(t, entry(Reproduction, "run_a", opus), entry(Agreement, "run_b", "openai-codex/gpt-6-sol"), entry(Verification, "run_v", "deepseek/deepseek-v4-pro"))
	if got := e.Derive(); got != Verified {
		t.Fatalf("three vendors reached %s, want verified", got)
	}
}

func TestALaterEntryFromTheVerifiersVendorDoesNotTakeVerifiedBack(t *testing.T) {
	c := claimWith(t, entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m3"))
	if err := c.Add(entry(Assertion, "run_late", "m3")); err != nil {
		t.Fatal(err)
	}
	if got := c.Derive(); got != Verified {
		t.Fatalf("a later assertion on the verifier's vendor demoted the claim to %s", got)
	}
}

func TestARebuttalKeepsAReproducedClaimFromVerifiedEvenWithAVerifier(t *testing.T) {
	c := claimWith(t, entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Rebuttal, "run_r", "m3"), entry(Verification, "run_v", "m3"))
	if got := c.Derive(); got != NeedsValidation {
		t.Fatalf("status = %s, want needs_validation (reproduced and rebutted)", got)
	}
}

func TestAVerificationRecordedFirstStillFailsTheVendorCheck(t *testing.T) {
	// Operator's order: verification on sonnet, then reproduction on opus, then agreement on gpt
	first := claimWith(t,
		entry(Verification, "run_v", "anthropic/claude-sonnet-5-5"),
		entry(Reproduction, "run_a", "anthropic/claude-opus-5-5"),
		entry(Agreement, "run_b", "openai-codex/gpt-6-sol"))
	usual := claimWith(t,
		entry(Reproduction, "run_a", "anthropic/claude-opus-5-5"),
		entry(Agreement, "run_b", "openai-codex/gpt-6-sol"),
		entry(Verification, "run_v", "anthropic/claude-sonnet-5-5"))
	if got := first.Derive(); got != Corroborated {
		t.Fatalf("a verifier from the reproducer's vendor recorded first reached %s, want corroborated", got)
	}
	if first.Derive() != usual.Derive() {
		t.Fatalf("the same entries give %s in one order and %s in the other", first.Derive(), usual.Derive())
	}
}

func TestAVerifierWhoseVendorAgreedOrRebuttedLaterDoesNotPass(t *testing.T) {
	late := claimWith(t,
		entry(Reproduction, "run_a", "m1"),
		entry(Agreement, "run_b", "m2"),
		entry(Verification, "run_v", "m3"),
		entry(Agreement, "run_c", "m3"))
	if got := late.Derive(); got == Verified {
		t.Fatal("a verifier whose vendor agreed with the claim afterwards counted as independent")
	}
}

func TestALaterBareAssertionStillDoesNotTakeAVerificationBack(t *testing.T) {
	c := claimWith(t, entry(Reproduction, "run_a", "m1"), entry(Agreement, "run_b", "m2"), entry(Verification, "run_v", "m3"))
	if err := c.Add(entry(Assertion, "run_late", "m3")); err != nil {
		t.Fatal(err)
	}
	if got := c.Derive(); got != Verified {
		t.Fatalf("a later bare assertion on the verifier's vendor demoted the claim to %s", got)
	}
}

func TestFamilyReadsAProviderPrefixedNameAndDropsATag(t *testing.T) {
	for m, want := range map[string]string{
		"cursor/cursor-grok-4.5":            "xai",
		"cursor/cursor-grok-4.6-fast":       "xai",
		"cursor/grok-4.7-500k":              "xai",
		"openrouter/acme/novel-model:free":  "novel-model",
		"openrouter/acme/novel-model:batch": "novel-model",
	} {
		if got := family(m); got != want {
			t.Errorf("family(%q) = %q, want %q", m, got, want)
		}
	}
	if family("openrouter/acme/novel:free") == family("openrouter/other/different:free") {
		t.Error("two different unknown models collapsed into their shared :free tag")
	}
}
