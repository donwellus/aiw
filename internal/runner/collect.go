package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/dependency"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type Candidate struct {
	Task  *source.Task
	Ref   source.Ref
	Repo  string
	Stack *dependency.StackDecision
}

// PipelineStack converte a decisão do resolver de dependências para o request
// de empilhamento do pipeline (nil quando não há pilha).
func PipelineStack(decision *dependency.StackDecision) *pipeline.StackRequest {
	if decision == nil {
		return nil
	}
	return &pipeline.StackRequest{
		ParentTaskID: decision.ParentTaskID,
		ParentRunID:  decision.ParentRunID,
		ParentBranch: decision.ParentBranch,
	}
}

func (r *Runner) MarkQueued(candidates []Candidate) error {
	for _, candidate := range candidates {
		if candidate.Task == nil {
			continue
		}
		record, found := r.lookupRecord(candidate.Task)
		if found && record.Status == "running" && record.RunID != "" {
			if _, active := r.store.FindClaimByRunID(record.RunID); active {
				continue
			}
		}
		sourceName := candidate.Task.Source
		if sourceName == "" {
			sourceName = candidate.Ref.Source
		}
		if err := r.store.Put(state.TaskRecord{
			Key:         candidate.Task.ClaimKey,
			Source:      sourceName,
			ID:          candidate.Task.ExternalID,
			Title:       candidate.Task.Title,
			DependsOn:   source.NormalizeDependencies(candidate.Task.DependsOn),
			Status:      "queued",
			ContentHash: candidate.Task.ContentHash,
			Author:      candidate.Task.Author,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) markPROpen(task *source.Task, pr source.PullRequest) error {
	runID := ""
	if run, ok := pipeline.RunForBranch(r.cfg, pr.Branch); ok && sameRunTask(run, task) {
		runID = run.ID
	}
	return r.store.Put(state.TaskRecord{
		Key:         task.ClaimKey,
		Source:      task.Source,
		ID:          task.ExternalID,
		Title:       task.Title,
		DependsOn:   source.NormalizeDependencies(task.DependsOn),
		Status:      "pr_open",
		RunID:       runID,
		ContentHash: task.ContentHash,
	})
}

// sameRunTask confere a identidade da tarefa do run contra a task do record.
// Campos vazios não restringem a comparação.
func sameRunTask(run *pipeline.RunState, task *source.Task) bool {
	if run == nil || task == nil {
		return false
	}
	if task.ExternalID != "" && run.Task.ExternalID != task.ExternalID {
		return false
	}
	if task.Source != "" && run.Task.Source != "" && run.Task.Source != task.Source {
		return false
	}
	if task.Source != "" && run.Source != "" && run.Source != task.Source {
		return false
	}
	return true
}

func (r *Runner) lookupRecord(task *source.Task) (state.TaskRecord, bool) {
	if task.ClaimKey != "" {
		return r.store.FindByKey(task.ClaimKey)
	}
	return r.store.Get(task.Source, task.ExternalID)
}

func (r *Runner) Collect(ctx context.Context, src source.Source, filter source.Filter, repoOverride string, force bool, maxTasks int) ([]Candidate, []Outcome, error) {
	refs, err := src.List(ctx, filter)
	if err != nil {
		return nil, nil, err
	}
	prByTask := map[string]source.PullRequest{}
	if lister, ok := src.(source.PullRequestLister); ok {
		prs, err := lister.ListPullRequests(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("listando PRs abertos: %w", err)
		}
		for _, pr := range prs {
			if pr.TaskID != "" {
				prByTask[pr.TaskID] = pr
			}
			if run, ok := pipeline.RunForBranch(r.cfg, pr.Branch); ok {
				prByTask[run.Task.ExternalID] = pr
			}
		}
	}
	type fetched struct {
		ref  source.Ref
		task *source.Task
	}
	loaded := make([]fetched, 0, len(refs))
	tasks := make(map[string]*source.Task, len(refs))
	var skips []Outcome
	for _, ref := range refs {
		task, err := src.Fetch(ctx, ref)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				skips = append(skips, Outcome{
					TaskID: ref.ID,
					Status: "skipped",
					Reason: "removida da fonte durante a listagem",
				})
				continue
			}
			return nil, nil, fmt.Errorf("buscando %s: %w", ref.ID, err)
		}
		loaded = append(loaded, fetched{ref: ref, task: task})
		tasks[task.ExternalID] = task
	}

	resolver := dependency.New(r.cfg, r.store, src)
	repo := codebase.SelectPath(r.cfg, repoOverride)
	candidates := make([]Candidate, 0, len(loaded))
	for _, item := range loaded {
		task := item.task
		if repo == "" {
			skips = append(skips, Outcome{
				TaskID: task.ExternalID,
				Title:  task.Title,
				Status: "failed",
				Err:    errors.New("repositório não resolvido"),
			})
			continue
		}
		sourceName := task.Source
		if sourceName == "" {
			sourceName = src.Name()
		}
		if outcome, skip := r.Check(task, force); skip {
			if outcome.Status == "paused" {
				dependencyResult := resolver.EvaluateScoped(ctx, tasks, task, dependency.Scope{Source: sourceName, Repo: repo})
				if err := r.syncPausedDependency(task, dependencyResult); err != nil {
					r.warn("falha ao atualizar dependências de tarefa pausada", "task", task.ExternalID, "error", err)
				}
				if dependencyResult.Blocked {
					outcome.BlockedBy = append([]string(nil), dependencyResult.BlockedBy...)
				}
			}
			skips = append(skips, outcome)
			continue
		}
		if authorizer, ok := src.(source.Authorizer); ok && authorizer.CollectionPolicyEnabled() {
			decision, authErr := authorizer.Authorize(ctx, task)
			if authErr != nil {
				r.warn("falha na política de coleta", "task", task.ExternalID, "error", authErr)
			}
			decision = normalizeCollectionDecision(decision)
			applyCollectionMeta(task, decision)
			switch decision.Decision {
			case "manual":
				if err := r.recordCollectionDecision(task, decision, "needs_approval"); err != nil {
					r.warn("falha ao registrar needs_approval", "task", task.ExternalID, "error", err)
				}
				skips = append(skips, Outcome{
					TaskID: task.ExternalID,
					Title:  task.Title,
					Status: "needs_approval",
					Reason: decision.Reason,
				})
				continue
			case "deny":
				if err := r.recordCollectionDecision(task, decision, "denied"); err != nil {
					r.warn("falha ao registrar denied", "task", task.ExternalID, "error", err)
				}
				skips = append(skips, Outcome{
					TaskID: task.ExternalID,
					Title:  task.Title,
					Status: "denied",
					Reason: decision.Reason,
				})
				continue
			}
		}
		if pr, ok := prByTask[task.ExternalID]; ok {
			if err := r.markPROpen(task, pr); err != nil {
				r.pipe.Log.Warn("falha ao registrar PR aberto", "task", task.ExternalID, "error", err)
			}
			skips = append(skips, Outcome{
				TaskID: task.ExternalID,
				Title:  task.Title,
				Status: "pr_open",
				PRURL:  pr.URL,
				Reason: "PR aberto; use aiw merge para adotar/mergear",
			})
			continue
		}
		dependencyResult := resolver.EvaluateScoped(ctx, tasks, task, dependency.Scope{Source: sourceName, Repo: repo})
		if dependencyResult.Blocked {
			if err := r.markBlocked(task, dependencyResult); err != nil {
				r.pipe.Log.Warn("falha ao registrar bloqueio", "task", task.ExternalID, "error", err)
			}
			skips = append(skips, Outcome{
				TaskID:    task.ExternalID,
				Title:     task.Title,
				Status:    "blocked",
				Reason:    dependencyResult.Reason,
				BlockedBy: dependencyResult.BlockedBy,
			})
			continue
		}
		if err := r.clearBlocked(task); err != nil {
			r.pipe.Log.Warn("falha ao limpar bloqueio", "task", task.ExternalID, "error", err)
		}
		if maxTasks > 0 && len(candidates) >= maxTasks {
			continue
		}
		candidates = append(candidates, Candidate{Task: task, Ref: item.ref, Repo: repo, Stack: dependencyResult.Stack})
	}
	return candidates, skips, nil
}

func (r *Runner) markBlocked(task *source.Task, result dependency.Result) error {
	record := state.TaskRecord{
		Key:           task.ClaimKey,
		Source:        task.Source,
		ID:            task.ExternalID,
		Title:         task.Title,
		DependsOn:     source.NormalizeDependencies(task.DependsOn),
		Status:        "blocked",
		ContentHash:   task.ContentHash,
		BlockedBy:     append([]string(nil), result.BlockedBy...),
		BlockedReason: result.Reason,
	}
	if current, found := r.lookupRecord(task); found {
		record.Key = firstNonEmpty(record.Key, current.Key)
		record.Title = firstNonEmpty(record.Title, current.Title)
		if len(record.DependsOn) == 0 {
			record.DependsOn = append([]string(nil), current.DependsOn...)
		}
		record.RunID = current.RunID
		if current.Status == "paused" {
			record.Status = "paused"
		}
		if sameBlockedRecord(current, record) {
			return nil
		}
	}
	return r.store.Put(record)
}

func (r *Runner) syncPausedDependency(task *source.Task, result dependency.Result) error {
	record, found := r.lookupRecord(task)
	if !found || record.Status != "paused" {
		return nil
	}
	updated := record
	updated.DependsOn = source.NormalizeDependencies(task.DependsOn)
	if result.Blocked {
		updated.BlockedBy = append([]string(nil), result.BlockedBy...)
		updated.BlockedReason = result.Reason
	} else if !r.preservePausedDependencyBlock(record) {
		updated.BlockedBy = nil
		updated.BlockedReason = ""
	}
	if sameBlockedRecord(record, updated) {
		return nil
	}
	return r.store.Put(updated)
}

func sameBlockedRecord(left, right state.TaskRecord) bool {
	return left.Key == right.Key &&
		left.Source == right.Source &&
		left.ID == right.ID &&
		left.Title == right.Title &&
		left.Status == right.Status &&
		left.RunID == right.RunID &&
		left.ContentHash == right.ContentHash &&
		slices.Equal(left.DependsOn, right.DependsOn) &&
		slices.Equal(left.BlockedBy, right.BlockedBy) &&
		left.BlockedReason == right.BlockedReason
}

func (r *Runner) clearBlocked(task *source.Task) error {
	record, found := r.lookupRecord(task)
	if !found {
		return nil
	}
	if record.Status == "paused" {
		updated := record
		updated.DependsOn = source.NormalizeDependencies(task.DependsOn)
		if !r.preservePausedDependencyBlock(record) {
			updated.BlockedBy = nil
			updated.BlockedReason = ""
		}
		if sameBlockedRecord(record, updated) {
			return nil
		}
		return r.store.Put(updated)
	}
	if record.Status != "blocked" {
		return nil
	}
	record.Status = "todo"
	record.BlockedBy = nil
	record.BlockedReason = ""
	return r.store.Put(record)
}

func (r *Runner) warn(message string, args ...any) {
	if r.pipe == nil || r.pipe.Log == nil {
		return
	}
	r.pipe.Log.Warn(message, args...)
}

func normalizeCollectionDecision(decision source.CollectionDecision) source.CollectionDecision {
	if strings.TrimSpace(decision.Decision) == "" {
		decision.Decision = "manual"
	}
	if strings.TrimSpace(decision.Reason) == "" {
		decision.Reason = "coleta exige aprovação manual"
	}
	return decision
}

func applyCollectionMeta(task *source.Task, decision source.CollectionDecision) {
	if task == nil {
		return
	}
	if task.ProviderMeta == nil {
		task.ProviderMeta = map[string]string{}
	}
	task.ProviderMeta[source.MetaAuthorPermission] = decision.Permission
	task.ProviderMeta[source.MetaCollectionLevel] = decision.Level
	task.ProviderMeta[source.MetaCollectionDecision] = decision.Decision
	task.ProviderMeta[source.MetaCollectionReason] = decision.Reason
}

func (r *Runner) recordCollectionDecision(task *source.Task, decision source.CollectionDecision, status string) error {
	record := state.TaskRecord{
		Key:            task.ClaimKey,
		Source:         task.Source,
		ID:             task.ExternalID,
		Title:          task.Title,
		DependsOn:      source.NormalizeDependencies(task.DependsOn),
		Status:         status,
		ContentHash:    task.ContentHash,
		Author:         task.Author,
		ApprovalReason: decision.Reason,
	}
	if current, found := r.lookupRecord(task); found {
		record.Key = firstNonEmpty(record.Key, current.Key)
		record.Title = firstNonEmpty(record.Title, current.Title)
		if len(record.DependsOn) == 0 {
			record.DependsOn = append([]string(nil), current.DependsOn...)
		}
		if record.ContentHash == "" {
			record.ContentHash = current.ContentHash
		}
	}
	return r.store.Put(record)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
