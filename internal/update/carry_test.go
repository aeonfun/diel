package update

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/diel/internal/merge3"
	"github.com/aeonfun/diel/internal/scaffold"
)

func TestRenameLegacyText(t *testing.T) {
	for in, want := range map[string]string{
		"types: [miniaeon-ping]":                                "types: [diel-ping]",
		"run: $MINIAEON_RUN_ID and $MINIAEON_SCAN_DIR":          "run: $DIEL_RUN_ID and $DIEL_SCAN_DIR",
		"# miniaeon:schedule begin":                             "# diel:schedule begin",
		"group: miniaeon-${{ github.ref }}":                     "group: diel-${{ github.ref }}",
		"gh workflow run miniaeon.yml -R aeonfun/miniaeon-acme": "gh workflow run diel.yml -R aeonfun/miniaeon-acme",
		"ENGINE_PIN: aeonfun/miniaeon@9dac9dc":                  "ENGINE_PIN: aeonfun/diel@9dac9dc",
		"name: MiniAeon":                                        "name: Diel",
		"path: ${{ runner.temp }}/miniaeon-bin":                 "path: ${{ runner.temp }}/diel-bin",
		"rm -rf .miniaeon && ./miniaeon run":                    "rm -rf .diel && ./diel run",
		"see miniaeon-secrets.yml":                              "see diel-secrets.yml",
		"clone miniaeon-acme":                                   "clone miniaeon-acme",
	} {
		if got := renameLegacyText(in); got != want {
			t.Errorf("renameLegacyText(%q) = %q, want %q", in, got, want)
		}
	}
}

// oldWorkflow is this build's workflow template as MiniAeon shipped it: the
// same text under the old names.
func oldWorkflow(t *testing.T) string {
	t.Helper()
	b, err := fs.ReadFile(scaffold.Templates(), "workflows-diel.yml")
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer("diel-ping", "miniaeon-ping", "# diel:", "# miniaeon:", "DIEL_", "MINIAEON_", "Diel", "MiniAeon").Replace(string(b))
}

// The operator's edits to the MiniAeon workflow land on the new one, under
// today's names, and a clash with the new template is a conflict.
func TestCarryWorkflow(t *testing.T) {
	old := oldWorkflow(t)
	theirs, _ := fs.ReadFile(scaffold.Templates(), "workflows-diel.yml")
	edited := strings.Replace(old, "    types: [miniaeon-ping]\n", "    types: [miniaeon-ping]\n  # my trigger note: $MINIAEON_SCAN_DIR\n", 1)
	out, clean, err := carryWorkflow(context.Background(), []byte(edited), []byte(old), theirs, "ours", "base", "new")
	if err != nil || !clean {
		t.Fatalf("clean %v err %v", clean, err)
	}
	if !strings.Contains(string(out), "    types: [diel-ping]\n  # my trigger note: $DIEL_SCAN_DIR\n") {
		t.Fatal("edit not carried over")
	}
	if want := strings.Replace(string(theirs), "    types: [diel-ping]\n", "    types: [diel-ping]\n  # my trigger note: $DIEL_SCAN_DIR\n", 1); string(out) != want {
		t.Fatal("the carry-over changed more than the edit")
	}
	// The new template changes the line the operator also changed.
	theirs2 := strings.Replace(string(theirs), "types: [diel-ping]", "types: [diel-ping, diel-wake]", 1)
	edited2 := strings.Replace(old, "types: [miniaeon-ping]", "types: [miniaeon-ping, my-ping]", 1)
	out, clean, err = carryWorkflow(context.Background(), []byte(edited2), []byte(old), []byte(theirs2), "ours", "base", "new")
	if err != nil || clean || !merge3.HasMarkers(out) {
		t.Fatalf("clash: clean %v err %v", clean, err)
	}
}

