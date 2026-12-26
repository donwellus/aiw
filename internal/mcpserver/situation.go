package mcpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/report"
	"github.com/donwellus/aiw/internal/selfupdate"
)

type situationSummary struct {
	GeneratedAt    time.Time               `json:"generated_at"`
	Root           string                  `json:"root"`
	Daemon         situationDaemon         `json:"daemon"`
	Capacity       situationCapacity       `json:"capacity"`
	Summary        report.Summary          `json:"summary"`
	Queued         []situationTask         `json:"queued"`
	Running        []situationTask         `json:"running"`
	PROpen         []situationTask         `json:"pr_open"`
	Paused         []situationTask         `json:"paused"`
	WaitingNetwork []situationTask         `json:"waiting_network"`
	NeedsApproval  []situationTask         `json:"needs_approval"`
	NeedsInput     []situationTask         `json:"needs_input"`
	Blocked        []situationTask         `json:"blocked"`
	Failed         []situationTask         `json:"failed"`
	Operations     []control.Operation     `json:"operations"`
	Control        control.ControlSnapshot `json:"control"`
	Claims         []report.Claim          `json:"claims"`
	Alerts         []report.Alert          `json:"alerts"`
	ConfigWarnings []string                `json:"config_warnings,omitempty"`
	Update         selfupdate.Status       `json:"update"`
}

type situationDaemon struct {
	Active              bool                       `json:"active"`
	PID                 int                        `json:"pid,omitempty"`
	WorkerSlots         int                        `json:"worker_slots"`
	ControlWorkers      int                        `json:"control_workers"`
	Interval            string                     `json:"interval,omitempty"`
	Source              string                     `json:"source,omitempty"`
	Root                string                     `json:"root,omitempty"`
	ConfigPath          string                     `json:"config_path,omitempty"`
	Version             string                     `json:"version,omitempty"`
	StartedAt           time.Time                  `json:"started_at,omitempty"`
	HeartbeatAgeSeconds float64                    `json:"heartbeat_age_seconds,omitempty"`
	Network             *control.NetworkHealthInfo `json:"network,omitempty"`
}

type situationCapacity struct {
	WorkerSlots             int    `json:"worker_slots"`
	ControlWorkers          int    `json:"control_workers"`
	ActiveRuns              int    `json:"active_runs"`
	QueuedTasks             int    `json:"queued_tasks"`
	ActiveControlOperations int    `json:"active_control_operations"`
	QueuedControlOperations int    `json:"queued_control_operations"`
	OverWorkerSlots         int    `json:"over_worker_slots"`
	Explanation             string `json:"explanation"`
}

type situationTask struct {
	ID                       string                                 `json:"id"`
	Title                    string                                 `json:"title,omitempty"`
	Source                   string                                 `json:"source,omitempty"`
	Status                   string                                 `json:"status"`
	Stage                    string                                 `json:"stage,omitempty"`
	Delivery                 string                                 `json:"delivery,omitempty"`
	DeliveryState            *pipeline.DeliveryStateView            `json:"delivery_state,omitempty"`
	ReviewProgress           *pipeline.ReviewProgressState          `json:"review_progress,omitempty"`
	ReviewPending            *pipeline.ReviewPendingState           `json:"review_pending,omitempty"`
	BaseSync                 *pipeline.BaseSyncState                `json:"base_sync,omitempty"`
	BaseUpdate               *pipeline.BaseUpdateState              `json:"base_update,omitempty"`
	BranchSync               *pipeline.BranchSyncState              `json:"branch_sync,omitempty"`
	BranchSyncAction         string                                 `json:"branch_sync_action,omitempty"`
	BaseCommit               string                                 `json:"base_commit,omitempty"`
	BaseBranch               string                                 `json:"base_branch,omitempty"`
	StackParent              *pipeline.StackParentState             `json:"stack_parent,omitempty"`
	Network                  *pipeline.NetworkState                 `json:"network,omitempty"`
	Scope                    *pipeline.ScopeState                   `json:"scope,omitempty"`
	RunID                    string                                 `json:"run_id,omitempty"`
	Gate                     string                                 `json:"gate,omitempty"`
	Reason                   string                                 `json:"reason,omitempty"`
	DependsOn                []string                               `json:"depends_on,omitempty"`
	BlockedBy                []string                               `json:"blocked_by,omitempty"`
	BlockedReason            string                                 `json:"blocked_reason,omitempty"`
	Author                   string                                 `json:"author,omitempty"`
	ApprovalReason           string                                 `json:"approval_reason,omitempty"`
	Blockers                 []string                               `json:"blockers,omitempty"`
	PRURL                    string                                 `json:"pr_url,omitempty"`
	CILogs                   map[string]pipeline.CILogState         `json:"ci_logs,omitempty"`
	ExternalReviewPending    []string                               `json:"external_review_pending,omitempty"`
	GuidanceSummary          *pipeline.GuidanceSummary              `json:"guidance_summary,omitempty"`
	CostUSD                  float64                                `json:"cost_usd"`
	LastEventAt              time.Time                              `json:"last_event_at,omitempty"`
	ElapsedSeconds           int64                                  `json:"elapsed_seconds,omitempty"`
	UpdatedAt                time.Time                              `json:"updated_at,omitempty"`
	DeliveryNextPollAt       time.Time                              `json:"delivery_next_poll_at,omitempty"`
	ControlQueuedPosition    int                                    `json:"control_queued_position,omitempty"`
	ControlQueuedAction      string                                 `json:"control_queued_action,omitempty"`
	ControlQueuedOperationID string                                 `json:"control_queued_operation_id,omitempty"`
	ControlQueuedPriority    int                                    `json:"control_queued_priority,omitempty"`
	ExternalSync             *pipeline.ExternalSyncState            `json:"external_sync,omitempty"`
	ExternalReviewDecisions  []pipeline.ExternalReviewDecision      `json:"external_review_decisions,omitempty"`
	ExternalReviewAmendments []pipeline.ExternalReviewAmendment     `json:"external_review_amendments,omitempty"`
	DecisionResume           *pipeline.ExternalReviewDecisionResume `json:"decision_resume,omitempty"`
}

