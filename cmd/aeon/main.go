package main

import (
	"os"

	"github.com/aeonfun/aeon-next/internal/cli"
	"github.com/aeonfun/aeon-next/internal/secrets"
)

func main() {
	// First, before any credential is loaded: a skill's shell must not read
	// the engine's environment or memory through /proc.
	_ = secrets.HideEngineProcess()
	os.Exit(cli.Main(os.Args[1:]))
}
