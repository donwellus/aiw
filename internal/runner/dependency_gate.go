package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/dependency"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/state"
)

// DependencyGate resume a avaliação de dependências de uma run sem executar o
// engine nem alterar o estado da run.
type DependencyGate struct {
	Blocked   bool
	BlockedBy []string
	Reason    string
	DependsOn []string
	Stack     *dependency.StackDecision
	// Held indica que a task atual tem o label aiw:hold (source.HoldLabel).
	Held bool
}

// EvaluateDependencies é o gate único de dependências usado em todos os
// caminhos de retomada. Nunca retorna erro: falha de leitura vira bloqueio
// quando há dependências conhecidas (fail-closed) ou liberação quando não há.
func EvaluateDependencies(ctx context.Context, cfg *config.Config, store *state.Store, run *pipeline.RunState) DependencyGate {
	return evaluateDependencies(ctx, cfg, store, run, func(cfg *config.Config, name string) (source.Source, error) {
		return sources.NewRegistry(cfg).Open(name)
	})
}

func evaluateDependencies(
	ctx context.Context,
	cfg *config.Config,
	store *state.Store,
	run *pipeline.RunState,
	openSource func(*config.Config, string) (source.Source, error),
) DependencyGate {
	if run == nil {
		return DependencyGate{}
	}
	readFailure := func(readErr error) DependencyGate {
		fallback, _ := dependencyFallback(store, run)
		if len(fallback) == 0 {
			return DependencyGate{DependsOn: []string{}}
		}
		if readErr == nil {
			readErr = errors.New("tarefa não retornada pela fonte")
		}
		return DependencyGate{
			Blocked:   true,
			BlockedBy: append([]string(nil), fallback...),
			Reason:    fmt.Sprintf("falha ao ler dependências atuais da tarefa #%s: %v", run.Task.ExternalID, readErr),
			DependsOn: fallback,
		}
	}

	sourceName := firstNonEmpty(run.Source, run.Task.Source, run.Ref.Source)
	if strings.TrimSpace(sourceName) == "" {
		return readFailure(errors.New("tarefa não retornada pela fonte"))
	}
	if cfg == nil {
		return readFailure(errors.New("configuração indisponível"))
	}
	if openSource == nil {
		openSource = func(cfg *config.Config, name string) (source.Source, error) {
			return sources.NewRegistry(cfg).Open(name)
		}
	}
	src, err := openSource(cfg, sourceName)
	if err != nil {
		return readFailure(err)
	}
	if src == nil {
		return readFailure(errors.New("tarefa não retornada pela fonte"))
	}
	task, err := src.Fetch(ctx, run.Ref)
	if err != nil {
		return readFailure(err)
	}
	if task == nil {
		return readFailure(errors.New("tarefa não retornada pela fonte"))
	}
	held := source.HasLabel(task.Labels, source.HoldLabel)

	normalized := source.NormalizeDependencies(task.DependsOn)
	tasks := map[string]*source.Task{task.ExternalID: task}
	loadDependencyTasks(ctx, src, sourceName, task, tasks)

	repo := strings.TrimSpace(run.Repo)
	if repo == "" {
		repo = codebase.SelectPath(cfg, "")
	}
	if repo != "" {
		repo = filepath.Clean(repo)
	}

	result := dependency.New(cfg, store, src).EvaluateScoped(ctx, tasks, task, dependency.Scope{
		Source: sourceName,
		Repo:   repo,
	})
	if result.Blocked {
		return DependencyGate{
			Blocked:   true,
			BlockedBy: append([]string(nil), result.BlockedBy...),
			Reason:    result.Reason,
			DependsOn: normalized,
			Held:      held,
		}
	}
	return DependencyGate{
		Blocked:   false,
		BlockedBy: nil,
		Reason:    "",
		DependsOn: normalized,
		Stack:     result.Stack,
		Held:      held,
	}
}

// loadDependencyTasks carrega best-effort as dependências para permitir a
// detecção de ciclos multi-nó. Dependências já concluídas via locate ficam
// fora do mapa para o resolver tratá-las como satisfeitas.
func loadDependencyTasks(ctx context.Context, src source.Source, sourceName string, root *source.Task, tasks map[string]*source.Task) {
	if src == nil || root == nil {
		return
	}
	visited := map[string]bool{}
	if root.ExternalID != "" {
		visited[root.ExternalID] = true
	}
	var load func(task *source.Task)
	load = func(task *source.Task) {
		if task == nil {
			return
		}
		for _, depID := range source.NormalizeDependencies(task.DependsOn) {
			if depID == "" || visited[depID] {
				continue
			}
			visited[depID] = true
			if locator, ok := src.(source.DependencyLocator); ok {
				location, err := locator.LocateDependency(ctx, depID)
				if err == nil && location.Location == "done" {
					continue
				}
				if err != nil {
					// Deixa o resolver reportar a falha de locate.
					continue
				}
			}
			fetched, err := src.Fetch(ctx, source.Ref{Source: sourceName, ID: depID})
			if err != nil || fetched == nil {
				continue
			}
			tasks[depID] = fetched
			load(fetched)
		}
	}
	load(root)
}

func dependencyFallback(store *state.Store, run *pipeline.RunState) ([]string, bool) {
	if record, found := findRunTaskRecord(store, run); found {
		return source.NormalizeDependencies(record.DependsOn), true
	}
	return source.NormalizeDependencies(run.Task.DependsOn), false
}

