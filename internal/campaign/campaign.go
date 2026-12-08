// Package campaign is the durable record of a long-running objective: the tasks
// that serve it, how they depend on each other, which runs executed them and
// where each stands. It owns state and its legal transitions, not execution:
// runs are still started by the runner, and a campaign only links to the run
// records the ledger already keeps.
package campaign

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/skill"
)

// SchemaVersion is written to every campaign file. A file with a higher
// version was written by a newer engine and is refused rather than rewritten.
const SchemaVersion = 1

const (
	// DefaultMaxAttempts is how many runs a task may spend before it is failed.
	DefaultMaxAttempts = 2
	// DefaultMaxConcurrent caps tasks running at once when a budget names none.
	DefaultMaxConcurrent = 3
	// OrphanGrace is how long a linked run may stay missing from the ledger
	// before reconcile treats it as lost: the record is written by the run
	// itself, so a fresh link legitimately has none yet.
	OrphanGrace = 30 * time.Minute
)

type Status string

const (
	StatusActive    Status = "active"
	StatusPaused    Status = "paused"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

type TaskStatus string

const (
	TaskPending   TaskStatus = "pending"
	TaskRunning   TaskStatus = "running"
	TaskCompleted TaskStatus = "completed"
	TaskFailed    TaskStatus = "failed"
	TaskCancelled TaskStatus = "cancelled"
)

// Run outcomes recorded on a RunRef once reconcile has read the run's record.
const (
	OutcomeCompleted = "completed"
	OutcomeFailed    = "failed"
	OutcomeLost      = "lost"
	// OutcomeSkipped is a run the engine itself kept from running: a rate limit,
	// a paused provider, a spend cap, an interrupt. It is not the task's failure.
	OutcomeSkipped = "skipped"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidID reports whether s is usable as a campaign or task id. Ids are file
// stems and CLI arguments, so they stay lower-case, short and path-safe.
func ValidID(s string) bool { return idRe.MatchString(s) }

// Target is a repository the campaign works on, pinned to a revision so every
// task reads the same tree.
type Target struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref,omitempty"`
}

// Budget bounds a campaign. A zero deadline means none; the concurrency
// default is applied on creation.
type Budget struct {
	MaxConcurrent int        `json:"max_concurrent,omitempty"`
	Deadline      *time.Time `json:"deadline,omitempty"`
}

// RunRef ties a task to one run record in the ledger. Outcome stays empty
// until reconcile has seen the run finish.
type RunRef struct {
	RunID    string    `json:"run_id"`
	LinkedAt time.Time `json:"linked_at"`
	Outcome  string    `json:"outcome,omitempty"`
}

// Task is one bounded unit of work: a skill invocation with an optional model
// request, gated on the tasks it depends on.
type Task struct {
	ID          string     `json:"id"`
	Title       string     `json:"title,omitempty"`
	Skill       string     `json:"skill"`
	Var         string     `json:"var,omitempty"`
	Model       string     `json:"model,omitempty"`
	DependsOn   []string   `json:"depends_on,omitempty"`
	Status      TaskStatus `json:"status"`
	MaxAttempts int        `json:"max_attempts,omitempty"`
	// AttemptBase is how many failed or lost runs a retry has already forgiven,
	// so a retried task gets its full MaxAttempts again.
	AttemptBase int       `json:"attempt_base,omitempty"`
	Runs        []RunRef  `json:"runs,omitempty"`
	Error       string    `json:"error,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Campaign is the unit of persistence: one file per campaign.
type Campaign struct {
	Version   int       `json:"version"`
	ID        string    `json:"id"`
	Title     string    `json:"title,omitempty"`
	Objective string    `json:"objective"`
	Scope     string    `json:"scope,omitempty"`
	Targets   []Target  `json:"targets,omitempty"`
	Status    Status    `json:"status"`
	Budget    Budget    `json:"budget"`
	Tasks     []Task    `json:"tasks"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Normalize fills the defaults a freshly authored campaign leaves out and
// stamps it as new. It does not validate.
func (c *Campaign) Normalize(now time.Time) {
	c.Version = SchemaVersion
	c.Status = StatusActive
	c.CreatedAt, c.UpdatedAt = now, now
	if c.Budget.MaxConcurrent == 0 {
		c.Budget.MaxConcurrent = DefaultMaxConcurrent
	}
	for i := range c.Tasks {
		t := &c.Tasks[i]
		t.Status = TaskPending
		t.UpdatedAt = now
		t.Runs, t.Error = nil, ""
		if t.MaxAttempts == 0 {
			t.MaxAttempts = DefaultMaxAttempts
		}
	}
}

// Validate checks the structure a campaign must have to be run: ids, skills,
// dependencies that exist, and no dependency cycle.
func (c *Campaign) Validate() error {
	if !ValidID(c.ID) {
		return fmt.Errorf("campaign id %q must be 1-64 characters of a-z, 0-9 and hyphens, not starting with a hyphen", c.ID)
	}
	if strings.TrimSpace(c.Objective) == "" {
		return fmt.Errorf("campaign %s has no objective", c.ID)
	}
	switch c.Status {
	case StatusActive, StatusPaused, StatusCompleted, StatusFailed, StatusCancelled:
	default:
		return fmt.Errorf("campaign %s has unknown status %q", c.ID, c.Status)
	}
	if c.Budget.MaxConcurrent < 1 {
		return fmt.Errorf("campaign %s max_concurrent must be at least 1", c.ID)
	}
	for _, tg := range c.Targets {
		if strings.TrimSpace(tg.Repo) == "" {
			return fmt.Errorf("campaign %s has a target with no repo", c.ID)
		}
	}
	if len(c.Tasks) == 0 {
		return fmt.Errorf("campaign %s has no tasks", c.ID)
	}
	byID := map[string]*Task{}
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if !ValidID(t.ID) {
			return fmt.Errorf("task id %q must be 1-64 characters of a-z, 0-9 and hyphens, not starting with a hyphen", t.ID)
		}
		if byID[t.ID] != nil {
			return fmt.Errorf("task id %q is used twice", t.ID)
		}
		byID[t.ID] = t
		if !skill.ValidName(t.Skill) {
			return fmt.Errorf("task %s names an invalid skill %q", t.ID, t.Skill)
		}
		if t.MaxAttempts < 0 || t.AttemptBase < 0 {
			return fmt.Errorf("task %s max_attempts and attempt_base must not be negative", t.ID)
		}
		switch t.Status {
		case TaskPending, TaskRunning, TaskCompleted, TaskFailed, TaskCancelled:
		default:
			return fmt.Errorf("task %s has unknown status %q", t.ID, t.Status)
		}
		open := 0
		for _, r := range t.Runs {
			if r.Outcome == "" {
				open++
			}
		}
		// a running task has exactly one open run; a cancelled one may keep the run it
		// had when it was cancelled, so it can still be read; any other has none
		okOpen := open == 0 || open == 1 && (t.Status == TaskRunning || t.Status == TaskCancelled)
		if t.Status == TaskRunning && open != 1 || !okOpen {
			return fmt.Errorf("task %s is %s with %d open runs: a running task has exactly one, a cancelled one at most one, any other none", t.ID, t.Status, open)
		}
		if strings.ContainsAny(t.Var, "\r\n") {
			return fmt.Errorf("task %s var must be a single line", t.ID)
		}
	}
	for i := range c.Tasks {
		t := &c.Tasks[i]
		seen := map[string]bool{}
		for _, d := range t.DependsOn {
			if d == t.ID {
				return fmt.Errorf("task %s depends on itself", t.ID)
			}
			if byID[d] == nil {
				return fmt.Errorf("task %s depends on unknown task %q", t.ID, d)
			}
			if seen[d] {
				return fmt.Errorf("task %s lists dependency %q twice", t.ID, d)
			}
			seen[d] = true
		}
	}
	return c.checkAcyclic()
}

// checkAcyclic runs Kahn's algorithm over the dependency edges.
func (c *Campaign) checkAcyclic() error {
	indeg := map[string]int{}
	dependents := map[string][]string{}
	for _, t := range c.Tasks {
		indeg[t.ID] += 0
		for _, d := range t.DependsOn {
			indeg[t.ID]++
			dependents[d] = append(dependents[d], t.ID)
		}
	}
	var queue []string
	for _, t := range c.Tasks {
		if indeg[t.ID] == 0 {
			queue = append(queue, t.ID)
		}
	}
	done := 0
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		done++
		for _, n := range dependents[id] {
			if indeg[n]--; indeg[n] == 0 {
				queue = append(queue, n)
			}
		}
	}
	if done == len(c.Tasks) {
		return nil
	}
	var stuck []string
	for _, t := range c.Tasks {
		if indeg[t.ID] > 0 {
			stuck = append(stuck, t.ID)
		}
	}
	sort.Strings(stuck)
	return fmt.Errorf("tasks form a dependency cycle: %s", strings.Join(stuck, ", "))
}

