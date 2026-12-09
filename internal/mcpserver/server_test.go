package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/selfupdate"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type testResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func newTestServer(t *testing.T) (*Server, *config.Config, *state.Store) {
	t.Helper()
	cfg := &config.Config{
		Root:     t.TempDir(),
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:        "run-1",
		Task:      source.Task{Source: "folder", ExternalID: "task-1", Title: "Tarefa 1", ClaimKey: "folder:task-1"},
		Source:    "folder",
		Repo:      cfg.Root,
		Worktree:  filepath.Join(cfg.WorktreesDir(), "run-1"),
		Branch:    "aiw/run-1",
		Status:    "succeeded",
		Stage:     "done",
		Usage:     engine.Usage{CostUSD: 1.25, InputTokens: 10, OutputTokens: 5},
		CreatedAt: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "succeeded", RunID: run.ID, Key: "folder:task-1"}); err != nil {
		t.Fatal(err)
	}
	event := `{"time":"2026-11-22T12:00:00Z","name":"run.start","run_id":"old"}` + "\n" +
		`{"time":"2026-11-22T12:01:00Z","name":"run.succeeded"}` + "\n"
	if err := os.WriteFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"), []byte(event), 0o644); err != nil {
		t.Fatal(err)
	}
	server := New(cfg, store, "test", false, strings.NewReader(""), &bytes.Buffer{})
	server.updateProbe = func(context.Context, selfupdate.Input) selfupdate.Status {
		return selfupdate.Status{FetchState: "skipped"}
	}
	return server, cfg, store
}

func serve(t *testing.T, server *Server, input string) []testResponse {
	t.Helper()
	var out bytes.Buffer
	server.in = strings.NewReader(input)
	server.out = &out
	if err := server.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	responses := make([]testResponse, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var response testResponse
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			t.Fatalf("resposta inválida %q: %v", line, err)
		}
		responses = append(responses, response)
	}
	return responses
}

func TestInitializeListAndReadTools(t *testing.T) {
	server, _, _ := newTestServer(t)
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"runs","arguments":{"limit":5}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"run_show","arguments":{"run_id":"run-1"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"events","arguments":{"limit":10}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"run_show","arguments":{"run_id":"../escape"}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 7 {
		t.Fatalf("respostas = %d, esperado 7", len(responses))
	}
	if string(responses[0].ID) != "1" || responses[0].Error != nil {
		t.Fatalf("initialize inesperado: %+v", responses[0])
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(responses[0].Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != protocolVersion || init.ServerInfo.Name != "aiw" {
		t.Fatalf("initialize = %+v", init)
	}

	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[1].Result, &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"status", "report", "ci_status", "runs", "run_show", "events", "refine_preview", "sources", "prepare_issue"} {
		if !names[want] {
			t.Fatalf("tool %q ausente: %+v", want, names)
		}
	}

	status := toolStructured(t, responses[2])
	summary := status["summary"].(map[string]any)
	if int(summary["tasks"].(float64)) != 1 {
		t.Fatalf("status summary = %+v", summary)
	}
	runs := toolStructured(t, responses[3])
	if int(runs["total"].(float64)) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	runShow := toolStructured(t, responses[4])
	if runShow["run"] == nil {
		t.Fatalf("run_show sem run: %+v", runShow)
	}
	events := toolStructured(t, responses[5])
	if int(events["total"].(float64)) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if responses[6].Error == nil || responses[6].Error.Code != -32602 {
		t.Fatalf("run_id inválido deveria falhar: %+v", responses[6])
	}
}

func TestParseErrorAndUnknownMethod(t *testing.T) {
	server, _, _ := newTestServer(t)
	input := "{not-json}\n" +
		`{"jsonrpc":"2.0","id":2,"method":"missing"}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 2 {
		t.Fatalf("respostas = %d", len(responses))
	}
	if responses[0].Error == nil || responses[0].Error.Code != -32700 {
		t.Fatalf("parse error inesperado: %+v", responses[0])
	}
	if responses[1].Error == nil || responses[1].Error.Code != -32601 {
		t.Fatalf("method not found inesperado: %+v", responses[1])
	}
}

func toolStructured(t *testing.T, response testResponse) map[string]any {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("erro inesperado: %+v", response.Error)
	}
	var result struct {
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.StructuredContent == nil {
		t.Fatalf("sem structuredContent: %s", response.Result)
	}
	return result.StructuredContent
}

func TestWriteTools(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pause","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"clean_preview","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"resume","arguments":{"run_id":"run-1"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"clean_apply","arguments":{}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 5 {
		t.Fatalf("respostas = %d", len(responses))
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[0].Result, &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"pause", "unpause", "merge", "daemon_restart", "daemon_stop", "resume", "approve", "release", "clean_apply", "operation_cancel", "cancel", "answer", "refine", "create_issue", "close_issue", "approve_issue", "hold", "unhold", "set_dependencies", "ignore_visual_reference", "daemon_start", "diff", "ci_status", "ci_decision", "questions", "situation"} {
		if !names[want] {
			t.Fatalf("tool %q ausente", want)
		}
	}
	paused := toolStructured(t, responses[1])
	if paused["scope"] != "global" {
		t.Fatalf("pause = %+v", paused)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "PAUSE")); err != nil {
		t.Fatalf("marker global ausente: %v", err)
	}
	toolStructured(t, responses[2])
	if responses[3].Error != nil {
		t.Fatalf("resume deveria retornar erro de ferramenta, não protocolo: %+v", responses[3].Error)
	}
	var resumeResult struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(responses[3].Result, &resumeResult); err != nil {
		t.Fatal(err)
	}
	if !resumeResult.IsError {
		t.Fatal("resume sem daemon deveria falhar")
	}
	if responses[4].Error == nil || responses[4].Error.Code != -32602 {
		t.Fatalf("clean_apply sem confirm deveria falhar: %+v", responses[4])
	}
}

func TestCloseIssueTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "folder"
	enabled := true
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks", DoneDir: "./tasks/done", WriteBack: &enabled},
	}
	if err := os.MkdirAll(filepath.Join(cfg.Root, "tasks", "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Root, "tasks", "task-1.md"), []byte("---\nid: task-1\ntitle: Tarefa\n---\ncorpo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"close_issue","arguments":{"issue_id":"task-1","reason":"duplicada"}}}`+"\n")
	result := toolStructured(t, responses[0])
	if result["closed"] != true {
		t.Fatalf("close_issue = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(cfg.Root, "tasks", "done", "task-1.md")); err != nil {
		t.Fatalf("task não foi fechada: %v", err)
	}
}

func TestReportToolSummaryOnly(t *testing.T) {
	server, _, _ := newTestServer(t)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"report","arguments":{"summary_only":true}}}`+"\n")
	result := toolStructured(t, responses[0])
	if result["generated_at"] == nil || result["paused"] == nil || result["alerts"] == nil {
		t.Fatalf("report incompleto: %+v", result)
	}
	summary, ok := result["summary"].(map[string]any)
	if !ok {
		t.Fatalf("summary ausente: %+v", result)
	}
	if int(summary["runs"].(float64)) != 1 {
		t.Fatalf("runs = %+v", summary["runs"])
	}
	if _, ok := result["tasks"]; ok {
		t.Fatalf("summary_only não deveria retornar tasks: %+v", result)
	}
}

func TestUnpauseTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := pause.Set(cfg.DataDir(), "test"); err != nil {
		t.Fatal(err)
	}
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"unpause","arguments":{}}}`+"\n")
	result := toolStructured(t, responses[0])
	if result["paused"] != false {
		t.Fatalf("unpause = %+v", result)
	}
	if pause.Active(cfg.DataDir()) {
		t.Fatal("pausa global permaneceu")
	}
}

func TestSetDependenciesTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "folder"
	enabled := true
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks", WriteBack: &enabled},
	}
	path := filepath.Join(cfg.Root, "tasks", "task-1.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nid: task-1\ntitle: Tarefa\n---\ncorpo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_dependencies","arguments":{"issue_id":"task-1","depends_on":["70","#72"]}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("respostas = %+v", responses)
	}
	result := toolStructured(t, responses[0])
	if result["source"] != "folder" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "depends_on:") || !strings.Contains(string(data), "70") || !strings.Contains(string(data), "72") {
		t.Fatalf("arquivo sem dependências:\n%s", data)
	}
}

func TestIgnoreVisualReferenceTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "folder"
	enabled := true
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks", WriteBack: &enabled},
	}
	path := filepath.Join(cfg.Root, "tasks", "task-75.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nid: task-75\ntitle: Fase 5\n---\ncorpo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:        "run-75",
		Task:      source.Task{Source: "folder", ExternalID: "task-75", Title: "Fase 5"},
		Source:    "folder",
		Ref:       source.Ref{Source: "folder", ID: "task-75", URL: path},
		Repo:      cfg.Root,
		Worktree:  filepath.Join(cfg.WorktreesDir(), "run-75"),
		Branch:    "aiw/run-75",
		Status:    "needs_input",
		Stage:     "requirements",
		Error:     "referência visual mencionada, mas nenhum anexo acessível foi encontrado",
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ignore_visual_reference","arguments":{"run_id":"run-75","reason":"Screenshot é terminologia de teste."}}}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("respostas = %+v", responses)
	}
	result := toolStructured(t, responses[0])
	if result["answered"] != true || result["operation_id"] == "" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), source.VisualReferenceWaiverMarker) {
		t.Fatalf("marcador ausente:\n%s", data)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 1 || operations[0].Action != control.ActionRerun {
		t.Fatalf("operations = %+v, err=%v", operations, err)
	}
}

func TestSituationIncludesBlockedTasks(t *testing.T) {
	server, _, store := newTestServer(t)
	if err := store.Put(state.TaskRecord{
		Source:        "folder",
		ID:            "blocked-1",
		Status:        "blocked",
		BlockedBy:     []string{"72"},
		BlockedReason: "#72 ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("respostas = %+v", responses)
	}
	result := toolStructured(t, responses[0])
	blocked, ok := result["blocked"].([]any)
	if !ok || len(blocked) != 1 {
		t.Fatalf("blocked = %#v", result["blocked"])
	}
	entry, _ := blocked[0].(map[string]any)
	if entry["id"] != "blocked-1" || entry["blocked_reason"] != "#72 ainda não concluída" {
		t.Fatalf("blocked[0] = %#v", entry)
	}
}

func TestDaemonStartRequiresConfirmation(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_start","arguments":{}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("start sem confirm deveria falhar")
	}
}

func TestDaemonRestartSchemaAndOverrides(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")[0]
	var listed struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatal(err)
	}
	var restart map[string]any
	for _, tool := range listed.Tools {
		if tool.Name == "daemon_restart" {
			restart = tool.InputSchema
		}
	}
	if restart == nil {
		t.Fatal("daemon_restart ausente")
	}
	properties, _ := restart["properties"].(map[string]any)
	for _, want := range []string{"workers", "interval_seconds", "engine", "budget_usd", "max_tasks", "source", "force", "confirm"} {
		if _, ok := properties[want]; !ok {
			t.Fatalf("propriedade %q ausente no schema: %v", want, properties)
		}
	}
	required, _ := restart["required"].([]any)
	foundConfirm := false
	for _, item := range required {
		if item == "confirm" {
			foundConfirm = true
		}
	}
	if !foundConfirm {
		t.Fatalf("confirm deveria ser required: %v", required)
	}

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_restart","arguments":{"confirm":true,"workers":3,"interval_seconds":30,"engine":"claude","budget_usd":2.5,"max_tasks":4,"source":"folder","force":true}}}` + "\n"
	response = serve(t, server, call)[0]
	if response.Error != nil {
		t.Fatalf("overrides deveriam ser aceitos, erro de protocolo: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("restart com daemon inativo deveria retornar erro de ferramenta")
	}

	response = serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_restart","arguments":{"workers":3}}}`+"\n")[0]
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("restart sem confirm deveria falhar")
	}
}

func TestDaemonStopRequiresConfirmation(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_stop","arguments":{}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("stop sem confirm deveria falhar")
	}
}

func TestDaemonStopIdempotent(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_stop","arguments":{"confirm":true}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	result := toolStructured(t, response)
	if result["pid"] != float64(0) {
		t.Fatalf("pid = %+v", result["pid"])
	}
	if result["removed_state"] != false {
		t.Fatalf("removed_state = %+v", result["removed_state"])
	}
	for _, key := range []string{"active_runs", "queued_tasks", "transitions"} {
		value, ok := result[key].([]any)
		if !ok || value == nil {
			t.Fatalf("%s deveria ser array não nulo: %#v", key, result[key])
		}
		if len(value) != 0 {
			t.Fatalf("%s = %+v", key, value)
		}
	}
}

