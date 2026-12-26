package pipeline

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderPlanValidatorPromptIncludesMaxAddedLines(t *testing.T) {
	t.Parallel()
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	run := &RunState{
		ID:       "run-plan-validator-limit",
		Task:     *task,
		Repo:     cfg.Root,
		Worktree: filepath.Join(cfg.Root, "demo"),
	}

	limit := 2500
	cfg.Delivery.MaxAddedLines = &limit
	p := New(cfg)
	if got := p.promptData(run).MaxAddedLines; got != 2500 {
		t.Fatalf("MaxAddedLines = %d, esperado 2500", got)
	}
	rendered, err := p.renderPrompt(run, "plan-validator", p.promptData(run))
	if err != nil {
		t.Fatalf("renderPrompt: %v", err)
	}
	if !strings.Contains(rendered, "Limite de linhas adicionadas sem testes (delivery.max_added_lines): 2500") {
		t.Fatalf("prompt sem limite configurado:\n%s", rendered)
	}

	zero := 0
	cfg.Delivery.MaxAddedLines = &zero
	p = New(cfg)
	if got := p.promptData(run).MaxAddedLines; got != 0 {
		t.Fatalf("MaxAddedLines = %d, esperado 0", got)
	}
	rendered, err = p.renderPrompt(run, "plan-validator", p.promptData(run))
	if err != nil {
		t.Fatalf("renderPrompt: %v", err)
	}
	if !strings.Contains(rendered, "Limite de linhas adicionadas sem testes (delivery.max_added_lines): 0") {
		t.Fatalf("prompt sem limite desativado:\n%s", rendered)
	}
	if !strings.Contains(rendered, "0 (desativado)") {
		t.Fatalf("prompt deveria tratar limite 0 como desativado:\n%s", rendered)
	}
}
