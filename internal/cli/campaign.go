package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/campaign"
	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
)

const campaignUsage = `usage: aeon campaign create <spec.json> [--no-git]
       aeon campaign list
       aeon campaign show <id>
       aeon campaign next <id>
       aeon campaign link <id> <task> <run-id> [--no-git]
       aeon campaign retry <id> <task> [--no-git]
       aeon campaign reconcile <id> [--no-git]
       aeon campaign pause|resume|cancel <id> [--no-git]`

// cmdCampaign manages campaigns: durable objectives made of dependent tasks,
// each linked to the runs that executed it. It records and reconciles state; the
// runs themselves are still started with `aeon run`.
func cmdCampaign(args []string) int {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub := args[0]
	pos, set, err := splitArgs(args[1:], "--no-git")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, campaignUsage)
		return 2
	}
	want := map[string]int{"create": 1, "list": 0, "show": 1, "next": 1, "link": 3, "retry": 2, "reconcile": 1, "pause": 1, "resume": 1, "cancel": 1}
	n, known := want[sub]
	if !known || len(pos) != n || (set["--no-git"] && (sub == "list" || sub == "show" || sub == "next")) {
		fmt.Fprintln(os.Stderr, campaignUsage)
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := campaign.New(cfg.WorkspaceDir)
	switch sub {
	case "list":
		return campaignList(store)
	case "show":
		return campaignShow(store, pos[0])
	case "next":
		return campaignNext(store, pos[0])
	}
	return underRunLock(cfg.WorkspaceDir, "campaign", 1, func() int {
		now := time.Now().UTC()
		var id, msg string
		failed := false
		switch sub {
		case "create":
			c, err := readCampaignSpec(pos[0], now)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if store.Exists(c.ID) {
				fmt.Fprintf(os.Stderr, "campaign %s already exists\n", c.ID)
				return 1
			}
			if err := store.Save(c); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			id, msg = c.ID, "aeon: campaign create "+c.ID
			fmt.Printf("campaign %s created with %d tasks\n", c.ID, len(c.Tasks))
		default:
			id = pos[0]
			c, err := store.Load(id)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			var merr error
			var buf bytes.Buffer
			msg, merr = campaignMutate(cfg.WorkspaceDir, c, sub, pos[1:], now, &buf)
			if merr != nil && sub != "reconcile" {
				fmt.Fprintln(os.Stderr, merr)
				return 1
			}
			// reconcile saves what it settled even when one run record was unreadable
			if err := store.Save(c); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			// what the command did is reported only once it is saved
			os.Stdout.Write(buf.Bytes())
			if merr != nil {
				fmt.Fprintln(os.Stderr, merr)
				failed = true
			}
		}
		code := 0
		if failed {
			code = 1
		}
		if set["--no-git"] {
			return code
		}
		committed, err := (gitpub.Git{}).Commit(cfg.WorkspaceDir, []string{store.Rel(id)}, msg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "commit:", err)
			return 1
		}
		if committed {
			fmt.Println("committed; run `aeon sync` so an Actions runner sees it")
		}
		return code
	})
}

func campaignMutate(workspace string, c *campaign.Campaign, sub string, rest []string, now time.Time, w io.Writer) (string, error) {
	switch sub {
	case "link":
		if !checkpoint.ValidRunID(rest[1]) {
			return "", fmt.Errorf("%q is not a run id", rest[1])
		}
		tk := c.Task(rest[0])
		if tk == nil {
			return "", fmt.Errorf("campaign %s has no task %q", c.ID, rest[0])
		}
		rec, err := ledger.New(workspace).Load(rest[1])
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("run %s has no record in this workspace; link a run that has started", rest[1])
		}
		if err != nil {
			return "", fmt.Errorf("run %s: %w", rest[1], err)
		}
		if rec.Skill != tk.Skill {
			return "", fmt.Errorf("run %s is a %s run, but task %s runs %s", rest[1], rec.Skill, tk.ID, tk.Skill)
		}
		if !rec.CreatedAt.IsZero() && rec.CreatedAt.Before(c.CreatedAt) {
			return "", fmt.Errorf("run %s started %s, before campaign %s was created", rest[1], rec.CreatedAt.Format(time.RFC3339), c.ID)
		}
		if err := c.Link(rest[0], rest[1], now); err != nil {
			return "", err
		}
		fmt.Fprintf(w, "task %s is running as %s\n", rest[0], rest[1])
		return fmt.Sprintf("aeon: campaign %s link %s", c.ID, rest[0]), nil
	case "retry":
		if err := c.Retry(rest[0], now); err != nil {
			return "", err
		}
		fmt.Fprintf(w, "task %s is pending again with its attempts renewed; campaign %s is %s\n", rest[0], c.ID, c.Status)
		return fmt.Sprintf("aeon: campaign %s retry %s", c.ID, rest[0]), nil
	case "reconcile":
		changes, err := c.Reconcile(ledgerLookup(ledger.New(workspace)), now)
		for _, ch := range changes {
			printChange(w, ch)
		}
		if err != nil {
			return "", err
		}
		if len(changes) == 0 {
			fmt.Fprintln(w, "nothing to reconcile")
		}
		return "aeon: campaign " + c.ID + " reconcile", nil
	}
	to := map[string]campaign.Status{"pause": campaign.StatusPaused, "resume": campaign.StatusActive, "cancel": campaign.StatusCancelled}[sub]
	if err := c.SetStatus(to, now); err != nil {
		return "", err
	}
	fmt.Fprintf(w, "campaign %s is %s\n", c.ID, c.Status)
	return "aeon: campaign " + c.ID + " " + sub, nil
}