func startDaemonStopFake(t *testing.T, cfg *config.Config) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", `while [ ! -f "$1" ]; do sleep 0.05; done`, "sh", draining.Path(cfg.DataDir()))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:       cmd.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
	}); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestDaemonStopReturnsSnapshot(t *testing.T) {
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	pid := startDaemonStopFake(t, cfg)

	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-active", Title: "Ativa", Status: "running", RunID: "run-active"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-queued", Title: "Na fila", Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-time.Minute)
	run := &pipeline.RunState{
		ID:        "run-active",
		Task:      source.Task{Source: "folder", ExternalID: "task-active", Title: "Ativa"},
		Source:    "folder",
		Status:    "running",
		Stage:     "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: started}},
		Delivery:  &pipeline.DeliveryState{Status: "pr_open"},
		CreatedAt: started,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_stop","arguments":{"confirm":true,"timeout_seconds":10}}}`+"\n")[0]
	result := toolStructured(t, response)
	if result["pid"] != float64(pid) {
		t.Fatalf("pid = %v, quer %d", result["pid"], pid)
	}
	if result["drained"] != true {
		t.Fatalf("drained = %+v", result["drained"])
	}

	active, ok := result["active_runs"].([]any)
	if !ok || len(active) != 1 {
		t.Fatalf("active_runs = %#v", result["active_runs"])
	}
	activeRun, ok := active[0].(map[string]any)
	if !ok {
		t.Fatalf("active_runs[0] = %#v", active[0])
	}
	if activeRun["run_id"] != "run-active" || activeRun["task_id"] != "task-active" || activeRun["title"] != "Ativa" {
		t.Fatalf("active run = %+v", activeRun)
	}
	if activeRun["stage"] != "implement" || activeRun["status"] != "running" || activeRun["delivery"] != "pr_open" {
		t.Fatalf("active run = %+v", activeRun)
	}
	if activeRun["gate"] != "" {
		t.Fatalf("gate = %+v", activeRun["gate"])
	}
	elapsed, ok := activeRun["elapsed"].(float64)
	if !ok || elapsed <= 0 {
		t.Fatalf("elapsed = %#v", activeRun["elapsed"])
	}
	if _, ok := activeRun["stage_started_at"].(string); !ok {
		t.Fatalf("stage_started_at = %#v", activeRun["stage_started_at"])
	}

	queued, ok := result["queued_tasks"].([]any)
	if !ok || len(queued) != 1 {
		t.Fatalf("queued_tasks = %#v", result["queued_tasks"])
	}
	queuedTask, ok := queued[0].(map[string]any)
	if !ok {
		t.Fatalf("queued_tasks[0] = %#v", queued[0])
	}
	if queuedTask["task_id"] != "task-queued" || queuedTask["title"] != "Na fila" || queuedTask["source"] != "folder" || queuedTask["status"] != "queued" {
		t.Fatalf("queued task = %+v", queuedTask)
	}

	transitions, ok := result["transitions"].([]any)
	if !ok || transitions == nil {
		t.Fatalf("transitions deveria ser array não nulo: %#v", result["transitions"])
	}
}

func TestDaemonStopEmptySnapshotWithDaemon(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	startDaemonStopFake(t, cfg)

	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_stop","arguments":{"confirm":true,"timeout_seconds":10}}}`+"\n")[0]
	result := toolStructured(t, response)
	if result["drained"] != true {
		t.Fatalf("drained = %+v", result["drained"])
	}
	for _, key := range []string{"active_runs", "queued_tasks", "transitions"} {
		value, ok := result[key].([]any)
		if !ok || value == nil {
			t.Fatalf("%s deveria ser array não nulo: %#v", key, result[key])
		}
		if len(value) != 0 {
			t.Fatalf("%s = %+v", key, value)
		}
	}
}

func TestDiffTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	dir := filepath.Join(cfg.RunsDir(), "run-diff")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "diff.patch"), []byte("diff --git a/x b/x\n-old\n+new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"diff","arguments":{"run_id":"run-diff"}}}`+"\n")[0]
	result := toolStructured(t, response)
	if !strings.Contains(result["diff"].(string), "+new") {
		t.Fatalf("diff = %+v", result)
	}
}

func TestCIStatusTool(t *testing.T) {
	server, _, _ := newTestServer(t)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ci_status","arguments":{"run_id":"run-1"}}}`+"\n")
	result := toolStructured(t, responses[0])
	if result["run_id"] != "run-1" || result["status"] != "succeeded" {
		t.Fatalf("ci_status = %+v", result)
	}
}

func TestRunsCurrentAndAll(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	old := &pipeline.RunState{
		ID:        "run-old",
		Task:      source.Task{Source: "folder", ExternalID: "task-1", Title: "Tarefa 1", ClaimKey: "folder:task-1"},
		Source:    "folder",
		Status:    "needs_input",
		Stage:     "intake",
		CreatedAt: time.Date(2026, 11, 22, 11, 0, 0, 0, time.UTC),
	}
	if err := pipeline.SaveRun(cfg, old); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runs","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"runs","arguments":{"all":true}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	current := toolStructured(t, responses[0])
	if int(current["total"].(float64)) != 1 {
		t.Fatalf("runs atuais = %+v", current)
	}
	all := toolStructured(t, responses[1])
	if int(all["total"].(float64)) != 2 {
		t.Fatalf("runs histórico = %+v", all)
	}
}

