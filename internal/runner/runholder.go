package runner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/aeonfun/aeon-next/internal/daemon"
)

// The run lock's info file sits in the workspace, where a run can write, so
// the pid in it names whatever process the run likes: another workspace's run
// or the TUI, both started from this engine's binary, pass verifyRunHolder
// (#537). The watchdog therefore takes the pid it may kill only from the
// holder record: a copy of who took the lock, written by the engine at acquire
// to daemon.RunHolderPath, outside the workspace and denied to a sandboxed run
// (read and write). info keeps its pid for display and the dead-holder check.

// holderRecord is the engine's record of one acquisition of a run lock.
type holderRecord struct {
	token   string // the lock's owner token (run.lock/owner)
	dev     uint64 // the run.lock directory's identity
	ino     uint64
	pid     int
	host    string
	started string // the holder's start time as processStartToken reads it
}

// holderRecordPath is where a workspace's holder record lives; a variable so a
// test can point it at a place it cannot write.
var holderRecordPath = daemon.RunHolderPath

// dirIdentity is the device and inode of a directory, what the holder record
// ties itself to. An acquire keeps its run.lock open until the release, so
// that inode cannot be handed to a later run.lock while the holder lives.
func dirIdentity(fi os.FileInfo) (dev, ino uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true
}

// writeHolderRecord records that this acquisition (token, the run.lock
// directory open at held) is held by r's process. It replaces any record left
// for the workspace: the lock it named is gone, or this acquire could not have
// made run.lock. The file is written to a temp file and renamed, 0600 in a 0700
// directory.
func writeHolderRecord(workspace string, held *os.File, r holderRecord) error {
	path, err := holderRecordPath(workspace)
	if err != nil {
		return err
	}
	fi, err := held.Stat()
	if err != nil {
		return err
	}
	var ok bool
	if r.dev, r.ino, ok = dirIdentity(fi); !ok {
		return fmt.Errorf("run lock %s: no directory identity", held.Name())
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".holder-*")
	if err != nil {
		return err
	}
	body := fmt.Sprintf("token=%s\ndev=%d\nino=%d\npid=%d\nhost=%s\nstarted=%s\n", r.token, r.dev, r.ino, r.pid, r.host, r.started)
	_, err = f.WriteString(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// readHolderRecord reads the workspace's holder record. ok is false when there
// is none, or it is unreadable or incomplete.
func readHolderRecord(workspace string) (holderRecord, bool) {
	path, err := holderRecordPath(workspace)
	if err != nil {
		return holderRecord{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return holderRecord{}, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return holderRecord{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, lockInfoMax))
	if err != nil {
		return holderRecord{}, false
	}
	var r holderRecord
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "token":
			r.token = v
		case "dev":
			r.dev, _ = strconv.ParseUint(v, 10, 64)
		case "ino":
			r.ino, _ = strconv.ParseUint(v, 10, 64)
		case "pid":
			r.pid, _ = strconv.Atoi(v)
		case "host":
			r.host = v
		case "started":
			if validStartToken(v) {
				r.started = v
			}
		}
	}
	if r.token == "" || r.ino == 0 || r.pid <= 0 {
		return holderRecord{}, false
	}
	return r, true
}

// trustedHolder is the holder record for the lock the watchdog judged: the
// record must name the same owner token and the same run.lock directory. A
// record left from an older lock (another token, another directory) is not
// this lock's, so ok is false and nothing may be killed on it.
func trustedHolder(workspace, token string, judgedDir os.FileInfo) (holderRecord, bool) {
	if token == "" {
		return holderRecord{}, false
	}
	r, ok := readHolderRecord(workspace)
	if !ok || r.token != token {
		return holderRecord{}, false
	}
	dev, ino, ok := dirIdentity(judgedDir)
	if !ok || r.dev != dev || r.ino != ino {
		return holderRecord{}, false
	}
	return r, true
}

// removeHolderRecord removes the workspace's holder record while it is still
// the one for token. Callers hold the reclaim guard, so a reclaim cannot write
// a newer record in between. A fresh acquire into a run.lock a run deleted can
// (it takes no guard); losing its record only means the watchdog never kills
// that holder, the safe side.
func removeHolderRecord(workspace, token string) {
	if token == "" {
		return
	}
	r, ok := readHolderRecord(workspace)
	if !ok || r.token != token {
		return
	}
	if path, err := holderRecordPath(workspace); err == nil {
		_ = os.Remove(path)
	}
}
