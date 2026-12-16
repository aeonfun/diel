package campaign

import (
	"errors"
	"fmt"
	"time"
)

// RunState is what reconcile needs to know about a linked run. The caller maps
// a ledger record onto it, which keeps this package free of the ledger's types.
type RunState struct {
	// Terminal is true once the run has finished, successfully or not.
	Terminal bool
	// Succeeded is true only for a finished run whose skill reported success.
	Succeeded bool
	// Lost is true for a run the engine gave up on rather than saw fail.
	Lost bool
	// PolicySkip is a run the engine kept from running (rate limit, paused
	// provider, spend cap, interrupt). It costs the task no attempt.
	PolicySkip bool
	// Skill is the skill the run executed, when its record says.
	Skill string
	// Partial is a run that died mid-way and may already have had a side effect.
	// It is never retried automatically: the task fails and an operator decides.
	Partial bool
	Err     string
}

// Lookup returns the state of run id. ok is false when no record exists. An
// error means the record could not be read: that task is left as it is and the
// error is reported, so one bad record never blocks or guesses for the others.
type Lookup func(id string) (state RunState, ok bool, err error)

// Change is one thing reconcile did, for the operator to read.
type Change struct {
	Task   string
	Detail string
}

// Reconcile brings task states in line with the run records, deterministically:
// the same campaign and the same records always give the same result, with no
// model in the loop. A running task whose run finished moves on; one whose run
// has had no record for longer than OrphanGrace is treated as lost. A failed or
// lost run returns the task to pending until MaxAttempts is spent, then fails
// it. A task that can no longer run, because a dependency failed or was
// cancelled, is cancelled. Once nothing is pending or running the campaign
// itself completes or fails.
func (c *Campaign) Reconcile(lookup Lookup, now time.Time) ([]Change, error) {
	var changes []Change
	var errs []error
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.Status != TaskRunning {
			continue
		}
		ch, err := c.reconcileTask(t, lookup, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", t.ID, err))
			continue
		}
		changes = append(changes, ch...)
	}
	changes = append(changes, c.cancelUnreachable(now)...)
	changes = append(changes, c.expire(now)...)
	changes = append(changes, c.rollUp(now)...)
	if len(changes) > 0 {
		c.UpdatedAt = now
	}
	return changes, errors.Join(errs...)
}

func (c *Campaign) reconcileTask(t *Task, lookup Lookup, now time.Time) ([]Change, error) {
	ref := t.activeRun()
	if ref == nil {
		t.Status, t.UpdatedAt = TaskPending, now
		return []Change{{t.ID, "running with no open run; back to pending"}}, nil
	}
	st, ok, err := lookup(ref.RunID)
	if err != nil {
		return nil, err
	}
	switch {
	case !ok && now.Sub(ref.LinkedAt) <= OrphanGrace:
		return nil, nil
	case !ok:
		ref.Outcome = OutcomeLost
		return c.afterFailure(t, now, fmt.Sprintf("run %s has no record after %s", ref.RunID, OrphanGrace)), nil
	case !st.Terminal:
		return nil, nil
	case st.Skill != "" && st.Skill != t.Skill:
		ref.Outcome = OutcomeFailed
		return c.afterFailure(t, now, fmt.Sprintf("run %s is a %s run, but task %s runs %s", ref.RunID, st.Skill, t.ID, t.Skill)), nil
	case st.PolicySkip:
		ref.Outcome = OutcomeSkipped
		t.Status, t.Error, t.UpdatedAt = TaskPending, "", now
		why := "run " + ref.RunID + " was skipped by policy, no attempt spent"
		if st.Err != "" {
			why += ": " + st.Err
		}
		return []Change{{t.ID, "back to pending: " + why}}, nil
	case st.Succeeded:
		ref.Outcome = OutcomeCompleted
		t.Status, t.Error, t.UpdatedAt = TaskCompleted, "", now
		return []Change{{t.ID, fmt.Sprintf("run %s completed", ref.RunID)}}, nil
	case st.Partial:
		ref.Outcome = OutcomeFailed
		t.Status, t.UpdatedAt = TaskFailed, now
		t.Error = fmt.Sprintf("run %s ended partial and may have had a side effect; check it before running again", ref.RunID)
		return []Change{{t.ID, t.Error}}, nil
	case st.Lost:
		ref.Outcome = OutcomeLost
	default:
		ref.Outcome = OutcomeFailed
	}
	why := fmt.Sprintf("run %s did not succeed", ref.RunID)
	if st.Err != "" {
		why += ": " + st.Err
	}
	return c.afterFailure(t, now, why), nil
}

func (c *Campaign) afterFailure(t *Task, now time.Time, why string) []Change {
	t.UpdatedAt = now
	if t.attempts() >= t.maxAttempts() {
		t.Status, t.Error = TaskFailed, why
		return []Change{{t.ID, fmt.Sprintf("failed after %d attempts: %s", t.attempts(), why)}}
	}
	t.Status, t.Error = TaskPending, why
	return []Change{{t.ID, fmt.Sprintf("back to pending, attempt %d of %d: %s", t.attempts(), t.maxAttempts(), why)}}
}

func (c *Campaign) cancelUnreachable(now time.Time) []Change {
	var changes []Change
	for moved := true; moved; {
		moved = false
		for i := range c.Tasks {
			t := &c.Tasks[i]
			if t.Status != TaskPending {
				continue
			}
			for _, d := range t.DependsOn {
				if dep := c.Task(d); dep != nil && (dep.Status == TaskFailed || dep.Status == TaskCancelled) {
					t.Status, t.UpdatedAt = TaskCancelled, now
					t.Error = fmt.Sprintf("dependency %s did not complete", d)
					changes = append(changes, Change{t.ID, t.Error})
					moved = true
					break
				}
			}
		}
	}
	return changes
}

// expire cancels pending work once the deadline has passed. Running tasks are
// left to finish and be read.
func (c *Campaign) expire(now time.Time) []Change {
	if c.Status != StatusActive || c.Budget.Deadline == nil || now.Before(*c.Budget.Deadline) {
		return nil
	}
	var changes []Change
	for i := range c.Tasks {
		if t := &c.Tasks[i]; t.Status == TaskPending {
			t.Status, t.Error, t.UpdatedAt = TaskCancelled, "deadline passed", now
			changes = append(changes, Change{t.ID, t.Error})
		}
	}
	return append(changes, c.cancelUnreachable(now)...)
}

func (c *Campaign) rollUp(now time.Time) []Change {
	if c.Status != StatusActive && c.Status != StatusPaused {
		return nil
	}
	all := true
	for _, t := range c.Tasks {
		switch t.Status {
		case TaskPending, TaskRunning:
			return nil
		case TaskCompleted:
		default:
			all = false
		}
	}
	if all {
		c.Status = StatusCompleted
		return []Change{{"", "every task completed; campaign completed"}}
	}
	c.Status = StatusFailed
	return []Change{{"", "no task left to run and not every task completed; campaign failed"}}
}

func (t *Task) activeRun() *RunRef {
	for i := len(t.Runs) - 1; i >= 0; i-- {
		if t.Runs[i].Outcome == "" {
			return &t.Runs[i]
		}
	}
	return nil
}

func (t *Task) attempts() int {
	n := 0
	for _, r := range t.Runs {
		if r.Outcome == OutcomeFailed || r.Outcome == OutcomeLost {
			n++
		}
	}
	return max(n-t.AttemptBase, 0)
}

func (t *Task) maxAttempts() int {
	if t.MaxAttempts > 0 {
		return t.MaxAttempts
	}
	return DefaultMaxAttempts
}
