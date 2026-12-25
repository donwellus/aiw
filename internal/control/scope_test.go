package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
)

func TestPrepareRefineSpecPromotesBoundedScope(t *testing.T) {
	cfg, run := refineRun(t, "paused", "requirements", map[string]string{
		"intake": "done", "requirements": "gated", "architect": "gated",
	}, map[string]string{"intake": "approved", "spec": "pending", "plan": "pending"})
	run.Scope = &pipeline.ScopeState{
		Class:  pipeline.ScopeBounded,
		Reason: "ajuste existente",
		Origin: pipeline.ScopeOriginIntake,
		Mode:   pipeline.ScopeModeShortcut,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	preview, err := PreviewRefine(cfg, run.ID, "spec", "Mude o critério de aceite.")
	if err != nil {
		t.Fatal(err)
	}
	if preview.PreviewID == "" {
		t.Fatal("preview sem PreviewID")
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Scope == nil || loaded.Scope.Class != pipeline.ScopeBounded || loaded.Scope.Escalated {
		t.Fatalf("preview mutou scope: %+v", loaded.Scope)
	}
	for _, line := range readRunEvents(t, cfg, run.ID) {
		if strings.Contains(line, `"scope.escalated"`) {
			t.Fatalf("preview emitiu evento: %s", line)
		}
	}

	prepared, result, err := PrepareRefine(cfg, run.ID, "spec", "Mude o critério de aceite.")
	if err != nil {
		t.Fatal(err)
	}
	if result.Stage != "requirements" {
		t.Fatalf("resultado = %+v", result)
	}
	if prepared.Scope == nil || prepared.Scope.Class != pipeline.ScopeArchitectural || !prepared.Scope.Escalated || prepared.Scope.Origin != pipeline.ScopeOriginHuman {
		t.Fatalf("scope promovido = %+v", prepared.Scope)
	}
	if !strings.Contains(prepared.Scope.Reason, "refine") {
		t.Fatalf("motivo = %q", prepared.Scope.Reason)
	}
	reloaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Scope == nil || reloaded.Scope.Class != pipeline.ScopeArchitectural || !reloaded.Scope.Escalated || reloaded.Scope.Origin != pipeline.ScopeOriginHuman {
		t.Fatalf("scope persistido = %+v", reloaded.Scope)
	}
	events := readRunEvents(t, cfg, run.ID)
	var escalated []string
	for _, line := range events {
		if strings.Contains(line, `"scope.escalated"`) {
			escalated = append(escalated, line)
		}
	}
	if len(escalated) != 1 || !strings.Contains(escalated[0], `"origin":"human"`) || !strings.Contains(escalated[0], `"stage":"requirements"`) {
		t.Fatalf("scope.escalated = %v", escalated)
	}
	if _, err := os.Stat(filepath.Join(prepared.Worktree, ".aiw-run", "spec.md")); !os.IsNotExist(err) {
		t.Fatalf("spec.md deveria ser removido: %v", err)
	}
	if prepared.Stages[indexOfStage("requirements")].Status != "pending" || prepared.Stages[indexOfStage("architect")].Status != "pending" {
		t.Fatalf("estágios = %+v", prepared.Stages)
	}
	if prepared.Gates["spec"] != "pending" || prepared.Gates["plan"] != "pending" {
		t.Fatalf("gates = %+v", prepared.Gates)
	}
}

func TestPrepareRefinePlanDoesNotPromoteScope(t *testing.T) {
	cfg, run := refineRun(t, "paused", "architect", map[string]string{
		"intake": "done", "requirements": "done", "architect": "gated",
	}, map[string]string{"intake": "approved", "spec": "approved", "plan": "escalated"})
	run.Scope = &pipeline.ScopeState{
		Class:  pipeline.ScopeBounded,
		Mode:   pipeline.ScopeModeShortcut,
		Origin: pipeline.ScopeOriginIntake,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	prepared, _, err := PrepareRefine(cfg, run.ID, "plan", "Ajuste o plano.")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Scope == nil || prepared.Scope.Class != pipeline.ScopeBounded || prepared.Scope.Escalated {
		t.Fatalf("target=plan não deveria promover: %+v", prepared.Scope)
	}
}

func readRunEvents(t *testing.T, cfg interface{ RunsDir() string }, runID string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
