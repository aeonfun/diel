package cli

import "github.com/aeonfun/aeon-next/internal/ledgermatch"

func init() {
	registerTool("ledger-match", ledgermatch.Usage, ledgermatch.Main)
}
