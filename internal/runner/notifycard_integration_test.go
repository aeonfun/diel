package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/omp"
)

func TestRunUsesFreshOperatorCard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		card     string
		wantSend bool
	}{
		{name: "short card", card: "Short operator result", wantSend: true},
		{name: "quiet card", card: noNotifyCard, wantSend: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			cfg := notifyCfg(t, root)
			n := &recordNotify{}
			f := &fakeOMP{text: "HEARTBEAT_OK", inspect: func(req omp.Request) error {
				p := filepath.Join(req.Workspace, "output", "heartbeat", "card.md")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return err
				}
				return os.WriteFile(p, []byte(tc.card), 0o644)
			}}
			_, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true}, Deps{
				OMP: f, Git: noopGit{}, Notify: n,
				Now: func() time.Time { return time.Now().UTC() },
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantSend {
				if len(n.msgs) != 1 || !strings.Contains(n.msgs[0].Body, tc.card) || strings.Contains(n.msgs[0].Body, "HEARTBEAT_OK") {
					t.Fatalf("sent messages: %+v", n.msgs)
				}
			} else if len(n.msgs) != 0 {
				t.Fatalf("quiet card sent %d messages", len(n.msgs))
			}
		})
	}
}
