package cli

import (
	"fmt"

	"github.com/donwellus/aiw/internal/config"
)

// reviewMaxDiffBytesSummary descreve o limite efetivo de bytes do diff na
// revisão e sua origem (sem prefixo de status; o comando adiciona via ok).
func reviewMaxDiffBytesSummary(cfg *config.Config) string {
	if cfg != nil && cfg.Defaults.ReviewMaxDiffBytes != nil {
		return fmt.Sprintf("defaults.review_max_diff_bytes: %d (config)", *cfg.Defaults.ReviewMaxDiffBytes)
	}
	return fmt.Sprintf("defaults.review_max_diff_bytes: %d (default)", config.DefaultReviewMaxDiffBytes)
}