func (s *Server) toolSituation() (any, *rpcError) {
	built, err := report.Build(s.cfg, s.store, report.Options{})
	if err != nil {
		return toolError(err.Error()), nil
	}
	daemonInfo, daemonActive := control.DaemonActive(s.cfg, 15*time.Second)
	if !daemonActive {
		daemonInfo, _ = control.ReadDaemonInfo(s.cfg)
	}
	workerSlots := s.cfg.Defaults.Workers
	if daemonActive && daemonInfo.Workers > 0 {
		workerSlots = daemonInfo.Workers
	}
	controlWorkers := s.controlWorkers(daemonInfo, daemonActive)
	daemon := situationDaemon{Active: daemonActive, WorkerSlots: workerSlots, ControlWorkers: controlWorkers}
	if daemonInfo.PID != 0 {
		daemon.PID = daemonInfo.PID
		daemon.Interval = daemonInfo.Interval
		daemon.Source = daemonInfo.Source
		daemon.Root = daemonInfo.Root
		daemon.ConfigPath = daemonInfo.ConfigPath
		daemon.Version = daemonInfo.Version
		daemon.StartedAt = daemonInfo.StartedAt
		daemon.Network = daemonInfo.Network
		if !daemonInfo.HeartbeatAt.IsZero() {
			daemon.HeartbeatAgeSeconds = time.Since(daemonInfo.HeartbeatAt).Seconds()
		}
	}

	operations, activeOps, queuedOps := s.situationOperations()
	snapshot := situationSummary{
		GeneratedAt:    time.Now().UTC(),
		Root:           s.cfg.Root,
		Daemon:         daemon,
		Summary:        built.Summary,
		Queued:         []situationTask{},
		Running:        []situationTask{},
		Paused:         []situationTask{},
		WaitingNetwork: []situationTask{},
		NeedsApproval:  []situationTask{},
		NeedsInput:     []situationTask{},
		Blocked:        []situationTask{},
		Failed:         []situationTask{},
		Operations:     operations,
		Control:        s.controlSnapshot(built.Paused),
		Claims:         built.Claims,
		Alerts:         built.Alerts,
		ConfigWarnings: mergeConfigWarnings(s.cfg.Warnings, daemonInfo.ConfigWarnings),
		Update:         s.probeUpdate(daemonInfo, daemonActive),
	}
	queuedControl := s.queuedControlByRun()
	for _, task := range built.Tasks {
		entry := s.situationTask(task)
		if info, ok := queuedControl[task.RunID]; ok {
			entry.ControlQueuedPosition = info.Position
			entry.ControlQueuedAction = info.Action
			entry.ControlQueuedOperationID = info.OperationID
			entry.ControlQueuedPriority = info.Priority
		}
		switch task.Status {
		case "queued":
			entry.Reason = firstNonEmpty(entry.Reason, "aguardando worker")
			snapshot.Queued = append(snapshot.Queued, entry)
		case "running":
			entry.Reason = firstNonEmpty(entry.Reason, "em execução")
			snapshot.Running = append(snapshot.Running, entry)
		case "pr_open":
			entry.Reason = firstNonEmpty(entry.Reason, "PR aberto; aguardando CI/merge")
			entry.PRURL = task.PRURL
			snapshot.PROpen = append(snapshot.PROpen, entry)
		case "paused":
			if len(entry.BlockedBy) > 0 || strings.TrimSpace(entry.BlockedReason) != "" {
				entry.Reason = entry.BlockedReason
			}
			snapshot.Paused = append(snapshot.Paused, entry)
		case "waiting_network":
			entry.Reason = firstNonEmpty(entry.Reason, "aguardando conectividade de rede")
			snapshot.WaitingNetwork = append(snapshot.WaitingNetwork, entry)
		case "needs_approval":
			entry.Reason = firstNonEmpty(entry.Reason, task.ApprovalReason, "aguardando aprovação humana")
			snapshot.NeedsApproval = append(snapshot.NeedsApproval, entry)
		case "needs_input":
			entry.Reason = firstNonEmpty(entry.Reason, "aguardando resposta humana")
			snapshot.NeedsInput = append(snapshot.NeedsInput, entry)
		case "blocked":
			entry.Reason = firstNonEmpty(task.BlockedReason, entry.Reason, "bloqueada por dependências")
			snapshot.Blocked = append(snapshot.Blocked, entry)
		case "failed":
			snapshot.Failed = append(snapshot.Failed, entry)
		}
	}
	activeRuns := len(snapshot.Running)
	over := activeRuns - workerSlots
	if over < 0 {
		over = 0
	}
	snapshot.Capacity = situationCapacity{
		WorkerSlots:             workerSlots,
		ControlWorkers:          controlWorkers,
		ActiveRuns:              activeRuns,
		QueuedTasks:             len(snapshot.Queued),
		ActiveControlOperations: activeOps,
		QueuedControlOperations: queuedOps,
		OverWorkerSlots:         over,
		Explanation:             "worker_slots é apenas o pool de workers; active_runs inclui runs iniciadas por operações de controle",
	}
	result, err := toolResult(snapshot)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) probeUpdate(info control.DaemonInfo, active bool) (status selfupdate.Status) {
	defer func() {
		if recover() != nil {
			status = selfupdate.Status{
				FetchState:               "skipped",
				AIWUpdateState:           "unknown",
				AIWUpdateReason:          "falha ao calcular diagnóstico de atualização",
				OriginMainState:          "unknown",
				OriginMainReason:         "falha ao calcular diagnóstico de atualização",
				ConfigState:              "unknown",
				ConfigReason:             "falha ao calcular diagnóstico de atualização",
				CoordinatorState:         "unknown",
				CoordinatorReason:        "falha ao calcular diagnóstico de atualização",
				BinaryDiskState:          "unknown",
				BinaryDiskReason:         "falha ao calcular diagnóstico de atualização",
				DaemonState:              "unknown",
				DaemonReason:             "falha ao calcular diagnóstico de atualização",
				DaemonOutdatedState:      "unknown",
				CoordinatorOutdatedState: "unknown",
				NeedsBuildState:          "unknown",
				NeedsRestartState:        "unknown",
			}
		}
	}()
	probe := s.updateProbe
	if probe == nil {
		probe = selfupdate.Probe
	}
	return probe(context.Background(), selfupdate.Input{
		Config:             s.cfg,
		Daemon:             info,
		DaemonActive:       active,
		CoordinatorVersion: s.version,
		CoordinatorCommit:  selfupdate.CurrentCommit(),
	})
}

