package mcpserver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func seedExternalSyncRun(t *testing.T, cfg *config.Config, store *state.Store, runID string, ext *pipeline.ExternalSyncState) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:           runID,
		Task:         source.Task{Source: "folder", ExternalID: "task-ext-" + runID, Title: "External Sync"},
		Source:       "folder",
		Repo:         cfg.Root,
		Worktree:     filepath.Join(cfg.WorktreesDir(), runID),
		Branch:       "aiw/" + runID,
		Status:       "paused",
		Stage:        "deliver",
		PRURL:        "https://github.com/owner/repo/pull/200",
		DeliveryMode: pipeline.DeliveryModePR,
		Delivery:     &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", URL: "https://github.com/owner/repo/pull/200", Branch: "aiw/" + runID, Status: pipeline.DeliveryStatusManualReview},
		ExternalSync: ext,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-ext-" + runID, Status: "paused", RunID: runID, Key: "folder:task-ext-" + runID}); err != nil {
		t.Fatal(err)
	}
	return run
}

// installFailIfCalledGH instala um gh falso que marcaria chamada; usado para
// provar que situation/run_show leem apenas estado persistido, sem provider.
func installFailIfCalledGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "gh-called")
	script := "#!/bin/sh\ntouch \"" + marker + "\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func TestRunShowExposesExternalSync(t *testing.T) {
	server, cfg, store := newTestServer(t)
	marker := installFailIfCalledGH(t)
	ext := &pipeline.ExternalSyncState{
		Status:     "merged",
		Strategy:   "merge",
		OldHead:    "old123",
		NewHead:    "new456",
		RemoteHead: "remote789",
		ReasonCode: "tests_failed",
		Reason:     "testes falharam após absorção",
		Attempts:   2,
		Files:      []string{"a.txt", "b.txt"},
	}
	seedExternalSyncRun(t, cfg, store, "run-ext-show", ext)

	result := callToolResponse(t, server, "run_show", `{"run_id":"run-ext-show"}`)
	run, ok := result["run"].(map[string]any)
	if !ok {
		t.Fatalf("run ausente: %+v", result)
	}
	if delivery, _ := run["delivery"].(map[string]any); delivery == nil || delivery["status"] != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("run.delivery deveria estar normalizado: %+v", run["delivery"])
	}
	if ds, _ := result["delivery_state"].(map[string]any); ds == nil || ds["status"] != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("delivery_state deveria estar normalizado: %+v", result["delivery_state"])
	}
	got, ok := run["external_sync"].(map[string]any)
	if !ok {
		t.Fatalf("run.external_sync ausente: %+v", run)
	}
	for key, want := range map[string]any{
		"status":      "merged",
		"strategy":    "merge",
		"old_head":    "old123",
		"new_head":    "new456",
		"remote_head": "remote789",
		"reason_code": "tests_failed",
		"reason":      "testes falharam após absorção",
		"attempts":    float64(2),
	} {
		if got[key] != want {
			t.Fatalf("external_sync[%q] = %#v, esperado %#v (objeto=%+v)", key, got[key], want, got)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("run_show não deveria chamar gh")
	}
}

func TestSituationExposesExternalSyncAndUsesReason(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		reasonCode string
	}{
		{name: "deferred", status: "deferred", reasonCode: "dirty_worktree"},
		{name: "paused", status: "paused", reasonCode: "protected_conflict"},
		{name: "failed", status: "failed", reasonCode: "tests_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, cfg, store := newTestServer(t)
			marker := installFailIfCalledGH(t)
			reason := "motivo legível de " + tc.status + " (" + tc.reasonCode + ")"
			runID := "run-ext-" + tc.status
			ext := &pipeline.ExternalSyncState{
				Status:     tc.status,
				Strategy:   "merge",
				OldHead:    "old",
				NewHead:    "new",
				RemoteHead: "new",
				ReasonCode: tc.reasonCode,
				Reason:     reason,
				Files:      []string{"x.txt"},
			}
			seedExternalSyncRun(t, cfg, store, runID, ext)

			result := callToolResponse(t, server, "situation", `{}`)
			paused, ok := result["paused"].([]any)
			if !ok {
				t.Fatalf("paused ausente: %+v", result)
			}
			for _, raw := range paused {
				entry, _ := raw.(map[string]any)
				if entry["run_id"] != runID {
					continue
				}
				if entry["reason"] != reason {
					t.Fatalf("reason = %#v, esperado %q (entry=%+v)", entry["reason"], reason, entry)
				}
				got, ok := entry["external_sync"].(map[string]any)
				if !ok {
					t.Fatalf("situation.external_sync ausente: %+v", entry)
				}
				if got["status"] != tc.status || got["reason_code"] != tc.reasonCode || got["new_head"] != "new" {
					t.Fatalf("external_sync = %+v", got)
				}
				if _, err := os.Stat(marker); err == nil {
					t.Fatal("situation não deveria chamar gh/provider")
				}
				return
			}
			t.Fatalf("run %s ausente de situation.paused: %+v", runID, paused)
		})
	}
}

