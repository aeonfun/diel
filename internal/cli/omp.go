package cli

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/aeonfun/aeon-next/internal/omp"
)

// cmdOMP inspects or installs the omp binary a run resolves. Aeon Next's
// behaviour is version-specific, so which omp is used - and whether it matches
// the version this build was written against - is an operator-visible fact, not
// an implementation detail.
func cmdOMP(args []string) int {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	cfg, _ := loadCfg() // omp resolution does not require a workspace
	binary := ""
	if cfg != nil {
		binary = cfg.OMP.Binary
	}

	switch sub {
	case "status":
		r := omp.Inspect(binary)
		fmt.Printf("pinned   %s\n", r.Pinned)
		if r.Skipped != "" {
			fmt.Printf("skipped  %s\n", r.Skipped)
		}
		if r.Path == "" {
			fmt.Println("resolved (none)")
			fmt.Printf("\nomp is not installed. Run: aeon omp setup\n")
			return 1
		}
		fmt.Printf("resolved %s\n", r.Path)
		fmt.Printf("source   %s\n", r.Source)
		if r.Err != nil {
			fmt.Printf("version  unknown (%v)\n", r.Err)
			if r.Source == "env" {
				fmt.Printf("\nruns fail until %s points at a working omp or is unset; no other omp is used.\n", omp.PathEnv)
			}
			return 1
		}
		fmt.Printf("version  %s\n", r.Version)
		if !r.Matches {
			fmt.Printf("\nmismatch: this build is pinned to %s. Run `aeon omp setup` to install it,\nor set %s to choose deliberately.\n", r.Pinned, omp.PathEnv)
			return 1
		}
		return 0
	case "setup":
		prog := newFetchProgress(os.Stderr, stderrIsTerminal())
		path, err := omp.EnsureWith(binary, true, prog.update)
		prog.finish()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// The override is used as found, so name the version it really is.
		r := omp.Inspect(binary)
		if r.Path != path || r.Err != nil {
			fmt.Printf("omp %s ready at %s\n", omp.PinnedVersion, path)
			return 0
		}
		fmt.Printf("omp %s ready at %s\n", r.Version, path)
		if !r.Matches {
			fmt.Fprintf(os.Stderr, "warning: %s points at omp %s, but this build is pinned to %s; unset it and run `aeon omp setup` to use the pinned build\n", omp.PathEnv, r.Version, r.Pinned)
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "usage: aeon omp [status|setup]\n")
		return 2
	}
}

// stderrIsTerminal reports whether a person is watching stderr, so the download
// line can redraw in place instead of filling a log.
var stderrIsTerminal = func() bool {
	fd := os.Stderr.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// fetchProgress prints the omp download as it goes: redrawn in place on a
// terminal, one line every few seconds otherwise. A 200 MB fetch on a slow link
// takes long enough that silence reads as a hang (#548).
type fetchProgress struct {
	w       io.Writer
	tty     bool
	every   time.Duration
	last    time.Time
	printed bool
	now     func() time.Time
}

func newFetchProgress(w io.Writer, tty bool) *fetchProgress {
	every := 5 * time.Second
	if tty {
		every = 250 * time.Millisecond
	}
	return &fetchProgress{w: w, tty: tty, every: every, now: time.Now}
}

func (p *fetchProgress) update(done, total int64) {
	now := p.now()
	if p.printed && now.Sub(p.last) < p.every && done != total {
		return
	}
	p.last, p.printed = now, true
	line := fmt.Sprintf("downloading omp %s: %s", omp.PinnedVersion, mib(done))
	if total > 0 {
		line += fmt.Sprintf(" of %s (%d%%)", mib(total), done*100/total)
	}
	if p.tty {
		fmt.Fprintf(p.w, "\r%s\x1b[K", line)
		return
	}
	fmt.Fprintln(p.w, line)
}

// finish ends the redrawn line so what follows starts on its own.
func (p *fetchProgress) finish() {
	if p.tty && p.printed {
		fmt.Fprintln(p.w)
	}
}

func mib(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }
