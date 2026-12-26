package pipeline

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
	"github.com/donwellus/aiw/prompts"
)

var (
	ErrPaused          = errors.New("run pausada aguardando aprovação")
	ErrNeedsInput      = errors.New("tarefa precisa de input antes de continuar")
	ErrPauseRequested  = errors.New("pausa solicitada")
	ErrDeliveryPending = errors.New("entrega pendente")
	ErrWaitingNetwork  = errors.New("run aguardando conectividade de rede")
)

const PauseMarker = "PAUSE"
const CancelMarker = "CANCEL"

type StackRequest struct {
	ParentTaskID string `json:"parent_task_id"`
	ParentRunID  string `json:"parent_run_id"`
	ParentBranch string `json:"parent_branch"`
}

type Options struct {
	RunID          string
	AutoApprove    bool
	EngineOverride string
	BudgetUSD      float64
	CreatePR       bool
	// Stack, quando presente, cria a run empilhada na branch head do PR pai.
	Stack *StackRequest
	// DeliveryModeOverride é um modo já resolvido (pr|local|none) herdado de
	// uma run anterior. Vazio = usar a config. Nunca aceita "auto".
	DeliveryModeOverride string
	DisableWriteBack     bool
	Drain                <-chan struct{}
	DrainFile            bool
	OnDelivery           func(*RunState) error
	SyncBase             bool
	AllowNeedsInput      bool
	ResumeMode           bool
}

type Result struct {
	RunID    string
	Status   string
	Stage    string
	RunDir   string
	Worktree string
	Branch   string
	PRURL    string
	PRMerged bool
	Summary  string
	Usage    engine.Usage
}

type createPRFunc func(ctx context.Context, dir, title, body, base, head string) (string, error)

type Pipeline struct {
	Cfg            *config.Config
	Sources        SourceOpener
	Engines        *engine.Registry
	Telemetry      telemetry.Client
	Log            *slog.Logger
	Limiter        *engine.Limiter
	CI             ci.LogProvider
	CheckProvider  CIProvider
	NetworkBackoff *netcheck.Backoff

	promptSet *prompts.Set

	// createPRFn é uma seam de teste; nil = implementação com gh.
	createPRFn createPRFunc
	// mergePRFn é uma seam de teste do gh pr merge; nil = exec.CommandContext.
	mergePRFn mergeCommandFunc
	// saveRunFn é uma seam de teste da persistência; nil = saveRun.
	saveRunFn func(*RunState, string) error
	// renameBranchFn é uma seam de teste do rename de branch; nil =
	// (*worktree.Worktree).RenameBranch.
	renameBranchFn func(context.Context, *worktree.Worktree, string) error
	// reviewerFn é seam de teste do reviewer externo; nil = reviewer do host
	// do codebase (GitHub).
	reviewerFn func(*RunState) (source.PullRequestReviewer, error)
	// editPRBaseFn é seam de teste do `gh pr edit --base`; nil = implementação
	// default via exec.CommandContext.
	editPRBaseFn func(ctx context.Context, dir, prURL, base string) error
	// externalSyncGH é seam de teste do `gh api` da análise de commits
	// externos; nil = ExecRunner("gh") do PATH.
	externalSyncGH hostgithub.Runner
}

func (p *Pipeline) ghRunner() hostgithub.Runner {
	if p != nil && p.externalSyncGH != nil {
		return p.externalSyncGH
	}
	return hostgithub.ExecRunner("gh")
}

// SourceOpener abstrai a abertura de fontes, permitindo injetar fontes falsas
// em testes.
type SourceOpener interface {
	Open(name string) (source.Source, error)
}

func (p *Pipeline) ciProvider() ci.LogProvider {
	if p.CI != nil {
		return p.CI
	}
	return ci.NewGitHubProvider()
}

func New(cfg *config.Config) *Pipeline {
	return NewWithPrompts(cfg, nil)
}

// NewWithPrompts cria um pipeline com um conjunto de prompts injetado. set nil
// equivale ao conjunto embedded.
func NewWithPrompts(cfg *config.Config, set *prompts.Set) *Pipeline {
	if set == nil {
		set = prompts.Embedded()
	}
	return &Pipeline{
		Cfg:       cfg,
		Sources:   sources.NewRegistry(cfg),
		Engines:   engine.NewRegistry(cfg),
		Telemetry: telemetry.New(cfg.Telemetry),
		Log:       slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})),
		Limiter:   engine.NewLimiter(),
		promptSet: set,
	}
}

// Prompts retorna o conjunto de prompts do pipeline. Pipelines montados sem o
// set caem no conjunto embedded.
func (p *Pipeline) Prompts() *prompts.Set {
	if p == nil || p.promptSet == nil {
		return prompts.Embedded()
	}
	return p.promptSet
}

func (p *Pipeline) WithLogger(logger *slog.Logger) *Pipeline {
	clone := *p
	clone.Log = logger
	return &clone
}

func (p *Pipeline) NewRunID(task *source.Task) string {
	return p.newRunID(task)
}

func (p *Pipeline) Run(ctx context.Context, task *source.Task, ref source.Ref, repo string, opts Options) (*Result, error) {
	if task == nil {
		return nil, errors.New("tarefa vazia")
	}
	resolved, baseFetch, err := codebase.ResolveForRun(ctx, p.Cfg, task, repo)
	if err != nil {
		return nil, fmt.Errorf("resolvendo codebase: %w", err)
	}
	configured := configuredDeliveryMode(p.Cfg)
	if strings.TrimSpace(opts.DeliveryModeOverride) != "" {
		configured, err = resolveDeliveryModeOverride(opts.DeliveryModeOverride)
		if err != nil {
			return nil, err
		}
	}
	mode, err := resolveDeliveryMode(configured, resolved.Remote, resolved.Provider)
	if err != nil {
		if len(resolved.Warnings) > 0 {
			err = fmt.Errorf("%w; avisos de codebase: %s", err, strings.Join(resolved.Warnings, "; "))
		}
		return nil, err
	}
	if err := validateCreatePROption(opts.CreatePR, mode); err != nil {
		return nil, err
	}

	stacked := opts.Stack != nil
	stackParentBranch := ""
	stackBaseCommit := ""
	if stacked {
		stackParentBranch = strings.TrimSpace(opts.Stack.ParentBranch)
		if stackParentBranch == "" {
			return nil, errors.New("empilhamento exige parent_branch")
		}
		if strings.TrimSpace(resolved.Remote) == "" {
			return nil, errors.New("empilhamento exige codebase.remote configurado com remote efetivo")
		}
		if err := worktree.FetchBranch(ctx, resolved.Path, resolved.Remote, stackParentBranch); err != nil {
			if netErr := netcheck.WrapNetwork("stack.fetch", err); netErr != nil {
				return nil, netErr
			}
			return nil, fmt.Errorf("fetch obrigatório da branch do pai %s/%s: %w", resolved.Remote, stackParentBranch, err)
		}
		remoteRefName := "refs/remotes/" + resolved.Remote + "/" + stackParentBranch
		exists, err := worktree.RefExists(ctx, resolved.Path, remoteRefName)
		if err != nil {
			return nil, fmt.Errorf("verificando branch do pai %s: %w", remoteRefName, err)
		}
		if !exists {
			return nil, fmt.Errorf("branch do pai %q não encontrada no remote %q", stackParentBranch, resolved.Remote)
		}
		stackBaseCommit, err = worktree.ResolveCommit(ctx, resolved.Path, remoteRefName)
		if err != nil {
			return nil, fmt.Errorf("resolvendo head da branch do pai %s: %w", remoteRefName, err)
		}
	}

	runID := opts.RunID
	if runID == "" {
		runID = p.newRunID(task)
	}
	run := newRunState(runID, task, ref, task.Source, resolved.Path)
	run.EngineOverride = opts.EngineOverride
	run.DeliveryMode = mode
	run.CreatePR = mode == DeliveryModePR
	if stacked {
		run.BaseBranch = stackParentBranch
		run.BaseCommit = stackBaseCommit
		run.StackParent = &StackParentState{TaskID: opts.Stack.ParentTaskID, RunID: opts.Stack.ParentRunID}
		run.Stacked = true
	} else {
		run.BaseBranch = resolved.Branch
		run.BaseCommit = resolved.BaseCommit // commit de partida; vale também se a worktree falhar
	}
	run.CodebaseRemote = resolved.Remote
	run.CodebaseProvider = resolved.Provider
	run.CodebaseWarnings = append([]string(nil), resolved.Warnings...)
	dir := p.runDir(run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(dir, "task.json"), task); err != nil {
		return nil, err
	}
	if !stacked {
		p.emitBaseFetch(dir, baseFetch)
	}

	branch := worktree.BranchForRun(p.Cfg.Delivery.BranchPrefixValue(), runID, task.Title)
	baseRef := resolved.BaseCommit
	if stacked {
		baseRef = stackBaseCommit
	}
	wt, err := worktree.CreateWithBranch(ctx, resolved.Path, p.Cfg.DataDir(), runID, baseRef, branch)
	if err != nil {
		run.DrainPauseRequestID = ""
		run.Status = "failed"
		run.Error = err.Error()
		if saveErr := saveRun(run, dir); saveErr != nil {
			p.Log.Warn("falha ao salvar run.json", "error", saveErr)
		} else {
			p.emitCodebaseWarnings(dir, resolved.Warnings)
		}
		appendEvent(dir, "run.failed", map[string]any{"error": err.Error()})
		return &Result{RunID: run.ID, Status: "failed", RunDir: dir, Summary: "falha ao criar worktree"}, err
	}
	wt.Remote = resolved.Remote
	run.Worktree = wt.Path
	run.Branch = wt.Branch
	run.BaseCommit = wt.BaseCommit
	if err := saveRun(run, dir); err != nil {
		return nil, err
	}
	p.emitCodebaseWarnings(dir, resolved.Warnings)
	if stacked {
		appendEvent(dir, "stack.started", map[string]any{
			"parent_task_id": opts.Stack.ParentTaskID,
			"parent_run_id":  opts.Stack.ParentRunID,
			"parent_branch":  stackParentBranch,
			"base_commit":    run.BaseCommit,
			"child_branch":   run.Branch,
			"run_id":         run.ID,
		})
	}
	appendEvent(dir, "run.start", map[string]any{"task": run.Task.ExternalID, "repo": run.Repo, "branch": run.Branch, "engine": opts.EngineOverride})
	return p.runPipeline(ctx, run, opts)
}

func (p *Pipeline) Resume(ctx context.Context, runID string, opts Options) (*Result, error) {
	dir := filepath.Join(p.Cfg.RunsDir(), runID)
	run, err := loadRun(filepath.Join(dir, "run.json"))
	if err != nil {
		return nil, fmt.Errorf("carregando run %s: %w", runID, err)
	}
	if strings.TrimSpace(run.Worktree) != "" {
		if _, statErr := os.Stat(run.Worktree); statErr == nil {
			if err := RestoreParkedArtifacts(dir, run.Worktree); err != nil {
				return nil, fmt.Errorf("restaurando artefatos estacionados da run %s: %w", runID, err)
			}
		}
	}
	run.DrainPauseRequestID = ""
	if run.Status == "needs_input" && !opts.AllowNeedsInput {
		return nil, fmt.Errorf("run %s aguarda input; edite a tarefa na fonte e execute novamente", runID)
	}
	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		return p.result(run, "pausada"), envErr
	}
	if err := p.ensureCodebaseState(ctx, run, dir); err != nil {
		return nil, err
	}
	mode, err := p.ensureDeliveryMode(run, dir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.DeliveryModeOverride) != "" {
		return nil, errors.New("DeliveryModeOverride é exclusivo de Run/rerun; Resume usa o modo persistido")
	}
	if err := validateCreatePROption(opts.CreatePR, mode); err != nil {
		return nil, err
	}
	opts.SyncBase = true
	opts.ResumeMode = true
	if run.ExternalReview != nil && run.ExternalReview.DecisionResume != nil {
		if ActiveDecisionResume(run) || run.ExternalReview.DecisionResume.Phase == DecisionResumePhaseCompleted {
			opts.SyncBase = false
		}
		if run.ExternalReview.DecisionResume.Phase == DecisionResumePhaseCompleted {
			run.ExternalReview.DecisionResume = nil
		}
	}
	_ = os.Remove(filepath.Join(dir, PauseMarker))
	_ = os.Remove(filepath.Join(dir, CancelMarker))
	if opts.EngineOverride == "" {
		opts.EngineOverride = run.EngineOverride
	}
	if run.Status == "paused" && run.Network != nil {
		run.Network = nil
	}
	stacked := run.StackParent != nil || strings.TrimSpace(run.StackRetargetBase) != "" || run.StackSyncPending
	if _, err := os.Stat(run.Worktree); err != nil {
		if stacked && run.Status == "paused" && run.BranchSync != nil && run.BranchSync.Status == "failed" && !run.BranchSync.ManualRetryRequested {
			run.BranchSync.ManualRetryRequested = true
			_ = saveRun(run, dir)
		}
		return p.resumeWithoutWorktree(ctx, run, opts, dir)
	}
	if stacked && run.Status == "paused" && run.BranchSync != nil && run.BranchSync.Status == "failed" {
		res, syncErr := p.SyncBranch(ctx, runID, SyncBranchOptions{
			Strategy:         SyncBranchMerge,
			StackPropagation: true,
			Automatic:        false,
			BudgetUSD:        opts.BudgetUSD,
		})
		if syncErr == nil && (res == nil || res.Result == "failed" || res.Result == "conflict" || res.Result == "skipped") {
			msg := "sync de branch pendente"
			if res != nil && res.Error != "" {
				msg = res.Error
			}
			syncErr = errors.New(msg)
		}
		fresh, loadErr := LoadRun(p.Cfg, runID)
		if loadErr != nil {
			return nil, loadErr
		}
		run = fresh
		if syncErr != nil {
			return p.result(run, "sync de branch pendente"), syncErr
		}
	}
	run.Status = "running"
	run.Error = ""
	if err := saveRun(run, dir); err != nil {
		return nil, err
	}
	appendEvent(dir, "run.resume", map[string]any{"stage": run.Stage})
	return p.runPipeline(ctx, run, opts)
}

func (p *Pipeline) resumeWithoutWorktree(ctx context.Context, run *RunState, opts Options, dir string) (*Result, error) {
	mode := p.deliveryModeOf(run)
	if mode != DeliveryModePR {
		return nil, fmt.Errorf("worktree %s ausente; delivery.mode %q não tem recuperação sem worktree", run.Worktree, mode)
	}
	p.ensurePRURL(run)
	if p.prExists(run) && strings.TrimSpace(run.PRURL) == "" {
		return nil, errors.New("PR registrado sem URL; reconcilie/adote o PR")
	}
	merged := run.PRMerged
	state := ""
	status := prStatus{}
	if !merged && strings.TrimSpace(run.PRURL) != "" {
		checked, err := p.checkProvider().Checks(ctx, run)
		if err == nil {
			status = checked
			state = status.State
			merged = strings.EqualFold(status.State, "MERGED")
		} else if netErr := netcheck.WrapNetwork("pr.status", err); netErr != nil {
			if handled := p.handleNetworkFailure(run, netErr, dir); handled != nil {
				return p.result(run, "aguardando rede"), handled
			}
			return nil, netErr
		}
	}
	if strings.TrimSpace(run.PRURL) != "" && !merged && state == "" {
		state = "desconhecido"
	}
	if !merged && strings.EqualFold(strings.TrimSpace(state), "CLOSED") {
		p.recordPRClosed(ctx, run, status)
	}
	if merged {
		if _, err := p.recordPRMerged(ctx, run, status); err != nil {
			return nil, err
		}
		run.DrainPauseRequestID = ""
		run.Status = "running"
		run.Error = ""
		p.save(run, dir)
		if err := p.finishDeliverySuccess(ctx, run, opts, "worktree_missing_pr_merged"); err != nil {
			return p.result(run, "aguardando rede"), err
		}
		return p.result(run, "concluída"), nil
	}
	return nil, fmt.Errorf("worktree %s ausente e PR %s não está MERGED (estado=%s)", run.Worktree, run.PRURL, state)
}

