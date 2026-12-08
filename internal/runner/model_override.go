package runner

import (
	"strings"
	"unicode"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// ValidModelOverride accepts one concrete omp provider/model selector.
func ValidModelOverride(model string) bool {
	provider := auth.SelectorProvider(model)
	if !skill.ValidName(provider) || !strings.Contains(model, "/") {
		return false
	}
	_, name, _ := strings.Cut(model, "/")
	if name == "" {
		return false
	}
	for _, c := range name {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

func requestedProvider(cfg *config.File, model string) string {
	if provider := auth.SelectorProvider(cfg.ResolveModel(model)); provider != "" {
		return provider
	}
	return auth.CanonicalProvider(cfg.OMP.Provider)
}
