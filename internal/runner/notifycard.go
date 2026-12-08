package runner

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aeonfun/aeon-next/internal/scope"
)

const noNotifyCard = "AEON_NOTIFY: none"

// AGENTS.md asks for a card of about 500 characters and says a card up to
// maxCardRunes is sent as written, so a model does not rewrite a card over a
// few characters. Over it, the engine builds a structured card of at most
// cardCutRunes plus a link to latest.md.
const (
	maxCardRunes = 600
	cardCutRunes = 520
)

// quietResultRe is a skill's all-clear word: HEARTBEAT_OK, IMPROVE_QUIET,
// DIGEST_OK, <SKILL>_SKIP.
var quietResultRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_(?:OK|QUIET|SKIP)\b`)

// quietResult reports whether a result is one all-clear line ("HEARTBEAT_OK",
// "IMPROVE_QUIET - 0 notes merged, 1 open items, nothing due"): nothing is
// due, so it is not worth a message. A longer result with the same word (a
// rank table after SKILL_HEALTH_OK) still has something to show.
func quietResult(text string) bool {
	t := strings.TrimSpace(text)
	return t != "" && !strings.Contains(t, "\n") && quietResultRe.MatchString(t)
}

// freshNotifyCard lets a skill keep a full latest.md while sending a short
// operator card. A card left by a previous run is never reused. It reports
// quiet, so nothing is sent, when the card says AEON_NOTIFY: none or the
// message would be a quietResult; a failed run is never quiet. A successful run
// with no fresh card sends its result under the same card cap: a skill written
// before the card convention ("your final message is the result") would
// otherwise send its whole digest as the message.
func freshNotifyCard(workspace, cardRel string, priorMod time.Time, canonical string, skillOK bool) (string, bool) {
	if !skillOK {
		return canonical, false
	}
	card := freshCard(workspace, cardRel, priorMod)
	if card == "" {
		return capCard(canonical, cardRel), quietResult(canonical)
	}
	if card == noNotifyCard {
		return canonical, true
	}
	card = capCard(card, cardRel)
	return card, quietResult(card)
}

// freshCard is the trimmed card this run wrote, or "" when there is none or
// the one on disk was left by a previous run.
func freshCard(workspace, cardRel string, priorMod time.Time) string {
	b, fi, err := scope.ReadFileNoFollow(workspace, cardRel)
	if err != nil || !fi.ModTime().After(priorMod) {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// quietScoreSkip reports whether a successful run's result is too empty to be
// worth a judge call: one all-clear line (HEARTBEAT_OK,
// COMPETITOR_MONITOR_OK - no changes) from any role, or a one-line result whose
// fresh card is AEON_NOTIFY: none. Grading either cost more than the run
// itself on the Sonnet instances, for a result with nothing to grade and no
// message sent. A failed run is never quiet.
func quietScoreSkip(canonical string, noneCard, skillOK bool) bool {
	if !skillOK {
		return false
	}
	if quietResult(canonical) {
		return true
	}
	t := strings.TrimSpace(canonical)
	return noneCard && t != "" && !strings.Contains(t, "\n")
}

// capCard shortens a message over maxCardRunes to a structured card of about
// cardCutRunes (see structuredCard): the title and outcome paragraph whole, then
// whole blocks, never a bare heading or a cut inside a code fence, link or
// emphasis. It points at the full result in latest.md beside the card. A
// message within maxCardRunes is returned as it is.
func capCard(text, cardRel string) string {
	trimmed := strings.TrimSpace(text)
	if utf8.RuneCountInString(trimmed) <= maxCardRunes {
		return text
	}
	card := structuredCard(trimmed, cardCutRunes)
	if card == "" {
		card = cutAtWord(trimmed, cardCutRunes)
	}
	return card + "\n\nMore: " + filepath.Join(filepath.Dir(cardRel), "latest.md")
}
