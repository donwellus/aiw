package pipeline

import (
	"log/slog"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

// Origens da rodada de revisão. A origem é atributo da rodada em
// delivery.review_origin, nunca um estado.
const (
	ReviewOriginInternal = "internal"
	ReviewOriginExternal = "external"
)

// Responsáveis derivados de delivery.status.
const (
	DeliveryOwnerReviewer = "reviewer"
	DeliveryOwnerAIW      = "aiw"
	DeliveryOwnerCI       = "ci"
	DeliveryOwnerHuman    = "human"
)

// Metadados padrão de motivo curto para estados ativos legados/sem motivo
// persistido.
const (
	defaultAwaitingReviewReason = "aguardando revisão do PR"
	defaultReadyToMergeReason   = "PR aprovado com CI verde; pronto para merge manual"
	defaultNeedsDecisionReason  = "aguardando decisão humana"
)

// Categorias estruturadas de bloqueio persistidas em needs_decision.
const (
	DecisionBlockerCI       = "ci"
	DecisionBlockerConflict = "conflict"
	DecisionBlockerSync     = "sync"
	DecisionBlockerExternal = "external"
)

// DeliveryStateView é a visão derivada e única consumida por MCP, CLI, report
// e control.
type DeliveryStateView struct {
	Status         string    `json:"status" yaml:"status"`
	Owner          string    `json:"owner" yaml:"owner"`
	Round          int       `json:"round,omitempty" yaml:"round,omitempty"`
	ReviewOrigin   string    `json:"review_origin,omitempty" yaml:"review_origin,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty" yaml:"started_at,omitempty"`
	Reason         string    `json:"reason,omitempty" yaml:"reason,omitempty"`
	WorktreeInUse  bool      `json:"worktree_in_use,omitempty" yaml:"worktree_in_use,omitempty"`
	WorktreeReason string    `json:"worktree_reason,omitempty" yaml:"worktree_reason,omitempty"`
}

// DeliveryTransition descreve a transição de estado do ciclo de revisão.
type DeliveryTransition struct {
	Status         string
	Round          int
	ReviewOrigin   string
	Reason         string
	WorktreeInUse  bool
	WorktreeReason string
	// DecisionBlocker categoriza o bloqueio quando Status é needs_decision.
	DecisionBlocker string
	// StartedAt permite restaurar exatamente o início de um estado anterior
	// (ex.: sync_branch already_current). Zero usa o horário atual.
	StartedAt time.Time
	// RoundExplicit indica que Round foi informado explicitamente mesmo quando
	// 0, evitando herdar o round do estado anterior.
	RoundExplicit bool
}

// IsActiveDeliveryStatus informa se o status é um estado ativo em que o aiw
// age no worktree.
func IsActiveDeliveryStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case DeliveryStatusFixing,
		DeliveryStatusAnswering,
		DeliveryStatusSyncing,
		DeliveryStatusResolvingConflict,
		DeliveryStatusRemediating,
		DeliveryStatusMerging:
		return true
	default:
		return false
	}
}

// DeliveryOwner mapeia o status para quem precisa agir.
func DeliveryOwner(status string) string {
	switch strings.TrimSpace(status) {
	case DeliveryStatusAwaitingReview, DeliveryStatusPRReview, DeliveryStatusOpen:
		return DeliveryOwnerReviewer
	case DeliveryStatusFixing,
		DeliveryStatusAnswering,
		DeliveryStatusSyncing,
		DeliveryStatusResolvingConflict,
		DeliveryStatusRemediating,
		DeliveryStatusMerging:
		return DeliveryOwnerAIW
	case DeliveryStatusWaitingCI, DeliveryStatusAutoMergeEnabled:
		return DeliveryOwnerCI
	case DeliveryStatusNeedsDecision, DeliveryStatusReadyToMerge, DeliveryStatusManualReview:
		return DeliveryOwnerHuman
	case DeliveryStatusMerged, "closed":
		return ""
	default:
		return ""
	}
}

