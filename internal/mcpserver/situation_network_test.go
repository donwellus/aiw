package mcpserver

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestSituationIncludesWaitingNetwork(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:     "run-net",
		Task:   source.Task{Source: "folder", ExternalID: "net", Title: "Rede"},
		Source: "folder",
		Status: "waiting_network",
		Stage:  "intake",
		Error:  "error connecting to api.github.com",
		Network: &pipeline.NetworkState{
			Operation:   "gh",
			Attempts:    2,
			LastError:   "error connecting to api.github.com",
			NextRetryAt: time.Now().UTC().Add(time.Minute),
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "net", Status: "waiting_network", RunID: run.ID, Title: "Rede"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "situation", `{}`)
	waiting, ok := result["waiting_network"].([]any)
	if !ok || len(waiting) != 1 {
		t.Fatalf("waiting_network = %#v", result["waiting_network"])
	}
	entry, _ := waiting[0].(map[string]any)
	if entry["id"] != "net" || entry["status"] != "waiting_network" {
		t.Fatalf("entry = %#v", entry)
	}
	network, ok := entry["network"].(map[string]any)
	if !ok || network["operation"] != "gh" {
		t.Fatalf("network = %#v", entry["network"])
	}
	if entry["reason"] == "" {
		t.Fatalf("esperava motivo: %#v", entry)
	}
}
