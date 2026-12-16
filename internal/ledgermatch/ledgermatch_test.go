package ledgermatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	blobEmpty = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	blobHello = "ce013625030ba8dba906f756967f9e9ca394464a"
)

func writeFile(t *testing.T, root, rel, body string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestGitBlobMatchesGitHashObject(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "empty", "")
	writeFile(t, root, "hello", "hello\n")
	for rel, want := range map[string]string{"empty": blobEmpty, "hello": blobHello} {
		got, err := gitBlob(root, rel)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("gitBlob(%s) = %s, want %s", rel, got, want)
		}
	}
}

func TestGitBlobRejectsPathsOutsideClone(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"/etc/passwd", "../outside", "a/../../outside", ".."} {
		if _, err := gitBlob(root, rel); err == nil {
			t.Fatalf("gitBlob accepted %q", rel)
		}
	}
	if _, err := gitBlob(root, "a..b.go"); err != nil {
		t.Fatalf("a filename containing two dots was rejected: %v", err)
	}
}

func TestMatchStatuses(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "pkg/same.go", "hello\n")
	writeFile(t, root, "pkg/changed.go", "package pkg // edited\n")
	rows := []row{
		{Fingerprint: "fp-rejected-same", Verdict: "rejected", FileBlob: blobHello},
		{Fingerprint: "fp-rejected-changed", Verdict: "rejected", FileBlob: blobEmpty},
		{Fingerprint: "fp-rejected-gone", Verdict: "refuted", FileBlob: blobEmpty},
		{Fingerprint: "fp-confirmed", Verdict: "confirmed"},
		{Fingerprint: "fp-open", Verdict: "needs_validation"},
		{Fingerprint: "fp-plausible", Verdict: "plausible"},
		{Fingerprint: "fp-unknown-verdict", Verdict: "something-new"},
	}
	cands := []Candidate{
		{Fingerprint: "fp-new", File: "pkg/same.go"},
		{Fingerprint: "fp-rejected-same", File: "pkg/same.go"},
		{Fingerprint: "fp-rejected-changed", File: "pkg/changed.go"},
		{Fingerprint: "fp-rejected-gone", File: "pkg/missing.go"},
		{Fingerprint: "fp-rejected-same"},
		{Fingerprint: "fp-confirmed", File: "pkg/same.go"},
		{Fingerprint: "fp-open", File: "pkg/same.go"},
		{Fingerprint: "fp-plausible", File: "pkg/same.go"},
		{Fingerprint: "fp-unknown-verdict", File: "pkg/same.go"},
	}
	hits, err := Match(rows, cands, root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		StatusNew,
		StatusKnownRejected,
		StatusRejectedChanged,
		StatusRejectedChanged,
		StatusRejectedChanged,
		StatusKnownConfirmed,
		StatusKnownOpen,
		StatusKnownOpen,
		StatusNew,
	}
	if len(hits) != len(want) {
		t.Fatalf("got %d hits, want %d", len(hits), len(want))
	}
	for i, h := range hits {
		if h.Index != i || h.Status != want[i] {
			t.Errorf("hit %d = %+v, want status %s", i, h, want[i])
		}
	}
}

func TestMatchNeverDropsACandidate(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "")
	rows := []row{{Fingerprint: "fp", Verdict: "rejected", FileBlob: blobEmpty}}
	hits, err := Match(rows, []Candidate{{Fingerprint: "fp", File: "a.go"}, {Fingerprint: "other", File: "a.go"}}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("a candidate was dropped: %+v", hits)
	}
}

func TestMatchRequiresFingerprint(t *testing.T) {
	if _, err := Match(nil, []Candidate{{File: "a.go"}}, t.TempDir()); err == nil {
		t.Fatal("a candidate without a fingerprint was accepted")
	}
}

const repo = "examplecorp/widget-common"

func ledgerFile(t *testing.T, body string) string {
	t.Helper()
	return writeFile(t, t.TempDir(), "findings-ledger.json", body)
}

func TestRunMatchesOnlyTheRequestedRepo(t *testing.T) {
	clone := t.TempDir()
	writeFile(t, clone, "a.go", "")
	ledger := ledgerFile(t, `[
	  {"fingerprint":"fp","repo":"examplecorp/widget-common","verdict":"rejected","file_blob":"`+blobEmpty+`"},
	  {"fingerprint":"fp","repo":"examplecorp/libwidget","verdict":"confirmed"}
	]`)
	var out, errOut bytes.Buffer
	code := run([]string{"--ledger", ledger, "--repo", repo, "--clone", clone},
		strings.NewReader(`[{"fingerprint":"fp","file":"a.go"}]`), &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"status":"known-rejected"`) {
		t.Fatalf("libwidget row leaked into the widget-common match: %s", out.String())
	}
}

func TestRunMissingLedgerIsEmpty(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"--ledger", filepath.Join(t.TempDir(), "none.json"), "--repo", repo, "--clone", t.TempDir()},
		strings.NewReader(`[{"fingerprint":"fp"}]`), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"status":"new"`) {
		t.Fatalf("exit %d, out %s, err %s", code, out.String(), errOut.String())
	}
}

