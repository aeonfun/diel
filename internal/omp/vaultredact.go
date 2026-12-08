package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type vaultRedactionCacheEntry struct {
	stamp  string
	values []string
	// retryAt is set when a re-read failed: until then a mid-turn refresh
	// serves values instead of re-reading, so a stuck database does not stall
	// every streamed event for the full read bound.
	retryAt time.Time
}

var vaultRedactionCache = struct {
	sync.Mutex
	entries map[string]vaultRedactionCacheEntry
}{entries: map[string]vaultRedactionCacheEntry{}}

var vaultRedactionWarned sync.Once

// RedactionValues returns every credential value a run can observe: values
// injected through its filtered environment, the spec's Mask values (the
// operator's daemon.env) and values stored in any OMP profile vault reachable
// through the isolated HOME. Vault discovery is best effort so a missing
// sqlite3 binary or malformed/stale profile cannot prevent a run from starting.
func RedactionValues(parent []string, spec EnvSpec) []string {
	vals, _ := redactionValues(parent, spec, vaultBestEffort)
	return vals
}

// RedactionValuesStrict is RedactionValues for the read a run or turn starts
// from. A profile vault that exists but cannot be read, with no earlier read to
// fall back on, is an error: running on would leave every credential in it
// unmasked for the whole run (#603). The caller refuses to start. Later reads
// in the same process fall back on what this one found.
func RedactionValuesStrict(parent []string, spec EnvSpec) ([]string, error) {
	return redactionValues(parent, spec, vaultStrict)
}

// refreshRedactionValues is the mid-turn re-read: a vault whose read failed
// recently serves its last known values without being read again.
func refreshRedactionValues(parent []string, spec EnvSpec) []string {
	vals, _ := redactionValues(parent, spec, vaultRefresh)
	return vals
}

func redactionValues(parent []string, spec EnvSpec, mode vaultMode) ([]string, error) {
	vault, err := readVaults(mode)
	if err != nil {
		return nil, err
	}
	vals := append([]string(nil), SecretValues(parent, spec)...)
	// SecretValues keeps a declared secret from MinDeclaredSecret bytes.
	short := map[string]bool{}
	for _, v := range vals {
		short[v] = len(v) < minSecret
	}
	vals = append(vals, spec.Mask...)
	vals = append(vals, vault...)
	seen := make(map[string]bool, len(vals))
	out := vals[:0]
	for _, value := range vals {
		value = strings.TrimSpace(value)
		if (len(value) < minSecret && !short[value]) || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out, nil
}

// dbStamp identifies a point in the database's history. omp runs sqlite in WAL
// mode, so a write lands in the -wal sidecar and agent.db itself does not change
// until a checkpoint. Keyed on agent.db alone, the cache serves a rotated token
// until that checkpoint, which for a long-lived process (daemon, chat TUI) can
// be a long time.
func dbStamp(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	stamp := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
	if wal, err := os.Stat(path + "-wal"); err == nil {
		stamp += fmt.Sprintf("|%d:%d", wal.Size(), wal.ModTime().UnixNano())
	}
	return stamp, true
}

// vaultReadTimeout bounds one read of a profile vault. A local sqlite read is
// fast, but 2s was tight enough that a loaded machine (a full test run, a tick
// with several skills) exceeded it (#603), so the bound is one a busy machine
// still makes and a genuinely stuck database still trips. A failed re-read is
// retried after vaultRetryAfter, not on every streamed event. Vars so a test
// can shrink them.
var (
	vaultReadTimeout  = 5 * time.Second
	vaultReadAttempts = 2
	vaultRetryAfter   = 30 * time.Second
)

type vaultMode int

const (
	// vaultBestEffort serves the last known values when a read fails.
	vaultBestEffort vaultMode = iota
	// vaultRefresh also skips re-reading a vault whose read failed recently.
	vaultRefresh
	// vaultStrict fails when a vault cannot be read and nothing is known of it.
	vaultStrict
)

var vaultReadWarned sync.Once

// readVault asks sqlite for this vault's credential rows, retrying a failed
// read once: the usual failure is a slow start on a loaded machine. A lock is
// waited out inside sqlite (.timeout) rather than by the retry, which would
// hit the same lock straight away.
func readVault(sqlite, path string) ([]string, error) {
	const query = `SELECT data FROM auth_credentials WHERE trim(data) <> '';`
	var err error
	for attempt := 0; attempt < vaultReadAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), vaultReadTimeout)
		var raw []byte
		cmd := exec.CommandContext(ctx, sqlite, "-readonly", "-json", "-cmd", ".timeout 2000", path, query)
		cmd.Env = HelperEnv()
		raw, err = cmd.Output()
		cancel()
		if err != nil {
			continue
		}
		// No rows prints nothing: a vault that holds no credentials now.
		var values []string
		if len(bytes.TrimSpace(raw)) == 0 {
			return values, nil
		}
		var rows []struct {
			Data string `json:"data"`
		}
		if err = json.Unmarshal(raw, &rows); err != nil {
			continue
		}
		for _, row := range rows {
			collectVaultValues(row.Data, &values)
		}
		return values, nil
	}
	return nil, err
}

