package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

const maxArtifacts = 32

var stagePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)*$`)

// State is one replay-safe boundary explicitly recorded by a running skill.
// Artifacts name the durable files that hold the stage result; the checkpoint
// itself never copies arbitrary model text or tool output.
//
// A State is a claim by the run, not proof of anything. It is written under
// .aeon/, which scope snapshots skip, so the model can write the file
// directly as well as through `aeon tool checkpoint` - and the tool's scope
// check does not apply then. Anything that acts on a loaded State must re-check
// its artifacts against the run's write scope itself.
type State struct {
	RunID     string     `json:"run_id"`
	Skill     string     `json:"skill"`
	Sequence  int        `json:"sequence"`
	Stage     string     `json:"stage"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func (s *State) Validate() error {
	if s == nil {
		return errors.New("checkpoint is required")
	}
	if !ValidRunID(s.RunID) {
		return fmt.Errorf("invalid checkpoint run id %q", s.RunID)
	}
	if !skill.ValidName(s.Skill) {
		return fmt.Errorf("invalid checkpoint skill %q", s.Skill)
	}
	if len(s.Stage) > 128 || !stagePattern.MatchString(s.Stage) {
		return fmt.Errorf("checkpoint stage %q must be a lowercase dotted identifier", s.Stage)
	}
	if s.Sequence < 1 {
		return errors.New("checkpoint sequence must be at least 1")
	}
	if len(s.Artifacts) == 0 {
		return errors.New("checkpoint needs at least one artifact")
	}
	if len(s.Artifacts) > maxArtifacts {
		return fmt.Errorf("checkpoint has %d artifacts; maximum is %d", len(s.Artifacts), maxArtifacts)
	}
	seen := map[string]bool{}
	for _, artifact := range s.Artifacts {
		if artifact.Path == "" || len(artifact.Path) > 512 || filepath.IsAbs(artifact.Path) {
			return fmt.Errorf("invalid checkpoint artifact %q", artifact.Path)
		}
		clean := filepath.ToSlash(filepath.Clean(artifact.Path))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != artifact.Path {
			return fmt.Errorf("invalid checkpoint artifact %q", artifact.Path)
		}
		if len(artifact.SHA256) != 64 {
			return fmt.Errorf("checkpoint artifact %s has an invalid sha256", artifact.Path)
		}
		for _, c := range artifact.SHA256 {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return fmt.Errorf("checkpoint artifact %s has an invalid sha256", artifact.Path)
			}
		}
		if Reserved(artifact.Path) {
			return fmt.Errorf("checkpoint artifact %s is engine-owned or part of the agent's own config; it cannot be a checkpoint artifact", artifact.Path)
		}
		if seen[artifact.Path] {
			return fmt.Errorf("duplicate checkpoint artifact %q", artifact.Path)
		}
		seen[artifact.Path] = true
	}
	return nil
}

// CaptureArtifact content-addresses one workspace-relative regular file.
func CaptureArtifact(workspace, rel string) (Artifact, error) {
	resolved, clean, err := resolveArtifact(workspace, rel)
	if err != nil {
		return Artifact{}, err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return Artifact{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return Artifact{}, err
	}
	return Artifact{Path: clean, SHA256: fmt.Sprintf("%x", h.Sum(nil))}, nil
}

// VerifyArtifacts refuses a resume when a checkpoint artifact was replaced or
// changed after the replay-safe boundary was recorded.
//
// This is drift detection, not tamper-proofing. The hashes are written by the
// same run whose work they describe, so they show a file is unchanged since the
// checkpoint - not that the checkpoint is genuine, nor that its artifacts are
// ones the run was allowed to write.
func VerifyArtifacts(workspace string, state *State) error {
	if err := state.Validate(); err != nil {
		return err
	}
	for _, want := range state.Artifacts {
		got, err := CaptureArtifact(workspace, want.Path)
		if err != nil {
			return fmt.Errorf("checkpoint artifact %s: %w", want.Path, err)
		}
		if got.SHA256 != want.SHA256 {
			return fmt.Errorf("checkpoint artifact %s changed after checkpoint", want.Path)
		}
	}
	return nil
}

// ArtifactInScope resolves one workspace-relative artifact path and reports
// whether a run whose write scope is allow could have written it: the path as
// given and the path it resolves to through symlinks must both be covered. It
// returns the resolved path.
func ArtifactInScope(workspace, rel string, allow []string) (string, error) {
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("checkpoint workspace: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(workspace, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("checkpoint artifact %s: %w", rel, err)
	}
	inside, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", fmt.Errorf("checkpoint artifact %s: %w", rel, err)
	}
	inside = filepath.ToSlash(filepath.Clean(inside))
	if inside == ".." || strings.HasPrefix(inside, "../") || !scope.Covers(rel, allow) || !scope.Covers(inside, allow) {
		return "", fmt.Errorf("checkpoint artifact %s is outside the run write scope", rel)
	}
	return inside, nil
}

