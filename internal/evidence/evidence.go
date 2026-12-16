// Package evidence keeps claims made during an investigation and the evidence
// for and against them. A claim's status is never set by whoever made it: it is
// derived from the evidence entries, so one model repeating itself, or many
// models agreeing, cannot reach a stronger status than the evidence supports.
// Agreement, reproduction and verification are different kinds of entry and
// stay different in the record.
package evidence

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is written to every evidence file. A file with a higher version
// was written by a newer engine and is refused rather than rewritten.
const SchemaVersion = 1

// Status is a claim's derived standing.
type Status string

const (
	// Hypothesis: asserted, nothing observed yet.
	Hypothesis Status = "hypothesis"
	// Observed: a run reproduced or directly observed it and left an artifact.
	Observed Status = "observed"
	// Corroborated: observed, and a different run on a different model reached
	// the same result independently.
	Corroborated Status = "corroborated"
	// Verified: corroborated, and a separate verification run passed.
	Verified Status = "verified"
	// Contradicted: an independent run produced evidence against it.
	Contradicted Status = "contradicted"
	// Unverifiable: marked as untestable, with nothing observed.
	Unverifiable Status = "unverifiable"
	// NeedsValidation: the evidence conflicts, so a person must decide.
	NeedsValidation Status = "needs_validation"
)

// Kind is what an entry says about a claim.
type Kind string

const (
	// Assertion: a run claims it. Counts for nothing on its own.
	Assertion Kind = "assertion"
	// Reproduction: a run observed it and kept an artifact.
	Reproduction Kind = "reproduction"
	// Agreement: a run reached the same conclusion, with its own artifact.
	Agreement Kind = "agreement"
	// Rebuttal: a run produced evidence against it.
	Rebuttal Kind = "rebuttal"
	// Verification: a verifier run checked it; Outcome says how it went.
	Verification Kind = "verification"
	// Unverifiable: a run says the claim cannot be tested, and why.
	UnverifiableKind Kind = "unverifiable"
)

// Outcome is a verification entry's result.
type Outcome string

const (
	Pass Outcome = "pass"
	Fail Outcome = "fail"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidKind reports whether k is an entry kind.
func ValidKind(k Kind) bool {
	switch k {
	case Assertion, Reproduction, Agreement, Rebuttal, Verification, UnverifiableKind:
		return true
	}
	return false
}

// ValidID reports whether s is usable as a claim or scope id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// Entry is one piece of evidence. Run, Skill, Model and Provider are read from
// the run's ledger record when the entry is added, never taken from the caller,
// so the model recorded is the one that actually ran.
type Entry struct {
	Kind     Kind     `json:"kind"`
	Run      string   `json:"run"`
	Skill    string   `json:"skill,omitempty"`
	Model    string   `json:"model,omitempty"`
	Provider string   `json:"provider,omitempty"`
	Outcome  Outcome  `json:"outcome,omitempty"`
	Summary  string   `json:"summary"`
	Refs     []string `json:"refs,omitempty"`
	// RefSHA256 is the hash of each ref's content when the entry was added, so
	// a later edit to the artifact shows.
	RefSHA256 map[string]string `json:"ref_sha256,omitempty"`
	At        time.Time         `json:"at"`
}

// Claim is one thing the investigation says is true.
type Claim struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Location string  `json:"location,omitempty"`
	Task     string  `json:"task,omitempty"`
	Entries  []Entry `json:"entries"`
}

// File is the unit of persistence: the claims of one scope, usually a campaign.
type File struct {
	Version int     `json:"version"`
	Scope   string  `json:"scope"`
	Claims  []Claim `json:"claims"`
}

// Claim returns the claim with id, or nil.
func (f *File) Claim(id string) *Claim {
	for i := range f.Claims {
		if f.Claims[i].ID == id {
			return &f.Claims[i]
		}
	}
	return nil
}

