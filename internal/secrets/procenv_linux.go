//go:build linux

package secrets

import "golang.org/x/sys/unix"

// HideEngineProcess makes the engine process non-dumpable (PR_SET_DUMPABLE 0).
// The engine holds every credential its job or daemon.env carries, and on
// Linux any process of the same user can read another's start-up environment
// (/proc/<pid>/environ) and, without Yama, its memory (/proc/<pid>/mem). A
// skill's shell is the engine's grandchild, so `cat /proc/$PPID/environ` from
// omp's tree would hand it every key the env filter keeps from the child. A
// non-dumpable process's /proc files need CAP_SYS_PTRACE instead, which a
// non-root skill does not have. Children are not affected: execve makes omp
// and every other child dumpable again with its own, filtered env. Root (a
// GitHub-hosted runner's passwordless sudo) still reads it.
func HideEngineProcess() error {
	return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
}
