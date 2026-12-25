package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/prompts"
)

type Executor struct {
	cfg        *config.Config
	store      *state.Store
	ops        *OperationStore
	runner     *runner.Runner
	log        *slog.Logger
	tel        telemetry.Client
	promptSet  *prompts.Set
	poll       time.Duration
	cancelPoll time.Duration

	pauseMu sync.Mutex
	paused  bool

	// gate serializa a checagem de draining com o claim e o incremento de
	// active, fechando a corrida TOCTOU entre o claim e o critério de
	// conclusão do drain consultado pelo daemon.
	gate    sync.Mutex
	exiting bool

	active atomic.Int64

	// operationRunner é uma seam de teste; em produção permanece nil.
	operationRunner func(context.Context, *Operation) (map[string]any, error)

	// deliveryPoller é uma seam de teste do PollDelivery; em produção permanece
	// nil e usa o pipeline do executor (newPipeline).PollDelivery.
	deliveryPoller func(context.Context, string) (*pipeline.DeliveryPollResult, error)

	// deliveryReconciler é uma seam de teste da varredura de reconciliação;
	// em produção permanece nil e usa (newPipeline).ReconcileMergedPR.
	deliveryReconciler func(context.Context, string) (*pipeline.DeliveryPollResult, error)

	// cleanupHook recebe os run IDs que terminaram succeeded. O daemon liga a
	// fila serializada de cleanup; nil desliga o gatilho de controle.
	cleanupHook func(runID string)
}

func NewExecutor(cfg *config.Config, store *state.Store, ops *OperationStore, run *runner.Runner, log *slog.Logger, tel telemetry.Client, set *prompts.Set) *Executor {
	if log == nil {
		log = slog.Default()
	}
	if tel == nil {
		tel = telemetry.Noop{}
	}
	return &Executor{cfg: cfg, store: store, ops: ops, runner: run, log: log, tel: tel, promptSet: set, poll: time.Second, cancelPoll: 500 * time.Millisecond}
}

// newPipeline cria um pipeline com o conjunto de prompts carregado no processo.
// set nil equivale ao conjunto embedded.
func (e *Executor) newPipeline() *pipeline.Pipeline {
	return pipeline.NewWithPrompts(e.cfg, e.promptSet)
}

func (e *Executor) options(args map[string]any) pipeline.Options {
	options := operationOptions(args)
	options.DrainFile = true
	return options
}

// SetCleanupHook registra o receptor de run IDs succeeded. O hook deve apenas
// enfileirar; nunca executar cleanup dentro do worker de controle.
func (e *Executor) SetCleanupHook(hook func(runID string)) {
	e.cleanupHook = hook
}

func (e *Executor) enqueueCleanup(runIDs ...string) {
	if e.cleanupHook == nil {
		return
	}
	for _, runID := range runIDs {
		if runID != "" {
			e.cleanupHook(runID)
		}
	}
}

