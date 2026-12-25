package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestEnqueueDecisionResumeRecoveries(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{Root: root}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runs := []*pipeline.RunState{
		{
			ID:     "run-pending",
			Status: "paused",
			Stage:  "deliver",
			ExternalReview: &pipeline.ExternalReviewState{DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID: "amd-1", Phase: pipeline.DecisionResumePhasePendingCorrection,
			}},
		},
		{
			ID:     "run-validating",
			Status: "paused",
			Stage:  "deliver",
			ExternalReview: &pipeline.ExternalReviewState{DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID: "amd-2", Phase: pipeline.DecisionResumePhaseValidating,
			}},
		},
		{
			ID:     "run-blocked",
			Status: "paused",
			Stage:  "deliver",
			ExternalReview: &pipeline.ExternalReviewState{DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID: "amd-3", Phase: pipeline.DecisionResumePhaseProportionalBlocked,
			}},
		},
		{
			ID:     "run-correction-blocked",
			Status: "paused",
			Stage:  "deliver",
			ExternalReview: &pipeline.ExternalReviewState{DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID: "amd-4", Phase: pipeline.DecisionResumePhaseCorrectionBlocked,
			}},
		},
	}
	for _, run := range runs {
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
	}
	count, err := EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("count = %d; esperado 2 (apenas fases recuperáveis)", count)
	}
	list, err := ops.List(0)
	if err != nil || len(list) != 2 {
		t.Fatalf("operations = %+v err=%v", list, err)
	}
	seen := map[string]bool{}
	for _, op := range list {
		if op.Action != ActionResume {
			t.Fatalf("ação = %q", op.Action)
		}
		seen[op.RunID] = true
	}
	if !seen["run-pending"] || !seen["run-validating"] {
		t.Fatalf("runs enfileiradas = %+v", seen)
	}
	count, err = EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops)
	if err != nil || count != 0 {
		t.Fatalf("recuperação duplicada: count=%d err=%v", count, err)
	}
}