func isLocalDeliveryRun(run *RunState) bool {
	if run == nil {
		return false
	}
	if run.DeliveryMode == DeliveryModeLocal {
		return true
	}
	return run.Delivery != nil && run.Delivery.Kind == "local"
}

func isPRDeliveryRun(run *RunState) bool {
	if run == nil {
		return false
	}
	if isLocalDeliveryRun(run) {
		return false
	}
	if run.DeliveryMode == DeliveryModePR {
		return true
	}
	if run.Delivery != nil && run.Delivery.Kind == "pull_request" {
		return true
	}
	if run.DeliveryMode == "" && strings.TrimSpace(run.PRURL) != "" {
		return true
	}
	return false
}

// NormalizeDeliveryStatus devolve o estado normalizado para leitura. Runs
// antigas de PR em manual_review ou pr_review são lidas como awaiting_review (ou
// needs_decision quando há PendingDecision); a entrega local mantém
// manual_review.
func NormalizeDeliveryStatus(run *RunState) string {
	if run == nil || run.Delivery == nil {
		return ""
	}
	status := strings.TrimSpace(run.Delivery.Status)
	if status != DeliveryStatusManualReview && status != DeliveryStatusPRReview {
		return status
	}
	if !isPRDeliveryRun(run) {
		return status
	}
	if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
		return DeliveryStatusNeedsDecision
	}
	return DeliveryStatusAwaitingReview
}

// DeriveDeliveryStateView calcula a visão derivada de delivery_state a partir
// do estado persistido da run. Retorna nil quando não há delivery.
func DeriveDeliveryStateView(run *RunState) *DeliveryStateView {
	if run == nil || run.Delivery == nil {
		return nil
	}
	d := run.Delivery
	status := NormalizeDeliveryStatus(run)
	owner := DeliveryOwner(status)
	round := d.Round
	origin := strings.TrimSpace(d.ReviewOrigin)
	startedAt := d.StartedAt
	reason := strings.TrimSpace(d.Reason)
	worktreeInUse := d.WorktreeInUse
	worktreeReason := strings.TrimSpace(d.WorktreeReason)

	if origin == "" && run.ExternalReview != nil && run.ExternalReview.Rounds > 0 {
		origin = ReviewOriginExternal
	}
	if IsActiveDeliveryStatus(status) {
		if isPRDeliveryRun(run) || run.DeliveryMode == "" || round > 0 || d.WorktreeInUse {
			worktreeInUse = true
		}
		if worktreeReason == "" {
			worktreeReason = defaultWorktreeReason(status)
		}
		if reason == "" {
			reason = worktreeReason
		}
	} else {
		worktreeInUse = false
		worktreeReason = ""
	}
	switch status {
	case DeliveryStatusNeedsDecision:
		if reason == "" {
			if run.ExternalReview != nil && len(run.ExternalReview.PendingDecision) > 0 {
				reason = externalDecisionPendingReason
			} else {
				reason = defaultNeedsDecisionReason
			}
		}
	case DeliveryStatusReadyToMerge:
		if reason == "" {
			reason = defaultReadyToMergeReason
		}
	case DeliveryStatusAwaitingReview:
		if reason == "" {
			reason = defaultAwaitingReviewReason
		}
	}
	return &DeliveryStateView{
		Status:         status,
		Owner:          owner,
		Round:          round,
		ReviewOrigin:   origin,
		StartedAt:      startedAt,
		Reason:         reason,
		WorktreeInUse:  worktreeInUse,
		WorktreeReason: worktreeReason,
	}
}

