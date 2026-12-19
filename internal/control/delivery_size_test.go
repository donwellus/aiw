package control

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func readControlEvents(t *testing.T, cfgRoot, runID string) []map[string]any {
	t.Helper()
	path := filepath.Join(cfgRoot, ".aiw", "runs", runID, "events.jsonl")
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

func findControlEvent(events []map[string]any, name string) map[string]any {
	for _, event := range events {
		if event["name"] == name {
			return event
		}
	}
	return nil
}

func TestApproveSizePersistsAndEmitsEvents(t *testing.T) {
	cfg := testConfig(t)
	run := &pipeline.RunState{
		ID:     "run-approve-size",
		Task:   source.Task{Source: "folder", ExternalID: "task-size", Title: "Tarefa"},
		Source: "folder",
		Status: "paused",
		Stage:  "review",
		Gates:  map[string]string{"spec": "approved", "plan": "approved"},
		DeliverySize: &pipeline.DeliverySizeState{
			AddedLines: 1500,
			Limit:      1000,
			Status:     "blocked",
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	approved, err := Approve(cfg, run.ID, "size")
	if err != nil {
		t.Fatalf("Approve size: %v", err)
	}
	if approved.Gates["size"] != "approved" {
		t.Fatalf("gates retornados = %+v", approved.Gates)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gates["size"] != "approved" || loaded.Gates["spec"] != "approved" || loaded.Gates["plan"] != "approved" {
		t.Fatalf("gates persistidos = %+v", loaded.Gates)
	}
	events := readControlEvents(t, cfg.Root, run.ID)
	gateEvent := findControlEvent(events, "gate.approved")
	if gateEvent == nil || gateEvent["gate"] != "size" {
		t.Fatalf("gate.approved = %+v (eventos=%+v)", gateEvent, events)
	}
	sizeEvent := findControlEvent(events, "delivery_size.approved")
	if sizeEvent == nil || sizeEvent["added_lines"] != float64(1500) || sizeEvent["limit"] != float64(1000) {
		t.Fatalf("delivery_size.approved = %+v", sizeEvent)
	}
}

func TestApproveSizeFallbackWithoutEvaluation(t *testing.T) {
	cfg := testConfig(t)
	limit := 2500
	cfg.Delivery.MaxAddedLines = &limit
	run := &pipeline.RunState{
		ID:     "run-approve-size-fallback",
		Task:   source.Task{Source: "folder", ExternalID: "task-size-2", Title: "Tarefa"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		Gates:  map[string]string{},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := Approve(cfg, run.ID, "size"); err != nil {
		t.Fatalf("Approve size: %v", err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gates["size"] != "approved" {
		t.Fatalf("gate size = %q", loaded.Gates["size"])
	}
	events := readControlEvents(t, cfg.Root, run.ID)
	sizeEvent := findControlEvent(events, "delivery_size.approved")
	if sizeEvent == nil || sizeEvent["added_lines"] != float64(0) || sizeEvent["limit"] != float64(2500) {
		t.Fatalf("delivery_size.approved fallback = %+v", sizeEvent)
	}
}

func TestApproveInvalidGateListsSize(t *testing.T) {
	cfg := testConfig(t)
	run := &pipeline.RunState{ID: "run-approve-invalid", Status: "paused", Gates: map[string]string{}}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := Approve(cfg, run.ID, "unknown"); err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("erro = %v; esperado listar size", err)
	}
	// Gates existentes mantêm o comportamento (sem eventos de aprovação).
	if _, err := Approve(cfg, run.ID, "spec"); err != nil {
		t.Fatalf("Approve spec: %v", err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gates["spec"] != "approved" {
		t.Fatalf("gates = %+v", loaded.Gates)
	}
	if events := readControlEvents(t, cfg.Root, run.ID); len(events) != 0 {
		t.Fatalf("gates existentes não deveriam emitir eventos: %+v", events)
	}
}
