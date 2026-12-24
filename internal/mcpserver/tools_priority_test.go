package mcpserver

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pause"
)

func callToolResponseRaw(t *testing.T, server *Server, name, rawArgs string) testResponse {
	t.Helper()
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + rawArgs + `}}` + "\n"
	responses := serve(t, server, input)
	if len(responses) != 1 {
		t.Fatalf("respostas = %d, esperado 1", len(responses))
	}
	return responses[0]
}

func toolIsError(t *testing.T, response testResponse) bool {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result.IsError
}

func TestOperationPriorityCatalogAndSchema(t *testing.T) {
	var found map[string]any
	for _, tool := range toolDefinitions(true) {
		if tool["name"] == "operation_priority" {
			found = tool
			break
		}
	}
	if found == nil {
		t.Fatal("operation_priority ausente no catálogo de escrita")
	}
	for _, tool := range toolDefinitions(false) {
		if tool["name"] == "operation_priority" {
			t.Fatalf("operation_priority não deveria estar no catálogo read-only: %+v", tool)
		}
	}
	if !writeTool("operation_priority") {
		t.Fatal("operation_priority deveria ser writeTool")
	}
	annotations, ok := found["annotations"].(map[string]any)
	if !ok || annotations["readOnlyHint"] != false {
		t.Fatalf("annotations = %+v", found["annotations"])
	}
	schema, ok := found["inputSchema"].(map[string]any)
	if !ok {
		t.Fatalf("inputSchema = %+v", found["inputSchema"])
	}
	required, _ := schema["required"].([]string)
	gotRequired := map[string]bool{}
	for _, value := range required {
		gotRequired[value] = true
	}
	if !gotRequired["operation_id"] || !gotRequired["priority"] {
		t.Fatalf("required = %+v", required)
	}
	properties, _ := schema["properties"].(map[string]any)
	operationID, _ := properties["operation_id"].(map[string]any)
	priority, _ := properties["priority"].(map[string]any)
	if operationID["type"] != "string" || priority["type"] != "integer" {
		t.Fatalf("properties = %+v", properties)
	}
}

func TestOperationPriorityTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := ops.Enqueue(control.ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	requestedAt := operation.RequestedAt

	result := callToolResponse(t, server, "operation_priority",
		`{"operation_id":"`+operation.ID+`","priority":10}`)
	if got, _ := result["priority"].(float64); got != 10 {
		t.Fatalf("priority = %v, esperado 10", result["priority"])
	}
	if result["status"] != control.StatusQueued {
		t.Fatalf("status = %v", result["status"])
	}
	parsedRequested, err := time.Parse(time.RFC3339Nano, result["requested_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if !parsedRequested.Equal(requestedAt) {
		t.Fatalf("requested_at alterado: %v != %v", parsedRequested, requestedAt)
	}
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 10 || !stored.RequestedAt.Equal(requestedAt) {
		t.Fatalf("persistência = %+v", stored)
	}

	result = callToolResponse(t, server, "operation_priority",
		`{"operation_id":"`+operation.ID+`","priority":-3}`)
	if got, _ := result["priority"].(float64); got != -3 {
		t.Fatalf("priority negativo = %v, esperado -3", result["priority"])
	}
}

func TestOperationPriorityToolRejections(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-running", control.ActionResume, "run-running", control.StatusRunning, t1)
	writeControlOperationJSON(t, cfg, "op-succeeded", control.ActionResume, "run-succeeded", control.StatusSucceeded, t1)
	writeControlOperationJSON(t, cfg, "op-failed", control.ActionResume, "run-failed", control.StatusFailed, t1)
	writeControlOperationJSON(t, cfg, "op-canceled", control.ActionResume, "run-canceled", control.StatusCanceled, t1)

	for _, id := range []string{"op-running", "op-succeeded", "op-failed", "op-canceled", "bad", "op-missing"} {
		response := callToolResponseRaw(t, server, "operation_priority",
			`{"operation_id":"`+id+`","priority":10}`)
		if !toolIsError(t, response) {
			t.Fatalf("operation_priority(%s) deveria retornar toolError: %s", id, response.Result)
		}
	}

	missingPriority := callToolResponseRaw(t, server, "operation_priority", `{"operation_id":"op-running"}`)
	if missingPriority.Error == nil || missingPriority.Error.Code != -32602 {
		t.Fatalf("priority ausente deveria ser invalidParams: %+v", missingPriority)
	}
	if _, rpcErr := server.toolOperationPriority(json.RawMessage(`{bad`)); rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("JSON inválido deveria ser invalidParams: %+v", rpcErr)
	}

	readOnlyServer, _, _ := newTestServer(t)
	disabled := callToolResponseRaw(t, readOnlyServer, "operation_priority",
		`{"operation_id":"op-running","priority":10}`)
	if disabled.Error == nil || disabled.Error.Code != -32602 {
		t.Fatalf("allowWrite=false deveria bloquear: %+v", disabled)
	}
}