func (p *Pipeline) runPipeline(ctx context.Context, run *RunState, opts Options) (*Result, error) {
	dir := p.runDir(run)
	budget := opts.BudgetUSD
	if budget <= 0 {
		budget = p.Cfg.Defaults.BudgetUSD
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{
		ID:   run.ID,
		Name: "aiw.run",
		Input: map[string]any{
			"task": run.Task,
			"repo": run.Repo,
		},
		Metadata: map[string]any{
			"source":     run.Source,
			"branch":     run.Branch,
			"repo":       run.Repo,
			"task_id":    run.Task.ExternalID,
			"budget_usd": budget,
		},
		Tags:      []string{"aiw", run.Source, p.Cfg.Defaults.Engine},
		SessionID: run.ID,
	})

	var runErr error
	defer func() {
		trace.Score("success", boolScore(run.Status == "succeeded"), run.Status)
		trace.Score("cost_usd", run.Usage.CostUSD, "")
		trace.End(map[string]any{
			"status":        run.Status,
			"run_id":        run.ID,
			"branch":        run.Branch,
			"pr_url":        run.PRURL,
			"cost_usd":      run.Usage.CostUSD,
			"input_tokens":  run.Usage.InputTokens,
			"output_tokens": run.Usage.OutputTokens,
		}, runErr)
		if err := p.Telemetry.Flush(context.Background()); err != nil {
			p.Log.Warn("falha ao enviar telemetria", "error", err)
		}
	}()

	ctx = WithPauseSources(ctx, PauseSources{RunMarker: true, Drain: opts.Drain, DrainFile: opts.DrainFile, cancelMarker: true})
	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	runErr = envErr
	if runErr == nil {
		if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncResume, nil); absorbErr != nil {
			runErr = absorbErr
		} else if outcome.Deferred && run.Stage != "deliver" {
			runErr = p.pendingForExternalOutcome(outcome, nil)
		} else {
			runErr = p.syncBaseIfNeeded(ctx, run, trace, opts, budget)
		}
	}
	if runErr == nil {
		runErr = p.execute(ctx, run, trace, opts, budget)
	}
	if runErr == nil {
		runErr = p.validateCompletion(run)
	}
	if runErr != nil {
		var envExecErr *envFileExecutionError
		if errors.As(runErr, &envExecErr) {
			run.Status = "paused"
			run.Error = envExecErr.Error()
			p.save(run, dir)
			appendEvent(dir, "run.paused", map[string]any{
				"stage":    run.Stage,
				"reason":   run.Error,
				"env_file": true,
			})
			return p.result(run, "pausada"), runErr
		}
		if netErr := p.handleNetworkFailure(run, runErr, dir); netErr != nil {
			summary := "aguardando rede"
			if run.Status == "paused" {
				summary = "pausada"
			}
			return p.result(run, summary), netErr
		}
		if errors.Is(runErr, ErrPauseRequested) {
			run.DrainPauseRequestID = ""
			var pauseErr *PauseRequestedError
			if errors.As(runErr, &pauseErr) {
				run.DrainPauseRequestID = pauseErr.DrainRequestID
			}
			run.Status = "paused"
			run.Error = ""
			p.save(run, dir)
			meta := map[string]any{"stage": run.Stage}
			if run.DrainPauseRequestID != "" {
				meta["drain_request_id"] = run.DrainPauseRequestID
			}
			appendEvent(dir, "run.pause_requested", meta)
			return p.result(run, "pausada"), runErr
		}
		if errors.Is(runErr, ErrPaused) || errors.Is(runErr, ErrDeliveryPending) {
			run.DrainPauseRequestID = ""
			run.Status = "paused"
			run.Error = ""
			if errors.Is(runErr, ErrDeliveryPending) {
				if run.Delivery != nil && (run.Delivery.Status == "" || run.Delivery.Status == "paused") {
					p.setDeliveryStatus(run, "paused")
				}
			}
			if err := saveRun(run, dir); err != nil {
				p.Log.Warn("falha ao salvar run.json", "error", err)
			}
			appendEvent(dir, "run.paused", map[string]any{"stage": run.Stage, "delivery": errors.Is(runErr, ErrDeliveryPending)})
			res := p.result(run, "pausada")
			return res, runErr
		}
		if errors.Is(runErr, ErrNeedsInput) {
			alreadyNeedsInput := run.Status == "needs_input"
			run.DrainPauseRequestID = ""
			run.Status = "needs_input"
			if !alreadyNeedsInput || strings.TrimSpace(run.Error) == "" {
				run.Error = runErr.Error()
			}
			p.save(run, dir)
			if !alreadyNeedsInput {
				appendEvent(dir, "run.needs_input", map[string]any{"stage": run.Stage, "error": runErr.Error()})
			}
			return p.result(run, "aguardando input"), runErr
		}
		if errors.Is(runErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			run.DrainPauseRequestID = ""
			run.Status = "canceled"
			run.Error = runErr.Error()
			p.save(run, dir)
			appendEvent(dir, "run.canceled", map[string]any{"stage": run.Stage})
			return p.result(run, "cancelada"), runErr
		}
		run.DrainPauseRequestID = ""
		run.Status = "failed"
		run.Error = runErr.Error()
		if err := saveRun(run, dir); err != nil {
			p.Log.Warn("falha ao salvar run.json", "error", err)
		}
		appendEvent(dir, "run.failed", map[string]any{"error": runErr.Error()})
		_ = p.writeBack(ctx, run, runErr, opts)
		return p.result(run, "falhou"), runErr
	}

	run.DrainPauseRequestID = ""
	run.Stage = "done"
	if run.Delivery != nil {
		run.Delivery.NextPollAt = time.Time{}
	}
	p.save(run, dir)
	if netErr := p.writeBack(ctx, run, nil, opts); netErr != nil {
		summary := "aguardando rede"
		if run.Status == "paused" {
			summary = "pausada"
		}
		return p.result(run, summary), netErr
	}
	run.Status = "succeeded"
	p.resetNetwork(run)
	p.save(run, dir)
	appendEvent(dir, "run.succeeded", map[string]any{"branch": run.Branch, "pr_url": run.PRURL})
	return p.result(run, "concluída"), nil
}

func (p *Pipeline) syncBaseIfNeeded(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64) error {
	if !opts.SyncBase {
		return nil
	}
	return p.syncBaseWorktree(ctx, run, trace, opts, budget, !IsPreImplementationStage(run.Stage))
}

func (p *Pipeline) syncBaseWorktree(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64, postImplementation bool) error {
	if postImplementation && p.baseUpdateBlocksLegacyBaseSync(run) {
		return nil
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		appendEvent(p.runDir(run), "base.sync.skipped", map[string]any{"stage": run.Stage, "reason": "worktree_missing"})
		if postImplementation {
			return nil
		}
		return fmt.Errorf("%w: worktree %s ausente: %v", ErrNeedsInput, run.Worktree, err)
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	changed, err := wt.Changed(ctx)
	if err != nil {
		return fmt.Errorf("%w: verificando worktree: %v", ErrNeedsInput, err)
	}
	if changed {
		base := p.baseSyncState(run)
		base.Status = "skipped"
		base.LastError = "worktree com alterações não commitadas"
		base.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "base.sync.skipped", map[string]any{"stage": run.Stage, "reason": "dirty_worktree"})
		if postImplementation {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNeedsInput, base.LastError)
	}

	baseRef := baseBranch(ctx, run)
	restoreBaseSync := keepState(&run.BaseSync)
	base := p.baseSyncState(run)
	base.BaseRef = baseRef
	base.FromCommit = run.BaseCommit
	base.Status = "syncing"
	base.UpdatedAt = time.Now().UTC()
	stackMarker := run.StackParent != nil || strings.TrimSpace(run.StackRetargetBase) != "" || run.StackSyncPending
	parentTask, parentRun := stackParentIDs(run)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "base.sync.start", map[string]any{"base": baseRef, "from": run.BaseCommit})
	trace.Event("base.sync.start", map[string]any{"base": baseRef, "from": run.BaseCommit})

	oldHead, err := wt.Head(ctx)
	if err != nil {
		return fmt.Errorf("lendo HEAD do worktree: %w", err)
	}
	result, err := wt.SyncBase(ctx, baseRef)
	if result.NewBase != "" {
		base.ToCommit = result.NewBase
	}
	if err != nil {
		if !errors.Is(err, worktree.ErrSubmoduleAlignment) {
			if netErr := netcheck.WrapNetwork("base_sync", err); netErr != nil {
				return netErr
			}
		}
		base.Status = "failed"
		base.Attempts++
		base.LastError = err.Error()
		base.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "base.sync.failed", map[string]any{"base": baseRef, "error": err.Error()})
		return fmt.Errorf("%w: sincronizando base %s: %v", ErrNeedsInput, baseRef, err)
	}
	if len(result.Conflicts) > 0 {
		base.Attempts++
		base.ConflictFiles = append([]string(nil), result.Conflicts...)
		base.UpdatedAt = time.Now().UTC()
		for _, file := range result.Conflicts {
			if protectedConflictPath(file) {
				_, failErr := p.failBaseSync(ctx, run, wt, base, oldHead, fmt.Errorf("conflito em arquivo de requisitos/spec/plano: %s", file))
				return failErr
			}
		}
		conflict := &ConflictState{
			Attempts:     base.Attempts,
			RoundSeq:     p.conflictRoundSeqForCurrentAttempt(run, base.Attempts),
			BaseRef:      baseRef,
			BaseCommit:   result.NewBase,
			BaseMergeSHA: result.NewBase,
			Files:        append([]string(nil), result.Conflicts...),
		}
		handled, conflictErr := p.resolveConflictWithEngine(ctx, run, trace, wt, baseRef, oldHead, result.Conflicts, conflict, budget, func(err error) (bool, error) {
			return p.failBaseSync(ctx, run, wt, base, oldHead, err)
		})
		if errors.Is(conflictErr, ErrPauseRequested) {
			restoreBaseSync()
			p.save(run, p.runDir(run))
		}
		if conflictErr != nil {
			return conflictErr
		}
		if !handled {
			_, failErr := p.failBaseSync(ctx, run, wt, base, oldHead, errors.New("conflito de base não foi resolvido"))
			return failErr
		}
	}
	if result.Merged {
		base.Status = "synced"
		base.LastError = ""
		base.ConflictFiles = nil
		base.UpdatedAt = time.Now().UTC()
		appendEvent(p.runDir(run), "base.synced", map[string]any{"base": baseRef, "from": result.OldBase, "to": result.NewBase})
		trace.Event("base.synced", map[string]any{"base": baseRef, "from": result.OldBase, "to": result.NewBase})
	} else {
		base.Status = "current"
		base.LastError = ""
		base.ConflictFiles = nil
		base.UpdatedAt = time.Now().UTC()
	}
	if result.NewBase != "" {
		run.BaseCommit = result.NewBase
		wt.BaseCommit = result.NewBase
	}
	if result.Merged {
		_ = os.Remove(p.workArtifact(run, "questions.md"))
		_ = os.Remove(filepath.Join(p.runDir(run), "questions.md"))
	}
	if stackMarker {
		newHead, _ := wt.Head(ctx)
		commits := []string(nil)
		if oldHead != "" && newHead != "" && oldHead != newHead {
			commits, _ = wt.LogOneline(ctx, oldHead, newHead, 50)
		}
		run.StackSyncPending = false
		p.updateDeliveryAfterStackSync(run)
		appendEvent(p.runDir(run), "stack.synced", map[string]any{
			"old_head":        oldHead,
			"new_head":        newHead,
			"base_ref":        baseRef,
			"base_commit":     run.BaseCommit,
			"commits":         commits,
			"parent_task_id":  parentTask,
			"parent_run_id":   parentRun,
			"already_current": !result.Merged,
			"run_id":          run.ID,
		})
	}
	p.save(run, p.runDir(run))
	p.mirror(run)
	return nil
}

func (p *Pipeline) baseSyncState(run *RunState) *BaseSyncState {
	if run.BaseSync == nil {
		run.BaseSync = &BaseSyncState{}
	}
	return run.BaseSync
}

func (p *Pipeline) failBaseSync(ctx context.Context, run *RunState, wt *worktree.Worktree, base *BaseSyncState, oldHead string, err error) (bool, error) {
	if rbErr := p.abortMergeAndReset(ctx, wt, oldHead); rbErr != nil {
		err = errors.Join(err, rbErr)
	}
	base.Status = "conflict"
	base.LastError = err.Error()
	base.UpdatedAt = time.Now().UTC()
	p.writeWork(run, "base-conflict.md", "# Conflito ao sincronizar base\n\nBase: "+base.BaseRef+"\n\n"+err.Error()+"\n\n## Arquivos\n\n```\n"+strings.Join(base.ConflictFiles, "\n")+"\n```\n")
	p.writeQuestions(run, []string{"Conflito ao trazer a main para o worktree: " + err.Error()}, nil)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "base.conflict", map[string]any{"base": base.BaseRef, "error": err.Error(), "files": base.ConflictFiles})
	p.mirror(run)
	return true, fmt.Errorf("%w: conflito ao sincronizar base: %v", ErrNeedsInput, err)
}

func (p *Pipeline) execute(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64) error {
	dir := p.runDir(run)
	for i := 0; i < len(run.Stages); i++ {
		st := &run.Stages[i]
		if st.Status == "done" {
			continue
		}
		run.Stage = st.Name
		if st.Status == "gated" && st.Name != "review" {
			gate := st.Name
			switch st.Name {
			case "requirements":
				gate = "spec"
			case "architect":
				gate = "plan"
			}
			if err := p.gate(ctx, run, gate, trace, opts.AutoApprove); err != nil {
				st.Status = "gated"
				p.save(run, dir)
				return err
			}
			st.Status = "done"
			st.EndedAt = time.Now().UTC()
			p.save(run, dir)
			continue
		}
		if err := p.stopRequested(ctx, dir); err != nil {
			return err
		}
		st.StartedAt = time.Now().UTC()
		st.Status = "running"
		run.Stage = st.Name
		appendEvent(dir, "stage.start", map[string]any{"stage": st.Name})
		p.save(run, dir)

		var err error
		switch st.Name {
		case "intake":
			err = p.runIntakeStage(ctx, run, trace, budget, opts)
		case "requirements":
			err = p.runRequirementsStage(ctx, run, trace, budget, opts)
		case "architect":
			err = p.runValidatedStage(ctx, run, trace, "architect", "plan.md", "plan-validator", "plan", budget, opts)
		case "implement":
			err = p.implement(ctx, run, trace, "", budget)
		case "test":
			var ok bool
			ok, err = p.ensureTests(ctx, run, trace, st, budget)
			if err == nil && !ok {
				err = errors.New("testes falharam após as tentativas de correção")
			}
		case "review":
			err = p.reviewLoop(ctx, run, trace, st, budget)
		case "deliver":
			err = p.deliver(ctx, run, trace, opts, budget)
		default:
			err = fmt.Errorf("estágio desconhecido: %s", st.Name)
		}

		if err != nil {
			if errors.Is(err, errScopeEscalated) {
				// O estado já foi resetado e persistido por escalateScope; recomeça
				// o loop pelo primeiro estágio pendente (requirements).
				i = -1
				continue
			}
			if errors.Is(err, ErrPauseRequested) {
				st.Status, st.Error, st.EndedAt = "pending", "", time.Time{}
				p.save(run, dir)
				return err
			}
			st.EndedAt = time.Now().UTC()
			if p.networkEnabled() && netcheck.IsNetwork(err) {
				st.Status = "pending"
				st.Error = err.Error()
				p.save(run, dir)
				appendEvent(dir, "stage.network_wait", map[string]any{"stage": st.Name, "error": err.Error()})
				return err
			}
			if errors.Is(err, errDeliverySizeBlocked) {
				st.Status = "pending"
				st.Error = ""
				p.save(run, dir)
				return err
			}
			if errors.Is(err, ErrPaused) {
				st.Status = "gated"
				p.save(run, dir)
				return err
			}
			if errors.Is(err, ErrDeliveryPending) {
				st.Status = "pending"
				st.Error = err.Error()
				p.save(run, dir)
				return err
			}
			if errors.Is(err, ErrNeedsInput) {
				st.Status = "needs_input"
				st.Error = err.Error()
				p.save(run, dir)
				appendEvent(dir, "stage.needs_input", map[string]any{"stage": st.Name, "error": err.Error()})
				return err
			}
			st.Status = "failed"
			st.Error = err.Error()
			p.save(run, dir)
			appendEvent(dir, "stage.failed", map[string]any{"stage": st.Name, "error": err.Error()})
			return err
		}
		st.Status = "done"
		st.Error = ""
		st.EndedAt = time.Now().UTC()
		p.resetNetwork(run)
		p.save(run, dir)
		appendEvent(dir, "stage.done", map[string]any{"stage": st.Name, "cost_usd": st.CostUSD})
	}
	return nil
}

func (p *Pipeline) runArtifactStage(ctx context.Context, run *RunState, trace telemetry.Trace, stage, artifact string, budget float64, feedback string) error {
	data := p.promptData(run)
	data.Feedback = feedback
	prompt, err := p.renderPrompt(run, stage, data)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, stage)
	res, err := p.callEngine(ctx, run, trace, stage, engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	p.writeWork(run, stage+".output.md", res.Output+"\n")
	artifactPath := p.workArtifact(run, artifact)
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return fmt.Errorf("engine %s não gerou %s e não retornou saída", engineName, artifact)
		}
		p.writeWork(run, artifact, res.Output+"\n")
	}
	p.mirror(run)
	return nil
}

type intakeVerdict struct {
	Decision    string
	Risk        string
	Scope       string
	ScopeReason string
	Questions   []string
	Assumptions []string
	Acceptance  []string
}