func TestRunFailsClosed(t *testing.T) {
	clone := t.TempDir()
	good := ledgerFile(t, `[]`)
	cases := map[string]struct {
		args  []string
		stdin string
		setup func() []string
	}{
		"no args":             {args: nil, stdin: `[]`},
		"missing clone":       {args: []string{"--ledger", good, "--repo", repo}, stdin: `[]`},
		"unknown flag":        {args: []string{"--nope", "x"}, stdin: `[]`},
		"bad repo":            {args: []string{"--ledger", good, "--repo", "not a repo", "--clone", clone}, stdin: `[]`},
		"corrupt ledger":      {args: []string{"--ledger", ledgerFile(t, `{not json`), "--repo", repo, "--clone", clone}, stdin: `[]`},
		"candidates not json": {args: []string{"--ledger", good, "--repo", repo, "--clone", clone}, stdin: `{`},
		"traversal candidate": {args: []string{"--ledger", good, "--repo", repo, "--clone", clone}, stdin: `[{"fingerprint":"fp","file":"../x"}]`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run(c.args, strings.NewReader(c.stdin), &out, &errOut); code != 2 {
				t.Fatalf("exit %d, want 2 (stdout %q, stderr %q)", code, out.String(), errOut.String())
			}
		})
	}
}

func TestDuplicateFingerprintPrefersTheStrongestRow(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "")
	cases := []struct {
		name string
		rows []row
		want string
	}{
		{"rejected then confirmed", []row{{Fingerprint: "fp", Verdict: "rejected", FileBlob: blobEmpty}, {Fingerprint: "fp", Verdict: "confirmed"}}, StatusKnownConfirmed},
		{"confirmed then rejected", []row{{Fingerprint: "fp", Verdict: "confirmed"}, {Fingerprint: "fp", Verdict: "rejected", FileBlob: blobEmpty}}, StatusKnownConfirmed},
		{"rejected then open", []row{{Fingerprint: "fp", Verdict: "rejected", FileBlob: blobEmpty}, {Fingerprint: "fp", Verdict: "plausible"}}, StatusKnownOpen},
		{"two rejections, latest matches the file", []row{{Fingerprint: "fp", Verdict: "rejected", FileBlob: blobHello}, {Fingerprint: "fp", Verdict: "rejected", FileBlob: blobEmpty}}, StatusKnownRejected},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hits, err := Match(c.rows, []Candidate{{Fingerprint: "fp", File: "a.go"}}, root)
			if err != nil {
				t.Fatal(err)
			}
			if hits[0].Status != c.want {
				t.Fatalf("status = %s, want %s (verdict %s)", hits[0].Status, c.want, hits[0].Verdict)
			}
		})
	}
}

