package outbound

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

// VersionError refuses a terminal approval that does not name the carded
// version of the draft as it is on disk now. Rec and Draft are the current
// card, for the caller to show instead.
type VersionError struct {
	Msg   string
	Rec   *Record
	Draft *Draft
}

func (e *VersionError) Error() string { return e.Msg }

// DecideToken applies a Telegram tap, on the schedule owner's dispatch path
// (the only place that holds the signing key). token is one button of one
// card (Signer.CardToken): it names the draft version, the card and the
// verdict, so a tap on an earlier card, or a Decline tap passed off as Send,
// matches nothing. An approve tap applies once per card: when used (the
// record's git history) shows the card already approved, whatever a run did
// to the record since, nothing is decided and a fresh card follows. A
// decline also applies to an approval the dispatcher has not sent yet. It
// records the signed decision; the dispatcher sends on its pass.
func DecideToken(cfg *config.File, s *Signer, used func(id, tag string) (bool, error), token, decision, operator string, now time.Time) (*Record, error) {
	recs, err := List(cfg.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if r.CardedAt.IsZero() || r.CardNonce == "" || !hmac.Equal([]byte(s.CardToken(r.ID, r.Hash, r.CardNonce, decision)), []byte(token)) {
			continue
		}
		tag := s.cardTag(r.ID, r.CardNonce)
		switch {
		case decision == "reject" && (r.State == StatePending || r.State == StateApproved):
		case decision == "approve" && r.State == StatePending:
			u, err := used(r.ID, tag)
			if err != nil {
				return r, fmt.Errorf("could not read the record's history, not applied: %w", err)
			}
			if u {
				r.CardedAt, r.CardNonce = time.Time{}, ""
				_ = Save(cfg.WorkspaceDir, r, now)
				return r, errors.New("this card was already approved once; a fresh card follows")
			}
		default:
			return r, fmt.Errorf("already %s", r.State)
		}
		return decide(cfg, s, r, decision, operator, "telegram", tag, now)
	}
	return nil, errors.New("this card is out of date; use the newest card or `aeon outbound list`")
}

// DecideID applies a decision from the terminal, signed with the key on this
// machine (KeyEnv). Like a tap it only records the decision; the schedule
// owner's dispatcher sends. An approval must name
// the version on the card (version, a prefix of at least 8 hex characters of
// the draft's sha256), and that version must still be the draft on disk, so
// the terminal approves exactly what the operator was shown. retry approves
// again a draft whose earlier version was sent, failed (the send may have
// landed) or declined; the operator checks the target first.
func DecideID(cfg *config.File, s *Signer, ref, decision, operator, version string, retry bool, now time.Time) (*Record, error) {
	if s == nil {
		return nil, errors.New("no signing key here: set " + KeyEnv + " (the dispatcher's key) to record a decision")
	}
	rec, err := Resolve(cfg.WorkspaceDir, ref)
	if err != nil {
		return nil, err
	}
	if decision == "approve" {
		if len(version) < 8 {
			return rec, errors.New("approve needs --version with the 8 characters the card shows")
		}
		if rec == nil {
			return nil, fmt.Errorf("%s has no card yet: %s", ref, NoCardReason(cfg, ref))
		}
	}
	if rec == nil {
		dr, err := ReadDraft(cfg.WorkspaceDir, ref)
		if err != nil {
			return nil, fmt.Errorf("no draft or record %q", ref)
		}
		if !dr.Sendable() {
			return nil, fmt.Errorf("%s cannot be sent by the engine: %s", ref, unsendable(dr))
		}
		rec = &Record{ID: dr.ID}
		refresh(rec, dr)
	}
	switch rec.State {
	case StatePending:
	case StateApproved:
		if decision == "approve" {
			return rec, fmt.Errorf("already approved; the %s executor (the schedule owner) sends it", orDash(cfg.Scheduler.Owner))
		}
	case StateUnrouted:
		return rec, fmt.Errorf("%s has no channel: field. %s, then decide", rec.ID, ChannelHint)
	case StateBlocked:
		return rec, fmt.Errorf("%s cannot be sent as written: %s", rec.ID, orDash(rec.Result))
	case StateFailed, StateSending, StateSent, StateDeclined:
		if decision == "reject" && rec.State != StateSent && rec.State != StateDeclined {
			break
		}
		if decision == "reject" {
			return rec, fmt.Errorf("already %s", rec.State)
		}
		if !retry {
			return rec, fmt.Errorf("%s was %s (%s); check %s for it, then approve again with --retry", rec.ID, rec.State, orDash(rec.Result), rec.Repo)
		}
	default:
		return rec, fmt.Errorf("already %s", rec.State)
	}
	if decision == "approve" {
		dr, err := ReadDraft(cfg.WorkspaceDir, rec.ID)
		if err != nil || !dr.Sendable() {
			return rec, errors.New("the draft no longer awaits a send")
		}
		switch {
		case rec.CardedAt.IsZero():
			return rec, &VersionError{fmt.Sprintf("version %s has no card yet; the schedule owner cards it on its next tick", short(rec.Hash)), rec, dr}
		case dr.Hash != rec.Hash:
			return rec, &VersionError{fmt.Sprintf("the draft changed since its card (version %s); the schedule owner cards the new version on its next tick", short(rec.Hash)), rec, dr}
		case !strings.HasPrefix(rec.Hash, strings.ToLower(version)):
			return rec, &VersionError{fmt.Sprintf("version %s is not the carded version %s", version, short(rec.Hash)), rec, dr}
		}
	}
	return decide(cfg, s, rec, decision, operator, "cli", "", now)
}

