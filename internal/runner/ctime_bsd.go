//go:build darwin || freebsd || netbsd || openbsd

package runner

import (
	"os"
	"syscall"
	"time"
)

// changeTime is path's inode change time (ctime), which a process cannot set
// back the way it can an mtime. A symlink is not followed.
func changeTime(path string) (time.Time, bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(st.Ctimespec.Sec), int64(st.Ctimespec.Nsec)), true
}
