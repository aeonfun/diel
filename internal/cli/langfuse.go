package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

const langfuseUsage = "usage: aeon langfuse [status] | check | send <run-id> [--force] | sync"

// cmdLangfuse reports and drives the Langfuse trace export: status (on or
// off, and why), check (the keys reach their project), send (export one run
// from disk) and sync (export recent unsent runs). Langfuse keeps a second copy
// of every span sent again, so send refuses a run already sent unless --force.
func cmdLangfuse(args []string) int {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	most := map[string]int{"status": 1, "check": 1, "sync": 1, "send": 3}
	if n, ok := most[sub]; !ok || len(args) > n || (len(args) == 3 && args[2] != "--force") {
		fmt.Fprintln(os.Stderr, langfuseUsage)
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if sub == "status" {
		fmt.Println("langfuse export " + langfuse.Status(cfg))
		if _, ok := langfuse.FromConfig(cfg); ok {
			fmt.Println("content: " + cfg.TelemetryContentFor(""))
		}
		return 0
	}
	c, ok := langfuse.FromConfig(cfg)
	if !ok {
		fmt.Fprintln(os.Stderr, "langfuse export "+langfuse.Status(cfg))
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch sub {
	case "check":
		project, err := c.Check(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "langfuse: %s: %v\n", c.Host, err)
			return 1
		}
		fmt.Printf("ok: %s project %q\n", c.Host, project)
		return 0
	case "send":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, langfuseUsage)
			return 2
		}
		rec, err := ledger.New(cfg.WorkspaceDir).Resolve(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		force := len(args) > 2 && args[2] == "--force"
		if m, ok := langfuse.ReadMarker(cfg.WorkspaceDir, rec.ID); ok && !m.SentAt.IsZero() && !force {
			fmt.Fprintf(os.Stderr, "%s was sent at %s; sending it again shows its steps twice in Langfuse (--force to do it anyway)\n", rec.ID, m.SentAt.Format(time.RFC3339))
			return 1
		}
		if err := c.ExportRun(ctx, cfg.WorkspaceDir, langfuse.LoadRun(cfg, rec)); err != nil {
			fmt.Fprintf(os.Stderr, "langfuse: %s: %v\n", rec.ID, err)
			return 1
		}
		fmt.Printf("sent %s (trace %s)\n", rec.ID, langfuse.TraceID(rec.ID))
		return 0
	case "sync":
		n, err := c.ExportPending(ctx, cfg, time.Now().UTC(), 1000, "")
		fmt.Printf("sent %d run(s)\n", n)
		if err != nil {
			fmt.Fprintf(os.Stderr, "langfuse: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, langfuseUsage)
	return 2
}