func TestFinalizeCanceledClearsDecisionResume(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{Root: root}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-cancel-rd",
		Status: "paused",
		Stage:  "deliver",
		ExternalReview: &pipeline.ExternalReviewState{
			PendingDecision: []string{"review:R1"},
			DecisionResume:  &pipeline.ExternalReviewDecisionResume{AmendmentID: "amd-1", Phase: pipeline.DecisionResumePhaseProportionalBlocked},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := finalizeCanceled(context.Background(), cfg, store, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "canceled" || loaded.ExternalReview.DecisionResume != nil {
		t.Fatalf("cancelamento não limpou decision_resume: %+v", loaded)
	}
}

func TestReviewDecisionActionIsValid(t *testing.T) {
	if !validAction(ActionReviewDecision) {
		t.Fatal("ActionReviewDecision deveria ser ação válida")
	}
	root := t.TempDir()
	cfg := &config.Config{Root: root}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	op, err := ops.Enqueue(ActionReviewDecision, "run-1", map[string]any{"preview_id": "rd-0123456789abcdef"})
	if err != nil || op == nil || op.Action != ActionReviewDecision {
		t.Fatalf("op = %+v err=%v", op, err)
	}
}

func controlReviewDecisionFixture(t *testing.T, runID string, pending []string) (*config.Config, *pipeline.RunState, string) {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	cfg.Delivery.ExternalReview = "consume"
	cfg.Delivery.ExternalReply = "never"
	cfg.Defaults.ClaimTTL = config.Duration(time.Hour)
	worktree := filepath.Join(cfg.Root, "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(worktree, ".aiw-run", "spec.md"), "# Spec\n\nbase\n")
	writeControlFile(t, filepath.Join(worktree, ".aiw-run", "plan.md"), "# Plano\n\nbase\n")
	writeControlFile(t, filepath.Join(worktree, ".aiw-run", "intake.md"), "# Intake\n")
	recoveryGit(t, worktree, "init", "-b", "main")
	recoveryGit(t, worktree, "config", "user.email", "test@example.com")
	recoveryGit(t, worktree, "config", "user.name", "Test")
	recoveryGit(t, worktree, "add", "-A")
	recoveryGit(t, worktree, "commit", "-m", "base")
	run := &pipeline.RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: "task-" + runID, ClaimKey: "folder:task-" + runID},
		Source:           "folder",
		Repo:             cfg.Root,
		Worktree:         worktree,
		Branch:           "aiw/" + runID,
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/1",
		ExternalReview:   &pipeline.ExternalReviewState{PendingDecision: append([]string(nil), pending...)},
		CreatedAt:        time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	nodes := make([]map[string]any, 0, len(pending))
	for _, id := range pending {
		nodeID := strings.TrimPrefix(id, "review:")
		nodes = append(nodes, map[string]any{
			"id":          nodeID,
			"state":       "CHANGES_REQUESTED",
			"body":        "Ajuste " + id,
			"submittedAt": "2026-01-02T00:00:00Z",
			"url":         "https://github.com/owner/repo/pull/1#pullrequestreview-" + nodeID,
			"author":      map[string]any{"login": "bia"},
			"commit":      map[string]any{"oid": "abc"},
		})
	}
	reviewJSON, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewDecision": "CHANGES_REQUESTED",
					"reviews":        map[string]any{"nodes": nodes},
					"reviewThreads":  map[string]any{"nodes": []any{}},
					"comments":       map[string]any{"nodes": []any{}},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(cfg.Root, "fakebin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(bin, "review.json"), string(reviewJSON))
	writeControlFile(t, filepath.Join(bin, "gh"), "#!/bin/sh\ncat '"+filepath.Join(bin, "review.json")+"'\n")
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	engineDir := filepath.Join(cfg.Root, "engine")
	if err := os.MkdirAll(engineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	previewJSON, err := json.Marshal(map[string]any{
		"scope":        "OK",
		"scope_reason": "",
		"spec":         "# Spec\n\nbase\n- emenda\n",
		"plan":         "# Plano\n\nbase\n- emenda\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeControlFile(t, filepath.Join(engineDir, "preview.json"), string(previewJSON))
	engineScript := "#!/bin/sh\n" +
		"dir='" + engineDir + "'\n" +
		"n=$(( $(cat \"$dir/count\" 2>/dev/null || echo 0) + 1 ))\n" +
		"echo \"$n\" > \"$dir/count\"\n" +
		"cat \"$dir/preview.json\"\n"
	writeControlFile(t, filepath.Join(engineDir, "engine.sh"), engineScript)
	if err := os.Chmod(filepath.Join(engineDir, "engine.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines = map[string]config.EngineConfig{
		"rd-engine": {Driver: "exec", Command: []string{filepath.Join(engineDir, "engine.sh")}},
	}
	cfg.Stages = map[string]config.StageConfig{
		"correct": {Engine: "rd-engine"},
		"review":  {Engine: "rd-engine"},
	}
	return cfg, run, filepath.Join(engineDir, "count")
}

func readControlCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &n)
	return n
}

func TestEnqueueReviewDecisionValidatesAndRevalidatesPreview(t *testing.T) {
	ctx := context.Background()
	cfg, run, _ := controlReviewDecisionFixture(t, "run-rd-enqueue", []string{"review:R1"})
	decisions := []ReviewDecisionInput{{ItemID: "review:R1", Decision: "REJECT", Reason: "fora do escopo"}}

	if _, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, "rd-0000000000000000", false, false, 0); err == nil || !strings.Contains(err.Error(), "confirmação") {
		t.Fatalf("confirm=false deveria recusar: %v", err)
	}
	if _, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, "", true, false, 0); err == nil || !strings.Contains(err.Error(), "preview_id") {
		t.Fatalf("preview_id vazio deveria recusar: %v", err)
	}
	memPreview, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, decisions, "cli")
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(cfg.RunsDir(), run.ID, "previews", "review-decision", memPreview.PreviewID+".json"))
	if _, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, memPreview.PreviewID, true, false, 0); err == nil || !strings.Contains(err.Error(), "preview") {
		t.Fatalf("revalidação deveria recusar preview ausente antes do daemon: %v", err)
	}
	preview, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, decisions, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, preview.PreviewID, true, false, 0); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("daemon inativo deveria retornar erro claro: %v", err)
	}
	if err := WriteDaemonInfo(cfg, DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	operation, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, preview.PreviewID, true, false, 0)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if operation.Action != ActionReviewDecision || operation.RunID != run.ID || operation.Args["preview_id"] != preview.PreviewID {
		t.Fatalf("operation = %+v", operation)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ops.EnqueueIfIdle(ActionResume, run.ID, nil, nil); err != nil || ok {
		t.Fatalf("resume concorrente deveria ser bloqueado pelo lease/operação: ok=%v err=%v", ok, err)
	}
	if _, err := ops.Cancel(operation.ID); err != nil {
		t.Fatal(err)
	}
	preview2, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, decisions, "cli")
	if err != nil {
		t.Fatal(err)
	}
	previewPath := filepath.Join(cfg.RunsDir(), run.ID, "previews", "review-decision", preview2.PreviewID+".json")
	writeControlFile(t, previewPath, "{adulterado")
	if _, err := EnqueueReviewDecision(ctx, cfg, nil, run.ID, preview2.PreviewID, true, false, 0); err == nil || !strings.Contains(err.Error(), "preview") {
		t.Fatalf("revalidação deveria recusar preview adulterado: %v", err)
	}
}

