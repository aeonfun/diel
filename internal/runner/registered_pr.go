package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scope"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// A skill that opens a pull request itself - rather than through the
// self-evolution proposal path - registers it by writing this file to its own
// memory. The runner then records it exactly as it records a held proposal:
// ProposalURL, a pending approval, and the channel decision card. Approve() and
// MergePR already act on any PR URL, so only the recording was missing.
const registeredPRFile = "pull-request.json"

type registeredPR struct {
	URL     string `json:"url"`
	HeadSHA string `json:"head_sha"`
}

var (
	registeredPRURL = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)$`)
	registeredSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func registeredPRRel(skillName string) string {
	return filepath.ToSlash(filepath.Join("memory", "skills", skillName, registeredPRFile))
}

// skillRegisteredPR returns the pull request this run registered, or ok=false
// when it registered none. A registration is honoured only when every check
// passes; any failure is returned as an error so the run records why a PR it
// opened is not awaiting approval, instead of silently dropping it.
//
// Registering puts a PR one tap from merge, so the checks are about authority,
// not format:
//   - the file must have been written by this run, so a stale registration left
//     by an earlier run can never be re-offered;
//   - the skill must declare repository_write;
//   - an active repository_write grant must cover the PR's own repository. The
//     grant is matched against the repository in the URL, not the workspace
//     origin, since that is the repository a merge would change.
func skillRegisteredPR(cfg *config.File, sk *skill.Skill, changes []scope.Change, exec string, now time.Time) (pr registeredPR, ok bool, err error) {
	rel := registeredPRRel(sk.Name)
	written := false
	for _, c := range changes {
		if filepath.ToSlash(c.Path) == rel && (c.Kind == "added" || c.Kind == "modified") {
			written = true
			break
		}
	}
	if !written {
		return registeredPR{}, false, nil
	}
	if !declares(sk, "repository_write") {
		return registeredPR{}, false, fmt.Errorf("registered a pull request but does not declare repository_write")
	}
	raw, err := os.ReadFile(filepath.Join(cfg.WorkspaceDir, filepath.FromSlash(rel)))
	if err != nil {
		return registeredPR{}, false, fmt.Errorf("read %s: %w", rel, err)
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return registeredPR{}, false, fmt.Errorf("parse %s: %w", rel, err)
	}
	pr.URL = strings.TrimSpace(pr.URL)
	pr.HeadSHA = strings.ToLower(strings.TrimSpace(pr.HeadSHA))
	m := registeredPRURL.FindStringSubmatch(pr.URL)
	if m == nil {
		return registeredPR{}, false, fmt.Errorf("registered url %q is not https://github.com/<owner>/<repo>/pull/<n>", pr.URL)
	}
	if !registeredSHA.MatchString(pr.HeadSHA) {
		return registeredPR{}, false, fmt.Errorf("registered head_sha %q is not a 40-character sha", pr.HeadSHA)
	}
	repo := m[1] + "/" + m[2]
	grant := cfg.FindGrant(config.GrantWant{
		Cap:      "repository_write",
		Runtime:  exec,
		Provider: cfg.OMP.Provider,
		Target:   repo,
	}, now)
	if grant == "" {
		return registeredPR{}, false, fmt.Errorf("no active repository_write grant covers %s", repo)
	}
	return pr, true, nil
}

func declares(sk *skill.Skill, capability string) bool {
	for _, c := range sk.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}