func defaultWorktreeReason(status string) string {
	switch status {
	case DeliveryStatusFixing:
		return "corretor corrigindo feedback de review"
	case DeliveryStatusAnswering:
		return "publicando respostas e commit do review"
	case DeliveryStatusSyncing:
		return "sincronizando base e testando"
	case DeliveryStatusResolvingConflict:
		return "resolvendo conflito com a base"
	case DeliveryStatusRemediating:
		return "corrigindo check de CI"
	case DeliveryStatusMerging:
		return "concluindo merge do PR"
	default:
		return "aiw trabalhando no worktree"
	}
}

func (p *Pipeline) ensureDeliveryForTransition(run *RunState) (*DeliveryState, bool) {
	if run == nil {
		return nil, false
	}
	mode := p.deliveryModeOf(run)
	if run.Delivery == nil {
		switch mode {
		case DeliveryModeNone:
			return nil, false
		case DeliveryModeLocal:
			run.Delivery = &DeliveryState{Provider: codebaseProvider(run), Kind: "local", Branch: run.Branch}
		default:
			run.Delivery = &DeliveryState{
				Provider:   "github",
				Kind:       "pull_request",
				ExternalID: prNumberFromURL(run.PRURL),
				URL:        run.PRURL,
				Branch:     run.Branch,
			}
		}
	} else if run.Delivery.Kind == "local" {
		run.Delivery.Provider = codebaseProvider(run)
	}
	return run.Delivery, true
}

func (p *Pipeline) transitionDeliveryState(run *RunState, tr DeliveryTransition) bool {
	if run == nil {
		return false
	}
	status := strings.TrimSpace(tr.Status)
	if status == "" {
		return false
	}
	delivery, ok := p.ensureDeliveryForTransition(run)
	if !ok || delivery == nil {
		return false
	}
	if delivery.Status == status {
		return false
	}

	now := time.Now().UTC()
	previousStatus := delivery.Status
	previousRound := delivery.Round
	previousOrigin := delivery.ReviewOrigin
	previousStartedAt := delivery.StartedAt
	previousReason := delivery.Reason
	previousWT := delivery.WorktreeInUse
	previousWTReason := delivery.WorktreeReason
	previousBlocker := delivery.DecisionBlocker

	round := tr.Round
	if !tr.RoundExplicit && round <= 0 {
		round = delivery.Round
	}
	origin := strings.TrimSpace(tr.ReviewOrigin)
	if origin == "" {
		origin = delivery.ReviewOrigin
	}
	active := IsActiveDeliveryStatus(status)
	worktreeInUse := active
	worktreeReason := ""
	if worktreeInUse {
		worktreeReason = strings.TrimSpace(tr.WorktreeReason)
		if worktreeReason == "" {
			worktreeReason = strings.TrimSpace(tr.Reason)
		}
		if worktreeReason == "" {
			worktreeReason = defaultWorktreeReason(status)
		}
	}
	startedAt := tr.StartedAt
	if startedAt.IsZero() {
		startedAt = now
	}
	blocker := strings.TrimSpace(tr.DecisionBlocker)
	if status != DeliveryStatusNeedsDecision {
		blocker = ""
	} else if blocker == "" && previousStatus == DeliveryStatusNeedsDecision {
		blocker = previousBlocker
	}

	if previousStatus != "" {
		meta := deliveryEventMeta(previousStatus, "", previousStatus, previousRound, previousOrigin, previousStartedAt, now, previousReason, previousWT, previousWTReason)
		meta["next_status"] = status
		appendEvent(p.runDir(run), "delivery.state.ended", meta)
	}

	delivery.Status = status
	delivery.Round = round
	delivery.ReviewOrigin = origin
	delivery.StartedAt = startedAt
	delivery.Reason = strings.TrimSpace(tr.Reason)
	delivery.WorktreeInUse = worktreeInUse
	delivery.WorktreeReason = worktreeReason
	delivery.DecisionBlocker = blocker

	// Persistir antes do trabalho do novo estado começar.
	p.save(run, p.runDir(run))

	appendEvent(p.runDir(run), "delivery.status", map[string]any{
		"status":          status,
		"previous_status": previousStatus,
	})
	startedMeta := deliveryEventMeta(status, previousStatus, status, round, origin, startedAt, time.Time{}, delivery.Reason, worktreeInUse, worktreeReason)
	appendEvent(p.runDir(run), "delivery.state.started", startedMeta)
	return true
}

