//go:build darwin || linux

package scope

import (
	"fmt"
	"io/fs"
	"syscall"
	"time"
)

// statID identifies a regular file by its device, inode, size, modification
// time and change time, in place of hashing it. Any write to the file, a
// replacement (a new inode), a chmod or a touch moves the change time to the
// present, and only the kernel sets it: a process can put the modification
// time back with utimes, never the change time. So between a pin and its
// restore in the same engine run, the same identity means the same bytes.
// ok is false when the platform's stat fields are not available.
func statID(info fs.FileInfo) (string, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	mtime, ctime := statTimes(st)
	return fmt.Sprintf("%s%d:%d:%d:%d.%d:%d.%d", statPrefix, st.Dev, st.Ino, st.Size, mtime.Sec, mtime.Nsec, ctime.Sec, ctime.Nsec), true
}

// statPrefix marks a pin entry recorded by statID rather than by hash.
const statPrefix = "stat:"

// sharedInode reports whether info is a file with more than one hard link,
// whose bytes and mode a write or chmod by this name would change for every
// other name of it too.
func sharedInode(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

// changeTime is the kernel-set change time of info, for telling a stat that
// may predate a write inside the filesystem's timestamp granularity.
func changeTime(info fs.FileInfo) (time.Time, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	_, ctime := statTimes(st)
	return time.Unix(ctime.Sec, ctime.Nsec), true
}