// The first update after migrate carries the kept MiniAeon workflow's edits
// over to the new workflow (its template read from the base version) and
// removes the kept copy; without that template it adds the new workflow and
// says the copy is left to carry by hand.
func TestApplyCarriesKeptMiniAeonWorkflow(t *testing.T) {
	for _, haveTemplate := range []bool{true, false} {
		f := newFixture(t, false)
		old := oldWorkflow(t)
		if haveTemplate {
			tdir := filepath.Join(f.srcRoot, filepath.FromSlash(scaffold.TemplatesDir))
			write(t, filepath.Join(tdir, "workflows-miniaeon.yml"), old)
			gitT(t, f.srcRoot, "add", "-A")
			gitT(t, f.srcRoot, "commit", "-qm", "old workflow")
			gitT(t, f.srcRoot, "tag", "-f", "v0.1.0")
		}
		wf := ".github/workflows/diel.yml"
		kept := ".github/workflows/miniaeon.yml" + editedSuffix
		if err := os.Remove(filepath.Join(f.ws, filepath.FromSlash(wf))); err != nil {
			t.Fatal(err)
		}
		l, _, _ := ReadLock(f.ws)
		delete(l.Files, wf)
		if err := WriteLock(f.ws, l); err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(old, "    types: [miniaeon-ping]\n", "    types: [miniaeon-ping]\n  # local runner note\n", 1)
		write(t, filepath.Join(f.ws, filepath.FromSlash(kept)), edited)
		gitT(t, f.ws, "add", "-A")
		gitT(t, f.ws, "commit", "-qm", "migrated")

		rep, err := Apply(context.Background(), f.opts(ModeHere))
		if err != nil {
			t.Fatal(err)
		}
		got := read(t, filepath.Join(f.ws, filepath.FromSlash(wf)))
		_, keptErr := os.Stat(filepath.Join(f.ws, filepath.FromSlash(kept)))
		notes := strings.Join(rep.Notes, "\n")
		if haveTemplate {
			if !strings.Contains(got, "    types: [diel-ping]\n  # local runner note\n") || actions(rep)[wf] != merge3.Merged {
				t.Fatalf("not carried over (%s):\n%s", actions(rep)[wf], notes)
			}
			if !os.IsNotExist(keptErr) || actions(rep)[kept] != merge3.Remove {
				t.Fatalf("kept copy still there: %v", keptErr)
			}
			if !strings.Contains(notes, "carried over") {
				t.Fatalf("notes: %s", notes)
			}
		} else {
			if strings.Contains(got, "local runner note") || keptErr != nil || !strings.Contains(notes, "by hand") {
				t.Fatalf("without the template: kept %v notes %s", keptErr, notes)
			}
		}
		if st := gitT(t, f.ws, "status", "--porcelain"); st != "" {
			t.Fatalf("not all committed:\n%s", st)
		}
	}
}

// Migrate keeps an edited MiniAeon workflow next to where it was, under a
// name Actions does not run, and says the update carries it over.
func TestMigrateKeepsEditedWorkflow(t *testing.T) {
	ws := legacyWS(t, true, "")
	p := filepath.Join(ws, ".github", "workflows", "miniaeon.yml")
	edited := read(t, p) + "# my runner\n"
	write(t, p, edited)
	gitT(t, ws, "commit", "-qam", "edit")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, p+editedSuffix); got != edited {
		t.Fatalf("kept copy %q", got)
	}
	if !strings.Contains(strings.Join(rep.Manual, "\n"), "carries any edits over") {
		t.Fatalf("no to-do: %v", rep.Manual)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("not committed:\n%s", st)
	}
	// An unedited one is just removed.
	ws = legacyWS(t, true, "")
	if _, err := Migrate(ws, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".github", "workflows", "miniaeon.yml"+editedSuffix)); !os.IsNotExist(err) {
		t.Fatal("unedited workflow kept")
	}
}