func TestSituationIncludesQueuePauseAndCapacity(t *testing.T) {
	server, cfg, store := newTestServer(t)
	now := time.Now().UTC()
	paused := &pipeline.RunState{
		ID:        "run-paused",
		Task:      source.Task{Source: "folder", ExternalID: "task-paused", Title: "Pausada"},
		Source:    "folder",
		Status:    "paused",
		Stage:     "requirements",
		Gates:     map[string]string{"spec": "escalated", "plan": "pending"},
		CreatedAt: now.Add(-time.Hour),
	}
	if err := pipeline.SaveRun(cfg, paused); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-paused", Status: "paused", RunID: paused.ID}); err != nil {
		t.Fatal(err)
	}
	events := `{"time":"` + now.Add(-2*time.Minute).Format(time.RFC3339Nano) + `","name":"validation.rejected","blockers":["BLOCKING: falta critério","BLOCKING: contrato ambíguo"]}` + "\n"
	if err := os.WriteFile(filepath.Join(cfg.RunsDir(), paused.ID, "events.jsonl"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-queued", Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	cfg.Path = filepath.Join(cfg.Root, ".aiw", "config.yaml")
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 2, ControlWorkers: 3, Interval: "1m", Source: "folder", Root: cfg.Root, ConfigPath: cfg.Path, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Enqueue(control.ActionResume, paused.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.ClaimNext(); err != nil {
		t.Fatal(err)
	}

	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")
	situation := toolStructured(t, responses[0])
	daemon := situation["daemon"].(map[string]any)
	if daemon["active"] != true || int(daemon["worker_slots"].(float64)) != 2 {
		t.Fatalf("daemon = %+v", daemon)
	}
	if daemon["root"] != cfg.Root || daemon["config_path"] != cfg.Path {
		t.Fatalf("daemon root/config = %+v", daemon)
	}
	capacity := situation["capacity"].(map[string]any)
	if int(capacity["active_control_operations"].(float64)) != 1 || int(capacity["queued_tasks"].(float64)) != 1 {
		t.Fatalf("capacity = %+v", capacity)
	}
	if int(daemon["control_workers"].(float64)) != 3 || int(capacity["control_workers"].(float64)) != 3 {
		t.Fatalf("control_workers daemon/capacity inesperado: daemon=%+v capacity=%+v", daemon, capacity)
	}
	operations := situation["operations"].([]any)
	if len(operations) != 1 {
		t.Fatalf("operations = %+v", operations)
	}
	if operations[0].(map[string]any)["run_id"] != paused.ID {
		t.Fatalf("operation run_id = %+v", operations[0])
	}
	queued := situation["queued"].([]any)
	if len(queued) != 1 {
		t.Fatalf("queued = %+v", queued)
	}
	pausedTasks := situation["paused"].([]any)
	if len(pausedTasks) != 1 {
		t.Fatalf("paused = %+v", pausedTasks)
	}
	pausedTask := pausedTasks[0].(map[string]any)
	if pausedTask["gate"] != "spec" || !strings.Contains(pausedTask["reason"].(string), "gate spec") {
		t.Fatalf("paused task = %+v", pausedTask)
	}
	blockers := pausedTask["blockers"].([]any)
	if len(blockers) != 2 {
		t.Fatalf("blockers = %+v", blockers)
	}
}

func TestRefineSchemaDeclaresPreviewID(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")[0]
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatal(err)
	}
	idx := -1
	for i := range listed.Tools {
		if listed.Tools[i].Name == "refine" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("tool refine ausente")
	}
	refine := listed.Tools[idx]
	if got := refine.InputSchema.Properties["preview_id"].Type; got != "string" {
		t.Fatalf("refine.inputSchema.properties.preview_id.type = %q, esperado \"string\"", got)
	}
	required := map[string]bool{}
	for _, name := range refine.InputSchema.Required {
		required[name] = true
	}
	for _, want := range []string{"run_id", "target", "feedback", "preview_id"} {
		if !required[want] {
			t.Fatalf("refine.inputSchema.required não contém %q: %+v", want, refine.InputSchema.Required)
		}
	}
}

func TestRefinePreviewRequiresConfirmationToken(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	worktree := filepath.Join(cfg.WorktreesDir(), "run-refine")
	if err := os.MkdirAll(filepath.Join(worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	paused := &pipeline.RunState{
		ID:        "run-refine",
		Task:      source.Task{Source: "folder", ExternalID: "task-refine", Title: "Refine"},
		Source:    "folder",
		Repo:      cfg.Root,
		Worktree:  worktree,
		Branch:    "aiw/run-refine",
		Status:    "paused",
		Stage:     "architect",
		Gates:     map[string]string{"intake": "approved", "spec": "approved", "plan": "escalated"},
		CreatedAt: time.Now().UTC(),
	}
	for _, name := range []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"} {
		status := "pending"
		switch name {
		case "intake", "requirements":
			status = "done"
		case "architect":
			status = "gated"
		}
		paused.Stages = append(paused.Stages, pipeline.StageState{Name: name, Status: status})
	}
	if err := pipeline.SaveRun(cfg, paused); err != nil {
		t.Fatal(err)
	}

	previewResponse := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"refine_preview","arguments":{"run_id":"run-refine","target":"plan","feedback":"Ajuste o plano."}}}`+"\n")[0]
	preview := toolStructured(t, previewResponse)
	previewID, _ := preview["preview_id"].(string)
	if previewID == "" || preview["target"] != "plan" || preview["feedback"] != "Ajuste o plano." {
		t.Fatalf("preview = %+v", preview)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if operations, err := ops.List(0); err != nil || len(operations) != 0 {
		t.Fatalf("preview enfileirou operação: %+v err=%v", operations, err)
	}

	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"refine","arguments":{"run_id":"run-refine","target":"plan","feedback":"Ajuste o plano."}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"refine","arguments":{"run_id":"run-refine","target":"plan","feedback":"Outro feedback.","preview_id":"` + previewID + `"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"refine","arguments":{"run_id":"run-refine","target":"plan","feedback":"Ajuste o plano.","preview_id":"` + previewID + `"}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 3 {
		t.Fatalf("respostas = %d, esperado 3", len(responses))
	}
	assertRefineError := func(response testResponse, want string) {
		t.Helper()
		if response.Error != nil {
			t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
		}
		var result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(response.Result, &result); err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("refine deveria falhar: %s", response.Result)
		}
		text := ""
		for _, content := range result.Content {
			text += content.Text
		}
		if !strings.Contains(text, want) {
			t.Fatalf("mensagem = %q, esperado conter %q", text, want)
		}
	}
	assertRefineError(responses[0], "preview_id obrigatório")
	assertRefineError(responses[1], "preview expirado ou inválido")
	toolStructured(t, responses[2])
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 || operations[0].Action != control.ActionRefine {
		t.Fatalf("operações = %+v", operations)
	}
	if operations[0].Args["preview_id"] != previewID {
		t.Fatalf("preview_id não persistido: %+v", operations[0].Args)
	}
	if operations[0].Args["target"] != "plan" {
		t.Fatalf("target não persistido: %+v", operations[0].Args)
	}
}

func TestPrepareAndCreateIssue(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	cfg.DefaultSource = "folder"
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks"},
	}
	cfg.Codebase.Path = "."
	server.allowWrite = true

	prepareArgs := map[string]any{
		"title":       "Nova issue",
		"description": "Contexto completo da issue.",
		"acceptance":  []string{"O fluxo funciona."},
	}
	preparePayload, _ := json.Marshal(prepareArgs)
	prepared := toolStructured(t, serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prepare_issue","arguments":`+string(preparePayload)+`}}`+"\n")[0])
	previewID, _ := prepared["preview_id"].(string)
	missing, _ := prepared["missing"].([]any)
	if previewID == "" || len(missing) != 0 {
		t.Fatalf("preview = %+v", prepared)
	}

	createArgs := map[string]any{"preview_id": previewID}
	createPayload, _ := json.Marshal(createArgs)
	created := toolStructured(t, serve(t, server, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_issue","arguments":`+string(createPayload)+`}}`+"\n")[0])
	if created["source"] != "folder" || created["external_id"] == "" {
		t.Fatalf("created = %+v", created)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Root, "tasks"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("tasks = %+v err=%v", entries, err)
	}
}

func TestCreateIssueRequiresIncompleteAcknowledgement(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	cfg.DefaultSource = "folder"
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks"},
	}
	cfg.Codebase.Path = "."
	server.allowWrite = true

	prepareArgs := map[string]any{
		"title":       "Issue sem aceite",
		"description": "Contexto suficiente.",
	}
	preparePayload, _ := json.Marshal(prepareArgs)
	prepared := toolStructured(t, serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"prepare_issue","arguments":`+string(preparePayload)+`}}`+"\n")[0])
	previewID, _ := prepared["preview_id"].(string)
	missing, _ := prepared["missing"].([]any)
	if len(missing) != 1 || missing[0] != "acceptance" {
		t.Fatalf("missing = %+v", missing)
	}

	blockedPayload, _ := json.Marshal(map[string]any{"preview_id": previewID})
	blocked := serve(t, server, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_issue","arguments":`+string(blockedPayload)+`}}`+"\n")[0]
	var blockedResult struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(blocked.Result, &blockedResult); err != nil || !blockedResult.IsError {
		t.Fatalf("criação incompleta deveria falhar: %+v", blocked)
	}

	allowedPayload, _ := json.Marshal(map[string]any{
		"preview_id": previewID, "allow_incomplete": true, "acknowledged_missing": []string{"acceptance"},
	})
	allowed := toolStructured(t, serve(t, server, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_issue","arguments":`+string(allowedPayload)+`}}`+"\n")[0])
	if allowed["external_id"] == "" {
		t.Fatalf("allowed = %+v", allowed)
	}
}

func setupFakeGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "gh.log")
	script := "#!/bin/sh\necho \"$@\" >> \"$GH_LOG\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	return logPath
}

