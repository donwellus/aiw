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

func TestApproveToolSchemaIncludesSize(t *testing.T) {
	tools := toolDefinitions(true)
	var approve map[string]any
	for _, tool := range tools {
		if tool["name"] == "approve" {
			approve = tool
			break
		}
	}
	if approve == nil {
		t.Fatal("tool approve ausente")
	}
	description, _ := approve["description"].(string)
	if !strings.Contains(description, "size") {
		t.Fatalf("descrição do approve sem size: %q", description)
	}
	schema, _ := approve["inputSchema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	gate, _ := properties["gate"].(map[string]any)
	enum, ok := gate["enum"].([]string)
	if !ok {
		t.Fatalf("enum de gate ausente: %#v", gate["enum"])
	}
	want := []string{"intake", "spec", "plan", "size"}
	if len(enum) != len(want) {
		t.Fatalf("enum = %v, esperado %v", enum, want)
	}
	for i := range want {
		if enum[i] != want[i] {
			t.Fatalf("enum = %v, esperado %v", enum, want)
		}
	}
}

func TestApproveToolSizeGate(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	run, err := pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	run.Status = "paused"
	run.Stage = "review"
	run.Gates = map[string]string{"spec": "approved", "plan": "approved", "size": "escalated"}
	run.DeliverySize = &pipeline.DeliverySizeState{AddedLines: 1500, Limit: 1000, Status: "blocked"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "approve", `{"run_id":"run-1","gate":"size"}`)
	if result["gate"] != "size" {
		t.Fatalf("result = %+v", result)
	}
	gates, _ := result["gates"].(map[string]any)
	if gates["size"] != "approved" || gates["spec"] != "approved" || gates["plan"] != "approved" {
		t.Fatalf("gates retornados = %+v", gates)
	}
	loaded, err := pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gates["size"] != "approved" {
		t.Fatalf("gates persistidos = %+v", loaded.Gates)
	}
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), "run-1", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	events := map[string]map[string]any{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		if name, _ := entry["name"].(string); name != "" {
			events[name] = entry
		}
	}
	gateEvent := events["gate.approved"]
	if gateEvent == nil || gateEvent["gate"] != "size" {
		t.Fatalf("gate.approved = %+v", gateEvent)
	}
	sizeEvent := events["delivery_size.approved"]
	if sizeEvent == nil || sizeEvent["added_lines"] != float64(1500) || sizeEvent["limit"] != float64(1000) {
		t.Fatalf("delivery_size.approved = %+v", sizeEvent)
	}

	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"approve","arguments":{"run_id":"run-1","gate":"invalido"}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var errorResult struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &errorResult); err != nil {
		t.Fatal(err)
	}
	if !errorResult.IsError {
		t.Fatal("gate inválido deveria retornar erro de ferramenta")
	}
	if !strings.Contains(string(response.Result), "size") {
		t.Fatalf("erro de gate inválido deveria listar size: %s", response.Result)
	}
}

func TestSituationEscalatedSizeGate(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:     "run-size-situation",
		Task:   source.Task{Source: "folder", ExternalID: "size-task", Title: "Grande"},
		Source: "folder",
		Status: "paused",
		Stage:  "review",
		Gates:  map[string]string{"spec": "approved", "plan": "approved", "size": "escalated"},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "size-task", Title: "Grande", Status: "paused", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "situation", `{}`)
	paused, _ := result["paused"].([]any)
	var entry map[string]any
	for _, item := range paused {
		candidate, _ := item.(map[string]any)
		if candidate["id"] == "size-task" {
			entry = candidate
			break
		}
	}
	if entry == nil {
		t.Fatalf("run pausada ausente: %+v", result["paused"])
	}
	if entry["gate"] != "size" {
		t.Fatalf("gate = %v, esperado size", entry["gate"])
	}
	reason, _ := entry["reason"].(string)
	if !strings.Contains(reason, "size") || !strings.Contains(reason, "delivery.max_added_lines") {
		t.Fatalf("reason = %q", reason)
	}
}
