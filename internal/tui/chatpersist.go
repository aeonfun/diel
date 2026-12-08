package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// persistedChat is the on-disk shape of the resumable settings chat: the rendered
// transcript lines and the input recall history, both capped on save so the file
// cannot grow without bound.
type persistedChat struct {
	Log     []string `json:"log"`
	History []string `json:"history"`
}

const (
	chatLogCap  = 500 // transcript lines kept on save
	chatHistCap = 200 // recall-history entries kept on save
)

// resumedMarker is the dim line initChat appends after restoring a saved
// transcript. It describes this launch only, so it is never written back:
// persisting it stacked one more marker onto the transcript every restart.
const resumedMarker = "(resumed previous session)"

// withoutResumedMarkers drops the resumed marker lines from a transcript, both
// on save and on load (the load side also cleans a file saved before the marker
// stopped being persisted).
func withoutResumedMarkers(log []string) []string {
	out := make([]string, 0, len(log))
	for _, ln := range log {
		if strings.TrimSpace(ansi.Strip(ln)) == resumedMarker {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// withoutQuitEchoes drops the echoed "» /quit" (or /q) lines on save. A /quit
// typed mid-turn was persisted between the operator's message and the reply
// that settled after it, so the resumed transcript read as if the quit came
// before the answer.
func withoutQuitEchoes(log []string) []string {
	out := make([]string, 0, len(log))
	for _, ln := range log {
		if s := strings.TrimSpace(ansi.Strip(ln)); strings.HasPrefix(s, "» ") && isQuitCmd(strings.TrimPrefix(s, "» ")) {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// chatPersistPath is the transcript file for a workspace, under its gitignored
// .aeon dir. Empty when no workspace is known.
func chatPersistPath(workspace string) string {
	if workspace == "" {
		return ""
	}
	return filepath.Join(workspace, ".aeon", "tui-transcript.json")
}

// persistChat writes the current transcript and recall history to disk. It is best
// effort: a nil cfg, empty workspace, or any filesystem error (read-only or missing
// dir) silently returns so a persistence failure never breaks the TUI.
func (m *model) persistChat() {
	if m.cfg == nil {
		return
	}
	path := chatPersistPath(m.cfg.WorkspaceDir)
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	data, err := json.Marshal(persistedChat{
		Log:     lastN(withoutQuitEchoes(withoutResumedMarkers(m.chatLog)), chatLogCap),
		History: lastN(m.chatHistory, chatHistCap),
	})
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o600)
}

// loadPersistedChat reads a workspace's saved transcript. ok is false when there is
// no readable, well-formed file, so callers fall back to seeding a fresh intro.
func loadPersistedChat(workspace string) (log []string, history []string, ok bool) {
	path := chatPersistPath(workspace)
	if path == "" {
		return nil, nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, false
	}
	var pc persistedChat
	if err := json.Unmarshal(data, &pc); err != nil {
		return nil, nil, false
	}
	return withoutResumedMarkers(pc.Log), pc.History, true
}

// clearPersistedChat removes the saved transcript so a /clear does not resurface a
// cleared session on the next launch. Best effort.
func clearPersistedChat(workspace string) {
	path := chatPersistPath(workspace)
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// lastN returns a copy of the last n elements of s, or a copy of all of s when it
// is shorter than n.
func lastN(s []string, n int) []string {
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return append([]string{}, s...)
}
