package clean

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func squashMerge(t *testing.T, repo, branch, message string) {
	t.Helper()
	runGit(t, repo, "merge", "--squash", branch)
	runGit(t, repo, "commit", "-m", message)
}

func markDelivered(t *testing.T, cfg *config.Config, run *pipeline.RunState, delivery *pipeline.DeliveryState, prMerged bool) {
	t.Helper()
	run.PRMerged = prMerged
	run.Delivery = delivery
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func findAction(t *testing.T, result *Result, runID string) Action {
	t.Helper()
	for _, action := range result.Actions {
		if action.RunID == runID {
			return action
		}
	}
	t.Fatalf("run %s ausente em %+v", runID, result.Actions)
	return Action{}
}

func TestRunCleansSquashMergedBranchWithoutForce(t *testing.T) {
	cases := []struct {
		name     string
		delivery *pipeline.DeliveryState
		prMerged bool
	}{
		{name: "pr_merged", prMerged: true},
		{name: "delivery_merged", delivery: &pipeline.DeliveryState{Status: "merged"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-squash", "task-squash", "succeeded", runOptions{commit: true})
			squashMerge(t, cfg.Root, run.Branch, "squash task")
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.WorktreesRemoved != 1 || result.Summary.BranchesDeleted != 1 {
				t.Fatalf("squash deveria remover worktree e branch: %+v", result.Summary)
			}
			action := findAction(t, result, run.ID)
			if action.BranchAction != "delete" || !strings.Contains(action.Reason, "entregue (squash)") {
				t.Fatalf("ação inesperada: %+v", action)
			}
			if _, err := os.Stat(run.Worktree); !os.IsNotExist(err) {
				t.Fatalf("worktree permaneceu: %v", err)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
				t.Fatalf("branch squash entregue ainda existe: %v %v", ok, err)
			}
		})
	}
}

func TestRunAutomationCleansTypedRunBranches(t *testing.T) {
	for _, prefix := range []string{"fix", "hotfix"} {
		t.Run(prefix, func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			runID := "run-auto-" + prefix
			branch := prefix + "/" + runID
			run := addRun(t, cfg, store, runID, "task-auto-"+prefix, "succeeded", runOptions{commit: true, branch: branch})
			if run.Branch != branch {
				t.Fatalf("branch criada = %q, esperado %q", run.Branch, branch)
			}
			squashMerge(t, cfg.Root, run.Branch, "squash "+prefix)
			markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)

			result, err := Run(ctx, cfg, store, Options{OnlyRunID: run.ID, RequireMergedDelivery: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.WorktreesRemoved != 1 || result.Summary.BranchesDeleted != 1 {
				t.Fatalf("cleanup automático deveria remover branch tipada: %+v", result.Summary)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, branch); err != nil || ok {
				t.Fatalf("branch tipada ainda existe: %v %v", ok, err)
			}
			if _, err := os.Stat(run.Worktree); !os.IsNotExist(err) {
				t.Fatalf("worktree permaneceu: %v", err)
			}
		})
	}

	t.Run("branch divergente do run id", func(t *testing.T) {
		cfg, store := newCleanProject(t)
		ctx := context.Background()
		run := addRun(t, cfg, store, "run-auto-foreign", "task-auto-foreign", "succeeded", runOptions{commit: true, branch: "aiw/outro-run"})
		squashMerge(t, cfg.Root, run.Branch, "squash foreign")
		markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)

		result, err := Run(ctx, cfg, store, Options{OnlyRunID: run.ID, RequireMergedDelivery: true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Summary.WorktreesRemoved != 0 || result.Summary.BranchesDeleted != 0 {
			t.Fatalf("branch divergente não pode ser removida: %+v", result.Summary)
		}
		action := findAction(t, result, run.ID)
		if !strings.Contains(action.Reason, "branch fora do padrão de run do AIW") {
			t.Fatalf("motivo inesperado: %+v", action)
		}
		if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
			t.Fatalf("branch divergente deveria permanecer: %v %v", ok, err)
		}
	})
}

func TestRunAutomationRequiresMergedDelivery(t *testing.T) {
	cases := []struct {
		name     string
		delivery *pipeline.DeliveryState
		prMerged bool
	}{
		{name: "delivery_open", delivery: &pipeline.DeliveryState{Status: "open"}},
		{name: "delivery_manual_review", delivery: &pipeline.DeliveryState{Status: "manual_review"}},
		{name: "pr_merged_but_delivery_open", delivery: &pipeline.DeliveryState{Status: "open"}, prMerged: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-pending", "task-pending", "succeeded", runOptions{commit: true})
			squashMerge(t, cfg.Root, run.Branch, "squash task")
			markDelivered(t, cfg, run, tc.delivery, tc.prMerged)

			result, err := Run(ctx, cfg, store, Options{
				OnlyRunID:             run.ID,
				RequireMergedDelivery: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Summary.WorktreesRemoved != 0 || result.Summary.BranchesDeleted != 0 {
				t.Fatalf("entrega não merged não pode ser limpa: %+v", result.Summary)
			}
			action := findAction(t, result, run.ID)
			if action.WorktreeAction != "skip" || !strings.Contains(action.Reason, "entrega") {
				t.Fatalf("skip inesperado: %+v", action)
			}
			if _, err := os.Stat(run.Worktree); err != nil {
				t.Fatalf("worktree removido: %v", err)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
				t.Fatalf("branch removida: %v %v", ok, err)
			}
		})
	}
}

func TestRunLegacyPRMergedWithoutDelivery(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-legacy", "task-legacy", "succeeded", runOptions{commit: true})
	squashMerge(t, cfg.Root, run.Branch, "squash legacy")
	markDelivered(t, cfg, run, nil, true)

	result, err := Run(ctx, cfg, store, Options{
		OnlyRunID:             run.ID,
		RequireMergedDelivery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.WorktreesRemoved != 1 || result.Summary.BranchesDeleted != 1 {
		t.Fatalf("run legada PRMerged deveria ser limpa: %+v", result.Summary)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || ok {
		t.Fatalf("branch ainda existe: %v %v", ok, err)
	}
}

func TestRunAutomationRejectsNonTerminalStates(t *testing.T) {
	statuses := []string{"running", "paused", "needs_input", "failed", "canceled", "pr_open", "manual_review"}
	for _, status := range statuses {
		t.Run(status, func(t *testing.T) {
			cfg, store := newCleanProject(t)
			ctx := context.Background()
			run := addRun(t, cfg, store, "run-"+status, "task-"+status, status, runOptions{commit: true})
			markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, true)

			result, err := Run(ctx, cfg, store, Options{
				OnlyRunID:             run.ID,
				RequireMergedDelivery: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Actions) != 1 || result.Actions[0].WorktreeAction != "skip" {
				t.Fatalf("estado %s deveria ser skip: %+v", status, result.Actions)
			}
			if _, err := os.Stat(run.Worktree); err != nil {
				t.Fatalf("worktree removido: %v", err)
			}
			if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
				t.Fatalf("branch removida: %v %v", ok, err)
			}
		})
	}
}

func TestRunAutomationRejectsLatestRecordNotSucceeded(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-record", "task-record", "succeeded", runOptions{commit: true})
	markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)
	if err := store.Put(state.TaskRecord{
		Source: "folder",
		ID:     run.Task.ExternalID,
		Status: "pr_open",
		RunID:  run.ID,
		Key:    run.Task.ClaimKey,
	}); err != nil {
		t.Fatal(err)
	}

	result, err := Run(ctx, cfg, store, Options{OnlyRunID: run.ID, RequireMergedDelivery: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Actions) != 1 || !strings.Contains(result.Actions[0].Reason, "pr_open") {
		t.Fatalf("registro pr_open deveria bloquear: %+v", result.Actions)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree removido: %v", err)
	}
}

func TestRunAutomationRejectsActiveClaim(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-claim", "task-claim", "succeeded", runOptions{commit: true})
	markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)
	claim, acquired, err := store.ClaimByKey(run.Task.ClaimKey, "folder", run.Task.ExternalID, run.ID, 30*time.Minute)
	if err != nil || !acquired {
		t.Fatalf("claim: %v %v", acquired, err)
	}
	defer func() { _ = claim.Release() }()

	result, err := Run(ctx, cfg, store, Options{OnlyRunID: run.ID, RequireMergedDelivery: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Actions) != 1 || !strings.Contains(result.Actions[0].Reason, "claim ativo") {
		t.Fatalf("claim ativo deveria bloquear: %+v", result.Actions)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree removido: %v", err)
	}
}

func TestRunAutomationDirtyWorktree(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	dirty := addRun(t, cfg, store, "run-dirty-auto", "task-dirty-auto", "succeeded", runOptions{commit: true, dirty: true})
	markDelivered(t, cfg, dirty, &pipeline.DeliveryState{Status: "merged"}, false)

	result, err := Run(ctx, cfg, store, Options{OnlyRunID: dirty.ID, RequireMergedDelivery: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.WorktreesRemoved != 0 || result.Summary.WorktreesSkipped != 1 {
		t.Fatalf("sem force deveria preservar worktree: %+v", result.Summary)
	}
	action := findAction(t, result, dirty.ID)
	if !strings.Contains(action.Reason, "worktree sujo") {
		t.Fatalf("motivo inesperado: %+v", action)
	}
	if _, err := os.Stat(dirty.Worktree); err != nil {
		t.Fatalf("worktree sujo removido: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, dirty.Branch); err != nil || !ok {
		t.Fatalf("branch deveria permanecer: %v %v", ok, err)
	}

	forced, err := Run(ctx, cfg, store, Options{OnlyRunID: dirty.ID, RequireMergedDelivery: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if forced.Summary.WorktreesRemoved != 1 || forced.Summary.BranchesDeleted != 1 {
		t.Fatalf("force deveria remover worktree e branch: %+v", forced.Summary)
	}
	if _, err := os.Stat(dirty.Worktree); !os.IsNotExist(err) {
		t.Fatalf("worktree sujo permaneceu: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, dirty.Branch); err != nil || ok {
		t.Fatalf("branch deveria ser apagada: %v %v", ok, err)
	}
}

func TestRunAutomationKeepBranches(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-keep", "task-keep", "succeeded", runOptions{commit: true})
	markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)

	result, err := Run(ctx, cfg, store, Options{
		OnlyRunID:             run.ID,
		RequireMergedDelivery: true,
		KeepBranches:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	action := findAction(t, result, run.ID)
	if action.WorktreeAction != "remove" || action.BranchAction != "keep" {
		t.Fatalf("keep_branches inesperado: %+v", action)
	}
	if _, err := os.Stat(run.Worktree); !os.IsNotExist(err) {
		t.Fatalf("worktree permaneceu: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !ok {
		t.Fatalf("branch deveria permanecer: %v %v", ok, err)
	}
}

func TestRunAutomationOnlyRunID(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	target := addRun(t, cfg, store, "run-target", "task-target", "succeeded", runOptions{commit: true})
	other := addRun(t, cfg, store, "run-other", "task-other", "succeeded", runOptions{commit: true})
	markDelivered(t, cfg, target, &pipeline.DeliveryState{Status: "merged"}, false)
	markDelivered(t, cfg, other, &pipeline.DeliveryState{Status: "merged"}, false)

	result, err := Run(ctx, cfg, store, Options{OnlyRunID: target.ID, RequireMergedDelivery: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Runs != 1 || len(result.Actions) != 1 || result.Actions[0].RunID != target.ID {
		t.Fatalf("OnlyRunID deveria processar só a alvo: %+v", result)
	}
	if _, err := os.Stat(target.Worktree); !os.IsNotExist(err) {
		t.Fatalf("worktree alvo permaneceu: %v", err)
	}
	if _, err := os.Stat(other.Worktree); err != nil {
		t.Fatalf("worktree de outra run foi removido: %v", err)
	}
}

func TestRunOnlyRunIDMissingSummary(t *testing.T) {
	cfg, store := newCleanProject(t)
	result, err := Run(context.Background(), cfg, store, Options{OnlyRunID: "run-inexistente"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.Runs != 1 || result.Summary.WorktreesSkipped != 1 || result.Summary.BranchesSkipped != 1 {
		t.Fatalf("resumo duplicado/incorreto: %+v", result.Summary)
	}
	if result.Summary.Errors != 0 {
		t.Fatalf("run ausente não é erro: %+v", result.Summary)
	}
	if len(result.Actions) != 1 || !strings.Contains(result.Actions[0].Reason, "run não encontrada") {
		t.Fatalf("ação inesperada: %+v", result.Actions)
	}
}

func TestRunRecordNilIsSilent(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-silent", "task-silent", "succeeded", runOptions{commit: true})
	markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)

	if _, err := Run(ctx, cfg, store, Options{OnlyRunID: run.ID, RequireMergedDelivery: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(RecordPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("Record nil não pode gravar cleanup.json: %v", err)
	}
	if _, err := os.Stat(daemonevents.Path(cfg)); !os.IsNotExist(err) {
		t.Fatalf("Record nil não pode emitir eventos: %v", err)
	}
}

func TestRunRecordPersistsAndEmits(t *testing.T) {
	cfg, store := newCleanProject(t)
	ctx := context.Background()
	run := addRun(t, cfg, store, "run-record-ok", "task-record-ok", "succeeded", runOptions{commit: true})
	squashMerge(t, cfg.Root, run.Branch, "squash record")
	markDelivered(t, cfg, run, &pipeline.DeliveryState{Status: "merged"}, false)

	dry, err := Run(ctx, cfg, store, Options{
		OnlyRunID:             run.ID,
		RequireMergedDelivery: true,
		DryRun:                true,
		Record:                &RecordOptions{Trigger: "on_success"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if dry.Summary.BranchesDeleted != 1 {
		t.Fatalf("dry run deveria indicar delete: %+v", dry.Summary)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("dry run removeu worktree: %v", err)
	}
	dryRecord, ok := ReadRecord(cfg)
	if !ok {
		t.Fatal("cleanup.json não criado no dry-run")
	}
	if !dryRecord.DryRun || dryRecord.Trigger != "on_success" || dryRecord.RunID != run.ID {
		t.Fatalf("record dry-run inesperado: %+v", dryRecord)
	}
	events, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), "cleanup.done") || !strings.Contains(string(events), `"dry_run":true`) {
		t.Fatalf("evento dry-run ausente: %s", events)
	}

	result, err := Run(ctx, cfg, store, Options{
		OnlyRunID:             run.ID,
		RequireMergedDelivery: true,
		Record:                &RecordOptions{Trigger: "on_success"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.BranchesDeleted != 1 {
		t.Fatalf("limpeza real inesperada: %+v", result.Summary)
	}
	record, ok := ReadRecord(cfg)
	if !ok {
		t.Fatal("cleanup.json não criado")
	}
	if record.Trigger != "on_success" || record.DryRun || record.Summary.BranchesDeleted != 1 {
		t.Fatalf("record inesperado: %+v", record)
	}
	runEvents, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runEvents), "cleanup.done") {
		t.Fatalf("evento na run ausente: %s", runEvents)
	}

	var parsed Record
	data, err := os.ReadFile(RecordPath(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Summary.WorktreesRemoved != 1 || len(parsed.Actions) != 1 {
		t.Fatalf("record persistido inesperado: %+v", parsed)
	}
}

func TestRunRecordSkipAndError(t *testing.T) {
	cfg, _ := newCleanProject(t)
	skip := RecordSkip(cfg, "on_success", "run-skip", "pausa global ativa")
	if skip.Summary.Runs != 1 || skip.Summary.WorktreesSkipped != 1 || skip.Summary.BranchesSkipped != 1 {
		t.Fatalf("skip summary inesperado: %+v", skip.Summary)
	}
	record, ok := ReadRecord(cfg)
	if !ok || record.Reason != "pausa global ativa" || record.Trigger != "on_success" {
		t.Fatalf("record de skip inesperado: %+v", record)
	}
	events, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), "cleanup.skipped") {
		t.Fatalf("evento de skip ausente: %s", events)
	}

	failure := RecordError(cfg, "sweep", "", os.ErrDeadlineExceeded)
	if failure.Summary.Errors != 1 || len(failure.Errors) == 0 {
		t.Fatalf("erro inesperado: %+v", failure)
	}
	record, ok = ReadRecord(cfg)
	if !ok || record.Trigger != "sweep" || len(record.Errors) == 0 {
		t.Fatalf("record de erro inesperado: %+v", record)
	}
}

func TestReadRecordInvalid(t *testing.T) {
	cfg, _ := newCleanProject(t)
	if _, ok := ReadRecord(cfg); ok {
		t.Fatal("arquivo ausente deveria ser nenhum resultado")
	}
	path := RecordPath(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{invalido"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadRecord(cfg); ok {
		t.Fatal("JSON inválido deveria ser nenhum resultado")
	}
}

func TestRunLoadRunsErrorDoesNotPersistRecord(t *testing.T) {
	cfg, store := newCleanProject(t)
	if err := os.RemoveAll(cfg.RunsDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.DataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.RunsDir(), []byte("não é diretório"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), cfg, store, Options{Record: &RecordOptions{Trigger: "manual"}}); err == nil {
		t.Fatal("loadRuns deveria falhar")
	}
	if _, err := os.Stat(RecordPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("erro fatal de loadRuns não pode gravar record: %v", err)
	}
}
