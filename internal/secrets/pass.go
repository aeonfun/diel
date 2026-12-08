package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// ErrNotInPass is PassShow's error for an entry the store does not have.
var ErrNotInPass = errors.New("not in the password store")

// errNoPass is PassShow's error when pass itself is missing.
var errNoPass = errors.New("pass not found on PATH")

// HookEnv turns the store's post-commit hook off for one pass call: set when
// the engine writes an entry it pushes itself.
const HookEnv = "AEON_PASS_HOOK"

// PassStoreDir is the operator's pass store: PASSWORD_STORE_DIR, else
// ~/.password-store.
func PassStoreDir() string {
	if d := strings.TrimSpace(os.Getenv("PASSWORD_STORE_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".password-store")
}

// PassProblem says why pass cannot hold this instance's secrets yet ("" when
// it can): pass or gpg missing, or a store with no key (.gpg-id).
func PassProblem() string {
	if _, err := exec.LookPath("pass"); err != nil {
		return "pass is not installed"
	}
	if _, err := exec.LookPath("gpg"); err != nil {
		return "gpg is not installed"
	}
	dir := PassStoreDir()
	if dir == "" {
		return "no home directory for the pass store"
	}
	if _, err := os.Stat(filepath.Join(dir, ".gpg-id")); err != nil {
		return "the pass store " + dir + " has no key yet (pass init)"
	}
	return ""
}

// Prefix is the instance's pass folder ([secrets] pass_prefix), "" when unset.
func Prefix(cfg *config.File) string {
	if cfg == nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(cfg.Secrets.PassPrefix), "/")
}

// DefaultPrefix is the folder `secrets init` proposes: aeon/<name>, the
// origin repo's name, else the workspace directory's.
func DefaultPrefix(workspace string) string {
	name := ""
	if r := gitpub.OriginRepo(workspace); r != "" {
		_, name, _ = strings.Cut(r, "/")
	}
	if name == "" {
		if abs, err := filepath.Abs(workspace); err == nil {
			name = filepath.Base(abs)
		}
	}
	var b strings.Builder
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteRune(c)
		default:
			b.WriteRune('-')
		}
	}
	name = strings.Trim(b.String(), ".-")
	if name == "" {
		name = "instance"
	}
	return "aeon/" + name
}

// PassHas reports whether the store has an entry at path, from the file
// alone: nothing is decrypted.
func PassHas(path string) bool {
	if !config.PassPathOK(path) {
		return false
	}
	dir := PassStoreDir()
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path)+".gpg"))
	return err == nil
}

// Owned maps each pass entry this instance holds to its secret name: every
// entry directly under the prefix whose name is a secret name, then the
// [secrets.pass] entries, which win.
func Owned(cfg *config.File) map[string]string {
	out := map[string]string{}
	if p := Prefix(cfg); p != "" {
		if dir := PassStoreDir(); dir != "" {
			ents, _ := os.ReadDir(filepath.Join(dir, filepath.FromSlash(p)))
			for _, e := range ents {
				name, ok := strings.CutSuffix(e.Name(), ".gpg")
				if !ok || e.IsDir() || !skill.ValidSecretName(name) {
					continue
				}
				out[p+"/"+name] = name
			}
		}
	}
	if cfg != nil {
		for name, path := range cfg.Secrets.Pass {
			if path = strings.TrimSpace(path); path != "" {
				out[path] = name
			}
		}
	}
	return out
}

// OwnedNames is Owned's secret names, sorted.
func OwnedNames(cfg *config.File) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range Owned(cfg) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// PassInsert stores value as the entry at path, replacing one already there.
// The value goes to pass on stdin. The store's hook is off for this write:
// the caller pushes the value itself.
func PassInsert(ctx context.Context, path, value string) error {
	if !config.PassPathOK(path) {
		return fmt.Errorf("pass path %q is not valid", path)
	}
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("value spans lines; pass keeps the secret on the first line")
	}
	bin, err := exec.LookPath("pass")
	if err != nil {
		return errNoPass
	}
	cmd := exec.CommandContext(ctx, bin, "insert", "-m", "-f", path)
	cmd.Stdin = strings.NewReader(value + "\n")
	cmd.Env = append(os.Environ(), HookEnv+"=off")
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stderr, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pass insert %s: %s", path, firstLine(stderr.String(), err))
	}
	return nil
}