func findRunTaskRecord(store *state.Store, run *pipeline.RunState) (state.TaskRecord, bool) {
	if store == nil || run == nil {
		return state.TaskRecord{}, false
	}
	if record, found := store.FindByRunID(run.ID); found {
		return record, true
	}
	if strings.TrimSpace(run.Task.ClaimKey) != "" {
		if record, found := store.FindByKey(run.Task.ClaimKey); found {
			return record, true
		}
	}
	if key := source.IdentityKey(run.Ref, &run.Task); strings.TrimSpace(key) != "" && key != ":" {
		if record, found := store.FindByKey(key); found {
			return record, true
		}
	}
	sourceName := firstNonEmpty(run.Task.Source, run.Source, run.Ref.Source)
	if strings.TrimSpace(sourceName) != "" && strings.TrimSpace(run.Task.ExternalID) != "" {
		if record, found := store.Get(sourceName, run.Task.ExternalID); found {
			return record, true
		}
	}
	return state.TaskRecord{}, false
}

// RecordBlockedResume persiste o bloqueio no TaskRecord existente (sem alterar
// Status/RunID), emite o evento resume.blocked de forma idempotente e devolve o
// Outcome observável do bloqueio.
func RecordBlockedResume(cfg *config.Config, store *state.Store, run *pipeline.RunState, gate DependencyGate) Outcome {
	if run == nil {
		return Outcome{
			Status:    "blocked",
			BlockedBy: append([]string(nil), gate.BlockedBy...),
			Reason:    gate.Reason,
		}
	}
	if record, found := findRunTaskRecord(store, run); found {
		updated := record
		updated.DependsOn = append([]string(nil), gate.DependsOn...)
		updated.BlockedBy = append([]string(nil), gate.BlockedBy...)
		updated.BlockedReason = gate.Reason
		if !sameBlockedRecord(record, updated) {
			_ = store.Put(updated)
		}
	}
	appendResumeBlockedEventOnce(cfg, run, gate)
	runDir := ""
	if cfg != nil {
		runDir = filepath.Join(cfg.RunsDir(), run.ID)
	}
	return Outcome{
		TaskID:    run.Task.ExternalID,
		Title:     run.Task.Title,
		RunID:     run.ID,
		RunDir:    runDir,
		Stage:     run.Stage,
		Branch:    run.Branch,
		Worktree:  run.Worktree,
		Status:    "blocked",
		BlockedBy: append([]string(nil), gate.BlockedBy...),
		Reason:    gate.Reason,
		Err:       nil,
	}
}

func appendResumeBlockedEventOnce(cfg *config.Config, run *pipeline.RunState, gate DependencyGate) {
	if cfg == nil || run == nil || strings.TrimSpace(run.ID) == "" {
		return
	}
	blockedBy := append([]string{}, gate.BlockedBy...)
	sort.Strings(blockedBy)
	blockedBy = slices.Compact(blockedBy)
	if !hasResumeBlockedEvent(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"), blockedBy) {
		pipeline.AppendRunEvent(cfg, run.ID, "resume.blocked", map[string]any{
			"run_id":     run.ID,
			"blocked_by": blockedBy,
			"reason":     gate.Reason,
			"stage":      run.Stage,
		})
	}
}

func hasResumeBlockedEvent(path string, blockedBy []string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	events := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		name, _ := event["name"].(string)
		if name == "run.resume" {
			break
		}
		if name != "resume.blocked" {
			continue
		}
		eventBlockedBy, ok := parseEventBlockedBy(event["blocked_by"])
		if !ok {
			continue
		}
		// Compara com o resume.blocked mais recente desde o último run.resume:
		// A→B→A emite A, B, A; repetições consecutivas não duplicam.
		return slices.Equal(eventBlockedBy, blockedBy)
	}
	return false
}

const ResumeUnblockedEvent = "resume.unblocked"

// AppendResumeUnblockedEventOnce grava resume.unblocked em events.jsonl de
// forma idempotente por run + conjunto ordenado/deduplicado de blocked_by
// desde o último run.resume.
func AppendResumeUnblockedEventOnce(cfg *config.Config, run *pipeline.RunState, blockedBy, dependsOn []string, operationID string) {
	if cfg == nil || run == nil || strings.TrimSpace(run.ID) == "" {
		return
	}
	blockers := normalizeEventDependencies(blockedBy)
	deps := normalizeEventDependencies(dependsOn)
	if hasResumeUnblockedEvent(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"), blockers) {
		return
	}
	pipeline.AppendRunEvent(cfg, run.ID, ResumeUnblockedEvent, map[string]any{
		"run_id":       run.ID,
		"blocked_by":   blockers,
		"depends_on":   deps,
		"stage":        run.Stage,
		"operation_id": operationID,
	})
}

func normalizeEventDependencies(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	return slices.Compact(normalized)
}

func hasResumeUnblockedEvent(path string, blockedBy []string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	events := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		name, _ := event["name"].(string)
		if name == "run.resume" {
			break
		}
		if name != ResumeUnblockedEvent {
			continue
		}
		eventBlockedBy, ok := parseEventBlockedBy(event["blocked_by"])
		if !ok {
			continue
		}
		return slices.Equal(eventBlockedBy, blockedBy)
	}
	return false
}

func parseEventBlockedBy(raw any) ([]string, bool) {
	values, ok := raw.([]any)
	if !ok {
		if typed, ok := raw.([]string); ok {
			return typed, true
		}
		return nil, false
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		result = append(result, text)
	}
	return result, true
}
