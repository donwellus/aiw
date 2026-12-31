package pipeline

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func (p *Pipeline) reconcileHead(ctx context.Context, run *RunState, status prStatus, seen map[string]bool) (bool, error) {
	if run == nil {
		return false, nil
	}
	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		return false, nil
	}
	newHead := strings.TrimSpace(status.HeadRefOid)
	state := p.ciFixState(run)
	if strings.TrimSpace(state.LastHead) == "" {
		if newHead == "" {
			return false, nil
		}
		state.LastHead = newHead
		state.LastHeadSource = "observed"
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		p.emitCIAudit(run, "ci.head.observed", map[string]any{"head": newHead, "provider": "github"})
		return false, nil
	}
	if newHead == "" || strings.EqualFold(newHead, state.LastHead) {
		return false, nil
	}
	if state.LastHeadSource == "absorbed" {
		if _, err := os.Stat(run.Worktree); err == nil {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if localHead, headErr := wt.Head(ctx); headErr == nil && strings.TrimSpace(localHead) != "" {
				if ancestor, ancErr := wt.IsAncestor(ctx, newHead, strings.TrimSpace(localHead)); ancErr == nil && ancestor {
					return false, nil
				}
			}
		}
	}
	if state.LastHeadSource == "pushed" {
		if _, err := os.Stat(run.Worktree); err == nil {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if ancestor, err := wt.IsAncestor(ctx, newHead, state.LastHead); err == nil && ancestor {
				return false, nil
			}
		}
	}
	old := state.LastHead
	state.LastHead = newHead
	state.LastHeadSource = "external"
	state.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))
	if seen != nil {
		seen[newHead] = true
		if len(seen) > 5 {
			return false, p.pauseHeadReconcileLimit(run, newHead)
		}
	}
	p.emitCIAudit(run, "ci.head.external", map[string]any{
		"old_head": old,
		"new_head": newHead,
		"source":   "external",
		"provider": "github",
	})
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	p.maybeResetConflictForExternalHead(ctx, run, wt, newHead)
	return true, nil
}

func (p *Pipeline) setPushedHead(ctx context.Context, run *RunState, head string) {
	if run == nil {
		return
	}
	head = strings.TrimSpace(head)
	if head == "" {
		if _, err := os.Stat(run.Worktree); err == nil {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if resolved, err := wt.Head(ctx); err == nil {
				head = strings.TrimSpace(resolved)
			}
		}
	}
	if head == "" {
		return
	}
	state := p.ciFixState(run)
	state.LastHead = head
	state.LastHeadSource = "pushed"
	state.UpdatedAt = time.Now().UTC()
	if ext := run.ExternalSync; ext != nil && !ext.TestsInvalidated {
		oldNew := strings.TrimSpace(ext.NewHead)
		remote := strings.TrimSpace(ext.RemoteHead)
		if oldNew != "" && !strings.EqualFold(oldNew, head) &&
			(remote == "" || strings.EqualFold(remote, oldNew)) &&
			p.externalSyncHeadContains(ctx, run, oldNew, head) {
			ext.Status = externalSyncStatusUpToDate
			ext.Strategy = externalSyncStrategyNone
			ext.OldHead = ""
			ext.NewHead = ""
			ext.RemoteHead = ""
			ext.ReasonCode = ""
			ext.Reason = ""
			ext.Files = nil
			ext.ConflictFiles = nil
			ext.Attempts = 0
			ext.UpdatedAt = time.Now().UTC()
		}
	}
	p.save(run, p.runDir(run))
	p.emitCIAudit(run, "ci.head.pushed", map[string]any{"head": head, "provider": "github"})
}

