package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestRunShowAndSituationExposeBaseUpdate(t *testing.T) {
	server, cfg, store := newTestServer(t)
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:     "run-base-update",
		Task:   source.Task{Source: "folder", ExternalID: "task-bu", Title: "Base update", ClaimKey: "folder:task-bu"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		BaseUpdate: &pipeline.BaseUpdateState{
			Behind:            true,
			BaseKind:          pipeline.BaseUpdateKindDefaultBranch,
			Policy:            pipeline.BaseUpdatePolicyWhenApproved,
			Status:            pipeline.BaseUpdateStatusDeferred,
			Reason:            pipeline.BaseUpdateReasonApprovalRequired,
			NextCondition:     pipeline.BaseUpdateNextApproval,
			ApprovalDismissed: true,
			Head:              "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Base:              "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Attempted: []pipeline.BaseUpdateAttempt{
				{Head: "cccccccccccccccccccccccccccccccccccccccc", Base: "dddddddddddddddddddddddddddddddddddddddd"},
			},
			UpdatedAt: now,
		},
		CreatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-bu", Status: "paused", RunID: run.ID, Title: "Base update"}); err != nil {
		t.Fatal(err)
	}

	shown := callToolResponse(t, server, "run_show", `{"run_id":"run-base-update"}`)
	runData, ok := shown["run"].(map[string]any)
	if !ok {
		t.Fatalf("run = %#v", shown["run"])
	}
	bu, ok := runData["base_update"].(map[string]any)
	if !ok {
		t.Fatalf("run_show sem base_update: %#v", runData)
	}
	wantStrings := map[string]string{
		"base_kind":      pipeline.BaseUpdateKindDefaultBranch,
		"policy":         pipeline.BaseUpdatePolicyWhenApproved,
		"status":         pipeline.BaseUpdateStatusDeferred,
		"reason":         pipeline.BaseUpdateReasonApprovalRequired,
		"next_condition": pipeline.BaseUpdateNextApproval,
		"head":           run.BaseUpdate.Head,
		"base":           run.BaseUpdate.Base,
	}
	for key, want := range wantStrings {
		if got, _ := bu[key].(string); got != want {
			t.Fatalf("run_show base_update.%s = %#v, esperado %q (%#v)", key, bu[key], want, bu)
		}
	}
	if behind, _ := bu["behind"].(bool); !behind {
		t.Fatalf("run_show base_update.behind = %#v", bu["behind"])
	}
	if dismissed, _ := bu["approval_dismissed"].(bool); !dismissed {
		t.Fatalf("run_show base_update.approval_dismissed = %#v", bu["approval_dismissed"])
	}
	attempted, _ := bu["attempted"].([]any)
	if len(attempted) != 1 {
		t.Fatalf("run_show base_update.attempted = %#v", bu["attempted"])
	}

	// situation deve ler apenas run.json; um gh falso que registre chamadas
	// prova que nenhuma consulta ao GitHub é feita.
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "gh-called")
	script := "#!/bin/sh\necho called >> \"$GH_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_MARKER", marker)

	situation := callToolResponse(t, server, "situation", `{}`)
	paused, _ := situation["paused"].([]any)
	found := false
	for _, raw := range paused {
		entry, ok := raw.(map[string]any)
		if !ok || entry["id"] != "task-bu" {
			continue
		}
		found = true
		entryBU, ok := entry["base_update"].(map[string]any)
		if !ok {
			t.Fatalf("situation sem base_update: %#v", entry)
		}
		for key, want := range wantStrings {
			if got, _ := entryBU[key].(string); got != want {
				t.Fatalf("situation base_update.%s = %#v, esperado %q (%#v)", key, entryBU[key], want, entryBU)
			}
		}
		if behind, _ := entryBU["behind"].(bool); !behind {
			t.Fatalf("situation base_update.behind = %#v", entryBU["behind"])
		}
		if dismissed, _ := entryBU["approval_dismissed"].(bool); !dismissed {
			t.Fatalf("situation base_update.approval_dismissed = %#v", entryBU["approval_dismissed"])
		}
		attempted, _ := entryBU["attempted"].([]any)
		if len(attempted) != 1 {
			t.Fatalf("situation base_update.attempted = %#v", entryBU["attempted"])
		}
	}
	if !found {
		t.Fatalf("tarefa task-bu ausente de situation.paused: %#v", paused)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("situation consultou gh/GitHub; deveria ler apenas run.json")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestRunShowAndSituationOmitNilBaseUpdate(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:        "run-base-update-none",
		Task:      source.Task{Source: "folder", ExternalID: "task-bu-none", Title: "Sem base update", ClaimKey: "folder:task-bu-none"},
		Source:    "folder",
		Status:    "paused",
		Stage:     "deliver",
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-bu-none", Status: "paused", RunID: run.ID, Title: "Sem base update"}); err != nil {
		t.Fatal(err)
	}
	shown := callToolResponse(t, server, "run_show", `{"run_id":"run-base-update-none"}`)
	runData, _ := shown["run"].(map[string]any)
	if _, exists := runData["base_update"]; exists {
		t.Fatalf("run_show deveria omitir base_update nulo: %#v", runData["base_update"])
	}
	situation := callToolResponse(t, server, "situation", `{}`)
	paused, _ := situation["paused"].([]any)
	found := false
	for _, raw := range paused {
		entry, ok := raw.(map[string]any)
		if !ok || entry["id"] != "task-bu-none" {
			continue
		}
		found = true
		if _, exists := entry["base_update"]; exists {
			t.Fatalf("situation deveria omitir base_update nulo: %#v", entry["base_update"])
		}
	}
	if !found {
		t.Fatalf("tarefa task-bu-none ausente de situation.paused: %#v", paused)
	}
	// Garante também que o JSON serializado omite a chave (omitempty).
	rawShown := callToolResponseRaw(t, server, "run_show", `{"run_id":"run-base-update-none"}`)
	if strings.Contains(string(rawShown.Result), `"base_update"`) {
		t.Fatalf("resposta bruta de run_show contém base_update nulo: %s", rawShown.Result)
	}
}
