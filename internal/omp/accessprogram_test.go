package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A skill's cyber access program reaches codex as the request field
// access_programs.cyber, set by an engine-written omp extension; the program
// is quoted into it and nothing but the closed set is accepted.
func TestWriteAccessProgramExtension(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "omp-ext")
	path, err := WriteAccessProgramExtension(dir, "daybreak_blue")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, AccessProgramExtensionName) {
		t.Fatalf("path = %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`const PROGRAM = "daybreak_blue";`,
		`pi.on("before_provider_request"`,
		// Only codex requests are touched, so a cascade attempt on another
		// provider sends its usual body.
		`ctx?.model?.api !== "openai-codex-responses"`,
		// A copy, never an in-place edit: omp replays a rejected request after
		// deleting the field from its own body, and an in-place edit would
		// put it back on every replay.
		`return { ...payload, access_programs: { cyber: PROGRAM } };`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("extension source missing %q:\n%s", want, src)
		}
	}
	for _, bad := range []string{"", "Daybreak_Blue", "gpt-daybreak-blue-latest", `daybreak_blue"; process.exit(1); "`} {
		if _, err := WriteAccessProgramExtension(dir, bad); err == nil {
			t.Errorf("program %q accepted", bad)
		}
	}
	for _, p := range append([]string{""}, CyberAccessPrograms...) {
		if !ValidCyberAccessProgram(p) {
			t.Errorf("%q not valid", p)
		}
	}
}

// Request.Extensions become --extension flags; omp loads explicit extension
// paths even under --no-extensions, which only stops its own discovery.
func TestArgvPassesExtensions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	dir := t.TempDir()
	isolateOMPResolution(t)
	argsPath := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "omp")
	if err := os.WriteFile(bin, []byte(argsRecorder), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"ARGS_PATH=" + argsPath}
	ext := filepath.Join(dir, "omp-ext", AccessProgramExtensionName)
	if _, err := (Exec{}).Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "scan", ExtraEnv: env, Extensions: []string{ext}}); err != nil {
		t.Fatal(err)
	}
	args := recordedArgs(t, argsPath)
	i := slices.Index(args, "--extension")
	if i < 0 || i+1 >= len(args) || args[i+1] != ext {
		t.Fatalf("argv has no --extension %s: %q", ext, args)
	}
	if !slices.Contains(args, "--no-extensions") {
		t.Fatalf("argv lost --no-extensions: %q", args)
	}
	if _, err := (Exec{}).Run(context.Background(), Request{Binary: bin, Workspace: dir, Prompt: "scan", ExtraEnv: env}); err != nil {
		t.Fatal(err)
	}
	// A run without extensions of its own loads only the attribution one.
	args = recordedArgs(t, argsPath)
	var exts []string
	for i, a := range args {
		if a == "--extension" && i+1 < len(args) {
			exts = append(exts, args[i+1])
		}
	}
	if want := attributionExtension(); want == "" || !slices.Equal(exts, []string{want}) {
		t.Fatalf("a run without extensions passed --extension %q, want only %q", exts, want)
	}
}
