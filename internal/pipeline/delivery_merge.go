package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	MergeModeManual    = "manual"
	MergeModeAuto      = "auto"
	MergeModeDelegated = "delegated"

	DeliveryStatusOpen = "open"
	// DeliveryStatusPRReview é constante legada de leitura: runs antigas podem
	// persistir pr_review, normalizado para awaiting_review em PR.
	DeliveryStatusPRReview          = "pr_review"
	DeliveryStatusAutoMergeEnabled  = "auto_merge_enabled"
	DeliveryStatusManualReview      = "manual_review"
	DeliveryStatusMerged            = "merged"
	DeliveryStatusAwaitingReview    = "awaiting_review"
	DeliveryStatusFixing            = "fixing"
	DeliveryStatusAnswering         = "answering"
	DeliveryStatusWaitingCI         = "waiting_ci"
	DeliveryStatusRemediating       = "remediating"
	DeliveryStatusSyncing           = "syncing"
	DeliveryStatusResolvingConflict = "resolving_conflict"
	DeliveryStatusMerging           = "merging"
	DeliveryStatusNeedsDecision     = "needs_decision"
	DeliveryStatusReadyToMerge      = "ready_to_merge"
)

// mergeCommandFunc é a seam de teste do `gh pr merge`; a implementação default
// usa exec.CommandContext.
type mergeCommandFunc func(ctx context.Context, dir string, args []string) (stdout, stderr string, err error)

// mergeMode normaliza delivery.merge em manual|auto|delegated. Vazio ou
// desconhecido cai em manual, nunca em auto.
func (p *Pipeline) mergeMode() string {
	if p == nil || p.Cfg == nil {
		return MergeModeManual
	}
	switch strings.ToLower(strings.TrimSpace(p.Cfg.Delivery.Merge)) {
	case MergeModeAuto:
		return MergeModeAuto
	case MergeModeDelegated:
		return MergeModeDelegated
	default:
		return MergeModeManual
	}
}

// delegatedMerge indica que o merge foi delegado ao host. É separado de
// autoMerge porque a entrega local não pode tratar delegated como auto.
func (p *Pipeline) delegatedMerge() bool {
	return p.mergeMode() == MergeModeDelegated
}

// mergeMethod normaliza delivery.method em squash|merge|rebase. Vazio ou
// desconhecido cai em squash.
func (p *Pipeline) mergeMethod() string {
	if p == nil || p.Cfg == nil {
		return "squash"
	}
	if method := normalizeMergeMethod(p.Cfg.Delivery.Method); method != "" {
		return method
	}
	return "squash"
}

func normalizeMergeMethod(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "merge":
		return "merge"
	case "rebase":
		return "rebase"
	case "squash":
		return "squash"
	default:
		return ""
	}
}

