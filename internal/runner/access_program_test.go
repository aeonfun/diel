package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// A skill's cyber_access_program reaches omp as an engine-written extension
// in the run dir, and the record says what the run asked for. A skill without
// it gets no extension, so omp's own request is left as it was.
func TestCyberAccessProgramExtension(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, want string }{
		{"daybreak", "cyber_access_program = \"daybreak_blue\"\n", "daybreak_blue"},
		{"unset", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeInstance(t, root)
			man := filepath.Join(root, "skills", "heartbeat", "skill.toml")
			raw, err := os.ReadFile(man)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(man, append([]byte(tc.line), raw...), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
			if err != nil {
				t.Fatal(err)
			}
			var exts []string
			var src string
			inv := &skillsInvoker{steps: map[string]func(omp.Request) error{
				"heartbeat": func(req omp.Request) error {
					exts = req.Extensions
					if len(exts) == 1 {
						b, err := os.ReadFile(exts[0])
						if err != nil {
							return err
						}
						src = string(b)
					}
					return nil
				},
			}}
			rec, err := runWith(t, cfg, inv, fuQuiet, nil)
			if err != nil {
				t.Fatal(err)
			}
			if rec.CyberAccessProgram != tc.want {
				t.Fatalf("record cyber_access_program = %q, want %q", rec.CyberAccessProgram, tc.want)
			}
			if tc.want == "" {
				if len(exts) != 0 {
					t.Fatalf("a skill without cyber_access_program got extensions %v", exts)
				}
				return
			}
			if len(exts) != 1 {
				t.Fatalf("extensions = %v, want one", exts)
			}
			wantDir := filepath.Join(cfg.WorkspaceDir, ".aeon", rec.ID, "omp-ext")
			if filepath.Dir(exts[0]) != wantDir {
				t.Fatalf("extension at %s, want under %s", exts[0], wantDir)
			}
			if !strings.Contains(src, `const PROGRAM = "daybreak_blue";`) {
				t.Fatalf("extension source does not ask for daybreak_blue:\n%s", src)
			}
		})
	}
}
