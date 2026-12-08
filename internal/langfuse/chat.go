package langfuse

import (
	"context"
	"strings"
	"time"
)

// ChatTurn is one turn of the TUI settings chat.
type ChatTurn struct {
	// ID is unique per turn; Session groups the turns of one conversation.
	ID       string
	Session  string
	Content  string
	System   string
	Message  string
	Reply    string
	Start    time.Time
	End      time.Time
	Raw      []byte
	Changed  []string
	Reverted []string
	Commit   string
	Err      string
}

// BuildChat turns a settings-chat turn into its spans: an agent root with the
// turn's model and tool calls under it.
func (c *Client) BuildChat(turn ChatTurn) []Span {
	t := trace{
		id:      hashHex("aeon/chat/"+turn.ID, 16),
		name:    "aeon:chat",
		session: turn.Session,
		tags:    chatTags(c.Repo),
		env:     c.Environment,
		release: c.Release,
		content: content(turn.Content),
	}
	if turn.End.Before(turn.Start) {
		turn.End = turn.Start
	}
	root := t.span("root", "", "settings chat", "agent", turn.Start, turn.End)
	if t.full() {
		root.setJSON("langfuse.observation.input", map[string]any{"system": turn.System, "message": turn.Message})
	}
	if t.withOutput() {
		root.setText("langfuse.observation.output", turn.Reply)
	}
	if len(turn.Changed) > 0 {
		root.set("langfuse.trace.metadata.changed", strings.Join(turn.Changed, ", "))
	}
	if len(turn.Reverted) > 0 {
		root.set("langfuse.trace.metadata.reverted", strings.Join(turn.Reverted, ", "))
	}
	if turn.Commit != "" {
		root.set("langfuse.trace.metadata.commit", turn.Commit)
	}
	if turn.Err != "" {
		root.problem("ERROR", classify(turn.Err), turn.Err)
	} else if len(turn.Reverted) > 0 {
		root.problem("WARNING", "tool_denied", "reverted out-of-scope writes: "+strings.Join(turn.Reverted, ", "))
	}
	spans := []Span{root}
	return append(spans, t.streamSpans("a1", "root", turn.Raw, turn.Start, turn.End, "")...)
}

func chatTags(repo string) []string {
	if repo == "" {
		return []string{"chat"}
	}
	return []string{"chat", "repo:" + repo}
}

// ExportChat sends one settings-chat turn.
func (c *Client) ExportChat(ctx context.Context, turn ChatTurn) error {
	return c.SendSpans(ctx, c.BuildChat(turn))
}