// Validate checks the structure of the file: ids, unique claims, and entries
// that are well formed for their kind.
func (f *File) Validate() error {
	if !ValidID(f.Scope) {
		return fmt.Errorf("evidence scope %q must be 1-64 characters of a-z, 0-9 and hyphens, not starting with a hyphen", f.Scope)
	}
	seen := map[string]bool{}
	for i := range f.Claims {
		c := &f.Claims[i]
		if !ValidID(c.ID) {
			return fmt.Errorf("claim id %q must be 1-64 characters of a-z, 0-9 and hyphens, not starting with a hyphen", c.ID)
		}
		if seen[c.ID] {
			return fmt.Errorf("claim id %q is used twice", c.ID)
		}
		seen[c.ID] = true
		if strings.TrimSpace(c.Title) == "" {
			return fmt.Errorf("claim %s has no title", c.ID)
		}
		for j := range c.Entries {
			if err := c.Entries[j].validate(); err != nil {
				return fmt.Errorf("claim %s entry %d: %w", c.ID, j+1, err)
			}
		}
	}
	return nil
}

func (e *Entry) validate() error {
	switch e.Kind {
	case Assertion, Reproduction, Agreement, Rebuttal, Verification, UnverifiableKind:
	default:
		return fmt.Errorf("unknown kind %q", e.Kind)
	}
	if e.Run == "" {
		return fmt.Errorf("no run")
	}
	if strings.TrimSpace(e.Summary) == "" {
		return fmt.Errorf("no summary")
	}
	if e.Kind == Verification {
		if e.Outcome != Pass && e.Outcome != Fail {
			return fmt.Errorf("a verification needs outcome pass or fail")
		}
	} else if e.Outcome != "" {
		return fmt.Errorf("outcome only applies to a verification")
	}
	if needsRef(e.Kind) && len(e.Refs) == 0 {
		return fmt.Errorf("a %s needs at least one artifact ref", e.Kind)
	}
	return nil
}

// needsRef reports whether an entry must point at an artifact. An assertion and
// an unverifiable note are statements; everything else has to show its work.
func needsRef(k Kind) bool {
	switch k {
	case Reproduction, Agreement, Rebuttal, Verification:
		return true
	}
	return false
}

// Add appends entry to the claim after checking it. The status it leads to is
// derived by Derive; Add never takes one.
func (c *Claim) Add(e Entry) error {
	if err := e.validate(); err != nil {
		return err
	}
	for _, o := range c.Entries {
		if o.Kind == e.Kind && o.Run == e.Run {
			return fmt.Errorf("run %s already recorded a %s for claim %s", e.Run, e.Kind, c.ID)
		}
	}
	c.Entries = append(c.Entries, e)
	return nil
}

// vendorKeywords map the start of a model name or provider segment to the
// vendor that trained the model. Order matters only where one keyword is a
// prefix of another.
var vendorKeywords = []struct{ prefix, vendor string }{
	{"claude", "anthropic"}, {"anthropic", "anthropic"},
	{"gpt", "openai"}, {"openai", "openai"}, {"codex", "openai"}, {"o1", "openai"}, {"o3", "openai"}, {"o4", "openai"},
	{"gemini", "google"}, {"gemma", "google"}, {"google", "google"},
	{"grok", "xai"}, {"xai", "xai"},
	{"deepseek", "deepseek"},
	{"llama", "meta"}, {"muse", "meta"}, {"meta", "meta"},
	{"mistral", "mistral"}, {"codestral", "mistral"},
	{"qwen", "alibaba"}, {"kimi", "moonshot"}, {"moonshot", "moonshot"},
	{"glm", "zai"}, {"zai", "zai"}, {"particle", "particle"},
}

// variantSuffix strips what makes two spellings of one model differ: a fast or
// long-context variant, a thinking mode and a date stamp.
var variantSuffix = regexp.MustCompile(`(-fast|-1m|-latest|-thinking|-non-reasoning|-\d{8}|-\d{4}-\d{2}-\d{2})+$`)