func (s *Server) controlSnapshot(paused bool) control.ControlSnapshot {
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return control.BuildControlSnapshot(nil, paused)
	}
	return control.BuildControlSnapshot(store, paused)
}

func (s *Server) controlWorkers(info control.DaemonInfo, active bool) int {
	workers := s.cfg.Defaults.ControlWorkers
	if active && info.ControlWorkers > 0 {
		workers = info.ControlWorkers
	}
	if workers < 1 {
		workers = 1
	}
	return workers
}

// queuedControlByRun devolve a posição/ação/operation_id da primeira operação
// queued por run. Falhas de abertura/leitura degradam para mapa vazio; usa
// List(0) e não o limite de exibição de situationOperations.
func (s *Server) queuedControlByRun() map[string]control.QueuedControl {
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return map[string]control.QueuedControl{}
	}
	return control.QueuedByRun(store)
}

func (s *Server) situationOperations() ([]control.Operation, int, int) {
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return []control.Operation{}, 0, 0
	}
	all, err := store.List(20)
	if err != nil {
		return []control.Operation{}, 0, 0
	}
	active := 0
	queued := 0
	for _, operation := range all {
		switch operation.Status {
		case control.StatusRunning:
			active++
		case control.StatusQueued:
			queued++
		}
	}
	return all, active, queued
}