func TestApproveIssueRequiresConfirm(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"approve_issue","arguments":{"issue_id":"123"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"approve_issue","arguments":{"issue_id":"123","confirm":false}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	for _, response := range responses {
		if response.Error == nil || response.Error.Code != -32602 {
			t.Fatalf("approve_issue sem confirmação deveria falhar: %+v", response)
		}
	}
}

func TestApproveIssueAddsLabels(t *testing.T) {
	logPath := setupFakeGH(t)
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "github"
	cfg.Sources = map[string]config.SourceConfig{
		"github": {
			Driver: "github",
			Repo:   "owner/repo",
			Labels: []string{"aiw"},
			Collection: &config.CollectionConfig{
				Owner: "auto", Groups: "auto", Others: "manual", ApprovalLabel: "aiw:approved",
			},
		},
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"approve_issue","arguments":{"issue_id":"123","confirm":true}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"approve_issue","arguments":{"issue_id":"123","confirm":true}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	for _, response := range responses {
		result := toolStructured(t, response)
		if result["issue_id"] != "123" || result["source"] != "github" {
			t.Fatalf("result = %+v", result)
		}
		labels, ok := result["labels"].([]any)
		if !ok || len(labels) != 2 {
			t.Fatalf("labels = %+v", result["labels"])
		}
	}
	log := ""
	if data, err := os.ReadFile(logPath); err == nil {
		log = string(data)
	}
	if !strings.Contains(log, "issue edit 123 --repo owner/repo --add-label aiw:approved") {
		t.Fatalf("label de aprovação ausente: %s", log)
	}
	if !strings.Contains(log, "issue edit 123 --repo owner/repo --add-label aiw") {
		t.Fatalf("label base ausente: %s", log)
	}
}

func TestApprovalLabelsHelper(t *testing.T) {
	cfg := &config.Config{Sources: map[string]config.SourceConfig{
		"github": {
			Driver:     "github",
			Labels:     []string{"aiw", "aiw", ""},
			Collection: &config.CollectionConfig{ApprovalLabel: "custom:approved"},
		},
	}}
	labels, err := approvalLabels(cfg, "github")
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != 2 || labels[0] != "custom:approved" || labels[1] != "aiw" {
		t.Fatalf("labels = %+v", labels)
	}
	cfg.Sources["folder"] = config.SourceConfig{Driver: "folder", Labels: []string{"aiw"}}
	labels, err = approvalLabels(cfg, "folder")
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != 2 || labels[0] != "aiw:approved" || labels[1] != "aiw" {
		t.Fatalf("labels sem collection = %+v", labels)
	}
}

func TestSituationNeedsApprovalBucket(t *testing.T) {
	server, _, store := newTestServer(t)
	if err := store.Put(state.TaskRecord{Source: "github", ID: "88", Title: "Externa", Status: "needs_approval", Author: "externo", ApprovalReason: "exige aprovação"}); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	situation := toolStructured(t, responses[0])
	bucket, ok := situation["needs_approval"].([]any)
	if !ok || len(bucket) != 1 {
		t.Fatalf("bucket needs_approval = %+v", situation["needs_approval"])
	}
	entry := bucket[0].(map[string]any)
	if entry["author"] != "externo" || entry["approval_reason"] != "exige aprovação" {
		t.Fatalf("entry = %+v", entry)
	}
	status := toolStructured(t, responses[1])
	active, ok := status["active"].([]any)
	if !ok {
		t.Fatalf("active = %+v", status["active"])
	}
	found := false
	for _, item := range active {
		if item.(map[string]any)["id"] == "88" {
			found = true
		}
	}
	if !found {
		t.Fatalf("needs_approval ausente de status.active: %+v", active)
	}
}

func TestSituationAndDaemonStatusIncludeUpdate(t *testing.T) {
	server, _, _ := newTestServer(t)
	yes := true
	server.updateProbe = func(context.Context, selfupdate.Input) selfupdate.Status {
		return selfupdate.Status{
			FetchState:               "ok",
			CoordinatorState:         "resolved",
			BinaryDiskState:          "resolved",
			DaemonState:              "resolved",
			AIWUpdateState:           "available",
			AIWUpdateAvailable:       &yes,
			OriginMainState:          "advanced",
			OriginMainAdvanced:       &yes,
			ConfigState:              "changed",
			ConfigChanged:            &yes,
			CoordinatorOutdatedState: "outdated",
			CoordinatorOutdated:      &yes,
			NeedsBuildState:          "needed",
			NeedsBuild:               &yes,
			NeedsRestartState:        "needed",
			NeedsRestart:             &yes,
		}
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"daemon_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"update_status","arguments":{}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 3 {
		t.Fatalf("respostas = %d", len(responses))
	}
	for index := range responses {
		result := toolStructured(t, responses[index])
		var update map[string]any
		if index == 2 {
			update = result
		} else {
			var ok bool
			update, ok = result["update"].(map[string]any)
			if !ok {
				t.Fatalf("resposta %d sem update: %+v", index, result)
			}
		}
		for _, key := range []string{"aiw_update_available", "origin_main_advanced", "config_changed", "coordinator_outdated", "needs_build", "needs_restart"} {
			if update[key] != true {
				t.Fatalf("resposta %d update[%s] = %#v", index, key, update[key])
			}
		}
	}
}

func TestSituationAndDaemonStatusExposeConfigWarnings(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	cfg.Warnings = []string{"a", "shared"}
	info := control.DaemonInfo{
		PID:            12345,
		StartedAt:      time.Now().Add(-2 * time.Hour),
		HeartbeatAt:    time.Now().Add(-time.Hour).UTC(),
		Workers:        1,
		Interval:       "1m",
		Root:           cfg.Root,
		ConfigPath:     cfg.Path,
		ConfigWarnings: []string{"shared", "b"},
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.DataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(control.DaemonPath(cfg), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"daemon_status","arguments":{}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	if len(responses) != 2 {
		t.Fatalf("respostas = %d", len(responses))
	}
	for index, response := range responses {
		result := toolStructured(t, response)
		warnings, ok := result["config_warnings"].([]any)
		if !ok {
			t.Fatalf("resposta %d sem config_warnings: %#v", index, result)
		}
		want := []string{"a", "shared", "b"}
		if len(warnings) != len(want) {
			t.Fatalf("resposta %d config_warnings = %#v", index, warnings)
		}
		for i, warning := range warnings {
			if warning != want[i] {
				t.Fatalf("resposta %d config_warnings = %#v; want %v", index, warnings, want)
			}
		}
		alerts, _ := result["alerts"].([]any)
		for _, raw := range alerts {
			alert, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if _, ok := alert["config_warnings"]; ok {
				t.Fatalf("config_warnings não deve entrar em alerts: %#v", alert)
			}
		}
		if index == 1 {
			if result["active"] != false {
				t.Fatalf("daemon_status.active = %#v", result["active"])
			}
		} else {
			daemon, _ := result["daemon"].(map[string]any)
			if daemon["active"] != false {
				t.Fatalf("situation.daemon.active = %#v", daemon["active"])
			}
		}
	}
}

func TestSituationAndDaemonStatusOmitEmptyConfigWarnings(t *testing.T) {
	server, _, _ := newTestServer(t)
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"daemon_status","arguments":{}}}`,
	}, "\n") + "\n"
	for index, response := range serve(t, server, input) {
		result := toolStructured(t, response)
		if _, ok := result["config_warnings"]; ok {
			t.Fatalf("resposta %d não deveria expor config_warnings: %#v", index, result)
		}
	}
}

func TestSituationConfigWarningsFromMCPWithoutDaemon(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	cfg.Warnings = []string{"apenas mcp"}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")[0]
	result := toolStructured(t, response)
	warnings, ok := result["config_warnings"].([]any)
	if !ok || len(warnings) != 1 || warnings[0] != "apenas mcp" {
		t.Fatalf("config_warnings = %#v", result["config_warnings"])
	}
}

func TestSituationUpdateUnknownIsNull(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.updateProbe = func(context.Context, selfupdate.Input) selfupdate.Status {
		return selfupdate.Status{
			FetchState:               "skipped",
			CoordinatorState:         "unknown",
			BinaryDiskState:          "unknown",
			DaemonState:              "unknown",
			AIWUpdateState:           "unknown",
			OriginMainState:          "unknown",
			ConfigState:              "unknown",
			CoordinatorOutdatedState: "unknown",
			NeedsBuildState:          "unknown",
		}
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("unknown não pode gerar erro JSON-RPC: %+v", response.Error)
	}
	result := toolStructured(t, response)
	update, ok := result["update"].(map[string]any)
	if !ok {
		t.Fatalf("update ausente: %+v", result)
	}
	for _, key := range []string{"aiw_update_available", "origin_main_advanced", "config_changed", "coordinator_outdated", "needs_build", "needs_restart"} {
		if update[key] != nil {
			t.Fatalf("update[%s] = %#v, esperado null", key, update[key])
		}
	}
}

func TestSituationAndStatusExposeRetainedControlOperations(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := ops.Enqueue(control.ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)
	for _, response := range responses {
		structured := toolStructured(t, response)
		controlBlock := structured["control"].(map[string]any)
		if controlBlock["paused"] != true {
			t.Fatalf("control.paused = %v", controlBlock["paused"])
		}
		if int(controlBlock["retained_count"].(float64)) != 1 {
			t.Fatalf("retained_count = %v", controlBlock["retained_count"])
		}
		retained := controlBlock["retained_operations"].([]any)
		if len(retained) != 1 {
			t.Fatalf("retained_operations = %+v", retained)
		}
		item := retained[0].(map[string]any)
		if item["status"] != control.StatusQueued || item["reason"] != control.RetainedReason {
			t.Fatalf("retained item = %+v", item)
		}
	}

	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != control.StatusQueued {
		t.Fatalf("operação deixou de estar queued: %+v", stored)
	}

	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	input = strings.Join([]string{
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"situation","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
	}, "\n") + "\n"
	for _, response := range serve(t, server, input) {
		structured := toolStructured(t, response)
		controlBlock := structured["control"].(map[string]any)
		if controlBlock["paused"] != false {
			t.Fatalf("control.paused sem pausa = %v", controlBlock["paused"])
		}
		if int(controlBlock["retained_count"].(float64)) != 0 {
			t.Fatalf("retained_count sem pausa = %v", controlBlock["retained_count"])
		}
		retained, ok := controlBlock["retained_operations"].([]any)
		if !ok || len(retained) != 0 {
			t.Fatalf("retained_operations sem pausa = %+v", controlBlock["retained_operations"])
		}
	}
}

func TestResumeToolEnqueuesDuringGlobalPause(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}

	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resume","arguments":{"run_id":"run-1"}}}`+"\n")[0]
	structured := toolStructured(t, response)
	operation, ok := structured["operation"].(map[string]any)
	if !ok || operation["status"] != control.StatusQueued {
		t.Fatalf("operation = %+v", structured["operation"])
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 1 || operations[0].Status != control.StatusQueued {
		t.Fatalf("operações = %+v", operations)
	}
}

func TestResumeBusyOnlySameRun(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Enqueue(control.ActionResume, "run-1", nil); err != nil {
		t.Fatal(err)
	}

	responses := serve(t, server, strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resume","arguments":{"run_id":"run-1"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"resume","arguments":{"run_id":"run-2"}}}`,
	}, "\n")+"\n")
	var busy struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(responses[0].Result, &busy); err != nil {
		t.Fatal(err)
	}
	if !busy.IsError || len(busy.Content) == 0 || busy.Content[0].Text != busyRunMessage("run-1") {
		t.Fatalf("resume da run ocupada = %+v", busy)
	}
	accepted := toolStructured(t, responses[1])
	operation, ok := accepted["operation"].(map[string]any)
	if !ok || operation["status"] != control.StatusQueued || operation["run_id"] != "run-2" {
		t.Fatalf("resume de outra run = %+v", accepted["operation"])
	}
}