// family reduces a model id to the party whose independence counts. Providers
// spell one model several ways (anthropic/claude-opus-5-5,
// openrouter/anthropic/claude-opus-5.5, bankr/claude-opus-5.5,
// cursor/claude-opus-5-5-fast), and several models of one vendor share
// training, so the vendor is what has to differ. A model whose vendor is not
// known stands for itself, with the spelling variants folded.
func family(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.ReplaceAll(m, ".", "-")
	segs := strings.Split(m, "/")
	for i, s := range segs {
		// a ":free" or ":thinking" tail is a variant of the model, not its name
		if j := strings.Index(s, ":"); j >= 0 {
			segs[i] = s[:j]
		}
	}
	for i := len(segs) - 1; i >= 0; i-- {
		for _, k := range vendorKeywords {
			if strings.HasPrefix(segs[i], k.prefix) {
				return k.vendor
			}
		}
	}
	// a provider can put its own name in front of the model's: cursor-grok-4-5
	for _, piece := range strings.Split(segs[len(segs)-1], "-") {
		for _, k := range vendorKeywords {
			if strings.HasPrefix(piece, k.prefix) {
				return k.vendor
			}
		}
	}
	return variantSuffix.ReplaceAllString(segs[len(segs)-1], "")
}

// argued is the set of model families behind the entries that took a side on
// the claim, as seen from the verification at index at. A reproduction, an
// agreement or a rebuttal counts wherever it was recorded, before the
// verification or after: the order the entries were added in must not let a
// verifier that shares a vendor with the reproducer pass. A bare assertion counts
// only when it came before the verification, so a later one does not take a
// verification back.
func (c *Claim) argued(at int) map[string]bool {
	m := map[string]bool{}
	for i, e := range c.Entries {
		if e.Model == "" {
			continue
		}
		switch e.Kind {
		case Reproduction, Agreement, Rebuttal:
			m[family(e.Model)] = true
		case Assertion:
			if i < at {
				m[family(e.Model)] = true
			}
		}
	}
	return m
}

// corroborated reports whether a reproduction and a second reproduction or
// agreement came from different runs on different vendors. A run with no
// recorded model never counts as different.
func (c *Claim) corroborated() bool {
	for i := range c.Entries {
		r := &c.Entries[i]
		if r.Kind != Reproduction || r.Model == "" {
			continue
		}
		for j := range c.Entries {
			e := &c.Entries[j]
			if (e.Kind == Reproduction || e.Kind == Agreement) && e.Run != r.Run && e.Model != "" && family(e.Model) != family(r.Model) {
				return true
			}
		}
	}
	return false
}

// independentVerifier reports whether the verification at index i came from a
// run that took no other part, on a vendor that has not reproduced, agreed with
// or rebutted the claim, wherever in the entries that happened, and had not
// asserted it before. A verifier with no recorded model is not independent.
func (c *Claim) independentVerifier(i int) bool {
	v := &c.Entries[i]
	if v.Model == "" {
		return false
	}
	for _, e := range c.Entries {
		if e.Kind != Verification && e.Run == v.Run {
			return false
		}
	}
	return !c.argued(i)[family(v.Model)]
}

// Derive computes the claim's status from its entries alone.
//
//	hypothesis       asserted, nothing reproduced
//	observed         a run reproduced it and kept an artifact
//	corroborated     observed, and a reproduction and a second reproduction or
//	                 agreement came from different runs on different vendors
//	verified         corroborated, and a verification passed from a run that
//	                 took no other part, on a vendor that never reproduced,
//	                 agreed with or rebutted the claim, wherever that entry
//	                 sits, and had not asserted it before the verification
//	contradicted     a run rebutted it, or a verifier failed it, and nothing
//	                 was reproduced
//	needs_validation something was reproduced and a run rebutted it, so a
//	                 person has to decide
//	unverifiable     marked so, and nothing was reproduced
//
// A rebuttal counts from any run, the asserter's own included: a run that finds
// its own claim false has retracted it.
func (c *Claim) Derive() Status {
	reproduced, verified, rebutted, marked := false, false, false, false
	for i := range c.Entries {
		e := &c.Entries[i]
		switch e.Kind {
		case Reproduction:
			reproduced = true
		case Rebuttal:
			rebutted = true
		case Verification:
			switch {
			case e.Outcome == Fail:
				rebutted = true
			case c.independentVerifier(i):
				verified = true
			}
		case UnverifiableKind:
			marked = true
		}
	}
	corroborated := c.corroborated()
	switch {
	case rebutted && reproduced:
		return NeedsValidation
	case rebutted:
		return Contradicted
	case !reproduced && marked:
		return Unverifiable
	case !reproduced:
		return Hypothesis
	case corroborated && verified:
		return Verified
	case corroborated:
		return Corroborated
	}
	return Observed
}
