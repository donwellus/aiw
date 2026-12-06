package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

type fakeCILogProvider struct {
	calls  []ci.LogRequest
	result ci.LogResult
	err    error
}

func (f *fakeCILogProvider) FetchFailureLog(_ context.Context, req ci.LogRequest) (ci.LogResult, error) {
	f.calls = append(f.calls, req)
	return f.result, f.err
}

func setupRunWithCILog(t *testing.T, cfg *config.Config, status string) (*pipeline.RunState, string) {
	t.Helper()
	run, err := pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	run.Status = status
	run.PRURL = "https://github.com/o/r/pull/1"
	if err := os.MkdirAll(run.Worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(cfg.RunsDir(), run.ID, "ci-failure-verify.log")
	if err := os.WriteFile(logPath, []byte("failure log line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.Worktree, ".aiw-run", "ci-failure-verify.log"), []byte("failure log line\n"), 0o644); err != nil {
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	run.CIFix = &pipeline.CIFixState{
		LastCheck: "verify",
		LastRunID: "123",
		LastJobID: "456",
		CILogs: map[string]pipeline.CILogState{
			"verify": {
				Check:         "verify",
				Provider:      "github",
				ProviderRunID: "123",
				ProviderJobID: "456",
				URL:           "https://github.com/o/r/actions/runs/123/job/456",
				Conclusion:    "FAILURE",
				Path:          logPath,
			},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run, logPath
}

func callToolResponse(t *testing.T, server *Server, name, rawArgs string) map[string]any {
	t.Helper()
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + rawArgs + `}}` + "\n"
	responses := serve(t, server, input)
	return toolStructured(t, responses[0])
}

func TestCILogToolPersistedMetadata(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	_, logPath := setupRunWithCILog(t, cfg, "paused")

	result := callToolResponse(t, server, "ci_log", `{"run_id":"run-1","check":"verify"}`)
	expected := map[string]string{
		"run_id":          "run-1",
		"check":           "verify",
		"provider":        "github",
		"provider_run_id": "123",
		"provider_job_id": "456",
		"url":             "https://github.com/o/r/actions/runs/123/job/456",
		"conclusion":      "FAILURE",
		"log_path":        logPath,
		"source":          "persisted",
	}
	for key, want := range expected {
		if got, _ := result[key].(string); got != want {
			t.Fatalf("%s = %q, esperado %q (resultado=%+v)", key, got, want, result)
		}
	}
	if log, _ := result["log"].(string); !strings.Contains(log, "failure log line") {
		t.Fatalf("log ausente: %+v", result)
	}
}

func TestCILogToolIsReadOnly(t *testing.T) {
	found := false
	for _, tool := range toolDefinitions(false) {
		if tool["name"] != "ci_log" {
			continue
		}
		found = true
		annotations, _ := tool["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Fatalf("ci_log sem readOnlyHint=true: %+v", tool)
		}
	}
	if !found {
		t.Fatal("ci_log ausente de toolDefinitions")
	}
	if writeTool("ci_log") {
		t.Fatal("ci_log não deveria ser writeTool")
	}
}

func TestCILogToolFetchesOnDemandWithoutMutation(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	run, logPath := setupRunWithCILog(t, cfg, "paused")
	_ = os.Remove(logPath)
	_ = os.Remove(filepath.Join(run.Worktree, ".aiw-run", "ci-failure-verify.log"))
	run.CIFix = &pipeline.CIFixState{LastCheck: "verify", LastRunID: "123", LastJobID: "456"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	runJSON := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runJSON)
	if err != nil {
		t.Fatal(err)
	}

	server.ciProvider = &fakeCILogProvider{result: ci.LogResult{
		Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "123", ProviderJobID: "456", Check: "verify"},
		Log:      "on demand log",
	}}
	result := callToolResponse(t, server, "ci_log", `{"run_id":"run-1","check":"verify"}`)
	if result["source"] != "on_demand" {
		t.Fatalf("source = %v", result["source"])
	}
	if log, _ := result["log"].(string); !strings.Contains(log, "on demand log") {
		t.Fatalf("log = %v", result["log"])
	}

	after, err := os.ReadFile(runJSON)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("run.json mutado:\nantes=%s\ndepois=%s", before, after)
	}
}

func TestCILogToolDoesNotWriteState(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	run, logPath := setupRunWithCILog(t, cfg, "paused")
	runJSON := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runJSON)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(filepath.Dir(logPath))
	if err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "ci_log", `{"run_id":"run-1","check":"verify","max_bytes":1024}`)
	if result["source"] != "persisted" {
		t.Fatalf("source = %v", result["source"])
	}
	after, err := os.ReadFile(runJSON)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("ci_log não deveria gravar run.json")
	}
	entriesAfter, err := os.ReadDir(filepath.Dir(logPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("diretório da run mudou: %d -> %d", len(entriesBefore), len(entriesAfter))
	}
}

func TestCILogToolTransient(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	run, logPath := setupRunWithCILog(t, cfg, "paused")
	_ = os.Remove(logPath)
	run.CIFix = &pipeline.CIFixState{LastCheck: "verify", LastRunID: "123", LastJobID: "456"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	server.ciProvider = &fakeCILogProvider{
		result: ci.LogResult{Status: "in_progress", Transient: true},
		err:    ci.ErrTransient,
	}
	result := callToolResponse(t, server, "ci_log", `{"run_id":"run-1","check":"verify"}`)
	if result["transient"] != true {
		t.Fatalf("transient = %v", result["transient"])
	}
	if result["status"] != "in_progress" {
		t.Fatalf("status = %v", result["status"])
	}
	if retry, _ := result["retry_after_seconds"].(float64); retry < 1 {
		t.Fatalf("retry_after_seconds = %v", result["retry_after_seconds"])
	}
}

func TestCIStatusIncludesCILogs(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	_, logPath := setupRunWithCILog(t, cfg, "paused")

	result := callToolResponse(t, server, "ci_status", `{"run_id":"run-1"}`)
	logs, ok := result["ci_logs"].(map[string]any)
	if !ok {
		t.Fatalf("ci_logs ausente: %+v", result)
	}
	entry, ok := logs["verify"].(map[string]any)
	if !ok {
		t.Fatalf("ci_logs[verify] ausente: %+v", logs)
	}
	if entry["path"] != logPath {
		t.Fatalf("path = %v, esperado %s", entry["path"], logPath)
	}
	if _, hasLog := entry["log"]; hasLog {
		t.Fatal("ci_status não deveria incluir conteúdo do log")
	}
}

func TestStatusExposesCILogPath(t *testing.T) {
	server, cfg, store := newTestServer(t)
	_, logPath := setupRunWithCILog(t, cfg, "running")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "running", RunID: "run-1", Key: "folder:task-1"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "status", `{}`)
	active, ok := result["active"].([]any)
	if !ok || len(active) == 0 {
		t.Fatalf("active vazio: %+v", result)
	}
	task, _ := active[0].(map[string]any)
	logs, ok := task["ci_logs"].(map[string]any)
	if !ok {
		t.Fatalf("ci_logs ausente: %+v", task)
	}
	entry, _ := logs["verify"].(map[string]any)
	if entry["path"] != logPath {
		t.Fatalf("path = %v, esperado %s", entry["path"], logPath)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("arquivo do log ausente: %v", err)
	}
}

func TestSituationExposesCILogPath(t *testing.T) {
	server, cfg, store := newTestServer(t)
	_, logPath := setupRunWithCILog(t, cfg, "running")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "running", RunID: "run-1", Key: "folder:task-1"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "situation", `{}`)
	running, ok := result["running"].([]any)
	if !ok || len(running) == 0 {
		t.Fatalf("running vazio: %+v", result)
	}
	task, _ := running[0].(map[string]any)
	logs, ok := task["ci_logs"].(map[string]any)
	if !ok {
		t.Fatalf("ci_logs ausente: %+v", task)
	}
	entry, _ := logs["verify"].(map[string]any)
	if entry["path"] != logPath {
		t.Fatalf("path = %v, esperado %s", entry["path"], logPath)
	}
}

func TestRunShowExposesCILogPath(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	_, logPath := setupRunWithCILog(t, cfg, "paused")

	result := callToolResponse(t, server, "run_show", `{"run_id":"run-1"}`)
	run, ok := result["run"].(map[string]any)
	if !ok {
		t.Fatalf("run ausente: %+v", result)
	}
	ciFix, ok := run["ci_fix"].(map[string]any)
	if !ok {
		t.Fatalf("ci_fix ausente: %+v", run)
	}
	logs, ok := ciFix["ci_logs"].(map[string]any)
	if !ok {
		t.Fatalf("ci_logs ausente: %+v", ciFix)
	}
	entry, _ := logs["verify"].(map[string]any)
	if entry["path"] != logPath {
		t.Fatalf("path = %v, esperado %s", entry["path"], logPath)
	}
}