func TestOperationShowResumeAllChildren(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	child, err := ops.Enqueue(control.ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := ops.Enqueue(control.ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.Finish(parent.ID, control.StatusSucceeded, map[string]any{
		"count": 1,
		"runs": []map[string]any{
			{"run_id": "run-1", "status": "enqueued", "operation_id": child.ID},
		},
	}, ""); err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"operation_show","arguments":{"operation_id":"` + parent.ID + `"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"operation_show","arguments":{"operation_id":"` + child.ID + `"}}}`,
	}, "\n") + "\n"
	responses := serve(t, server, input)

	parentResult := toolStructured(t, responses[0])
	if parentResult["action"] != control.ActionResumeAll || parentResult["status"] != control.StatusSucceeded {
		t.Fatalf("operation_show do pai = %+v", parentResult)
	}
	result, ok := parentResult["result"].(map[string]any)
	if !ok {
		t.Fatalf("result do pai ausente: %+v", parentResult)
	}
	runs, ok := result["runs"].([]any)
	if !ok || len(runs) != 1 {
		t.Fatalf("result.runs = %#v", result["runs"])
	}
	entry := runs[0].(map[string]any)
	if entry["run_id"] != "run-1" || entry["status"] != "enqueued" || entry["operation_id"] != child.ID {
		t.Fatalf("result.runs[0] = %+v", entry)
	}

	childResult := toolStructured(t, responses[1])
	if childResult["action"] != control.ActionResume || childResult["run_id"] != "run-1" {
		t.Fatalf("operation_show da filha = %+v", childResult)
	}
}

func TestStatusIncludesControlOperations(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	running, err := ops.Enqueue(control.ActionResume, "run-running", nil)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := ops.ClaimNext(); err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	queued, err := ops.Enqueue(control.ActionResume, "run-queued", nil)
	if err != nil {
		t.Fatal(err)
	}
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status","arguments":{}}}`+"\n")
	status := toolStructured(t, responses[0])
	controlOperations := status["control_operations"].([]any)
	if len(controlOperations) != 2 {
		t.Fatalf("control_operations = %+v", controlOperations)
	}
	seen := map[string]string{}
	for _, raw := range controlOperations {
		entry := raw.(map[string]any)
		seen[entry["id"].(string)] = entry["status"].(string)
		if _, ok := entry["action"]; !ok {
			t.Fatalf("operação sem action: %+v", entry)
		}
		if _, ok := entry["run_id"]; !ok {
			t.Fatalf("operação sem run_id: %+v", entry)
		}
		if _, ok := entry["requested_at"]; !ok {
			t.Fatalf("operação sem requested_at: %+v", entry)
		}
		if _, ok := entry["started_at"]; !ok {
			t.Fatalf("operação sem started_at: %+v", entry)
		}
	}
	if seen[running.ID] != control.StatusRunning {
		t.Fatalf("operação running = %+v", seen)
	}
	if seen[queued.ID] != control.StatusQueued {
		t.Fatalf("operação queued = %+v", seen)
	}
	summary := status["control_summary"].(map[string]any)
	if int(summary["active_control_operations"].(float64)) != 1 {
		t.Fatalf("control_summary = %+v", summary)
	}
	if int(summary["queued_control_operations"].(float64)) != 1 {
		t.Fatalf("control_summary = %+v", summary)
	}
	if int(summary["control_workers"].(float64)) < 1 {
		t.Fatalf("control_workers = %+v", summary)
	}
}

