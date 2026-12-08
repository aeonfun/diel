// Package ledgermatch checks candidate findings against the findings ledger.
package ledgermatch

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/repotarget"
)

const Usage = "--ledger <file> --repo <target> --clone <dir> < candidates.json"

const (
	StatusNew             = "new"
	StatusKnownConfirmed  = "known-confirmed"
	StatusKnownOpen       = "known-open"
	StatusKnownRejected   = "known-rejected"
	StatusRejectedChanged = "rejected-file-changed"
)

type row struct {
	Fingerprint string `json:"fingerprint"`
	Repo        string `json:"repo"`
	Verdict     string `json:"verdict"`
	FileBlob    string `json:"file_blob"`
}

type Candidate struct {
	Fingerprint string `json:"fingerprint"`
	File        string `json:"file,omitempty"`
}

type Hit struct {
	Index       int    `json:"index"`
	Fingerprint string `json:"fingerprint"`
	Status      string `json:"status"`
	Verdict     string `json:"verdict,omitempty"`
	FileBlob    string `json:"file_blob,omitempty"`
	Reason      string `json:"reason"`
}

var rejectedVerdicts = map[string]bool{"rejected": true, "refuted": true, "not_a_vulnerability": true}

func rank(verdict string) int {
	switch {
	case verdict == "confirmed":
		return 3
	case verdict == "needs_validation" || verdict == "plausible":
		return 2
	case rejectedVerdicts[verdict]:
		return 1
	}
	return 0
}

// normFingerprint folds case and surrounding space the way postrun does, so a
// candidate and its ledger row written with different case still match.
func normFingerprint(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// repoKey is the case-insensitive identity postrun uses for a ledger repo. A
// repo that does not canonicalize keeps its raw lowercased text instead of
// being dropped.
func repoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if t, err := repotarget.Canonicalize(raw); err == nil {
		return strings.ToLower(t.Key)
	}
	return strings.ToLower(raw)
}

func Match(rows []row, cands []Candidate, clone string) ([]Hit, error) {
	byFingerprint := make(map[string]row, len(rows))
	for _, r := range rows {
		key := normFingerprint(r.Fingerprint)
		if cur, dup := byFingerprint[key]; !dup || rank(r.Verdict) >= rank(cur.Verdict) {
			byFingerprint[key] = r
		}
	}
	out := make([]Hit, 0, len(cands))
	for i, c := range cands {
		if strings.TrimSpace(c.Fingerprint) == "" {
			return nil, fmt.Errorf("candidate %d has no fingerprint", i)
		}
		if _, err := cleanRel(c.File); c.File != "" && err != nil {
			return nil, fmt.Errorf("candidate %d: %w", i, err)
		}
		h := Hit{Index: i, Fingerprint: c.Fingerprint}
		r, ok := byFingerprint[normFingerprint(c.Fingerprint)]
		if !ok {
			h.Status, h.Reason = StatusNew, "no ledger row has this fingerprint"
			out = append(out, h)
			continue
		}
		h.Verdict = r.Verdict
		switch {
		case r.Verdict == "confirmed":
			h.Status, h.Reason = StatusKnownConfirmed, "a confirmed row has this fingerprint: a duplicate of a known finding"
		case r.Verdict == "needs_validation" || r.Verdict == "plausible":
			h.Status, h.Reason = StatusKnownOpen, "an open lead has this fingerprint: settle it, do not re-argue it from scratch"
		case rejectedVerdicts[r.Verdict]:
			if err := rejectedStatus(&h, r, c, clone); err != nil {
				return nil, err
			}
		default:
			h.Status, h.Reason = StatusNew, "row verdict "+strconv.Quote(r.Verdict)+" is not a known verdict: treated as new"
		}
		out = append(out, h)
	}
	return out, nil
}

var errNotRegular = errors.New("not a regular file inside the clone")

func rejectedStatus(h *Hit, r row, c Candidate, clone string) error {
	if c.File == "" {
		h.Status, h.Reason = StatusRejectedChanged, "a rejected row has this fingerprint, but the candidate names no file to compare"
		return nil
	}
	blob, err := gitBlob(clone, c.File)
	if errors.Is(err, errNotRegular) {
		h.Status, h.Reason = StatusRejectedChanged, "a rejected row has this fingerprint, but the candidate file is a directory, symlink or special file: re-triage"
		return nil
	}
	if err != nil {
		return err
	}
	h.FileBlob = blob
	if blob == "" {
		h.Status, h.Reason = StatusRejectedChanged, "a rejected row has this fingerprint, but the file is not in the clone"
		return nil
	}
	if blob == r.FileBlob {
		h.Status, h.Reason = StatusKnownRejected, "a rejected row has this fingerprint and the file is unchanged since the rejection"
		return nil
	}
	h.Status, h.Reason = StatusRejectedChanged, "a rejected row has this fingerprint, but the file changed since the rejection: re-triage"
	return nil
}