func (p *Pipeline) runMergeCommand(ctx context.Context, dir string, args []string) (string, string, error) {
	if p.mergePRFn != nil {
		return p.mergePRFn(ctx, dir, args)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	if strings.TrimSpace(dir) != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

// mergeWorkdir prefere o worktree da run e cai para o repositório quando ele
// não existe (resume sem worktree, CLI/control).
func mergeWorkdir(run *RunState) string {
	if run == nil {
		return ""
	}
	if dir := strings.TrimSpace(run.Worktree); dir != "" {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	return strings.TrimSpace(run.Repo)
}

// ensurePRDelivery garante os campos básicos do delivery de PR.
func (p *Pipeline) ensurePRDelivery(run *RunState) *DeliveryState {
	if run.Delivery == nil {
		run.Delivery = &DeliveryState{}
	}
	delivery := run.Delivery
	if delivery.Provider == "" {
		delivery.Provider = "github"
	}
	if delivery.Kind == "" {
		delivery.Kind = "pull_request"
	}
	if delivery.ExternalID == "" {
		delivery.ExternalID = prNumberFromURL(run.PRURL)
	}
	if delivery.URL == "" {
		delivery.URL = run.PRURL
	}
	if delivery.Branch == "" {
		delivery.Branch = run.Branch
	}
	return delivery
}

// setPRDeliveryStatus grava o status e emite o evento específico apenas na
// transição. O evento genérico delivery.status continua sendo emitido por
// setDeliveryStatus.
func (p *Pipeline) setPRDeliveryStatus(run *RunState, status, eventName string) {
	if run == nil {
		return
	}
	delivery := p.ensurePRDelivery(run)
	previous := delivery.Status
	if previous == status {
		return
	}
	p.transitionDeliveryState(run, DeliveryTransition{Status: status})
	if strings.TrimSpace(eventName) != "" {
		appendEvent(p.runDir(run), eventName, map[string]any{"pr_url": run.PRURL})
	}
}

// ensurePRReview normaliza a run para o estado de review de PR em delegated.
func (p *Pipeline) ensurePRReview(run *RunState) {
	p.ensurePRReviewWithReason(run, "")
}

func (p *Pipeline) ensurePRReviewWithReason(run *RunState, reason string) {
	if run == nil {
		return
	}
	delivery := p.ensurePRDelivery(run)
	raw := strings.TrimSpace(delivery.Status)
	normalized := NormalizeDeliveryStatus(run)
	// Idempotente para o estado novo e para legados equivalentes: não regrava
	// nem reemite evento só por reparar a run.
	if normalized == DeliveryStatusAwaitingReview {
		return
	}
	// Preserva needs_decision originado de status legado de revisão de PR com
	// PendingDecision (fora do escopo desta tarefa); needs_decision bruto
	// mantém o comportamento atual.
	if normalized == DeliveryStatusNeedsDecision && raw != DeliveryStatusNeedsDecision {
		return
	}
	changed := p.transitionDeliveryState(run, DeliveryTransition{
		Status: DeliveryStatusAwaitingReview,
		Reason: reason,
	})
	if changed {
		appendEvent(p.runDir(run), "delivery.pr_review", map[string]any{"pr_url": run.PRURL})
	}
}

// deliveryMerged informa se a run já registra o merge do PR.
func (p *Pipeline) deliveryMerged(run *RunState) bool {
	if run == nil {
		return false
	}
	if run.PRMerged {
		return true
	}
	return run.Delivery != nil && run.Delivery.Status == DeliveryStatusMerged
}

// mergedMethod resolve o método usado no evento delivery.merged:
// autoMergeRequest do host > histórico da run > config.
func (p *Pipeline) mergedMethod(run *RunState, status prStatus) string {
	if status.AutoMergeRequest != nil {
		if method := normalizeMergeMethod(status.AutoMergeRequest.MergeMethod); method != "" {
			return method
		}
	}
	if run != nil && run.Delivery != nil {
		if method := normalizeMergeMethod(run.Delivery.AutoMergeMethod); method != "" {
			return method
		}
	}
	return p.mergeMethod()
}

// recordPRMerged centraliza a gravação do merge do PR e a emissão única de
// delivery.merged/pr.merged. Não altera run.Status nem emite run.succeeded.
func (p *Pipeline) recordPRMerged(ctx context.Context, run *RunState, status prStatus) (bool, error) {
	if run == nil {
		return false, errors.New("recordPRMerged: run ausente")
	}
	if run.Stacked {
		observed := strings.TrimSpace(status.BaseRefName)
		if observed == "" && strings.TrimSpace(run.PRURL) != "" {
			if reread, rereadErr := p.checkProvider().Checks(ctx, run); rereadErr == nil {
				observed = strings.TrimSpace(reread.BaseRefName)
				if status.BaseRefName == "" {
					status.BaseRefName = reread.BaseRefName
				}
			}
		}
		expected := strings.TrimSpace(codebaseBaseBranch(ctx, p.Cfg, run))
		if observed == "" || expected == "" || observed != expected {
			return false, p.applyStackMismerge(ctx, run, observed)
		}
	}
	method := p.mergedMethod(run, status)
	delivery := p.ensurePRDelivery(run)
	if run.PRMerged && delivery.Status == DeliveryStatusMerged && !delivery.MergedAt.IsZero() {
		if run.MergedAt.IsZero() {
			run.MergedAt = delivery.MergedAt
			p.save(run, p.runDir(run))
		}
		p.reconcileStackAfterParentMerged(ctx, run, status)
		return false, nil
	}
	now := time.Now().UTC()
	run.PRMerged = true
	if run.MergedAt.IsZero() {
		run.MergedAt = now
	}
	delivery = p.ensurePRDelivery(run)
	if delivery.MergedAt.IsZero() {
		delivery.MergedAt = now
	}
	p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusMerged, Reason: "PR mergeado"})
	delivery = p.ensurePRDelivery(run)
	if delivery.MergedAt.IsZero() {
		delivery.MergedAt = run.MergedAt
	}
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery.merged", map[string]any{"pr_url": run.PRURL, "method": method})
	appendEvent(p.runDir(run), "pr.merged", map[string]any{"pr_url": run.PRURL, "method": method})
	p.reconcileStackAfterParentMerged(ctx, run, status)
	p.mirror(run)
	return true, nil
}

func autoMergeEnabledAt(value string) time.Time {
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(value)); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}

