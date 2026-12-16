// Package scannerresult turns external scanner exits into small, durable
// receipts. It validates the whole machine-readable output; it never searches
// backward for a JSON-looking suffix after a scanner emitted diagnostics.
package scannerresult

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const Usage = "<osv|semgrep|trufflehog|deepsec> --repo <owner/repo> --head-sha <sha> --exit-code <n> --stdout <path> --stderr <path> [--scanner <manifest-key>]"

type Receipt struct {
	Scanner           string `json:"scanner"`
	Repo              string `json:"repo"`
	HeadSHA           string `json:"head_sha"`
	Status            string `json:"status"`
	ExitCode          int    `json:"exit_code"`
	OutputValid       bool   `json:"output_valid"`
	Vulnerabilities   int    `json:"vulnerabilities"`
	Findings          int    `json:"findings"`
	DiagnosticPresent bool   `json:"diagnostic_present"`
	NoPackages        bool   `json:"no_packages,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

type osvDocument struct {
	Results []struct {
		Packages []struct {
			Vulnerabilities []json.RawMessage `json:"vulnerabilities"`
		} `json:"packages"`
	} `json:"results"`
}

func ValidateOSV(exitCode int, stdout, stderr []byte) (Receipt, error) {
	r := Receipt{Scanner: "osv_scanner", Status: "failed", ExitCode: exitCode, DiagnosticPresent: len(stderr) > 0}
	if exitCode == 128 && len(bytes.TrimSpace(stdout)) == 0 {
		// osv-scanner uses 128 for "no packages found": a completed scan of a
		// repo without any manifest or lockfile, which may print no JSON.
		r.Status, r.OutputValid, r.NoPackages = "ran", true, true
		return r, nil
	}
	if len(stdout) == 0 {
		r.Reason = "empty stdout"
		return r, errors.New(r.Reason)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(stdout, &envelope); err != nil {
		r.Reason = "stdout is not one complete JSON document"
		return r, fmt.Errorf("%s: %w", r.Reason, err)
	}
	results, ok := envelope["results"]
	if !ok || string(results) == "null" {
		r.Reason = "JSON output is missing the results array"
		return r, errors.New(r.Reason)
	}
	var doc osvDocument
	if err := json.Unmarshal(stdout, &doc); err != nil || doc.Results == nil {
		r.Reason = "JSON output has an invalid results array"
		return r, errors.New(r.Reason)
	}
	r.OutputValid = true
	for _, result := range doc.Results {
		for _, pkg := range result.Packages {
			r.Vulnerabilities += len(pkg.Vulnerabilities)
		}
	}
	switch {
	case exitCode == 0:
		r.Status = "ran"
		return r, nil
	case exitCode == 1 && r.Vulnerabilities > 0:
		// osv-scanner uses 1 for a completed scan that found vulnerabilities.
		// The receipt remains successful but cannot support a clean conclusion.
		r.Status = "ran"
		return r, nil
	case exitCode == 128 && r.Vulnerabilities == 0:
		r.Status, r.NoPackages = "ran", true
		return r, nil
	case exitCode == 1:
		r.Reason = "exit 1 without any vulnerability in the complete JSON output"
	case exitCode == 128:
		r.Reason = "exit 128 (no packages found) with vulnerabilities in the JSON output"
	default:
		r.Reason = fmt.Sprintf("unsupported nonzero exit %d", exitCode)
	}
	return r, errors.New(r.Reason)
}

func ValidateSemgrep(exitCode int, stdout, stderr []byte) (Receipt, error) {
	r := Receipt{Scanner: "semgrep", Status: "failed", ExitCode: exitCode, DiagnosticPresent: len(stderr) > 0}
	if exitCode != 0 {
		r.Reason = fmt.Sprintf("unsupported nonzero exit %d", exitCode)
		return r, errors.New(r.Reason)
	}
	var envelope map[string]json.RawMessage
	if len(stdout) == 0 || json.Unmarshal(stdout, &envelope) != nil {
		r.Reason = "stdout is not one complete JSON document"
		return r, errors.New(r.Reason)
	}
	raw, ok := envelope["results"]
	if !ok || string(raw) == "null" {
		r.Reason = "JSON output is missing the results array"
		return r, errors.New(r.Reason)
	}
	var results []json.RawMessage
	if json.Unmarshal(raw, &results) != nil {
		r.Reason = "JSON output has an invalid results array"
		return r, errors.New(r.Reason)
	}
	r.OutputValid = true
	r.Findings = len(results)
	r.Status = "ran"
	return r, nil
}

func ValidateTruffleHog(scanner string, exitCode int, stdout, stderr []byte) (Receipt, error) {
	r := Receipt{Scanner: scanner, Status: "failed", ExitCode: exitCode, DiagnosticPresent: len(stderr) > 0}
	if scanner != "trufflehog_filesystem" && scanner != "trufflehog_git" {
		r.Reason = "invalid trufflehog scanner key"
		return r, errors.New(r.Reason)
	}
	if exitCode != 0 {
		r.Reason = fmt.Sprintf("unsupported nonzero exit %d", exitCode)
		return r, errors.New(r.Reason)
	}
	for _, line := range strings.Split(string(stdout), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var finding map[string]any
		if err := json.Unmarshal([]byte(line), &finding); err != nil {
			r.Reason = "stdout contains malformed JSONL"
			return r, fmt.Errorf("%s: %w", r.Reason, err)
		}
		if containsSecretField(finding) {
			r.Reason = "sanitized output still contains Raw or RawV2"
			return r, errors.New(r.Reason)
		}
		r.Findings++
	}
	r.OutputValid = true
	r.Status = "ran"
	return r, nil
}

// ValidateDeepSec checks the --log that `diel tool deepsec-bounded` wrote
// for `deepsec export --format json`. deepsec prints header lines before its
// findings, so the log must hold one complete JSON array that starts on a
// line of its own; the first such line, read forward, is the array. deepsec
// and npx may print notices after it (the helper logs stdout and stderr
// together), so plain text after the array is fine, but a second JSON array
// or object there, or no array at all, fails the receipt.
func ValidateDeepSec(exitCode int, stdout, stderr []byte) (Receipt, error) {
	r := Receipt{Scanner: "deepsec", Status: "failed", ExitCode: exitCode, DiagnosticPresent: len(stderr) > 0}
	if exitCode != 0 {
		r.Reason = fmt.Sprintf("unsupported nonzero exit %d", exitCode)
		return r, errors.New(r.Reason)
	}
	offset := 0
	for _, line := range bytes.SplitAfter(stdout, []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimLeft(line, " \t"), []byte("[")) {
			var findings []json.RawMessage
			dec := json.NewDecoder(bytes.NewReader(stdout[offset:]))
			if dec.Decode(&findings) == nil {
				if trailingJSON(stdout[offset+int(dec.InputOffset()):]) {
					break
				}
				r.OutputValid = true
				r.Findings = len(findings)
				r.Status = "ran"
				return r, nil
			}
		}
		offset += len(line)
	}
	r.Reason = "export log does not hold exactly one complete JSON array after the header lines"
	return r, errors.New(r.Reason)
}

// trailingJSON reports whether any line after the export array starts another
// JSON array or object, which would make the export ambiguous.
func trailingJSON(rest []byte) bool {
	for _, line := range bytes.Split(rest, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || (line[0] != '[' && line[0] != '{') {
			continue
		}
		if json.Valid(line) || bytes.Equal(line, []byte("[")) || bytes.Equal(line, []byte("{")) {
			return true
		}
	}
	return false
}

func containsSecretField(v any) bool {
	switch value := v.(type) {
	case map[string]any:
		for key, child := range value {
			if key == "Raw" || key == "RawV2" || containsSecretField(child) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if containsSecretField(child) {
				return true
			}
		}
	}
	return false
}

// Main implements `diel tool scanner-result osv ...`. It always emits the
// receipt JSON, including on validation failure, so the failed attempt remains
// durable evidence when the caller redirects stdout to the run evidence dir.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "osv" && args[0] != "semgrep" && args[0] != "trufflehog" && args[0] != "deepsec") {
		fmt.Fprintf(stderr, "usage: diel tool scanner-result %s\n", Usage)
		return 2
	}
	mode := args[0]
	fs := flag.NewFlagSet("scanner-result "+mode, flag.ContinueOnError)
	fs.SetOutput(stderr)
	exitCode := fs.Int("exit-code", -1, "scanner process exit code")
	stdoutPath := fs.String("stdout", "", "scanner stdout file")
	stderrPath := fs.String("stderr", "", "scanner stderr file")
	repo := fs.String("repo", "", "canonical repository key")
	headSHA := fs.String("head-sha", "", "scanned git commit")
	scanner := fs.String("scanner", "", "manifest scanner key (trufflehog only)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || *exitCode < 0 || *stdoutPath == "" || *stderrPath == "" || strings.TrimSpace(*repo) == "" || strings.TrimSpace(*headSHA) == "" {
		fmt.Fprintf(stderr, "usage: diel tool scanner-result %s\n", Usage)
		return 2
	}
	out, err := os.ReadFile(*stdoutPath)
	if err != nil {
		fmt.Fprintf(stderr, "scanner-result: read stdout: %v\n", err)
		return 2
	}
	errOut, err := os.ReadFile(*stderrPath)
	if err != nil {
		fmt.Fprintf(stderr, "scanner-result: read stderr: %v\n", err)
		return 2
	}
	var receipt Receipt
	var validationErr error
	switch mode {
	case "osv":
		receipt, validationErr = ValidateOSV(*exitCode, out, errOut)
	case "semgrep":
		receipt, validationErr = ValidateSemgrep(*exitCode, out, errOut)
	case "trufflehog":
		receipt, validationErr = ValidateTruffleHog(*scanner, *exitCode, out, errOut)
	case "deepsec":
		receipt, validationErr = ValidateDeepSec(*exitCode, out, errOut)
	}
	receipt.Repo = strings.TrimSpace(*repo)
	receipt.HeadSHA = strings.TrimSpace(*headSHA)
	b, _ := json.Marshal(receipt)
	fmt.Fprintln(stdout, string(b))
	if validationErr != nil {
		fmt.Fprintf(stderr, "scanner-result: %s: %v\n", mode, validationErr)
		return 1
	}
	return 0
}