// Task returns the task with id, or nil.
func (c *Campaign) Task(id string) *Task {
	for i := range c.Tasks {
		if c.Tasks[i].ID == id {
			return &c.Tasks[i]
		}
	}
	return nil
}

func (c *Campaign) running() int {
	n := 0
	for _, t := range c.Tasks {
		if t.Status == TaskRunning {
			n++
		}
	}
	return n
}

func (c *Campaign) depsDone(t *Task) bool {
	for _, d := range t.DependsOn {
		if dep := c.Task(d); dep == nil || dep.Status != TaskCompleted {
			return false
		}
	}
	return true
}

// Open reports whether the campaign still accepts work: active and before its
// deadline.
func (c *Campaign) Open(now time.Time) bool {
	if c.Status != StatusActive {
		return false
	}
	return c.Budget.Deadline == nil || now.Before(*c.Budget.Deadline)
}

// cannotStart says which one condition keeps t from starting, or nil.
func (c *Campaign) cannotStart(t *Task, now time.Time) error {
	switch {
	case c.Status != StatusActive:
		return fmt.Errorf("campaign %s is %s, not active", c.ID, c.Status)
	case c.Budget.Deadline != nil && !now.Before(*c.Budget.Deadline):
		return fmt.Errorf("campaign %s is past its deadline", c.ID)
	case t.Status != TaskPending:
		return fmt.Errorf("task %s is %s, not pending", t.ID, t.Status)
	case !c.depsDone(t):
		return fmt.Errorf("task %s waits for %s", t.ID, strings.Join(c.unfinishedDeps(t), ", "))
	case c.running() >= c.Budget.MaxConcurrent:
		return fmt.Errorf("campaign %s already has %d running, its limit", c.ID, c.running())
	}
	return nil
}