// markAutoMergeEnabled registra o auto-merge no estado da run, atualiza o
// status e, quando emit, publica delivery.auto_merge_enabled.
func (p *Pipeline) markAutoMergeEnabled(run *RunState, method string, at time.Time, emit bool) error {
	if run == nil {
		return errors.New("markAutoMergeEnabled: run ausente")
	}
	if normalized := normalizeMergeMethod(method); normalized != "" {
		method = normalized
	} else {
		method = p.mergeMethod()
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	delivery := p.ensurePRDelivery(run)
	delivery.AutoMergeEnabled = true
	delivery.AutoMergeMethod = method
	delivery.AutoMergeEnabledAt = at
	p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusAutoMergeEnabled, Reason: "auto-merge armado; aguardando host/CI"})
	p.save(run, p.runDir(run))
	p.mirror(run)
	if emit {
		appendEvent(p.runDir(run), "delivery.auto_merge_enabled", map[string]any{"pr_url": run.PRURL, "method": method})
	}
	return nil
}

// autoMergeRequestMethod devolve o método observado no host, normalizado.
func autoMergeRequestMethod(status prStatus) string {
	if status.AutoMergeRequest == nil {
		return ""
	}
	return normalizeMergeMethod(status.AutoMergeRequest.MergeMethod)
}

// enableAutoMerge habilita o auto-merge nativo quando as condições já foram
// validadas. Nunca executa merge direto: o único comando é
// `gh pr merge <url> --auto --<method>`.
func (p *Pipeline) enableAutoMerge(ctx context.Context, run *RunState, status prStatus) (delegatedOutcome, error) {
	if StackMergeLocked(run) {
		reason := stackMergeBlockedReason(run)
		return delegatedOutcome{Result: DeliveryPollChecksPending, Reason: reason}, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	if guardErr := p.ensurePublishedHeadForMerge(ctx, run, status); guardErr != nil {
		return delegatedOutcome{Result: DeliveryPollChecksPending, Reason: strings.TrimSpace(guardErr.Error())}, guardErr
	}
	if status.AutoMergeRequest != nil {
		// Host é a fonte de verdade: não repetir o comando.
		method := firstNonEmpty(
			autoMergeRequestMethod(status),
			func() string {
				if run.Delivery != nil {
					return normalizeMergeMethod(run.Delivery.AutoMergeMethod)
				}
				return ""
			}(),
			p.mergeMethod(),
		)
		at := autoMergeEnabledAt(status.AutoMergeRequest.EnabledAt)
		emit := run.Delivery == nil || !run.Delivery.AutoMergeEnabled || run.Delivery.AutoMergeMethod != method
		if err := p.markAutoMergeEnabled(run, method, at, emit); err != nil {
			return delegatedOutcome{}, err
		}
		return delegatedOutcome{AutoMergeEnabled: true, Result: DeliveryPollAutoMerge, Reason: "auto-merge já armado no host"}, nil
	}

	method := p.mergeMethod()
	args := []string{"pr", "merge", run.PRURL, "--auto", "--" + method}
	_, stderr, err := p.runMergeCommand(ctx, mergeWorkdir(run), args)
	if err != nil {
		baseErr := fmt.Errorf("habilitando auto-merge do PR: %w: %s", err, stderr)
		classified := netcheck.ClassifyOutput("pr.merge.auto", stderr, exitCode(err), baseErr)
		if netcheck.IsNetwork(classified) {
			return delegatedOutcome{}, classified
		}
		reread, rereadErr := p.checkProvider().Checks(ctx, run)
		if rereadErr == nil {
			if strings.EqualFold(strings.TrimSpace(reread.State), "MERGED") {
				if _, recordErr := p.recordPRMerged(ctx, run, reread); recordErr != nil {
					return delegatedOutcome{}, recordErr
				}
				return delegatedOutcome{Merged: true, AutoMergeEnabled: true, Result: DeliveryPollMerged, Reason: "PR mergeado pelo host"}, nil
			}
			if strings.EqualFold(strings.TrimSpace(reread.State), "CLOSED") {
				p.recordPRClosed(ctx, run, reread)
			}
			if reread.AutoMergeRequest != nil {
				observed := firstNonEmpty(
					autoMergeRequestMethod(reread),
					method,
					p.mergeMethod(),
				)
				at := autoMergeEnabledAt(reread.AutoMergeRequest.EnabledAt)
				emit := run.Delivery == nil || !run.Delivery.AutoMergeEnabled || run.Delivery.AutoMergeMethod != observed
				if markErr := p.markAutoMergeEnabled(run, observed, at, emit); markErr != nil {
					return delegatedOutcome{}, markErr
				}
				return delegatedOutcome{AutoMergeEnabled: true, Result: DeliveryPollAutoMerge, Reason: "auto-merge já armado no host"}, nil
			}
		}
		p.ensurePRReview(run)
		return delegatedOutcome{Result: DeliveryPollChecksFailed, Reason: strings.TrimSpace(classified.Error())}, fmt.Errorf("%w: %v", ErrDeliveryPending, classified)
	}

	if err := p.markAutoMergeEnabled(run, method, time.Now().UTC(), true); err != nil {
		return delegatedOutcome{}, err
	}
	// Releitura best-effort: o host pode mergear imediatamente após o --auto.
	if reread, rereadErr := p.checkProvider().Checks(ctx, run); rereadErr == nil {
		if strings.EqualFold(strings.TrimSpace(reread.State), "MERGED") {
			if _, recordErr := p.recordPRMerged(ctx, run, reread); recordErr != nil {
				return delegatedOutcome{}, recordErr
			}
			return delegatedOutcome{Merged: true, AutoMergeEnabled: true, Result: DeliveryPollMerged, Reason: "PR mergeado pelo host"}, nil
		}
		if strings.EqualFold(strings.TrimSpace(reread.State), "CLOSED") {
			p.recordPRClosed(ctx, run, reread)
		}
	}
	return delegatedOutcome{AutoMergeEnabled: true, Result: DeliveryPollAutoMerge, Reason: "auto-merge armado"}, nil
}

// deliverPR é o dispatch de entrega por modo para delivery.mode: pr. meta é o
// metadado resolvido antes do commit/push (pr.md com precedência ou pr.json).
func (p *Pipeline) deliverPR(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64, wt *worktree.Worktree, meta *deliveryMetadata) error {
	if p.deliveryMerged(run) {
		_, err := p.recordPRMerged(ctx, run, prStatus{})
		return err
	}
	prExisted := p.prExists(run)
	if prExisted {
		p.ensurePRURL(run)
		if strings.TrimSpace(run.PRURL) == "" {
			return errors.New("PR registrado sem URL; reconcilie/adote o PR")
		}
	}
	if !prExisted {
		if err := p.createPR(ctx, run, wt, opts, meta); err != nil {
			return err
		}
	}

	switch p.mergeMode() {
	case MergeModeDelegated:
		return p.deliverPRDelegated(ctx, run, trace, opts, budget, prExisted)
	case MergeModeAuto:
		return p.awaitAndMergePR(ctx, run, trace, budget, opts.ResumeMode)
	default:
		return p.deliverPRManual(ctx, run, trace, opts, budget, prExisted)
	}
}

// deliverPRDelegated abre o PR e retorna imediatamente; na retomada processa a
// passagem de review/CI e arma o auto-merge quando as condições são atendidas.
func (p *Pipeline) deliverPRDelegated(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64, prExisted bool) error {
	if !prExisted {
		p.ensurePRReview(run)
		return fmt.Errorf("%w: PR %s aguardando review (delegated)", ErrDeliveryPending, run.PRURL)
	}
	if !opts.ResumeMode {
		status, err := p.checkProvider().Checks(ctx, run)
		if err != nil {
			return err
		}
		if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
			_, recordErr := p.recordPRMerged(ctx, run, status)
			return recordErr
		}
		if strings.EqualFold(strings.TrimSpace(status.State), "CLOSED") {
			p.recordPRClosed(ctx, run, status)
		}
		p.ensurePRReview(run)
		return fmt.Errorf("%w: PR %s aguardando review (delegated)", ErrDeliveryPending, run.PRURL)
	}
	out, err := p.delegatedPRPass(ctx, run, trace, budget, true, passRequested)
	if err != nil {
		return err
	}
	if out.Merged {
		return nil
	}
	if out.AutoMergeEnabled {
		return fmt.Errorf("%w: auto-merge habilitado para o PR %s; aguardando o host concluir", ErrDeliveryPending, run.PRURL)
	}
	return fmt.Errorf("%w: PR %s aguardando review (delegated)", ErrDeliveryPending, run.PRURL)
}