func (s *Server) situationTask(task report.Task) situationTask {
	result := situationTask{
		ID:                 task.ID,
		Title:              task.Title,
		Source:             task.Source,
		Status:             task.Status,
		Stage:              task.Stage,
		Delivery:           task.Delivery,
		DeliveryState:      task.DeliveryState,
		BaseSync:           task.BaseSync,
		ExternalSync:       cloneExternalSync(task.ExternalSync),
		BaseUpdate:         task.BaseUpdate,
		BranchSync:         task.BranchSync,
		BranchSyncAction:   task.BranchSyncAction,
		BaseCommit:         task.BaseCommit,
		BaseBranch:         task.BaseBranch,
		StackParent:        task.StackParent,
		Network:            task.Network,
		Scope:              task.Scope,
		RunID:              task.RunID,
		DependsOn:          append([]string(nil), task.DependsOn...),
		BlockedBy:          append([]string(nil), task.BlockedBy...),
		BlockedReason:      task.BlockedReason,
		Author:             task.Author,
		ApprovalReason:     task.ApprovalReason,
		CILogs:             task.CILogs,
		CostUSD:            task.CostUSD,
		Reason:             task.Error,
		UpdatedAt:          task.UpdatedAt,
		DeliveryNextPollAt: task.DeliveryNextPollAt,
	}
	if task.RunID != "" {
		if run, err := pipeline.LoadRun(s.cfg, task.RunID); err == nil {
			if view := pipeline.DeriveDeliveryStateView(run); view != nil {
				result.DeliveryState = view
			}
			result.Gate = escalatedGate(run)
			if run.ExternalReview != nil {
				if len(run.ExternalReview.PendingDecision) > 0 {
					result.ExternalReviewPending = append([]string(nil), run.ExternalReview.PendingDecision...)
				}
				if len(run.ExternalReview.Decisions) > 0 {
					result.ExternalReviewDecisions = append([]pipeline.ExternalReviewDecision(nil), run.ExternalReview.Decisions...)
				}
				if len(run.ExternalReview.Amendments) > 0 {
					result.ExternalReviewAmendments = append([]pipeline.ExternalReviewAmendment(nil), run.ExternalReview.Amendments...)
				}
				if run.ExternalReview.DecisionResume != nil {
					copyResume := *run.ExternalReview.DecisionResume
					result.DecisionResume = &copyResume
				}
			}
			result.GuidanceSummary = pipeline.BuildGuidanceSummary(run)
			if run.ReviewProgress != nil {
				progress := *run.ReviewProgress
				progress.Blockers = append([]string(nil), run.ReviewProgress.Blockers...)
				result.ReviewProgress = &progress
			}
			if run.ReviewPending != nil && len(run.ReviewPending.Blockers) > 0 {
				result.ReviewPending = run.ReviewPending
			}
			if result.BaseUpdate == nil {
				result.BaseUpdate = run.BaseUpdate
			}
			if result.Network == nil {
				result.Network = run.Network
			}
			if result.Scope == nil && run.Scope != nil {
				scope := *run.Scope
				result.Scope = &scope
			}
			if result.StackParent == nil {
				result.StackParent = run.StackParent
			}
			if run.ExternalSync != nil {
				result.ExternalSync = cloneExternalSync(run.ExternalSync)
			}
			if result.BranchSync == nil {
				result.BranchSync = run.BranchSync
			}
			if result.BranchSyncAction == "" && result.BranchSync != nil {
				result.BranchSyncAction = pipeline.BranchSyncAction(result.BranchSync)
			}
			if strings.TrimSpace(result.BaseBranch) == "" {
				result.BaseBranch = run.BaseBranch
			}
			if result.DeliveryState != nil && result.DeliveryState.WorktreeInUse {
				result.Reason = firstNonEmpty(result.DeliveryState.WorktreeReason, result.DeliveryState.Reason, result.Reason)
			}
			if result.Reason == "" && run.Status == "paused" {
				result.Reason = pausedReason(s.cfg, run)
			}
			if run.Status == "waiting_network" && run.Network != nil {
				result.Reason = firstNonEmpty(run.Error, run.Network.LastError, result.Reason)
			}
			if run.BaseSync != nil && run.BaseSync.LastError != "" {
				result.Reason = firstNonEmpty(result.Reason, run.BaseSync.LastError)
			}
			if run.Status == "paused" && run.BranchSync != nil && run.BranchSync.Status == "failed" {
				if result.Reason == "" || result.Reason == "pausada" || result.Reason == run.Error {
					result.Reason = branchSyncReason(run.BranchSync)
				}
			}
		}
		if events := s.readRunEvents(task.RunID); len(events) > 0 {
			result.LastEventAt, result.Blockers = eventInsights(events)
			if result.ElapsedSeconds == 0 && !result.LastEventAt.IsZero() {
				result.ElapsedSeconds = int64(time.Since(result.LastEventAt).Seconds())
			}
		}
	}
	if result.ExternalSync != nil && result.ExternalSync.Reason != "" {
		switch result.ExternalSync.Status {
		case "deferred", "paused", "failed":
			result.Reason = result.ExternalSync.Reason
		}
	}
	if task.Status == "paused" && result.Reason == "" {
		if result.DeliveryState != nil && result.DeliveryState.WorktreeInUse {
			result.Reason = firstNonEmpty(result.DeliveryState.WorktreeReason, result.DeliveryState.Reason, "aiw trabalhando no worktree")
		} else {
			result.Reason = "pausada"
		}
	}
	return result
}

