package outbound

import (
	"errors"
	"time"

	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// Sync is how the dispatcher agrees with origin around a send. Origin is the
// one place every owner process (Actions, a daemon checkout, the operator's
// own workspace) can see, so a send is claimed there before it happens.
type Sync interface {
	// Pull brings the workspace up to origin. When it fails nothing is sent.
	Pull() error
	// Claim commits paths and pushes the commit as a plain fast-forward of
	// origin. Any error (origin moved, no network, no origin) means the claim
	// did not land: the commit is undone and the paths unstaged, and the
	// caller restores their content and does not send.
	Claim(paths []string, msg string) error
	// Publish commits paths and pushes them, rebasing as needed.
	Publish(paths []string, msg string) error
	// Used reports whether the history of record id's file ever carried
	// tag: the approval it marks was already claimed for a send, even if
	// the record was later put back.
	Used(id, tag string) (bool, error)
	// ClaimsSince lists the subjects of the send claim commits made since
	// t, across all of history: the daily cap, which a run that rewrites
	// the records cannot lower.
	ClaimsSince(t time.Time) ([]string, error)
}

// GitSync is the production Sync for a workspace. PullFn and PushFn are the
// engine's conflict-resolving pull and push (runner.PullWorkspace and
// PushWorkspace); nil falls back to gitpub's plain ones.
type GitSync struct {
	Workspace string
	PullFn    func() error
	PushFn    func() error
}

func (g GitSync) Pull() error {
	if g.PullFn != nil {
		return g.PullFn()
	}
	return gitpub.Git{}.Pull(g.Workspace)
}

func (g GitSync) Claim(paths []string, msg string) error {
	git := gitpub.Git{}
	committed, err := git.CommitPaths(g.Workspace, paths, msg)
	if err != nil {
		return err
	}
	if !committed {
		return errors.New("the claim made no commit (not a git checkout?)")
	}
	if err := git.PushHead(g.Workspace); err != nil {
		return errors.Join(err, git.UndoHeadCommit(g.Workspace, paths))
	}
	return nil
}

func (g GitSync) Publish(paths []string, msg string) error {
	if _, err := (gitpub.Git{}).CommitPaths(g.Workspace, paths, msg); err != nil {
		return err
	}
	if g.PushFn != nil {
		return g.PushFn()
	}
	return gitpub.Git{}.Push(g.Workspace)
}

func (g GitSync) Used(id, tag string) (bool, error) {
	return gitpub.Git{}.HistoryHas(g.Workspace, recordRel(id), tag)
}

func (g GitSync) ClaimsSince(t time.Time) ([]string, error) {
	return gitpub.Git{}.SubjectsSince(g.Workspace, t, claimSubject)
}

// claimSubject starts the commit message of every send claim.
const claimSubject = "aeon: outbound claim "
