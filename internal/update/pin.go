package update

import (
	"bytes"
	"fmt"
	"os"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/secrets"
	"github.com/aeonfun/aeon-next/internal/setup"
)

// PinMismatch says why the engine source or outbound mode in aeon.toml is not
// trusted: the workflow pins one engine (or mode) and aeon.toml names another.
// A skill run can push aeon.toml but not the workflow, and an update builds
// and runs the engine aeon.toml names and writes the mode into the workflow,
// so nothing is looked up, fetched or built until the operator settles it.
// "" when they agree, or when there is no pinned workflow (or no pin written
// yet) to compare with.
func PinMismatch(ws string, cfg *config.File) string {
	if cfg == nil {
		return ""
	}
	if pin, _, pinned := setup.WorkflowEnginePin(ws); pinned && pin != "" {
		if want := setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef); pin != want {
			return "update refused: " + setup.PinAdvice(pin, want)
		}
	}
	raw, err := os.ReadFile(secrets.WorkflowPath(ws))
	if err != nil || !bytes.Contains(raw, []byte(secrets.ModeBegin)) {
		return ""
	}
	if mode := secrets.ParseWorkflow(raw).Mode; mode != "" && mode != cfg.Outbound() {
		return fmt.Sprintf("update refused: the workflow pins outbound %q but [security] in aeon.toml says %q. A skill run can push aeon.toml, so this may be its edit, and an update would write it into the workflow. If you made the change, run `aeon secrets workflow` and push the workflow; if you did not, put [security] outbound back to %q", mode, cfg.Outbound(), mode)
	}
	return ""
}
