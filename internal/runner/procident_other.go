//go:build !darwin && !linux

package runner

import (
	"errors"
	"runtime"
)

var errNoProcIdent = errors.New("process identity cannot be read on " + runtime.GOOS)

// processStartToken and processExecutable are only implemented where releases
// are built (darwin, linux); elsewhere the watchdog cannot verify a holder and
// so never kills one.
func processStartToken(int) (string, error) { return "", errNoProcIdent }

func processExecutable(int) (string, error) { return "", errNoProcIdent }

// processIsZombie cannot be told apart elsewhere; a process that answers
// signal 0 stays alive.
func processIsZombie(int) bool { return false }
