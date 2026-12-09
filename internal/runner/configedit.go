package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aeonfun/aeon-next/internal/configtrust"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// configFile is the workspace config an operator edits by hand.
const configFile = "aeon.toml"

// configFingerprint is the security fingerprint of the workspace's aeon.toml
// as the run starts (configtrust.Fingerprint), or nil when it cannot be read.
func configFingerprint(workspace string) map[string]string {
	f, err := configtrust.Load(workspace)
	if err != nil {
		return nil
	}
	return configtrust.Fingerprint(f)
}

// keepConfigEdit handles aeon.toml modified while a local run was in flight.
// The snapshot cannot tell an operator's hand edit from the skill's write, and
// counting it as the run's used to fail the run and revert the operator's edit.
// The edit is kept (marked allowed) and the run is not blamed, but it never
// widens what a later run gets on its own: an edit that changes a security
// setting (configtrust: grants, secrets, outbound, sandbox, a skill's runtime,
// scope or permissions...) records the same hold a pulled change does, so no
// run starts until the operator reviews it and runs `aeon daemon
// trust-config`. An aeon.toml that no longer parses, a deleted or replaced
// one, and any edit on Actions (no operator there) stay violations as before.
// It returns a note for the run's log, or "" when aeon.toml did not change.
func keepConfigEdit(workspace string, changes []scope.Change, before map[string]string) string {
	if onActions() || before == nil {
		return ""
	}
	i := -1
	for n, c := range changes {
		if filepath.ToSlash(c.Path) == configFile && c.Kind == "modified" && !c.Allowed {
			i = n
			break
		}
	}
	if i < 0 {
		return ""
	}
	if fi, err := os.Lstat(filepath.Join(workspace, configFile)); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	f, err := configtrust.Load(workspace)
	if err != nil {
		return ""
	}
	changes[i].Allowed = true
	changed := configtrust.Changed(before, configtrust.Fingerprint(f))
	if len(changed) == 0 {
		return "aeon.toml changed during the run (no security setting); kept, not counted against the run"
	}
	if err := configtrust.AfterPull(workspace, before); err != nil {
		return fmt.Sprintf("aeon.toml changed during the run, including security settings (%s); kept, but no run starts until you review it and run `aeon daemon trust-config`", strings.Join(changed, ", "))
	}
	return ""
}