// persistNeedsDecision persiste uma reclassificação de needs_decision sem
// reemitir eventos nem alterar StartedAt; fora de needs_decision usa a transição normal.
func (p *Pipeline) persistNeedsDecision(run *RunState, reason, blocker string) {
	reason = strings.TrimSpace(reason)
	blocker = strings.TrimSpace(blocker)
	if run != nil && run.Delivery != nil && run.Delivery.Status == DeliveryStatusNeedsDecision {
		if reason != "" {
			run.Delivery.Reason = reason
		}
		if blocker != "" {
			run.Delivery.DecisionBlocker = blocker
		}
		run.Delivery.WorktreeInUse = false
		run.Delivery.WorktreeReason = ""
		p.save(run, p.runDir(run))
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          DeliveryStatusNeedsDecision,
		Reason:          reason,
		DecisionBlocker: blocker,
	})
}

func deliveryEventMeta(status, previousStatus, previousField string, round int, origin string, startedAt, endedAt time.Time, reason string, worktreeInUse bool, worktreeReason string) map[string]any {
	meta := map[string]any{
		"status":          status,
		"previous_status": previousStatus,
		"owner":           DeliveryOwner(status),
		"round":           round,
		"reason":          reason,
		"worktree_in_use": worktreeInUse,
		"worktree_reason": worktreeReason,
	}
	if origin != "" {
		meta["review_origin"] = origin
	}
	if !startedAt.IsZero() {
		meta["started_at"] = startedAt.UTC().Format(time.RFC3339Nano)
	}
	if !endedAt.IsZero() {
		meta["ended_at"] = endedAt.UTC().Format(time.RFC3339Nano)
	}
	_ = previousField
	return meta
}

// snapshotDeliveryState copia o DeliveryState para restauração em pausa/falha
// ou retorno de sync já em dia.
func snapshotDeliveryState(run *RunState) *DeliveryState {
	if run == nil || run.Delivery == nil {
		return nil
	}
	copy := *run.Delivery
	return &copy
}

// restoreDeliverySnapshot restaura o snapshot emitindo a transição
// correspondente. Quando o snapshot é nil ou tem status vazio, não altera nada.
func (p *Pipeline) restoreDeliverySnapshot(run *RunState, snapshot *DeliveryState, reasonOverride string) {
	if run == nil || snapshot == nil || strings.TrimSpace(snapshot.Status) == "" {
		return
	}
	reason := snapshot.Reason
	startedAt := snapshot.StartedAt
	if strings.TrimSpace(reasonOverride) != "" {
		reason = reasonOverride
		startedAt = time.Time{}
	}
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:          snapshot.Status,
		Round:           snapshot.Round,
		RoundExplicit:   true,
		ReviewOrigin:    snapshot.ReviewOrigin,
		Reason:          reason,
		WorktreeInUse:   snapshot.WorktreeInUse,
		WorktreeReason:  snapshot.WorktreeReason,
		DecisionBlocker: snapshot.DecisionBlocker,
		StartedAt:       startedAt,
	})
	// Restaura campos auxiliares que a transição não gerencia.
	if run.Delivery != nil {
		run.Delivery.MergedAt = snapshot.MergedAt
		p.save(run, p.runDir(run))
	}
}

// RunRecoveryResult descreve a normalização de uma run interrompida no
// startup/ciclo do daemon.
type RunRecoveryResult struct {
	Changed                bool
	PreviousRunStatus      string
	RunStatus              string
	PreviousDeliveryStatus string
	DeliveryStatus         string
}

