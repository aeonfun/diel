package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

func init() {
	registerTool("checkpoint", "--stage <name> --artifact <workspace-relative-file> [--artifact ...]", runCheckpointTool)
}

func runCheckpointTool(args []string, stdout, stderr io.Writer) int {
	stage := ""
	var artifacts []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--stage":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "--stage needs a value")
				return 2
			}
			i++
			stage = args[i]
		case "--artifact":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "--artifact needs a workspace-relative file")
				return 2
			}
			i++
			artifacts = append(artifacts, args[i])
		default:
			fmt.Fprintf(stderr, "unknown flag %s\n", args[i])
			return 2
		}
	}
	workspace := strings.TrimSpace(os.Getenv("AEON_WORKSPACE"))
	runID := strings.TrimSpace(os.Getenv("AEON_RUN_ID"))
	if workspace == "" || runID == "" {
		fmt.Fprintln(stderr, "checkpoint is available only inside a running Aeon Next skill")
		return 1
	}
	state, err := recordCheckpoint(workspace, runID, stage, artifacts, time.Now().UTC())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "checkpoint %d saved: %s\n", state.Sequence, state.Stage)
	return 0
}

func recordCheckpoint(workspace, runID, stage string, artifacts []string, now time.Time) (*checkpoint.State, error) {
	// AEON_RUN_ID comes from the environment, which the model controls, so
	// it is checked before it is used to build any path.
	if !checkpoint.ValidRunID(runID) {
		return nil, fmt.Errorf("invalid run id %q", runID)
	}
	cfg, err := config.Load(filepath.Join(workspace, "aeon.toml"))
	if err != nil {
		return nil, err
	}
	store := ledger.New(workspace)
	rec, err := store.Load(runID)
	if err != nil {
		return nil, fmt.Errorf("load current run: %w", err)
	}
	if rec.Status != ledger.StatusRunning {
		return nil, fmt.Errorf("run %s is %s; checkpoints require a running skill", runID, rec.Status)
	}
	sk, err := skill.Load(workspace, rec.Skill, cfg.Skill(rec.Skill))
	if err != nil {
		return nil, err
	}
	allow := scope.Allowed(sk.WriteScope, sk.Name, rec.ID)
	for _, p := range cfg.Skill(sk.Name).Permissions.Write {
		if p = cleanCheckpointPath(p); p != "" {
			allow = append(allow, p)
		}
	}
	cleaned := make([]checkpoint.Artifact, 0, len(artifacts))
	for _, artifact := range artifacts {
		rel := cleanCheckpointPath(artifact)
		if rel == "" {
			return nil, fmt.Errorf("invalid checkpoint artifact %q", artifact)
		}
		resolvedRel, err := checkpoint.ArtifactInScope(workspace, rel, allow)
		if err != nil {
			return nil, err
		}
		captured, err := checkpoint.CaptureArtifact(workspace, resolvedRel)
		if err != nil {
			return nil, fmt.Errorf("checkpoint artifact %s: %w", rel, err)
		}
		cleaned = append(cleaned, captured)
	}
	unlock, err := checkpoint.Lock(workspace, runID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	seq := 1
	created := now
	if prior, err := checkpoint.Load(workspace, runID); err == nil {
		if prior.Skill != rec.Skill {
			return nil, fmt.Errorf("checkpoint skill %s does not match run skill %s", prior.Skill, rec.Skill)
		}
		seq = prior.Sequence + 1
		created = prior.CreatedAt
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	state := &checkpoint.State{
		RunID: runID, Skill: rec.Skill, Sequence: seq, Stage: stage,
		Artifacts: cleaned, CreatedAt: created, UpdatedAt: now,
	}
	if err := checkpoint.Save(workspace, state); err != nil {
		return nil, err
	}
	return state, nil
}

func cleanCheckpointPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || filepath.IsAbs(path) {
		return ""
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if path == "." || path == ".." || strings.HasPrefix(path, "../") {
		return ""
	}
	return path
}
