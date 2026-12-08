package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

const cliMergeConfig = `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
codebase:
  path: .
delivery:
  mode: pr
  merge: %s
  require_ci: false
`

func seedCLIMergeRun(t *testing.T, merge string) (string, *config.Config, *pipeline.RunState, string) {
	t.Helper()
	root := writeCLIConfig(t, fmt.Sprintf(cliMergeConfig, merge))
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := source.Task{ExternalID: "78", Title: "Tarefa de merge", Source: "folder"}
	run := &pipeline.RunState{
		ID:               "run-cli-" + merge,
		Task:             task,
		Source:           "folder",
		Repo:             root,
		Branch:           "aiw/run-cli",
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		DeliveryMode:     pipeline.DeliveryModePR,
		Status:           "paused",
		Stage:            "deliver",
		PRURL:            "https://github.com/owner/repo/pull/5",
		Gates:            map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts:        map[string]string{},
		CreatedAt:        now,
		UpdatedAt:        now,
		Delivery: &pipeline.DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/5",
			Branch:   "aiw/run-cli",
			Status:   pipeline.DeliveryStatusOpen,
		},
	}
	for _, name := range []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"} {
		status := "done"
		if name == "deliver" {
			status = "pending"
		}
		run.Stages = append(run.Stages, pipeline.StageState{Name: name, Status: status})
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source:      "folder",
		ID:          "78",
		Title:       task.Title,
		Status:      "paused",
		RunID:       run.ID,
		ContentHash: task.ContentHash,
	}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "gh.log")
	installCLIMergeGH(t, logPath, `{"state":"OPEN","mergeable":"MERGEABLE","reviewDecision":"APPROVED"}`, `null`)
	return root, cfg, run, logPath
}

func installCLIMergeGH(t *testing.T, logPath, status, autoMerge string) {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$*" in
  *autoMergeRequest*) echo '{"autoMergeRequest":%s}' ;;
  pr\ view*) echo '%s' ;;
  pr\ merge*) exit 0 ;;
  *) echo '{}' ;;
esac
`, logPath, autoMerge, status)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func readCLIGhLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

func TestCLIMergeDelegatedDoesNotMarkSucceeded(t *testing.T) {
	_, cfg, run, logPath := seedCLIMergeRun(t, "delegated")
	out, err := executeRoot(t, "--root", cfg.Root, "merge", run.ID)
	if err != nil {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	if !strings.Contains(out, "auto-merge habilitado") {
		t.Fatalf("mensagem sem auto-merge:\n%s", out)
	}
	if strings.Contains(out, "estado reconciliado") {
		t.Fatalf("não deveria reconciliar a task ainda:\n%s", out)
	}
	log := readCLIGhLog(t, logPath)
	if !strings.Contains(log, "pr merge "+run.PRURL+" --auto --squash") {
		t.Fatalf("auto-merge não executado: %s", log)
	}
	if strings.Contains(log, "--admin") {
		t.Fatalf("comando com --admin: %s", log)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	record, found := store.FindByRunID(run.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("registro = %+v %v", record, found)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status == "succeeded" || loaded.PRMerged {
		t.Fatalf("run não deveria concluir: %+v", loaded)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != pipeline.DeliveryStatusAutoMergeEnabled {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func TestCLIMergeDelegatedMergedReconciles(t *testing.T) {
	root, cfg, run, logPath := seedCLIMergeRun(t, "delegated")
	_ = root
	installCLIMergeGH(t, logPath, `{"state":"MERGED","mergeable":"MERGEABLE","reviewDecision":"APPROVED"}`, `null`)
	out, err := executeRoot(t, "--root", cfg.Root, "merge", run.ID)
	if err != nil {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	if !strings.Contains(out, "PR mergeado") || !strings.Contains(out, "estado reconciliado") {
		t.Fatalf("mensagens inesperadas:\n%s", out)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	record, found := store.FindByRunID(run.ID)
	if !found || record.Status != "succeeded" {
		t.Fatalf("registro = %+v %v", record, found)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != pipeline.DeliveryStatusMerged {
		t.Fatalf("run = %+v %+v", loaded, loaded.Delivery)
	}
}

func TestCLIMergeManualOpenDoesNotMerge(t *testing.T) {
	_, cfg, run, logPath := seedCLIMergeRun(t, "manual")
	installCLIMergeGH(t, logPath, `{"state":"OPEN","mergeable":"MERGEABLE"}`, `null`)
	_, err := executeRoot(t, "--root", cfg.Root, "merge", run.ID)
	if err == nil || !strings.Contains(err.Error(), "faça merge no host") {
		t.Fatalf("merge = %v; esperado erro de reconciliação", err)
	}
	if log := readCLIGhLog(t, logPath); strings.Contains(log, "pr merge") {
		t.Fatalf("manual não deveria chamar gh pr merge: %s", log)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	record, found := store.FindByRunID(run.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("registro = %+v %v", record, found)
	}
}