func newFolderTestServer(t *testing.T) (*Server, *config.Config, *state.Store) {
	t.Helper()
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "folder"
	enabled := true
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks", DoneDir: "./tasks/done", WriteBack: &enabled},
	}
	if err := os.MkdirAll(filepath.Join(cfg.Root, "tasks", "done"), 0o755); err != nil {
		t.Fatal(err)
	}
	return server, cfg, store
}

func writeFolderTask(t *testing.T, cfg *config.Config, dir, id, title string) string {
	t.Helper()
	path := filepath.Join(cfg.Root, dir, id+".md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nid: " + id + "\ntitle: " + title + "\n---\ncorpo\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func callSetDependencies(t *testing.T, server *Server, id string, deps []string) map[string]any {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"issue_id": id, "depends_on": deps})
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_dependencies","arguments":` + string(payload) + `}}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("respostas = %+v", responses)
	}
	return toolStructured(t, responses[0])
}

func stringSlice(t *testing.T, value any) []string {
	t.Helper()
	raw, ok := value.([]any)
	if !ok {
		t.Fatalf("valor não é array: %#v", value)
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("item não é string: %#v", item)
		}
		out = append(out, text)
	}
	return out
}

func TestSetDependenciesPersistsLocalState(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "todo"}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["blocked"] != true || result["state_updated"] != true {
		t.Fatalf("result = %+v", result)
	}
	if blockedBy := stringSlice(t, result["blocked_by"]); len(blockedBy) != 1 || blockedBy[0] != "70" {
		t.Fatalf("blocked_by = %+v", result["blocked_by"])
	}
	if reason, _ := result["reason"].(string); !strings.Contains(reason, "#70 ainda não concluída") {
		t.Fatalf("reason = %q", reason)
	}

	record, found := store.Get("folder", "task-1")
	if !found {
		t.Fatal("registro não persistido")
	}
	if record.Status != "blocked" || len(record.DependsOn) != 1 || record.DependsOn[0] != "70" {
		t.Fatalf("record = %+v", record)
	}
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "70" || record.BlockedReason == "" {
		t.Fatalf("bloqueio não persistido: %+v", record)
	}

	tasksDir := filepath.Join(cfg.StateDir(), "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(tasksDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"depends_on"`) || !strings.Contains(string(data), `"blocked_by"`) {
		t.Fatalf("json sem dependências: %s", data)
	}
}

func TestSetDependenciesUpdatesSituationBlocked(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	callSetDependencies(t, server, "task-1", []string{"70"})

	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")
	result := toolStructured(t, responses[0])
	blocked, ok := result["blocked"].([]any)
	if !ok || len(blocked) != 1 {
		t.Fatalf("blocked = %#v", result["blocked"])
	}
	entry, _ := blocked[0].(map[string]any)
	if entry["id"] != "task-1" || entry["blocked_reason"] == "" {
		t.Fatalf("blocked[0] = %#v", entry)
	}
	if blockedBy := stringSlice(t, entry["blocked_by"]); len(blockedBy) != 1 || blockedBy[0] != "70" {
		t.Fatalf("blocked_by = %#v", entry["blocked_by"])
	}
}

func TestSetDependenciesRemovalUnblocks(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{
		Source:        "folder",
		ID:            "task-1",
		Status:        "blocked",
		DependsOn:     []string{"70"},
		BlockedBy:     []string{"70"},
		BlockedReason: "#70 ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{})
	if result["blocked"] != false || result["state_updated"] != true {
		t.Fatalf("result = %+v", result)
	}
	if len(stringSlice(t, result["blocked_by"])) != 0 {
		t.Fatalf("blocked_by = %+v", result["blocked_by"])
	}
	if reason, _ := result["reason"].(string); reason != "" {
		t.Fatalf("reason = %q", reason)
	}
	if deps := stringSlice(t, result["depends_on"]); len(deps) != 0 {
		t.Fatalf("depends_on = %+v", result["depends_on"])
	}

	record, _ := store.Get("folder", "task-1")
	if record.Status != "todo" || len(record.DependsOn) != 0 || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record = %+v", record)
	}

	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")
	situation := toolStructured(t, responses[0])
	if blocked, _ := situation["blocked"].([]any); len(blocked) != 0 {
		t.Fatalf("blocked = %#v", situation["blocked"])
	}
}

