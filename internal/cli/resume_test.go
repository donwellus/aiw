package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

func makePausedTaskRun(t *testing.T, root, cfgPath, taskID string) (*pipeline.RunState, string) {
	t.Helper()
	taskPath := filepath.Join(root, "tasks", taskID+".md")
	task := `---
id: ` + taskID + `
title: Tarefa ` + taskID + `
repo: ./demo
---
Implemente algo simples para validar o cleanup.
`
	if err := os.WriteFile(taskPath, []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/"+taskID+".md")
	if err != nil {
		t.Fatalf("run %s: %v\n%s", taskID, err, out)
	}
	cfg, err := loadCLIConfig(root, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	run := latestRun(t, cfg)
	if run.Status != "paused" {
		t.Fatalf("run %s status = %s, esperado paused", taskID, run.Status)
	}
	return run, taskPath
}

func loadCLIConfig(root, cfgPath string) (*config.Config, error) {
	return config.Load(root, cfgPath)
}

func markTaskDependency(t *testing.T, taskPath string, dep string) {
	t.Helper()
	data, err := os.ReadFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), "repo: ./demo\n---", "repo: ./demo\ndepends_on:\n  - \""+dep+"\"\n---", 1)
	if updated == string(data) {
		t.Fatalf("frontmatter não alterado:\n%s", data)
	}
	if err := os.WriteFile(taskPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResumeCommandBlockedByDependency(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, _ := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: false\n  interval: 0\n")
	run, taskPath := makePausedTaskRun(t, root, "", "001")
	markTaskDependency(t, taskPath, "999")
	out, err := executeRoot(t, "--root", root, "resume", run.ID)
	if err != nil {
		t.Fatalf("resume bloqueado deveria retornar sucesso: %v\n%s", err, out)
	}
	for _, want := range []string{"bloqueada por dependências", "bloqueada por: #999", "motivo:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("saída sem %q:\n%s", want, out)
		}
	}
	cfg, _ := loadCLIConfig(root, "")
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" {
		t.Fatalf("run alterada: %+v", loaded)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil || !strings.Contains(string(events), "resume.blocked") {
		t.Fatalf("events = %s err=%v", events, err)
	}
}

func TestResumeAllCommandContinuesAfterBlocked(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, _ := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: false\n  interval: 0\n")
	blockedRun, blockedTaskPath := makePausedTaskRun(t, root, "", "001")
	freeRun, _ := makePausedTaskRun(t, root, "", "002")
	markTaskDependency(t, blockedTaskPath, "999")
	out, err := executeRoot(t, "--root", root, "resume", "--all", "--auto")
	if err != nil {
		t.Fatalf("resume --all não deveria falhar por bloqueio: %v\n%s", err, out)
	}
	if !strings.Contains(out, "[001] bloqueada run="+blockedRun.ID) || !strings.Contains(out, "motivo=") {
		t.Fatalf("saída sem bloqueio:\n%s", out)
	}
	if !strings.Contains(out, "[002] ok run="+freeRun.ID) {
		t.Fatalf("run livre não foi retomada:\n%s", out)
	}
	cfg, _ := loadCLIConfig(root, "")
	loaded, err := pipeline.LoadRun(cfg, blockedRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" {
		t.Fatalf("run bloqueada alterada: %+v", loaded)
	}
}
