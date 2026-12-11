package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/diel/internal/langfuse"
)

// A settings-chat turn is sent to Langfuse as a diel:chat trace when the
// export is configured.
func TestSendExportsTurnToLangfuse(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/public/otel/v1/traces" {
			got <- string(body)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv("DIEL_LANGFUSE_IN_TESTS", "1")
	t.Setenv(langfuse.EnvPublicKey, "pk-lf-test")
	t.Setenv(langfuse.EnvSecretKey, "sk-lf-test")
	t.Setenv(langfuse.EnvHost, srv.URL)

	cfg := newWorkspace(t)
	tr := New(cfg, fakeStreamer{text: "nothing to change"}, fakePub{}).Send(context.Background(), "what is my timezone?", nil)
	if tr.Err != nil {
		t.Fatal(tr.Err)
	}
	select {
	case body := <-got:
		if !json.Valid([]byte(body)) || !strings.Contains(body, "diel:chat") || !strings.Contains(body, "nothing to change") || !strings.Contains(body, "what is my timezone?") {
			t.Fatalf("export body = %s", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no export within 10s")
	}
}
