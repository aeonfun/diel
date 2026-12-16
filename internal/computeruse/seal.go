package computeruse

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A computer-use run's interceptor and the runner share a per-run key the
// model never sees. The runner writes it to a key file per interceptor; the
// interceptor reads and removes that file when omp starts it, before the model
// has run. The broker signs each allow with it, so an answer file a run writes
// into the confirm hand-off dir is not an approval, and the interceptor signs
// each spooled action-log line in a chain the runner checks before the lines
// reach the committed log.

// NewKey returns a fresh per-run key.
func NewKey() ([]byte, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, nil
}

// WriteKeyFile stores key for one interceptor in dir (0600) and returns its path.
func WriteKeyFile(dir, server string, key []byte) (string, error) {
	p := filepath.Join(dir, "key-"+hex.EncodeToString([]byte(server)))
	if err := os.WriteFile(p, []byte(hex.EncodeToString(key)), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// ReadKeyFile loads a key written by WriteKeyFile and removes the file, so
// nothing that runs after the interceptor starts can read it.
func ReadKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	k, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(k) < 16 {
		return nil, errors.New("computer-use key file is not a key")
	}
	return k, nil
}

func mac(key []byte, parts ...string) string {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// answerMAC signs a confirm verdict for request id.
func answerMAC(key []byte, id, verdict string) string {
	return mac(key, "confirm", id, verdict)
}

// validAllow reports whether answer is "allow <mac>" signed for id with key.
func validAllow(key []byte, id, answer string) bool {
	f := strings.Fields(answer)
	if len(key) == 0 || len(f) != 2 || f[0] != "allow" {
		return false
	}
	return hmac.Equal([]byte(f[1]), []byte(answerMAC(key, id, "allow")))
}

// spool appends action-log lines to the interceptor's spool file. With a key
// each line ends in " chain=<server> seq=<n> mac=<hex>", the mac taken over the
// chain's previous mac, the chain, the seq and the line, so the runner can tell
// a line the interceptor wrote from one edited, inserted or reordered by
// anything else that can write the file.
type spool struct {
	mu    sync.Mutex
	path  string
	chain string
	key   []byte
	seq   int
	prev  string
}

func (s *spool) append(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.key) > 0 {
		body := strings.TrimSuffix(line, "\n")
		chain := logSafe(s.chain)
		if chain == "" {
			chain = "-"
		}
		m := mac(s.key, s.prev, chain, strconv.Itoa(s.seq), body)
		line = fmt.Sprintf("%s chain=%s seq=%d mac=%s\n", body, chain, s.seq, m)
		s.prev = m
		s.seq++
	}
	if f, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

// VerifySpool checks a spool written with key and returns the lines for the
// committed log: a verified line without its seal, and any other line with
// " integrity=failed" appended, followed by one deny line for the run naming
// how many failed. After a missing or edited line every later line of that
// chain fails too, which is the evidence that something was removed. A
// truncated tail cannot be told from a run that logged less.
func VerifySpool(raw, key []byte, runID string, now time.Time) (string, int) {
	type state struct {
		seq  int
		prev string
	}
	chains := map[string]*state{}
	var out strings.Builder
	bad := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		body, chain, seq, m, ok := splitSeal(line)
		if ok {
			st := chains[chain]
			if st == nil {
				st = &state{}
				chains[chain] = st
			}
			if seq == st.seq && hmac.Equal([]byte(m), []byte(mac(key, st.prev, chain, strconv.Itoa(seq), body))) {
				st.seq++
				st.prev = m
				out.WriteString(body + "\n")
				continue
			}
		}
		bad++
		out.WriteString(line + " integrity=failed\n")
	}
	if bad > 0 {
		out.WriteString(ActionLine(runID, "action-log", "", Decision{Verdict: "deny",
			Reason: fmt.Sprintf("%d spooled action-log lines failed the integrity check (edited, inserted, reordered or after a removed line)", bad)}, now))
	}
	return out.String(), bad
}

// splitSeal parses the seal off the end of a spooled line.
func splitSeal(line string) (body, chain string, seq int, m string, ok bool) {
	i := strings.LastIndex(line, " mac=")
	if i < 0 {
		return "", "", 0, "", false
	}
	rest, m := line[:i], line[i+len(" mac="):]
	j := strings.LastIndex(rest, " seq=")
	if j < 0 {
		return "", "", 0, "", false
	}
	n, err := strconv.Atoi(rest[j+len(" seq="):])
	if err != nil {
		return "", "", 0, "", false
	}
	rest = rest[:j]
	k := strings.LastIndex(rest, " chain=")
	if k < 0 {
		return "", "", 0, "", false
	}
	return rest[:k], rest[k+len(" chain="):], n, m, true
}

// stopLatch keeps the emergency stop engaged for the rest of an interceptor's
// life once it has seen it: clearing the marker mid-run does not let the run
// act again.
type stopLatch struct {
	mu sync.Mutex
	on bool
}

func (l *stopLatch) engaged(workspace string) bool {
	if l == nil {
		return Stopped(workspace)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.on && Stopped(workspace) {
		l.on = true
	}
	return l.on
}
