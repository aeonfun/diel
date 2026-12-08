package cli

import "github.com/aeonfun/aeon-next/internal/deepsecbound"

// aeon tool deepsec-bounded: a scanner skill runs deepsec init/export through
// it so a login or setup stall cannot eat the whole run (#342).
func init() {
	registerTool("deepsec-bounded", deepsecbound.Usage, deepsecbound.Main)
}
