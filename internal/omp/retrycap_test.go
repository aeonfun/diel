package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeStormOMP is an omp stand-in on a provider that answers every request
// with a 429: it opens a retry saga and keeps retrying until it is killed.
const fakeStormOMP = `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
echo '{"type":"session","id":"s1"}'
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 Too Many Requests: rate limit exceeded","content":[]}}'
i=1
while :; do
  echo '{"type":"auto_retry_start","attempt":'$i',"maxAttempts":99,"delayMs":200,"errorMessage":"429 Too Many Requests: rate limit exceeded"}'
  i=$((i+1))
  sleep 0.2
done
`

// A 429 storm used to keep omp retrying to --max-time, which is all that is
// left of the run's shared deadline, so the cascade never had time to try
// another provider. With a retry cap the attempt ends soon after the cap, as
// rate_limited, with most of the budget unspent.
func TestExecRetryCapEndsA429Storm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	isolateOMPResolution(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "omp")
	if err := os.WriteFile(bin, []byte(fakeStormOMP), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := Exec{}.Run(context.Background(), Request{
		Binary: bin, Workspace: dir, Prompt: "x",
		MaxTime:  10 * time.Minute,
		RetryCap: time.Second,
	})
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("the storm ran %s, past the 1s retry cap", took)
	}
	if err == nil || !strings.Contains(err.Error(), retryCapPrefix) {
		t.Fatalf("err = %v, want the retry cap", err)
	}
	if c := Classify(err); c != ClassRateLimited {
		t.Fatalf("classified %q, want rate_limited (%v)", c, err)
	}
	if res.RetryBlip {
		t.Fatal("a capped storm is a sustained pattern, not a blip")
	}
}

// One retried 429 at the very end of a slow run is labeled rate_limited, but
// it is a blip (RetryBlip) the runner does not pause the provider for; two
// retries, or a long provider-requested wait, is sustained.
func TestParseRetryBlip(t *testing.T) {
	isolateOMPResolution(t)
	saga := func(starts ...string) []byte {
		var b strings.Builder
		for _, s := range starts {
			b.WriteString(`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":` + s + `,"errorMessage":"429 Too Many Requests"}` + "\n")
		}
		b.WriteString(`{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","errorMessage":"Deadline exceeded","content":[]}}` + "\n")
		return []byte(b.String())
	}
	for name, tc := range map[string]struct {
		raw  []byte
		blip bool
	}{
		"one short retry":   {saga("2000"), true},
		"two retries":       {saga("2000", "4000"), false},
		"long Retry-After":  {saga("120000"), false},
		"cancelled backoff": {[]byte(`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"429 Too Many Requests"}` + "\n" + `{"type":"auto_retry_end","success":false,"finalError":"Retry cancelled"}` + "\n"), true},
	} {
		res, err := Parse(tc.raw)
		if err == nil || Classify(err) != ClassRateLimited {
			t.Fatalf("%s: err %v (%s), want rate_limited", name, err, Classify(err))
		}
		if res.RetryBlip != tc.blip {
			t.Errorf("%s: RetryBlip = %v, want %v", name, res.RetryBlip, tc.blip)
		}
	}
	if RetryCapFor(10*time.Minute) != 200*time.Second || RetryCapFor(time.Minute) != 30*time.Second || RetryCapFor(0) != 0 {
		t.Fatal("RetryCapFor")
	}
}
