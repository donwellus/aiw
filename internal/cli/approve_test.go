package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func readCLIEvents(t *testing.T, root, runID string) []map[string]any {
	t.Helper()
	path := filepath.Join(root, ".aiw", "runs", runID, "events.jsonl")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		events = append(events, entry)
	}
	return events
}

func findCLIEvent(events []map[string]any, name string) map[string]any {
	for _, event := range events {
		if event["name"] == name {
			return event
		}
	}
	return nil
}

func TestApproveGateSize(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-approve-size-cli",
		Task:   source.Task{Source: "folder", ExternalID: "task-cli", Title: "Tarefa"},
		Source: "folder",
		Status: "paused",
		Stage:  "review",
		Gates:  map[string]string{"spec": "approved", "plan": "approved"},
		DeliverySize: &pipeline.DeliverySizeState{
			AddedLines: 1234,
			Limit:      1000,
			Status:     "blocked",
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "approve", run.ID, "size")
	if err != nil {
		t.Fatalf("approve size: %v\n%s", err, out)
	}
	for _, want := range []string{"gate size aprovado na run " + run.ID, "continue com: aiw resume " + run.ID} {
		if !strings.Contains(out, want) {
			t.Fatalf("saída sem %q:\n%s", want, out)
		}
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gates["size"] != "approved" || loaded.Gates["spec"] != "approved" || loaded.Gates["plan"] != "approved" {
		t.Fatalf("gates persistidos = %+v", loaded.Gates)
	}
	events := readCLIEvents(t, root, run.ID)
	gateEvent := findCLIEvent(events, "gate.approved")
	if gateEvent == nil || gateEvent["gate"] != "size" {
		t.Fatalf("gate.approved = %+v", gateEvent)
	}
	sizeEvent := findCLIEvent(events, "delivery_size.approved")
	if sizeEvent == nil || sizeEvent["added_lines"] != float64(1234) || sizeEvent["limit"] != float64(1000) {
		t.Fatalf("delivery_size.approved = %+v", sizeEvent)
	}

	if _, err := executeRoot(t, "--root", root, "approve", run.ID, "bogus"); err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("gate inválido = %v; esperado listar size", err)
	}
	help, err := executeRoot(t, "--root", root, "approve", "--help")
	if err != nil {
		t.Fatalf("approve --help: %v", err)
	}
	if !strings.Contains(help, "size") {
		t.Fatalf("ajuda do approve sem size:\n%s", help)
	}
}

func TestDoctorDeliveryMaxAddedLines(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor default: %v\n%s", err, out)
	}
	if !strings.Contains(out, "delivery.max_added_lines: 1000 (ativo)") {
		t.Fatalf("doctor sem default ativo:\n%s", out)
	}

	configured := strings.Replace(doctorCodebaseConfig, "delivery:\n  mode: local\n", "delivery:\n  mode: local\n  max_added_lines: 2000\n", 1)
	root = writeCLIConfig(t, configured)
	initGitRepo(t, root)
	out, err = executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor 2000: %v\n%s", err, out)
	}
	if !strings.Contains(out, "delivery.max_added_lines: 2000 (ativo)") {
		t.Fatalf("doctor sem valor configurado:\n%s", out)
	}

	disabled := strings.Replace(doctorCodebaseConfig, "delivery:\n  mode: local\n", "delivery:\n  mode: local\n  max_added_lines: 0\n", 1)
	root = writeCLIConfig(t, disabled)
	initGitRepo(t, root)
	out, err = executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor 0: %v\n%s", err, out)
	}
	if !strings.Contains(out, "delivery.max_added_lines: 0 (desativado)") {
		t.Fatalf("doctor sem desativado:\n%s", out)
	}
}

func TestStatusDetailShowsSizeGate(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-status-size",
		Task:   source.Task{Source: "folder", ExternalID: "task-status-size", Title: "Tarefa"},
		Source: "folder",
		Repo:   root,
		Branch: "aiw/status-size",
		Status: "paused",
		Stage:  "review",
		Gates: map[string]string{
			"intake": "pending",
			"spec":   "approved",
			"plan":   "approved",
			"size":   "escalated",
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "status", run.ID)
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if !strings.Contains(out, "size=escalated") {
		t.Fatalf("status sem gate size:\n%s", out)
	}
}

const cliSizeGateConfig = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
  timeout: 1m
  budget_usd: 5
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: ./demo
  test_commands: ["true"]
workspace:
  gates:
    spec: auto
    plan: auto
delivery:
  mode: local
  merge: auto
  require_ci: false
  max_added_lines: 2
`

func setupCLISizeGateProject(t *testing.T) (string, *config.Config) {
	t.Helper()
	root := writeCLIConfig(t, cliSizeGateConfig)
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repo)
	taskPath := filepath.Join(root, "tasks", "001.md")
	if err := os.MkdirAll(filepath.Dir(taskPath), 0o755); err != nil {
		t.Fatal(err)
	}
	task := `---
id: 001
title: Tarefa grande
repo: ./demo
---
Implemente algo simples para validar o limite de tamanho.
`
	if err := os.WriteFile(taskPath, []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func TestCLISizeBlockApproveResume(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg := setupCLISizeGateProject(t)
	out, err := executeRoot(t, "--root", root, "run", "--task", "tasks/001.md", "--auto")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	run := latestRun(t, cfg)
	if run.Status != "paused" || run.Gates["size"] != "escalated" {
		t.Fatalf("run inicial status=%q gates=%+v", run.Status, run.Gates)
	}
	if !strings.Contains(out, "aiw approve "+run.ID+" size") {
		t.Fatalf("saída sem orientação de approve size:\n%s", out)
	}
	if !strings.Contains(out, "aprove com: aiw approve "+run.ID+" <intake|spec|plan|size>") {
		t.Fatalf("saída sem lista de gates com size:\n%s", out)
	}

	out, err = executeRoot(t, "--root", root, "resume", run.ID, "--auto")
	if err != nil {
		t.Fatalf("resume sem aprovação: %v\n%s", err, out)
	}
	if !strings.Contains(out, "run "+run.ID+" pausada") {
		t.Fatalf("resume sem aprovação deveria pausar:\n%s", out)
	}
	if !strings.Contains(out, "aprove gates com: aiw approve "+run.ID+" <intake|spec|plan|size>") {
		t.Fatalf("resume sem lista de gates com size:\n%s", out)
	}
	if !strings.Contains(out, "aiw approve "+run.ID+" size") {
		t.Fatalf("resume sem orientação de approve size:\n%s", out)
	}
	stillPaused := latestRun(t, cfg)
	if stillPaused.Status != "paused" || stillPaused.Gates["review"] == "approved" || stillPaused.Gates["deliver"] == "approved" {
		t.Fatalf("run após resume sem aprovação: status=%q gates=%+v", stillPaused.Status, stillPaused.Gates)
	}

	out, err = executeRoot(t, "--root", root, "approve", run.ID, "size")
	if err != nil {
		t.Fatalf("approve size: %v\n%s", err, out)
	}
	out, err = executeRoot(t, "--root", root, "resume", run.ID, "--auto")
	if err != nil {
		t.Fatalf("resume após aprovação: %v\n%s", err, out)
	}
	if !strings.Contains(out, "run "+run.ID+" concluída") {
		t.Fatalf("resume após aprovação não concluiu:\n%s", out)
	}
	final := latestRun(t, cfg)
	if final.Status != "succeeded" || final.Gates["size"] != "approved" {
		t.Fatalf("run final status=%q gates=%+v", final.Status, final.Gates)
	}
}