// An edited MiniAeon workflow next to a current diel.yml (an earlier hand
// migration) is kept, but the update does not carry it onto a workflow that
// is already there: migrate and every update after it say so.
func TestKeptWorkflowNextToCurrentIsNoted(t *testing.T) {
	ws := legacyWS(t, true, "")
	p := filepath.Join(ws, ".github", "workflows", "miniaeon.yml")
	write(t, p, read(t, p)+"# my runner\n")
	write(t, filepath.Join(ws, ".github", "workflows", "diel.yml"), "name: Diel\non: push\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "half migrated")
	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	manual := strings.Join(rep.Manual, "\n")
	if !strings.Contains(manual, "already there, so `diel update` does not carry any edits over") || strings.Contains(manual, "carries any edits over") {
		t.Fatalf("to-do: %s", manual)
	}
	if _, err := os.Stat(p + editedSuffix); err != nil {
		t.Fatal(err)
	}

	f := newFixture(t, false)
	kept := ".github/workflows/miniaeon.yml" + editedSuffix
	write(t, filepath.Join(f.ws, filepath.FromSlash(kept)), oldWorkflow(t)+"# my runner\n")
	gitT(t, f.ws, "add", "-A")
	gitT(t, f.ws, "commit", "-qm", "migrated")
	ar, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(ar.Notes, "\n"); !strings.Contains(notes, "still kept as "+kept) || !strings.Contains(notes, "by hand") {
		t.Fatalf("notes: %s", notes)
	}
	if _, err := os.Stat(filepath.Join(f.ws, filepath.FromSlash(kept))); err != nil {
		t.Fatal("kept copy removed without being carried")
	}
}

// Migrate renames the MiniAeon names in the instance's own files (custom
// skills, other workflows) to the ones the engine reads now, leaves
// engine-owned files, memory and pack copies alone, and says the dispatch
// type changed.
func TestMigrateRenamesInstanceRefs(t *testing.T) {
	ws := legacyWS(t, true, "")
	wf := filepath.Join(ws, ".github", "workflows", "miniaeon.yml")
	write(t, wf, read(t, wf)+"on:\n  repository_dispatch:\n    types: [miniaeon-ping]\n")
	custom := filepath.Join(ws, "skills", "vuln-verify", "vv.py")
	write(t, custom, "run = os.environ[\"MINIAEON_RUN_ID\"]\nsubprocess.run([\"gh\", \"workflow\", \"run\", \"miniaeon.yml\", \"-R\", \"aeonfun/miniaeon-acme\"])\n")
	if err := os.Chmod(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(ws, ".github", "workflows", "pinger.yml")
	write(t, other, "env:\n  T: ${{ secrets.MINIAEON_OUTBOUND_KEY }}\nrun: gh api repos/o/r/dispatches -f event_type=miniaeon-ping\n")
	hist := filepath.Join(ws, "memory", "logs", "old.md")
	write(t, hist, "ran with MINIAEON_RUN_ID=1\n")
	runOut := filepath.Join(ws, "output", "vuln-verify", "card.md")
	write(t, runOut, "ran with MINIAEON_RUN_ID=1\n")
	pk := filepath.Join(ws, "packs", "p", "SKILL.md")
	write(t, pk, "uses $MINIAEON_SCAN_DIR\n")
	agentsMD := filepath.Join(ws, "AGENTS.md") // engine-owned (in the lock)
	write(t, agentsMD, read(t, agentsMD)+"$MINIAEON_RUN_ID\n")
	gitT(t, ws, "add", "-A")
	gitT(t, ws, "commit", "-qm", "instance files")

	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, custom); got != "run = os.environ[\"DIEL_RUN_ID\"]\nsubprocess.run([\"gh\", \"workflow\", \"run\", \"diel.yml\", \"-R\", \"aeonfun/miniaeon-acme\"])\n" {
		t.Fatalf("custom skill:\n%s", got)
	}
	if st, _ := os.Stat(custom); st.Mode().Perm()&0o100 == 0 {
		t.Fatal("lost its exec bit")
	}
	if got := read(t, other); !strings.Contains(got, "secrets.DIEL_OUTBOUND_KEY") || !strings.Contains(got, "event_type=diel-ping") {
		t.Fatalf("other workflow:\n%s", got)
	}
	for _, p := range []string{hist, runOut, pk, agentsMD} {
		if !strings.Contains(read(t, p), "MINIAEON_") {
			t.Errorf("%s was rewritten", p)
		}
	}
	steps := strings.Join(rep.Steps, "\n")
	if !strings.Contains(steps, "skills/vuln-verify/vv.py") || !strings.Contains(steps, ".github/workflows/pinger.yml") || strings.Contains(steps, "AGENTS.md") {
		t.Fatalf("steps:\n%s", steps)
	}
	if !strings.Contains(strings.Join(rep.Manual, "\n"), "diel-ping") {
		t.Fatalf("no dispatch type to-do: %v", rep.Manual)
	}
	if st := gitT(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("not committed:\n%s", st)
	}
}

// A workspace in a repo subdirectory: the old workflow at the repo root is
// removed, not renamed back into place, an engine-owned workflow above the
// workspace is left alone, the instance's own workflow there is renamed, and
// nothing else above the workspace is read.
func TestMigrateRenamesInstanceRefsSubdir(t *testing.T) {
	ws := legacyWSIn(t, true, "", "inst")
	root := filepath.Dir(ws)
	wf := filepath.Join(root, ".github", "workflows", "miniaeon.yml")
	write(t, wf, read(t, wf)+"on:\n  repository_dispatch:\n    types: [miniaeon-ping]\n")
	engine := filepath.Join(root, ".github", "workflows", "engine-x.yml")
	write(t, engine, "env:\n  K: ${{ secrets.MINIAEON_X }}\n")
	lockP := filepath.Join(ws, "miniaeon.lock")
	var l Lock
	if err := json.Unmarshal([]byte(read(t, lockP)), &l); err != nil {
		t.Fatal(err)
	}
	l.Files[".github/workflows/miniaeon.yml"] = merge3.Hash([]byte(read(t, wf)))
	l.Files["../.github/workflows/engine-x.yml"] = merge3.Hash([]byte(read(t, engine)))
	raw, _ := json.Marshal(l)
	write(t, lockP, string(raw)+"\n")
	pinger := filepath.Join(root, ".github", "workflows", "pinger.yml")
	write(t, pinger, "run: gh api repos/o/r/dispatches -f event_type=miniaeon-ping\n")
	above := filepath.Join(root, "scripts", "other.sh")
	write(t, above, "echo $MINIAEON_RUN_ID\n")
	gitT(t, root, "add", "-A")
	gitT(t, root, "commit", "-qm", "instance files")

	rep, err := Migrate(ws, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wf); !os.IsNotExist(err) {
		t.Fatalf("old workflow still there (%v):\n%s", err, strings.Join(rep.Steps, "\n"))
	}
	for _, p := range []string{engine, above} {
		if !strings.Contains(read(t, p), "MINIAEON_") {
			t.Errorf("%s was rewritten", p)
		}
	}
	if !strings.Contains(read(t, pinger), "event_type=diel-ping") {
		t.Fatalf("own workflow not renamed:\n%s", read(t, pinger))
	}
	seen := map[string]int{}
	for _, c := range rep.Changed {
		seen[c]++
		if seen[c] > 1 {
			t.Fatalf("%s changed twice: %v", c, rep.Changed)
		}
	}
	if st := gitT(t, root, "status", "--porcelain"); st != "" {
		t.Fatalf("not committed:\n%s", st)
	}
	if found := Legacy(ws, nil); len(found) != 0 {
		t.Fatalf("still legacy: %v", found)
	}
}

// Files git ignores (the launcher's engine checkout, omp's home, logs) are
// not rewritten: the change would miss the commit with no copy to go back
// to. Outside git the machine dirs are skipped by name.
func TestMigrateLeavesIgnoredFiles(t *testing.T) {
	for _, inRepo := range []bool{true, false} {
		ws := legacyWS(t, inRepo, "")
		files := []string{".diel-src/internal/update/legacy.go", ".omp/log.jsonl", ".scan/t/x.sh"}
		if inRepo {
			write(t, filepath.Join(ws, ".gitignore"), ".diel-src/\n.omp/\n.scan/\n*.log\n")
			files = append(files, "debug.log", "skills/s/run.log")
		}
		for _, f := range files {
			write(t, filepath.Join(ws, filepath.FromSlash(f)), "MINIAEON_RUN_ID miniaeon.yml\n")
		}
		own := filepath.Join(ws, "skills", "s", "run.sh")
		write(t, own, "echo $MINIAEON_RUN_ID\n")
		if inRepo {
			gitT(t, ws, "add", "-A")
			gitT(t, ws, "commit", "-qm", "files")
		}
		rep, err := Migrate(ws, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if got := read(t, filepath.Join(ws, filepath.FromSlash(f))); got != "MINIAEON_RUN_ID miniaeon.yml\n" {
				t.Errorf("in git %v: %s rewritten to %q", inRepo, f, got)
			}
		}
		if !strings.Contains(read(t, own), "DIEL_RUN_ID") || strings.Contains(read(t, own), "MINIAEON_") {
			t.Errorf("in git %v: own file not renamed: %v", inRepo, rep.Steps)
		}
		if inRepo {
			if st := gitT(t, ws, "status", "--porcelain"); st != "" {
				t.Fatalf("not committed:\n%s", st)
			}
			// Ignored files of the operator's own are listed; ignored dirs are not walked.
			manual := strings.Join(rep.Manual, "\n")
			for _, f := range []string{"debug.log", "skills/s/run.log"} {
				if !strings.Contains(manual, f) {
					t.Errorf("ignored %s with old names not listed: %v", f, rep.Manual)
				}
			}
			if strings.Contains(manual, ".omp/log.jsonl") || strings.Contains(manual, ".diel-src/") {
				t.Errorf("ignored dir contents listed: %v", rep.Manual)
			}
			if !strings.Contains(manual, "left them as they are, but they still use") || strings.Contains(manual, "left it as is") {
				t.Errorf("several ignored files read as one: %v", rep.Manual)
			}
		}
	}
}

// A skill.toml whose tools list only changed order on both sides merges
// without a conflict.
func TestAlignToolsOrder(t *testing.T) {
	ours := []byte("name = \"learning-loop\"\ntools = [\"bash\", \"read\", \"write\", \"web_search\"]\nrisk = \"low\"\n")
	theirs := []byte("name = \"learning-loop\"\ntools = [\"read\", \"write\", \"bash\", \"web_search\"]\nrisk = \"low\"\n")
	got := alignToolsOrder(ours, theirs)
	if string(got) != string(theirs) {
		t.Fatalf("aligned:\n%s", got)
	}
	other := []byte("tools = [\"read\", \"write\"]\n")
	if string(alignToolsOrder(ours, other)) != string(ours) {
		t.Fatal("a different tool set was rewritten")
	}
	base := []byte("name = \"learning-loop\"\ntools = [\"read\", \"bash\", \"web_search\"]\nrisk = \"low\"\n")
	out, clean, err := merge3.File(context.Background(), got, base, theirs, "yours", "base", "new")
	if err != nil || !clean || string(out) != string(theirs) {
		t.Fatalf("merge clean %v err %v:\n%s", clean, err, out)
	}
}

// When the base version cannot be fetched at all (a source token that reads
// only aeonfun/diel, not aeonfun/miniaeon), the note names the likely
// cause and how to retry, not just that the template could not be read.
func TestCarryKeptNamesTokenCause(t *testing.T) {
	t.Setenv("DIEL_SOURCE_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_GLOBAL", "")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("DIEL_GIT_BASE", "file://"+t.TempDir())
	ws := t.TempDir()
	kw := editedWorkflow{old: ".github/workflows/miniaeon.yml", edited: ".github/workflows/miniaeon.yml" + editedSuffix, data: []byte(oldWorkflow(t))}
	theirs := []byte("name: Diel\n")
	base := &baseTree{ws: ws, repos: uniq(DefaultRepo, "aeonfun/miniaeon"), ref: "9dac9dc0000000000000000000000000000000ab"}
	defer base.close()
	r, note, carried, err := carryKept(context.Background(), base, kw, theirs, Display(base.ref), "5280c6b", ".github/workflows/diel.yml")
	if err != nil || carried || r.Action != merge3.Add || string(r.Content) != string(theirs) {
		t.Fatalf("result %v carried %v err %v", r.Action, carried, err)
	}
	for _, want := range []string{"could not be fetched", "the token cannot read aeonfun/miniaeon", "`diel update --to 5280c6b --here` again", "`diel update rollback` first", "`diel update abort` first", "by hand"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note lacks %q:\n%s", want, note)
		}
	}
	// Fetched, but the template is not in it: no token guess.
	fetched := &baseTree{ws: ws, done: true, m: map[string][]byte{}}
	_, note, _, _ = carryKept(context.Background(), fetched, kw, theirs, "v0.1.0", "v0.2.0", ".github/workflows/diel.yml")
	if strings.Contains(note, "token") || !strings.Contains(note, "could not be read") {
		t.Fatalf("fetched base: %s", note)
	}
}
