package skill

import (
	"os"
	"strings"

	"github.com/aeonfun/aeon-next/internal/omp"
)

var blockedSecrets = map[string]bool{
	"TELEGRAM_BOT_TOKEN":    true,
	"TELEGRAM_CHAT_ID":      true,
	"TELEGRAM_APPROVER_IDS": true,
	"SLACK_WEBHOOK_URL":     true,
}

func ParseSecret(decl string) (name string, optional bool) {
	decl = strings.TrimSpace(decl)
	optional = strings.HasSuffix(decl, "?")
	name = strings.TrimSuffix(decl, "?")
	return name, optional
}

func ValidSecretName(name string) bool {
	if len(name) < 3 || len(name) > 64 {
		return false
	}
	for i, c := range name {
		switch {
		case c >= 'A' && c <= 'Z':
		case i > 0 && ((c >= '0' && c <= '9') || c == '_'):
		default:
			return false
		}
	}
	return true
}

// SecretEnv maps skill.toml secrets= declarations onto the parent env.
// Optional names end with "?". Channel secrets and the other reserved env
// names (omp.ReservedEnvName) are never returned, set or not.
func SecretEnv(declared []string) (extra []string, missingRequired []string) {
	seen := map[string]bool{}
	for _, d := range declared {
		name, optional := ParseSecret(d)
		if !ValidSecretName(name) || blockedSecrets[name] || omp.ReservedEnvName(name) || seen[name] {
			continue
		}
		seen[name] = true
		if os.Getenv(name) != "" {
			extra = append(extra, name)
			continue
		}
		if !optional {
			missingRequired = append(missingRequired, name)
		}
	}
	return extra, missingRequired
}

// ReservedSecrets lists, in order and once each, the names in a skill.toml
// secrets= list that are reserved env names (omp.ReservedEnvName): the engine
// never maps them into a run or the workflow. Channel keys are left out, since
// their channel delivers them.
func ReservedSecrets(declared []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range declared {
		name, _ := ParseSecret(d)
		if !ValidSecretName(name) || blockedSecrets[name] || seen[name] || !omp.ReservedEnvName(name) {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ReservedSecretsWarning is the doctor and pack message for a skill whose
// secrets list names reserved env names.
func ReservedSecretsWarning(skill string, names []string) string {
	return "skill " + skill + " lists reserved env names " + strings.Join(names, ", ") +
		" in secrets; the engine never maps them into a run or the workflow, since they would override what the shell, the runner, git or the engine itself reads (an unset one maps as an empty value). Give the secret its own name (e.g. " +
		strings.ToUpper(strings.ReplaceAll(skill, "-", "_")) + "_" + names[0] + ") or drop it."
}