func parseIntake(text string) intakeVerdict {
	verdict := intakeVerdict{}
	section := ""
	currentSection := ""
	currentIndex := -1
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		upper := strings.ToUpper(line)
		if strings.HasPrefix(upper, "DECISION:") {
			verdict.Decision = cleanDecision(strings.TrimSpace(line[len("DECISION:"):]))
			currentSection = ""
			currentIndex = -1
			continue
		}
		if strings.HasPrefix(upper, "RISK:") {
			verdict.Risk = cleanDecision(strings.TrimSpace(line[len("RISK:"):]))
			currentSection = ""
			currentIndex = -1
			continue
		}
		if value, ok := controlLineValue(rawLine, "SCOPE_REASON"); ok {
			verdict.ScopeReason = value
			continue
		}
		if value, ok := controlLineValue(rawLine, "SCOPE"); ok {
			verdict.Scope = cleanDecision(value)
			continue
		}
		if strings.HasPrefix(line, "##") {
			heading := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "#")))
			switch {
			case strings.Contains(heading, "perguntas"):
				section = "questions"
			case strings.Contains(heading, "decis") && strings.Contains(heading, "assum"):
				section = "assumptions"
			case strings.Contains(heading, "crit") && strings.Contains(heading, "rio"):
				section = "acceptance"
			default:
				section = ""
			}
			currentSection = ""
			currentIndex = -1
			continue
		}
		if section == "" {
			continue
		}
		item := ""
		switch {
		case strings.HasPrefix(line, "- "):
			item = strings.TrimSpace(line[2:])
		case strings.HasPrefix(line, "* "):
			item = strings.TrimSpace(line[2:])
		}
		if item != "" {
			if isPlaceholderItem(item) {
				currentSection = ""
				currentIndex = -1
				continue
			}
			switch section {
			case "questions":
				verdict.Questions = append(verdict.Questions, item)
				currentIndex = len(verdict.Questions) - 1
			case "assumptions":
				verdict.Assumptions = append(verdict.Assumptions, item)
				currentIndex = len(verdict.Assumptions) - 1
			case "acceptance":
				verdict.Acceptance = append(verdict.Acceptance, item)
				currentIndex = len(verdict.Acceptance) - 1
			}
			currentSection = section
			continue
		}
		if line == "" || currentIndex < 0 || currentSection != section {
			continue
		}
		switch currentSection {
		case "questions":
			verdict.Questions[currentIndex] += " " + line
		case "assumptions":
			verdict.Assumptions[currentIndex] += " " + line
		case "acceptance":
			verdict.Acceptance[currentIndex] += " " + line
		}
	}
	for i := range verdict.Questions {
		verdict.Questions[i] = strings.Join(strings.Fields(verdict.Questions[i]), " ")
	}
	for i := range verdict.Assumptions {
		verdict.Assumptions[i] = strings.Join(strings.Fields(verdict.Assumptions[i]), " ")
	}
	for i := range verdict.Acceptance {
		verdict.Acceptance[i] = strings.Join(strings.Fields(verdict.Acceptance[i]), " ")
	}
	return verdict
}

func cleanDecision(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, "`*_ ")
	return strings.ToUpper(value)
}

func isPlaceholderItem(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	return lower == "" || lower == "-" || lower == "n/a" || strings.HasPrefix(lower, "nenhuma") || strings.HasPrefix(lower, "(nenhuma")
}

func (p *Pipeline) riskyLabels(labels []string) []string {
	var risky []string
	for _, label := range labels {
		for _, configured := range p.Cfg.Intake.RiskLabels {
			if strings.EqualFold(strings.TrimSpace(label), strings.TrimSpace(configured)) {
				risky = append(risky, label)
				break
			}
		}
	}
	return risky
}

func (p *Pipeline) writeQuestions(run *RunState, questions, reasons []string) {
	var builder strings.Builder
	builder.WriteString("# Perguntas e bloqueios do intake\n\n")
	seen := map[string]bool{}
	for _, item := range append(append([]string{}, questions...), reasons...) {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		fmt.Fprintf(&builder, "- %s\n", item)
	}
	p.writeWork(run, "questions.md", builder.String())
}

func (p *Pipeline) intakeBlockingReasons(run *RunState, verdict intakeVerdict) []string {
	var reasons []string
	description := strings.TrimSpace(run.Task.Description)
	descriptionLength := len([]rune(description))
	if descriptionLength == 0 {
		reasons = append(reasons, "descrição vazia")
	} else if descriptionLength < p.Cfg.Intake.MinDescriptionChars {
		reasons = append(reasons, fmt.Sprintf("descrição curta (%d < %d caracteres)", descriptionLength, p.Cfg.Intake.MinDescriptionChars))
	}
	sourceAcceptance := 0
	for _, criterion := range run.Task.Acceptance {
		if strings.TrimSpace(criterion) != "" {
			sourceAcceptance++
		}
	}
	if sourceAcceptance == 0 && len(verdict.Acceptance) == 0 {
		reasons = append(reasons, "sem critérios de aceite")
	}
	if verdict.Decision != "READY" {
		if verdict.Decision == "" {
			reasons = append(reasons, "intake não retornou DECISION")
		} else {
			reasons = append(reasons, "intake retornou DECISION: "+verdict.Decision)
		}
		if len(verdict.Questions) > 0 {
			reasons = append(reasons, fmt.Sprintf("%d pergunta(s) bloqueante(s) no intake", len(verdict.Questions)))
		}
	}
	return reasons
}

func (p *Pipeline) writeAssumptions(run *RunState, items []string) {
	filtered := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		filtered = append(filtered, item)
	}
	if len(filtered) == 0 {
		return
	}
	var builder strings.Builder
	builder.WriteString("# Decisões assumidas e perguntas não bloqueantes\n\n")
	for _, item := range filtered {
		fmt.Fprintf(&builder, "- %s\n", item)
	}
	p.writeWork(run, "assumptions.md", builder.String())
}

func (p *Pipeline) runIntakeStage(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, opts Options) error {
	if err := p.runArtifactStage(ctx, run, trace, "intake", "intake.md", budget, ""); err != nil {
		return err
	}
	verdict := parseIntake(p.readWork(run, "intake.md"))
	reasons := p.intakeBlockingReasons(run, verdict)
	if len(reasons) > 0 {
		blocking := verdict.Questions
		if verdict.Decision == "READY" {
			blocking = nil
		}
		p.writeQuestions(run, blocking, reasons)
		p.writeAssumptions(run, append(append([]string{}, verdict.Assumptions...), verdict.Questions...))
		p.mirror(run)
		return fmt.Errorf("%w: %s", ErrNeedsInput, strings.Join(reasons, "; "))
	}
	p.writeAssumptions(run, append(append([]string{}, verdict.Assumptions...), verdict.Questions...))

	risky := p.riskyLabels(run.Task.Labels)
	p.classifyAndPersistScope(run, trace, verdict, risky)
	riskHigh := strings.EqualFold(verdict.Risk, "HIGH") || len(risky) > 0
	mode := p.Cfg.Workspace.GateModeFor("intake")
	if mode == config.GateHuman || (mode == config.GatePolicy && riskHigh) {
		if opts.AutoApprove {
			run.Gates["intake"] = "approved"
			p.save(run, p.runDir(run))
			appendEvent(p.runDir(run), "gate.approved", map[string]any{"gate": "intake", "mode": "auto"})
			trace.Event("gate.approved", map[string]any{"gate": "intake", "mode": "auto"})
			return nil
		}
		run.Gates["intake"] = "escalated"
		reason := "intake requer aprovação humana"
		if riskHigh {
			detail := "risco alto"
			if verdict.Risk != "" {
				detail = "risco " + verdict.Risk
			}
			if len(risky) > 0 {
				detail += ", labels: " + strings.Join(risky, ", ")
			}
			reason += " (" + detail + ")"
		}
		appendEvent(p.runDir(run), "gate.escalated", map[string]any{"gate": "intake", "reason": reason})
		trace.Event("gate.escalated", map[string]any{"gate": "intake", "reason": reason})
		return fmt.Errorf("%w: %s", ErrPaused, reason)
	}

	run.Gates["intake"] = "approved"
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "gate.approved", map[string]any{"gate": "intake", "mode": string(mode)})
	trace.Event("gate.approved", map[string]any{"gate": "intake", "mode": string(mode)})
	return nil
}

func (p *Pipeline) runValidatedStage(ctx context.Context, run *RunState, trace telemetry.Trace, stage, artifact, validator, gateName string, budget float64, opts Options) error {
	if stage == "requirements" {
		if err := p.prepareRequirementsAttachments(ctx, run); err != nil {
			return err
		}
	}
	attempts := p.Cfg.Defaults.MaxGateRounds
	if attempts < 1 {
		attempts = 1
	}
	feedback := ""
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			_ = os.Remove(p.workArtifact(run, artifact))
		}
		if err := p.runArtifactStage(ctx, run, trace, stage, artifact, budget, feedback); err != nil {
			return err
		}
		if stage == "architect" && ScopeShortcutActive(run) {
			if reason, ok := parseScopeEscalate(p.readWork(run, "plan.md")); ok {
				p.escalateScope(run, trace, reason, ScopeOriginPlan, "architect")
				return errScopeEscalated
			}
		}
		decision, err := p.runValidator(ctx, run, trace, stage, validator, budget)
		if err != nil {
			return err
		}
		if stage == "architect" && ScopeShortcutActive(run) && decision.ScopeEscalate {
			p.escalateScope(run, trace, decision.ScopeEscalateReason, ScopeOriginPlanValidator, "architect")
			return errScopeEscalated
		}
		if decision.Kind == validatorApproved {
			return p.gate(ctx, run, gateName, trace, opts.AutoApprove)
		}
		if decision.Kind == validatorSplit {
			return p.escalateSplitDecision(run, trace, stage, gateName, validator, decision)
		}
		blockers := decision.Blockers
		feedback = strings.Join(blockers, "\n")
		if strings.TrimSpace(feedback) == "" {
			feedback = "validador rejeitou o artefato sem lista de bloqueios"
		}
		appendEvent(p.runDir(run), "validation.rejected", map[string]any{
			"stage":    stage,
			"attempt":  attempt,
			"blockers": blockers,
		})
		trace.Event("validation.rejected", map[string]any{"stage": stage, "attempt": attempt})
	}
	run.Gates[gateName] = "escalated"
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "gate.escalated", map[string]any{"gate": gateName, "reason": "validação automática falhou"})
	trace.Event("gate.escalated", map[string]any{"gate": gateName})
	return fmt.Errorf("%w: %s não passou na validação após %d tentativa(s); aprove manualmente", ErrPaused, artifact, attempts)
}

func (p *Pipeline) runValidator(ctx context.Context, run *RunState, trace telemetry.Trace, targetStage, validator string, budget float64) (validatorDecision, error) {
	data := p.promptData(run)
	prompt, err := p.renderPrompt(run, validator, data)
	if err != nil {
		return validatorDecision{}, err
	}
	engineName, model := p.engineFor(run, targetStage)
	res, err := p.callEngineNamed(ctx, run, trace, targetStage, validator, engineName, model, prompt, budget)
	if err != nil {
		return validatorDecision{}, err
	}
	p.writeWork(run, validator+".output.md", res.Output+"\n")
	artifact := validatorArtifact(validator)
	artifactPath := p.workArtifact(run, artifact)
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return validatorDecision{}, statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return validatorDecision{}, fmt.Errorf("%s não gerou %s nem retornou saída", validator, artifact)
		}
		p.writeWork(run, artifact, res.Output+"\n")
	}
	p.mirror(run)
	decision := parseValidatorDecision(p.readWork(run, artifact))
	return decision, nil
}

type validatorDecisionKind int

const (
	validatorApproved validatorDecisionKind = iota
	validatorRejected
	validatorSplit
)

type validatorPart struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Scope     string   `json:"scope"`
	DependsOn []string `json:"depends_on,omitempty"`
}

type validatorDecision struct {
	Kind                validatorDecisionKind
	Blockers            []string
	Parts               []validatorPart
	Estimate            int
	ScopeEscalate       bool
	ScopeEscalateReason string
}

func normalizeValidatorLine(raw string) string {
	line := strings.TrimSpace(raw)
	for {
		switch {
		case strings.HasPrefix(line, "- "):
			line = strings.TrimSpace(line[2:])
		case strings.HasPrefix(line, "* "):
			line = strings.TrimSpace(line[2:])
		default:
			return line
		}
	}
}

// validatorKeyValue reconhece "CHAVE:" no início da linha (tolerante a caixa e
// a espaços antes dos dois-pontos) e devolve o valor à direita.
func validatorKeyValue(line, key string) (string, bool) {
	upper := strings.ToUpper(line)
	if !strings.HasPrefix(upper, key) {
		return "", false
	}
	rest := strings.TrimLeft(line[len(key):], " \t")
	if !strings.HasPrefix(rest, ":") {
		return "", false
	}
	return strings.TrimSpace(rest[1:]), true
}

func parseValidatorPartLine(line string) (string, string, bool) {
	upper := strings.ToUpper(line)
	if len(line) <= len("PART") || !strings.HasPrefix(upper, "PART") {
		return "", "", false
	}
	if line[len("PART")] != ' ' && line[len("PART")] != '\t' {
		return "", "", false
	}
	rest := strings.TrimSpace(line[len("PART"):])
	idx := strings.Index(rest, ":")
	if idx < 0 {
		return "", "", false
	}
	return strings.TrimSpace(rest[:idx]), strings.TrimSpace(rest[idx+1:]), true
}

func splitValidatorRefs(raw string) []string {
	raw = strings.ReplaceAll(raw, ",", " ")
	return strings.Fields(raw)
}

func parseValidatorDecision(text string) validatorDecision {
	decision := validatorDecision{Kind: validatorRejected}
	decisionSeen := false
	decisionValue := ""
	estimate := 0
	var blockers []string
	var rawParts []validatorPart
	var rawDeps [][]string
	inSplit := false
	currentPart := -1

	for _, rawLine := range strings.Split(text, "\n") {
		line := normalizeValidatorLine(rawLine)
		if line == "" {
			continue
		}
		if value, ok := validatorKeyValue(line, "DECISION"); ok {
			decisionSeen = true
			decisionValue = cleanDecision(value)
			continue
		}
		if value, ok := controlLineValue(line, scopeEscalateKey); ok {
			decision.ScopeEscalate = true
			reason := strings.TrimSpace(value)
			if reason == "" {
				reason = scopeEscalateFallbackReason
			}
			decision.ScopeEscalateReason = reason
			continue
		}
		if _, ok := validatorKeyValue(line, "BLOCKING"); ok {
			blockers = append(blockers, line)
			continue
		}
		if value, ok := validatorKeyValue(line, "ESTIMATE"); ok {
			if parsed, err := strconv.Atoi(strings.TrimSpace(strings.Trim(value, "`*_ "))); err == nil && parsed > 0 {
				estimate = parsed
			}
			continue
		}
		if _, ok := validatorKeyValue(line, "SPLIT"); ok {
			inSplit = true
			currentPart = -1
			continue
		}
		if !inSplit {
			continue
		}
		if id, title, ok := parseValidatorPartLine(line); ok {
			if id == "" || title == "" {
				currentPart = -1
				continue
			}
			rawParts = append(rawParts, validatorPart{ID: id, Title: title})
			rawDeps = append(rawDeps, nil)
			currentPart = len(rawParts) - 1
			continue
		}
		if value, ok := validatorKeyValue(line, "ESCOPO"); ok {
			if currentPart >= 0 {
				rawParts[currentPart].Scope = value
			}
			continue
		}
		if value, ok := validatorKeyValue(line, "DEPENDS_ON"); ok {
			if currentPart >= 0 {
				rawDeps[currentPart] = append(rawDeps[currentPart], splitValidatorRefs(value)...)
			}
			continue
		}
	}

	for i := range rawParts {
		part := rawParts[i]
		seen := map[string]bool{}
		for _, ref := range rawDeps[i] {
			if ref == "" || strings.EqualFold(ref, part.ID) {
				continue
			}
			canonical := ""
			for j := range rawParts {
				if strings.EqualFold(ref, rawParts[j].ID) {
					canonical = rawParts[j].ID
					break
				}
			}
			if canonical == "" || strings.EqualFold(canonical, part.ID) {
				continue
			}
			key := strings.ToUpper(canonical)
			if seen[key] {
				continue
			}
			seen[key] = true
			part.DependsOn = append(part.DependsOn, canonical)
		}
		decision.Parts = append(decision.Parts, part)
	}
	decision.Blockers = blockers
	decision.Estimate = estimate

	if !decisionSeen {
		decision.Kind = validatorRejected
		decision.Blockers = append(decision.Blockers, "validador não retornou DECISION")
		return decision
	}
	switch decisionValue {
	case "APPROVED":
		if len(blockers) == 0 {
			decision.Kind = validatorApproved
		} else {
			decision.Kind = validatorRejected
		}
	case "SPLIT":
		decision.Kind = validatorSplit
		if len(decision.Parts) < 2 {
			decision.Blockers = append(decision.Blockers, "proposta de SPLIT inválida: exige seção SPLIT: com ao menos 2 partes (PART/ESCOPO)")
		}
		if len(blockers) == 0 {
			decision.Blockers = append(decision.Blockers, "validador propôs split sem BLOCKING detalhado")
		}
	default:
		decision.Kind = validatorRejected
		if len(blockers) == 0 {
			decision.Blockers = append(decision.Blockers, "validador rejeitou sem BLOCKING detalhado")
		}
	}
	return decision
}

