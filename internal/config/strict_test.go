package config

import (
	"strings"
	"testing"
)

func TestCheckStrict(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string // substring, or "" for valid
	}{
		{"minimal", "version = 1\n", ""},
		{"real-var-key", "version = 1\n[skills.digest]\nvar = \"http caching\"\n", ""},
		// The reported bug: an invented table that parses but is not a config field.
		{"invented-table", "version = 1\n[skills.digest.vars]\nstanding = \"http caching\"\n", "vars"},
		// An unmodeled scalar key is likewise rejected.
		{"unknown-key", "version = 1\ncolor = \"blue\"\n", "color"},
		// Validate still runs: a bad version is caught.
		{"bad-version", "version = 2\n", "version"},
		// Validate still runs: an invalid enum on a real key is caught.
		{"bad-enum", "version = 1\n[skills.digest]\nrisk = \"bogus\"\n", "risk"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckStrict([]byte(c.raw), t.TempDir())
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("want error containing %q, got %v", c.wantErr, err)
			}
		})
	}
}