func cleanRel(rel string) (string, error) {
	clean := path.Clean(rel)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("candidate file %q must be a clone-relative path", rel)
	}
	return clean, nil
}

// gitBlob returns the blob id git hash-object gives the raw bytes of a regular
// file in the clone. It does not apply .gitattributes clean filters (eol or
// LFS), so in a repo that uses them the id differs from git's, a rejection reads
// as rejected-file-changed, and the candidate is re-triaged: wasted work, never
// a dropped finding. SHA-256 object repos are not supported.
func gitBlob(clone, rel string) (string, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return "", err
	}
	full := filepath.Join(clone, filepath.FromSlash(clean))
	info, err := os.Lstat(full)
	if err != nil {
		return "", nil
	}
	if !info.Mode().IsRegular() || !insideClone(clone, full) {
		return "", errNotRegular
	}
	body, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	sum := sha1.New()
	fmt.Fprintf(sum, "blob %d\x00", len(body))
	sum.Write(body)
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// insideClone reports whether full, with every symlink in its parent
// directories resolved, is still under the clone.
func insideClone(clone, full string) bool {
	root, err := filepath.EvalSymlinks(clone)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, resolved)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func Main(args []string, stdout, stderr io.Writer) int {
	return run(args, os.Stdin, stdout, stderr)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var ledgerPath, repoRaw, clone string
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			fmt.Fprintf(stderr, "usage: aeon tool ledger-match %s\n", Usage)
			return 2
		}
		switch args[i] {
		case "--ledger":
			ledgerPath = args[i+1]
		case "--repo":
			repoRaw = args[i+1]
		case "--clone":
			clone = args[i+1]
		default:
			fmt.Fprintf(stderr, "unknown argument %q\nusage: aeon tool ledger-match %s\n", args[i], Usage)
			return 2
		}
		i++
	}
	if ledgerPath == "" || repoRaw == "" || clone == "" {
		fmt.Fprintf(stderr, "usage: aeon tool ledger-match %s\n", Usage)
		return 2
	}
	if info, err := os.Stat(clone); err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "invalid --clone %q: not a directory\n", clone)
		return 2
	}
	target, err := repotarget.Canonicalize(repoRaw)
	if err != nil {
		fmt.Fprintf(stderr, "invalid --repo: %v\n", err)
		return 2
	}
	rows, notes, err := readRows(ledgerPath, target.Key)
	if err != nil {
		fmt.Fprintf(stderr, "ledger: %v\n", err)
		return 2
	}
	for _, n := range notes {
		fmt.Fprintln(stderr, n)
	}
	var cands []Candidate
	if err := json.NewDecoder(stdin).Decode(&cands); err != nil {
		fmt.Fprintf(stderr, "candidates on stdin must be a JSON array: %v\n", err)
		return 2
	}
	hits, err := Match(rows, cands, clone)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 2
	}
	enc := json.NewEncoder(stdout)
	for _, h := range hits {
		if err := enc.Encode(h); err != nil {
			return 2
		}
	}
	return 0
}

// A ledger that is not a JSON array is an error, so it never reads as "no prior
// findings". Inside the array, a row that does not decode is skipped and counted
// like postrun does, because state files outlive the schema; an empty or missing
// file is an empty ledger. notes carry what the caller should tell the operator.
func readRows(ledgerPath, key string) (rows []row, notes []string, err error) {
	data, err := os.ReadFile(ledgerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, []string{fmt.Sprintf("ledger %s not found: every candidate is new", ledgerPath)}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, []string{fmt.Sprintf("ledger %s is empty: every candidate is new", ledgerPath)}, nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, fmt.Errorf("%s is not a JSON array of rows: %w", ledgerPath, err)
	}
	want := repoKey(key)
	skipped := 0
	for _, item := range raw {
		var r row
		if err := json.Unmarshal(item, &r); err != nil || strings.TrimSpace(r.Fingerprint) == "" {
			skipped++
			continue
		}
		if repoKey(r.Repo) == want {
			rows = append(rows, r)
		}
	}
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("ledger %s: skipped %d unreadable or fingerprintless row(s)", ledgerPath, skipped))
	}
	return rows, notes, nil
}
