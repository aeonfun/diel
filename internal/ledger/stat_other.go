//go:build !darwin && !linux

package ledger

import (
	"os"
	"time"
)

// changeTime has no change time to read here, so no cached record is trusted
// and every listing decodes every file.
func changeTime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
