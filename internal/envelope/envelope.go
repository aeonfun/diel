package envelope

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/skill"
)

type Envelope struct {
	Runtime         string   `json:"runtime"`
	Executor        string   `json:"executor"`
	WorkspaceRoot   string   `json:"workspace_root"`
	SkillRoot       string   `json:"skill_root"`
	MemoryRoot      string   `json:"memory_root"`
	OutputRoot      string   `json:"output_root"`
	StrategyFile    string   `json:"strategy_file"`
	AgentsFile      string   `json:"agents_file"`
	SoulFiles       []string `json:"soul_files"`
	WriteScope      string   `json:"write_scope"`
	Role            string   `json:"role"`
	Risk            string   `json:"risk"`
	Capabilities    []string `json:"capabilities"`
	Granted         []string `json:"granted"`
	MissingGrants   []string `json:"missing_grants"`
	AvailableTools  []string `json:"available_tools"`
	Channels        []string `json:"channels"`
	ReadPaths       []string `json:"read_paths,omitempty"`
	WritePaths      []string `json:"write_paths,omitempty"`
	DelegateSkills  []string `json:"delegate_skills,omitempty"`
	DelegateActions []string `json:"delegate_actions,omitempty"`
	RunID           string   `json:"run_id"`
}

func Build(cfg *config.File, sk *skill.Skill, runID, executor string) Envelope {
	ws := cfg.WorkspaceDir
	var soul []string
	for _, p := range []string{
		filepath.Join(ws, "soul", "SOUL.md"),
		filepath.Join(ws, "soul", "STYLE.md"),
	} {
		if _, err := os.Stat(p); err == nil {
			soul = append(soul, p)
		}
	}
	var ch []string
	if cfg.Channels.Telegram.Enabled {
		ch = append(ch, "telegram")
	}
	if cfg.Channels.Slack.Enabled {
		ch = append(ch, "slack")
	}
	now := time.Now().UTC()
	origin := gitpub.OriginRepo(cfg.WorkspaceDir)
	granted, missing := cfg.GrantStatus(sk.Capabilities, executor, cfg.OMP.Provider, origin, now)
	inst := cfg.Skill(sk.Name)
	return Envelope{
		Runtime:         "aeon",
		Executor:        executor,
		WorkspaceRoot:   ws,
		SkillRoot:       sk.Dir,
		MemoryRoot:      filepath.Join(ws, "memory"),
		OutputRoot:      filepath.Join(ws, "output", sk.Name),
		StrategyFile:    filepath.Join(ws, "STRATEGY.md"),
		AgentsFile:      filepath.Join(ws, "AGENTS.md"),
		SoulFiles:       soul,
		WriteScope:      sk.WriteScope,
		Role:            sk.Role,
		Risk:            sk.Risk,
		Capabilities:    sk.Capabilities,
		Granted:         granted,
		MissingGrants:   missing,
		AvailableTools:  sk.Tools,
		Channels:        ch,
		ReadPaths:       inst.Permissions.Read,
		WritePaths:      inst.Permissions.Write,
		DelegateSkills:  inst.Delegate.Skills,
		DelegateActions: inst.Delegate.Actions,
		RunID:           runID,
	}
}

func (e Envelope) JSON() string {
	b, _ := json.MarshalIndent(e, "", "  ")
	return string(b)
}

// RunRef stands in for the run id everywhere in the system prompt. It is the
// env var omp's child gets the id from, so a shell command can use it as
// written.
//
// The run id is not in the user prompt either. omp 18.8.3 caches the request
// at two points: before its <project-context> system block (tools and omp's
// own prompt) and at the end of the first user message. This prompt is
// appended after the project context, so it is reused across runs only when
// the whole first user message (SKILL.md and the runner's prompt) is
// identical too. Per-run values therefore reach the model through the
// environment ($AEON_RUN_ID, $AEON_SCAN_DIR, $AEON_EVENT_FILE).
const RunRef = "$AEON_RUN_ID"

// AppendSystem renders the system prompt for one skill. Nothing in it may vary
// from run to run (ids, dates, temp paths, ledger tallies): pass allow built
// for RunRef, not the run's own id. The scope check still uses the real list.
func AppendSystem(e Envelope, allow []string) string {
	e.RunID = RunRef
	var b strings.Builder
	b.WriteString("You are executing an Aeon Next skill. Aeon Next is the orchestrator; omp is the agent loop.\n")
	b.WriteString("Write only to the declared write scope. Illegal writes are reverted after you exit.\n")
	b.WriteString("Allowed paths:\n")
	for _, a := range allow {
		b.WriteString("- ")
		b.WriteString(a)
		b.WriteString("\n")
	}
	b.WriteString("Do not call Telegram or Slack. Write a canonical result. Aeon Next delivers channels after the run.\n")
	b.WriteString("If there is nothing to report, write a short silent-success result and stop.\n")
	if len(e.MissingGrants) > 0 {
		b.WriteString("Missing capability grants: ")
		b.WriteString(strings.Join(e.MissingGrants, ", "))
		b.WriteString(". Degrade: do the work without those actions. Do not invent access.\n")
	}
	if e.Role == "verifier" {
		b.WriteString("You are a verifier. You cannot approve your own work. Do not edit skills, config, or global instructions.\n")
	}
	if len(e.DelegateSkills) > 0 {
		b.WriteString("You may delegate to child skills: ")
		b.WriteString(strings.Join(e.DelegateSkills, ", "))
		b.WriteString(". To run one, invoke: aeon delegate <skill> [--var ...]; the parent defaults to this run. The child inherits this strategy and safety context and its run is recorded under this one.\n")
	}
	// Reading the id and the checkpoint tool both need a shell, so a run with
	// no shell is not told about either. Such a run has no use for its own id:
	// the engine writes the run's event record itself.
	if slices.Contains(e.AvailableTools, "bash") {
		b.WriteString("This prompt names this run's id only as " + RunRef + ", so it stays the same across runs. Before writing the id into a file, read it with `echo " + RunRef + "`; never write the variable name itself.\n")
		b.WriteString("For long multi-stage work, after a replay-safe stage is fully complete, you may record it with `aeon tool checkpoint --stage <lowercase-name> --artifact <workspace-relative-file>`. List one or more durable files inside this run's write scope, never secrets. A checkpoint does not authorize replay or broaden scope.\n")
	}
	b.WriteString("Context envelope:\n")
	b.WriteString(e.JSON())
	b.WriteString("\n")
	return b.String()
}
