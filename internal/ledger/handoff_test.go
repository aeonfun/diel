package ledger

import (
	"strings"
	"testing"
)

func TestParseHandoff(t *testing.T) {
	h, err := ParseHandoff([]byte(`{"type":"epoch.spec","version":1,"payload":{"spec_path":"output/spec/latest.json","requirements":["tests"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if h.Ref() != "epoch.spec@v1" || !strings.Contains(string(h.Payload), `"spec_path"`) {
		t.Fatalf("parsed handoff = %+v", h)
	}
}

func TestParseHandoffRejectsInvalidEnvelope(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"unknown field", `{"type":"epoch.spec","version":1,"paylod":{}}`, "unknown field"},
		{"bad type", `{"type":"Epoch Spec","version":1,"payload":{}}`, "lowercase dotted identifier"},
		{"missing version", `{"type":"epoch.spec","payload":{}}`, "at least 1"},
		{"array payload", `{"type":"epoch.spec","version":1,"payload":[]}`, "JSON object"},
		{"null payload", `{"type":"epoch.spec","version":1,"payload":null}`, "JSON object"},
		{"trailing value", `{"type":"epoch.spec","version":1,"payload":{}} {}`, "multiple values"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseHandoff([]byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseHandoff error = %v, want %q", err, tc.want)
			}
		})
	}
}
