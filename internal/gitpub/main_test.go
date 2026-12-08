package gitpub

import (
	"os"
	"testing"

	"github.com/aeonfun/aeon-next/internal/gitsafe"
)

// TestMain asks the real git on PATH whether it takes --attr-source before
// any test puts a fake git in front of it. gitsafe probes that once per
// process, on the first engine git command, with whatever git PATH names
// then. When a timeout test ran first (go test -shuffle), the probe ran its
// fake git, which hangs on anything but --version: the probe blocked 60s
// inside the 5s bound of the call that triggered it, and that call then
// failed as timed out. A fake that exits at once would instead fix the
// cached answer for the whole package from a git that is not real.
func TestMain(m *testing.M) {
	gitsafe.AttrSourceSupported()
	os.Exit(m.Run())
}
