package runner

import "testing"

func TestReportedRunStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		canonical  string
		wantKind   string
		wantReason string
	}{
		{name: "no marker", canonical: "all done, wrote the file\n", wantKind: "", wantReason: ""},
		{name: "ok sentinel", canonical: "HEARTBEAT_OK", wantKind: "", wantReason: ""},
		{name: "explicit ok", canonical: "done\nAEON_STATUS: ok", wantKind: "ok", wantReason: ""},
		{name: "fail with reason", canonical: "could not write\nAEON_STATUS: fail disk full", wantKind: "fail", wantReason: "disk full"},
		{name: "partial with reason", canonical: "# card\nAEON_STATUS: partial advisory IDs unverified", wantKind: "partial", wantReason: "advisory IDs unverified"},
		{name: "leading bullet and colon stripped", canonical: "- AEON_STATUS: fail: git error", wantKind: "fail", wantReason: "git error"},
		{name: "last line wins over earlier example", canonical: "example: AEON_STATUS: partial foo\nAEON_STATUS: ok", wantKind: "ok", wantReason: ""},
		{name: "case insensitive kind", canonical: "AEON_STATUS: FAIL boom", wantKind: "fail", wantReason: "boom"},
		{name: "not anchored mid-line is ignored", canonical: "the word fail appears but AEON_STATUS is not a line here", wantKind: "", wantReason: ""},
		{name: "quoted prose does not trip", canonical: "finding: the CI reported status: FAILED on the target\ndone", wantKind: "", wantReason: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, reason := reportedRunStatus(tc.canonical)
			if kind != tc.wantKind || reason != tc.wantReason {
				t.Fatalf("reportedRunStatus(%q) = (%q, %q), want (%q, %q)", tc.canonical, kind, reason, tc.wantKind, tc.wantReason)
			}
		})
	}
}
