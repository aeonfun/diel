package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/aeonfun/aeon-next/internal/agenthistory"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// wantsHistory reports whether a skill asks for the local history digest.
func wantsHistory(sk *skill.Skill) bool {
	return slices.Contains(sk.Capabilities, agenthistory.Capability)
}

// historyGate refuses a history run that is not local or not granted. The
// transcripts only exist on the operator's machine, and reading them is the
// operator's call, so local_history_read needs its own active grant no matter
// the skill's risk or how the run was started.
func historyGate(cfg *config.File, exec, origin string, now time.Time) (msg string, fatal bool) {
	if exec != "local" {
		return "local history: " + agenthistory.Capability + " reads this machine's coding-agent history; run the skill locally", false
	}
	if !cfg.CapGranted(agenthistory.Capability, exec, cfg.OMP.Provider, origin, now) {
		return "local history: no active grant for " + agenthistory.Capability +
			`; add [grants.history] capabilities = ["local_history_read"] runtime = "local" to aeon.toml`, true
	}
	return "", false
}

// HistoryOptions builds scan options from an operator var, masking every
// secret value the engine knows (env credentials, the skill's own secrets, the
// operator's daemon.env and the profile vault) before the pattern scrubber
// runs. The engine runs in its workspace, so the working directory names the
// daemon.env to mask.
func HistoryOptions(v string, extraSecrets []string, now time.Time) agenthistory.Options {
	wd, _ := os.Getwd()
	vals := omp.RedactionValues(os.Environ(), omp.EnvSpec{GitHub: true, Extra: extraSecrets, Mask: daemon.SecretValues(wd, os.Environ())})
	o := agenthistory.ParseVar(v, agenthistory.Options{Now: now})
	o.Redact = func(s string) string { return omp.RedactString(vals, s) }
	return o
}

// writeHistoryDigest scans the operator's history and writes the digest to the
// fixed workspace path. It returns the absolute path and a cleanup func.
func writeHistoryDigest(workspace, v string, extraSecrets []string, now time.Time) (string, *agenthistory.Digest, func(), error) {
	d := agenthistory.Scan(HistoryOptions(v, extraSecrets, now))
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return "", nil, nil, err
	}
	if err := os.MkdirAll(filepath.Join(workspace, filepath.Dir(agenthistory.DigestRel)), 0o700); err != nil {
		return "", nil, nil, err
	}
	if _, err := scope.WriteFileNoFollow(workspace, agenthistory.DigestRel, append(raw, '\n')); err != nil {
		return "", nil, nil, fmt.Errorf("write %s: %w", agenthistory.DigestRel, err)
	}
	abs := filepath.Join(workspace, agenthistory.DigestRel)
	return abs, d, func() { _ = os.Remove(abs) }, nil
}
