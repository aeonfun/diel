package config

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/pelletier/go-toml/v2"
)

// Migration rewrites aeon.toml text from version From to From+1. It edits the
// text rather than re-encoding the parsed config, so the operator's comments,
// order and spacing survive; Migrate bumps the version line itself.
type Migration struct {
	From  int
	Name  string
	Apply func(text string) (string, error)
}

// Migrations are applied in order by `aeon update`. Version 1 is the first
// format, so there are none yet; a change that needs one bumps Version and adds
// its step here, and the update that brings the new engine runs it.
var Migrations []Migration

// VersionError explains an aeon.toml whose version this engine does not read.
func VersionError(got int) error {
	switch {
	case got > 0 && got < Version:
		return fmt.Errorf("aeon.toml is version %d and this engine reads version %d: run `aeon update` to migrate it", got, Version)
	case got > Version:
		return fmt.Errorf("aeon.toml is version %d, newer than this engine reads (%d): this engine is older than the workspace, run `aeon update`", got, Version)
	}
	return fmt.Errorf("aeon.toml version: got %d, want %d", got, Version)
}

var versionLine = regexp.MustCompile(`(?m)^version[ \t]*=[ \t]*\d+`)

// setVersion rewrites the top-level version line, the first one before any
// table header; a `version` key inside a table is left alone.
func setVersion(text string, v int) string {
	loc := versionLine.FindStringIndex(text)
	if loc == nil {
		return text
	}
	if h := tableHeader.FindStringIndex(text); h != nil && h[0] < loc[0] {
		return text
	}
	return text[:loc[0]] + "version = " + strconv.Itoa(v) + text[loc[1]:]
}

var tableHeader = regexp.MustCompile(`(?m)^\s*\[`)

// FileVersion reads the version key of raw aeon.toml without validating
// anything else.
func FileVersion(raw []byte) (int, error) {
	var v struct {
		Version int `toml:"version"`
	}
	if err := toml.Unmarshal(raw, &v); err != nil {
		return 0, err
	}
	return v.Version, nil
}

// Migrate brings raw aeon.toml up to Version and names the steps it ran. A file
// already at Version comes back unchanged; one newer than Version is an error.
func Migrate(raw []byte) ([]byte, []string, error) {
	return migrate(raw, Migrations, Version)
}

func migrate(raw []byte, steps []Migration, target int) ([]byte, []string, error) {
	v, err := FileVersion(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("aeon.toml: %w", err)
	}
	if v > target {
		return nil, nil, fmt.Errorf("aeon.toml is version %d, newer than this engine reads (%d)", v, target)
	}
	if v < 1 {
		return nil, nil, fmt.Errorf("aeon.toml has no version line")
	}
	text := string(raw)
	var ran []string
	for v < target {
		var step *Migration
		for i := range steps {
			if steps[i].From == v {
				step = &steps[i]
				break
			}
		}
		if step == nil {
			return nil, nil, fmt.Errorf("no aeon.toml migration from version %d", v)
		}
		out, err := step.Apply(text)
		if err != nil {
			return nil, nil, fmt.Errorf("aeon.toml migration %d (%s): %w", v, step.Name, err)
		}
		v++
		if !versionLine.MatchString(out) {
			return nil, nil, fmt.Errorf("aeon.toml migration %d (%s) dropped the version line", v-1, step.Name)
		}
		text = setVersion(out, v)
		ran = append(ran, step.Name)
	}
	return []byte(text), ran, nil
}