func TestSetDependenciesQueuedPreserved(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks/done", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "queued"}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["blocked"] != false {
		t.Fatalf("result = %+v", result)
	}
	if len(stringSlice(t, result["blocked_by"])) != 0 {
		t.Fatalf("blocked_by = %+v", result["blocked_by"])
	}
	record, _ := store.Get("folder", "task-1")
	if record.Status != "queued" || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record = %+v", record)
	}
}

func TestSetDependenciesMissingDependencyBlocks(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "todo"}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"999"})
	if result["blocked"] != true {
		t.Fatalf("result = %+v", result)
	}
	if blockedBy := stringSlice(t, result["blocked_by"]); len(blockedBy) != 1 || blockedBy[0] != "999" {
		t.Fatalf("blocked_by = %+v", result["blocked_by"])
	}
	if reason, _ := result["reason"].(string); !strings.Contains(reason, "dependência #999 não encontrada") {
		t.Fatalf("reason = %q", reason)
	}
	record, _ := store.Get("folder", "task-1")
	if record.Status != "blocked" || !strings.Contains(record.BlockedReason, "dependência #999 não encontrada") {
		t.Fatalf("record = %+v", record)
	}
}

func TestSetDependenciesDoneDependencyUnblocks(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks/done", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{
		Source:        "folder",
		ID:            "task-1",
		Status:        "blocked",
		DependsOn:     []string{"70"},
		BlockedBy:     []string{"70"},
		BlockedReason: "#70 ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["blocked"] != false {
		t.Fatalf("result = %+v", result)
	}
	record, _ := store.Get("folder", "task-1")
	if record.Status != "todo" || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record = %+v", record)
	}
}

func TestSetDependenciesMaterializesUncollectedTask(t *testing.T) {
	server, cfg, _ := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-2", "Tarefa 2")

	result := callSetDependencies(t, server, "task-2", []string{"999"})
	if result["blocked"] != true || result["state_updated"] != true {
		t.Fatalf("result = %+v", result)
	}
	record, found := server.store.Get("folder", "task-2")
	if !found {
		t.Fatal("registro não materializado")
	}
	if record.Title != "Tarefa 2" || record.ContentHash == "" {
		t.Fatalf("record = %+v", record)
	}
	if !strings.HasPrefix(record.Key, "folder:") || !strings.HasSuffix(record.Key, ":task-2") {
		t.Fatalf("key = %q", record.Key)
	}
	if record.Status != "blocked" {
		t.Fatalf("status = %q", record.Status)
	}
	entry := filepath.Join(cfg.StateDir(), "tasks")
	entries, err := os.ReadDir(entry)
	if err != nil || len(entries) == 0 {
		t.Fatalf("entries = %+v, err=%v", entries, err)
	}
}

func TestSetDependenciesIdempotent(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-1", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	callSetDependencies(t, server, "task-1", []string{"70"})
	before, _ := store.Get("folder", "task-1")

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["state_updated"] != false {
		t.Fatalf("result = %+v", result)
	}
	after, _ := store.Get("folder", "task-1")
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("updated_at mudou: %v -> %v", before.UpdatedAt, after.UpdatedAt)
	}
}

func TestSetDependenciesPreservesNonEligible(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{
		Key:           "folder:custom:task-1",
		Source:        "folder",
		ID:            "task-1",
		Title:         "Tarefa 1",
		ContentHash:   "hash",
		Status:        "running",
		RunID:         "run-1",
		BlockedBy:     []string{"old"},
		BlockedReason: "motivo antigo",
	}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["state_updated"] != true || result["blocked"] != false {
		t.Fatalf("result = %+v", result)
	}
	record, _ := store.Get("folder", "task-1")
	if record.Status != "running" || record.RunID != "run-1" {
		t.Fatalf("record = %+v", record)
	}
	if len(record.DependsOn) != 1 || record.DependsOn[0] != "70" {
		t.Fatalf("depends_on = %+v", record.DependsOn)
	}
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "old" || record.BlockedReason != "motivo antigo" {
		t.Fatalf("bloqueio alterado: %+v", record)
	}

	second := callSetDependencies(t, server, "task-1", []string{"70"})
	if second["state_updated"] != false {
		t.Fatalf("segunda chamada = %+v", second)
	}
}

func TestSetDependenciesSourceWithoutEditor(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	t.Setenv("JIRA_API_TOKEN", "x")
	cfg.DefaultSource = "jira"
	cfg.Sources = map[string]config.SourceConfig{
		"jira": {Driver: "jira", BaseURL: "http://example.invalid", Project: "X"},
	}
	tasksDir := filepath.Join(cfg.StateDir(), "tasks")
	before, err := os.ReadDir(tasksDir)
	if err != nil {
		t.Fatal(err)
	}

	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_dependencies","arguments":{"issue_id":"task-1","depends_on":["70"]}}}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 || responses[0].Error != nil {
		t.Fatalf("respostas = %+v", responses)
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(responses[0].Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "não suporta dependências") {
		t.Fatalf("result = %+v", result)
	}
	after, err := os.ReadDir(tasksDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("estado local alterado: antes=%d depois=%d", len(before), len(after))
	}
}

func TestSetDependenciesReconcilesDivergentState(t *testing.T) {
	server, cfg, store := newFolderTestServer(t)
	writeFolderTask(t, cfg, "tasks", "task-1", "Tarefa 1")
	writeFolderTask(t, cfg, "tasks", "70", "Dependência 70")
	if err := store.Put(state.TaskRecord{
		Key:           "folder:custom:task-1",
		Source:        "folder",
		ID:            "task-1",
		Title:         "Tarefa 1",
		ContentHash:   "hash",
		Status:        "blocked",
		DependsOn:     []string{"old"},
		BlockedBy:     []string{"old"},
		BlockedReason: "#old ainda não concluída",
	}); err != nil {
		t.Fatal(err)
	}

	result := callSetDependencies(t, server, "task-1", []string{"70"})
	if result["blocked"] != true || result["state_updated"] != true {
		t.Fatalf("result = %+v", result)
	}
	record, _ := store.Get("folder", "task-1")
	if len(record.DependsOn) != 1 || record.DependsOn[0] != "70" {
		t.Fatalf("depends_on = %+v", record.DependsOn)
	}
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "70" {
		t.Fatalf("blocked_by = %+v", record.BlockedBy)
	}
}

func TestDaemonStartRejectsInvalidPrompt(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cfg.DefaultSource = "folder"
	cfg.Defaults.Workers = 1
	cfg.Defaults.ControlWorkers = 1
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks"},
	}
	promptsDir := filepath.Join(cfg.Root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(promptsDir, "implement.md")
	if err := os.WriteFile(promptPath, []byte("{{ .NaoExiste }}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_start","arguments":{"confirm":true,"source":"folder"}}}` + "\n"
	response := serve(t, server, call)[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("daemon_start com prompt inválido deveria retornar isError")
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	if !strings.Contains(text, promptPath) || !strings.Contains(text, "NaoExiste") {
		t.Fatalf("erro sem caminho/motivo: %q", text)
	}
}
