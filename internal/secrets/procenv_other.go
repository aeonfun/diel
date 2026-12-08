//go:build !linux

package secrets

// HideEngineProcess is a no-op off Linux: macOS does not show another
// process's environment to the same user, and the sandbox denies the ps that
// could.
func HideEngineProcess() error { return nil }
