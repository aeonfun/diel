package skill

import "strings"

// ExtractDoNotSection finds the "## Do not" section in a skill's SKILL.md body.
// Returns empty string if no such section exists.
func ExtractDoNotSection(body string) string {
	lines := strings.Split(body, "\n")
	start := -1
	for i, line := range lines {
		title, ok := h2Title(line)
		if ok && strings.EqualFold(title, "do not") {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}
	end := len(lines)
	for i := start; i < len(lines); i++ {
		if _, ok := h2Title(lines[i]); ok {
			end = i
			break
		}
	}
	section := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
	if section == "" {
		return ""
	}
	return "## Do not\n" + section
}

func h2Title(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "##") || strings.HasPrefix(line, "###") {
		return "", false
	}
	rest := strings.TrimPrefix(line, "##")
	if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// SafetyPrompt wraps a "Do not" section into a system prompt prefix.
// Returns empty string if section is empty.
func SafetyPrompt(doNotSection string) string {
	if doNotSection == "" {
		return ""
	}
	return "CRITICAL SAFETY RULES:\n\n" +
		doNotSection + "\n\n" +
		"---\n\n"
}
