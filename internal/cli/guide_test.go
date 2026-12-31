package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func writeGuideCLIConfig(t *testing.T, root string) *config.Config {
	t.Helper()
	content := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
  test_commands: ["true"]
delivery:
  mode: local
  guided_rounds: 2
`
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func seedGuideCLIRun(t *testing.T, cfg *config.Config, id string) {
	t.Helper()
	run := &pipeline.RunState{
		ID:       id,
		Status:   "paused",
		Stage:    "deliver",
		Worktree: filepath.Join(t.TempDir(), "missing-worktree"),
		Task:     source.Task{Source: "folder", ExternalID: "task-" + id, Title: "Guia"},
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds: 1, NoProgress: map[string]int{"A": 1}, PendingDecision: []string{"A"},
		},
		Conflict: &pipeline.ConflictState{Attempts: 1, Files: []string{"a.go"}},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func TestGuideCommandRegisteredAndValidation(t *testing.T) {
	rootCommand := NewRoot()
	cmd, _, err := rootCommand.Find([]string{"guide"})
	if err != nil || cmd == nil || cmd.Name() != "guide" {
		t.Fatalf("guide não registrado: %v", err)
	}

	root := t.TempDir()
	cfg := writeGuideCLIConfig(t, root)
	seedGuideCLIRun(t, cfg, "run-cli-guide")
	runPath := filepath.Join(cfg.RunsDir(), "run-cli-guide", "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--root", root, "guide", "run-cli-guide", "   "},
		{"--root", root, "guide", "run-cli-guide", "x", "--rounds", "0"},
		{"--root", root, "guide", "run-cli-guide", "x", "--rounds", "-1"},
		{"--root", root, "guide", "run-cli-guide", "x", "--rounds", "1.5"},
		{"--root", root, "guide", "run-cli-guide"},
	} {
		if _, err := executeRoot(t, args...); err == nil {
			t.Fatalf("argumentos inválidos aceitos: %v", args)
		}
		after, _ := os.ReadFile(runPath)
		if string(after) != string(before) {
			t.Fatalf("run.json alterado por %v", args)
		}
	}
}

func TestGuideCommandPrintsWarningForDecisionPending(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reason   string
		wantWarn bool
		runID    string
	}{
		{"decisão", pipeline.PendingDecisionReasonDecision, true, "run-cli-guide-decision"},
		{"limite", pipeline.PendingDecisionReasonLimit, false, "run-cli-guide-limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := writeGuideCLIConfig(t, root)
			seedGuideCLIRun(t, cfg, tc.runID)
			run, err := pipeline.LoadRun(cfg, tc.runID)
			if err != nil {
				t.Fatal(err)
			}
			run.ExternalReview.PendingDecisionReasons = map[string]string{"A": tc.reason}
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			out, _ := executeRoot(t, "--root", root, "guide", tc.runID, "oriente", "--rounds", "3")
			if !strings.Contains(out, "rounds=3 origem=informado") {
				t.Fatalf("saída sem confirmação: %s", out)
			}
			if tc.wantWarn {
				if !strings.Contains(out, "atenção: a orientação não destrava itens que exigem aiw_review_decision: A") {
					t.Fatalf("saída sem aviso de decisão: %s", out)
				}
			} else if strings.Contains(out, "aiw_review_decision") {
				t.Fatalf("saída não deveria avisar para item de limite: %s", out)
			}
		})
	}
}

func TestGuideCommandPersistsAndPrintsOrigin(t *testing.T) {
	root := t.TempDir()
	cfg := writeGuideCLIConfig(t, root)
	seedGuideCLIRun(t, cfg, "run-cli-guide-ok")
	// Recomeça sem orientação e sem worktree válida; o resume pode falhar, mas
	// a confirmação e a persistência da orientação devem ocorrer antes.
	out, _ := executeRoot(t, "--root", root, "guide", "run-cli-guide-ok", "oriente o conflito", "--rounds", "3")
	if !strings.Contains(out, "rounds=3 origem=informado") {
		t.Fatalf("saída sem número/origem: %s", out)
	}
	loaded, err := pipeline.LoadRun(cfg, "run-cli-guide-ok")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Guidance == nil || len(loaded.Guidance.History) != 1 {
		t.Fatalf("orientação não persistida: %+v", loaded.Guidance)
	}
	entry := loaded.Guidance.History[0]
	if entry.Rounds != 3 || entry.Origin != "informado" || entry.Channel != "cli" || entry.Text != "oriente o conflito" {
		t.Fatalf("entrada = %+v", entry)
	}
}