// deliverPRManual mantém o fluxo manual: review no host, sem merge direto.
// Na retomada processa feedback/CI, mas nunca arma auto-merge nem mergeia.
func (p *Pipeline) deliverPRManual(ctx context.Context, run *RunState, trace telemetry.Trace, opts Options, budget float64, prExisted bool) error {
	if !prExisted {
		p.markPRReview(run)
		return fmt.Errorf("%w: PR %s aberto; faça review/merge no host e rode aiw merge para reconciliar", ErrDeliveryPending, run.PRURL)
	}
	if opts.ResumeMode {
		out, err := p.prReviewPass(ctx, run, trace, budget, true, passRequested)
		if err != nil {
			if errors.Is(err, ErrDeliveryPending) {
				p.applyManualRestingState(run, out, err)
			}
			return err
		}
		if out.Merged {
			_, recordErr := p.recordPRMerged(ctx, run, out.Status)
			return recordErr
		}
		p.applyManualRestingState(run, out, nil)
		return fmt.Errorf("%w: PR %s aberto; faça review/merge no host e rode aiw merge para reconciliar", ErrDeliveryPending, run.PRURL)
	}
	p.markPRReview(run)
	return fmt.Errorf("%w: PR %s aberto; faça review/merge no host e rode aiw merge para reconciliar", ErrDeliveryPending, run.PRURL)
}
