package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"gopkg.in/yaml.v3"
)

func TestReportExposesScopeAmendments(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	key := "folder:" + cfg.Root + ":scope"
	created := time.Now().UTC().Add(-time.Minute)
	run := &pipeline.RunState{
		ID:        "run-scope-report",
		Task:      source.Task{Source: "folder", ExternalID: "scope", Title: "Scope", ClaimKey: key},
		Source:    "folder",
		Status:    "paused",
		Stage:     "review",
		CreatedAt: created,
		ScopeAmendments: []pipeline.ScopeAmendment{{
			Paths:     []string{"internal/worktree/snapshot_test.go"},
			Feedback:  "normalizar umask",
			Round:     1,
			Origin:    pipeline.ScopeAmendmentOriginHuman,
			CreatedAt: created,
		}},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	putRecord(t, store, "scope", "paused", run.ID, key)

	built, err := Build(cfg, store, Options{Source: "folder"})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Tasks) != 1 || len(built.Tasks[0].ScopeAmendments) != 1 {
		t.Fatalf("tasks = %+v", built.Tasks)
	}
	if built.Tasks[0].ScopeAmendments[0].Feedback != "normalizar umask" || built.Tasks[0].ScopeAmendments[0].Paths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("scope_amendments = %+v", built.Tasks[0].ScopeAmendments)
	}
	data, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"scope_amendments"`) || !strings.Contains(string(data), "normalizar umask") {
		t.Fatalf("json sem scope_amendments: %s", data)
	}
	yamlData, err := yaml.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(yamlData), "scope_amendments") || !strings.Contains(string(yamlData), "normalizar umask") {
		t.Fatalf("yaml sem scope_amendments: %s", yamlData)
	}

	// Run sem emendas omite o campo.
	emptyCfg := testConfig(t)
	emptyStore, err := state.Open(emptyCfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	emptyKey := "folder:" + emptyCfg.Root + ":empty"
	emptyRun := &pipeline.RunState{
		ID:        "run-scope-empty",
		Task:      source.Task{Source: "folder", ExternalID: "empty", Title: "Empty", ClaimKey: emptyKey},
		Source:    "folder",
		Status:    "paused",
		Stage:     "review",
		CreatedAt: created,
	}
	if err := pipeline.SaveRun(emptyCfg, emptyRun); err != nil {
		t.Fatal(err)
	}
	putRecord(t, emptyStore, "empty", "paused", emptyRun.ID, emptyKey)
	builtEmpty, err := Build(emptyCfg, emptyStore, Options{Source: "folder"})
	if err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(builtEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "scope_amendments") {
		t.Fatalf("json sem emendas contém scope_amendments: %s", data)
	}
	yamlData, err = yaml.Marshal(builtEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(yamlData), "scope_amendments") {
		t.Fatalf("yaml sem emendas contém scope_amendments: %s", yamlData)
	}
}
