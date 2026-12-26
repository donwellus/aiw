package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/telemetry"
)

func TestPlanValidatorSplitPausesWithoutRepeatingArchitect(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: auto\n")
	task.Title += " validator-splits"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("esperava ErrPaused, obtive %v (res=%+v)", err, res)
	}
	if res == nil || res.Status != "paused" {
		t.Fatalf("res = %+v", res)
	}
	message := err.Error()
	for _, want := range []string{"plan-review.md", "depends_on", "start_after", "não cria issues automaticamente", "encerrar/substituir"} {
		if !strings.Contains(message, want) {
			t.Fatalf("mensagem de pausa não contém %q: %s", want, message)
		}
	}

	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" {
		t.Fatalf("run.Status = %q", run.Status)
	}
	if run.Gates["plan"] != "escalated" {
		t.Fatalf("gate plan = %q", run.Gates["plan"])
	}
	if run.Gates["spec"] == "escalated" {
		t.Fatalf("gate spec não deveria ser escalado: %+v", run.Gates)
	}
	architect := run.stage("architect")
	if architect == nil || architect.Status != "gated" {
		t.Fatalf("estágio architect = %+v", architect)
	}

	for _, name := range []string{"plan.md", "plan-review.md"} {
		worktreeData, err := os.ReadFile(filepath.Join(res.Worktree, ".aiw-run", name))
		if err != nil {
			t.Fatalf("lendo %s no worktree: %v", name, err)
		}
		runData, err := os.ReadFile(filepath.Join(cfg.RunsDir(), res.RunID, name))
		if err != nil {
			t.Fatalf("lendo %s na run: %v", name, err)
		}
		if string(worktreeData) != string(runData) {
			t.Fatalf("%s difere entre worktree e run:\nworktree=%s\nrun=%s", name, worktreeData, runData)
		}
		if strings.TrimSpace(string(worktreeData)) == "" {
			t.Fatalf("%s vazio", name)
		}
	}
	review, err := os.ReadFile(filepath.Join(res.Worktree, ".aiw-run", "plan-review.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(review), "DECISION: SPLIT") {
		t.Fatalf("plan-review.md inesperado:\n%s", review)
	}
	plan, err := os.ReadFile(filepath.Join(res.Worktree, ".aiw-run", "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plan), "# Plano (fake)") {
		t.Fatalf("plan.md inesperado:\n%s", plan)
	}

	events := readEvents(t, cfg, res.RunID)
	architectCalls, validatorCalls := 0, 0
	for _, event := range events {
		if event["name"] != "engine.call" {
			continue
		}
		switch event["step"] {
		case "architect":
			architectCalls++
		case "plan-validator":
			validatorCalls++
		}
	}
	if architectCalls != 1 {
		t.Fatalf("chamadas ao architect = %d, esperado 1", architectCalls)
	}
	if validatorCalls != 1 {
		t.Fatalf("chamadas ao plan-validator = %d, esperado 1", validatorCalls)
	}
	if rejected := eventsNamed(events, "validation.rejected"); len(rejected) != 0 {
		t.Fatalf("validation.rejected inesperado: %+v", rejected)
	}

	splitEvents := eventsNamed(events, "plan.split_proposed")
	if len(splitEvents) != 1 {
		t.Fatalf("eventos plan.split_proposed = %+v", splitEvents)
	}
	event := splitEvents[0]
	if event["limit"] != float64(1000) {
		t.Fatalf("limit = %v", event["limit"])
	}
	if event["estimate"] != float64(1800) {
		t.Fatalf("estimate = %v", event["estimate"])
	}
	if event["artifact"] != "plan-review.md" {
		t.Fatalf("artifact = %v", event["artifact"])
	}
	if event["gate"] != "plan" || event["stage"] != "architect" {
		t.Fatalf("gate/stage = %v/%v", event["gate"], event["stage"])
	}
	eventMessage, _ := event["message"].(string)
	for _, want := range []string{"plan-review.md", "depends_on", "start_after", "não cria issues automaticamente"} {
		if !strings.Contains(eventMessage, want) {
			t.Fatalf("mensagem do evento não contém %q: %s", want, eventMessage)
		}
	}
	parts, ok := event["parts"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("parts = %+v", event["parts"])
	}
	first, _ := parts[0].(map[string]any)
	second, _ := parts[1].(map[string]any)
	if first["id"] != "P1" || first["title"] == "" || first["scope"] == "" {
		t.Fatalf("parte 1 = %+v", first)
	}
	if second["id"] != "P2" || second["title"] == "" || second["scope"] == "" {
		t.Fatalf("parte 2 = %+v", second)
	}
	deps, _ := second["depends_on"].([]any)
	if len(deps) != 1 || deps[0] != "P1" {
		t.Fatalf("depends_on da parte 2 = %+v", second["depends_on"])
	}

	if _, err := os.Stat(filepath.Join(root, "tasks", "001.md")); err != nil {
		t.Fatalf("tarefa original deveria permanecer em tasks/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); !os.IsNotExist(err) {
		t.Fatalf("tarefa não deveria ter sido movida para done: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "failed", "001.md")); !os.IsNotExist(err) {
		t.Fatalf("tarefa não deveria ter sido movida para failed: %v", err)
	}
}
