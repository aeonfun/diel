package scaffold

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed templates
var templates embed.FS

func Init(dir string, force bool) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return err
	}
	return fs.WalkDir(templates, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, "templates/")
		if rel == "" || rel == path && d.IsDir() {
			return nil
		}
		if strings.HasPrefix(rel, "workflows-") {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(abs, rel), 0o755)
		}
		dst := filepath.Join(abs, rel)
		// go:embed drops dotfiles, so the deployment .gitignore ships as
		// "gitignore" and is written to its real name.
		if rel == "gitignore" {
			dst = filepath.Join(abs, ".gitignore")
		}
		if !force {
			if _, err := os.Stat(dst); err == nil {
				return nil
			}
		}
		data, err := templates.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		// go:embed drops the executable bit, so files a user runs directly
		// (the ./aeon launcher, scripts/*.sh) are re-marked executable.
		mode := os.FileMode(0o644)
		if rel == "aeon" || strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(dst, data, mode); err != nil {
			return err
		}
		return nil
	})
}

func MustInit(dir string, force bool) error {
	if err := Init(dir, force); err != nil {
		return err
	}
	if err := writeWorkflows(dir, force); err != nil {
		return err
	}
	for _, p := range []string{
		"memory/events",
		"memory/logs",
		"memory/topics",
		"memory/skills/heartbeat",
		"memory/skills/digest",
		"memory/skills/memory-flush",
		"memory/skills/github-monitor",
		"memory/skills/skill-health",
		"memory/skills/changelog",
		"memory/skills/evolve",
		"memory/skills/monolith",
		"memory/skills/learning-loop",
		"memory/skills/skill-writer",
		"memory/skills/search-skill",
		"memory/skills/history-miner",
		"memory/skills/preference-profile",
		"memory/skills/propose-work",
		"memory/skills/followup-patrol",
		"memory/skills/improve",
		"memory/improve/inbox",
		"memory/skills/verify",
		"memory/skills/proof",
		"memory/verify",
		"memory/outbox",
		"memory/skill-health",
		"memory/proposals",
		"memory/candidates",
		"memory/dedupe",
		"packs",
		"scripts",
		"output/heartbeat",
		"output/digest",
		"output/memory-flush",
		"output/github-monitor",
		"output/skill-health",
		"output/changelog",
		"output/evolve",
		"output/monolith",
		"output/learning-loop",
		"output/skill-writer",
		"output/search-skill",
		"output/history-miner",
		"output/preference-profile",
		"output/propose-work",
		"output/followup-patrol",
		"output/improve",
		"output/verify",
		"output/proof",
	} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", p, err)
		}
	}
	return nil
}

func writeWorkflows(dir string, force bool) error {
	// GitHub only runs workflows committed at the repository root, so when the
	// workspace is a subdirectory (Aeon Next deployed alongside another framework
	// that already owns the root skills/), the workflows still go to the repo
	// root and the run steps cd into the workspace. RepoRoot walks up for .git;
	// with no repo it falls back to the workspace dir (self-contained repo).
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	root := RepoRoot(absDir)
	rel, err := filepath.Rel(root, absDir)
	if err != nil || rel == "." {
		rel = ""
	}
	pairs := [][2]string{
		{"templates/workflows-aeon.yml", filepath.Join(root, ".github", "workflows", "aeon.yml")},
		{"templates/workflows-test.yml", filepath.Join(root, ".github", "workflows", "test.yml")},
		{"templates/workflows-aeon-secrets.yml", filepath.Join(root, ".github", "workflows", "aeon-secrets.yml")},
	}
	for _, p := range pairs {
		if !force {
			if _, err := os.Stat(p[1]); err == nil {
				continue
			}
		}
		data, err := templates.ReadFile(p[0])
		if err != nil {
			return err
		}
		// Point the workflow at a subdir workspace. Default template ships
		// AEON_WORKSPACE: "." (repo root); rewrite it when deploying deeper.
		data = workflowFor(data, rel)
		if err := os.MkdirAll(filepath.Dir(p[1]), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p[1], data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// RepoRoot returns the git repository root at or above dir (the directory that
// contains .git), or dir itself when dir is not inside a git repo.
func RepoRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	for {
		if st, err := os.Stat(filepath.Join(abs, ".git")); err == nil && (st.IsDir() || st.Mode().IsRegular()) {
			return abs
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return dir
		}
		abs = parent
	}
}

// SecretsWorkflowPath is the workflow `aeon secrets verify` dispatches,
// at the repository root.
func SecretsWorkflowPath(workspace string) string {
	return filepath.Join(RepoRoot(workspace), ".github", "workflows", "aeon-secrets.yml")
}

// EnsureSecretsWorkflow writes the secrets verify workflow when the repo has
// none (a workspace from before it shipped) and reports whether it did.
func EnsureSecretsWorkflow(workspace string) (bool, error) {
	path := SecretsWorkflowPath(workspace)
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	data, err := templates.ReadFile("templates/workflows-aeon-secrets.yml")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, data, 0o644)
}