func successfulRunIDs(result map[string]any) []string {
	if result == nil {
		return nil
	}
	ids := make([]string, 0)
	take := func(item map[string]any) {
		if item == nil || item["status"] != "succeeded" {
			return
		}
		if id, _ := item["run_id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	if runs, ok := result["runs"].([]map[string]any); ok {
		for _, item := range runs {
			take(item)
		}
		return ids
	}
	if runs, ok := result["runs"].([]any); ok {
		for _, raw := range runs {
			if item, ok := raw.(map[string]any); ok {
				take(item)
			}
		}
		return ids
	}
	if result["status"] == "succeeded" {
		if id, _ := result["run_id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (e *Executor) Run(ctx context.Context) {
	workers := 1
	if e.cfg != nil && e.cfg.Defaults.ControlWorkers > 0 {
		workers = e.cfg.Defaults.ControlWorkers
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			e.workerLoop(ctx)
		}()
	}
	wg.Wait()
}

func (e *Executor) workerLoop(ctx context.Context) {
	ticker := time.NewTicker(e.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		e.tick(ctx)
	}
}

func (e *Executor) tick(ctx context.Context) {
	paused := pause.Active(e.cfg.DataDir())
	e.pauseMu.Lock()
	if paused {
		if !e.paused {
			e.onPause(ctx)
		}
		e.paused = true
		e.pauseMu.Unlock()
		return
	}
	if e.paused {
		e.onResume(ctx)
	}
	e.paused = false
	e.pauseMu.Unlock()

	e.gate.Lock()
	if e.exiting || draining.Active(e.cfg.DataDir()) {
		e.gate.Unlock()
		return
	}
	operation, err := e.ops.ClaimNext()
	if err != nil {
		e.gate.Unlock()
		e.log.Warn("falha ao processar fila de controle", "error", err)
		return
	}
	if operation == nil {
		e.gate.Unlock()
		return
	}
	e.active.Add(1)
	e.gate.Unlock()
	defer e.active.Add(-1)
	e.execute(ctx, operation)
}

// Active retorna o número de operações de controle em execução.
func (e *Executor) Active() int {
	return int(e.active.Load())
}

// BeginDrain confirma atomicamente, sob o mesmo gate do claim, que não há
// operação em execução e bloqueia novos claims. O daemon só pode encerrar
// quando BeginDrain retorna true, garantindo que nenhuma operação seja
// claimada depois da decisão de saída.
func (e *Executor) BeginDrain() bool {
	e.gate.Lock()
	defer e.gate.Unlock()
	if e.active.Load() != 0 {
		return false
	}
	e.exiting = true
	return true
}

// AbortDrain volta a permitir claims após um drain cancelado (timeout sem
// --force).
func (e *Executor) AbortDrain() {
	e.gate.Lock()
	e.exiting = false
	e.gate.Unlock()
}

func (e *Executor) onPause(ctx context.Context) {
	operations := queuedOperations(e.ops)
	retained := len(operations)
	if retained > 0 {
		trace := e.tel.Start(ctx, telemetry.TraceInfo{
			Name:     "control.paused",
			Metadata: map[string]any{"reason": RetainedReason, "retained_count": retained},
		})
		for _, operation := range operations {
			trace.Event("control.paused", map[string]any{
				"operation_id": operation.ID,
				"action":       operation.Action,
				"run_id":       operation.RunID,
				"status":       StatusQueued,
				"reason":       RetainedReason,
			})
		}
		trace.End(map[string]any{"retained_count": retained}, nil)
	}
	e.log.Info("pausa global ativa; operações de controle retidas", "reason", RetainedReason, "retained_count", retained)
	for _, operation := range operations {
		e.log.Info("operação de controle retida", "operation_id", operation.ID, "action", operation.Action, "reason", RetainedReason, "retained_count", retained)
	}
}

func (e *Executor) onResume(ctx context.Context) {
	operations := queuedOperations(e.ops)
	released := len(operations)
	if released > 0 {
		trace := e.tel.Start(ctx, telemetry.TraceInfo{
			Name:     "control.resumed",
			Metadata: map[string]any{"reason": ReleasedReason, "retained_count": released},
		})
		for _, operation := range operations {
			trace.Event("control.resumed", map[string]any{
				"operation_id": operation.ID,
				"action":       operation.Action,
				"run_id":       operation.RunID,
				"status":       StatusQueued,
				"reason":       ReleasedReason,
			})
		}
		trace.End(map[string]any{"retained_count": released}, nil)
	}
	e.log.Info("pausa global removida; operações de controle liberadas", "reason", ReleasedReason, "retained_count", released)
	for _, operation := range operations {
		e.log.Info("operação de controle liberada", "operation_id", operation.ID, "action", operation.Action, "reason", ReleasedReason, "retained_count", released)
	}
}

func (e *Executor) execute(ctx context.Context, operation *Operation) {
	opCtx, cancel := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go e.watchCancel(opCtx, operation.ID, operation.RunID, cancel, watchDone)
	result, err := e.runOperation(opCtx, operation)
	canceled := ctx.Err() != nil || errors.Is(err, context.Canceled) || opCtx.Err() != nil || e.ops.CancelRequested(operation.ID)
	close(watchDone)
	cancel()

	status := StatusSucceeded
	errMessage := ""
	if canceled {
		status = StatusCanceled
	} else if err != nil {
		status = StatusFailed
		errMessage = err.Error()
	}
	if result == nil {
		result = map[string]any{}
	}
	if errMessage != "" {
		result["error"] = errMessage
	}
	if finishErr := e.ops.Finish(operation.ID, status, result, errMessage); finishErr != nil {
		e.log.Warn("falha ao finalizar operação", "operation_id", operation.ID, "error", finishErr)
		return
	}
	if status == StatusSucceeded {
		e.enqueueCleanup(successfulRunIDs(result)...)
	}
	e.log.Info("operação de controle concluída", "operation_id", operation.ID, "action", operation.Action, "status", status)
}

func (e *Executor) watchCancel(ctx context.Context, operationID, runID string, cancel context.CancelFunc, done <-chan struct{}) {
	ticker := time.NewTicker(e.cancelPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if e.ops.CancelRequested(operationID) {
				cancel()
				return
			}
			e.ops.RenewLease(runID)
		}
	}
}

func (e *Executor) runOperation(ctx context.Context, operation *Operation) (map[string]any, error) {
	if e.operationRunner != nil {
		return e.operationRunner(ctx, operation)
	}
	switch operation.Action {
	case ActionResume:
		return e.runResume(ctx, operation)
	case ActionResumeAll:
		return e.runResumeAll(ctx, operation)
	case ActionRerun:
		return e.runRerun(ctx, operation)
	case ActionRefine:
		return e.runRefine(ctx, operation)
	case ActionReviewDecision:
		return e.runReviewDecision(ctx, operation)
	case ActionScopeAmend:
		return e.runScopeAmend(ctx, operation)
	case ActionMerge:
		return e.runMerge(ctx, operation)
	case ActionSyncBranch:
		return e.runSyncBranch(ctx, operation)
	case ActionBaseUpdate:
		return e.runBaseUpdate(ctx, operation)
	case ActionDeliveryPoll:
		return e.runDeliveryPoll(ctx, operation)
	default:
		return nil, errors.New("ação de operação desconhecida: " + operation.Action)
	}
}

func (e *Executor) runResume(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	outcome, runErr := e.runner.Resume(ctx, operation.RunID, e.options(operation.Args))
	result := outcomeResult(outcome, runErr)
	if recErr := e.reconcileStackTaskRecords(operation.RunID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", operation.RunID, "error", recErr)
		if runErr == nil {
			runErr = recErr
			result["error"] = recErr.Error()
		}
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if (outcome.RunID == "" && runErr != nil) || pipeline.IsEnvFileError(runErr) {
		return result, runErr
	}
	return result, nil
}

const (
	resumeAllStatusEnqueued = "enqueued"
	resumeAllStatusBlocked  = "blocked"
	resumeAllStatusBusy     = "busy"
	resumeAllStatusIgnored  = "ignored"
)

// resumeAllChildArgs copia somente os parâmetros usados pelo resume das filhas.
// Chaves ausentes são omitidas e os tipos são preservados.
func resumeAllChildArgs(parent map[string]any) map[string]any {
	child := map[string]any{}
	if value, ok := parent["auto"]; ok {
		child["auto"] = value
	}
	if value, ok := parent["budget_usd"]; ok {
		child["budget_usd"] = value
	}
	return child
}

// runResumeAll faz fan-out de operações resume, uma por candidata, e termina
// sem executar runners no processo pai. O resultado é um relatório de
// enfileiramento; os outcomes ficam nas operações filhas.
func (e *Executor) runResumeAll(ctx context.Context, operation *Operation) (map[string]any, error) {
	candidates := ResumeCandidates(e.store)
	childArgs := resumeAllChildArgs(operation.Args)
	results := make([]map[string]any, 0, len(candidates))

	for _, runID := range candidates {
		if err := ctx.Err(); err != nil {
			return map[string]any{"count": len(results), "runs": results}, err
		}

		entry := map[string]any{"run_id": runID}
		if err := ValidateRunID(runID); err != nil {
			entry["status"] = resumeAllStatusIgnored
			entry["error"] = err.Error()
			results = append(results, entry)
			continue
		}

		if run, loadErr := pipeline.LoadRun(e.cfg, runID); loadErr == nil && run != nil {
			gate := runner.EvaluateDependencies(ctx, e.cfg, e.store, run)
			if gate.Blocked {
				outcome := runner.RecordBlockedResume(e.cfg, e.store, run, gate)
				results = append(results, map[string]any{
					"run_id":     runID,
					"status":     resumeAllStatusBlocked,
					"blocked_by": append([]string{}, outcome.BlockedBy...),
					"reason":     outcome.Reason,
				})
				continue
			}
		}

		child, ok, err := e.ops.enqueueResumeAllChild(runID, childArgs)
		if err != nil {
			entry["status"] = resumeAllStatusIgnored
			entry["error"] = err.Error()
			results = append(results, entry)
			return map[string]any{"count": len(results), "runs": results}, err
		}
		if !ok {
			entry["status"] = resumeAllStatusBusy
			entry["reason"] = busyRunReason(runID)
			results = append(results, entry)
			continue
		}

		entry["status"] = resumeAllStatusEnqueued
		entry["operation_id"] = child.ID
		results = append(results, entry)
	}

	return map[string]any{"count": len(results), "runs": results}, nil
}

func (e *Executor) runRefine(ctx context.Context, operation *Operation) (map[string]any, error) {
	target, _ := operation.Args["target"].(string)
	feedback, _ := operation.Args["feedback"].(string)
	previewID, _ := operation.Args["preview_id"].(string)
	if strings.TrimSpace(previewID) == "" {
		e.log.Warn("refine legado sem preview_id; permitindo por compatibilidade", "operation_id", operation.ID, "run_id", operation.RunID)
	} else if _, err := ValidateRefinePreview(e.cfg, operation.RunID, target, feedback, previewID); err != nil {
		return map[string]any{"run_id": operation.RunID, "preview_id": previewID}, err
	}
	_, prepared, err := PrepareRefine(e.cfg, operation.RunID, target, feedback)
	if err != nil {
		return nil, err
	}
	outcome, runErr := e.runner.Resume(ctx, operation.RunID, e.options(operation.Args))
	result := outcomeResult(outcome, runErr)
	result["target"] = prepared.Target
	result["feedback_file"] = prepared.FeedbackFile
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if (outcome.RunID == "" && runErr != nil) || pipeline.IsEnvFileError(runErr) {
		return result, runErr
	}
	return result, nil
}

// stringSliceArg lê uma lista de strings dos args, aceitando []string ou []any
// de strings após round-trip JSON.
func stringSliceArg(args map[string]any, key string) ([]string, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil, fmt.Errorf("args.%s ausente", key)
	}
	switch value := raw.(type) {
	case []string:
		return append([]string(nil), value...), nil
	case []any:
		out := make([]string, 0, len(value))
		for i, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("args.%s[%d] não é string", key, i)
			}
			out = append(out, text)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("args.%s tipo inválido: %T", key, raw)
	}
}

