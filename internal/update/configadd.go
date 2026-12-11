package update

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// tomlBlock is one table of a TOML file as text: its header ("skills.x"),
// the comment lines directly above it, and its body up to the next table.
type tomlBlock struct {
	name string
	text string
}

// tomlBlocks splits TOML text into its tables, keeping the comments written
// right above each header with that table. Text before the first table is
// dropped.
func tomlBlocks(text string) []tomlBlock {
	lines := strings.Split(text, "\n")
	type head struct{ start, line int }
	var heads []head
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "[") {
			continue
		}
		start := i
		for start > 0 && strings.HasPrefix(strings.TrimSpace(lines[start-1]), "#") {
			start--
		}
		heads = append(heads, head{start, i})
	}
	var out []tomlBlock
	for k, h := range heads {
		end := len(lines)
		if k+1 < len(heads) {
			end = heads[k+1].start
		}
		name := strings.Trim(strings.TrimSpace(lines[h.line]), "[]")
		body := strings.TrimRight(strings.Join(lines[h.start:end], "\n"), "\n \t")
		out = append(out, tomlBlock{name: strings.TrimSpace(name), text: body})
	}
	return out
}

// addMissingSkillBlocks appends to cfg the [skills.<name>] tables a fresh init
// writes for each built-in skill in skills that cfg has no table for, set to
// enabled = false, and the template grant each such skill's capabilities
// need when no grant in cfg carries any of them yet. Existing tables are never
// touched, so an existing grant is never widened. It returns the new bytes
// and one line per added table, for the update report.
func addMissingSkillBlocks(cfg, tmpl []byte, skills map[string][]byte) ([]byte, []string, error) {
	var have struct {
		Skills map[string]any `toml:"skills"`
		Grants map[string]struct {
			Capabilities []string `toml:"capabilities"`
		} `toml:"grants"`
	}
	if err := toml.Unmarshal(cfg, &have); err != nil {
		return cfg, nil, fmt.Errorf("diel.toml: %w", err)
	}
	granted := map[string]bool{}
	for _, g := range have.Grants {
		for _, c := range g.Capabilities {
			granted[c] = true
		}
	}
	var shipped struct {
		Grants map[string]struct {
			Capabilities []string `toml:"capabilities"`
		} `toml:"grants"`
	}
	if err := toml.Unmarshal(tmpl, &shipped); err != nil {
		return cfg, nil, fmt.Errorf("template diel.toml: %w", err)
	}
	blocks := tomlBlocks(string(tmpl))
	names := make([]string, 0, len(skills))
	for n := range skills {
		names = append(names, n)
	}
	sort.Strings(names)

	var add []string
	var report []string
	for _, n := range names {
		if _, ok := have.Skills[n]; ok {
			continue
		}
		var own []string
		for _, b := range blocks {
			if b.name == "skills."+n || strings.HasPrefix(b.name, "skills."+n+".") {
				own = append(own, b.text)
			}
		}
		if len(own) == 0 {
			continue // a fresh init writes no table for it either
		}
		for i, t := range own {
			own[i] = disableBlock(t, "skills."+n)
		}
		add = append(add, own...)
		report = append(report, "[skills."+n+"] (disabled)")

		var manifest struct {
			Capabilities []string `toml:"capabilities"`
		}
		_ = toml.Unmarshal(skills[n], &manifest)
		for _, b := range blocks {
			gname, ok := strings.CutPrefix(b.name, "grants.")
			if !ok || strings.Contains(gname, ".") {
				continue
			}
			if _, exists := have.Grants[gname]; exists {
				continue
			}
			g := shipped.Grants[gname]
			needed, carried := false, false
			for _, c := range g.Capabilities {
				for _, want := range manifest.Capabilities {
					if c == want {
						needed = true
						carried = carried || granted[c]
					}
				}
			}
			if !needed || carried {
				continue
			}
			add = append(add, b.text)
			report = append(report, "[grants."+gname+"] (for "+n+")")
			if have.Grants == nil {
				have.Grants = map[string]struct {
					Capabilities []string `toml:"capabilities"`
				}{}
			}
			have.Grants[gname] = g
			for _, c := range g.Capabilities {
				granted[c] = true
			}
		}
	}
	if len(add) == 0 {
		return cfg, nil, nil
	}
	out := bytes.TrimRight(cfg, "\n")
	out = append(out, []byte("\n\n# Added by diel update: built-in skills this version ships, disabled\n# until you enable them, and the grants they need.\n"+strings.Join(add, "\n\n")+"\n")...)
	return out, report, nil
}

// disableBlock sets enabled = false in a skill's main table, adding the key
// when the table has none. Sub-tables (delegate, permissions) are unchanged.
func disableBlock(text, header string) string {
	lines := strings.Split(text, "\n")
	headerAt := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "["+header+"]" {
			headerAt = i
			continue
		}
		if headerAt >= 0 && strings.HasPrefix(t, "enabled") {
			if k, _, ok := strings.Cut(t, "="); ok && strings.TrimSpace(k) == "enabled" {
				lines[i] = "enabled = false"
				return strings.Join(lines, "\n")
			}
		}
	}
	if headerAt < 0 {
		return text
	}
	lines = append(lines[:headerAt+1], append([]string{"enabled = false"}, lines[headerAt+1:]...)...)
	return strings.Join(lines, "\n")
}
