package outbound

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/scope"
)

// Dir holds one committed record per carded draft, so every executor of an
// instance sees the same cards and decisions. The run guard pins it around
// every omp call, but a run that pushes to origin could still write one, so
// nothing in a record is trusted for a send unless it is signed (Signer).
const Dir = "memory/outbound"

// Record states.
//
//	pending -> approved -> sending -> sent | failed
//	pending -> declined
//	pending | approved -> pending (the draft changed: a new card, never the old version)
//	pending | approved -> withdrawn (the draft left the queue)
//
// sending is written before the send starts and is never retried on its own:
// a crash there may have landed the send, so only the operator re-approves it.
const (
	StatePending   = "pending"
	StateApproved  = "approved"
	StateSending   = "sending"
	StateSent      = "sent"
	StateFailed    = "failed"
	StateDeclined  = "declined"
	StateWithdrawn = "withdrawn"
	// StateUnrouted is a draft awaiting a send with no channel: field. The
	// operator was told; it is never carded or sent until it names one.
	StateUnrouted = "unrouted"
	// StateBlocked is a pvr or email draft awaiting a send that cannot be
	// sent as written (Draft.Problem). Noticed once per version, like
	// unrouted; its next version is carded.
	StateBlocked = "blocked"
)

// Record is the dispatcher's state for one draft.
type Record struct {
	ID       string `json:"id"`
	Draft    string `json:"draft"`
	Hash     string `json:"hash"` // the draft version this record covers
	Channel  string `json:"channel"`
	Repo     string `json:"repo"`
	To       string `json:"to,omitempty"`
	Severity string `json:"severity,omitempty"`
	Title    string `json:"title,omitempty"`
	State    string `json:"state"`
	// CardedAt is when the card for this version was delivered; zero means
	// not yet, so the owner's next tick sends it. CardNonce is that card's
	// random nonce, which its button tokens are bound to.
	CardedAt  time.Time `json:"carded_at,omitzero"`
	CardNonce string    `json:"card_nonce,omitempty"`
	// Decision is the operator's explicit go/no-go on Hash, signed. No send
	// ever happens without a signed approve of the draft's current bytes.
	Decision *Decision `json:"decision,omitempty"`
	// Claims are the signed send claims made for this draft, one per send
	// attempt: the daily cap counts them, and an approval a claim names is
	// used up.
	Claims   []Claim `json:"claims,omitempty"`
	Attempts int     `json:"attempts,omitempty"`
	Held     string  `json:"held,omitempty"` // why an approved record is not sent yet
	Ref      string  `json:"ref,omitempty"`  // GHSA or provider message id
	// Previous is what happened to an earlier version of a re-staged draft
	// (sent, failed or declined), shown on its card.
	Previous string `json:"previous,omitempty"`
	// PreviousState is the sticky state (sent, failed, declined) Previous
	// describes.
	PreviousState string    `json:"previous_state,omitempty"`
	Result        string    `json:"result,omitempty"`
	SentAt        time.Time `json:"sent_at,omitzero"`
	Updated       time.Time `json:"updated_at"`
}

// Decision is one recorded operator decision. MAC signs every other field
// with the record id (Signer.sign); without a valid one it is no decision.
type Decision struct {
	Decision string    `json:"decision"` // approve | reject
	Operator string    `json:"operator"`
	Via      string    `json:"via"` // telegram | cli
	Hash     string    `json:"hash"`
	At       time.Time `json:"at"`
	// Card is the tag of the card a tap was made on (Signer.cardTag); empty
	// for a terminal decision.
	Card string `json:"card,omitempty"`
	MAC  string `json:"mac,omitempty"`
}

// Claim is one send claimed on origin: the approval it uses (Decision, that
// decision's MAC), the draft version, the grant it counts against and when.
// Tag marks the approval as used in git history.
type Claim struct {
	Hash     string    `json:"hash"`
	Decision string    `json:"decision"`
	Tag      string    `json:"tag"`
	Grant    string    `json:"grant"`
	At       time.Time `json:"at"`
	MAC      string    `json:"mac"`
}

func recordRel(id string) string { return Dir + "/" + id + ".json" }

// Load reads the record for id; (nil, nil) when there is none.
func Load(workspace, id string) (*Record, error) {
	if !idRe.MatchString(id) {
		return nil, fmt.Errorf("not a draft id: %q", id)
	}
	raw, _, err := scope.ReadFileNoFollow(workspace, recordRel(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", recordRel(id), err)
	}
	return &r, nil
}

// Save writes r, stamping Updated.
func Save(workspace string, r *Record, now time.Time) error {
	if !idRe.MatchString(r.ID) {
		return fmt.Errorf("not a draft id: %q", r.ID)
	}
	r.Updated = now.UTC()
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	_, err = scope.WriteFileNoFollow(workspace, recordRel(r.ID), append(raw, '\n'))
	return err
}

// List reads every record, sorted by id. An unreadable one is skipped.
func List(workspace string) ([]*Record, error) {
	entries, err := os.ReadDir(filepath.Join(workspace, filepath.FromSlash(Dir)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if r, err := Load(workspace, id); err == nil && r != nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, nil
}

// Resolve finds a record by exact id or unique id prefix.
func Resolve(workspace, ref string) (*Record, error) {
	if r, err := Load(workspace, ref); err != nil || r != nil {
		return r, err
	}
	recs, err := List(workspace)
	if err != nil {
		return nil, err
	}
	var hit *Record
	for _, r := range recs {
		if strings.HasPrefix(r.ID, ref) {
			if hit != nil {
				return nil, fmt.Errorf("%q matches more than one draft", ref)
			}
			hit = r
		}
	}
	return hit, nil
}