func (e *Executor) runScopeAmend(ctx context.Context, operation *Operation) (map[string]any, error) {
	feedback, _ := operation.Args["feedback"].(string)
	previewID, _ := operation.Args["preview_id"].(string)
	paths, err := stringSliceArg(operation.Args, "paths")
	if err != nil {
		return map[string]any{"run_id": operation.RunID, "preview_id": previewID}, err
	}
	_, applied, err := ApplyScopeAmend(e.cfg, operation.RunID, feedback, paths, previewID)
	if err != nil {
		return map[string]any{"run_id": operation.RunID, "preview_id": previewID}, err
	}
	outcome, runErr := e.runner.Resume(ctx, operation.RunID, e.options(operation.Args))
	result := outcomeResult(outcome, runErr)
	result["preview_id"] = applied.PreviewID
	result["paths"] = applied.Paths
	result["round"] = applied.Round
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if outcome.RunID == "" && runErr != nil {
		return result, runErr
	}
	return result, nil
}

func (e *Executor) runReviewDecision(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	previewID, _ := operation.Args["preview_id"].(string)
	p := e.newPipeline()
	res, applyErr := p.ApplyReviewDecision(ctx, operation.RunID, previewID)
	result := map[string]any{
		"run_id":       operation.RunID,
		"preview_id":   strings.TrimSpace(previewID),
		"needs_resume": false,
	}
	if res != nil {
		result["applied"] = res.Applied
		result["already_applied"] = res.AlreadyApplied
		result["preview_id"] = res.PreviewID
		result["amendment_id"] = res.AmendmentID
		result["scope"] = res.Scope
		result["scope_reason"] = res.ScopeReason
		result["pending_decision"] = res.PendingDecision
		result["needs_resume"] = res.NeedsResume
		result["decisions"] = res.Decisions
	}
	if applyErr != nil {
		result["error"] = applyErr.Error()
		return result, applyErr
	}
	if res != nil && res.NeedsResume {
		outcome, runErr := e.runner.Resume(ctx, operation.RunID, e.options(operation.Args))
		resumeResult := outcomeResult(outcome, runErr)
		result["resume"] = resumeResult
		if outcome.RunID != "" {
			result["status"] = outcome.Status
			result["stage"] = outcome.Stage
		}
		if recErr := e.reconcileStackTaskRecords(operation.RunID); recErr != nil {
			e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", operation.RunID, "error", recErr)
			if runErr == nil {
				runErr = recErr
				resumeResult["error"] = recErr.Error()
			}
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if outcome.RunID == "" && runErr != nil {
			return result, runErr
		}
		return result, nil
	}
	return result, nil
}

func (e *Executor) runRerun(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	run, err := pipeline.LoadRun(e.cfg, operation.RunID)
	if err != nil {
		return nil, err
	}
	mode, err := pipeline.EnsureDeliveryMode(ctx, e.cfg, run, filepath.Join(e.cfg.RunsDir(), run.ID))
	if err != nil {
		return nil, err
	}
	src, err := sources.NewRegistry(e.cfg).Open(run.Source)
	if err != nil {
		return nil, err
	}
	task, err := src.Fetch(ctx, run.Ref)
	if err != nil {
		return nil, err
	}
	options := e.options(operation.Args)
	options.DeliveryModeOverride = mode
	outcome := e.runner.Execute(ctx, runner.Request{
		Task:    task,
		Ref:     run.Ref,
		Repo:    run.Repo,
		Force:   true,
		Options: options,
	})
	runErr := outcome.Err
	result := outcomeResult(outcome, runErr)
	if recErr := e.reconcileStackTaskRecords(operation.RunID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", operation.RunID, "error", recErr)
		if runErr == nil {
			runErr = recErr
			result["error"] = recErr.Error()
		}
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if (outcome.RunID == "" && runErr != nil) || pipeline.IsEnvFileError(runErr) {
		return result, runErr
	}
	return result, nil
}

func operationOptions(args map[string]any) pipeline.Options {
	options := pipeline.Options{}
	if value, ok := args["auto"].(bool); ok {
		options.AutoApprove = value
	}
	if value, ok := args["sync_base"].(bool); ok {
		options.SyncBase = value
	}
	if value, ok := args["allow_needs_input"].(bool); ok {
		options.AllowNeedsInput = value
	}
	switch value := args["budget_usd"].(type) {
	case float64:
		options.BudgetUSD = value
	case int:
		options.BudgetUSD = float64(value)
	}
	return options
}

func outcomeResult(outcome runner.Outcome, runErr error) map[string]any {
	result := map[string]any{
		"run_id":        outcome.RunID,
		"task_id":       outcome.TaskID,
		"status":        outcome.Status,
		"reason":        outcome.Reason,
		"stage":         outcome.Stage,
		"cost_usd":      outcome.CostUSD,
		"input_tokens":  outcome.InputTokens,
		"output_tokens": outcome.OutputTokens,
		"pr_url":        outcome.PRURL,
		"blocked":       outcome.Status == "blocked",
		"blocked_by":    append([]string{}, outcome.BlockedBy...),
	}
	if runErr != nil {
		result["error"] = runErr.Error()
	}
	return result
}

func (e *Executor) runSyncBranch(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	run, err := pipeline.LoadRun(e.cfg, operation.RunID)
	if err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	strategyRaw, _ := operation.Args["strategy"].(string)
	strategy, err := pipeline.NormalizeSyncBranchStrategy(strategyRaw)
	if err != nil {
		return map[string]any{"run_id": run.ID, "result": "failed"}, err
	}
	force, _ := operation.Args["force"].(bool)
	if err := pipeline.ValidateSyncBranchOptions(strategy, force); err != nil {
		return map[string]any{"run_id": run.ID, "result": "failed"}, err
	}

	claimKey := source.IdentityKey(run.Ref, &run.Task)
	claim, acquired, err := e.store.ClaimByKey(claimKey, run.Task.Source, run.Task.ExternalID, run.ID, e.cfg.Defaults.ClaimTTL.Std())
	if err != nil {
		return map[string]any{"run_id": run.ID}, err
	}
	if !acquired {
		busyErr := errors.New("busy: claim ativo; outra execução está com esta run")
		return map[string]any{"run_id": run.ID, "result": "busy"}, busyErr
	}
	defer func() {
		if err := claim.Release(); err != nil {
			e.log.Warn("falha ao liberar claim", "run_id", run.ID, "error", err)
		}
	}()
	stopHeartbeat := claim.KeepAlive(time.Minute)
	defer stopHeartbeat()

	trace := e.tel.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.sync_branch"})
	stack, _ := operation.Args["stack"].(bool)
	automatic, _ := operation.Args["automatic"].(bool)
	manualRetry, _ := operation.Args["manual_retry"].(bool)
	if manualRetry {
		automatic = false
	}
	ctx = pipeline.WithPauseSources(ctx, pipeline.PauseSources{DrainFile: true})
	res, runErr := e.newPipeline().SyncBranch(ctx, run.ID, pipeline.SyncBranchOptions{
		Strategy:         strategy,
		Force:            force,
		BudgetUSD:        operationBudget(operation.Args),
		StackPropagation: stack,
		Automatic:        automatic,
	})
	result := syncBranchResultMap(run.ID, res)
	if res != nil && res.Action != "" {
		result["branch_sync_action"] = res.Action
	}
	if current, loadErr := pipeline.LoadRun(e.cfg, run.ID); loadErr == nil && current.BranchSync != nil {
		if action := pipeline.BranchSyncAction(current.BranchSync); action != "" {
			result["branch_sync_action"] = action
		}
		if result["result"] == "skipped" && current.BranchSync.Stage != "" {
			result["stage"] = current.BranchSync.Stage
		}
	}
	if recErr := e.reconcileStackTaskRecords(run.ID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", run.ID, "error", recErr)
		if runErr == nil {
			runErr = recErr
		}
	}
	trace.End(map[string]any{"run_id": run.ID}, runErr)
	if res == nil {
		if runErr == nil {
			runErr = errors.New("sync_branch não retornou resultado")
		}
		return result, runErr
	}
	switch res.Result {
	case "conflict", "failed", "busy":
		if runErr != nil {
			return result, runErr
		}
		message := res.Error
		if message == "" {
			message = "sync_branch " + res.Result
		}
		return result, errors.New(message)
	}
	return result, nil
}

func syncBranchResultMap(runID string, res *pipeline.SyncBranchResult) map[string]any {
	result := map[string]any{
		"run_id":         runID,
		"result":         "",
		"strategy":       "",
		"force":          false,
		"old_head":       "",
		"new_head":       "",
		"base_ref":       "",
		"base_commit":    "",
		"commits":        []string{},
		"conflict_files": []string{},
		"pushed":         false,
		"already_merged": false,
	}
	if res == nil {
		return result
	}
	commits := res.Commits
	if commits == nil {
		commits = []string{}
	}
	conflicts := res.ConflictFiles
	if conflicts == nil {
		conflicts = []string{}
	}
	result["run_id"] = res.RunID
	result["result"] = res.Result
	result["strategy"] = res.Strategy
	result["force"] = res.Force
	result["old_head"] = res.OldHead
	result["new_head"] = res.NewHead
	result["base_ref"] = res.BaseRef
	result["base_commit"] = res.BaseCommit
	result["commits"] = commits
	result["conflict_files"] = conflicts
	result["pushed"] = res.Pushed
	result["already_merged"] = res.AlreadyMerged
	if res.Error != "" {
		result["error"] = res.Error
	}
	return result
}

func (e *Executor) runBaseUpdate(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	run, err := pipeline.LoadRun(e.cfg, operation.RunID)
	if err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	claimKey := source.IdentityKey(run.Ref, &run.Task)
	claim, acquired, err := e.store.ClaimByKey(claimKey, run.Task.Source, run.Task.ExternalID, run.ID, e.cfg.Defaults.ClaimTTL.Std())
	if err != nil {
		return map[string]any{"run_id": run.ID}, err
	}
	if !acquired {
		busyErr := errors.New("busy: claim ativo; outra execução está com esta run")
		return map[string]any{"run_id": run.ID, "result": "busy"}, busyErr
	}
	defer func() {
		if err := claim.Release(); err != nil {
			e.log.Warn("falha ao liberar claim", "run_id", run.ID, "error", err)
		}
	}()
	stopHeartbeat := claim.KeepAlive(time.Minute)
	defer stopHeartbeat()

	baseKind, _ := operation.Args["base_kind"].(string)
	if strings.TrimSpace(baseKind) == "" {
		if run.StackParent != nil {
			baseKind = config.BaseUpdateKindStacked
		} else {
			baseKind = config.BaseUpdateKindDefaultBranch
		}
	}
	ctx = pipeline.WithPauseSources(ctx, pipeline.PauseSources{DrainFile: true})
	res, runErr := e.newPipeline().ApplyBaseUpdate(ctx, run.ID, baseKind)
	result := baseUpdateResultMap(run.ID, res)
	if recErr := e.reconcileStackTaskRecords(run.ID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", run.ID, "error", recErr)
		if runErr == nil {
			runErr = recErr
		}
	}
	if runErr != nil {
		return result, runErr
	}
	return result, nil
}

func baseUpdateResultMap(runID string, res *pipeline.BaseUpdateResult) map[string]any {
	result := map[string]any{
		"run_id":             runID,
		"base_kind":          "",
		"policy":             "",
		"status":             "",
		"reason":             "",
		"next_condition":     "",
		"head":               "",
		"base":               "",
		"behind":             false,
		"approval_dismissed": false,
		"changed":            false,
		"pushed":             false,
		"old_head":           "",
		"new_head":           "",
	}
	if res == nil {
		return result
	}
	if strings.TrimSpace(res.RunID) != "" {
		result["run_id"] = res.RunID
	}
	result["base_kind"] = res.BaseKind
	result["policy"] = res.Policy
	result["status"] = res.Status
	result["reason"] = res.Reason
	result["next_condition"] = res.NextCondition
	result["head"] = res.Head
	result["base"] = res.Base
	result["behind"] = res.Behind
	result["approval_dismissed"] = res.ApprovalDismissed
	result["changed"] = res.Changed
	result["pushed"] = res.Pushed
	result["old_head"] = res.OldHead
	result["new_head"] = res.NewHead
	return result
}

func operationBudget(args map[string]any) float64 {
	switch value := args["budget_usd"].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	}
	return 0
}

func (e *Executor) runMerge(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	ctx = pipeline.WithPauseSources(ctx, pipeline.PauseSources{DrainFile: true})
	p := e.newPipeline()
	prURL, _ := operation.Args["pr_url"].(string)
	if strings.TrimSpace(prURL) != "" {
		if _, err := p.AdoptPR(ctx, operation.RunID, prURL); err != nil {
			return map[string]any{"run_id": operation.RunID, "pr_url": prURL}, err
		}
	}
	_, mergeErr := p.MergeRun(ctx, operation.RunID)
	if recErr := e.reconcileStackTaskRecords(operation.RunID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", operation.RunID, "error", recErr)
		if mergeErr == nil {
			mergeErr = recErr
		}
	}
	if mergeErr != nil {
		return map[string]any{"run_id": operation.RunID, "pr_url": prURL}, mergeErr
	}
	run, err := pipeline.LoadRun(e.cfg, operation.RunID)
	if err != nil {
		return nil, err
	}
	completed := run.Status == "succeeded" || run.PRMerged ||
		(run.Delivery != nil && run.Delivery.Status == pipeline.DeliveryStatusMerged)
	merged := run.PRMerged
	if run.Delivery != nil && run.Delivery.Status == pipeline.DeliveryStatusMerged {
		merged = true
	}
	deliveryStatus := ""
	autoMergeEnabled := false
	if run.Delivery != nil {
		deliveryStatus = run.Delivery.Status
		autoMergeEnabled = run.Delivery.AutoMergeEnabled
	}
	result := map[string]any{
		"run_id":             run.ID,
		"task_id":            run.Task.ExternalID,
		"status":             run.Status,
		"stage":              run.Stage,
		"pr_url":             run.PRURL,
		"merged":             merged,
		"completed":          completed,
		"auto_merge_enabled": autoMergeEnabled,
		"delivery_status":    deliveryStatus,
		"delivery_state":     pipeline.DeriveDeliveryStateView(run),
	}
	if !completed {
		return result, nil
	}
	if err := e.completeTaskRecord(run); err != nil {
		return result, err
	}
	return result, nil
}

// completeTaskRecord marca a tarefa da run como concluída no state.Store,
// preferindo o registro ligado ao run e caindo para o ID externo da tarefa.
func (e *Executor) completeTaskRecord(run *pipeline.RunState) error {
	if run == nil {
		return nil
	}
	if record, found := e.store.FindByRunID(run.ID); found {
		record.Status = "succeeded"
		record.RunID = run.ID
		record.ContentHash = run.Task.ContentHash
		return e.store.Put(record)
	}
	if record, found := e.store.FindByID(run.Task.ExternalID); found {
		record.Status = "succeeded"
		record.RunID = run.ID
		record.ContentHash = run.Task.ContentHash
		return e.store.Put(record)
	}
	return nil
}

// reconcileStackTaskRecords mantém o TaskRecord coerente quando a run alvo ou
// filhos empilhados entram em needs_input (pai fechado, merge errado, conflito).
func (e *Executor) reconcileStackTaskRecords(targetRunID string) error {
	if e == nil || e.store == nil || targetRunID == "" {
		return nil
	}
	var firstErr error
	reconcile := func(run *pipeline.RunState) {
		if err := pipeline.ReconcileRunTaskRecord(e.store, run); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if run, err := pipeline.LoadRun(e.cfg, targetRunID); err == nil {
		reconcile(run)
	}
	for _, run := range loadRunsSorted(e.cfg) {
		if run == nil || run.StackParent == nil || run.StackParent.RunID != targetRunID {
			continue
		}
		reconcile(run)
	}
	return firstErr
}

// runDeliveryPoll executa a passagem leve periódica de uma run manual/delegated.
// A operação é succeeded mesmo quando a run segue paused; apenas erros reais
// finalizam a operação como failed.
func (e *Executor) runDeliveryPoll(ctx context.Context, operation *Operation) (map[string]any, error) {
	if err := ValidateRunID(operation.RunID); err != nil {
		return map[string]any{"run_id": operation.RunID}, err
	}
	reconcile := isDeliveryReconcileOperation(operation)
	var run func(context.Context, string) (*pipeline.DeliveryPollResult, error)
	if reconcile {
		run = e.deliveryReconciler
		if run == nil {
			p := e.newPipeline()
			run = p.ReconcileMergedPR
		}
	} else {
		run = e.deliveryPoller
		if run == nil {
			p := e.newPipeline()
			run = p.PollDelivery
		}
	}
	poll, err := run(ctx, operation.RunID)
	if recErr := e.reconcileStackTaskRecords(operation.RunID); recErr != nil {
		e.log.Warn("falha ao reconciliar estado de tarefa da pilha", "run_id", operation.RunID, "error", recErr)
		if err == nil {
			err = recErr
		}
	}
	result := func() map[string]any {
		result := deliveryPollResultMap(operation.RunID, poll)
		if reconcile {
			result["reconcile"] = true
		}
		return result
	}
	if err != nil {
		out := result()
		if out["result"] == "" {
			out["result"] = pipeline.DeliveryPollError
		}
		return out, err
	}
	if poll == nil {
		return nil, errors.New("passagem de delivery não retornou resultado")
	}
	out := result()
	if poll.Skipped {
		return out, nil
	}
	if poll.RunStatus == "succeeded" {
		run, loadErr := pipeline.LoadRun(e.cfg, operation.RunID)
		if loadErr != nil {
			return out, loadErr
		}
		if err := e.completeTaskRecord(run); err != nil {
			return out, err
		}
	}
	return out, nil
}

func deliveryPollResultMap(runID string, poll *pipeline.DeliveryPollResult) map[string]any {
	result := map[string]any{
		"run_id":             runID,
		"task_id":            "",
		"status":             "",
		"result":             "",
		"reason":             "",
		"pr_url":             "",
		"delivery_status":    "",
		"merged":             false,
		"auto_merge_enabled": false,
		"next_poll_at":       time.Time{},
		"delivery_state":     nil,
	}
	if poll == nil {
		return result
	}
	result["task_id"] = poll.TaskID
	result["status"] = poll.RunStatus
	if poll.Skipped {
		result["status"] = "skipped"
	}
	result["result"] = poll.Result
	result["reason"] = poll.Reason
	result["pr_url"] = poll.PRURL
	result["delivery_status"] = poll.DeliveryStatus
	result["merged"] = poll.Merged
	result["auto_merge_enabled"] = poll.AutoMergeEnabled
	result["next_poll_at"] = poll.NextPollAt
	result["delivery_state"] = poll.DeliveryState
	return result
}