// NoCardReason says why draft id has no card: outbound is not approve, the
// draft is gone, unrouted, blocked or not awaiting a send, or else the owner
// has not reached it yet.
func NoCardReason(cfg *config.File, id string) string {
	if !cfg.OutboundApprove() {
		return fmt.Sprintf("outbound is %q, so nothing is carded; set [security] outbound = \"approve\"", cfg.Outbound())
	}
	dr, err := ReadDraft(cfg.WorkspaceDir, id)
	switch {
	case err != nil:
		return "there is no such draft in " + DraftDir
	case dr.Unrouted():
		return "it has no channel: field. " + ChannelHint
	case dr.Blocked():
		return "it cannot be sent as written: " + dr.Problem
	case !dr.Sendable():
		return "it cannot be sent by the engine: " + unsendable(dr)
	}
	return fmt.Sprintf("the schedule owner (%s) cards it on its next tick", orDash(cfg.Scheduler.Owner))
}

func unsendable(dr *Draft) string {
	switch {
	case !dr.Awaiting():
		return "status " + orDash(dr.Status) + " does not await a send"
	case dr.Channel == ChannelManual:
		return "its channel is not pvr or email; send it by hand"
	case dr.Channel == ChannelUnrouted:
		return "it has no channel: field. " + ChannelHint
	}
	return dr.Problem
}

// decide records one signed decision on rec's current version. The draft is
// re-read first: if it changed since rec was carded, nothing is decided and
// the record moves to the new version for a new card. A decline lives only
// in the record; the owner's next pass marks the draft (Card).
func decide(cfg *config.File, s *Signer, rec *Record, decision, operator, via, card string, now time.Time) (*Record, error) {
	ws := cfg.WorkspaceDir
	dr, err := ReadDraft(ws, rec.ID)
	if err != nil || !dr.Sendable() {
		if !sticky(rec.State) {
			withdraw(rec, "the draft no longer awaits a send")
			_ = Save(ws, rec, now)
		}
		return rec, errors.New("the draft no longer awaits a send")
	}
	if dr.Hash != rec.Hash {
		if sticky(rec.State) {
			restage(rec, dr)
		} else {
			refresh(rec, dr)
		}
		if err := Save(ws, rec, now); err != nil {
			return rec, err
		}
		return rec, errors.New("the draft changed since this card; a new card follows")
	}
	if operator == "" {
		operator = "operator"
	}
	switch decision {
	case "approve":
		rec.State = StateApproved
	case "reject":
		rec.State = StateDeclined
		rec.Result = "declined by " + operator
	default:
		return rec, fmt.Errorf("decision must be approve or reject, got %q", decision)
	}
	rec.Decision = &Decision{Decision: decision, Operator: operator, Via: via, Hash: rec.Hash, At: now.UTC(), Card: card}
	s.sign(rec.ID, rec.Decision)
	rec.Held = ""
	return rec, Save(ws, rec, now)
}
