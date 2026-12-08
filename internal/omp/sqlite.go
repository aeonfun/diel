package omp

import (
	"os/exec"
	"path/filepath"
	"runtime"
)

// lookPath is exec.LookPath, a var so tests stand in a machine without sqlite3
// or with another package manager.
var lookPath = exec.LookPath

// SQLiteInstall is the command that installs the sqlite3 CLI on this machine,
// picked by the package manager it has.
func SQLiteInstall() string {
	return sqliteInstall(runtime.GOOS, func(name string) bool {
		_, err := lookPath(name)
		return err == nil
	})
}

func sqliteInstall(goos string, has func(string) bool) string {
	if goos == "darwin" {
		return "brew install sqlite"
	}
	for _, m := range []struct{ bin, cmd string }{
		{"apt-get", "sudo apt install sqlite3"},
		{"dnf", "sudo dnf install sqlite"},
		{"yum", "sudo yum install sqlite"},
		{"pacman", "sudo pacman -S sqlite"},
		{"zypper", "sudo zypper install sqlite3"},
		{"apk", "sudo apk add sqlite"},
		{"brew", "brew install sqlite"},
	} {
		if has(m.bin) {
			return m.cmd
		}
	}
	return "install the sqlite3 package with your package manager"
}

// HasSQLite reports whether the sqlite3 CLI is on PATH. Aeon Next reads the omp
// login vault with it: auth status and list, and masking saved credentials
// from run output.
func HasSQLite() bool {
	_, err := lookPath("sqlite3")
	return err == nil
}

// VaultMaskingOff says why the credentials saved in an omp login vault on this
// machine cannot be masked from a run's output (sqlite3 is missing), or ""
// when they can or there is no vault.
func VaultMaskingOff() string {
	if HasSQLite() {
		return ""
	}
	root, err := realOmpDir()
	if err != nil {
		return ""
	}
	dbs, _ := filepath.Glob(filepath.Join(root, "profiles", "*", "agent", "agent.db"))
	if m, _ := filepath.Glob(filepath.Join(root, "agent", "agent.db")); len(m) > 0 {
		dbs = append(dbs, m...)
	}
	if len(dbs) == 0 {
		return ""
	}
	return "sqlite3 is not installed, so the logins saved in the omp vault are not masked from this run's output; install it: " + SQLiteInstall()
}
