package cli

import "github.com/aeonfun/diel/internal/scannerresult"

func init() {
	registerTool("scanner-result", scannerresult.Usage, scannerresult.Main)
}
