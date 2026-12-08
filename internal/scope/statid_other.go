//go:build !darwin && !linux

package scope

import (
	"io/fs"
	"time"
)

// statID has no change time to rely on here, so every file is hashed.
func statID(fs.FileInfo) (string, bool) { return "", false }

// sharedInode has no link count to read here, so no file counts as shared.
func sharedInode(fs.FileInfo) bool { return false }

// changeTime has no change time to read here.
func changeTime(fs.FileInfo) (time.Time, bool) { return time.Time{}, false }
