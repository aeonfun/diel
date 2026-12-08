package channels

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

const MaxOutboxAttempts = 12

type OutboxItem struct {
	RunID string `json:"run_id"`
	Skill string `json:"skill"`
	Title string `json:"title"`
	Body  string `json:"body"`
	// Footer is the usage line already appended to Body (see Message.Footer).
	Footer    string   `json:"footer,omitempty"`
	Telegram  bool     `json:"telegram"`
	Slack     bool     `json:"slack"`
	Severity  Severity `json:"severity,omitempty"`
	ThreadKey string   `json:"thread_key,omitempty"`
	// Approval makes the item an approval card (Message.Approval). The
	// engine rebuilds a queued card from the run's ledger record before it
	// sends it, so a decided approval is never offered again.
	Approval *ApprovalPrompt `json:"approval,omitempty"`
	// Delivered lists the channels that already accepted this item. A retry
	// sends only to the requested channels not listed here, so a Slack copy that
	// landed is not resent while a failed Telegram copy is retried.
	Delivered []string  `json:"delivered,omitempty"`
	Attempts  int       `json:"attempts"`
	LastErr   string    `json:"last_error,omitempty"`
	Updated   time.Time `json:"updated_at"`
	// Executor is the executor ("actions" or "local") that queued the item.
	// The outbox is committed, so both executors of one instance see it; each
	// drains only its own items (DrainsOn), else both would send every retry.
	Executor string `json:"executor,omitempty"`
}

// Message renders this outbox item as a channel Message bound to workspace, so
// the delivery path (fresh send and outbox retry) carries the same severity and
// threading. Only the channels still pending are requested.
func (i OutboxItem) Message(workspace string) Message {
	return Message{
		Title:     i.Title,
		Body:      i.Body,
		Footer:    i.Footer,
		Telegram:  i.pending("telegram"),
		Slack:     i.pending("slack"),
		Severity:  i.Severity,
		ThreadKey: i.ThreadKey,
		Workspace: workspace,
		Approval:  i.Approval,
	}
}

// Pending returns the requested channels that have not accepted the item yet.
func (i OutboxItem) Pending() []string {
	var out []string
	for _, ch := range []string{"telegram", "slack"} {
		if i.pending(ch) {
			out = append(out, ch)
		}
	}
	return out
}

func (i OutboxItem) pending(ch string) bool {
	requested := (ch == "telegram" && i.Telegram) || (ch == "slack" && i.Slack)
	if !requested {
		return false
	}
	for _, d := range i.Delivered {
		if d == ch {
			return false
		}
	}
	return true
}

// Record folds one delivery attempt into the item: every channel that accepted
// it is added to Delivered so a retry never resends there. It reports whether
// the item is done, that is no requested channel is still pending. A delivered
// result means every channel it was asked for accepted the message; a skipped
// one means nothing was left to send.
func (i *OutboxItem) Record(res Result) bool {
	switch res.Status {
	case StatusDelivered:
		i.Delivered = append(i.Delivered, i.Pending()...)
		return true
	case StatusSkipped:
		return true
	}
	for _, ch := range i.Pending() {
		if _, ok := res.Receipts[ch]; ok {
			i.Delivered = append(i.Delivered, ch)
		}
	}
	return len(i.Pending()) == 0
}

func OutboxDir(workspace string) string {
	return filepath.Join(workspace, "memory", "outbox")
}

// DeadDir holds poison items that exhausted their delivery attempts. It is a
// subdirectory of the active outbox, so ListOutbox (which skips directories)
// never re-delivers them; an operator requeues them with RetryDead.
func DeadDir(workspace string) string {
	return filepath.Join(OutboxDir(workspace), "dead")
}

func outboxPath(workspace, runID string) string {
	return filepath.Join(OutboxDir(workspace), runID+".json")
}

func deadPath(workspace, runID string) string {
	return filepath.Join(DeadDir(workspace), runID+".json")
}

// DrainsOn reports whether executor exec drains the item: one it queued, or an
// unstamped item from before items were stamped when exec is the owner of
// scheduled work.
func (i OutboxItem) DrainsOn(exec, owner string) bool {
	if i.Executor == "" {
		return exec == owner
	}
	return i.Executor == exec
}

// SaveOutbox writes the item, stamping an unstamped one with this process's
// executor.
func SaveOutbox(workspace string, item OutboxItem) error {
	if item.Executor == "" {
		item.Executor = ledger.CurrentExecutor()
	}
	item.Updated = time.Now().UTC()
	raw, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(outboxPath(workspace, item.RunID), append(raw, '\n'), 0o644)
}

func RemoveOutbox(workspace, runID string) error {
	err := os.Remove(outboxPath(workspace, runID))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func ListOutbox(workspace string) ([]OutboxItem, error) {
	return listOutboxDir(OutboxDir(workspace))
}

// ListDead returns the poison items an operator can requeue with RetryDead.
func ListDead(workspace string) ([]OutboxItem, error) {
	return listOutboxDir(DeadDir(workspace))
}

// DeadLetter moves a poison item out of the active queue into the dead-letter
// store, so DrainOutbox stops retrying it forever. The active copy is removed
// only after the dead-letter copy is durably written, so a crash mid-move never
// drops the item.
func DeadLetter(workspace string, item OutboxItem) error {
	item.Updated = time.Now().UTC()
	raw, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return err
	}
	if err := ledger.WriteFileAtomic(deadPath(workspace, item.RunID), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return RemoveOutbox(workspace, item.RunID)
}

// RetryDead moves a dead-lettered item back into the active queue with its
// attempt count reset, so the next DrainOutbox tries delivery again. It errors
// (os.ErrNotExist) when the id is not dead-lettered.
func RetryDead(workspace, runID string) error {
	// runID is typed by the operator: `outbox retry ../../events/<run>` read the
	// run's ledger record as a dead letter, queued it, then deleted the record.
	if runID == "" || runID == "." || runID == ".." || strings.ContainsAny(runID, `/\\`) {
		return fmt.Errorf("invalid run id %q", runID)
	}
	raw, err := os.ReadFile(deadPath(workspace, runID))
	if err != nil {
		return err
	}
	var item OutboxItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return err
	}
	if item.RunID != runID {
		return fmt.Errorf("dead letter %s holds run %q", runID, item.RunID)
	}
	item.Attempts = 0
	item.LastErr = ""
	if err := SaveOutbox(workspace, item); err != nil {
		return err
	}
	return os.Remove(deadPath(workspace, runID))
}

func listOutboxDir(dir string) ([]OutboxItem, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []OutboxItem
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var item OutboxItem
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}