func (p *Pipeline) escalateSplitDecision(run *RunState, trace telemetry.Trace, stage, gateName, validator string, decision validatorDecision) error {
	artifact := validatorArtifact(validator)
	limit := p.Cfg.Delivery.MaxAddedLinesValue()
	if run.Gates == nil {
		run.Gates = map[string]string{}
	}
	run.Gates[gateName] = "escalated"
	p.mirror(run)
	p.save(run, p.runDir(run))

	parts := decision.Parts
	if parts == nil {
		parts = []validatorPart{}
	}
	detail := fmt.Sprintf("%d partes", len(parts))
	if decision.Estimate > 0 && limit > 0 {
		detail = fmt.Sprintf("estimativa %d linhas > limite %d; %d partes", decision.Estimate, limit, len(parts))
	} else if decision.Estimate > 0 {
		detail = fmt.Sprintf("estimativa %d linhas; %d partes", decision.Estimate, len(parts))
	} else if limit > 0 {
		detail = fmt.Sprintf("limite %d linhas; %d partes", limit, len(parts))
	}
	message := fmt.Sprintf(
		"split proposto pelo %s (%s): leia %s; o coordenador/humano deve criar as issues filhas com depends_on (e start_after/empilhamento quando aplicável) e encerrar/substituir a run original %s; a pipeline não cria issues automaticamente",
		validator, detail, artifact, run.ID,
	)
	meta := map[string]any{
		"stage":    stage,
		"gate":     gateName,
		"limit":    limit,
		"parts":    parts,
		"blockers": decision.Blockers,
		"artifact": artifact,
		"message":  message,
	}
	if decision.Estimate > 0 {
		meta["estimate"] = decision.Estimate
	}
	appendEvent(p.runDir(run), "plan.split_proposed", meta)
	if trace != nil {
		trace.Event("plan.split_proposed", map[string]any{
			"gate":     gateName,
			"parts":    len(parts),
			"limit":    limit,
			"artifact": artifact,
		})
	}
	return fmt.Errorf("%w: %s", ErrPaused, message)
}

func validatorArtifact(validator string) string {
	switch validator {
	case "spec-validator":
		return "spec-review.md"
	case "plan-validator":
		return "plan-review.md"
	default:
		return validator + ".md"
	}
}

func (p *Pipeline) implement(ctx context.Context, run *RunState, trace telemetry.Trace, feedback string, budget float64) error {
	data := p.promptData(run)
	data.Feedback = feedback
	prompt, err := p.renderPrompt(run, "implement", data)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, "implement")
	res, err := p.callEngine(ctx, run, trace, "implement", engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	p.writeWork(run, "implement.output.md", res.Output+"\n")
	artifactPath := p.workArtifact(run, "implement.md")
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		p.writeWork(run, "implement.md", res.Output+"\n")
	}
	p.mirror(run)
	appendEvent(p.runDir(run), "implement.done", map[string]any{"feedback": feedback != ""})
	return nil
}

func (p *Pipeline) ensureTests(ctx context.Context, run *RunState, trace telemetry.Trace, st *StageState, budget float64) (bool, error) {
	ok, log, failure, err := p.runValidation(ctx, run, trace)
	if err != nil {
		return false, err
	}
	attempts := 0
	for !ok && attempts < p.Cfg.Defaults.MaxTestRetries {
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return false, err
		}
		attempts++
		st.Rounds = attempts
		eventName := "tests.retry"
		use := "implement.tests_retry"
		message := "Os testes falharam após a implementação. Corrija os problemas:\n\n"
		if failure == "lint" {
			eventName = "lint.retry"
			use = "implement.lint_retry"
			message = "O lint local falhou após a implementação. Corrija os problemas:\n\n"
		}
		logPath := p.promptLogPathForFailure(run, failure)
		feedback := message + p.digestLogBlock(run, use, logPath, log, 30000)
		if failure == "lint" {
			feedback += "\n\nLog completo: .aiw-run/lint.log\n"
		}
		appendEvent(p.runDir(run), eventName, map[string]any{
			"attempt": attempts,
			"stage":   "implement",
		})
		if err := p.implement(ctx, run, trace, feedback, budget); err != nil {
			if errors.Is(err, ErrPauseRequested) {
				st.Rounds = attempts - 1
			}
			return false, err
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return false, err
		}
		ok, log, failure, err = p.runValidation(ctx, run, trace)
		if err != nil {
			return false, err
		}
	}
	return ok, nil
}

// testFailureFeedback monta o bloco de feedback com o log da última execução
// vermelha usando o extrato determinístico no limite de ensureTests.
func (p *Pipeline) testFailureFeedback(run *RunState, log string) string {
	return "Os testes falharam após a correção. Corrija os problemas:\n\n" +
		p.digestLogBlock(run, "validation.tests", p.workArtifact(run, "test.log"), log, 30000)
}

func (p *Pipeline) resolveReviewBlockers(run *RunState, round int, blocking []string) []string {
	if len(blocking) > 0 {
		return append([]string(nil), blocking...)
	}
	if round < 1 {
		return nil
	}
	name := fmt.Sprintf("review-round-%d.md", round-1)
	content := p.readWork(run, name)
	if strings.TrimSpace(content) == "" {
		if data, err := os.ReadFile(filepath.Join(p.runDir(run), name)); err == nil {
			content = string(data)
		}
	}
	if strings.TrimSpace(content) == "" {
		return nil
	}
	return parseBlocking(content)
}

func (p *Pipeline) readCorrectionContent(run *RunState, round int) string {
	if round < 1 {
		return ""
	}
	name := fmt.Sprintf("correction-round-%d.md", round)
	content := p.readWork(run, name)
	if strings.TrimSpace(content) == "" {
		if data, err := os.ReadFile(filepath.Join(p.runDir(run), name)); err == nil {
			content = string(data)
		}
	}
	return content
}

func (p *Pipeline) writeReviewBlockers(run *RunState, items []string, summary string) {
	var builder strings.Builder
	builder.WriteString("# Revisão bloqueada\n\n")
	for _, item := range items {
		fmt.Fprintf(&builder, "- %s\n", item)
	}
	if strings.TrimSpace(summary) != "" {
		builder.WriteString("\n" + strings.TrimSpace(summary) + "\n")
	}
	pending := normalizedReviewPending(run)
	if pending != nil && len(pending.Blockers) > 0 {
		builder.WriteString("\n## Pendências humanas\n\n")
		for _, blocker := range pending.Blockers {
			fmt.Fprintf(&builder, "- %s [%s] %s\n", blocker.ID, reviewBlockerStatusLabel(blocker.Status), blocker.Text)
			if strings.TrimSpace(blocker.Missing) != "" {
				fmt.Fprintf(&builder, "  - falta: %s\n", strings.TrimSpace(blocker.Missing))
			}
			if strings.TrimSpace(blocker.SuggestedCommand) != "" {
				fmt.Fprintf(&builder, "  - comando sugerido: %s\n", strings.TrimSpace(blocker.SuggestedCommand))
			}
			if len(blocker.Parts) > 0 {
				parts := sortedUniqueInts(blocker.Parts)
				partsText := make([]string, 0, len(parts))
				for _, part := range parts {
					partsText = append(partsText, fmt.Sprintf("%d", part))
				}
				fmt.Fprintf(&builder, "  - partes: %s\n", strings.Join(partsText, ", "))
			}
			fmt.Fprintf(&builder, "  - registre a evidência com: aiw evidence %s --blocker %s --text \"<resposta ou dado que falta>\"\n", run.ID, blocker.ID)
		}
		for _, record := range pending.Evidence {
			status := "não aplicada"
			if record.Applied {
				status = "aplicada"
			}
			fmt.Fprintf(&builder, "- evidência %s [%s] autor=%s registrada_em=%s bytes=%d diff_hash=%s\n",
				record.ID, status, record.Author, record.RecordedAt.UTC().Format(time.RFC3339Nano), record.Bytes, record.DiffHash)
		}
	}
	builder.WriteString("\nRevise os blockers, ajuste o código ou use um target de refine se a spec/plano precisarem mudar.\n")
	p.writeWork(run, "review-blockers.md", builder.String())
}

func emitReviewPendingHuman(runDir string, pending *ReviewPendingState, round int) {
	if pending == nil || len(pending.Blockers) == 0 {
		return
	}
	blockers := make([]map[string]any, 0, len(pending.Blockers))
	for _, blocker := range pending.Blockers {
		entry := map[string]any{
			"id":                blocker.ID,
			"text":              blocker.Text,
			"missing":           blocker.Missing,
			"suggested_command": blocker.SuggestedCommand,
			"parts":             append([]int(nil), blocker.Parts...),
			"from_round":        blocker.FromRound,
			"status":            blocker.Status,
			"round":             round,
			"reason":            "needs_clarification",
			"motivo":            "needs_clarification",
		}
		blockers = append(blockers, entry)
	}
	meta := map[string]any{
		"round":    round,
		"blockers": blockers,
	}
	if len(blockers) == 1 {
		for key, value := range blockers[0] {
			if key == "round" {
				continue
			}
			meta[key] = value
		}
	}
	appendEvent(runDir, "review.pending_human", meta)
}

func (p *Pipeline) reviewLoop(ctx context.Context, run *RunState, trace telemetry.Trace, st *StageState, budget float64) error {
	testLog := p.readWork(run, "test.log")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		return err
	}
	if err := p.checkDeliverySize(run, diff); err != nil {
		return err
	}

	maxRounds := p.Cfg.Defaults.MaxReviewRounds
	progress := normalizedReviewProgress(run)
	round := progress.Round
	blocking := append([]string(nil), progress.Blockers...)
	step := progress.Step
	if st != nil {
		st.Rounds = round
	}
	var correctionInputs []string
	if len(progress.CorrectionInputs) > 0 {
		correctionInputs = append([]string(nil), progress.CorrectionInputs...)
	}

	for {
		switch step {
		case ReviewStepReview:
			progress = normalizedReviewProgress(run)
			prevPending := cloneReviewPending(run.ReviewPending)
			// Retomada sem evidência nova: não chama engine e pede a ação humana.
			if progress.AwaitingEvidence && len(blocking) == 0 && !hasRecordedEvidence(run) {
				items := pendingBlockerTexts(run)
				summary := ReviewPendingSummary(run)
				p.writeReviewBlockers(run, items, summary)
				p.persistReviewProgressState(run, st, ReviewProgressState{
					Round:            round,
					Step:             ReviewStepReview,
					AwaitingEvidence: true,
					CorrectionInputs: append([]string(nil), correctionInputs...),
				})
				p.mirror(run)
				return fmt.Errorf("%w: %s", ErrPaused, summary)
			}
			postBefore := progress.PostEvidence
			candidates := pendingEvidenceCandidates(run)
			currentDiffHash := ReviewDiffHash(p.readWork(run, "diff.patch"))
			postNow := postBefore || len(candidates) > 0
			p.persistReviewProgressState(run, st, ReviewProgressState{
				Round:            round,
				Step:             ReviewStepReview,
				PostEvidence:     postNow,
				CorrectionInputs: append([]string(nil), correctionInputs...),
			})
			if postNow && !postBefore {
				blockersByID := pendingBlockersByID(run)
				parts := reviewEvidenceAffectedParts(candidates, blockersByID)
				appendEvent(p.runDir(run), "review.evidence.resumed", map[string]any{
					"round":              round,
					"evidence_ids":       reviewEvidenceIDs(candidates),
					"blocker_ids":        reviewEvidenceBlockerIDs(candidates, blockersByID),
					"parts":              parts,
					"stale":              len(reviewEvidenceStaleIDs(candidates, currentDiffHash)) > 0,
					"stale_evidence_ids": reviewEvidenceStaleIDs(candidates, currentDiffHash),
				})
			}
			blocking = nil
			if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
				return err
			}
			// Guarda o estado revisado anterior para desfazer a persistência
			// quando a revisão em modo diferença pausar por pendência humana:
			// a retomada pós-evidência no mesmo round precisa reconstruir a
			// mesma diferença/partição para reaproveitar os checkpoints.
			prevReviewState, _ := p.loadReviewState(ctx, run)
			result, err := p.runReviewStructured(ctx, run, trace, testLog, round, budget)
			if err != nil {
				return err
			}
			blocking = result.Blockers
			if len(blocking) == 0 {
				next, _, _, changed := updateReviewPending(run, prevPending, nil, nil, nil, round, result.AppliedEvidenceIDs)
				run.ReviewPending = next
				if changed && prevPending != nil && len(prevPending.Blockers) > 0 {
					appendEvent(p.runDir(run), "review.pending_human", map[string]any{
						"round":    round,
						"blockers": []map[string]any{},
					})
				}
				p.persistReviewProgressState(run, st, ReviewProgressState{Round: round, Step: ReviewStepReview})
				return nil
			}
			var outcomes []*CorrectionOutcome
			if round >= 1 {
				if correction := p.readCorrectionContent(run, round); strings.TrimSpace(correction) != "" {
					inputs := append([]string(nil), correctionInputs...)
					if len(inputs) == 0 {
						inputs = p.resolveReviewBlockers(run, round, nil)
					}
					if len(inputs) == 0 {
						inputs = append([]string(nil), blocking...)
					}
					resolved := resolveCorrectionOutcomes(inputs, correction)
					outcomes = mapCorrectionOutcomes(inputs, resolved, blocking)
				}
			}
			next, human, fixable, changed := updateReviewPending(run, prevPending, blocking, result.PartsByBlocker, outcomes, round, result.AppliedEvidenceIDs)
			run.ReviewPending = next
			if next != nil {
				p.save(run, p.runDir(run))
			}
			if changed && (next != nil || (prevPending != nil && len(prevPending.Blockers) > 0)) {
				if next != nil && len(next.Blockers) > 0 {
					emitReviewPendingHuman(p.runDir(run), next, round)
				} else if prevPending != nil && len(prevPending.Blockers) > 0 {
					appendEvent(p.runDir(run), "review.pending_human", map[string]any{
						"round":    round,
						"blockers": []map[string]any{},
					})
				}
			}
			if len(fixable) == 0 && len(human) > 0 {
				if result.Mode == ReviewModeDifference && prevReviewState != nil {
					p.persistReviewState(run, *prevReviewState)
				}
				summary := ReviewPendingSummary(run)
				p.writeReviewBlockers(run, blocking, summary)
				p.persistReviewProgressState(run, st, ReviewProgressState{
					Round:            round,
					Step:             ReviewStepReview,
					AwaitingEvidence: true,
					CorrectionInputs: append([]string(nil), correctionInputs...),
				})
				p.mirror(run)
				return fmt.Errorf("%w: %s", ErrPaused, summary)
			}
			if len(human) > 0 {
				// Fluxo misto: a correção continua apenas com os corrigíveis,
				// mas a pendência humana permanece visível em
				// review-blockers.md junto dos bloqueios já exibidos.
				p.writeReviewBlockers(run, blocking, "")
				p.mirror(run)
			}
			fixableTexts := make([]string, 0, len(fixable))
			for _, ref := range fixable {
				fixableTexts = append(fixableTexts, ref.Text)
			}
			if round >= maxRounds && !postNow {
				p.writeReviewBlockers(run, blocking, "")
				p.persistReviewProgressState(run, st, ReviewProgressState{
					Round:            round,
					Step:             ReviewStepReview,
					Blockers:         blocking,
					CorrectionInputs: append([]string(nil), correctionInputs...),
				})
				p.mirror(run)
				return fmt.Errorf("%w: revisão ainda com %d bloqueio(s) após %d rodada(s)", ErrPaused, len(blocking), round)
			}
			round++
			step = ReviewStepCorrect
			blocking = fixableTexts
			correctionInputs = append([]string(nil), fixableTexts...)
			if st != nil {
				st.Rounds = round
			}
			appendEvent(p.runDir(run), "review.blocking", map[string]any{"round": round, "blocking": blocking})
			p.persistReviewProgressState(run, st, ReviewProgressState{
				Round:            round,
				Step:             step,
				Blockers:         blocking,
				CorrectionInputs: append([]string(nil), correctionInputs...),
			})
		case ReviewStepCorrect:
			blocking = p.resolveReviewBlockers(run, round, blocking)
			correctionInputs = append([]string(nil), blocking...)
			p.persistReviewProgress(run, st, round, ReviewStepCorrect, 0, 0, blocking)
			if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
				return err
			}
			if err := p.correct(ctx, run, trace, blocking, round, budget); err != nil {
				return err
			}
			step = ReviewStepTests
			p.persistReviewProgress(run, st, round, step, 0, 0, blocking)
		case ReviewStepTests:
			blocking = p.resolveReviewBlockers(run, round, blocking)
			correctionInputs = append([]string(nil), blocking...)
			p.persistReviewProgress(run, st, round, ReviewStepTests, 0, 0, blocking)
			if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
				return err
			}
			ok, log, failure, err := p.runValidationWithRetry(ctx, run, trace, "correct", round, func(kind, failedLog string) error {
				feedback := formatCorrectionFeedback(blocking) + "\n\n" + p.validationFailureFeedback(run, kind, failedLog)
				if err := p.correctWithFeedback(ctx, run, trace, feedback, len(blocking), round, budget); err != nil {
					return err
				}
				return p.stopRequested(ctx, p.runDir(run))
			})
			if err != nil {
				return err
			}
			if !ok {
				message := "testes falharam após a correção da revisão"
				section := "Testes"
				if failure == "lint" {
					message = "lint falhou após a correção da revisão"
					section = "Lint"
				}
				logPath := p.promptLogPathForFailure(run, failure)
				logBlock := p.digestLogBlock(run, "review.blockers_log", logPath, log, 20000)
				p.writeWork(run, "review-blockers.md", "# Revisão bloqueada\n\n"+message+"\n\n## "+section+"\n\n```\n"+logBlock+"\n```\n")
				p.persistReviewProgress(run, st, round, ReviewStepTests, 0, 0, blocking)
				p.mirror(run)
				return fmt.Errorf("%w: %s", ErrPaused, message)
			}
			p.persistReviewProgressState(run, st, ReviewProgressState{
				Round:            round,
				Step:             ReviewStepReview,
				CorrectionInputs: append([]string(nil), correctionInputs...),
			})
			blocking = nil
			if _, err := p.snapshotDiff(run); err != nil {
				return err
			}
			testLog = log
			step = ReviewStepReview
		default:
			return fmt.Errorf("passo de revisão desconhecido: %q", step)
		}
	}
}

