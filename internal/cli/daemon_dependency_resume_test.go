package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
)

func TestDaemonOnceAutoResumesPausedDependencyRun(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, _ := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: false\n  interval: 0\n")
	run, taskPath := makePausedTaskRun(t, root, "", "001")
	markTaskDependency(t, taskPath, "999")
	if out, err := executeRoot(t, "--root", root, "resume", run.ID); err != nil {
		t.Fatalf("resume bloqueado deveria retornar sucesso: %v\n%s", err, out)
	}
	cfg, err := loadCLIConfig(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tasks", "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	doneTask := `---
id: 999
title: Dependência concluída
repo: ./demo
---
Concluída.
`
	if err := os.WriteFile(filepath.Join(root, "tasks", "done", "999.md"), []byte(doneTask), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "daemon", "--once", "--control-workers", "1")
	if err != nil {
		t.Fatalf("daemon --once: %v\n%s", err, out)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	resumes := 0
	for _, op := range operations {
		if op.Action == control.ActionResume && op.RunID == run.ID {
			resumes++
		}
	}
	if resumes != 1 {
		t.Fatalf("esperava 1 resume para %s, ops=%+v", run.ID, operations)
	}
	rawEvents, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(rawEvents), runner.ResumeUnblockedEvent) != 1 {
		t.Fatalf("eventos = %s", rawEvents)
	}
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil || len(entries) != 1 {
		t.Fatalf("runs = %+v err=%v", entries, err)
	}
}

func TestWorkDoesNotEnqueueDependencyAutoResume(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, _ := setupCleanupRunProject(t, "auto", "    spec: true\n    plan: false\n", "  enabled: false\n  interval: 0\n")
	run, taskPath := makePausedTaskRun(t, root, "", "001")
	markTaskDependency(t, taskPath, "999")
	if out, err := executeRoot(t, "--root", root, "resume", run.ID); err != nil {
		t.Fatalf("resume bloqueado deveria retornar sucesso: %v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(root, "tasks", "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	doneTask := `---
id: 999
title: Dependência concluída
repo: ./demo
---
Concluída.
`
	if err := os.WriteFile(filepath.Join(root, "tasks", "done", "999.md"), []byte(doneTask), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "work", "--workers", "1")
	if err != nil {
		t.Fatalf("work: %v\n%s", err, out)
	}
	cfg, err := loadCLIConfig(root, "")
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 0 {
		t.Fatalf("work não deveria enfileirar operações: %+v err=%v", operations, err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil || loaded.Status != "paused" {
		t.Fatalf("run = %+v err=%v", loaded, err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	record, found := store.Get("folder", "001")
	if !found || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record não sincronizado: %+v found=%v", record, found)
	}
}
