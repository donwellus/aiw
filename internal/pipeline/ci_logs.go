package pipeline

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
)

// PersistedCILogCandidates devolve os caminhos candidatos para o log
// persistido de um check de CI, na ordem de precedência: caminho registrado na
// entrada, diretório da run e worktree da run.
func PersistedCILogCandidates(cfg *config.Config, run *RunState, check string, entry CILogState) []string {
	if run == nil {
		return nil
	}
	safe := SanitizeCheckName(check)
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	candidates := []string{
		entry.Path,
		filepath.Join(runDir, "ci-failure-"+safe+".log"),
		filepath.Join(runDir, ParkedArtifactsDirName, "ci-failure-"+safe+".log"),
		filepath.Join(run.Worktree, ".aiw-run", "ci-failure-"+safe+".log"),
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		out = append(out, candidate)
	}
	return out
}

// ReadPersistedCILog lê o primeiro candidato legível de log de CI persistido.
func ReadPersistedCILog(cfg *config.Config, run *RunState, check string, entry CILogState) (string, string, bool) {
	for _, candidate := range PersistedCILogCandidates(cfg, run, check, entry) {
		data, err := os.ReadFile(candidate)
		if err == nil {
			return string(data), candidate, true
		}
	}
	return "", "", false
}