func (p *Pipeline) correct(ctx context.Context, run *RunState, trace telemetry.Trace, blocking []string, round int, budget float64) error {
	return p.correctWithFeedback(ctx, run, trace, formatCorrectionFeedback(blocking), len(blocking), round, budget)
}

func (p *Pipeline) correctWithFeedback(ctx context.Context, run *RunState, trace telemetry.Trace, feedback string, blockingCount, round int, budget float64) error {
	data := p.promptData(run)
	data.Feedback = feedback
	data.ReviewRound = round
	data.CorrectionPath = p.workArtifact(run, fmt.Sprintf("correction-round-%d.md", round))
	prompt, err := p.renderPrompt(run, "correct", data)
	if err != nil {
		return err
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "correct", "correction", engineName, model, prompt, budget)
	if err != nil {
		return err
	}
	p.writeWork(run, "correction.output.md", res.Output+"\n")
	artifactPath := p.workArtifact(run, fmt.Sprintf("correction-round-%d.md", round))
	if _, statErr := os.Stat(artifactPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return fmt.Errorf("engine %s não gerou correction-round-%d.md", engineName, round)
		}
		p.writeWork(run, fmt.Sprintf("correction-round-%d.md", round), res.Output+"\n")
	}
	p.mirror(run)
	appendEvent(p.runDir(run), "correction.done", map[string]any{"round": round, "blocking": blockingCount})
	return nil
}

func reviewPartResult(content string) (string, int) {
	blockers := parseBlocking(content)
	if len(blockers) == 0 {
		return "approved", 0
	}
	return "blocked", len(blockers)
}

type reviewRunResult struct {
	Content            string
	Blockers           []string
	PartsByBlocker     map[string][]int
	AppliedEvidenceIDs []string
	Mode               string
}

func (p *Pipeline) runReview(ctx context.Context, run *RunState, trace telemetry.Trace, testLog string, round int, budget float64) (string, error) {
	result, err := p.runReviewStructured(ctx, run, trace, testLog, round, budget)
	if err != nil {
		return "", err
	}
	return result.Content, nil
}

func (p *Pipeline) runReviewStructured(ctx context.Context, run *RunState, trace telemetry.Trace, testLog string, round int, budget float64) (reviewRunResult, error) {
	diff := p.readWork(run, "diff.patch")
	currentDiffHash := ReviewDiffHash(diff)
	blockersByID := pendingBlockersByID(run)
	evidenceCandidates := pendingEvidenceCandidates(run)
	limit := p.Cfg.Defaults.ReviewMaxDiffBytesValue()
	files := sortDiffFiles(parseDiffFiles(diff))
	engineName, model := p.engineFor(run, "review")

	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	currentTree, err := wt.ContentTree(ctx)
	if err != nil {
		return reviewRunResult{}, err
	}
	decision := p.decideReviewMode(ctx, run, round, currentTree)
	p.emitReviewModeEvent(run, round, decision)
	previousReview := p.previousReviewPath(run, round)

	baseData := func() prompts.Data {
		return p.reviewBaseData(run, testLog, round, len(diff), limit, decision, previousReview)
	}
	persistReview := func() {
		p.persistReviewState(run, p.reviewStateFor(run, round, currentTree, decision, files))
	}

	if decision.Mode == ReviewModeDifference {
		result, err := p.runReviewDifference(ctx, run, trace, round, limit, diff, files, currentTree, decision, previousReview, testLog, engineName, model, budget, currentDiffHash, blockersByID, evidenceCandidates)
		result.Mode = decision.Mode
		return result, err
	}

	appliedSet := map[string]bool{}
	addApplied := func(records []ReviewEvidenceRecord) {
		for _, record := range records {
			if record.ID != "" {
				appliedSet[record.ID] = true
			}
		}
	}
	appliedIDs := func() []string {
		if len(appliedSet) == 0 {
			return nil
		}
		ids := make([]string, 0, len(appliedSet))
		for id := range appliedSet {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids
	}

	if len(diff) <= limit {
		p.persistReviewProgress(run, nil, round, ReviewStepReview, 1, 1, nil)
		appendEvent(p.runDir(run), "review.part.started", map[string]any{
			"round": round,
			"part":  1,
			"total": 1,
		})
		data := baseData()
		data.Diff = diff
		data.DiffOmitted = false
		addApplied(evidenceCandidates)
		applyReviewEvidenceToData(&data, evidenceCandidates, blockersByID, currentDiffHash)
		prompt, err := p.renderPrompt(run, "review", data)
		if err != nil {
			return reviewRunResult{}, err
		}
		if err := p.removeReviewArtifact(run, "review.md"); err != nil {
			return reviewRunResult{}, err
		}
		res, err := p.callEngine(ctx, run, trace, "review", engineName, model, prompt, budget)
		if err != nil {
			return reviewRunResult{}, err
		}
		p.writeWork(run, "review.output.md", res.Output+"\n")
		engineContent, err := p.finalizeReviewArtifact(run, "review.md", res.Output, engineName)
		if err != nil {
			return reviewRunResult{}, err
		}
		var coverage string
		if len(files) == 0 {
			coverage, err = renderCoverageTable(files, nil)
		} else {
			paths := make([]string, 0, len(files))
			for _, f := range files {
				paths = append(paths, f.Path)
			}
			coverage, err = renderCoverageTable(files, []reviewPart{{Number: 1, Files: paths}})
		}
		if err != nil {
			return reviewRunResult{}, err
		}
		final := assembleReviewFinal(engineContent, coverage)
		p.writeWork(run, "review.md", final)
		p.writeWork(run, fmt.Sprintf("review-round-%d.md", round), final)
		p.mirror(run)
		result, blockers := reviewPartResult(final)
		appendEvent(p.runDir(run), "review.part.done", map[string]any{
			"round":    round,
			"part":     1,
			"total":    1,
			"result":   result,
			"blockers": blockers,
		})
		persistReview()
		return reviewRunResult{
			Content:            final,
			Blockers:           parseBlocking(final),
			AppliedEvidenceIDs: appliedIDs(),
			Mode:               decision.Mode,
		}, nil
	}

	parts := partitionReviewParts(files, limit)
	if len(files) == 0 || len(parts) == 0 {
		return reviewRunResult{}, errors.New("diff acima do limite sem seções de arquivo parseáveis para revisão por partes")
	}
	total := len(parts)
	index := formatDiffIndex(files)
	rawByPath := diffRawSectionsByPath(diff)
	store := p.loadReviewCheckpoints(run)
	partContents := make([]string, 0, len(parts))
	for _, part := range parts {
		partName := fmt.Sprintf("review-part-%d.md", part.Number)
		filesSorted := sortedCopy(part.Files)
		hash := reviewPartDigest(rawByPath, filesSorted, ReviewModeComplete, "")
		recordsForPart := reviewEvidenceForPart(evidenceCandidates, blockersByID, part.Number, total)
		evidenceDigest := reviewEvidenceDigest(recordsForPart, currentDiffHash)
		if content, ok := findReviewCheckpoint(store, round, filesSorted, hash, evidenceDigest); ok {
			addApplied(recordsForPart)
			p.persistReviewProgress(run, nil, round, ReviewStepReview, part.Number, total, nil)
			appendEvent(p.runDir(run), "review.part.started", map[string]any{
				"round": round,
				"part":  part.Number,
				"total": total,
			})
			p.writeWork(run, partName, content)
			reusedMeta := map[string]any{
				"round": round,
				"part":  part.Number,
				"total": total,
				"files": append([]string(nil), filesSorted...),
				"hash":  hash,
			}
			if evidenceDigest != "" {
				reusedMeta["evidence_digest"] = evidenceDigest
			}
			appendEvent(p.runDir(run), "review.part.reused", reusedMeta)
			partContents = append(partContents, content)
			p.mirror(run)
			result, blockers := reviewPartResult(content)
			appendEvent(p.runDir(run), "review.part.done", map[string]any{
				"round":    round,
				"part":     part.Number,
				"total":    total,
				"result":   result,
				"blockers": blockers,
			})
			continue
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return reviewRunResult{}, err
		}
		p.persistReviewProgress(run, nil, round, ReviewStepReview, part.Number, total, nil)
		appendEvent(p.runDir(run), "review.part.started", map[string]any{
			"round": round,
			"part":  part.Number,
			"total": total,
		})
		data := baseData()
		data.Diff = ""
		data.DiffOmitted = true
		data.DiffIndex = index
		data.ReviewPartNumber = part.Number
		data.ReviewPartTotal = total
		data.ReviewPartFiles = append([]string(nil), part.Files...)
		data.ReviewPath = p.workArtifact(run, partName)
		addApplied(recordsForPart)
		applyReviewEvidenceToData(&data, recordsForPart, blockersByID, currentDiffHash)
		prompt, err := p.renderPrompt(run, "review", data)
		if err != nil {
			return reviewRunResult{}, err
		}
		if err := p.removeReviewArtifact(run, partName); err != nil {
			return reviewRunResult{}, err
		}
		res, err := p.callEngine(ctx, run, trace, "review", engineName, model, prompt, budget)
		if err != nil {
			return reviewRunResult{}, err
		}
		p.writeWork(run, fmt.Sprintf("review-part-%d.output.md", part.Number), res.Output+"\n")
		content, err := p.finalizeReviewArtifact(run, partName, res.Output, engineName)
		if err != nil {
			return reviewRunResult{}, err
		}
		putReviewCheckpoint(&store, round, filesSorted, hash, evidenceDigest, content)
		if err := p.saveReviewCheckpoints(run, store); err != nil && p.Log != nil {
			p.Log.Warn("falha ao gravar checkpoints de revisão", "error", err)
		}
		partContents = append(partContents, content)
		p.mirror(run)
		result, blockers := reviewPartResult(content)
		appendEvent(p.runDir(run), "review.part.done", map[string]any{
			"round":    round,
			"part":     part.Number,
			"total":    total,
			"result":   result,
			"blockers": blockers,
		})
	}

	partBlockers := make([]reviewPartBlockers, 0, len(parts))
	for i, content := range partContents {
		partBlockers = append(partBlockers, reviewPartBlockers{Part: parts[i].Number, Items: parseBlocking(content)})
	}
	blockers, partsByBlocker := groupReviewBlockersWithParts(partBlockers)
	baseBody := "APROVADO"
	if len(blockers) > 0 {
		baseBody = strings.Join(blockers, "\n")
	}
	coverage, err := renderCoverageTable(files, parts)
	if err != nil {
		return reviewRunResult{}, err
	}
	final := assembleReviewFinal(baseBody, coverage)
	p.writeWork(run, "review.md", final)
	p.writeWork(run, fmt.Sprintf("review-round-%d.md", round), final)
	p.mirror(run)
	persistReview()
	return reviewRunResult{
		Content:            final,
		Blockers:           blockers,
		PartsByBlocker:     partsByBlocker,
		AppliedEvidenceIDs: appliedIDs(),
		Mode:               decision.Mode,
	}, nil
}

func (p *Pipeline) deliver(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64) error {
	span := trace.Span("stage.deliver", map[string]any{"branch": run.Branch})
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}

	if _, err := p.absorbExternalHead(ctx, run, trace, externalSyncDeliver, wt); err != nil {
		span.End(nil, err)
		return err
	}

	diff, err := p.snapshotDiff(run)
	if err != nil {
		span.End(nil, err)
		return err
	}
	if err := p.checkDeliverySize(run, diff); err != nil {
		span.End(nil, err)
		return err
	}
	if run.ExternalReview != nil && run.ExternalReview.DecisionResume != nil {
		handled, resumeErr := p.runDecisionResume(ctx, run, trace, opts, budget)
		if resumeErr != nil {
			span.End(nil, resumeErr)
			return resumeErr
		}
		if handled {
			if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
				pendingErr := externalDecisionPendingError()
				span.End(nil, pendingErr)
				return pendingErr
			}
			diff, err = p.snapshotDiff(run)
			if err != nil {
				span.End(nil, err)
				return err
			}
			if err := p.checkDeliverySize(run, diff); err != nil {
				span.End(nil, err)
				return err
			}
		}
	}
	if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
		pendingErr := externalDecisionPendingError()
		span.End(nil, pendingErr)
		return pendingErr
	}
	changed, err := wt.Changed(ctx)
	if err != nil {
		span.End(nil, err)
		return err
	}
	if !changed {
		ahead, err := wt.CommitsAhead(ctx)
		if err != nil {
			span.End(nil, err)
			return err
		}
		if ahead == 0 {
			err := errors.New("nenhuma alteração detectada no worktree")
			span.End(nil, err)
			return err
		}
	}

	needsNewPR := p.deliveryModeOf(run) == DeliveryModePR && !p.prExists(run)
	if len(p.Cfg.LintCommands()) > 0 && (changed || needsNewPR) {
		if err := p.validateBeforeDelivery(ctx, run, trace, budget); err != nil {
			span.End(nil, err)
			return err
		}
		changed, err = wt.Changed(ctx)
		if err != nil {
			span.End(nil, err)
			return err
		}
		diff, err = p.snapshotDiff(run)
		if err != nil {
			span.End(nil, err)
			return err
		}
		if err := p.checkDeliverySize(run, diff); err != nil {
			span.End(nil, err)
			return err
		}
	}
	meta, err := p.resolveDeliveryMetadata(ctx, run, trace, budget, changed, needsNewPR)
	if err != nil {
		span.End(nil, err)
		return err
	}
	if meta != nil && meta.Valid && meta.Source == "pr.md" && p.Cfg.Delivery.BranchPrefixValue() == "type" {
		desired := worktree.BranchForRun("type", run.ID, meta.Title)
		if err := p.maybeRenameRunBranch(ctx, run, wt, desired); err != nil {
			span.End(nil, err)
			return err
		}
	}

	if changed {
		if meta == nil || !meta.Valid {
			err := fmt.Errorf("%w: metadado de título ausente para o commit", ErrDeliveryPending)
			span.End(nil, err)
			return err
		}
		title, err := validateDeliveryTitle(meta.Title)
		if err != nil {
			err = fmt.Errorf("%w: %v", ErrDeliveryPending, err)
			span.End(nil, err)
			return err
		}
		committed, err := wt.Commit(ctx, title)
		if err != nil {
			span.End(nil, err)
			return err
		}
		if !committed {
			err := errors.New("commit não criado: nenhuma alteração")
			span.End(nil, err)
			return err
		}
		outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncDeliver, wt)
		if absorbErr != nil {
			span.End(nil, absorbErr)
			return absorbErr
		}
		if outcome.Deferred {
			pendingErr := p.pendingForExternalOutcome(outcome, nil)
			span.End(nil, pendingErr)
			return pendingErr
		}
	}

	if err := p.ensureBaseInBranch(ctx, run, wt, trace, opts, budget); err != nil {
		if p.delegatedMerge() && p.deliveryModeOf(run) == DeliveryModePR &&
			strings.TrimSpace(run.PRURL) != "" && errors.Is(err, ErrDeliveryPending) {
			p.ensurePRReview(run)
		}
		span.End(nil, err)
		return err
	}

	switch run.DeliveryMode {
	case DeliveryModePR:
		if err := p.deliverPR(ctx, run, trace, opts, budget, wt, meta); err != nil {
			span.End(nil, err)
			return err
		}
	case DeliveryModeLocal:
		if err := p.deliverLocal(ctx, run, trace, budget); err != nil {
			span.End(nil, err)
			return err
		}
	case DeliveryModeNone:
		// sem entrega: branch/worktree preservados, sem PR nem merge local.
	case "":
		err := errors.New("delivery_mode não resolvido; faça resume/rerun para persistir o modo")
		span.End(nil, err)
		return err
	default:
		err := fmt.Errorf("delivery_mode inválido %q", run.DeliveryMode)
		span.End(nil, err)
		return err
	}

	summary := fmt.Sprintf("# Entrega\n\nRun: %s\nBranch: %s\nPR: %s\n\n## Spec\n\n%s\n", run.ID, run.Branch, run.PRURL, truncateForPrompt(p.readWork(run, "spec.md"), 8000))
	p.writeWork(run, "deliver.md", summary)
	p.mirror(run)
	span.End(map[string]any{"pr_url": run.PRURL, "branch": run.Branch}, nil)
	return nil
}

func (p *Pipeline) autoMerge() bool {
	return p.mergeMode() == MergeModeAuto
}

type prAutoMergeRequest struct {
	EnabledAt   string `json:"enabledAt,omitempty"`
	MergeMethod string `json:"mergeMethod,omitempty"`
}

