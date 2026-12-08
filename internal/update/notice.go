package update

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// NoticeFile records which update offer the operator was last told about, so
// each new version is announced once and not on every tick. Engine-owned and
// committed, like the provider alert record: an Actions runner starts from a
// fresh checkout every tick.
const NoticeFile = "memory/update.json"

// Notice is NoticeFile.
type Notice struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// LoadNotice reads the last announcement.
func LoadNotice(ws string) Notice {
	raw, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(NoticeFile)))
	if err != nil {
		return Notice{}
	}
	return parseNotice(raw)
}

func parseNotice(raw []byte) Notice {
	var n Notice
	if json.Unmarshal(raw, &n) != nil {
		return Notice{}
	}
	return n
}

// MarkNotice records an announcement.
func MarkNotice(ws, key string, now time.Time) error {
	return writeNotice(ws, Notice{Key: key, At: now.UTC()})
}

func writeNotice(ws string, n Notice) error {
	p := filepath.Join(ws, filepath.FromSlash(NoticeFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(p, append(raw, '\n'), 0o644)
}

// MergeNotice settles a sync conflict on NoticeFile: the later announcement
// wins.
func MergeNotice(ws string, ours, theirs []byte) error {
	a, b := parseNotice(ours), parseNotice(theirs)
	if b.At.After(a.At) {
		a = b
	}
	return writeNotice(ws, a)
}

// CheckEvery is how often a local tick looks for an update.
const CheckEvery = 12 * time.Hour

// AutoCheckOff reports whether the scheduled check is switched off for this
// process: AEON_UPDATE_CHECK=off, or a test binary (which must never call
// GitHub from a tick) unless AEON_UPDATE_IN_TESTS=1.
func AutoCheckOff() bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("AEON_UPDATE_CHECK")), "off") {
		return true
	}
	return testing.Testing() && os.Getenv("AEON_UPDATE_IN_TESTS") != "1"
}
