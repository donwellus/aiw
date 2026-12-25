package mcpserver

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestMCPSituationAndRunShowReviewProgress(t *testing.T) {
	server, cfg, store := newTestServer(t)
	runs := []*pipeline.RunState{
		{
			ID:             "run-review-progress",
			Task:           source.Task{Source: "folder", ExternalID: "task-progress", Title: "Com progresso", ClaimKey: "folder:task-progress"},
			Source:         "folder",
			Repo:           cfg.Root,
			Status:         "running",
			Stage:          "review",
			ReviewProgress: &pipeline.ReviewProgressState{Round: 1, Step: pipeline.ReviewStepReview, Part: 2, Total: 5},
			Gates:          map[string]string{},
		},
		{
			ID:             "run-review-legacy",
			Task:           source.Task{Source: "folder", ExternalID: "task-legacy", Title: "Legado", ClaimKey: "folder:task-legacy"},
			Source:         "folder",
			Repo:           cfg.Root,
			Status:         "paused",
			Stage:          "review",
			ReviewProgress: &pipeline.ReviewProgressState{Round: 0, Step: pipeline.ReviewStepReview},
			Gates:          map[string]string{},
		},
		{
			ID:     "run-review-none",
			Task:   source.Task{Source: "folder", ExternalID: "task-none", Title: "Sem progresso", ClaimKey: "folder:task-none"},
			Source: "folder",
			Repo:   cfg.Root,
			Status: "paused",
			Stage:  "review",
			Gates:  map[string]string{},
		},
	}
	statuses := map[string]string{
		"run-review-progress": "running",
		"run-review-legacy":   "paused",
		"run-review-none":     "paused",
	}
	for _, run := range runs {
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		if err := store.Put(state.TaskRecord{
			Source: "folder",
			ID:     run.Task.ExternalID,
			Status: statuses[run.ID],
			RunID:  run.ID,
			Title:  run.Task.Title,
		}); err != nil {
			t.Fatal(err)
		}
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	progressEntry := situationEntryByID(t, situation, "running", "task-progress")
	progress, ok := progressEntry["review_progress"].(map[string]any)
	if !ok {
		t.Fatalf("situation sem review_progress: %#v", progressEntry)
	}
	if progress["round"] != float64(1) || progress["step"] != "review" || progress["part"] != float64(2) || progress["total"] != float64(5) {
		t.Fatalf("situation review_progress = %#v", progress)
	}
	if _, ok := progress["blockers"]; ok {
		t.Fatalf("blockers vazio deveria ser omitido: %#v", progress)
	}
	legacyEntry := situationEntryByID(t, situation, "paused", "task-legacy")
	legacyProgress, ok := legacyEntry["review_progress"].(map[string]any)
	if !ok {
		t.Fatalf("situation legado sem review_progress: %#v", legacyEntry)
	}
	if legacyProgress["round"] != float64(0) || legacyProgress["step"] != "review" {
		t.Fatalf("situation legado = %#v", legacyProgress)
	}
	for _, key := range []string{"part", "total"} {
		if _, ok := legacyProgress[key]; ok {
			t.Fatalf("situation legado não deveria ter %s: %#v", key, legacyProgress)
		}
	}
	noneEntry := situationEntryByID(t, situation, "paused", "task-none")
	if _, ok := noneEntry["review_progress"]; ok {
		t.Fatalf("situation sem progresso não deveria ter review_progress: %#v", noneEntry)
	}
	for _, entry := range []map[string]any{progressEntry, legacyEntry, noneEntry} {
		for key := range entry {
			if strings.HasPrefix(key, "review_") && key != "review_progress" {
				t.Fatalf("campo plano inesperado em situation: %q (%#v)", key, entry)
			}
		}
	}

	shown := callToolResponse(t, server, "run_show", `{"run_id":"run-review-progress"}`)
	runData, _ := shown["run"].(map[string]any)
	runProgress, ok := runData["review_progress"].(map[string]any)
	if !ok {
		t.Fatalf("run_show sem review_progress: %#v", shown)
	}
	if runProgress["round"] != float64(1) || runProgress["step"] != "review" || runProgress["part"] != float64(2) || runProgress["total"] != float64(5) {
		t.Fatalf("run_show review_progress = %#v", runProgress)
	}
	if _, ok := runProgress["blockers"]; ok {
		t.Fatalf("run_show blockers vazio deveria ser omitido: %#v", runProgress)
	}

	shownLegacy := callToolResponse(t, server, "run_show", `{"run_id":"run-review-legacy"}`)
	legacyRunData, _ := shownLegacy["run"].(map[string]any)
	legacyRunProgress, ok := legacyRunData["review_progress"].(map[string]any)
	if !ok {
		t.Fatalf("run_show legado sem review_progress: %#v", shownLegacy)
	}
	for _, key := range []string{"part", "total"} {
		if _, ok := legacyRunProgress[key]; ok {
			t.Fatalf("run_show legado não deveria ter %s: %#v", key, legacyRunProgress)
		}
	}

	shownNone := callToolResponse(t, server, "run_show", `{"run_id":"run-review-none"}`)
	noneRunData, _ := shownNone["run"].(map[string]any)
	if _, ok := noneRunData["review_progress"]; ok {
		t.Fatalf("run_show sem progresso não deveria ter review_progress: %#v", shownNone)
	}
}
