package pack

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
)

// Installing the security pack must not flip [security] outbound: a fresh vuln
// instance stays stage-only until the operator turns outbound on deliberately.
func TestInstallSecurityKeepsOutboundOff(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "aeon.toml"), []byte("version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "examples", "security")
	if _, err := os.Stat(src); err != nil {
		t.Skip("examples/security not found")
	}
	if _, err := InstallWith(root, src, "", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Outbound() != "off" || cfg.OutboundOn() {
		t.Fatalf("security pack install set outbound = %q, want off", cfg.Outbound())
	}
}
