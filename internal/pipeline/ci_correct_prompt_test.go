package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	ciCorrectHumanFeedback = "Ajuste o golden para o novo markup."
	ciCorrectDecision      = "DECISION: FIX_TEST"
	ciFeedbackPlaceholder  = "{{." + "CI" + "Feedback}}"
)

func ciCorrectDeliveryFeedback(t *testing.T, cfgRunsDir, runID string) {
	t.Helper()
	dir := filepath.Join(cfgRunsDir, runID, "feedback")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "# Decisão humana — correção de CI\n\n" + ciCorrectDecision + "\n\n" + ciCorrectHumanFeedback + "\n"
	if err := os.WriteFile(filepath.Join(dir, "delivery.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCICorrectPromptIncludesHumanFeedback(t *testing.T) {
	t.Parallel()
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	run := &RunState{
		ID:       "run-ci-feedback",
		Task:     *task,
		Stage:    "deliver",
		Worktree: t.TempDir(),
	}
	ciCorrectDeliveryFeedback(t, cfg.RunsDir(), run.ID)

	prompt, err := p.renderPrompt(run, "ci-correct", p.promptData(run))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, ciCorrectHumanFeedback) {
		t.Fatalf("prompt não contém o feedback humano:\n%s", prompt)
	}
	if !strings.Contains(prompt, ciCorrectDecision) {
		t.Fatalf("prompt não contém a decisão humana:\n%s", prompt)
	}
	if strings.Contains(prompt, ciFeedbackPlaceholder) {
		t.Fatalf("prompt contém placeholder não renderizado:\n%s", prompt)
	}
}

func TestCICorrectPromptWithoutHumanFeedback(t *testing.T) {
	t.Parallel()
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	run := &RunState{
		ID:       "run-ci-no-feedback",
		Task:     *task,
		Stage:    "deliver",
		Worktree: t.TempDir(),
	}

	prompt, err := p.renderPrompt(run, "ci-correct", p.promptData(run))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, ciCorrectHumanFeedback) {
		t.Fatalf("prompt não deveria conter o feedback humano:\n%s", prompt)
	}
	if strings.Contains(prompt, "Feedback humano desta rodada:") {
		t.Fatalf("prompt não deveria emitir o rótulo de feedback vazio:\n%s", prompt)
	}
	if strings.Contains(prompt, ciFeedbackPlaceholder) {
		t.Fatalf("prompt contém placeholder não renderizado:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Sua função é diagnosticar a falha de CI") {
		t.Fatalf("prompt parece inválido:\n%s", prompt)
	}
}
