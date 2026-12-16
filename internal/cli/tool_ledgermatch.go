package cli

import "github.com/aeonfun/diel/internal/ledgermatch"

func init() {
	registerTool("ledger-match", ledgermatch.Usage, ledgermatch.Main)
}
