package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/agenthistory"
	"github.com/aeonfun/aeon-next/internal/runner"
)

// cmdHistory previews the digest a local_history_read skill receives, built
// the same way the runner builds it, so the operator can see exactly what
// leaves their transcripts before granting it.
func cmdHistory(args []string) int {
	var tokens []string
	asJSON := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--json":
			asJSON = true
		case "--headless":
			tokens = append(tokens, "headless=true")
		case "--days", "--project":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "%s needs a value\n", a)
				return 2
			}
			i++
			if a == "--days" {
				if n, err := strconv.Atoi(args[i]); err != nil || n <= 0 {
					fmt.Fprintln(os.Stderr, "--days needs a positive integer")
					return 2
				}
			}
			tokens = append(tokens, strings.TrimPrefix(a, "--")+"="+args[i])
		default:
			fmt.Fprintln(os.Stderr, "usage: aeon history [--days N] [--project SUBSTR] [--headless] [--json]")
			return 2
		}
	}
	d := agenthistory.Scan(runner.HistoryOptions(strings.Join(tokens, " "), nil, time.Now().UTC()))
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(d)
		return 0
	}
	fmt.Print(d.Summary())
	return 0
}
