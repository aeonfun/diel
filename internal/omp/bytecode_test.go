package omp

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBuildEnvPythonImportsDoNotWriteBytecode(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	for _, mode := range []string{"default", "declared-empty"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "helper.py"), []byte("value = 42\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			parent := []string{"PATH=" + os.Getenv("PATH"), "PYTHONDONTWRITEBYTECODE="}
			spec := EnvSpec{}
			if mode == "declared-empty" {
				spec.Extra = []string{"PYTHONDONTWRITEBYTECODE"}
			}
			cmd := exec.Command(python, "-c", "import helper; assert helper.value == 42")
			cmd.Dir = root
			cmd.Env = BuildEnv(parent, spec)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("python import: %v: %s", err, out)
			}
			if _, err := os.Stat(filepath.Join(root, "__pycache__")); !os.IsNotExist(err) {
				t.Fatalf("python import wrote a bytecode cache: %v", err)
			}
		})
	}
}
