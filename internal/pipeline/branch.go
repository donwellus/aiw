package pipeline

import (
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/worktree"
)

// RunForBranch associa uma branch a um run registrado. SplitRunBranch é
// apenas estrutural; aqui exigimos que o run exista e que a branch persistida
// seja exatamente a branch informada. Assim uma branch humana feature/foo não
// vira run só pelo sufixo.
func RunForBranch(cfg *config.Config, branch string) (*RunState, bool) {
	if cfg == nil {
		return nil, false
	}
	runID, ok := worktree.SplitRunBranch(branch)
	if !ok {
		return nil, false
	}
	run, err := LoadRun(cfg, runID)
	if err != nil {
		return nil, false
	}
	if run.ID != runID || run.Branch != branch {
		return nil, false
	}
	return run, true
}
