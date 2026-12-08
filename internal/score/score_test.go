package score

import "testing"

func TestParseReport(t *testing.T) {
	r, err := parseReport("here is json\n{\"score\":4,\"correctness\":4}\n")
	if err != nil {
		t.Fatal(err)
	}
	if r.Score != 4 {
		t.Fatalf("%d", r.Score)
	}
}

func TestParseReportRejectsRange(t *testing.T) {
	if _, err := parseReport(`{"score":9}`); err == nil {
		t.Fatal("expected range error")
	}
}