type prCheck struct {
	TypeName    string `json:"__typename"`
	Name        string `json:"name"`
	Context     string `json:"context"`
	Status      string `json:"status"`
	State       string `json:"state"`
	Conclusion  string `json:"conclusion"`
	DetailsURL  string `json:"detailsUrl"`
	TargetURL   string `json:"targetUrl"`
	HeadSHA     string `json:"head_sha,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

type prStatus struct {
	State            string    `json:"state"`
	Mergeable        string    `json:"mergeable"`
	MergeStateStatus string    `json:"mergeStateStatus"`
	BaseRefName      string    `json:"baseRefName"`
	HeadRefName      string    `json:"headRefName"`
	ReviewDecision   string    `json:"reviewDecision"`
	HeadRefOid       string    `json:"headRefOid"`
	BaseRefOid       string    `json:"baseRefOid,omitempty"`
	StatusChecks     []prCheck `json:"statusCheckRollup"`
	// AutoMergeRequest é preenchido best-effort pelo provider GitHub somente em
	// delivery.merge: delegated (gh pr view --json autoMergeRequest).
	AutoMergeRequest *prAutoMergeRequest `json:"autoMergeRequest,omitempty"`
}

func (p *Pipeline) awaitAndMergePR(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, resume bool) error {
	if p.deliveryMerged(run) {
		_, err := p.recordPRMerged(ctx, run, prStatus{})
		return err
	}
	if ActiveDecisionResume(run) {
		return decisionResumeActiveError(run)
	}
	if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
		return externalDecisionPendingError()
	}
	if resume {
		// Retomada humana recomeça o orçamento de tentativas transitórias
		// do log de CI.
		p.resetCILogWaits(run)
	}
	if StackMergeLocked(run) {
		reason := stackMergeBlockedReason(run)
		return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	poll := p.Cfg.Delivery.CIPollInterval.Std()
	if poll <= 0 {
		poll = 10 * time.Second
	}
	timeout := p.Cfg.Delivery.CITimeout.Std()
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	reviewer, err := p.externalReviewer(ctx, run)
	if err != nil {
		return err
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncAwaitMerge, wt); absorbErr != nil {
		return absorbErr
	} else if outcome.Deferred {
		return p.pendingForExternalOutcome(outcome, nil)
	}
	deadline := time.Now().Add(timeout)
	pr := source.PullRequest{
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		TaskID:     run.Task.ExternalID,
	}
	provider := p.checkProvider()
	seenHeads := map[string]bool{}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status: DeliveryStatusWaitingCI,
		Reason: "aguardando CI/revisão do PR",
	})

retry:
	for {
		if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncAwaitMerge, wt); absorbErr != nil {
			return absorbErr
		} else if outcome.Deferred {
			return p.pendingForExternalOutcome(outcome, nil)
		}
		status, err := provider.Checks(ctx, run)
		if err != nil {
			return err
		}
		p.pruneCILogWaits(run, status)
		if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
			p.recordPRClosed(ctx, run, status)
			return fmt.Errorf("%w: entrega bloqueada: PR está CLOSED", ErrDeliveryPending)
		}
		if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
			_, recordErr := p.recordPRMerged(ctx, run, status)
			return recordErr
		}
		external, err := p.reconcileHead(ctx, run, status, seenHeads)
		if err != nil {
			return err
		}
		if external {
			continue
		}
		currentHead := ""
		if run.CIFix != nil {
			currentHead = strings.TrimSpace(run.CIFix.LastHead)
		}
		if resume && !strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
			recheck, perr := p.applyResumePolicy(ctx, run, status, trace)
			if perr != nil {
				return perr
			}
			if recheck {
				wt.BaseCommit = run.BaseCommit
				continue
			}
		}
		if !staleHead(status, currentHead) && p.resolveConflictsEnabled() && prHasConflict(status) {
			previous := snapshotDeliveryState(run)
			p.transitionDeliveryState(run, DeliveryTransition{
				Status:         DeliveryStatusResolvingConflict,
				Reason:         "resolvendo conflito com o PR",
				WorktreeInUse:  true,
				WorktreeReason: "resolvendo conflito com o PR",
			})
			handled, err := p.resolveMergeConflict(ctx, run, trace, wt, status, budget)
			if err != nil {
				p.restoreDeliveryStateIfPaused(run, previous, err)
				return err
			}
			if handled {
				if head, err := wt.Head(ctx); err == nil {
					p.setPushedHead(ctx, run, head)
				}
				p.transitionDeliveryState(run, DeliveryTransition{
					Status: DeliveryStatusWaitingCI,
					Reason: "conflito resolvido; aguardando CI",
				})
				continue
			}
		}
		if reviewer != nil {
			review, err := reviewer.ReadPullRequestReview(ctx, pr)
			if err != nil {
				return fmt.Errorf("%w: lendo review externo: %v", ErrDeliveryPending, err)
			}
			// auto não usa Threads nem BlockOnDecision (ADR 030, #179).
			outcome, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, pr, externalReviewRequest{Feedback: review.Feedback}, budget)
			if err != nil {
				return err
			}
			if outcome.Handled {
				if outcome.Fixed {
					if head, err := wt.Head(ctx); err == nil {
						p.setPushedHead(ctx, run, head)
					}
				}
				continue
			}
			if strings.TrimSpace(review.Decision) != "" {
				status.ReviewDecision = review.Decision
			}
		}
		currentHead = ""
		if run.CIFix != nil {
			currentHead = strings.TrimSpace(run.CIFix.LastHead)
		}
		if staleHead(status, currentHead) || p.statusChecksStaleForHead(status, currentHead) {
			status.Mergeable = "UNKNOWN"
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusWaitingCI,
				Reason: "aguardando o PR refletir o head " + currentHead,
			})
			if time.Now().After(deadline) {
				return p.pauseHeadSync(ctx, run, currentHead, status.HeadRefOid)
			}
			if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
				return err
			}
			continue
		}
		if failures := p.failedCIFixChecks(status); len(failures) > 0 {
			previous := snapshotDeliveryState(run)
			previousRound := 0
			if previous != nil {
				previousRound = previous.Round
			}
			fixed, transient, fixErr := p.remediateCIFailures(ctx, run, trace, wt, failures, budget, previousRound)
			if fixErr != nil {
				if errors.Is(fixErr, ErrPauseRequested) {
					p.restoreDeliveryStateIfPaused(run, previous, fixErr)
					return fixErr
				}
				if isCITransientError(fixErr) {
					p.clearCIFixTransientError(run)
					if run.Delivery != nil && IsActiveDeliveryStatus(run.Delivery.Status) {
						p.transitionDeliveryState(run, DeliveryTransition{
							Status:        DeliveryStatusWaitingCI,
							Round:         previousRound,
							RoundExplicit: true,
							Reason:        "CI transitório; aguardando novo check",
						})
					}
					if time.Now().After(deadline) {
						reason := p.ciTimeoutReason(run, failures[0])
						return p.pauseCIFixKind(run, checkName(failures[0]), "timeout", reason, "")
					}
					if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
						return err
					}
					continue
				}
				if errors.Is(fixErr, ErrDeliveryPending) {
					return fixErr
				}
				reason := truncateReason("falha operacional na correção de CI: "+fixErr.Error(), 120)
				if previous != nil && run.Delivery != nil && IsActiveDeliveryStatus(run.Delivery.Status) {
					p.restoreDeliverySnapshot(run, previous, reason)
				}
				return fixErr
			}
			if fixed {
				head := ""
				if run.CIFix != nil {
					head = strings.TrimSpace(run.CIFix.LastHead)
				}
				if head == "" {
					if resolved, err := wt.RevParse(ctx, "HEAD"); err == nil {
						head = strings.TrimSpace(resolved)
					}
				}
				p.setPushedHead(ctx, run, head)
				p.transitionDeliveryState(run, DeliveryTransition{
					Status:        DeliveryStatusWaitingCI,
					Round:         previousRound,
					RoundExplicit: true,
					Reason:        "correção de CI publicada; aguardando checks",
				})
				continue
			}
			if transient != nil {
				p.clearCIFixTransientError(run)
				if run.Delivery != nil && IsActiveDeliveryStatus(run.Delivery.Status) {
					p.transitionDeliveryState(run, DeliveryTransition{
						Status:        DeliveryStatusWaitingCI,
						Round:         previousRound,
						RoundExplicit: true,
						Reason:        "CI transitório; aguardando novo check",
					})
				}
				// Backoff/limite persistidos por check: transitório mantém
				// waiting_ci estável sem consumir rodada; esgotar pausa timeout.
				wait, pauseErr := p.ciTransientWait(run, *transient, deadline)
				if pauseErr != nil {
					return pauseErr
				}
				p.setDeliveryStatus(run, "waiting_ci")
				if err := p.waitPoll(ctx, p.runDir(run), wait); err != nil {
					return err
				}
				continue
			}
		}
		if err := p.pauseCancelledCIFix(run, status); err != nil {
			return err
		}
		if resume {
			changed, baseErr := p.evaluateBaseUpdate(ctx, run, status, trace, baseKindFor(run))
			if baseErr != nil {
				return baseErr
			}
			if changed {
				wt.BaseCommit = run.BaseCommit
				p.setDeliveryStatus(run, "waiting_ci")
				continue
			}
		}
		ready, pending, reason := p.evaluatePRStatus(status)
		if reason != "" {
			if strings.HasPrefix(reason, "check ") && strings.HasSuffix(reason, " falhou") {
				name := strings.TrimSuffix(strings.TrimPrefix(reason, "check "), " falhou")
				check, _ := findStatusCheck(status, name)
				if blockedReason, blocked := p.ciLogWaitBlocked(run, check); blocked {
					return fmt.Errorf("%w: %s", ErrDeliveryPending, blockedReason)
				}
				if wait, pending := p.ciLogWaitBackoffPending(run, check, time.Now()); pending {
					p.setDeliveryStatus(run, "waiting_ci")
					if err := p.waitPoll(ctx, p.runDir(run), wait); err != nil {
						return err
					}
					continue
				}
				res, capErr := p.captureCIFailureLog(ctx, run, check)
				switch {
				case capErr == nil:
					return p.pauseCIFixKind(run, name, "blocked", reason, res.Log)
				case netcheck.IsNetwork(capErr):
					return capErr
				case errors.Is(capErr, ci.ErrTransient):
					p.recordCILogTransient(run, check)
					p.transitionDeliveryState(run, DeliveryTransition{
						Status: DeliveryStatusWaitingCI,
						Reason: "CI transitório; aguardando novo check",
					})
					wait, pauseErr := p.ciTransientWait(run, check, deadline)
					if pauseErr != nil {
						return pauseErr
					}
					p.setDeliveryStatus(run, "waiting_ci")
					if err := p.waitPoll(ctx, p.runDir(run), wait); err != nil {
						return err
					}
					continue
				case errors.Is(capErr, ci.ErrPermanent):
					return p.pauseCIFixKind(run, name, "permanent",
						"não foi possível obter o log do CI (permanente): "+capErr.Error(), "")
				default:
					return p.pauseCIFixKind(run, name, "blocked",
						reason+" (log indisponível: "+capErr.Error()+")", "")
				}
			}
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusNeedsDecision,
				Reason: truncateReason("entrega bloqueada: "+reason, 120),
			})
			return fmt.Errorf("%w: entrega bloqueada: %s", ErrDeliveryPending, reason)
		}
		if ready {
			break
		}
		if !pending {
			reason := "aguardando CI ou mergeabilidade do PR"
			p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Reason: reason})
			if time.Now().After(deadline) {
				return fmt.Errorf("%w: timeout aguardando PR %s", ErrDeliveryPending, run.PRURL)
			}
			if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
				return err
			}
			continue
		}
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: "aguardando CI/revisão do PR",
		})
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: timeout aguardando CI/review externo do PR %s", ErrDeliveryPending, run.PRURL)
		}
		if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
			return err
		}
	}

	concurrency := p.Cfg.Delivery.MergeConcurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	release, err := p.Limiter.Acquire(ctx, "merge:"+filepath.Clean(run.Repo), concurrency)
	if err != nil {
		return err
	}
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncAwaitMerge, wt); absorbErr != nil {
		release()
		return absorbErr
	} else if outcome.Deferred {
		release()
		return p.pendingForExternalOutcome(outcome, nil)
	}
	status, err := provider.Checks(ctx, run)
	if err != nil {
		release()
		return err
	}
	if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
		release()
		p.recordPRClosed(ctx, run, status)
		return fmt.Errorf("%w: entrega bloqueada: PR está CLOSED", ErrDeliveryPending)
	}
	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		release()
		_, recordErr := p.recordPRMerged(ctx, run, status)
		return recordErr
	}
	external, err := p.reconcileHead(ctx, run, status, seenHeads)
	if err != nil {
		release()
		return err
	}
	if external {
		release()
		goto retry
	}
	currentHead := ""
	if run.CIFix != nil {
		currentHead = strings.TrimSpace(run.CIFix.LastHead)
	}
	if staleHead(status, currentHead) || p.statusChecksStaleForHead(status, currentHead) {
		status.Mergeable = "UNKNOWN"
	}
	ready, _, reason := p.evaluatePRStatus(status)
	if reason != "" || !ready || p.ensurePublishedHeadForMerge(ctx, run, status) != nil {
		release()
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: "aguardando CI/mergeabilidade do PR",
		})
		if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
			p.recordPRClosed(ctx, run, status)
			return fmt.Errorf("%w: entrega bloqueada: PR está CLOSED", ErrDeliveryPending)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: timeout aguardando PR %s", ErrDeliveryPending, run.PRURL)
		}
		if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
			return err
		}
		goto retry
	}
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncAwaitMerge, wt); absorbErr != nil {
		release()
		return absorbErr
	} else if outcome.Deferred {
		release()
		return p.pendingForExternalOutcome(outcome, nil)
	} else if outcome.Changed {
		release()
		goto retry
	}
	if err := p.ensurePublishedHeadForMerge(ctx, run, status); err != nil {
		release()
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: DeliveryStatusWaitingCI,
			Reason: "aguardando head publicado para merge",
		})
		if time.Now().After(deadline) {
			return err
		}
		if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
			return err
		}
		goto retry
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:         DeliveryStatusMerging,
		Reason:         "concluindo merge do PR",
		WorktreeInUse:  true,
		WorktreeReason: "concluindo merge do PR",
	})
	method := p.mergeMethod()
	args := []string{"pr", "merge", run.PRURL, "--" + method}
	_, stderr, mergeErr := p.runMergeCommand(ctx, mergeWorkdir(run), args)
	if mergeErr != nil {
		msg := stderr
		if netErr := netcheck.ClassifyOutput("pr.merge", msg, exitCode(mergeErr), nil); netErr != nil && netcheck.IsNetwork(netErr) {
			release()
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusWaitingCI,
				Reason: "falha de rede no merge do PR",
			})
			return netErr
		}
		merged, _ := provider.Checks(ctx, run)
		if merged.State != "MERGED" {
			release()
			p.transitionDeliveryState(run, DeliveryTransition{
				Status: DeliveryStatusWaitingCI,
				Reason: truncateReason("falha no merge do PR: "+msg, 120),
			})
			return fmt.Errorf("%w: merge do PR: %v: %s", ErrDeliveryPending, mergeErr, msg)
		}
		status = merged
	}
	release()
	if _, err := p.recordPRMerged(ctx, run, status); err != nil {
		return err
	}
	return nil
}

func (p *Pipeline) MergePR(ctx context.Context, runID string) error {
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		return err
	}
	ctx, envErr := p.prepareExecutionEnv(ctx, run)
	if envErr != nil {
		p.pauseRunForEnvFile(run, envErr)
		return envErr
	}
	if strings.TrimSpace(run.PRURL) == "" {
		return fmt.Errorf("run %s não tem PR", runID)
	}
	if err := p.ensureCodebaseState(ctx, run, p.runDir(run)); err != nil {
		return err
	}
	if p.deliveryMerged(run) {
		if _, err := p.recordPRMerged(ctx, run, prStatus{}); err != nil {
			return err
		}
		return p.finishDeliverySuccess(ctx, run, Options{}, "manual")
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "aiw.merge"})
	defer trace.End(map[string]any{"run_id": run.ID, "pr_url": run.PRURL}, nil)
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	if outcome, absorbErr := p.absorbExternalHead(ctx, run, trace, externalSyncMergePR, wt); absorbErr != nil {
		return absorbErr
	} else if outcome.Deferred {
		return p.pendingForExternalOutcome(outcome, nil)
	}

	switch p.mergeMode() {
	case MergeModeAuto:
		status, statusErr := p.checkProvider().Checks(ctx, run)
		if statusErr == nil && strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
			p.recordPRClosed(ctx, run, status)
			return fmt.Errorf("%w: PR %s está CLOSED; não há merge a reconciliar", ErrDeliveryPending, run.PRURL)
		}
		if statusErr == nil && strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
			if _, err := p.recordPRMerged(ctx, run, status); err != nil {
				return err
			}
			return p.finishDeliverySuccess(ctx, run, Options{}, "pr_merged")
		}
		if StackMergeLocked(run) {
			return fmt.Errorf("%w: %s", ErrDeliveryPending, stackMergeBlockedReason(run))
		}
		if err := p.awaitAndMergePR(ctx, run, trace, 0, true); err != nil {
			return err
		}
		return p.finishDeliverySuccess(ctx, run, Options{}, "pr_merged")
	case MergeModeDelegated:
		out, err := p.delegatedPRPass(ctx, run, trace, 0, true, passRequested)
		if err != nil {
			return err
		}
		if out.Merged {
			return p.finishDeliverySuccess(ctx, run, Options{}, "pr_merged")
		}
		if out.AutoMergeEnabled {
			// Ação concluída (auto-merge armado), mas a task continua pendente
			// até o host mergear; PRMerged permanece falso.
			return nil
		}
		return fmt.Errorf("%w: PR %s não está pronto para auto-merge", ErrDeliveryPending, run.PRURL)
	default:
		// manual/default: reconcile-only, nunca chama gh pr merge.
		status, err := p.checkProvider().Checks(ctx, run)
		if err != nil {
			return err
		}
		if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
			if _, err := p.recordPRMerged(ctx, run, status); err != nil {
				return err
			}
			return p.finishDeliverySuccess(ctx, run, Options{}, "pr_merged")
		}
		if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
			p.recordPRClosed(ctx, run, status)
			return fmt.Errorf("%w: PR %s está CLOSED; não há merge a reconciliar", ErrDeliveryPending, run.PRURL)
		}
		return fmt.Errorf("%w: PR %s aberto; faça merge no host e rode aiw merge novamente para reconciliar", ErrDeliveryPending, run.PRURL)
	}
}

func (p *Pipeline) readPRStatus(ctx context.Context, prURL string) (prStatus, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", prURL, "--json", "state,mergeable,mergeStateStatus,baseRefName,headRefName,reviewDecision,headRefOid,baseRefOid,statusCheckRollup")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		base := fmt.Errorf("consultando PR %s: %w: %s", prURL, err, msg)
		return prStatus{}, netcheck.ClassifyOutput("pr.view", msg, exitCode(err), base)
	}
	var status prStatus
	if err := json.Unmarshal(stdout.Bytes(), &status); err != nil {
		return prStatus{}, fmt.Errorf("parseando status do PR: %w", err)
	}
	return status, nil
}

// prChecksPendingForApproval informa se ainda há checks obrigatórios ou
// mergeabilidade pendentes, independentemente da aprovação. É usado para
// classificar waiting_ci antes da espera por aprovação.
func (p *Pipeline) prChecksPendingForApproval(status prStatus) bool {
	if status.Mergeable == "CONFLICTING" {
		return false
	}
	if !p.Cfg.Delivery.RequireCIEnabled() {
		return status.Mergeable != "MERGEABLE"
	}
	required := p.Cfg.Delivery.RequiredChecks
	if len(required) == 0 {
		for _, check := range status.StatusChecks {
			required = append(required, checkName(check))
		}
	}
	if len(required) == 0 {
		return true
	}
	for _, name := range required {
		found := false
		for _, check := range status.StatusChecks {
			if checkName(check) != name {
				continue
			}
			found = true
			if checkFailed(check) {
				return false
			}
			if !checkPassed(check) {
				return true
			}
		}
		if !found {
			return true
		}
	}
	return status.Mergeable == "" || status.Mergeable == "UNKNOWN"
}

func (p *Pipeline) evaluatePRStatus(status prStatus) (ready bool, pending bool, reason string) {
	if status.State == "MERGED" {
		return true, false, ""
	}
	if status.State != "" && status.State != "OPEN" {
		return false, false, "PR está " + status.State
	}
	if status.Mergeable == "CONFLICTING" {
		return false, false, "PR com conflito de merge"
	}
	decision := strings.ToUpper(strings.TrimSpace(status.ReviewDecision))
	switch p.externalReviewMode() {
	case "require":
		if decision != "APPROVED" {
			return false, true, ""
		}
	case "consume":
		if decision == "CHANGES_REQUESTED" || decision == "REVIEW_REQUIRED" {
			return false, true, ""
		}
	}
	if !p.Cfg.Delivery.RequireCIEnabled() {
		if status.Mergeable == "MERGEABLE" {
			return true, false, ""
		}
		return false, true, ""
	}
	required := p.Cfg.Delivery.RequiredChecks
	if len(required) == 0 {
		for _, check := range status.StatusChecks {
			required = append(required, checkName(check))
		}
	}
	if len(required) == 0 {
		return false, true, ""
	}
	checkPending := false
	for _, name := range required {
		found := false
		for _, check := range status.StatusChecks {
			if checkName(check) != name {
				continue
			}
			found = true
			if checkFailed(check) {
				return false, false, "check " + name + " falhou"
			}
			if !checkPassed(check) {
				checkPending = true
			}
		}
		if !found {
			checkPending = true
		}
	}
	if checkPending {
		return false, true, ""
	}
	if status.Mergeable == "" || status.Mergeable == "UNKNOWN" {
		return false, true, ""
	}
	if status.Mergeable != "MERGEABLE" {
		return false, false, "PR não está mergeável: " + status.Mergeable
	}
	return true, false, ""
}

func checkName(check prCheck) string {
	if check.Name != "" {
		return check.Name
	}
	return check.Context
}

func checkPassed(check prCheck) bool {
	if check.TypeName == "StatusContext" {
		return check.State == "SUCCESS"
	}
	return check.Status == "COMPLETED" && check.Conclusion == "SUCCESS"
}

func checkFailed(check prCheck) bool {
	if strings.EqualFold(strings.TrimSpace(check.TypeName), "StatusContext") {
		switch strings.ToUpper(strings.TrimSpace(check.State)) {
		case "FAILURE", "ERROR":
			return true
		}
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(check.Status), "COMPLETED") {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(check.Conclusion)) {
	case "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
		return true
	}
	return false
}

func checkCancelled(check prCheck) bool {
	if strings.EqualFold(strings.TrimSpace(check.TypeName), "StatusContext") {
		return strings.EqualFold(strings.TrimSpace(check.State), "CANCELLED")
	}
	return strings.EqualFold(strings.TrimSpace(check.Conclusion), "CANCELLED")
}

func checkInProgress(check prCheck) bool {
	if strings.EqualFold(strings.TrimSpace(check.TypeName), "StatusContext") {
		switch strings.ToUpper(strings.TrimSpace(check.State)) {
		case "", "PENDING", "EXPECTED":
			return true
		}
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(check.Status), "COMPLETED")
}

func (p *Pipeline) checkPushPins(ctx context.Context, run *RunState, wt *worktree.Worktree, baseRef string) error {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		baseRef = baseBranch(ctx, run)
	}
	dir := ""
	if wt != nil {
		dir = wt.Path
	}
	if dir == "" && run != nil {
		dir = run.Worktree
	}
	return worktree.CheckPushGitlinks(ctx, dir, remoteEfetivo(run), baseRef)
}

// createPR cria o PR novo. O título/corpo/labels vêm do metadado resolvido
// antes do commit; sem metadado válido a entrega bloqueia antes do push.
func (p *Pipeline) createPR(ctx context.Context, run *RunState, wt *worktree.Worktree, opts Options, meta *deliveryMetadata) error {
	remote := remoteEfetivo(run)
	if remote == "" {
		return errors.New("criar PR exige codebase.remote configurado")
	}
	if p.prExists(run) {
		p.ensurePRURL(run)
		if strings.TrimSpace(run.PRURL) == "" {
			return errors.New("PR registrado sem URL; reconcilie/adote o PR")
		}
		return nil
	}
	if meta == nil || !meta.Valid {
		return fmt.Errorf("%w: metadado de título ausente para criar o PR", ErrDeliveryPending)
	}
	title, err := validateDeliveryTitle(meta.Title)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDeliveryPending, err)
	}
	body := meta.Body
	if strings.TrimSpace(body) == "" {
		body = p.prBody(run, p.readWork(run, "spec.md"))
	}
	wt.Remote = remote
	if err := p.checkPushPins(ctx, run, wt, ""); err != nil {
		return fmt.Errorf("push da branch %s: %w", run.Branch, err)
	}
	if err := wt.Push(ctx); err != nil {
		return fmt.Errorf("push da branch %s: %w", run.Branch, err)
	}
	base := baseBranch(ctx, run)

	create := p.createPRFn
	if create == nil {
		create = createPRWithGH
	}
	url, err := create(ctx, run.Worktree, title, body, base, run.Branch)
	if err != nil {
		return err
	}
	url = strings.TrimSpace(url)
	if url == "" {
		return errors.New("gh pr create não retornou URL do PR")
	}
	run.PRURL = url
	run.Delivery = &DeliveryState{
		Provider:   "github",
		Kind:       "pull_request",
		ExternalID: prNumberFromURL(run.PRURL),
		URL:        run.PRURL,
		Branch:     run.Branch,
		Status:     "open",
	}
	if p.Cfg.Delivery.PRMetaValue() != "agent" {
		p.writeWork(run, "pr.md", run.PRURL+"\n")
	}
	p.mirror(run)
	p.save(run, p.runDir(run))
	p.applyPRLabels(ctx, run, wt.Path, meta.Labels)
	p.requestPRReviewers(ctx, run, wt)
	if opts.OnDelivery != nil {
		if err := opts.OnDelivery(run); err != nil {
			return fmt.Errorf("registrando delivery: %w", err)
		}
	}
	return nil
}

// createPRWithGH é a implementação default da criação de PR via gh. Mantém a
// classificação de erros de rede usada pelo restante do pipeline.
func createPRWithGH(ctx context.Context, dir, title, body, base, head string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "--title", title, "--body", body, "--base", base, "--head", head)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		baseErr := fmt.Errorf("gh pr create: %w: %s", err, msg)
		return "", netcheck.ClassifyOutput("pr.create", msg, exitCode(err), baseErr)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func prNumberFromURL(url string) string {
	url = strings.TrimRight(strings.TrimSpace(url), "/")
	parts := strings.Split(url, "/")
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

func (p *Pipeline) prBody(run *RunState, spec string) string {
	body := fmt.Sprintf("## Tarefa\n\n%s (%s)\n\n## Run\n\n- id: %s\n- branch: %s\n- custo: US$ %.2f\n\n## Spec\n\n%s\n",
		run.Task.Title, run.Task.ExternalID, run.ID, run.Branch, run.Usage.CostUSD, truncateForPrompt(spec, 8000))
	if link := p.prLinkLine(run); link != "" {
		body += "\n" + link + "\n"
	}
	return body
}

func (p *Pipeline) prLinkLine(run *RunState) string {
	sourceName := run.Source
	if sourceName == "" {
		sourceName = run.Task.Source
	}
	sc, err := p.Cfg.SourceConfig(sourceName)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(run.Task.ExternalID)
	switch sc.Driver {
	case "github":
		id = strings.TrimPrefix(id, "#")
		if _, err := strconv.Atoi(id); err != nil {
			return ""
		}
		return "Closes #" + id
	case "linear":
		if !isLinearIdentifier(id) {
			return ""
		}
		return "Fixes " + id
	default:
		return ""
	}
}

// isLinearIdentifier aceita <prefixo>-<sufixo> no formato canônico do Linear
// (ex.: ENG-123), com prefixo ASCII alfanumérico não vazio e sufixo apenas
// dígitos. É deliberadamente mais estrita que linear.fetchByIdentifier.
func isLinearIdentifier(id string) bool {
	prefix, suffix, ok := strings.Cut(id, "-")
	if !ok || prefix == "" || suffix == "" {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if !isASCIIAlnum(prefix[i]) {
			return false
		}
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (p *Pipeline) gate(ctx context.Context, run *RunState, name string, trace telemetry.Trace, autoApprove bool) error {
	mode := p.Cfg.Workspace.GateModeFor(name)
	forced := run.Gates[name] == "escalated"
	if !forced {
		switch mode {
		case config.GateAuto, config.GateOff, config.GatePolicy:
			run.Gates[name] = "approved"
			p.save(run, p.runDir(run))
			appendEvent(p.runDir(run), "gate.approved", map[string]any{"gate": name, "mode": string(mode)})
			trace.Event("gate.approved", map[string]any{"gate": name, "mode": string(mode)})
			return nil
		}
	}
	if run.Gates[name] == "approved" {
		return nil
	}
	if autoApprove {
		run.Gates[name] = "approved"
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "gate.approved", map[string]any{"gate": name, "mode": "auto"})
		trace.Event("gate.approved", map[string]any{"gate": name, "mode": "auto"})
		return nil
	}
	if !isInteractive() {
		return fmt.Errorf("%w: gate %s. Aprove com 'aiw approve %s %s' ou use --auto", ErrPaused, name, run.ID, name)
	}
	fmt.Printf("\nGate %s: artefatos em %s\nAprovar? [y/N] ", name, filepath.Join(run.Worktree, ".aiw-run"))
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer == "y" || answer == "yes" || answer == "s" || answer == "sim" {
		run.Gates[name] = "approved"
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "gate.approved", map[string]any{"gate": name, "mode": "interactive"})
		trace.Event("gate.approved", map[string]any{"gate": name, "mode": "interactive"})
		return nil
	}
	appendEvent(p.runDir(run), "gate.rejected", map[string]any{"gate": name})
	trace.Event("gate.rejected", map[string]any{"gate": name})
	return fmt.Errorf("%w: gate %s rejeitado; edite o artefato e rode 'aiw resume %s'", ErrPaused, name, run.ID)
}

func (p *Pipeline) callEngine(ctx context.Context, run *RunState, trace telemetry.Trace, stage, engineName, model, prompt string, budget float64) (engine.Result, error) {
	return p.callEngineNamed(ctx, run, trace, stage, stage, engineName, model, prompt, budget)
}

type stageExecution struct {
	Agent       string
	Profile     string
	MCP         []string
	Restricted  bool
	Unavailable []string
}

// resolveStageExecution resolve agente, perfil e allowlist efetiva de MCP para
// o estágio/engine informado. Nomes ausentes ou desabilitados no engine
// efetivo viram Unavailable sem falhar a run (ex.: override --engine).
func (p *Pipeline) resolveStageExecution(stage, engineName string) (stageExecution, error) {
	return p.resolveCallExecution(stage, "", engineName)
}

// resolveCallExecution resolve agente, perfil e allowlist efetiva de MCP para a
// chamada. Estágios são restritos por padrão (mcp ausente = nenhum MCP). Quando
// billingStage == "deliver" e displayName é um dos 5 substeps válidos, aplica os
// overrides de substep com precedência substep > stages.deliver > default,
// sem mudar engine nem profile (profile permanece default).
func (p *Pipeline) resolveCallExecution(billingStage, displayName, engineName string) (stageExecution, error) {
	useSubstep := billingStage == "deliver" && config.IsDeliverSubstep(displayName)
	exec := stageExecution{
		Profile:    config.StageProfile(billingStage),
		Restricted: false,
	}
	if useSubstep {
		exec.Agent = p.Cfg.DeliverAgentForEngine(displayName, engineName)
	} else {
		exec.Agent = p.Cfg.StageAgentForEngine(billingStage, engineName)
	}
	var allow []string
	var restricted bool
	if useSubstep {
		allow, restricted = p.Cfg.DeliverMCPAllowlist(displayName)
	} else {
		allow, restricted = p.Cfg.StageMCPAllowlist(billingStage)
	}
	exec.Restricted = restricted
	ec, err := p.Cfg.EngineConfig(engineName)
	if err != nil {
		return exec, err
	}
	activeNames, err := engine.ActiveMCPNames(engineName, ec)
	if err != nil {
		return exec, err
	}
	if !restricted {
		exec.MCP = append([]string{}, activeNames...)
		return exec, nil
	}
	active := make(map[string]bool, len(activeNames))
	for _, name := range activeNames {
		active[name] = true
	}
	effective := make([]string, 0, len(allow))
	unavailable := make([]string, 0)
	for _, name := range allow {
		if active[name] {
			effective = append(effective, name)
		} else {
			unavailable = append(unavailable, name)
		}
	}
	exec.MCP = effective
	if len(unavailable) > 0 {
		exec.Unavailable = unavailable
	}
	return exec, nil
}

func (p *Pipeline) callEngineNamed(ctx context.Context, run *RunState, trace telemetry.Trace, billingStage, displayName, engineName, model, prompt string, budget float64) (engine.Result, error) {
	env, envEnabled, envErr := p.effectiveEnv(ctx)
	if envErr != nil {
		return engine.Result{}, envErr
	}
	if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
		return engine.Result{}, err
	}
	if budget > 0 && run.Usage.CostUSD >= budget {
		return engine.Result{}, fmt.Errorf("orçamento de US$ %.2f excedido (gasto atual US$ %.2f)", budget, run.Usage.CostUSD)
	}
	limit := 0
	if ec, err := p.Cfg.EngineConfig(engineName); err == nil {
		limit = ec.MaxConcurrency
	}
	release, err := p.acquireEngineSlot(ctx, p.runDir(run), "engine:"+engineName, limit)
	if err != nil {
		return engine.Result{}, err
	}
	defer release()

	exec, err := p.resolveCallExecution(billingStage, displayName, engineName)
	if err != nil {
		return engine.Result{}, err
	}
	// Override de model do substep de entrega (se definido) vence o model base
	// resolvido por engineFor/estágio semântico, inclusive com --engine.
	if billingStage == "deliver" {
		if override, ok := p.Cfg.DeliverModelOverride(displayName); ok {
			model = override
		}
	}
	eng, err := p.Engines.Get(engineName)
	if err != nil {
		return engine.Result{}, err
	}
	span := trace.Span("stage."+displayName, prompt)
	start := time.Now()
	var allowlist []string
	if exec.Restricted {
		allowlist = append([]string{}, exec.MCP...)
	}
	req := engine.Request{
		Stage:         displayName,
		Prompt:        prompt,
		Workdir:       run.Worktree,
		Model:         model,
		Timeout:       p.Cfg.Defaults.Timeout.Std(),
		Agent:         exec.Agent,
		Profile:       exec.Profile,
		MCPAllowlist:  allowlist,
		MCPRestricted: exec.Restricted,
	}
	if envEnabled {
		req.Env = env
	}
	res, err := eng.Run(ctx, req)
	end := time.Now()
	effectiveModel := res.Model
	effectiveVariant := res.ModelVariant
	if effectiveModel == "" {
		effectiveModel = model
	}
	if effectiveVariant == "" {
		_, effectiveVariant = engine.SplitModelVariant(effectiveModel)
	}
	level := "DEFAULT"
	if err != nil {
		level = "ERROR"
	}
	generationMetadata := map[string]any{
		"engine":                 engineName,
		"command":                res.Command,
		"duration_ms":            res.Duration.Milliseconds(),
		"profile":                exec.Profile,
		"prompt_bytes":           len(prompt),
		"prompt_tokens_estimate": estimatePromptTokens(len(prompt)),
	}
	if exec.Agent != "" {
		generationMetadata["agent"] = exec.Agent
	}
	if exec.Restricted || len(exec.MCP) > 0 {
		generationMetadata["mcp"] = append([]string{}, exec.MCP...)
	}
	if exec.Restricted {
		generationMetadata["mcp_restricted"] = true
	}
	if len(exec.Unavailable) > 0 {
		generationMetadata["mcp_unavailable"] = append([]string{}, exec.Unavailable...)
	}
	span.Generation(telemetry.Generation{
		Name:   displayName,
		Model:  effectiveModel,
		Input:  prompt,
		Output: res.Output,
		Usage: telemetry.Usage{
			InputTokens:              res.Usage.InputTokens,
			OutputTokens:             res.Usage.OutputTokens,
			CostUSD:                  res.Usage.CostUSD,
			CacheCreationInputTokens: res.Usage.CacheCreationInputTokens,
			CacheReadInputTokens:     res.Usage.CacheReadInputTokens,
			ReasoningTokens:          res.Usage.ReasoningTokens,
		},
		Metadata: generationMetadata,
		Level:    level,
		Start:    start,
		End:      end,
	})
	span.End(res.Output, err)
	run.Usage = run.Usage.Add(res.Usage)
	if st := run.stage(billingStage); st != nil {
		st.Engine = engineName
		st.Model = effectiveModel
		st.Agent = exec.Agent
		st.Profile = exec.Profile
		if len(exec.MCP) > 0 {
			st.MCP = append([]string{}, exec.MCP...)
		} else {
			st.MCP = nil
		}
		st.MCPRestricted = exec.Restricted
		if len(exec.Unavailable) > 0 {
			st.MCPUnavailable = append([]string{}, exec.Unavailable...)
		} else {
			st.MCPUnavailable = nil
		}
		st.CostUSD += res.Usage.CostUSD
	}
	p.save(run, p.runDir(run))
	meta := map[string]any{
		"stage":                       billingStage,
		"step":                        displayName,
		"engine":                      engineName,
		"model":                       effectiveModel,
		"cost_usd":                    res.Usage.CostUSD,
		"input_tokens":                res.Usage.InputTokens,
		"output_tokens":               res.Usage.OutputTokens,
		"cache_creation_input_tokens": res.Usage.CacheCreationInputTokens,
		"cache_read_input_tokens":     res.Usage.CacheReadInputTokens,
		"reasoning_tokens":            res.Usage.ReasoningTokens,
		"prompt_bytes":                len(prompt),
		"prompt_tokens_estimate":      estimatePromptTokens(len(prompt)),
		"duration_ms":                 res.Duration.Milliseconds(),
		"profile":                     exec.Profile,
	}
	if exec.Agent != "" {
		meta["agent"] = exec.Agent
	}
	if exec.Restricted || len(exec.MCP) > 0 {
		meta["mcp"] = append([]string{}, exec.MCP...)
		if meta["mcp"] == nil || len(exec.MCP) == 0 {
			meta["mcp"] = []string{}
		}
	}
	if exec.Restricted {
		meta["mcp_restricted"] = true
	}
	if len(exec.Unavailable) > 0 {
		meta["mcp_unavailable"] = append([]string{}, exec.Unavailable...)
	}
	if effectiveVariant != "" {
		meta["model_variant"] = effectiveVariant
	}
	if res.SessionID != "" {
		meta["session_id"] = res.SessionID
	}
	appendEvent(p.runDir(run), "engine.call", meta)
	if err != nil {
		p.recordEngineError(run, billingStage, displayName, engineName, effectiveModel, effectiveVariant, prompt, res, err)
	}
	return res, err
}

func (p *Pipeline) engineFor(run *RunState, stage string) (string, string) {
	name := p.Cfg.StageEngine(stage)
	if run.EngineOverride != "" {
		name = run.EngineOverride
	}
	model := p.Cfg.StageModel(stage)
	if run.EngineOverride != "" {
		if ec, err := p.Cfg.EngineConfig(name); err == nil {
			model = ec.Model
		}
	}
	return name, model
}

func (p *Pipeline) promptData(run *RunState) prompts.Data {
	data := prompts.Data{
		Task:           run.Task,
		Repo:           run.Repo,
		Worktree:       run.Worktree,
		RunDir:         p.runDir(run),
		RunID:          run.ID,
		Branch:         run.Branch,
		IntakePath:     p.workArtifact(run, "intake.md"),
		QuestionsPath:  p.workArtifact(run, "questions.md"),
		SpecPath:       p.workArtifact(run, "spec.md"),
		SpecReviewPath: p.workArtifact(run, "spec-review.md"),
		PlanPath:       p.workArtifact(run, "plan.md"),
		PlanReviewPath: p.workArtifact(run, "plan-review.md"),
		ImplementPath:  p.workArtifact(run, "implement.md"),
		PRJSONPath:     p.workArtifact(run, "pr.json"),
		ReviewPath:     p.workArtifact(run, "review.md"),
		DiffPath:       p.workArtifact(run, "diff.patch"),
		TestLogPath:    p.workArtifact(run, "test.log"),
		PRPath:         p.workArtifact(run, "pr.md"),
		ResearchPath:   p.workArtifact(run, "research.md"),
		TestCommands:   p.Cfg.TestCommands(),
		Attachments:    append([]string(nil), run.Task.Attachments...),
		HumanFeedback:  p.humanFeedback(run, run.Stage),
		MaxAddedLines:  p.Cfg.Delivery.MaxAddedLinesValue(),
		ScopeShortcut:  ScopeShortcutActive(run),
	}
	if run.Scope != nil {
		data.ScopeClass = run.Scope.Class
		data.ScopeReason = run.Scope.Reason
	}
	if len(run.ScopeAmendments) > 0 {
		amendments := make([]prompts.ScopeAmendment, 0, len(run.ScopeAmendments))
		for _, amendment := range run.ScopeAmendments {
			amendments = append(amendments, prompts.ScopeAmendment{
				Paths:    append([]string(nil), amendment.Paths...),
				Feedback: amendment.Feedback,
				Round:    amendment.Round,
			})
		}
		data.ScopeAmendments = amendments
	}
	if run.ExternalSync != nil && run.ExternalSync.Decision == externalSyncDecisionAbsorb {
		data.ExternalCommitsSummary = formatExternalCommitsSummary(run.ExternalSync)
		artifact := strings.TrimSpace(run.ExternalSync.Artifact)
		if artifact == "" {
			if _, err := os.Stat(p.workArtifact(run, "external-sync.md")); err == nil {
				artifact = p.workArtifact(run, "external-sync.md")
			}
		}
		if artifact != "" {
			data.ExternalSyncPath = artifact
		}
	}
	return data
}

// formatExternalCommitsSummary produz o resumo determinístico dos commits
// externos absorvidos para os prompts das etapas seguintes.
func formatExternalCommitsSummary(st *ExternalSyncState) string {
	if st == nil || st.Decision != externalSyncDecisionAbsorb {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Commits externos absorvidos (%d):\n", len(st.Commits))
	for _, c := range st.Commits {
		b.WriteString("- ")
		b.WriteString(c.SHA)
		if c.Author != "" {
			b.WriteString(" ")
			b.WriteString(c.Author)
		}
		if c.Email != "" {
			b.WriteString(" <" + c.Email + ">")
		}
		if c.Login != "" {
			b.WriteString(" (@" + c.Login + ")")
		}
		if c.Base {
			b.WriteString(" [base]")
		}
		if c.Subject != "" {
			b.WriteString(": " + c.Subject)
		}
		b.WriteString("\n")
	}
	if strings.TrimSpace(st.Summary) != "" {
		b.WriteString("Resumo: " + st.Summary + "\n")
	}
	artifact := ".aiw-run/external-sync.md"
	if strings.TrimSpace(st.Artifact) != "" {
		artifact = ".aiw-run/external-sync.md"
	}
	b.WriteString("Artefato: " + artifact + "\n")
	return b.String()
}

func (p *Pipeline) humanFeedback(run *RunState, stage string) string {
	name := ""
	switch stage {
	case "intake":
		name = "intake.md"
	case "requirements":
		name = "spec.md"
	case "architect":
		name = "plan.md"
	case "deliver":
		name = "delivery.md"
	default:
		return ""
	}
	data, err := os.ReadFile(filepath.Join(p.runDir(run), "feedback", name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// renderPrompt seleciona o prompt do conjunto do pipeline, audita a seleção em
// prompt.selected (com a composição do prompt renderizado) e renderiza com a
// semântica histórica (missingkey=zero).
func (p *Pipeline) renderPrompt(run *RunState, name string, data prompts.Data) (string, error) {
	sel, ok := p.Prompts().Selected(name)
	if !ok {
		return "", fmt.Errorf("prompt %s não encontrado", name)
	}
	tmpl, err := template.New(name).Option("missingkey=zero").Parse(sel.Body)
	if err != nil {
		return "", fmt.Errorf("prompt %s inválido: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	rendered := buf.String()
	if run != nil {
		meta := map[string]any{
			"prompt": name,
			"source": string(sel.Source),
			"path":   sel.Path,
			"sha256": sel.SHA256,
		}
		addPromptComposition(meta, data, rendered)
		appendEvent(p.runDir(run), "prompt.selected", meta)
	}
	return rendered, nil
}

// estimatePromptTokens estima tokens do prompt a partir do tamanho em bytes.
// É uma heurística grosseira (~4 bytes por token) para comparação relativa
// entre chamadas; o uso real vem do engine.
func estimatePromptTokens(promptBytes int) int {
	if promptBytes <= 0 {
		return 0
	}
	return (promptBytes + 3) / 4
}

// addPromptComposition registra o tamanho do prompt renderizado e os blocos
// inline que mais pesam no contexto (diff, logs, feedback, spec/plano
// embutidos). Campos zerados são omitidos para manter o evento compacto.
func addPromptComposition(meta map[string]any, data prompts.Data, rendered string) {
	meta["prompt_bytes"] = len(rendered)
	meta["prompt_tokens_estimate"] = estimatePromptTokens(len(rendered))
	inline := map[string]int{
		"inline_diff_bytes":     len(data.Diff) + len(data.ProportionalDiff) + len(data.ExternalDiff),
		"inline_test_log_bytes": len(data.TestLog),
		"inline_ci_log_bytes":   len(data.CIFailure),
		"inline_feedback_bytes": len(data.ExternalFeedback) + len(data.Feedback) + len(data.Guidance) + len(data.HumanFeedback) + len(data.HumanDecisions) + len(data.ReviewDecisionFeedback),
		"inline_spec_bytes":     len(data.ReviewDecisionSpec),
		"inline_plan_bytes":     len(data.ReviewDecisionPlan),
	}
	for key, value := range inline {
		if value > 0 {
			meta[key] = value
		}
	}
}

func (p *Pipeline) snapshotDiff(run *RunState) (string, error) {
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	diff, err := wt.Diff(context.Background())
	if err != nil {
		return "", err
	}
	p.writeWork(run, "diff.patch", diff)
	p.mirror(run)
	return diff, nil
}

func (p *Pipeline) runDir(run *RunState) string {
	return filepath.Join(p.Cfg.RunsDir(), run.ID)
}

func (p *Pipeline) workArtifact(run *RunState, name string) string {
	return filepath.Join(run.Worktree, ".aiw-run", name)
}

func (p *Pipeline) writeWork(run *RunState, name, content string) string {
	path := p.workArtifact(run, name)
	if err := writeFile(path, content); err != nil {
		p.Log.Warn("falha ao gravar artefato", "path", path, "error", err)
	}
	return path
}

func (p *Pipeline) readWork(run *RunState, name string) string {
	data, err := os.ReadFile(p.workArtifact(run, name))
	if err != nil {
		return ""
	}
	return string(data)
}

func (p *Pipeline) mirror(run *RunState) {
	if run.Artifacts == nil {
		run.Artifacts = map[string]string{}
	}
	src := filepath.Join(run.Worktree, ".aiw-run")
	dest := p.runDir(run)
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == ParkedArtifactsDirName || rel == ParkedArtifactsMarkerName ||
			strings.HasPrefix(rel, ParkedArtifactsDirName+string(os.PathSeparator)) ||
			strings.HasPrefix(rel, ParkedArtifactsMarkerName+string(os.PathSeparator)) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dest, rel), string(data)); err != nil {
			return err
		}
		run.Artifacts[rel] = filepath.Join(dest, rel)
		return nil
	})
	if err != nil && p.Log != nil {
		p.Log.Warn("falha ao espelhar artefatos", "error", err)
	}
}

func (p *Pipeline) writeBack(ctx context.Context, run *RunState, runErr error, opts Options) error {
	if opts.DisableWriteBack {
		return nil
	}
	dir := p.runDir(run)
	src, err := p.Sources.Open(run.Source)
	if err != nil {
		if runErr == nil {
			if netErr := netcheck.WrapNetwork("writeback.open", err); netErr != nil {
				if handled := p.handleNetworkFailure(run, netErr, dir); handled != nil {
					return handled
				}
			}
		}
		p.Log.Warn("write-back ignorado: fonte indisponível", "source", run.Source, "error", err)
		return nil
	}
	writer, ok := src.(source.StatusWriter)
	if !ok {
		return nil
	}
	if runErr == nil {
		err = writer.MarkDone(ctx, run.Ref, source.RunResult{
			RunID:   run.ID,
			PRURL:   run.PRURL,
			Summary: "run concluída",
			Branch:  run.Branch,
			CostUSD: run.Usage.CostUSD,
		})
		if err != nil {
			p.Log.Warn("falha no write-back", "error", err)
			appendEvent(dir, "writeback.failed", map[string]any{"error": err.Error(), "success": true})
			if netErr := netcheck.WrapNetwork("writeback.mark_done", err); netErr != nil {
				if handled := p.handleNetworkFailure(run, netErr, dir); handled != nil {
					return handled
				}
			}
			return nil
		}
	} else {
		err = writer.MarkFailed(ctx, run.Ref, runErr)
		if err != nil {
			p.Log.Warn("falha no write-back", "error", err)
			appendEvent(dir, "writeback.failed", map[string]any{"error": err.Error(), "success": false})
			return nil
		}
	}
	appendEvent(dir, "writeback.done", map[string]any{"success": runErr == nil})
	return nil
}

func (p *Pipeline) cancelRequested(runDir string) bool {
	_, err := os.Stat(filepath.Join(runDir, CancelMarker))
	return err == nil
}

func (p *Pipeline) validateCompletion(run *RunState) error {
	if run.DeliveryMode != DeliveryModePR {
		return nil
	}
	if strings.TrimSpace(run.PRURL) == "" {
		return fmt.Errorf("%w: a run exigia PR, mas nenhum PR foi registrado", ErrDeliveryPending)
	}
	if (p.autoMerge() || p.delegatedMerge()) && !run.PRMerged {
		return fmt.Errorf("%w: o PR %s não foi mergeado", ErrDeliveryPending, run.PRURL)
	}
	return nil
}

func (p *Pipeline) setDeliveryStatus(run *RunState, status string) {
	if run == nil || strings.TrimSpace(status) == "" {
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{Status: status})
}

func (p *Pipeline) save(run *RunState, dir string) {
	if err := p.persistRun(run, dir); err != nil && p.Log != nil {
		p.Log.Warn("falha ao salvar run.json", "error", err)
	}
}

func (p *Pipeline) result(run *RunState, summary string) *Result {
	return &Result{
		RunID:    run.ID,
		Status:   run.Status,
		Stage:    run.Stage,
		RunDir:   p.runDir(run),
		Worktree: run.Worktree,
		Branch:   run.Branch,
		PRURL:    run.PRURL,
		PRMerged: run.PRMerged,
		Summary:  summary,
		Usage:    run.Usage,
	}
}

func (p *Pipeline) newRunID(task *source.Task) string {
	slug := slugify(task.ExternalID)
	if slug == "" {
		slug = "task"
	}
	if len(slug) > 24 {
		slug = slug[:24]
	}
	id := fmt.Sprintf("%s-%s-%06x", time.Now().UTC().Format("20060102-150405"), slug, time.Now().UnixNano()&0xffffff)
	if _, err := os.Stat(filepath.Join(p.Cfg.RunsDir(), id)); err == nil {
		id = fmt.Sprintf("%s-%d", id, time.Now().UnixNano())
	}
	return id
}

func slugify(value string) string {
	var buf strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			buf.WriteRune(r)
			lastDash = false
		case !lastDash:
			buf.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(buf.String(), "-")
}

// ParseReviewBlocking extrai linhas BLOCKING de um conteúdo no mesmo formato
// usado pelo review (prefixo opcional "- "/"* ", BLOCKING: case-insensitive).
func ParseReviewBlocking(content string) []string {
	return parseBlocking(content)
}

func parseBlocking(review string) []string {
	var blocking []string
	for _, line := range strings.Split(review, "\n") {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "- ")
		trimmed = strings.TrimPrefix(trimmed, "* ")
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "BLOCKING:") {
			blocking = append(blocking, trimmed)
		}
	}
	return blocking
}

func boolScore(value bool) float64 {
	if value {
		return 1
	}
	return 0
}

func truncateForPrompt(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "\n...(truncado)\n"
}

func isInteractive() bool {
	if os.Getenv("AIW_NONINTERACTIVE") == "1" {
		return false
	}
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func writeJSON(path string, value any) error {
	data, err := jsonfile.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, string(data))
}
