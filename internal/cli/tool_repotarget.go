package cli

import "github.com/aeonfun/diel/internal/repotarget"

// diel tool repo-target: repo-radar and scanner skills canonicalize every
// exact target through it before fetching or cloning anything (#334).
func init() {
	registerTool("repo-target", repotarget.Usage, repotarget.Main)
}