// RecoverInterruptedRun normaliza uma run abandonada por processo morto sem
// chamar engine nem tocar no worktree: running vira paused; delivery ativo
// (ou waiting_ci/auto_merge_enabled quando a run estava running ou há
// evidência de interrupção) vira awaiting_review com worktree_in_use=false.
// PendingDecision, Processed, ExternalReview.Rounds, estágio e artefatos são
// preservados. É idempotente: uma segunda chamada sobre o estado normalizado
// retorna no-op sem novos eventos.
func RecoverInterruptedRun(cfg *config.Config, runID string, interrupted bool) (RunRecoveryResult, error) {
	if cfg == nil || strings.TrimSpace(runID) == "" {
		return RunRecoveryResult{}, nil
	}
	run, err := LoadRun(cfg, runID)
	if err != nil {
		return RunRecoveryResult{}, err
	}
	res := RunRecoveryResult{
		PreviousRunStatus: run.Status,
		RunStatus:         run.Status,
	}
	if run.Delivery != nil {
		res.PreviousDeliveryStatus = strings.TrimSpace(run.Delivery.Status)
		res.DeliveryStatus = res.PreviousDeliveryStatus
	}
	switch run.Status {
	case "succeeded", "failed", "canceled", "needs_input", "waiting_network":
		return res, nil
	}
	recoverRun := run.Status == "running"
	deliveryStatus := ""
	if run.Delivery != nil {
		deliveryStatus = strings.TrimSpace(run.Delivery.Status)
	}
	deliveryRecoverable := false
	if run.Delivery != nil && isPRDeliveryRun(run) {
		switch {
		case IsActiveDeliveryStatus(deliveryStatus):
			deliveryRecoverable = true
		case (deliveryStatus == DeliveryStatusWaitingCI || deliveryStatus == DeliveryStatusAutoMergeEnabled) &&
			(recoverRun || interrupted):
			deliveryRecoverable = true
		}
	}
	if !recoverRun && !deliveryRecoverable {
		return res, nil
	}

	p := &Pipeline{
		Cfg: cfg,
		Log: slog.New(slog.NewTextHandler(discardWriter{}, &slog.HandlerOptions{Level: slog.LevelError})),
	}
	previousRunStatus := run.Status
	if recoverRun {
		run.Status = "paused"
		run.Error = ""
	}
	deliveryReason := "recuperada após interrupção do processo"
	if deliveryRecoverable {
		previousDelivery := deliveryStatus
		target := DeliveryStatusAwaitingReview
		reason := "recuperada após interrupção do estado " + previousDelivery
		deliveryReason = reason
		p.transitionDeliveryState(run, DeliveryTransition{
			Status: target,
			Reason: reason,
		})
		// Garante worktree fora de uso mesmo se o status alvo não mudar por algum
		// motivo.
		if run.Delivery != nil {
			run.Delivery.WorktreeInUse = false
			run.Delivery.WorktreeReason = ""
			p.save(run, p.runDir(run))
		}
		appendEvent(p.runDir(run), "delivery.recovery.interrupted", map[string]any{
			"run_id":          run.ID,
			"previous_status": previousDelivery,
			"status":          target,
			"reason":          reason,
		})
		res.PreviousDeliveryStatus = previousDelivery
		res.DeliveryStatus = target
	} else if recoverRun {
		if run.Delivery != nil {
			run.Delivery.WorktreeInUse = false
			run.Delivery.WorktreeReason = ""
		}
		p.save(run, p.runDir(run))
	}
	if recoverRun {
		finalDeliveryStatus := ""
		if run.Delivery != nil {
			finalDeliveryStatus = strings.TrimSpace(run.Delivery.Status)
		}
		appendEvent(p.runDir(run), "run.recovered", map[string]any{
			"run_id":                   run.ID,
			"previous_status":          previousRunStatus,
			"status":                   run.Status,
			"stage":                    run.Stage,
			"delivery_status":          finalDeliveryStatus,
			"previous_delivery_status": res.PreviousDeliveryStatus,
			"reason":                   deliveryReason,
		})
	}
	p.mirror(run)
	res.Changed = true
	res.RunStatus = run.Status
	if run.Delivery != nil {
		res.DeliveryStatus = strings.TrimSpace(run.Delivery.Status)
	}
	return res, nil
}

