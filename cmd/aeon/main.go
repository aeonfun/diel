// Command aeon is what is left of the Aeon Next binary, which is now diel:
// an old `aeon update` or an unpinned workflow that still builds ./cmd/aeon
// gets this binary, which says what to do instead. Release builds ship diel
// only (.goreleaser.yaml).
package main

import (
	"fmt"
	"io"
	"os"
)

const moved = "Aeon Next is now Diel. Install diel (install.sh) and run `diel update migrate` in your workspace."

func run(w io.Writer) int {
	fmt.Fprintln(w, moved)
	return 1
}

func main() { os.Exit(run(os.Stderr)) }
