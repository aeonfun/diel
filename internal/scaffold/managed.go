package scaffold

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ManagedFile is one file `diel update` keeps in step with the engine: the
// launcher, the deployment .gitignore, AGENTS.md, scripts/, the built-in skills
// and the two workflows. diel.toml (migrated, not replaced), STRATEGY.md, soul/
// and memory/ are the operator's from the first init on and are never touched.
type ManagedFile struct {
	// Path is workspace-relative in slash form. The workflows live at the repo
	// root, so for a workspace in a subdirectory they read "../.github/...".
	Path    string
	Content []byte
	Mode    os.FileMode
}

// Templates is the embedded template tree, rooted at the templates directory.
func Templates() fs.FS {
	sub, err := fs.Sub(templates, "templates")
	if err != nil {
		panic(err)
	}
	return sub
}

// TemplatesDir is where a source checkout keeps the template tree, for reading
// an older or newer engine's templates from a fetched source tree.
const TemplatesDir = "internal/scaffold/templates"

// managedTemplate reports whether a template-relative path is engine-owned.
func managedTemplate(rel string) bool {
	switch {
	case rel == "diel", rel == "gitignore", rel == "AGENTS.md":
		return true
	case strings.HasPrefix(rel, "skills/"), strings.HasPrefix(rel, "scripts/"):
		return true
	case strings.HasPrefix(rel, "workflows-") && strings.HasSuffix(rel, ".yml"):
		return true
	}
	return false
}

// Managed renders the engine-owned files of this build for workspace ws.
func Managed(ws string) ([]ManagedFile, error) { return ManagedFrom(Templates(), ws) }

// ManagedFrom renders the engine-owned files from a template tree (laid out
// like TemplatesDir) as they would land in workspace ws, the way init writes
// them: gitignore as .gitignore, the workflows at the repo root pointed at a
// subdirectory workspace, the launcher and shell scripts executable.
func ManagedFrom(fsys fs.FS, ws string) ([]ManagedFile, error) {
	absWS, err := filepath.Abs(ws)
	if err != nil {
		absWS = ws
	}
	root := RepoRoot(absWS)
	sub, err := filepath.Rel(root, absWS)
	if err != nil || sub == "." {
		sub = ""
	}
	var out []ManagedFile
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !managedTemplate(p) {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		mf := ManagedFile{Path: p, Content: data, Mode: 0o644}
		switch {
		case p == "gitignore":
			mf.Path = ".gitignore"
		case strings.HasPrefix(p, "workflows-"):
			name := strings.TrimPrefix(p, "workflows-")
			dst := filepath.Join(root, ".github", "workflows", name)
			rel, err := filepath.Rel(absWS, dst)
			if err != nil {
				return err
			}
			mf.Path = filepath.ToSlash(rel)
			mf.Content = workflowFor(data, sub)
		}
		if p == "diel" || strings.HasSuffix(p, ".sh") {
			mf.Mode = 0o755
		}
		mf.Path = path.Clean(mf.Path)
		out = append(out, mf)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// workflowFor points a workflow template at a subdirectory workspace. The
// template ships DIEL_WORKSPACE: "." (the repo root).
func workflowFor(data []byte, sub string) []byte {
	if sub == "" {
		return data
	}
	return []byte(strings.Replace(string(data),
		`DIEL_WORKSPACE: "."`,
		`DIEL_WORKSPACE: "`+filepath.ToSlash(sub)+`"`, 1))
}
