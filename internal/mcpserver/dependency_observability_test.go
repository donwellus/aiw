package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestSetDependenciesPausedWithPendingDependency(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-1", Status: "paused", RunID: "run-1",
	}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["blocked"] != true || result["state_updated"] != true {
		t.Fatalf("result = %+v", result)
	}
	if got := stringSlice(t, result["blocked_by"]); len(got) != 1 || got[0] != "70" {
		t.Fatalf("blocked_by = %#v", result["blocked_by"])
	}
	if result["reason"] == "" {
		t.Fatalf("reason vazio: %+v", result)
	}
	record, found := store.Get("folder", "task-1")
	if !found || record.Status != "paused" || record.RunID != "run-1" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	if len(record.DependsOn) != 1 || record.DependsOn[0] != "70" || len(record.BlockedBy) != 1 || record.BlockedReason == "" {
		t.Fatalf("record = %+v", record)
	}

	again := callSetDependencies(t, server, "task-1", []string{"70"})
	if again["state_updated"] != false {
		t.Fatalf("idempotência falhou: %+v", again)
	}
	same, _ := store.Get("folder", "task-1")
	if !same.UpdatedAt.Equal(record.UpdatedAt) {
		t.Fatalf("UpdatedAt alterado em repetição idêntica")
	}

	cleared := callSetDependencies(t, server, "task-1", []string{})
	if cleared["blocked"] != false || cleared["reason"] != "" {
		t.Fatalf("cleared = %+v", cleared)
	}
	if got := stringSlice(t, cleared["blocked_by"]); len(got) != 0 {
		t.Fatalf("blocked_by = %#v", cleared["blocked_by"])
	}
	record, _ = store.Get("folder", "task-1")
	if record.Status != "paused" || record.RunID != "run-1" || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record = %+v", record)
	}
}

func installDependencyFakeGH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1 $2" = "pr view" ]; then
  echo '{"state":"OPEN","headRefName":"aiw/70","reviewDecision":"APPROVED"}'
  exit 0
fi
echo '{}'
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSetDependenciesPausedReleasedByStack(t *testing.T) {
	installDependencyFakeGH(t)
	server, cfg, store := newFolderTestServer(t)
	cfg.Dependencies.StartAfter = "pr_open"
	cfg.Codebase.Path = cfg.Root
	writeFolderTask(t, cfg, "tasks", "task-child", "Filha")
	writeFolderTask(t, cfg, "tasks", "70", "Pai")
	parent := &pipeline.RunState{
		ID:               "run-70",
		Task:             source.Task{Source: "folder", ExternalID: "70", Title: "Pai", ClaimKey: "folder:70"},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "70", ClaimKey: "folder:70"},
		Repo:             cfg.Root,
		Branch:           "aiw/70",
		PRURL:            "https://github.com/owner/repo/pull/70",
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
	}
	if err := pipeline.SaveRun(cfg, parent); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Key: "folder:70", Source: "folder", ID: "70", Status: "paused", RunID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Key: "folder:task-child", Source: "folder", ID: "task-child", Title: "Filha",
		Status: "paused", RunID: "run-child", DependsOn: []string{"70"},
		BlockedBy: []string{"70"}, BlockedReason: "antigo",
	}); err != nil {
		t.Fatal(err)
	}
	result := callSetDependencies(t, server, "task-child", []string{"70"})
	if result["blocked"] != false || result["reason"] != "" {
		t.Fatalf("result = %+v", result)
	}
	if got := stringSlice(t, result["blocked_by"]); len(got) != 0 {
		t.Fatalf("blocked_by = %#v", result["blocked_by"])
	}
	record, _ := store.Get("folder", "task-child")
	if record.Status != "paused" || record.RunID != "run-child" || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record = %+v", record)
	}
	if len(record.DependsOn) != 1 || record.DependsOn[0] != "70" {
		t.Fatalf("depends_on = %v", record.DependsOn)
	}
}

func TestSituationPausedExposesBlockedReason(t *testing.T) {
	server, _, store := newTestServer(t)
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-1", Title: "Tarefa 1", Status: "paused", RunID: "run-1",
		DependsOn: []string{"227"}, BlockedBy: []string{"227"}, BlockedReason: "#227 ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "situation", `{}`)
	paused, _ := result["paused"].([]any)
	found := false
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != "task-1" {
			continue
		}
		found = true
		if entry["reason"] != "#227 ainda não concluída" || entry["blocked_reason"] != "#227 ainda não concluída" {
			t.Fatalf("entry = %#v", entry)
		}
		if got := stringSlice(t, entry["blocked_by"]); len(got) != 1 || got[0] != "227" {
			t.Fatalf("blocked_by = %#v", entry["blocked_by"])
		}
		if got := stringSlice(t, entry["depends_on"]); len(got) != 1 || got[0] != "227" {
			t.Fatalf("depends_on = %#v", entry["depends_on"])
		}
	}
	if !found {
		t.Fatalf("task-1 ausente do bucket paused: %#v", paused)
	}
}

func TestRunShowDependencyState(t *testing.T) {
	server, cfg, store := newTestServer(t)
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-1", Status: "paused", RunID: "run-1",
		DependsOn: []string{"227"}, BlockedBy: []string{"227"}, BlockedReason: "#227 ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), "run-1")
	before, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "run_show", `{"run_id":"run-1"}`)
	stateMap, ok := result["dependency_state"].(map[string]any)
	if !ok {
		t.Fatalf("dependency_state = %#v", result["dependency_state"])
	}
	if stateMap["blocked"] != true || stateMap["blocked_reason"] != "#227 ainda não concluída" {
		t.Fatalf("dependency_state = %#v", stateMap)
	}
	if got := stringSlice(t, stateMap["depends_on"]); len(got) != 1 || got[0] != "227" {
		t.Fatalf("depends_on = %#v", stateMap["depends_on"])
	}
	if got := stringSlice(t, stateMap["blocked_by"]); len(got) != 1 || got[0] != "227" {
		t.Fatalf("blocked_by = %#v", stateMap["blocked_by"])
	}
	if _, ok := result["run"]; !ok {
		t.Fatalf("payload sem run: %#v", result)
	}
	after, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("run_show alterou run.json")
	}

	// Sem TaskRecord: usa snapshot run.Task.DependsOn e arrays vazios não-nulos.
	run2 := &pipeline.RunState{
		ID:     "run-2",
		Task:   source.Task{Source: "folder", ExternalID: "task-2", DependsOn: []string{"70"}},
		Source: "folder",
		Status: "paused",
		Stage:  "spec",
	}
	if err := pipeline.SaveRun(cfg, run2); err != nil {
		t.Fatal(err)
	}
	result2 := callToolResponse(t, server, "run_show", `{"run_id":"run-2"}`)
	stateMap2, _ := result2["dependency_state"].(map[string]any)
	if stateMap2["blocked"] != false || stateMap2["blocked_reason"] != "" {
		t.Fatalf("dependency_state = %#v", stateMap2)
	}
	if got := stringSlice(t, stateMap2["depends_on"]); len(got) != 1 || got[0] != "70" {
		t.Fatalf("depends_on = %#v", stateMap2["depends_on"])
	}
	if got := stringSlice(t, stateMap2["blocked_by"]); len(got) != 0 {
		t.Fatalf("blocked_by = %#v", stateMap2["blocked_by"])
	}
	raw, _ := json.Marshal(stateMap2)
	if strings.Contains(string(raw), `"blocked_by":null`) || strings.Contains(string(raw), `"depends_on":null`) {
		t.Fatalf("arrays nulos: %s", raw)
	}
}