func cloneExternalSync(state *pipeline.ExternalSyncState) *pipeline.ExternalSyncState {
	if state == nil {
		return nil
	}
	clone := *state
	if state.Files != nil {
		clone.Files = append([]string(nil), state.Files...)
	}
	if state.ConflictFiles != nil {
		clone.ConflictFiles = append([]string(nil), state.ConflictFiles...)
	}
	if state.Commits != nil {
		clone.Commits = make([]pipeline.ExternalSyncCommit, len(state.Commits))
		for i, commit := range state.Commits {
			cloned := commit
			if commit.Files != nil {
				cloned.Files = append([]string(nil), commit.Files...)
			}
			clone.Commits[i] = cloned
		}
	}
	return &clone
}

func escalatedGate(run *pipeline.RunState) string {
	for _, gate := range []string{"spec", "plan", "intake", "size"} {
		if strings.EqualFold(run.Gates[gate], "escalated") {
			return gate
		}
	}
	return ""
}

func branchSyncReason(st *pipeline.BranchSyncState) string {
	if st == nil {
		return ""
	}
	stage := firstNonEmpty(st.Stage, "-")
	errText := firstNonEmpty(st.LastError, "falha no sync de branch")
	action := pipeline.BranchSyncAction(st)
	if action != "" {
		return fmt.Sprintf("sync de branch falhou (%s): %s; ação: %s", stage, errText, action)
	}
	return fmt.Sprintf("sync de branch falhou (%s): %s", stage, errText)
}

func pausedReason(cfg *config.Config, run *pipeline.RunState) string {
	marker := filepath.Join(cfg.DataDir(), "runs", run.ID, pipeline.PauseMarker)
	if _, err := os.Stat(marker); err == nil {
		return "pausa manual solicitada"
	}
	if run.ReviewPending != nil && len(run.ReviewPending.Blockers) > 0 {
		if summary := pipeline.ReviewPendingSummary(run); strings.TrimSpace(summary) != "" {
			return summary
		}
	}
	if gate := escalatedGate(run); gate != "" {
		if gate == "size" {
			return fmt.Sprintf("gate size escalado; diff acima de delivery.max_added_lines; aprove com 'aiw approve %s size'", run.ID)
		}
		return fmt.Sprintf("gate %s escalado; validação automática falhou", gate)
	}
	return "pausada"
}

func eventInsights(events []map[string]any) (time.Time, []string) {
	var latest time.Time
	var blockers []string
	for _, event := range events {
		if raw, ok := event["time"].(string); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil && parsed.After(latest) {
				latest = parsed
			}
		}
		if event["name"] != "validation.rejected" {
			continue
		}
		values, ok := event["blockers"].([]any)
		if !ok {
			continue
		}
		blockers = blockers[:0]
		for _, value := range values {
			text := strings.TrimSpace(fmt.Sprint(value))
			if text != "" {
				blockers = append(blockers, text)
			}
			if len(blockers) >= 8 {
				break
			}
		}
	}
	return latest, blockers
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// mergeConfigWarnings une os avisos de config do processo MCP e do daemon em
// ordem estável (MCP primeiro), deduplicando por texto. Devolve nil quando não
// há avisos, para que o campo `config_warnings` seja omitido.
func mergeConfigWarnings(groups ...[]string) []string {
	var merged []string
	seen := map[string]bool{}
	for _, group := range groups {
		for _, warning := range group {
			if warning == "" || seen[warning] {
				continue
			}
			seen[warning] = true
			merged = append(merged, warning)
		}
	}
	return merged
}
