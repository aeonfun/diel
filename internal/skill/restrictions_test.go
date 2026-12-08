package skill

import "testing"

func TestExtractDoNotSectionKeepsAllBullets(t *testing.T) {
	body := "# x\n\n## Do not\n\n- first rule\n- second rule\n\n## Output\n\ntext\n"
	got := ExtractDoNotSection(body)
	want := "## Do not\n- first rule\n- second rule"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExtractDoNotSection(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "absent", body: "# x\n\n## Output\ntext\n", want: ""},
		{name: "empty", body: "# x\n\n## Do not\n\n## Output\ntext\n", want: ""},
		{name: "case insensitive", body: "# x\n\n## DO NOT\n\n- rule\n", want: "## Do not\n- rule"},
		{name: "tab separated heading", body: "# x\n\n##\tDo not\n\n- rule\n\n##\tOutput\ntext\n", want: "## Do not\n- rule"},
		{name: "h3 stays in section", body: "# x\n\n## Do not\n\n### Detail\n- rule\n\n## Output\ntext\n", want: "## Do not\n### Detail\n- rule"},
		{name: "inline text is not heading", body: "# x\n\ntext mentioning ## Do not\n", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractDoNotSection(tt.body); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSafetyPromptDoesNotClaimRuntimeEnforcement(t *testing.T) {
	got := SafetyPrompt("## Do not\n- rule")
	if got != "CRITICAL SAFETY RULES:\n\n## Do not\n- rule\n\n---\n\n" {
		t.Fatalf("unexpected safety prompt: %q", got)
	}
	if got := SafetyPrompt(""); got != "" {
		t.Fatalf("empty section produced prompt %q", got)
	}
}
