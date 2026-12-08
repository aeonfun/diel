package outbound

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/computeruse"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/sandbox"
)

// KeyEnv is the key every decision and send claim is signed with. A record's
// state never authorizes a send: a skill run can push any record to origin,
// but it never holds this key. On Actions only the workflow's dispatch job
// maps it; locally it lives in daemon.env, which the macOS sandbox keeps
// every skill run from reading (Ready refuses a local owner without it). `aeon outbound approve` signs with it on the operator's machine.
const KeyEnv = "AEON_OUTBOUND_KEY"

// minKeyLen is the shortest key accepted: 32 characters, the length of
// `openssl rand -hex 16`; `openssl rand -hex 32` is the suggested one.
const minKeyLen = 32

// Signer signs and checks decisions, send claims and card tokens.
type Signer struct {
	key []byte
}

// NewSigner reads the signing key from the environment.
func NewSigner(getenv func(string) string) (*Signer, error) {
	k := strings.TrimSpace(getenv(KeyEnv))
	switch {
	case k == "":
		return nil, fmt.Errorf("%s is not set here, so no decision can be signed or checked; generate one (`openssl rand -hex 32`), keep it in pass, then `aeon secrets set %s --from pass` and `aeon secrets push %s`", KeyEnv, KeyEnv, KeyEnv)
	case len(k) < minKeyLen:
		return nil, fmt.Errorf("%s is shorter than %d characters; use `openssl rand -hex 32`", KeyEnv, minKeyLen)
	}
	return &Signer{key: []byte(k)}, nil
}

// mac is the hex HMAC-SHA256 of kind and parts, each length-prefixed so no
// two part lists encode alike.
func (s *Signer) mac(kind string, parts ...string) string {
	m := hmac.New(sha256.New, s.key)
	var n [8]byte
	for _, p := range append([]string{"aeon-outbound/" + kind}, parts...) {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		m.Write(n[:])
		m.Write([]byte(p))
	}
	return hex.EncodeToString(m.Sum(nil))
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// CardToken is what one button of one card carries: keyed, bound to the
// draft version, to the card (its random nonce, new for every card) and to
// the verdict. A message posted with the bot token alone (which the run job
// may hold) cannot carry a working button, a Decline tap never reveals the
// Send token, and a tap on an earlier card matches nothing. It is never
// stored.
func (s *Signer) CardToken(id, hash, nonce, verdict string) string {
	return s.mac("card", id, hash, nonce, verdict)[:24]
}

// cardTag marks, in the decision a tap records, the card it was made on. An
// approve tap is applied once per card: a card whose tag git history shows
// with an approval is never approved again, whatever a run did to the record.
func (s *Signer) cardTag(id, nonce string) string {
	return "card-" + s.mac("card-used", id, nonce)[:32]
}

// sign stamps d with its MAC over the record id, the draft version, the
// verdict, who decided, how, when and on which card.
func (s *Signer) sign(id string, d *Decision) {
	d.MAC = s.decisionMAC(id, d)
}

func (s *Signer) decisionMAC(id string, d *Decision) string {
	return s.mac("decision", id, d.Hash, d.Decision, d.Operator, d.Via, stamp(d.At), d.Card)
}

func (s *Signer) decisionOK(id string, d *Decision) bool {
	return d != nil && d.MAC != "" && hmac.Equal([]byte(d.MAC), []byte(s.decisionMAC(id, d)))
}

// tag is the mark a send claim leaves for one approval. The claim commit
// carries it, so git history shows an approval already used even after a
// run put the record back to approved.
func (s *Signer) tag(id, decisionMAC string) string {
	return "used-" + s.mac("used", id, decisionMAC)[:32]
}

func (s *Signer) claimMAC(id string, c Claim) string {
	return s.mac("claim", id, c.Hash, c.Decision, c.Tag, c.Grant, stamp(c.At))
}

func (s *Signer) claimOK(id string, c Claim) bool {
	return c.MAC != "" && hmac.Equal([]byte(c.MAC), []byte(s.claimMAC(id, c)))
}

// Approval reports why rec's decision does not authorize sending dr as it is
// now, "" when it does: a signed approve of exactly dr's bytes that no send
// claimed yet. The state field is never consulted.
func (s *Signer) Approval(rec *Record, dr *Draft) string {
	d := rec.Decision
	switch {
	case d == nil:
		return "the record carries no decision"
	case d.Decision != "approve":
		return "its decision is " + d.Decision + ", not approve"
	case d.Hash != dr.Hash || rec.Hash != dr.Hash:
		return "its decision is for another version of the draft"
	case !s.decisionOK(rec.ID, d):
		return "its decision's signature does not verify (not made with " + KeyEnv + ")"
	}
	for _, c := range rec.Claims {
		if c.Decision == d.MAC {
			return "this approval was already used for a send"
		}
	}
	return ""
}

// sentToday counts the signed send claims made under grant on now's UTC day,
// across every record. A claim whose signature does not verify is not
// counted, and a run cannot add one that does; preflight also counts the
// claim commits in git history, which a run cannot take back.
func (s *Signer) sentToday(recs []*Record, grant string, now time.Time) int {
	day := now.UTC().Format("2006-01-02")
	n := 0
	for _, r := range recs {
		for _, c := range r.Claims {
			if c.Grant == grant && c.At.UTC().Format("2006-01-02") == day && (s == nil || s.claimOK(r.ID, c)) {
				n++
			}
		}
	}
	return n
}

// LocalSandboxGap says why a skill run on this machine could read daemon.env
// (and the signing key in it), "" when the macOS sandbox covers every one:
// [sandbox] mode = "macos" on macOS (or unset, where the outbound-off default
// turns it on, config.SandboxDefaultApplies), no skill set to another mode,
// and no local computer-use browser (which cannot run sandboxed).
func LocalSandboxGap(cfg *config.File, goos string) string {
	mode := strings.TrimSpace(cfg.Sandbox.Mode)
	switch {
	case goos != "darwin":
		return "the sandbox is macOS only and this is " + goos
	case mode == "" && !cfg.SandboxDefaultApplies("local", goos):
		return "[sandbox] mode is not \"macos\""
	case mode != "" && mode != sandbox.ModeMacOS:
		return "[sandbox] mode is not \"macos\""
	case cfg.ComputerUse.Enabled && computeruse.Local(cfg.ComputerUse, "local"):
		return "the local computer-use browser runs unsandboxed"
	}
	for name, sc := range cfg.Skills {
		if m := strings.TrimSpace(sc.Sandbox); m != "" && m != sandbox.ModeMacOS {
			return "skill " + name + " sets sandbox = \"" + m + "\""
		}
	}
	return ""
}
