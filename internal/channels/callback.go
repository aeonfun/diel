package channels

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Telegram rejects a message whose inline button carries more than 64 bytes of
// callback_data, and a run id with a long skill name exceeds that, so the whole
// approval card was refused and lost. Such a button addresses the run by
// CBTokenMarker plus a hash of the run id instead, which the poller resolves
// back against the pending approvals. The marker cannot occur in a run id
// (ledger.NewID emits only letters, digits, '_' and '-').
const (
	CBTokenMarker = "#"
	cbMaxBytes    = 64
)

// ApprovalCallbackData returns the callback_data for an approval button: the
// prefix and the run id when that fits Telegram's 64-byte limit (the original
// format, so existing cards keep working), else the prefix and the run id's
// stable short token (ApprovalCallbackToken).
func ApprovalCallbackData(prefix, runID string) string {
	if d := prefix + runID; len(d) <= cbMaxBytes {
		return d
	}
	return prefix + ApprovalCallbackToken(runID)
}

// ApprovalCallbackToken is the short stable stand-in for a run id too long for
// callback_data: the marker and the first 128 bits of its sha256, in hex.
func ApprovalCallbackToken(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return CBTokenMarker + hex.EncodeToString(sum[:16])
}

// IsApprovalCallbackToken reports whether a callback's run reference is a
// hashed token rather than a literal run id.
func IsApprovalCallbackToken(ref string) bool {
	return strings.HasPrefix(ref, CBTokenMarker)
}
