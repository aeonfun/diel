package providerpause

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
)

// AlertFile records which provider failures the operator was already alerted
// to, so a dead key or a used-up subscription is reported once rather than on
// every tick until it is fixed. Like File it is engine-owned and committed.
const AlertFile = "memory/provider-alerts.json"

// maxAlertKeys bounds the record: a skill can write the workspace, and a
// record it bloated must not be carried forward whole.
const maxAlertKeys = 256

func alertKey(provider, class string) string { return provider + " " + class }

func alertPath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(AlertFile))
}

func loadAlerts(workspace string) map[string]time.Time {
	raw, err := os.ReadFile(alertPath(workspace))
	if err != nil {
		return map[string]time.Time{}
	}
	return parseAlerts(raw)
}

func parseAlerts(raw []byte) map[string]time.Time {
	m := map[string]time.Time{}
	if json.Unmarshal(raw, &m) != nil {
		return map[string]time.Time{}
	}
	return m
}

// Alerted reports whether provider's failure of class was already alerted and
// the provider has not worked since.
func Alerted(workspace, provider, class string) bool {
	_, ok := loadAlerts(workspace)[alertKey(provider, class)]
	return ok
}

// MarkAlerted records that provider's failure of class was alerted at now.
func MarkAlerted(workspace, provider, class string, now time.Time) error {
	m := loadAlerts(workspace)
	k := alertKey(provider, class)
	if _, ok := m[k]; ok {
		return nil
	}
	m[k] = now.UTC()
	return writeAlerts(workspace, m)
}

// ClearAlerts forgets every alert for provider once it works again, so its next
// failure is reported. It writes only when there was one to forget.
func ClearAlerts(workspace, provider string) error {
	m := loadAlerts(workspace)
	n := len(m)
	for k := range m {
		if strings.HasPrefix(k, provider+" ") {
			delete(m, k)
		}
	}
	if len(m) == n {
		return nil
	}
	return writeAlerts(workspace, m)
}

// MergeAlerts writes the union of two versions of the alert record, as a git
// conflict on it leaves them. A key on both sides keeps the earlier time. An
// unreadable side counts as empty.
func MergeAlerts(workspace string, ours, theirs []byte) error {
	m := parseAlerts(ours)
	for k, t := range parseAlerts(theirs) {
		if old, ok := m[k]; !ok || t.Before(old) {
			m[k] = t
		}
	}
	return writeAlerts(workspace, m)
}

// writeAlerts stores the record as File is stored, keeping the newest keys
// when it is over maxAlertKeys.
func writeAlerts(workspace string, m map[string]time.Time) error {
	if len(m) > maxAlertKeys {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return m[keys[i]].After(m[keys[j]]) })
		for _, k := range keys[maxAlertKeys:] {
			delete(m, k)
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(alertPath(workspace)), 0o755); err != nil {
		return err
	}
	return ledger.WriteFileAtomic(alertPath(workspace), append(raw, '\n'), 0o644)
}
