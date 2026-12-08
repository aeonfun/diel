//go:build darwin || linux

package ledger

import (
	"os"
	"syscall"
	"time"
)

// changeTime is info's kernel change time. Only the kernel sets it, so a
// rewrite in place that restores the size and the modification time still
// moves it.
func changeTime(info os.FileInfo) (time.Time, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	ts := changeTimespec(st)
	return time.Unix(ts.Sec, ts.Nsec), true
}
