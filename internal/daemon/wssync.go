package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WorkspaceSync is what the daemon last found when it tried to bring the
// operator workspace up to origin after a tick (see runner.KeepOwnerCurrent).
// It lives in the operator workspace's gitignored .diel/, so status and
// doctor there can say why the workspace is behind.
type WorkspaceSync struct {
	CheckedAt time.Time `json:"checked_at"`
	Branch    string    `json:"branch,omitempty"`
	Behind    int       `json:"behind"`
	Ahead     int       `json:"ahead"`
	Dirty     bool      `json:"dirty,omitempty"`
	// Updated is a fast-forward this check made.
	Updated bool   `json:"updated,omitempty"`
	Error   string `json:"error,omitempty"`
}

func workspaceSyncPath(workspace string) string {
	return filepath.Join(workspace, ".diel", "workspace-sync.json")
}

// SaveWorkspaceSync records s in the workspace's .diel/.
func SaveWorkspaceSync(workspace string, s WorkspaceSync) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	p := workspaceSyncPath(workspace)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadWorkspaceSync reads the last record; ok is false when there is none.
func LoadWorkspaceSync(workspace string) (s WorkspaceSync, ok bool) {
	raw, err := os.ReadFile(workspaceSyncPath(workspace))
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return WorkspaceSync{}, false
	}
	return s, true
}

// ClearWorkspaceSync drops the record once the workspace was brought up to
// origin some other way (diel pull or sync).
func ClearWorkspaceSync(workspace string) {
	_ = os.Remove(workspaceSyncPath(workspace))
}

// Problem is the one-line warning for a workspace the daemon could not bring
// up to origin, or "" when there is nothing to do.
func (s WorkspaceSync) Problem() string {
	at := s.CheckedAt.Local().Format("2006-01-02 15:04")
	if s.Error != "" {
		return fmt.Sprintf("the daemon could not update this workspace from origin (%s): %s; run diel pull", at, s.Error)
	}
	if s.Behind == 0 {
		return ""
	}
	why := "dirty (uncommitted changes)"
	switch {
	case s.Dirty && s.Ahead > 0:
		why = fmt.Sprintf("dirty and %d local commit(s) not on origin", s.Ahead)
	case s.Ahead > 0:
		why = fmt.Sprintf("%d local commit(s) not on origin", s.Ahead)
	}
	return fmt.Sprintf("workspace %d commit(s) behind origin/%s, %s, as of %s; the daemon only fast-forwards a clean tree, run diel pull", s.Behind, s.Branch, why, at)
}