func printChange(w io.Writer, ch campaign.Change) {
	if ch.Task == "" {
		fmt.Fprintln(w, ch.Detail)
		return
	}
	fmt.Fprintf(w, "%s: %s\n", ch.Task, ch.Detail)
}

// ledgerLookup reads run records by exact id; a missing record is reported as
// absent, anything else unreadable is an error so reconcile never guesses.
func ledgerLookup(store *ledger.Store) campaign.Lookup {
	return func(id string) (campaign.RunState, bool, error) {
		rec, err := store.Load(id)
		if errors.Is(err, os.ErrNotExist) {
			return campaign.RunState{}, false, nil
		}
		if err != nil {
			return campaign.RunState{}, false, fmt.Errorf("run %s: %w", id, err)
		}
		return runState(rec), true, nil
	}
}

// skipsNoAttempt reports whether a failed run's error is one the engine keeps out
// of failure streaks and that running again can clear on its own: a rate limit, a
// paused provider, a spend cap, an interrupt. A dead credential (provider auth:)
// is also a policy skip for the scheduler, but it fails the same way every time
// until someone fixes the key, so here it spends an attempt and the task ends
// failed, visibly, instead of looping.
func skipsNoAttempt(errText string) bool {
	return ledger.IsPolicySkip(errText) && !strings.HasPrefix(errText, "provider auth:")
}

func runState(rec *ledger.Record) campaign.RunState {
	switch rec.Status {
	case ledger.StatusCompleted:
		ok := rec.Succeeded()
		return campaign.RunState{Terminal: true, Succeeded: ok, Skill: rec.Skill, PolicySkip: !ok && skipsNoAttempt(rec.Error), Err: rec.Error}
	case ledger.StatusLost:
		return campaign.RunState{Terminal: true, Lost: true, Skill: rec.Skill, Err: rec.Error}
	case ledger.StatusPartial:
		return campaign.RunState{Terminal: true, Partial: true, Skill: rec.Skill, Err: rec.Error}
	}
	return campaign.RunState{}
}

func readCampaignSpec(path string, now time.Time) (*campaign.Campaign, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c campaign.Campaign
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: more than one JSON value", path)
	}
	if c.Status != "" || c.Version != 0 || !c.CreatedAt.IsZero() {
		return nil, fmt.Errorf("%s: a spec must not set version, status or timestamps", path)
	}
	for _, tk := range c.Tasks {
		if tk.Status != "" || len(tk.Runs) > 0 || tk.Error != "" {
			return nil, fmt.Errorf("%s: task %s must not set status, runs or error", path, tk.ID)
		}
		if tk.Model != "" && !runner.ValidModelOverride(tk.Model) {
			return nil, fmt.Errorf("%s: task %s model %q is not a provider/model selector", path, tk.ID, tk.Model)
		}
	}
	c.Normalize(now)
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func campaignList(store *campaign.Store) int {
	cs, bad, err := store.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(cs) == 0 && len(bad) == 0 {
		fmt.Println("no campaigns")
		return 0
	}
	for _, c := range cs {
		done := 0
		for _, t := range c.Tasks {
			if t.Status == campaign.TaskCompleted {
				done++
			}
		}
		fmt.Printf("%-24s %-10s %d/%d tasks  %s\n", c.ID, c.Status, done, len(c.Tasks), c.Title)
	}
	for _, b := range bad {
		fmt.Fprintln(os.Stderr, "unreadable:", b)
	}
	if len(bad) > 0 {
		return 1
	}
	return 0
}

func campaignShow(store *campaign.Store, id string) int {
	c, err := store.Load(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s  %s\n", c.ID, c.Status)
	fmt.Printf("objective: %s\n", c.Objective)
	if c.Scope != "" {
		fmt.Printf("scope: %s\n", c.Scope)
	}
	for _, tg := range c.Targets {
		fmt.Printf("target: %s %s\n", tg.Repo, tg.Ref)
	}
	fmt.Printf("budget: max_concurrent=%d", c.Budget.MaxConcurrent)
	if c.Budget.Deadline != nil {
		fmt.Printf(" deadline=%s", c.Budget.Deadline.Format(time.RFC3339))
	}
	fmt.Println()
	for _, t := range c.Tasks {
		line := fmt.Sprintf("  %-20s %-10s %s", t.ID, t.Status, t.Skill)
		if t.Var != "" {
			line += " " + t.Var
		}
		if t.Model != "" {
			line += " [" + t.Model + "]"
		}
		if len(t.DependsOn) > 0 {
			line += "  after " + strings.Join(t.DependsOn, ",")
		}
		fmt.Println(line)
		for _, r := range t.Runs {
			out := r.Outcome
			if out == "" {
				out = "open"
			}
			fmt.Printf("      run %s (%s)\n", r.RunID, out)
		}
		if t.Error != "" {
			fmt.Printf("      error: %s\n", t.Error)
		}
	}
	return 0
}

func campaignNext(store *campaign.Store, id string) int {
	c, err := store.Load(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ready := c.Ready(time.Now().UTC())
	if len(ready) == 0 {
		fmt.Println("no task is ready")
		return 0
	}
	for _, t := range ready {
		cmd := "aeon run " + t.Skill
		if t.Var != "" {
			cmd += " --var " + shellQuote(t.Var)
		}
		if t.Model != "" {
			cmd += " --model " + shellQuote(t.Model)
		}
		fmt.Printf("%s: %s\n", t.ID, cmd)
	}
	return 0
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