func (p *Pipeline) applyResumePolicy(ctx context.Context, run *RunState, status prStatus, trace telemetry.Trace) (bool, error) {
	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		return false, nil
	}
	if !p.Cfg.Delivery.RequireCIEnabled() {
		p.emitCIAudit(run, "ci.freshness", map[string]any{"state": string(FreshnessFresh), "reason": "require_ci_disabled", "provider": "github"})
		return false, nil
	}
	result, err := p.checkProvider().Freshness(ctx, run, status)
	if err != nil {
		p.emitCIAudit(run, "ci.freshness", map[string]any{"state": "unknown", "reason": err.Error(), "provider": "github"})
		return false, nil
	}
	meta := map[string]any{
		"state":    string(result.State),
		"reason":   result.Reason,
		"provider": "github",
		"head":     result.CurrentHead,
		"base":     result.CurrentBase,
	}
	p.emitCIAudit(run, "ci.freshness", meta)

	policy := p.Cfg.Delivery.ResumePolicyValue()
	state := p.ciFixState(run)
	switch result.State {
	case FreshnessFresh, FreshnessInProgress:
		return false, nil
	case FreshnessRealFailure:
		return false, nil
	case FreshnessStale:
		if p.prContainsBase(ctx, run, status, "") {
			return false, nil
		}
		if policy != "refresh" {
			return false, nil
		}
		if p.baseUpdateGoverns(run) && freshnessBaseStale(result) {
			return false, nil
		}
		sha := firstNonEmpty(result.CurrentHead, status.HeadRefOid)
		if sha != "" && strings.TrimSpace(state.LastRefreshSHA) == sha {
			return false, p.pauseRefreshExhausted(run, sha)
		}
		action, err := p.checkProvider().Refresh(ctx, run, status, sha)
		if err != nil {
			return false, p.pauseRefreshFailure(run, sha, action.Kind, err)
		}
		if action.Kind == "skip" {
			if action.Reason == "base_already_in_branch" {
				return false, nil
			}
			return false, p.pauseRefreshExhausted(run, sha)
		}
		if action.Reason == "update-branch" {
			p.markBaseIncorporated(run, status)
		}
		return true, nil
	case FreshnessTransient:
		if policy != "rerun" {
			return false, nil
		}
		check, ok := p.firstTransientCheck(status, result)
		if !ok {
			p.emitCIAudit(run, "ci.rerun.skipped", map[string]any{"sha": result.CurrentHead, "reason": "no_provider_run", "provider": "github"})
			return false, nil
		}
		sha := firstNonEmpty(result.CurrentHead, status.HeadRefOid)
		if sha != "" && strings.TrimSpace(state.LastRerunSHA) == sha {
			return false, nil
		}
		action, err := p.checkProvider().Rerun(ctx, run, check, sha)
		if err != nil {
			return false, p.pauseRefreshFailure(run, sha, "rerun", err)
		}
		if action.Kind == "skip" {
			return false, nil
		}
		return true, nil
	}
	return false, nil
}

func freshnessBaseStale(result FreshnessResult) bool {
	if result.BaseAhead || result.BaseUnverifiable || result.Cause == "stale_base" {
		return true
	}
	if strings.Contains(strings.ToLower(result.Reason), "base avançou") {
		return true
	}
	for _, check := range result.Checks {
		if check.Cause == "stale_base" || strings.Contains(strings.ToLower(check.Reason), "base avançou") {
			return true
		}
	}
	if result.HeadStale || result.Cause == "stale_head" {
		return false
	}
	// Classificação conservadora de providers/fakes legados que só informam
	// CurrentBase/BranchBase.
	return result.CurrentBase != "" && result.BranchBase != "" && !strings.EqualFold(result.CurrentBase, result.BranchBase)
}

func (p *Pipeline) firstTransientCheck(status prStatus, result FreshnessResult) (prCheck, bool) {
	for _, checkFreshness := range result.Checks {
		if checkFreshness.State != FreshnessTransient {
			continue
		}
		if !p.ciFixCheckAllowed(checkFreshness.Name) {
			continue
		}
		if check, ok := findStatusCheck(status, checkFreshness.Name); ok {
			return check, true
		}
	}
	return prCheck{}, false
}

func (p *Pipeline) markBaseIncorporated(run *RunState, status prStatus) {
	if run == nil {
		return
	}
	base := strings.TrimSpace(status.BaseRefOid)
	if base == "" {
		return
	}
	if strings.EqualFold(strings.TrimSpace(run.BaseCommit), base) {
		return
	}
	run.BaseCommit = base
	p.save(run, p.runDir(run))
}

func (p *Pipeline) pauseRefreshExhausted(run *RunState, sha string) error {
	reason := fmt.Sprintf("CI continua stale após refresh para o SHA %s", sha)
	return p.pauseDeliveryAudit(run, "ci.refresh.exhausted", map[string]any{"sha": sha, "provider": "github"}, reason)
}