func TestResumeToolAppliesPriorityWithRunID(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC(), HeartbeatAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "resume", `{"run_id":"run-1","priority":7}`)
	operation, ok := result["operation"].(map[string]any)
	if !ok {
		t.Fatalf("operation ausente: %+v", result)
	}
	if got, _ := operation["priority"].(float64); got != 7 {
		t.Fatalf("priority = %v, esperado 7", operation["priority"])
	}
	args, _ := operation["args"].(map[string]any)
	if _, ok := args["priority"]; ok {
		t.Fatalf("args não deveria conter priority: %+v", args)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := ops.Get(operation["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 7 {
		t.Fatalf("persistência = %+v", stored)
	}

	result = callToolResponse(t, server, "resume", `{"run_id":"run-2"}`)
	operation, _ = result["operation"].(map[string]any)
	if _, ok := operation["priority"]; ok {
		t.Fatalf("priority default 0 deveria ser omitida: %+v", operation)
	}
	stored, err = ops.Get(operation["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 0 {
		t.Fatalf("priority default = %d", stored.Priority)
	}
}

func TestResumeAllDoesNotPropagatePriorityTool(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC(), HeartbeatAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "resume", `{"all":true,"priority":9}`)
	operation, ok := result["operation"].(map[string]any)
	if !ok {
		t.Fatalf("operation ausente: %+v", result)
	}
	if operation["action"] != control.ActionResumeAll {
		t.Fatalf("action = %v", operation["action"])
	}
	if _, ok := operation["priority"]; ok {
		t.Fatalf("resume_all não deveria receber priority: %+v", operation)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := ops.Get(operation["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 0 {
		t.Fatalf("priority do resume_all = %d, esperado 0", stored.Priority)
	}
}

func TestOperationsAndOperationShowExposePriority(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prioritized, err := ops.Enqueue(control.ActionResume, "run-1", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	defaultOp, err := ops.Enqueue(control.ActionMerge, "run-2", nil)
	if err != nil {
		t.Fatal(err)
	}

	listed := callToolResponse(t, server, "operations", `{"limit":20}`)
	rawOps, ok := listed["operations"].([]any)
	if !ok {
		t.Fatalf("operations = %+v", listed["operations"])
	}
	byID := map[string]map[string]any{}
	for _, raw := range rawOps {
		item, _ := raw.(map[string]any)
		if id, _ := item["id"].(string); id != "" {
			byID[id] = item
		}
	}
	if got, _ := byID[prioritized.ID]["priority"].(float64); got != 5 {
		t.Fatalf("priority em operations = %v", byID[prioritized.ID]["priority"])
	}
	if _, ok := byID[defaultOp.ID]["priority"]; ok {
		t.Fatalf("priority 0 deveria ser omitida em operations: %+v", byID[defaultOp.ID])
	}

	show := callToolResponse(t, server, "operation_show", `{"operation_id":"`+prioritized.ID+`"}`)
	if got, _ := show["priority"].(float64); got != 5 {
		t.Fatalf("priority em operation_show = %v", show["priority"])
	}
	showDefault := callToolResponse(t, server, "operation_show", `{"operation_id":"`+defaultOp.ID+`"}`)
	if _, ok := showDefault["priority"]; ok {
		t.Fatalf("priority 0 deveria ser omitida em operation_show: %+v", showDefault)
	}

	status := callToolResponse(t, server, "status", `{}`)
	controlOps, ok := status["control_operations"].([]any)
	if !ok || len(controlOps) != 2 {
		t.Fatalf("control_operations = %+v", status["control_operations"])
	}
	for _, raw := range controlOps {
		item, _ := raw.(map[string]any)
		switch item["id"] {
		case prioritized.ID:
			if got, _ := item["priority"].(float64); got != 5 {
				t.Fatalf("priority em control_operations = %v", item["priority"])
			}
		case defaultOp.ID:
			if _, ok := item["priority"]; ok {
				t.Fatalf("priority 0 deveria ser omitida em control_operations: %+v", item)
			}
		}
	}
}

func TestStatusAndSituationRecalculateQueueWithPriority(t *testing.T) {
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	addRunTask(t, cfg, store, "task-a", "run-a", "failed")
	addRunTask(t, cfg, store, "task-b", "run-b", "waiting_network")
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-a", control.ActionResume, "run-a", control.StatusQueued, t1)
	writeControlOperationJSON(t, cfg, "op-b", control.ActionMerge, "run-b", control.StatusQueued, t1.Add(time.Minute))

	promoted := callToolResponse(t, server, "operation_priority", `{"operation_id":"op-b","priority":5}`)
	if got, _ := promoted["priority"].(float64); got != 5 {
		t.Fatalf("promoção = %+v", promoted)
	}

	status := callToolResponse(t, server, "status", `{}`)
	b := activeTaskByID(t, status, "task-b")
	if b == nil {
		t.Fatalf("task-b ausente")
	}
	if got, _ := b["control_queued_position"].(float64); got != 1 {
		t.Fatalf("task-b position = %v, esperado 1", b["control_queued_position"])
	}
	if got, _ := b["control_queued_priority"].(float64); got != 5 {
		t.Fatalf("task-b priority = %v, esperado 5", b["control_queued_priority"])
	}
	a := activeTaskByID(t, status, "task-a")
	if a == nil {
		t.Fatalf("task-a ausente")
	}
	if got, _ := a["control_queued_position"].(float64); got != 2 {
		t.Fatalf("task-a position = %v, esperado 2", a["control_queued_position"])
	}
	if _, ok := a["control_queued_priority"]; ok {
		t.Fatalf("priority 0 deveria ser omitida: %+v", a)
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	b = situationEntryByID(t, situation, "waiting_network", "task-b")
	if b == nil {
		t.Fatalf("task-b ausente em situation")
	}
	if got, _ := b["control_queued_position"].(float64); got != 1 {
		t.Fatalf("situation task-b position = %v", b["control_queued_position"])
	}
	if got, _ := b["control_queued_priority"].(float64); got != 5 {
		t.Fatalf("situation task-b priority = %v", b["control_queued_priority"])
	}
	a = situationEntryByID(t, situation, "failed", "task-a")
	if a == nil {
		t.Fatalf("task-a ausente em situation")
	}
	if _, ok := a["control_queued_priority"]; ok {
		t.Fatalf("situation priority 0 deveria ser omitida: %+v", a)
	}

	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Enqueue(control.ActionResumeAll, "", nil, 10); err != nil {
		t.Fatal(err)
	}
	status = callToolResponse(t, server, "status", `{}`)
	b = activeTaskByID(t, status, "task-b")
	if got, _ := b["control_queued_position"].(float64); got != 2 {
		t.Fatalf("task-b position após operação sem RunID = %v, esperado 2", b["control_queued_position"])
	}
	a = activeTaskByID(t, status, "task-a")
	if got, _ := a["control_queued_position"].(float64); got != 3 {
		t.Fatalf("task-a position após operação sem RunID = %v, esperado 3", a["control_queued_position"])
	}
}

func TestSituationRetainedOperationsReflectPriorityOrder(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Enqueue(control.ActionResume, "run-1", nil); err != nil {
		t.Fatal(err)
	}
	prioritized, err := ops.Enqueue(control.ActionMerge, "run-2", nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "situation", `{}`)
	controlBlock := result["control"].(map[string]any)
	retained := controlBlock["retained_operations"].([]any)
	if len(retained) != 2 {
		t.Fatalf("retained = %+v", retained)
	}
	first := retained[0].(map[string]any)
	if first["operation_id"] != prioritized.ID || first["priority"] != float64(5) {
		t.Fatalf("primeiro retained = %+v", first)
	}
	second := retained[1].(map[string]any)
	if _, ok := second["priority"]; ok {
		t.Fatalf("priority 0 deveria ser omitida: %+v", second)
	}
	// Garante que o JSON trafegado também omite priority 0.
	response := callToolResponseRaw(t, server, "situation", `{}`)
	if strings.Contains(string(response.Result), `"priority":0`) {
		t.Fatalf("payload contém priority 0: %s", response.Result)
	}
}