func TestLegacyRunWithoutExternalSyncOmitsField(t *testing.T) {
	server, cfg, store := newTestServer(t)
	marker := installFailIfCalledGH(t)
	seedExternalSyncRun(t, cfg, store, "run-ext-legacy", nil)

	show := callToolResponse(t, server, "run_show", `{"run_id":"run-ext-legacy"}`)
	run, ok := show["run"].(map[string]any)
	if !ok {
		t.Fatalf("run ausente: %+v", show)
	}
	if _, present := run["external_sync"]; present {
		t.Fatalf("run legada não deveria expor external_sync: %+v", run)
	}

	// A run legada não aparece em paused com reason de external_sync e a
	// situação continua funcionando sem erro.
	result := callToolResponse(t, server, "situation", `{}`)
	paused, _ := result["paused"].([]any)
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["run_id"] != "run-ext-legacy" {
			continue
		}
		if _, present := entry["external_sync"]; present {
			t.Fatalf("situation legada não deveria expor external_sync: %+v", entry)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("run_show/situation não deveriam chamar gh")
	}
}

func TestRunShowAndSituationExposeExternalSyncAnalysisFields(t *testing.T) {
	server, cfg, store := newTestServer(t)
	marker := installFailIfCalledGH(t)
	ext := &pipeline.ExternalSyncState{
		Status:       "paused",
		Strategy:     "merge",
		OldHead:      "old",
		NewHead:      "new",
		RemoteHead:   "remote",
		ReasonCode:   "workflow_changed",
		Reason:       "commit externo altera workflow protegido",
		Decision:     "CONFLICT",
		AnalysisMode: "model",
		Summary:      "resumo da análise",
		Commits: []pipeline.ExternalSyncCommit{{
			SHA:     "abc123",
			Author:  "External",
			Email:   "ext@example.com",
			Login:   "external",
			Subject: "altera workflow",
			Files:   []string{".github/workflows/ci.yml"},
			Base:    false,
		}},
		Artifact: "/tmp/work/.aiw-run/external-sync.md",
	}
	seedExternalSyncRun(t, cfg, store, "run-ext-analysis-show", ext)

	show := callToolResponse(t, server, "run_show", `{"run_id":"run-ext-analysis-show"}`)
	run, ok := show["run"].(map[string]any)
	if !ok {
		t.Fatalf("run ausente: %+v", show)
	}
	got, ok := run["external_sync"].(map[string]any)
	if !ok {
		t.Fatalf("external_sync ausente: %+v", run)
	}
	for key, want := range map[string]any{
		"decision":      "CONFLICT",
		"analysis_mode": "model",
		"summary":       "resumo da análise",
		"artifact":      "/tmp/work/.aiw-run/external-sync.md",
		"reason_code":   "workflow_changed",
	} {
		if got[key] != want {
			t.Fatalf("external_sync[%q] = %#v, esperado %#v", key, got[key], want)
		}
	}
	commits, ok := got["commits"].([]any)
	if !ok || len(commits) != 1 {
		t.Fatalf("commits = %#v", got["commits"])
	}
	commit := commits[0].(map[string]any)
	if commit["sha"] != "abc123" || commit["login"] != "external" || commit["subject"] != "altera workflow" {
		t.Fatalf("commit = %#v", commit)
	}
	files, ok := commit["files"].([]any)
	if !ok || len(files) != 1 || files[0] != ".github/workflows/ci.yml" {
		t.Fatalf("files = %#v", commit["files"])
	}

	sit := callToolResponse(t, server, "situation", `{}`)
	paused, _ := sit["paused"].([]any)
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["run_id"] != "run-ext-analysis-show" {
			continue
		}
		if entry["reason"] != "commit externo altera workflow protegido" {
			t.Fatalf("reason = %#v", entry["reason"])
		}
		es, ok := entry["external_sync"].(map[string]any)
		if !ok || es["decision"] != "CONFLICT" || es["summary"] != "resumo da análise" || es["artifact"] != "/tmp/work/.aiw-run/external-sync.md" {
			t.Fatalf("situation.external_sync = %#v", entry["external_sync"])
		}
		if _, ok := es["commits"].([]any); !ok {
			t.Fatalf("situation.external_sync.commits ausente: %#v", es)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("run_show/situation não deveriam chamar gh")
		}
		return
	}
	t.Fatalf("run ausente de situation.paused: %+v", paused)
}

func TestCloneExternalSyncDeepCopiesCommits(t *testing.T) {
	orig := &pipeline.ExternalSyncState{
		Status: "paused",
		Files:  []string{"a.txt"},
		Commits: []pipeline.ExternalSyncCommit{{
			SHA:   "abc",
			Files: []string{"a.txt"},
		}},
	}
	clone := cloneExternalSync(orig)
	clone.Commits[0].Files[0] = "mutado"
	clone.Commits[0].SHA = "mutado"
	clone.Files[0] = "mutado"
	if orig.Commits[0].SHA != "abc" || orig.Commits[0].Files[0] != "a.txt" || orig.Files[0] != "a.txt" {
		t.Fatalf("clone não é profundo: orig=%+v", orig)
	}
}