func (c *Campaign) unfinishedDeps(t *Task) []string {
	var out []string
	for _, d := range t.DependsOn {
		if dep := c.Task(d); dep == nil || dep.Status != TaskCompleted {
			out = append(out, d)
		}
	}
	return out
}

// Retry puts a failed task back to pending with its attempts renewed, together
// with every task cancelled behind it, and reopens a failed campaign. It is the
// operator's way out of a task that failed for a reason they have since fixed.
func (c *Campaign) Retry(id string, now time.Time) error {
	t := c.Task(id)
	if t == nil {
		return fmt.Errorf("campaign %s has no task %q", c.ID, id)
	}
	if t.Status != TaskFailed {
		return fmt.Errorf("task %s is %s: only a failed task can be retried", id, t.Status)
	}
	if c.Status == StatusCompleted || c.Status == StatusCancelled {
		return fmt.Errorf("campaign %s is %s and cannot be reopened", c.ID, c.Status)
	}
	t.AttemptBase = t.attempts() + t.AttemptBase
	t.Status, t.Error, t.UpdatedAt = TaskPending, "", now
	for moved := true; moved; {
		moved = false
		for i := range c.Tasks {
			d := &c.Tasks[i]
			if d.Status != TaskCancelled || !strings.HasPrefix(d.Error, "dependency ") {
				continue
			}
			// back to pending only when nothing it waits on has failed or been cancelled:
			// a task behind two failed tasks stays cancelled until both are retried
			blocked := false
			for _, dep := range d.DependsOn {
				if o := c.Task(dep); o != nil && (o.Status == TaskFailed || o.Status == TaskCancelled) {
					blocked = true
					break
				}
			}
			if !blocked {
				d.Status, d.Error, d.UpdatedAt = TaskPending, "", now
				moved = true
			}
		}
	}
	if c.Status == StatusFailed {
		c.Status = StatusActive
	}
	c.UpdatedAt = now
	return nil
}

// Ready lists the tasks that may start now, in declaration order: pending, every
// dependency completed, and no more than the campaign's concurrency limit
// running or already chosen. It is a pure read.
func (c *Campaign) Ready(now time.Time) []*Task {
	if !c.Open(now) {
		return nil
	}
	room := c.Budget.MaxConcurrent - c.running()
	var out []*Task
	for i := range c.Tasks {
		if room <= 0 {
			break
		}
		t := &c.Tasks[i]
		if t.Status == TaskPending && c.depsDone(t) {
			out = append(out, t)
			room--
		}
	}
	return out
}

// Link records that runID is executing task id and moves the task to running.
// It refuses a task that cannot start and a run already linked anywhere in the
// campaign, so the same work is never attributed twice.
func (c *Campaign) Link(id, runID string, now time.Time) error {
	if runID == "" {
		return fmt.Errorf("run id is empty")
	}
	t := c.Task(id)
	if t == nil {
		return fmt.Errorf("campaign %s has no task %q", c.ID, id)
	}
	for _, o := range c.Tasks {
		for _, r := range o.Runs {
			if r.RunID == runID {
				return fmt.Errorf("run %s is already linked to task %s", runID, o.ID)
			}
		}
	}
	if err := c.cannotStart(t, now); err != nil {
		return err
	}
	t.Status, t.Error = TaskRunning, ""
	t.Runs = append(t.Runs, RunRef{RunID: runID, LinkedAt: now})
	t.UpdatedAt, c.UpdatedAt = now, now
	return nil
}

// SetStatus moves the whole campaign between the states an operator can choose:
// pause, resume, cancel. Cancelling also cancels every task that has not
// finished; a running task keeps its run link so the run can still be read.
func (c *Campaign) SetStatus(to Status, now time.Time) error {
	switch {
	case c.Status == StatusCancelled || c.Status == StatusCompleted || c.Status == StatusFailed:
		return fmt.Errorf("campaign %s is %s and cannot change", c.ID, c.Status)
	case to == StatusPaused && c.Status == StatusActive, to == StatusActive && c.Status == StatusPaused:
	case to == StatusCancelled:
		for i := range c.Tasks {
			if t := &c.Tasks[i]; t.Status == TaskPending || t.Status == TaskRunning {
				t.Status, t.Error, t.UpdatedAt = TaskCancelled, "campaign cancelled", now
			}
		}
	default:
		return fmt.Errorf("campaign %s is %s: cannot go to %s", c.ID, c.Status, to)
	}
	c.Status, c.UpdatedAt = to, now
	return nil
}