// CheckScope refuses a state that names an artifact its run could not have
// written. `aeon tool checkpoint` applies the same rule on the way in, but a
// checkpoint can also be written to .aeon/ directly, where no scope snapshot
// sees it, so anything that acts on a loaded State must apply it again.
func CheckScope(workspace string, state *State, allow []string) error {
	for _, a := range state.Artifacts {
		if _, err := ArtifactInScope(workspace, a.Path, allow); err != nil {
			return err
		}
	}
	return nil
}

func resolveArtifact(workspace, rel string) (resolved, clean string, err error) {
	clean = filepath.ToSlash(filepath.Clean(rel))
	if rel == "" || filepath.IsAbs(rel) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", "", fmt.Errorf("invalid checkpoint artifact %q", rel)
	}
	resolved, err = filepath.EvalSymlinks(filepath.Join(workspace, filepath.FromSlash(clean)))
	if err != nil {
		return "", "", err
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", "", err
	}
	inside, err := filepath.Rel(root, resolved)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("checkpoint artifact %s resolves outside the workspace", rel)
	}
	inside = filepath.ToSlash(inside)
	if Reserved(clean) || Reserved(inside) {
		return "", "", fmt.Errorf("checkpoint artifact %s is engine-owned or part of the agent's own config; it cannot be a checkpoint artifact", rel)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("checkpoint artifact %s is not a regular file", rel)
	}
	return resolved, inside, nil
}

// Reserved reports whether path may never be named as a checkpoint artifact,
// whatever the run's write scope: the engine's local state under .aeon/
// (daemon credentials among it), .git/ and .omp/, the run ledger under
// memory/events/, and the agent's own instructions and config (scope.IsMutation).
// None of them is a durable stage result. The engine rewrites or restores
// them, so a hash taken mid-run never matches later, and a broad-scope run
// could otherwise point a checkpoint at a credential file. The match ignores
// case, since the default macOS filesystem does.
func Reserved(path string) bool {
	p := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(path), "./"))
	for _, dir := range []string{".aeon", ".git", ".omp", "memory/events"} {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	for _, m := range []string{"aeon.toml", "agents.md", "strategy.md", "soul", "skills", "scripts"} {
		if p == m || strings.HasPrefix(p, m+"/") {
			return true
		}
	}
	return scope.IsMutation(path)
}

// ValidRunID reports whether id is shaped like an engine run ID and is safe to
// use as one path component.
func ValidRunID(id string) bool {
	return safeComponent(id) && strings.HasPrefix(id, "run_")
}

func safeComponent(s string) bool {
	return s != "" && s == filepath.Base(s) && s != "." && s != ".." && !strings.ContainsAny(s, `/\\`)
}

// Path returns the engine-owned local checkpoint path for runID.
func Path(workspace, runID string) string {
	return filepath.Join(workspace, ".aeon", runID, "checkpoint.json")
}

func Load(workspace, runID string) (*State, error) {
	if !ValidRunID(runID) {
		return nil, fmt.Errorf("invalid checkpoint run id %q", runID)
	}
	raw, err := os.ReadFile(Path(workspace, runID))
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var state State
	if err := dec.Decode(&state); err != nil {
		return nil, fmt.Errorf("decode checkpoint: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("decode checkpoint: trailing data")
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	if state.RunID != runID {
		return nil, fmt.Errorf("checkpoint run id %q does not match %q", state.RunID, runID)
	}
	return &state, nil
}

func Save(workspace string, state *State) error {
	if err := state.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(Path(workspace, state.RunID), append(raw, '\n'), 0o600)
}

// lockWait bounds how long Lock waits for another checkpoint of the same run,
// and lockStale is the age past which a lock left by a killed call is broken.
var (
	lockWait  = 5 * time.Second
	lockStale = 30 * time.Second
)

// Lock serializes recording checkpoints for runID, so two calls made in
// parallel by one run cannot both read sequence N and both write N+1. The lock
// is a file created exclusively next to the checkpoint; one older than
// lockStale was left by a call that died holding it and is broken.
func Lock(workspace, runID string) (unlock func(), err error) {
	if !ValidRunID(runID) {
		return nil, fmt.Errorf("invalid checkpoint run id %q", runID)
	}
	path := filepath.Join(filepath.Dir(Path(workspace, runID)), "checkpoint.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, serr := os.Stat(path); serr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another checkpoint for run %s is being recorded; try again", runID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
