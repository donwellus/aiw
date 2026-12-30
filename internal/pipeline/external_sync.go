package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	externalSyncStatusUpToDate           = "up_to_date"
	externalSyncStatusDeferred           = "deferred"
	externalSyncStatusFastForward        = "fast_forward"
	externalSyncStatusMerged             = "merged"
	externalSyncStatusBaseMergeDiscarded = "base_merge_discarded"
	externalSyncStatusPaused             = "paused"
	externalSyncStatusFailed             = "failed"

	externalSyncStrategyNone             = "none"
	externalSyncStrategyFastForward      = "fast_forward"
	externalSyncStrategyMerge            = "merge"
	externalSyncStrategyDiscardBaseMerge = "discard_base_merge"

	externalSyncReasonDirtyWorktree   = "dirty_worktree"
	externalSyncReasonHeadChanged     = "head_changed_limit"
	externalSyncReasonProtected       = "protected_conflict"
	externalSyncReasonConflictFailed  = "conflict_failed"
	externalSyncReasonTestsFailed     = "tests_failed"
	externalSyncMaxDistinctHeads      = 5
	externalSyncConflictAttemptsBase  = 1
	externalSyncDefaultConflictRounds = 2
)

type externalSyncEntry int

const (
	externalSyncResume externalSyncEntry = iota
	externalSyncDeliver
	externalSyncReviewPass
	externalSyncAwaitMerge
	externalSyncPoll
	externalSyncMergePR
)

type externalSyncOutcome struct {
	Changed    bool
	Absorbed   bool
	Published  bool
	Deferred   bool
	ReasonCode string
	Reason     string
	Strategy   string
}

type externalHeadClass int

const (
	externalHeadEqual externalHeadClass = iota
	externalHeadLocalAhead
	externalHeadRemoteAhead
	externalHeadDiverged
)

func (p *Pipeline) externalSyncState(run *RunState) *ExternalSyncState {
	if run.ExternalSync == nil {
		run.ExternalSync = &ExternalSyncState{}
	}
	return run.ExternalSync
}

func (p *Pipeline) persistExternalSync(run *RunState) {
	if run == nil || run.ExternalSync == nil {
		return
	}
	run.ExternalSync.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))
	if strings.TrimSpace(run.Worktree) != "" {
		if info, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run")); err == nil && info.IsDir() {
			p.mirror(run)
		}
	}
}

func (p *Pipeline) emitExternalSyncEvent(run *RunState, name string, meta map[string]any) {
	if run == nil {
		return
	}
	entry := map[string]any{}
	for k, v := range meta {
		entry[k] = v
	}
	if _, ok := entry["provider"]; !ok {
		entry["provider"] = "github"
	}
	if _, ok := entry["strategy"]; !ok {
		strategy := externalSyncStrategyNone
		if run.ExternalSync != nil && strings.TrimSpace(run.ExternalSync.Strategy) != "" {
			strategy = run.ExternalSync.Strategy
		}
		entry["strategy"] = strategy
	}
	appendEvent(p.runDir(run), name, entry)
}

