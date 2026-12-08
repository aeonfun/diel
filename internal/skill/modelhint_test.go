package skill

import (
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// model_hints names, per provider, the model a skill runs on in place of that
// provider's default for its tier (security skills on openai-codex, whose
// default models are refused cyber access).
func TestModelHints(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "scan", "name = \"scan\"\nmodel = \"standard\"\n[model_hints]\nopenai-codex = \"openai-codex/gpt-6-sol\"\n")
	sk, err := Load(ws, "scan", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	def := config.DefaultModel("openai-codex", "standard")
	if got := sk.HintedModel("openai-codex", def); got != "openai-codex/gpt-6-sol" {
		t.Fatalf("codex default not replaced: %q", got)
	}
	if got := sk.HintedModel("anthropic", config.DefaultModel("anthropic", "standard")); got != config.DefaultModel("anthropic", "standard") {
		t.Fatalf("a provider without a hint changed model: %q", got)
	}
	pinned, err := Load(ws, "scan", config.SkillConfig{Model: "openai-codex/gpt-6.1-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pinned.HintedModel("openai-codex", "openai-codex/gpt-6.1-sol"); got != "openai-codex/gpt-6.1-sol" {
		t.Fatalf("the operator's [skills.scan] model pin was replaced: %q", got)
	}

	for _, bad := range []string{
		`openai-codex = "gpt-6-sol"`,
		`openai-codex = "anthropic/claude-opus-5-5"`,
		`OpenAI-Codex = "OpenAI-Codex/gpt-6-sol"`,
		`openai-codex = "openai-codex/"`,
	} {
		writeSkill(t, ws, "bad", "name = \"bad\"\n[model_hints]\n"+bad+"\n")
		if _, err := Load(ws, "bad", config.SkillConfig{}); err == nil || !strings.Contains(err.Error(), "model_hints") {
			t.Fatalf("%s: want a model_hints error, got %v", bad, err)
		}
	}
}

// cyber_access_program is a closed set: an unknown value would otherwise send
// codex a program it rejects on every request.
func TestCyberAccessProgram(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "scan", "name = \"scan\"\ncyber_access_program = \"daybreak_blue\"\n[model_hints]\nopenai-codex = \"openai-codex/gpt-6-sol\"\n")
	sk, err := Load(ws, "scan", config.SkillConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if sk.CyberAccessProgram != "daybreak_blue" {
		t.Fatalf("CyberAccessProgram = %q", sk.CyberAccessProgram)
	}
	writeSkill(t, ws, "plain", "name = \"plain\"\n")
	if sk, err := Load(ws, "plain", config.SkillConfig{}); err != nil || sk.CyberAccessProgram != "" {
		t.Fatalf("a skill without the key asks for %q (err %v)", sk.CyberAccessProgram, err)
	}
	for _, bad := range []string{"Daybreak_Blue", "gpt-daybreak-blue-latest", "blue"} {
		writeSkill(t, ws, "bad", "name = \"bad\"\ncyber_access_program = \""+bad+"\"\n")
		if _, err := Load(ws, "bad", config.SkillConfig{}); err == nil || !strings.Contains(err.Error(), "cyber_access_program") {
			t.Fatalf("%s: want a cyber_access_program error, got %v", bad, err)
		}
	}
}