func (p *Pipeline) pauseRefreshFailure(run *RunState, sha, kind string, err error) error {
	reason := "refresh de CI falhou"
	if strings.TrimSpace(kind) != "" {
		reason = fmt.Sprintf("refresh de CI (%s) falhou: %v", kind, err)
	} else if err != nil {
		reason = "refresh de CI falhou: " + err.Error()
	}
	return p.pauseDeliveryAudit(run, "ci.refresh.failed", map[string]any{"sha": sha, "kind": kind, "provider": "github"}, reason)
}

func (p *Pipeline) pauseHeadSync(ctx context.Context, run *RunState, localHead, prHead string) error {
	reason := fmt.Sprintf("head do PR não convergiu para o HEAD local (local=%s, pr=%s)", localHead, prHead)
	return p.pauseDeliveryAudit(run, "ci.head.sync_timeout", map[string]any{
		"local_head": localHead,
		"head":       prHead,
		"provider":   "github",
		"reason":     "head_sync_timeout",
	}, reason)
}

func (p *Pipeline) pauseHeadReconcileLimit(run *RunState, head string) error {
	reason := "limite de 5 reconciliações de head do PR por ciclo excedido"
	return p.pauseDeliveryAudit(run, "ci.head.reconcile_limit", map[string]any{"head": head, "provider": "github"}, reason)
}

func (p *Pipeline) pauseDeliveryAudit(run *RunState, event string, meta map[string]any, reason string) error {
	state := p.ciFixState(run)
	state.LastError = reason
	state.UpdatedAt = time.Now().UTC()
	builder := strings.Builder{}
	builder.WriteString("# Entrega bloqueada\n\n")
	builder.WriteString(reason)
	builder.WriteString("\n")
	p.writeWork(run, "ci-blockers.md", builder.String())
	state.BlockersPath = p.workArtifact(run, "ci-blockers.md")
	p.save(run, p.runDir(run))
	p.mirror(run)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["reason"] = reason
	p.emitCIAudit(run, event, meta)
	return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}