func TestRunReviewDecisionExecutorAppliesAndResumesOnlyWhenNeeded(t *testing.T) {
	ctx := context.Background()
	cfg, run, engineCount := controlReviewDecisionFixture(t, "run-rd-executor", []string{"review:R1", "review:R2"})
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), slog.New(slog.NewTextHandler(io.Discard, nil)), telemetry.NewRecorder(), nil)

	preview1, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, []ReviewDecisionInput{{ItemID: "review:R1", Decision: "REJECT", Reason: "fora"}}, "cli")
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.runReviewDecision(ctx, &Operation{RunID: run.ID, Args: map[string]any{"preview_id": preview1.PreviewID}})
	if err != nil {
		t.Fatalf("runReviewDecision (sem resume): %v", err)
	}
	if result["needs_resume"] != false || readControlCount(t, engineCount) != 0 {
		t.Fatalf("result=%+v engine=%d", result, readControlCount(t, engineCount))
	}
	if _, ok := result["resume"]; ok {
		t.Fatalf("NeedsResume=false não pode chamar runner.Resume: %+v", result)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "review:R2" {
		t.Fatalf("pending = %+v", loaded.ExternalReview.PendingDecision)
	}
	if len(loaded.ExternalReview.Processed) != 1 || loaded.ExternalReview.Processed[0] != "review:R1" {
		t.Fatalf("processed = %+v", loaded.ExternalReview.Processed)
	}

	preview2, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "fora"}}, "cli")
	if err != nil {
		t.Fatal(err)
	}
	result, _ = executor.runReviewDecision(ctx, &Operation{RunID: run.ID, Args: map[string]any{"preview_id": preview2.PreviewID}})
	if result["needs_resume"] != true {
		t.Fatalf("NeedsResume=true ausente: %+v", result)
	}
	if _, ok := result["resume"]; !ok {
		t.Fatalf("NeedsResume=true deveria chamar runner.Resume: %+v", result)
	}
	if readControlCount(t, engineCount) != 0 {
		t.Fatalf("apply de REJECT não pode chamar engine: %d", readControlCount(t, engineCount))
	}

	refused, refusedErr := executor.runReviewDecision(ctx, &Operation{RunID: run.ID, Args: map[string]any{"preview_id": "rd-0000000000000000"}})
	if refusedErr == nil {
		t.Fatal("preview inexistente deveria retornar erro")
	}
	if _, ok := refused["resume"]; ok {
		t.Fatalf("recusa não pode retomar: %+v", refused)
	}
}

func TestReviewDecisionApplyDoesNotCallEngine(t *testing.T) {
	ctx := context.Background()
	cfg, run, engineCount := controlReviewDecisionFixture(t, "run-rd-noengine", []string{"review:R1"})
	preview, err := PreviewReviewDecision(ctx, cfg, nil, run.ID, []ReviewDecisionInput{{ItemID: "review:R1", Decision: "ACCEPT", Reason: "aceitar"}}, "cli")
	if err != nil {
		t.Fatal(err)
	}
	before := readControlCount(t, engineCount)
	if before != 1 {
		t.Fatalf("preview deveria chamar engine uma vez: %d", before)
	}
	p := pipeline.New(cfg)
	if _, err := p.ApplyReviewDecision(ctx, run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	if got := readControlCount(t, engineCount); got != before {
		t.Fatalf("apply não pode chamar engine: %d -> %d", before, got)
	}
}

func TestEnqueueDecisionResumeRecoveriesRespectsPauseDrainIdle(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-rd-recovery-guards",
		Status: "paused",
		Stage:  "deliver",
		ExternalReview: &pipeline.ExternalReviewState{DecisionResume: &pipeline.ExternalReviewDecisionResume{
			AmendmentID: "amd-1", Phase: pipeline.DecisionResumePhasePendingCorrection,
		}},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	busy, err := ops.Enqueue(ActionDeliveryPoll, run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops); err != nil || count != 0 {
		t.Fatalf("run com operação ativa não pode ser enfileirada: count=%d err=%v", count, err)
	}
	if _, err := ops.Cancel(busy.ID); err != nil {
		t.Fatal(err)
	}
	if err := pause.Set(cfg.DataDir(), "teste"); err != nil {
		t.Fatal(err)
	}
	if count, err := EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops); err != nil || count != 0 {
		t.Fatalf("pausa global deve bloquear recuperação: count=%d err=%v", count, err)
	}
	if err := pause.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	if err := draining.Write(cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if count, err := EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops); err != nil || count != 0 {
		t.Fatalf("drain deve bloquear recuperação: count=%d err=%v", count, err)
	}
	if err := draining.Clear(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	if count, err := EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops); err != nil || count != 1 {
		t.Fatalf("recuperação deveria enfileirar: count=%d err=%v", count, err)
	}
}
