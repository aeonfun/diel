package cli

import (
	"fmt"
	"io"
	"os"
	"sort"
)

// `diel tool <name>` holds small helpers that skills call from the model's
// shell during a run. Deployment instances carry the diel binary but no Go
// source and no guarantee of python3, so a helper a skill needs ships inside
// the engine; the runner puts that engine first on the omp child's PATH
// (omp.ChildEnvWithCleanup), so the skill reaches it as plain `diel tool <name>`.
//
// Each helper registers itself from its own file (tool_<name>.go) with
// registerTool, so adding one never edits a shared list. Helpers run before
// Main's workspace preamble: they must not load daemon.env or derive
// a GitHub token, since whatever they launch inherits their environment.

type toolCmd struct {
	usage string // one line: arguments after the tool name
	run   func(args []string, stdout, stderr io.Writer) int
}

var toolCmds = map[string]toolCmd{}

func registerTool(name, usage string, run func(args []string, stdout, stderr io.Writer) int) {
	if _, dup := toolCmds[name]; dup {
		panic("diel tool registered twice: " + name)
	}
	toolCmds[name] = toolCmd{usage: usage, run: run}
}

func cmdTool(args []string) int {
	return runTool(args, os.Stdout, os.Stderr)
}

func runTool(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		toolUsage(stdout)
		return 0
	}
	t, ok := toolCmds[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown tool %s\n", args[0])
		toolUsage(stderr)
		return 2
	}
	// Help for the helper itself; after "--" a flag belongs to the command a
	// helper wraps.
	for _, a := range args[1:] {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			fmt.Fprintf(stdout, "usage: diel tool %s %s\n", args[0], t.usage)
			return 0
		}
	}
	return t.run(args[1:], stdout, stderr)
}

func toolUsage(w io.Writer) {
	names := make([]string, 0, len(toolCmds))
	for n := range toolCmds {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "usage:")
	for _, n := range names {
		fmt.Fprintf(w, "  diel tool %s %s\n", n, toolCmds[n].usage)
	}
}
