package omp

import "testing"

// The sqlite3 hint names the install command for this machine's package manager.
func TestSQLiteInstall(t *testing.T) {
	has := func(bins ...string) func(string) bool {
		return func(b string) bool {
			for _, x := range bins {
				if x == b {
					return true
				}
			}
			return false
		}
	}
	for _, c := range []struct {
		goos string
		has  func(string) bool
		want string
	}{
		{"darwin", has(), "brew install sqlite"},
		{"linux", has("apt-get", "brew"), "sudo apt install sqlite3"},
		{"linux", has("dnf"), "sudo dnf install sqlite"},
		{"linux", has(), "install the sqlite3 package with your package manager"},
	} {
		if got := sqliteInstall(c.goos, c.has); got != c.want {
			t.Errorf("%s: %q, want %q", c.goos, got, c.want)
		}
	}
}
