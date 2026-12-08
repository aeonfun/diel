package cli

import "github.com/aeonfun/aeon-next/internal/scannerresult"

func init() {
	registerTool("scanner-result", scannerresult.Usage, scannerresult.Main)
}