func vaultSecretValues() []string {
	values, _ := readVaults(vaultBestEffort)
	return values
}

func readVaults(mode vaultMode) ([]string, error) {
	root, err := realOmpDir()
	if err != nil {
		return nil, nil
	}
	sqlite, err := lookPath("sqlite3")
	if err != nil {
		// Fail open so a run still starts, but say so: silently skipping vault
		// discovery means credentials the run can read are not masked from what
		// it commits or delivers, with nothing in the output to show it. The
		// run record says so too (runner, VaultMaskingOff) and so does doctor.
		vaultRedactionWarned.Do(func() {
			fmt.Fprintln(os.Stderr, "omp: sqlite3 not found; profile vault credentials will not be masked from run output. Install it: "+SQLiteInstall())
		})
		return nil, nil
	}
	var out []string
	dbs := []string{filepath.Join(root, "agent", "agent.db")}
	profiles, _ := filepath.Glob(filepath.Join(root, "profiles", "*", "agent", "agent.db"))
	dbs = append(dbs, profiles...)
	for _, path := range dbs {
		stamp, ok := dbStamp(path)
		if !ok {
			continue
		}
		vaultRedactionCache.Lock()
		cached, hit := vaultRedactionCache.entries[path]
		vaultRedactionCache.Unlock()
		if hit && (cached.stamp == stamp || mode == vaultRefresh && time.Now().Before(cached.retryAt)) {
			out = append(out, cached.values...)
			continue
		}
		values, err := readVault(sqlite, path)
		if err != nil {
			// A timeout or a locked database is not "this profile holds no
			// secrets". Caching that verdict would keep redaction off for this
			// vault until the file changes again - under WAL, potentially for
			// the life of the process. Dropping it from this call is just as
			// wrong: the values a successful read already proved are
			// credentials stop being masked while the read is slow, and a
			// streamed event handed out in that window cannot be taken back
			// (#603). Serve the last known values instead, and say once that
			// masking is running on them. With nothing known, the strict read
			// a run starts from refuses to start.
			if !hit {
				if mode == vaultStrict {
					return nil, fmt.Errorf("profile vault %s could not be read (%v); refusing to run with its credentials unmasked", path, err)
				}
				continue
			}
			vaultReadWarned.Do(func() {
				fmt.Fprintf(os.Stderr, "omp: could not re-read the profile vault (%v); masking the credentials the last successful read found\n", err)
			})
			cached.retryAt = time.Now().Add(vaultRetryAfter)
			vaultRedactionCache.Lock()
			vaultRedactionCache.entries[path] = cached
			vaultRedactionCache.Unlock()
			out = append(out, cached.values...)
			continue
		}
		vaultRedactionCache.Lock()
		vaultRedactionCache.entries[path] = vaultRedactionCacheEntry{stamp: stamp, values: values}
		vaultRedactionCache.Unlock()
		out = append(out, values...)
	}
	return out, nil
}

// vaultTokenKey reports whether a credential field holds a token value. Only
// these are masked: a credential row also carries a provider name, an account id
// and an email, and masking those corrupts ordinary text. scrubFiles rewrites
// committed files with this set, so a provider named "anthropic" would take
// api.anthropic.com with it.
func vaultTokenKey(key string) bool {
	norm := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		case r == '_' || r == '-' || r == ' ':
			return -1
		}
		return r
	}, key)
	switch norm {
	case "access", "accesstoken", "refresh", "refreshtoken", "token", "idtoken",
		"key", "apikey", "secret", "clientsecret", "password", "credential":
		return true
	}
	return false
}

func collectVaultValues(data string, out *[]string) {
	data = strings.TrimSpace(data)
	var decoded any
	if json.Unmarshal([]byte(data), &decoded) != nil {
		// Not JSON: the column holds the opaque token itself.
		if len(data) >= 8 {
			*out = append(*out, data)
		}
		return
	}
	if s, ok := decoded.(string); ok {
		// A JSON-quoted scalar is still just the token.
		if len(strings.TrimSpace(s)) >= 8 {
			*out = append(*out, s)
		}
		return
	}
	var walk func(any, string)
	walk = func(value any, key string) {
		switch value := value.(type) {
		case string:
			if vaultTokenKey(key) && len(strings.TrimSpace(value)) >= 8 {
				*out = append(*out, value)
			}
		case []any:
			for _, item := range value {
				walk(item, key)
			}
		case map[string]any:
			for k, item := range value {
				walk(item, k)
			}
		}
	}
	walk(decoded, "")
}