func externalStatusFromStrategy(strategy string) string {
	switch strings.TrimSpace(strategy) {
	case externalSyncStrategyFastForward:
		return externalSyncStatusFastForward
	case externalSyncStrategyMerge:
		return externalSyncStatusMerged
	case externalSyncStrategyDiscardBaseMerge:
		return externalSyncStatusBaseMergeDiscarded
	default:
		return externalSyncStatusUpToDate
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func ensureNonNilTrace(trace telemetry.Trace, run *RunState) telemetry.Trace {
	if trace != nil {
		return trace
	}
	id := ""
	if run != nil {
		id = run.ID
	}
	return telemetry.Noop{}.Start(context.Background(), telemetry.TraceInfo{ID: id, Name: "aiw.external_sync"})
}

// absorbExternalHead centraliza a absorção de commits externos da branch do
// PR. É idempotente para iguais/local à frente e nunca usa force/rebase.
func (p *Pipeline) absorbExternalHead(ctx context.Context, run *RunState, trace telemetry.Trace, entry externalSyncEntry, wt *worktree.Worktree) (externalSyncOutcome, error) {
	var outcome externalSyncOutcome
	if p == nil || p.Cfg == nil || run == nil {
		return outcome, nil
	}
	if strings.TrimSpace(run.PRURL) == "" || p.deliveryModeOf(run) != DeliveryModePR {
		return outcome, nil
	}
	remote := remoteEfetivo(run)
	if remote == "" {
		return outcome, nil
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		return outcome, nil
	}
	if wt == nil {
		wt = &worktree.Worktree{}
	}
	if strings.TrimSpace(wt.Repo) == "" {
		wt.Repo = run.Repo
	}
	if strings.TrimSpace(wt.Path) == "" {
		wt.Path = run.Worktree
	}
	if strings.TrimSpace(wt.Branch) == "" {
		wt.Branch = run.Branch
	}
	if strings.TrimSpace(wt.BaseCommit) == "" {
		wt.BaseCommit = run.BaseCommit
	}
	wt.Remote = remote
	trace = ensureNonNilTrace(trace, run)

	seen := map[string]bool{}
	didWork := false
	absorbedAny := false
	publishedAny := false

	finishOutcome := func() externalSyncOutcome {
		outcome.Changed = absorbedAny || publishedAny
		outcome.Absorbed = absorbedAny
		outcome.Published = publishedAny
		if strings.TrimSpace(outcome.Strategy) == "" && run.ExternalSync != nil &&
			(outcome.Absorbed || outcome.Published || outcome.Deferred) {
			outcome.Strategy = run.ExternalSync.Strategy
		}
		return outcome
	}

	for {
		R, found, err := fetchAndResolveExternalHead(ctx, wt, remote, run.Branch)
		if err != nil {
			return outcome, err
		}
		if !found {
			return finishOutcome(), nil
		}
		L, err := wt.Head(ctx)
		if err != nil {
			return outcome, err
		}
		L = strings.TrimSpace(L)
		if L == "" {
			return finishOutcome(), nil
		}
		class, err := classifyExternalHead(ctx, wt, L, R)
		if err != nil {
			return outcome, err
		}

		if isExternalSyncAnalysisPaused(run.ExternalSync) {
			st := run.ExternalSync
			if class == externalHeadEqual || class == externalHeadLocalAhead ||
				(strings.TrimSpace(st.RemoteHead) != "" && strings.EqualFold(R, st.RemoteHead)) {
				reason := strings.TrimSpace(st.Reason)
				if reason == "" {
					reason = strings.TrimSpace(st.ReasonCode)
				}
				if reason == "" {
					reason = "absorção de commits externos pausada para decisão humana"
				}
				if code := strings.TrimSpace(st.ReasonCode); code != "" && !strings.Contains(reason, code) {
					reason += " (" + code + ")"
				}
				outcome.ReasonCode = st.ReasonCode
				outcome.Reason = reason
				outcome.Strategy = st.Strategy
				return finishOutcome(), fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
			}
		}

		if class == externalHeadRemoteAhead || class == externalHeadDiverged {
			if !seen[R] {
				seen[R] = true
				if len(seen) > externalSyncMaxDistinctHeads {
					reason := fmt.Sprintf("limite de %d heads remotos distintos por ciclo excedido (%d vistos)", externalSyncMaxDistinctHeads, len(seen))
					st := p.externalSyncState(run)
					st.Status = externalSyncStatusPaused
					st.Strategy = externalSyncStrategyNone
					st.ReasonCode = externalSyncReasonHeadChanged
					st.Reason = reason
					st.Decision = ""
					st.AnalysisMode = ""
					st.Summary = ""
					st.Commits = nil
					st.Artifact = ""
					st.OldHead = L
					st.NewHead = R
					st.RemoteHead = R
					st.Attempts = len(seen)
					st.Files = nil
					st.ConflictFiles = nil
					st.TestsInvalidated = false
					p.persistExternalSync(run)
					p.emitExternalSyncEvent(run, "external.sync.paused", map[string]any{
						"provider":    "github",
						"old_head":    L,
						"new_head":    R,
						"strategy":    externalSyncStrategyNone,
						"reason_code": externalSyncReasonHeadChanged,
						"reason":      reason,
						"attempts":    len(seen),
					})
					outcome.ReasonCode = externalSyncReasonHeadChanged
					outcome.Reason = reason
					outcome.Strategy = externalSyncStrategyNone
					return finishOutcome(), fmt.Errorf("%w: %s (head_changed_limit)", ErrDeliveryPending, reason)
				}
			}

			changed, err := wt.Changed(ctx)
			if err != nil {
				return outcome, err
			}
			if changed {
				reason := "worktree com alterações não commitadas; absorção de commits externos adiada"
				st := p.externalSyncState(run)
				prevInvalidated := st.TestsInvalidated
				st.Status = externalSyncStatusDeferred
				st.Strategy = externalSyncStrategyNone
				st.ReasonCode = externalSyncReasonDirtyWorktree
				st.Reason = reason
				st.Decision = ""
				st.AnalysisMode = ""
				st.Summary = ""
				st.Commits = nil
				st.Artifact = ""
				st.OldHead = L
				st.NewHead = R
				st.RemoteHead = R
				st.Attempts = 0
				st.Files = nil
				st.ConflictFiles = nil
				st.TestsInvalidated = prevInvalidated
				p.persistExternalSync(run)
				p.emitExternalSyncEvent(run, "external.sync.detected", map[string]any{
					"provider":    "github",
					"old_head":    L,
					"new_head":    R,
					"strategy":    externalSyncStrategyNone,
					"reason_code": externalSyncReasonDirtyWorktree,
					"reason":      reason,
				})
				p.emitExternalSyncEvent(run, "external.sync.deferred", map[string]any{
					"provider":    "github",
					"old_head":    L,
					"new_head":    R,
					"strategy":    externalSyncStrategyNone,
					"reason_code": externalSyncReasonDirtyWorktree,
					"reason":      reason,
				})
				outcome.Deferred = true
				outcome.ReasonCode = externalSyncReasonDirtyWorktree
				outcome.Reason = reason
				outcome.Strategy = externalSyncStrategyNone
				return finishOutcome(), nil
			}

			strategy := externalSyncStrategyFastForward
			status := externalSyncStatusFastForward
			discardedHead := ""
			if class == externalHeadDiverged {
				discardable, discarded, derr := wt.IsDiscardableBaseMerge(ctx, L, R)
				if derr != nil {
					return outcome, derr
				}
				if discardable {
					strategy = externalSyncStrategyDiscardBaseMerge
					status = externalSyncStatusBaseMergeDiscarded
					discardedHead = discarded
				} else {
					strategy = externalSyncStrategyMerge
					status = externalSyncStatusMerged
				}
			}

			p.emitExternalSyncEvent(run, "external.sync.detected", map[string]any{
				"provider": "github",
				"old_head": L,
				"new_head": R,
				"strategy": strategy,
			})

			var N string
			switch strategy {
			case externalSyncStrategyFastForward:
				if err := wt.FastForwardTo(ctx, R); err != nil {
					outcome.ReasonCode = externalSyncReasonConflictFailed
					outcome.Reason = err.Error()
					return finishOutcome(), err
				}
				N = R
			case externalSyncStrategyDiscardBaseMerge:
				if err := wt.DiscardTo(ctx, R); err != nil {
					outcome.ReasonCode = externalSyncReasonConflictFailed
					outcome.Reason = err.Error()
					return finishOutcome(), err
				}
				N = R
			case externalSyncStrategyMerge:
				var mergeErr error
				N, mergeErr = p.applyExternalMerge(ctx, run, trace, wt, L, R, maxInt(externalSyncConflictAttemptsBase, len(seen)))
				if mergeErr != nil {
					if run.ExternalSync != nil {
						outcome.ReasonCode = run.ExternalSync.ReasonCode
						outcome.Reason = run.ExternalSync.Reason
						outcome.Strategy = run.ExternalSync.Strategy
					}
					return finishOutcome(), mergeErr
				}
			}

			analysis, analysisErr := p.analyzeExternalCommits(ctx, run, wt, trace, L, N, R, strategy)
			if analysisErr != nil {
				if errors.Is(analysisErr, ErrDeliveryPending) && run.ExternalSync != nil {
					outcome.ReasonCode = run.ExternalSync.ReasonCode
					outcome.Reason = run.ExternalSync.Reason
					outcome.Strategy = run.ExternalSync.Strategy
					return finishOutcome(), analysisErr
				}
				resetErr := p.abortExternalMerge(ctx, wt, L)
				if resetErr != nil {
					reason := withExternalMergeResetError("falha na análise de commits externos: "+analysisErr.Error(), resetErr)
					st := p.externalSyncState(run)
					st.Status = externalSyncStatusPaused
					st.Strategy = strategy
					st.OldHead = L
					st.NewHead = N
					st.RemoteHead = R
					st.Decision = externalSyncDecisionConflict
					st.AnalysisMode = ""
					st.ReasonCode = externalSyncReasonAnalysisInvalid
					st.Reason = reason
					st.Summary = "análise inválida"
					st.Commits = nil
					st.Artifact = ""
					st.ConflictFiles = nil
					st.Files = nil
					st.TestsInvalidated = false
					st.Attempts = 0
					p.persistExternalSync(run)
					p.emitExternalSyncEvent(run, "external.sync.analysis.conflict", map[string]any{
						"provider":    "github",
						"strategy":    strategy,
						"old_head":    L,
						"new_head":    N,
						"remote_head": R,
						"decision":    externalSyncDecisionConflict,
						"reason_code": externalSyncReasonAnalysisInvalid,
						"reason":      reason,
					})
					outcome.ReasonCode = externalSyncReasonAnalysisInvalid
					outcome.Reason = reason
					outcome.Strategy = strategy
					return finishOutcome(), fmt.Errorf("%w: %s (%s)", ErrDeliveryPending, reason, externalSyncReasonAnalysisInvalid)
				}
				return finishOutcome(), analysisErr
			}

			st := p.externalSyncState(run)
			st.Status = status
			st.Strategy = strategy
			st.OldHead = L
			st.NewHead = N
			st.RemoteHead = R
			st.ReasonCode = ""
			st.Reason = ""
			st.Decision = ""
			st.AnalysisMode = ""
			st.Summary = ""
			st.Commits = nil
			st.Artifact = ""
			if analysis != nil {
				st.Decision = analysis.Decision
				st.AnalysisMode = analysis.AnalysisMode
				st.Summary = analysis.Summary
				st.Commits = cloneExternalSyncCommits(analysis.Commits)
				st.Artifact = analysis.ArtifactPath
				st.ReasonCode = analysis.ReasonCode
				st.Reason = analysis.Reason
			}
			st.Attempts = 0
			st.ConflictFiles = nil
			st.Files = nil
			st.TestsInvalidated = false

			switch strategy {
			case externalSyncStrategyFastForward:
				p.emitExternalSyncEvent(run, "external.sync.fast_forward", map[string]any{
					"provider": "github",
					"old_head": L,
					"new_head": R,
					"strategy": externalSyncStrategyFastForward,
				})
			case externalSyncStrategyDiscardBaseMerge:
				p.emitExternalSyncEvent(run, "external.sync.base_merge_discarded", map[string]any{
					"provider":       "github",
					"old_head":       L,
					"new_head":       R,
					"discarded_head": discardedHead,
					"strategy":       externalSyncStrategyDiscardBaseMerge,
				})
			case externalSyncStrategyMerge:
				p.emitExternalSyncEvent(run, "external.sync.merged", map[string]any{
					"provider": "github",
					"old_head": L,
					"new_head": N,
					"strategy": externalSyncStrategyMerge,
				})
			}

			if err := p.postAbsorb(ctx, run, wt, L, N, R, strategy, status, analysis, trace); err != nil {
				return finishOutcome(), err
			}
			absorbedAny = true
			didWork = true
			outcome.Strategy = strategy

			hadInvalidated := run.ExternalSync != nil && run.ExternalSync.TestsInvalidated
			if err := p.ensureFreshTestsAfterAbsorption(ctx, run, trace); err != nil {
				if run.ExternalSync != nil {
					outcome.ReasonCode = run.ExternalSync.ReasonCode
					outcome.Reason = run.ExternalSync.Reason
					outcome.Strategy = run.ExternalSync.Strategy
				}
				return finishOutcome(), err
			}
			if hadInvalidated {
				didWork = true
			}
			continue
		}

		// equal ou local à frente: nenhuma absorção/eventos external.sync.*.
		if run.ExternalSync != nil && run.ExternalSync.TestsInvalidated {
			if err := p.ensureFreshTestsAfterAbsorption(withSuppressedExternalSyncTestsEvent(ctx), run, trace); err != nil {
				if run.ExternalSync != nil {
					outcome.ReasonCode = run.ExternalSync.ReasonCode
					outcome.Reason = run.ExternalSync.Reason
					outcome.Strategy = run.ExternalSync.Strategy
				}
				return finishOutcome(), err
			}
			didWork = true
		}

		if isPendingPublication(run, L, class) {
			retry, err := p.publishPendingExternalHead(ctx, run, wt, L, R, class)
			if err != nil {
				if run.ExternalSync != nil {
					outcome.ReasonCode = run.ExternalSync.ReasonCode
					outcome.Reason = run.ExternalSync.Reason
				}
				return finishOutcome(), err
			}
			if retry {
				continue
			}
			publishedAny = true
			didWork = true
			continue
		}

		if !didWork {
			if run.ExternalSync == nil {
				st := p.externalSyncState(run)
				st.Status = externalSyncStatusUpToDate
				st.Strategy = externalSyncStrategyNone
				st.ReasonCode = ""
				st.Reason = ""
				st.ConflictFiles = nil
				st.Attempts = 0
				p.persistExternalSync(run)
			} else {
				st := run.ExternalSync
				switch st.Status {
				case externalSyncStatusUpToDate, externalSyncStatusFailed, externalSyncStatusPaused, externalSyncStatusDeferred:
					// não sobrescreve estado bloqueado/atual
				default:
					if !st.TestsInvalidated {
						st.Status = externalSyncStatusUpToDate
						st.Strategy = externalSyncStrategyNone
						st.ReasonCode = ""
						st.Reason = ""
						restoreExternalSyncBaseOnlyReason(st)
						st.ConflictFiles = nil
						st.Attempts = 0
						st.UpdatedAt = time.Now().UTC()
						p.persistExternalSync(run)
					}
				}
			}
		}
		return finishOutcome(), nil
	}
}

func fetchAndResolveExternalHead(ctx context.Context, wt *worktree.Worktree, remote, branch string) (string, bool, error) {
	if wt == nil {
		return "", false, nil
	}
	repo := strings.TrimSpace(wt.Repo)
	if repo == "" {
		repo = wt.Path
	}
	url, ok, err := worktree.RemoteURL(ctx, repo, remote)
	if err != nil {
		return "", false, err
	}
	if !ok || strings.TrimSpace(url) == "" {
		return "", false, nil
	}
	if err := wt.Fetch(ctx, remote, branch); err != nil {
		head, rerr := wt.RemoteHead(ctx, remote, branch)
		if rerr == nil && strings.TrimSpace(head) == "" {
			return "", false, nil
		}
		return "", false, fmt.Errorf("fetch da branch externa %s/%s: %w", remote, branch, err)
	}
	ref := "refs/remotes/" + remote + "/" + branch
	if sha, err := wt.RevParse(ctx, ref); err == nil && strings.TrimSpace(sha) != "" {
		return strings.TrimSpace(sha), true, nil
	}
	head, err := wt.RemoteHead(ctx, remote, branch)
	if err != nil {
		return "", false, err
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return "", false, nil
	}
	return head, true, nil
}

func classifyExternalHead(ctx context.Context, wt *worktree.Worktree, local, remote string) (externalHeadClass, error) {
	if strings.EqualFold(local, remote) {
		return externalHeadEqual, nil
	}
	remoteInLocal, err := wt.IsAncestor(ctx, remote, local)
	if err != nil {
		return externalHeadEqual, err
	}
	if remoteInLocal {
		return externalHeadLocalAhead, nil
	}
	localInRemote, err := wt.IsAncestor(ctx, local, remote)
	if err != nil {
		return externalHeadEqual, err
	}
	if localInRemote {
		return externalHeadRemoteAhead, nil
	}
	return externalHeadDiverged, nil
}

func isPendingPublication(run *RunState, localHead string, class externalHeadClass) bool {
	if run == nil || run.ExternalSync == nil {
		return false
	}
	st := run.ExternalSync
	if isExternalSyncAnalysisPaused(st) {
		return false
	}
	if strings.TrimSpace(st.NewHead) == "" {
		return false
	}
	if !strings.EqualFold(st.NewHead, localHead) {
		return false
	}
	if strings.TrimSpace(st.RemoteHead) != "" {
		return !strings.EqualFold(st.RemoteHead, localHead)
	}
	return class == externalHeadLocalAhead
}

func (p *Pipeline) publishPendingExternalHead(ctx context.Context, run *RunState, wt *worktree.Worktree, localHead, remoteHead string, class externalHeadClass) (bool, error) {
	st := run.ExternalSync
	if st == nil {
		return false, nil
	}
	if isExternalSyncAnalysisPaused(st) {
		reason := strings.TrimSpace(st.Reason)
		if reason == "" {
			reason = strings.TrimSpace(st.ReasonCode)
		}
		if reason == "" {
			reason = "absorção de commits externos pausada para decisão humana"
		}
		return false, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	N := strings.TrimSpace(st.NewHead)
	if N == "" {
		N = localHead
	}
	if err := p.checkPushPins(ctx, run, wt, baseBranch(ctx, run)); err != nil {
		reason := fmt.Sprintf("push do head absorvido bloqueado: %v", err)
		st.ReasonCode = externalSyncReasonConflictFailed
		st.Reason = reason
		p.persistExternalSync(run)
		return false, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	if err := wt.Push(ctx); err != nil {
		remote := remoteEfetivo(run)
		newR, found, ferr := fetchAndResolveExternalHead(ctx, wt, remote, run.Branch)
		if ferr == nil && found && !strings.EqualFold(newR, remoteHead) {
			return true, nil
		}
		reason := fmt.Sprintf("publicação do head absorvido falhou: %v", err)
		return false, fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	p.setPushedHead(ctx, run, N)
	st.RemoteHead = N
	st.ReasonCode = ""
	st.Reason = ""
	restoreExternalSyncBaseOnlyReason(st)
	st.TestsInvalidated = false
	st.Status = externalStatusFromStrategy(st.Strategy)
	st.UpdatedAt = time.Now().UTC()
	p.persistExternalSync(run)
	return false, nil
}

func (p *Pipeline) pauseExternalSync(run *RunState, oldHead, newHead string, conflicts []string, reasonCode, reason string, attempts int) {
	st := p.externalSyncState(run)
	st.Status = externalSyncStatusPaused
	st.Strategy = externalSyncStrategyMerge
	st.ReasonCode = reasonCode
	st.Reason = reason
	st.Decision = ""
	st.AnalysisMode = ""
	st.Summary = ""
	st.Commits = nil
	st.Artifact = ""
	st.OldHead = oldHead
	st.NewHead = newHead
	st.RemoteHead = newHead
	st.Attempts = attempts
	if len(conflicts) > 0 {
		st.ConflictFiles = append([]string(nil), conflicts...)
	} else {
		st.ConflictFiles = nil
	}
	st.Files = nil
	st.TestsInvalidated = false
	p.persistExternalSync(run)
	p.emitExternalSyncEvent(run, "external.sync.paused", map[string]any{
		"provider":    "github",
		"old_head":    oldHead,
		"new_head":    newHead,
		"strategy":    externalSyncStrategyMerge,
		"reason_code": reasonCode,
		"reason":      reason,
		"attempts":    attempts,
	})
}

// abortExternalMerge aborta o merge da absorção e restaura oldHead,
// propagando eventual falha do reset em vez de ignorá-la.
func (p *Pipeline) abortExternalMerge(ctx context.Context, wt *worktree.Worktree, oldHead string) error {
	if err := wt.AbortMergeAndReset(context.WithoutCancel(ctx), oldHead); err != nil {
		if p.Log != nil {
			p.Log.Warn("falha ao abortar merge da absorção e restaurar HEAD", "error", err)
		}
		return err
	}
	return nil
}

func withExternalMergeResetError(reason string, resetErr error) string {
	if resetErr == nil {
		return reason
	}
	return reason + "; falha ao abortar/resetar merge para oldHead: " + resetErr.Error()
}

func (p *Pipeline) applyExternalMerge(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, oldHead, remoteHead string, attempts int) (string, error) {
	baseRef := baseBranch(ctx, run)
	baseSHA, _ := wt.ResolveBase(ctx, baseRef)
	conflicts, err := wt.MergeNoCommit(ctx, remoteHead)
	if err != nil && len(conflicts) == 0 {
		resetErr := p.abortExternalMerge(ctx, wt, oldHead)
		reason := withExternalMergeResetError(fmt.Sprintf("merge do head externo falhou: %v", err), resetErr)
		p.pauseExternalSync(run, oldHead, remoteHead, nil, externalSyncReasonConflictFailed, reason, attempts)
		return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
	}
	if len(conflicts) > 0 {
		for _, file := range conflicts {
			if protectedConflictPath(file) {
				resetErr := p.abortExternalMerge(ctx, wt, oldHead)
				reason := withExternalMergeResetError("conflito em arquivo protegido na absorção de commit externo: "+file, resetErr)
				p.pauseExternalSync(run, oldHead, remoteHead, conflicts, externalSyncReasonProtected, reason, attempts)
				return "", fmt.Errorf("%w: %s (protected_conflict)", ErrDeliveryPending, reason)
			}
		}
		maxRounds := p.Cfg.Delivery.ConflictMaxRounds
		if maxRounds <= 0 {
			maxRounds = externalSyncDefaultConflictRounds
		}
		if maxRounds < 1 {
			resetErr := p.abortExternalMerge(ctx, wt, oldHead)
			reason := withExternalMergeResetError("conflito na absorção sem rodadas de resolução permitidas", resetErr)
			p.pauseExternalSync(run, oldHead, remoteHead, conflicts, externalSyncReasonConflictFailed, reason, attempts)
			return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
		}
		state := &ConflictState{
			Attempts:   externalSyncConflictAttemptsBase,
			BaseRef:    baseRef,
			BaseCommit: baseSHA,
			Files:      append([]string(nil), conflicts...),
		}
		onFail := func(failErr error) (bool, error) {
			reason := "falha ao resolver conflito na absorção de commit externo: " + failErr.Error()
			p.pauseExternalSync(run, oldHead, remoteHead, conflicts, externalSyncReasonConflictFailed, reason, attempts)
			return false, fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
		}
		handled, resolveErr := p.resolveConflictWithEngine(ctx, run, trace, wt, baseRef, oldHead, conflicts, state, 0, onFail)
		if errors.Is(resolveErr, ErrPauseRequested) {
			reason := "absorção de commit externo interrompida por pausa durante resolução de conflito"
			p.pauseExternalSync(run, oldHead, remoteHead, conflicts, externalSyncReasonConflictFailed, reason, attempts)
			return "", resolveErr
		}
		if resolveErr != nil {
			return "", resolveErr
		}
		if !handled {
			resetErr := p.abortExternalMerge(ctx, wt, oldHead)
			reason := withExternalMergeResetError("conflito na absorção não foi resolvido", resetErr)
			p.pauseExternalSync(run, oldHead, remoteHead, conflicts, externalSyncReasonConflictFailed, reason, attempts)
			return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
		}
	} else {
		if err := wt.AlignSubmodules(ctx); err != nil {
			resetErr := p.abortExternalMerge(ctx, wt, oldHead)
			reason := withExternalMergeResetError("alinhando submódulos na absorção de commit externo: "+err.Error(), resetErr)
			p.pauseExternalSync(run, oldHead, remoteHead, nil, externalSyncReasonConflictFailed, reason, attempts)
			return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
		}
		merging, merr := wt.HasMergeHead(ctx)
		if merr != nil {
			resetErr := p.abortExternalMerge(ctx, wt, oldHead)
			reason := withExternalMergeResetError("verificando merge da absorção de commit externo: "+merr.Error(), resetErr)
			p.pauseExternalSync(run, oldHead, remoteHead, nil, externalSyncReasonConflictFailed, reason, attempts)
			return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
		}
		if merging {
			if err := wt.CommitMerge(ctx); err != nil {
				resetErr := p.abortExternalMerge(ctx, wt, oldHead)
				reason := withExternalMergeResetError("commitando merge da absorção de commit externo: "+err.Error(), resetErr)
				p.pauseExternalSync(run, oldHead, remoteHead, nil, externalSyncReasonConflictFailed, reason, attempts)
				return "", fmt.Errorf("%w: %s (conflict_failed)", ErrDeliveryPending, reason)
			}
		}
	}
	newHead, err := wt.Head(ctx)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(newHead), nil
}

func (p *Pipeline) postAbsorb(ctx context.Context, run *RunState, wt *worktree.Worktree, oldHead, newHead, remoteHead, strategy, status string, analysis *externalSyncAnalysis, trace telemetry.Trace) error {
	files, err := wt.DiffNames(ctx, oldHead, newHead)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	st := p.externalSyncState(run)
	st.Status = status
	st.Strategy = strategy
	st.OldHead = oldHead
	st.NewHead = newHead
	st.RemoteHead = remoteHead
	st.ReasonCode = ""
	st.Reason = ""
	if analysis != nil {
		st.Decision = analysis.Decision
		st.AnalysisMode = analysis.AnalysisMode
		st.Summary = analysis.Summary
		st.Commits = cloneExternalSyncCommits(analysis.Commits)
		st.Artifact = analysis.ArtifactPath
		st.ReasonCode = analysis.ReasonCode
		st.Reason = analysis.Reason
	}
	st.ConflictFiles = nil
	st.Attempts = 0
	st.Files = append([]string(nil), files...)
	st.TestsInvalidated = false
	st.UpdatedAt = now

	ciFix := p.ciFixState(run)
	ciFix.LastHead = remoteHead
	ciFix.LastHeadSource = "absorbed"
	ciFix.UpdatedAt = now

	baseRef := baseBranch(ctx, run)
	if baseSHA, berr := wt.ResolveBase(ctx, baseRef); berr == nil && strings.TrimSpace(baseSHA) != "" {
		baseSHA = strings.TrimSpace(baseSHA)
		if ancestor, ierr := wt.IsAncestor(ctx, baseSHA, newHead); ierr == nil && ancestor {
			run.BaseCommit = baseSHA
		}
	} else if berr != nil && p.Log != nil {
		p.Log.Warn("falha ao resolver base após absorção externa", "error", berr)
	}
	wt.BaseCommit = run.BaseCommit
	// A detecção usa o head externo (remoteHead), não o HEAD local já absorvido:
	// em estratégias como merge, newHead pode conter a base apenas pelo histórico
	// local (ex.: merge não publicado de uma resolução que falhou), sem que o
	// commit externo contenha a base conflitante.
	p.maybeResetConflictForExternalHead(ctx, run, wt, remoteHead)

	if _, err := p.snapshotDiff(run); err != nil {
		return err
	}
	if len(files) > 0 && run.Delivery != nil {
		run.Delivery.ReviewDiffHash = ""
		run.Delivery.ReviewMain = ""
	}
	if len(files) > 0 {
		_ = os.Remove(p.workArtifact(run, "test.log"))
		_ = os.Remove(filepath.Join(p.runDir(run), "test.log"))
		if run.Artifacts != nil {
			delete(run.Artifacts, "test.log")
		}
		if stage := run.stage("test"); stage != nil {
			stage.Status = "pending"
			stage.Error = ""
			stage.EndedAt = time.Time{}
		}
		st.TestsInvalidated = true
		st.Files = append([]string(nil), files...)
		appendEvent(p.runDir(run), "tests.invalidated", map[string]any{
			"reason": "external_sync",
			"head":   newHead,
			"files":  append([]string(nil), files...),
		})
		removed, kept, ierr := p.invalidateReviewCheckpointsAfterAbsorption(run, files)
		if ierr != nil && p.Log != nil {
			p.Log.Warn("falha ao invalidar checkpoints de revisão", "error", ierr)
		}
		appendEvent(p.runDir(run), "review.checkpoints.invalidated", map[string]any{
			"files":   append([]string(nil), files...),
			"removed": removed,
			"kept":    kept,
		})
	}
	p.persistExternalSync(run)
	return nil
}

type externalSyncTestsEventKey struct{}

func withSuppressedExternalSyncTestsEvent(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, externalSyncTestsEventKey{}, true)
}

// ensureFreshTestsAfterAbsorption é o rerun único de testes invalidados por
// absorção de commits externos. Deve ser chamado em toda entrada antes de
// push/Ready/auto-merge/merge.
func (p *Pipeline) ensureFreshTestsAfterAbsorption(ctx context.Context, run *RunState, trace telemetry.Trace) error {
	if run == nil || run.ExternalSync == nil || !run.ExternalSync.TestsInvalidated {
		return nil
	}
	trace = ensureNonNilTrace(trace, run)
	ok, _, failure, err := p.runValidation(ctx, run, trace)
	st := p.externalSyncState(run)
	now := time.Now().UTC()
	if err != nil {
		reason := "erro ao executar testes após absorção de commits externos: " + err.Error()
		if failure == "lint" {
			reason = "erro ao executar lint após absorção de commits externos: " + err.Error()
		}
		st.Status = externalSyncStatusFailed
		st.ReasonCode = externalSyncReasonTestsFailed
		st.Reason = reason
		st.TestsInvalidated = true
		st.UpdatedAt = now
		if stage := run.stage("test"); stage != nil {
			stage.Status = "pending"
			stage.Error = reason
			stage.EndedAt = time.Time{}
		}
		p.persistExternalSync(run)
		return err
	}
	if !ok {
		reason := "testes falharam após absorção de commits externos"
		if failure == "lint" {
			reason = "lint local falhou após absorção de commits externos"
		}
		st.Status = externalSyncStatusFailed
		st.ReasonCode = externalSyncReasonTestsFailed
		st.Reason = reason
		st.TestsInvalidated = true
		st.UpdatedAt = now
		if stage := run.stage("test"); stage != nil {
			stage.Status = "pending"
			stage.Error = reason
			stage.EndedAt = time.Time{}
		}
		p.persistExternalSync(run)
		if ctx == nil || ctx.Value(externalSyncTestsEventKey{}) == nil {
			p.emitExternalSyncEvent(run, "external.sync.tests_failed", map[string]any{
				"provider":    "github",
				"old_head":    st.OldHead,
				"new_head":    st.NewHead,
				"strategy":    st.Strategy,
				"reason_code": externalSyncReasonTestsFailed,
				"reason":      reason,
				"files":       append([]string(nil), st.Files...),
			})
		}
		return fmt.Errorf("%w: %s (tests_failed)", ErrDeliveryPending, reason)
	}
	if stage := run.stage("test"); stage != nil {
		stage.Status = "done"
		stage.Error = ""
		stage.EndedAt = now
	}
	st.TestsInvalidated = false
	st.ReasonCode = ""
	st.Reason = ""
	restoreExternalSyncBaseOnlyReason(st)
	if st.Status == externalSyncStatusFailed {
		st.Status = externalStatusFromStrategy(st.Strategy)
	}
	st.UpdatedAt = now
	p.persistExternalSync(run)
	return nil
}

func restoreExternalSyncBaseOnlyReason(st *ExternalSyncState) {
	if st == nil || st.AnalysisMode != externalSyncAnalysisModeBaseOnly {
		return
	}
	st.ReasonCode = externalSyncReasonBaseOnly
	st.Reason = externalSyncBaseOnlyReasonText
}

func (p *Pipeline) pendingForExternalOutcome(outcome externalSyncOutcome, err error) error {
	if err != nil {
		return err
	}
	code := strings.TrimSpace(outcome.ReasonCode)
	reason := strings.TrimSpace(outcome.Reason)
	if code == "" && outcome.Deferred {
		code = externalSyncReasonDirtyWorktree
	}
	if reason == "" {
		reason = code
	}
	if reason == "" {
		reason = "entrega pendente"
	}
	if code != "" && !strings.Contains(reason, code) {
		reason = reason + " (" + code + ")"
	}
	return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}

// prContainsBase avalia a contenção da base contra o head remoto real do PR
// (status.HeadRefOid), nunca contra o HEAD local ainda não publicado.
func (p *Pipeline) prContainsBase(ctx context.Context, run *RunState, status prStatus, baseSHA string) bool {
	if run == nil {
		return false
	}
	if strings.TrimSpace(baseSHA) == "" {
		baseSHA = strings.TrimSpace(status.BaseRefOid)
	}
	if strings.TrimSpace(run.Worktree) == "" {
		return false
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		return false
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	if strings.TrimSpace(baseSHA) == "" {
		baseRef := baseBranch(ctx, run)
		if resolved, err := wt.ResolveBase(ctx, baseRef); err == nil {
			baseSHA = strings.TrimSpace(resolved)
		}
	}
	head := strings.TrimSpace(status.HeadRefOid)
	if strings.TrimSpace(baseSHA) == "" || head == "" {
		return false
	}
	ancestor, err := wt.IsAncestor(ctx, baseSHA, head)
	return err == nil && ancestor
}

// statusChecksStaleForHead detecta checks cujo HeadSHA aponta para outro head
// quando nenhum check tem HeadSHA do head atual. Checks sem HeadSHA são
// considerados pertencentes ao head do status (compatibilidade com stubs).
func (p *Pipeline) statusChecksStaleForHead(status prStatus, head string) bool {
	head = strings.TrimSpace(head)
	if head == "" || len(status.StatusChecks) == 0 {
		return false
	}
	seenOther := false
	for _, check := range status.StatusChecks {
		sha := strings.TrimSpace(check.HeadSHA)
		if sha == "" {
			continue
		}
		if strings.EqualFold(sha, head) {
			return false
		}
		seenOther = true
	}
	return seenOther
}

func (p *Pipeline) worktreeHead(ctx context.Context, run *RunState) string {
	if run == nil || strings.TrimSpace(run.Worktree) == "" {
		return ""
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		return ""
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	head, err := wt.Head(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(head)
}

func (p *Pipeline) externalSyncHeadContains(ctx context.Context, run *RunState, ancestor, descendant string) bool {
	ancestor = strings.TrimSpace(ancestor)
	descendant = strings.TrimSpace(descendant)
	if ancestor == "" || descendant == "" {
		return false
	}
	if strings.EqualFold(ancestor, descendant) {
		return true
	}
	if run == nil || strings.TrimSpace(run.Repo) == "" {
		return false
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	ok, err := wt.IsAncestor(ctx, ancestor, descendant)
	return err == nil && ok
}

// ensurePublishedHeadForMerge bloqueia auto-merge/merge quando há estado de
// absorção com testes invalidados, publicação pendente ou status do provider
// que ainda não reflete o head absorvido. Quando o head absorvido já foi
// publicado e um commit posterior do próprio AIW avançou/publicou o head
// local, o NewHead histórico deixa de ser comparado com o status atual.
func (p *Pipeline) ensurePublishedHeadForMerge(ctx context.Context, run *RunState, status prStatus) error {
	if run == nil || run.ExternalSync == nil {
		return nil
	}
	st := run.ExternalSync
	if st.TestsInvalidated {
		reason := strings.TrimSpace(st.Reason)
		if reason == "" {
			reason = "testes invalidados aguardando rerun antes do merge"
		}
		if !strings.Contains(reason, externalSyncReasonTestsFailed) {
			reason += " (tests_failed)"
		}
		return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	switch st.Status {
	case externalSyncStatusUpToDate:
		return nil
	case externalSyncStatusPaused, externalSyncStatusDeferred, externalSyncStatusFailed:
		reason := strings.TrimSpace(st.Reason)
		if reason == "" {
			reason = strings.TrimSpace(st.ReasonCode)
		}
		if reason == "" {
			reason = "absorção de commits externos pendente"
		}
		if code := strings.TrimSpace(st.ReasonCode); code != "" && !strings.Contains(reason, code) {
			reason += " (" + code + ")"
		}
		return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
	}
	newHead := strings.TrimSpace(st.NewHead)
	if newHead == "" {
		return nil
	}
	if strings.TrimSpace(st.RemoteHead) != "" && !strings.EqualFold(st.RemoteHead, newHead) {
		return fmt.Errorf("%w: head absorvido %s ainda não publicado no remoto (%s)", ErrDeliveryPending, st.NewHead, st.RemoteHead)
	}
	if localHead := p.worktreeHead(ctx, run); localHead != "" && !strings.EqualFold(localHead, newHead) &&
		p.externalSyncHeadContains(ctx, run, newHead, localHead) {
		// O head absorvido já foi incorporado/publicado e o AIW avançou o head
		// local (CI fix/review/deliver); não bloquear comparando com o NewHead
		// histórico.
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(status.HeadRefOid), newHead) {
		return fmt.Errorf("%w: status do PR (%s) ainda não reflete o head absorvido %s", ErrDeliveryPending, strings.TrimSpace(status.HeadRefOid), newHead)
	}
	if p.statusChecksStaleForHead(status, newHead) {
		return fmt.Errorf("%w: checks ainda apontam para head diferente de %s", ErrDeliveryPending, newHead)
	}
	return nil
}