func runLedger(t *testing.T, ledger, stdin, clone string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run([]string{"--ledger", ledger, "--repo", "acme/GizMo", "--clone", clone}, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunRepoFilterIgnoresCase(t *testing.T) {
	ledger := ledgerFile(t, `[{"fingerprint":"acme/gizmo|xss|a.go|f|x","repo":"ACME/GizMo","verdict":"confirmed"}]`)
	code, out, errOut := runLedger(t, ledger, `[{"fingerprint":"acme/gizmo|xss|a.go|f|x"}]`, t.TempDir())
	if code != 0 || !strings.Contains(out, `"status":"known-confirmed"`) {
		t.Fatalf("exit %d out %s err %s", code, out, errOut)
	}
}

func TestRunKeepsALedgerRowWhoseRepoDoesNotCanonicalize(t *testing.T) {
	ledger := ledgerFile(t, `[{"fingerprint":"fp","repo":"Not A Repo","verdict":"confirmed"}]`)
	var out, errOut bytes.Buffer
	code := run([]string{"--ledger", ledger, "--repo", "owner/name", "--clone", t.TempDir()}, strings.NewReader(`[{"fingerprint":"fp"}]`), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"status":"new"`) {
		t.Fatalf("a row for another repo must not match: exit %d out %s", code, out.String())
	}
	if got := repoKey("Not A Repo"); got != "not a repo" {
		t.Fatalf("repoKey fallback = %q", got)
	}
}

func TestMatchFingerprintIgnoresCaseAndSpaceAndEchoesTheCaller(t *testing.T) {
	rows := []row{{Fingerprint: "acme/gizmo|xss|a.go|f|x", Verdict: "confirmed"}}
	hits, err := Match(rows, []Candidate{{Fingerprint: "  ACME/GizMo|XSS|a.go|f|X "}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if hits[0].Status != StatusKnownConfirmed || hits[0].Fingerprint != "  ACME/GizMo|XSS|a.go|f|X " {
		t.Fatalf("hit = %+v", hits[0])
	}
	upper := []row{{Fingerprint: "ACME/GizMo|xss|a.go|f|x", Verdict: "confirmed"}}
	hits, err = Match(upper, []Candidate{{Fingerprint: "acme/gizmo|xss|a.go|f|x"}}, t.TempDir())
	if err != nil || hits[0].Status != StatusKnownConfirmed {
		t.Fatalf("row-side case drift: %+v %v", hits, err)
	}
}

func TestMatchNonRegularCandidateFilesAreRetriagedNotFatal(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := writeFile(t, t.TempDir(), "secret", "outside\n")
	if err := os.Symlink(outside, filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "ok.go", "")
	rows := []row{{Fingerprint: "a", Verdict: "rejected", FileBlob: blobEmpty}, {Fingerprint: "b", Verdict: "rejected", FileBlob: blobEmpty},
		{Fingerprint: "c", Verdict: "rejected", FileBlob: blobEmpty}, {Fingerprint: "d", Verdict: "rejected", FileBlob: blobEmpty}}
	cands := []Candidate{{Fingerprint: "a", File: "pkg"}, {Fingerprint: "b", File: "link.go"}, {Fingerprint: "c", File: "linkdir/x"}, {Fingerprint: "d", File: "ok.go"}}
	hits, err := Match(rows, cands, root)
	if err != nil {
		t.Fatalf("one non-regular file failed the batch: %v", err)
	}
	for i, want := range []string{StatusRejectedChanged, StatusRejectedChanged, StatusRejectedChanged, StatusKnownRejected} {
		if hits[i].Status != want {
			t.Fatalf("hit %d = %+v, want %s", i, hits[i], want)
		}
	}
	if hits[1].FileBlob != "" {
		t.Fatalf("a symlink target outside the clone was hashed: %+v", hits[1])
	}
}

func TestRunSkipsUnreadableRowsAndSaysSo(t *testing.T) {
	ledger := ledgerFile(t, `["stray", 7, {"fingerprint":"fp","repo":"acme/gizmo","verdict":"confirmed"}, {"fingerprint":"x","repo":"acme/gizmo","verdict":5}]`)
	code, out, errOut := runLedger(t, ledger, `[{"fingerprint":"fp"}]`, t.TempDir())
	if code != 0 || !strings.Contains(out, `"status":"known-confirmed"`) {
		t.Fatalf("exit %d out %s err %s", code, out, errOut)
	}
	if !strings.Contains(errOut, "skipped 3 unreadable or fingerprintless row(s)") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestRunEmptyAndMissingLedgerSayEveryCandidateIsNew(t *testing.T) {
	empty := ledgerFile(t, ``)
	code, out, errOut := runLedger(t, empty, `[{"fingerprint":"fp"}]`, t.TempDir())
	if code != 0 || !strings.Contains(out, `"status":"new"`) || !strings.Contains(errOut, "is empty: every candidate is new") {
		t.Fatalf("empty: exit %d out %s err %s", code, out, errOut)
	}
	code, out, errOut = runLedger(t, filepath.Join(t.TempDir(), "typo.json"), `[{"fingerprint":"fp"}]`, t.TempDir())
	if code != 0 || !strings.Contains(out, `"status":"new"`) || !strings.Contains(errOut, "not found: every candidate is new") {
		t.Fatalf("missing: exit %d out %s err %s", code, out, errOut)
	}
}

func TestRunCountsFingerprintlessRowsAsSkipped(t *testing.T) {
	ledger := ledgerFile(t, `[{"repo":"acme/gizmo","verdict":"confirmed"}, {"fingerprint":"  ","repo":"acme/gizmo","verdict":"rejected"}, {"fingerprint":"fp","repo":"acme/gizmo","verdict":"confirmed"}]`)
	code, out, errOut := runLedger(t, ledger, `[{"fingerprint":"fp"}]`, t.TempDir())
	if code != 0 || !strings.Contains(out, `"status":"known-confirmed"`) {
		t.Fatalf("exit %d out %s err %s", code, out, errOut)
	}
	if !strings.Contains(errOut, "skipped 2 unreadable or fingerprintless row(s)") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestRunRejectsACloneThatIsNotADirectory(t *testing.T) {
	ledger := ledgerFile(t, `[{"fingerprint":"fp","repo":"acme/gizmo","verdict":"rejected","file_blob":"`+blobEmpty+`"}]`)
	file := writeFile(t, t.TempDir(), "afile", "")
	for name, clone := range map[string]string{"missing": filepath.Join(t.TempDir(), "nope"), "file": file} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := runLedger(t, ledger, `[{"fingerprint":"fp","file":"a.go"}]`, clone)
			if code != 2 || out != "" || !strings.Contains(errOut, "--clone") {
				t.Fatalf("exit %d out %q err %q", code, out, errOut)
			}
		})
	}
}

func TestMatchPathThroughAFileIsRetriagedNotFatal(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "")
	rows := []row{{Fingerprint: "a", Verdict: "rejected", FileBlob: blobEmpty}, {Fingerprint: "b", Verdict: "rejected", FileBlob: blobEmpty}}
	hits, err := Match(rows, []Candidate{{Fingerprint: "a", File: "a.go/x"}, {Fingerprint: "b", File: "a.go"}}, root)
	if err != nil {
		t.Fatalf("a path through a file failed the batch: %v", err)
	}
	if hits[0].Status != StatusRejectedChanged || hits[1].Status != StatusKnownRejected {
		t.Fatalf("hits = %+v", hits)
	}
}