func (p *Pipeline) ensureBaseInBranch(ctx context.Context, run *RunState, wt *worktree.Worktree, trace telemetry.Trace, args ...any) error {
	opts := Options{}
	budget := 0.0
	if len(args) > 0 {
		if value, ok := args[0].(Options); ok {
			opts = value
		}
	}
	if len(args) > 1 {
		if value, ok := args[1].(float64); ok {
			budget = value
		}
	}
	if wt != nil {
		wt.Remote = remoteEfetivo(run)
	}
	synced := false
	var earlyStatus prStatus
	haveEarlyStatus := false
	if opts.SyncBase && !p.baseUpdateBlocksLegacyBaseSync(run) {
		baseRef := baseBranch(ctx, run)
		if behind, _, err := wt.BaseBehind(ctx, baseRef); err == nil && behind {
			skipSync := false
			if p.prExists(run) {
				p.ensurePRURL(run)
				if strings.TrimSpace(run.PRURL) != "" && p.deliveryModeOf(run) == DeliveryModePR {
					if status, serr := p.checkProvider().Checks(ctx, run); serr == nil {
						earlyStatus = status
						haveEarlyStatus = true
						if p.prContainsBase(ctx, run, status, "") {
							skipSync = true
						}
					}
				}
			}
			if !skipSync {
				if err := p.syncBaseWorktree(ctx, run, trace, opts, budget, true); err != nil {
					return err
				}
				synced = true
			}
		}
	}
	if !p.prExists(run) {
		return nil
	}
	p.ensurePRURL(run)
	if strings.TrimSpace(run.PRURL) == "" {
		return p.pauseDeliveryAudit(run, "delivery.pr_missing_url", map[string]any{"provider": "github"}, "PR registrado sem URL; reconcilie/adote o PR")
	}
	if p.deliveryModeOf(run) != DeliveryModePR {
		return nil
	}
	var status prStatus
	if haveEarlyStatus {
		status = earlyStatus
	} else {
		var err error
		status, err = p.checkProvider().Checks(ctx, run)
		if err != nil {
			return p.pauseRefreshFailure(run, "", "status", err)
		}
	}
	if strings.EqualFold(strings.TrimSpace(status.State), "MERGED") {
		p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": strings.TrimSpace(status.HeadRefOid), "reason": "pr_merged", "provider": "github"})
		return nil
	}
	state := p.ciFixState(run)
	localHead := ""
	worktreeExists := false
	if _, err := os.Stat(run.Worktree); err == nil {
		worktreeExists = true
		if head, err := wt.Head(ctx); err == nil {
			localHead = strings.TrimSpace(head)
		}
	}
	if localHead != "" && strings.TrimSpace(state.LastRefreshSHA) == localHead {
		p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": localHead, "reason": "already_refreshed", "provider": "github"})
		return nil
	}
	before := strings.TrimSpace(status.HeadRefOid)
	containsBase := p.prContainsBase(ctx, run, status, "")
	if !synced && worktreeExists && localHead != "" && strings.EqualFold(localHead, before) {
		if containsBase {
			p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": localHead, "reason": "base_already_in_branch", "provider": "github"})
		}
		return nil
	}

	pushed := false
	if worktreeExists {
		if changed, err := wt.Changed(ctx); err == nil && !changed {
			if remote := remoteEfetivo(run); remote != "" {
				if ahead, err := wt.BranchAheadOfRemote(ctx, remote, run.Branch); err == nil && ahead {
					if err := p.checkPushPins(ctx, run, wt, baseBranch(ctx, run)); err != nil {
						return p.pauseRefreshFailure(run, localHead, "push", err)
					}
					if err := wt.Push(ctx); err != nil {
						return p.pauseRefreshFailure(run, localHead, "push", err)
					}
					pushed = true
					now := time.Now().UTC()
					state.LastRefreshSHA = localHead
					state.LastRefreshAt = now
					state.LastRefreshKind = "push"
					state.LastHead = localHead
					state.LastHeadSource = "pushed"
					state.UpdatedAt = now
					p.save(run, p.runDir(run))
					appendEvent(p.runDir(run), "base.sync.pushed", map[string]any{"from": before, "to": localHead})
					p.emitCIAudit(run, "ci.head.pushed", map[string]any{"head": localHead, "provider": "github"})
				}
			}
		}
	}
	if !pushed {
		if containsBase {
			p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": firstNonEmpty(localHead, before), "reason": "base_already_in_branch", "provider": "github"})
			return nil
		}
		if p.baseUpdateBlocksLegacyBaseSync(run) {
			return nil
		}
		action, rerr := p.checkProvider().Refresh(ctx, run, status, before)
		if rerr != nil {
			return p.pauseRefreshFailure(run, before, "update-branch", rerr)
		}
		if action.Kind == "skip" {
			if action.Reason == "base_already_in_branch" {
				return nil
			}
			return nil
		}
		if action.Reason == "update-branch" {
			p.markBaseIncorporated(run, status)
			if wt != nil {
				wt.BaseCommit = run.BaseCommit
			}
		}
	}

	poll := p.Cfg.Delivery.CIPollInterval.Std()
	if poll <= 0 {
		poll = 10 * time.Second
	}
	timeout := p.Cfg.Delivery.CITimeout.Std()
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	for {
		current, err := p.checkProvider().Checks(ctx, run)
		if err != nil {
			return p.pauseRefreshFailure(run, localHead, "wait", err)
		}
		if pushed {
			if localHead != "" && strings.EqualFold(current.HeadRefOid, localHead) && hasCheckForHead(current, localHead) {
				return nil
			}
		} else {
			newHead := strings.TrimSpace(current.HeadRefOid)
			if newHead != "" && !strings.EqualFold(newHead, before) && hasCheckForHead(current, newHead) {
				state.LastHead = newHead
				state.LastHeadSource = "external"
				state.UpdatedAt = time.Now().UTC()
				p.save(run, p.runDir(run))
				p.emitCIAudit(run, "ci.head.external", map[string]any{"old_head": before, "new_head": newHead, "source": "external", "provider": "github"})
				return nil
			}
		}
		if time.Now().After(deadline) {
			return p.pauseHeadSync(ctx, run, localHead, before)
		}
		if err := p.waitPoll(ctx, p.runDir(run), poll); err != nil {
			return err
		}
	}
}
