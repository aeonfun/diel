package scannerresult

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateOSV(t *testing.T) {
	clean := []byte(`{"results":[]}`)
	vulnerable := []byte(`{"results":[{"packages":[{"vulnerabilities":[{"id":"GHSA-x"}]}]}]}`)
	for _, tc := range []struct {
		name       string
		exit       int
		stdout     []byte
		wantStatus string
		wantVulns  int
		wantErr    string
	}{
		{"clean", 0, clean, "ran", 0, ""},
		{"findings exit", 1, vulnerable, "ran", 1, ""},
		{"diagnostic prefix", 1, append([]byte("Scanning source...\n"), clean...), "failed", 0, "one complete JSON"},
		{"missing schema", 0, []byte(`{}`), "failed", 0, "missing the results array"},
		{"nonzero clean", 1, clean, "failed", 0, "without any vulnerability"},
		{"unsupported exit", 2, clean, "failed", 0, "unsupported nonzero"},
		{"empty", 0, nil, "failed", 0, "empty stdout"},
		{"no packages, no output", 128, nil, "ran", 0, ""},
		{"no packages, clean JSON", 128, clean, "ran", 0, ""},
		{"no packages with vulnerabilities", 128, vulnerable, "failed", 1, "exit 128"},
		{"no packages, diagnostic prefix", 128, append([]byte("No package sources found\n"), clean...), "failed", 0, "one complete JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ValidateOSV(tc.exit, tc.stdout, []byte("diagnostic"))
			if r.Status != tc.wantStatus || r.Vulnerabilities != tc.wantVulns || !r.DiagnosticPresent {
				t.Fatalf("receipt = %+v", r)
			}
			if wantNoPackages := tc.exit == 128 && tc.wantErr == ""; r.NoPackages != wantNoPackages || (wantNoPackages && !r.OutputValid) {
				t.Fatalf("receipt = %+v, want no_packages=%v", r, wantNoPackages)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("ValidateOSV error = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ValidateOSV error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateSemgrep(t *testing.T) {
	for _, tc := range []struct {
		name, stdout, wantErr string
		exit, findings        int
	}{
		{"clean", `{"results":[]}`, "", 0, 0},
		{"finding", `{"results":[{"check_id":"x"}]}`, "", 0, 1},
		{"diagnostic prefix", "loading\n{\"results\":[]}", "complete JSON", 0, 0},
		{"missing results", `{}`, "missing the results", 0, 0},
		{"nonzero", `{"results":[]}`, "nonzero", 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ValidateSemgrep(tc.exit, []byte(tc.stdout), nil)
			if r.Findings != tc.findings {
				t.Fatalf("findings = %d, want %d", r.Findings, tc.findings)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("ValidateSemgrep error = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ValidateSemgrep error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateTruffleHog(t *testing.T) {
	for _, tc := range []struct {
		name, scanner, stdout, wantErr string
		exit, findings                 int
	}{
		{"clean", "trufflehog_filesystem", "", "", 0, 0},
		{"finding", "trufflehog_git", "{\"DetectorName\":\"x\"}\n", "", 0, 1},
		{"malformed", "trufflehog_git", "not json\n", "malformed JSONL", 0, 0},
		{"secret top-level", "trufflehog_git", "{\"Raw\":\"secret\"}\n", "contains Raw", 0, 0},
		{"secret nested", "trufflehog_git", "{\"ExtraData\":{\"RawV2\":\"secret\"}}\n", "contains Raw", 0, 0},
		{"nonzero", "trufflehog_git", "", "nonzero", 1, 0},
		{"wrong key", "trufflehog", "", "invalid", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ValidateTruffleHog(tc.scanner, tc.exit, []byte(tc.stdout), nil)
			if r.Findings != tc.findings {
				t.Fatalf("findings = %d, want %d", r.Findings, tc.findings)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("ValidateTruffleHog error = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ValidateTruffleHog error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateDeepSec(t *testing.T) {
	for _, tc := range []struct {
		name, stdout, wantErr string
		exit, findings        int
	}{
		{"clean", "[]\n", "", 0, 0},
		{"header lines", "deepsec v1.2.0\nproject: target\n[\n  {\"id\":\"a\"},\n  {\"id\":\"b\"}\n]\n", "", 0, 2},
		{"bracketed header", "[deepsec] exporting\n[{\"id\":\"a\"}]\n", "", 0, 1},
		{"no array", "deepsec v1.2.0\nno project found\n", "complete JSON array", 0, 0},
		{"empty", "", "complete JSON array", 0, 0},
		{"truncated", "deepsec v1.2.0\n[{\"id\":\"a\"}", "complete JSON array", 0, 0},
		{"trailing notice", "[{\"id\":\"a\"}]\nnpm notice New minor version of npm available\n[deepsec] done\n", "", 0, 1},
		{"second array", "[{\"id\":\"a\"}]\n[{\"id\":\"b\"}]\n", "complete JSON array", 0, 0},
		{"second object", "[{\"id\":\"a\"}]\n{\n\"id\": \"b\"}\n", "complete JSON array", 0, 0},
		{"object", "{\"findings\":[]}\n", "complete JSON array", 0, 0},
		{"nonzero", "[]\n", "nonzero", 124, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ValidateDeepSec(tc.exit, []byte(tc.stdout), nil)
			if r.Scanner != "deepsec" || r.Findings != tc.findings || r.OutputValid != (tc.wantErr == "") {
				t.Fatalf("receipt = %+v", r)
			}
			if tc.wantErr == "" && (err != nil || r.Status != "ran") {
				t.Fatalf("ValidateDeepSec = %+v, %v", r, err)
			}
			if tc.wantErr != "" && (err == nil || r.Status != "failed" || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ValidateDeepSec error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestMainDeepSecReceipt(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "deepsec-export.json")
	if err := os.WriteFile(log, []byte("deepsec v1.2.0\n[{\"id\":\"a\"}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log+".stderr", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := Main([]string{"deepsec", "--repo", "acme/repo", "--head-sha", "abc", "--exit-code", "0", "--stdout", log, "--stderr", log + ".stderr"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("Main = %d, stderr %q", code, errOut.String())
	}
	var r Receipt
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("receipt %q: %v", out.String(), err)
	}
	if r != (Receipt{Scanner: "deepsec", Repo: "acme/repo", HeadSHA: "abc", Status: "ran", OutputValid: true, Findings: 1}) {
		t.Fatalf("receipt = %+v", r)
	}
}
