package secrets

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// VerifyWorkflow is the workflow `diel secrets verify` dispatches. It
// fingerprints the repo secrets it is asked about with a one-time key and
// prints only the fingerprints; GitHub never returns a value, so this is how
// a local value is compared with the stored one.
const VerifyWorkflow = "diel-secrets.yml"

// VerifySlots is how many secrets one verify run checks (the workflow's
// S00..S39 env lines).
const VerifySlots = 40

// ShortSecret is the length under which a fingerprint is cut to 4 hex
// characters: a short value (a chat id, a PIN) could be guessed from a longer
// one by trying every candidate against the public key.
const ShortSecret = 16

// NewNonce is a one-time fingerprint key: 32 hex characters.
func NewNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Fingerprint is HMAC-SHA256(nonce, value) in hex, cut to 16 characters, or 4
// for a value under ShortSecret bytes. The workflow computes the same with
// openssl.
func Fingerprint(nonce, value string) string {
	m := hmac.New(sha256.New, []byte(nonce))
	m.Write([]byte(value))
	fp := hex.EncodeToString(m.Sum(nil))
	if len(value) < ShortSecret {
		return fp[:4]
	}
	return fp[:16]
}

// VerifyNames is the names input for one run: names padded with "" to
// VerifySlots, as JSON.
func VerifyNames(names []string) string {
	padded := make([]string, VerifySlots)
	copy(padded, names)
	b, _ := json.Marshal(padded)
	return string(b)
}

// Remote is what a verify run reported for one secret.
type Remote struct {
	Set         bool
	Fingerprint string
}

var fpLine = regexp.MustCompile(`diel-fp ([A-Z][A-Z0-9_]*) (set|unset) ([0-9a-f]*)\s*$`)

// ParseVerifyLog reads the fingerprint lines out of a verify run's log.
func ParseVerifyLog(log string) map[string]Remote {
	out := map[string]Remote{}
	for _, ln := range strings.Split(log, "\n") {
		m := fpLine.FindStringSubmatch(strings.TrimRight(ln, "\r"))
		if m == nil {
			continue
		}
		out[m[1]] = Remote{Set: m[2] == "set", Fingerprint: m[3]}
	}
	return out
}

// Verdicts of one comparison.
const (
	VerdictMatch       = "match"
	VerdictDifferent   = "DIFFERENT"
	VerdictMissingRepo = "missing on GitHub"
	VerdictMissingHere = "missing here"
	VerdictMissingBoth = "missing in both"
	VerdictNotReported = "not checked"
	VerdictFixed       = "fixed"
	VerdictFixFailed   = "fix failed"
)

// Compare gives the verdict for one secret: local is the value here ("" when
// there is none), r what the run reported, ok whether it reported at all.
func Compare(nonce, local string, r Remote, ok bool) string {
	switch {
	case !ok:
		return VerdictNotReported
	case local == "" && !r.Set:
		return VerdictMissingBoth
	case local == "":
		return VerdictMissingHere
	case !r.Set:
		return VerdictMissingRepo
	case Fingerprint(nonce, local) == r.Fingerprint:
		return VerdictMatch
	}
	return VerdictDifferent
}
