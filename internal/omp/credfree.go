package omp

import (
	"os"
	"path/filepath"
)

// noStoredCredentials reports whether the child must start without the
// operator's stored gh, git and ssh logins: outbound is off and the run is
// local. On Actions the job's own config holds only github.token, which can
// write to the instance repository alone.
func noStoredCredentials(env []string, spec EnvSpec) bool {
	return spec.NoOutbound && envMap(env)["GITHUB_ACTIONS"] != "true"
}

// sshWithoutOperatorKeys makes git's ssh ignore the operator's ssh config,
// default keys and agent. IdentityFile=none (not /dev/null, which ssh warns it
// cannot load) leaves it no key to offer. ssh resolves ~ from the passwd entry, not $HOME, so
// the home redirect alone does not hide ~/.ssh.
var sshWithoutOperatorKeys = "ssh -F " + os.DevNull + " -o IdentityAgent=none -o IdentitiesOnly=yes -o IdentityFile=none"

// emptyConfigEnv points gh, git and anything else that reads $XDG_CONFIG_HOME
// at the empty dir, so a login the operator stored in the user's config (or
// the keychain entry that config names) is not found. A skill that brings its
// own GH_TOKEN still authenticates.
func emptyConfigEnv(dir string) []string {
	return []string{
		"XDG_CONFIG_HOME=" + dir,
		"GH_CONFIG_DIR=" + filepath.Join(dir, "gh"),
		"GH_PROMPT_DISABLED=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		// BuildEnv already sets this for a local run; kept so the list is the
		// whole set on its own.
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=" + sshWithoutOperatorKeys,
	}
}

// emptyConfigHome creates the per-run empty config dir. If it cannot, it
// returns a path under /dev/null, which nothing can read, so the run fails
// closed instead of falling back to the operator's config.
func emptyConfigHome() (string, func()) {
	dir, err := os.MkdirTemp("", "diel-cfg-")
	if err != nil {
		return filepath.Join(os.DevNull, "diel-cfg"), func() {}
	}
	if err := os.Mkdir(filepath.Join(dir, "gh"), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return filepath.Join(os.DevNull, "diel-cfg"), func() {}
	}
	return dir, func() { _ = os.RemoveAll(dir) }
}