// RecoverOrphanDeliveryState recupera um estado ativo órfão no pipeline sem
// tocar no worktree nem em PendingDecision/Processed/ExternalReview.Rounds.
// Mantém o contrato compatível para runs paused.
func RecoverOrphanDeliveryState(cfg *config.Config, runID string) (bool, error) {
	res, err := RecoverInterruptedRun(cfg, runID, false)
	return res.Changed, err
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// shouldHoldNeedsDecisionOnPoll identifica bloqueios de CI/conflito/sync em
// needs_decision que a passagem periódica não deve reanalisar nem chamar engine
// enquanto persistirem. A decisão usa apenas o estado estruturado persistido
// (DecisionBlocker/CIFix/Conflict/BranchSync), nunca substrings do motivo livre.
// Decisão humana de CI (que limpa CIFix.LastError), check verde ou novo
// sync_branch liberam o fluxo. Todas as categorias são avaliadas sem retorno
// antecipado.
func (p *Pipeline) shouldHoldNeedsDecisionOnPoll(run *RunState, status prStatus) bool {
	if run == nil || run.Delivery == nil || NormalizeDeliveryStatus(run) != DeliveryStatusNeedsDecision {
		return false
	}
	held := false
	blocker := strings.TrimSpace(run.Delivery.DecisionBlocker)
	// CI sem correção possível: busca alternativa para runs antigas sem
	// DecisionBlocker persistido, sempre exigindo a condição estruturada
	// CIFix.LastError (limpa por aiw_ci_decision) e o check ainda falhando.
	ciBlocker := blocker == DecisionBlockerCI ||
		(blocker == "" && run.CIFix != nil && strings.TrimSpace(run.CIFix.LastError) != "")
	if ciBlocker && run.CIFix != nil && strings.TrimSpace(run.CIFix.LastError) != "" && p.ciBlockStillPresent(status) {
		held = true
	}
	// Conflito de merge/mergeabilidade sem solução automática: ConflictState
	// pausado persiste e mantém a espera enquanto o PR continuar em conflito ou
	// não mergeável.
	if blocker == DecisionBlockerConflict || blocker == "" {
		if run.Conflict != nil && strings.TrimSpace(run.Conflict.Status) == "paused" &&
			strings.TrimSpace(run.Conflict.LastError) != "" {
			if prHasConflict(status) || mergeabilityIssuePresent(status) {
				held = true
			}
		}
	}
	// Sync bloqueado (conflito protegido/rebase/testes falhando): a passagem
	// periódica não dispara sync_branch sozinha; só ação humana ou novo sync
	// atualiza BranchSync.
	if blocker == DecisionBlockerSync || blocker == "" {
		if run.BranchSync != nil {
			switch strings.ToLower(strings.TrimSpace(run.BranchSync.Status)) {
			case "conflict", "failed":
				held = true
			}
		}
	}
	return held
}

func mergeabilityIssuePresent(status prStatus) bool {
	mergeable := strings.ToUpper(strings.TrimSpace(status.Mergeable))
	if mergeable == "" || mergeable == "MERGEABLE" || mergeable == "UNKNOWN" {
		return false
	}
	return true
}

func (p *Pipeline) ciBlockStillPresent(status prStatus) bool {
	if len(p.failedCIFixChecks(status)) > 0 {
		return true
	}
	if _, failed := p.requiredCheckFailed(status); failed {
		return true
	}
	_, _, reason := p.evaluatePRStatus(status)
	return strings.HasPrefix(reason, "check ")
}
