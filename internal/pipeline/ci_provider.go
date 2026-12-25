package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/worktree"
)

// ErrRefreshUnavailable indica que nenhuma estratégia de refresh de CI pôde ser
// aplicada (sem push possível e sem PR aberto para update-branch).
var ErrRefreshUnavailable = errors.New("refresh de CI indisponível")

// CIProvider abstrai leitura, classificação e ações de CI sobre a entrega.
type CIProvider interface {
	Checks(ctx context.Context, run *RunState) (prStatus, error)
	Freshness(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error)
	Rerun(ctx context.Context, run *RunState, check prCheck, sha string) (ProviderAction, error)
	Refresh(ctx context.Context, run *RunState, status prStatus, sha string) (ProviderAction, error)
}

type FreshnessState string

const (
	FreshnessFresh       FreshnessState = "fresh"
	FreshnessInProgress  FreshnessState = "in_progress"
	FreshnessStale       FreshnessState = "stale"
	FreshnessTransient   FreshnessState = "transient"
	FreshnessRealFailure FreshnessState = "real_failure"
)

type FreshnessResult struct {
	State            FreshnessState
	Reason           string
	CurrentHead      string
	CurrentBase      string
	BranchBase       string
	Checks           []CheckFreshness
	HeadStale        bool
	BaseAhead        bool
	BaseUnverifiable bool
	Cause            string
}

type CheckFreshness struct {
	Name    string
	State   FreshnessState
	HeadSHA string
	Reason  string
	Cause   string
}

type ProviderAction struct {
	Kind          string
	Provider      string
	ProviderRunID string
	ProviderJobID string
	SHA           string
	Reason        string
}

func (p *Pipeline) checkProvider() CIProvider {
	if p.CheckProvider != nil {
		return p.CheckProvider
	}
	return &githubCIProvider{p: p}
}

type githubCIProvider struct {
	p *Pipeline
}

func (g *githubCIProvider) Checks(ctx context.Context, run *RunState) (prStatus, error) {
	status, err := g.p.readPRStatus(ctx, run.PRURL)
	if err != nil {
		return prStatus{}, err
	}
	g.enrich(ctx, run, &status)
	g.enrichAutoMerge(ctx, run, &status)
	if strings.TrimSpace(status.BaseRefOid) == "" {
		status.BaseRefOid = g.resolveBase(ctx, run, status)
	}
	return status, nil
}

// enrichAutoMerge consulta autoMergeRequest de forma best-effort e somente em
// delivery.merge: delegated. Versões de gh sem o campo ou falhas de rede não
// quebram a leitura principal de status; a decisão cai para o estado da run.
func (g *githubCIProvider) enrichAutoMerge(ctx context.Context, run *RunState, status *prStatus) {
	if status == nil || run == nil || strings.TrimSpace(run.PRURL) == "" {
		return
	}
	if !g.p.delegatedMerge() {
		return
	}
	data, err := runGH(ctx, "", "pr", "view", run.PRURL, "--json", "autoMergeRequest")
	if err != nil {
		if g.p.Log != nil {
			g.p.Log.Debug("autoMergeRequest indisponível", "pr_url", run.PRURL, "error", err)
		}
		return
	}
	var payload struct {
		AutoMergeRequest *prAutoMergeRequest `json:"autoMergeRequest"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || payload.AutoMergeRequest == nil {
		return
	}
	payload.AutoMergeRequest.MergeMethod = strings.ToLower(strings.TrimSpace(payload.AutoMergeRequest.MergeMethod))
	status.AutoMergeRequest = payload.AutoMergeRequest
}

func (g *githubCIProvider) enrich(ctx context.Context, run *RunState, status *prStatus) {
	if status == nil || strings.TrimSpace(status.HeadRefOid) == "" {
		return
	}
	owner, repo := parsePRRepo(run.PRURL)
	if owner == "" || repo == "" {
		return
	}
	var checkRuns map[string]map[string]any
	var statuses map[string]string
	loadedChecks := false
	loadedStatuses := false
	for i := range status.StatusChecks {
		check := &status.StatusChecks[i]
		name := checkName(*check)
		if strings.EqualFold(check.TypeName, "StatusContext") {
			if !loadedStatuses {
				statuses = g.loadStatusContexts(ctx, owner+"/"+repo, status.HeadRefOid)
				loadedStatuses = true
			}
			if sha, ok := statuses[strings.ToLower(name)]; ok {
				check.HeadSHA = sha
			}
			continue
		}
		if !loadedChecks {
			checkRuns = g.loadCheckRuns(ctx, owner+"/"+repo, status.HeadRefOid)
			loadedChecks = true
		}
		if entry, ok := checkRuns[strings.ToLower(name)]; ok {
			if sha, ok := entry["head_sha"].(string); ok {
				check.HeadSHA = sha
			}
			if started, ok := entry["started_at"].(string); ok {
				check.StartedAt = started
			}
			if completed, ok := entry["completed_at"].(string); ok {
				check.CompletedAt = completed
			}
		}
	}
}

func (g *githubCIProvider) loadCheckRuns(ctx context.Context, repo, head string) map[string]map[string]any {
	data, err := runGH(ctx, "", "api", "repos/"+repo+"/commits/"+head+"/check-runs")
	if err != nil {
		return nil
	}
	var payload struct {
		CheckRuns []map[string]any `json:"check_runs"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	result := map[string]map[string]any{}
	counts := map[string]int{}
	for _, entry := range payload.CheckRuns {
		name, _ := entry["name"].(string)
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		counts[key]++
		result[key] = entry
	}
	for key, count := range counts {
		if count != 1 {
			delete(result, key)
		}
	}
	return result
}

func (g *githubCIProvider) loadStatusContexts(ctx context.Context, repo, head string) map[string]string {
	data, err := runGH(ctx, "", "api", "repos/"+repo+"/commits/"+head+"/status")
	if err != nil {
		return nil
	}
	var payload struct {
		Statuses []struct {
			Context string `json:"context"`
			SHA     string `json:"sha"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	result := map[string]string{}
	for _, entry := range payload.Statuses {
		key := strings.ToLower(strings.TrimSpace(entry.Context))
		if key == "" {
			continue
		}
		sha := strings.TrimSpace(entry.SHA)
		if sha == "" {
			sha = head
		}
		result[key] = sha
	}
	return result
}

func (g *githubCIProvider) resolveBase(ctx context.Context, run *RunState, status prStatus) string {
	baseRef := strings.TrimSpace(run.BaseBranch)
	if baseRef == "" {
		baseRef = strings.TrimSpace(status.BaseRefName)
	}
	if baseRef == "" {
		baseRef = baseBranch(ctx, run)
	}
	if strings.TrimSpace(run.Worktree) != "" {
		if _, err := os.Stat(run.Worktree); err == nil {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if sha, err := wt.RevParse(ctx, remoteRef(run, baseRef)); err == nil && strings.TrimSpace(sha) != "" {
				return strings.TrimSpace(sha)
			}
		}
	}
	if owner, repo := parsePRRepo(run.PRURL); owner != "" && repo != "" {
		data, err := runGH(ctx, "", "api", "repos/"+owner+"/"+repo+"/git/ref/heads/"+baseRef)
		if err == nil {
			var payload struct {
				Object struct {
					SHA string `json:"sha"`
				} `json:"object"`
			}
			if err := json.Unmarshal(data, &payload); err == nil {
				return strings.TrimSpace(payload.Object.SHA)
			}
		}
	}
	return ""
}

func (g *githubCIProvider) Freshness(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error) {
	result := FreshnessResult{
		CurrentHead: strings.TrimSpace(status.HeadRefOid),
		BranchBase:  strings.TrimSpace(run.BaseCommit),
	}
	result.CurrentBase = strings.TrimSpace(status.BaseRefOid)
	if result.CurrentBase == "" {
		result.CurrentBase = g.resolveBase(ctx, run, status)
	}
	if !g.p.Cfg.Delivery.RequireCIEnabled() {
		result.State = FreshnessFresh
		result.Reason = "require_ci_disabled"
		return result, nil
	}
	baseAhead, unverifiable := g.baseAhead(ctx, run, result.CurrentBase, result.BranchBase, result.CurrentHead)
	result.BaseAhead = baseAhead
	result.BaseUnverifiable = unverifiable
	checks := g.p.freshnessChecks(status)
	if len(checks) == 0 {
		result.State = FreshnessFresh
		result.Reason = "no_checks"
		return result, nil
	}
	return classifyFreshnessDetailed(checks, result.CurrentHead, result.CurrentBase, result.BranchBase, baseAhead, unverifiable), nil
}

// baseAhead verifica por ancestralidade se a branch/head avaliado contém a
// base atual. Sem worktree/objetos ou erro de git mantém a classificação
// conservadora anterior (base avançou + BaseUnverifiable).
func (g *githubCIProvider) baseAhead(ctx context.Context, run *RunState, currentBase, branchBase, prHead string) (bool, bool) {
	if currentBase == "" || branchBase == "" || strings.EqualFold(currentBase, branchBase) {
		return false, false
	}
	if run == nil || strings.TrimSpace(run.Worktree) == "" {
		return true, true
	}
	if info, err := os.Stat(run.Worktree); err != nil || !info.IsDir() {
		return true, true
	}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
	head := strings.TrimSpace(prHead)
	if head == "" {
		if resolved, err := wt.Head(ctx); err == nil {
			head = strings.TrimSpace(resolved)
		}
	}
	if head == "" {
		return true, true
	}
	contained, err := wt.IsAncestor(ctx, currentBase, head)
	if err != nil {
		return true, true
	}
	return !contained, false
}

func (g *githubCIProvider) Rerun(ctx context.Context, run *RunState, check prCheck, sha string) (ProviderAction, error) {
	state := g.p.ciFixState(run)
	if strings.TrimSpace(sha) == "" {
		sha = strings.TrimSpace(state.LastHead)
	}
	label := checkName(check)
	if !g.p.ciFixCheckAllowed(label) {
		g.p.emitCIAudit(run, "ci.rerun.skipped", map[string]any{"sha": sha, "reason": "not_allowlisted", "provider": "github"})
		return ProviderAction{Kind: "skip", Provider: "github", SHA: sha, Reason: "not_allowlisted"}, nil
	}
	if sha != "" && strings.TrimSpace(state.LastRerunSHA) == sha {
		g.p.emitCIAudit(run, "ci.rerun.skipped", map[string]any{"sha": sha, "reason": "already_rerun", "provider": "github"})
		return ProviderAction{Kind: "skip", Provider: "github", SHA: sha, Reason: "already_rerun"}, nil
	}
	ref, err := ci.ParseRunRef(ciCheckURL(check))
	if err != nil {
		g.p.emitCIAudit(run, "ci.rerun.skipped", map[string]any{"sha": sha, "reason": "no_provider_run", "provider": "github"})
		return ProviderAction{Kind: "skip", Provider: "github", SHA: sha, Reason: "no_provider_run"}, nil
	}
	args := []string{"run", "rerun", ref.RunID, "--failed"}
	if ref.JobID != "" {
		args = append(args, "--job", ref.JobID)
	}
	if _, err := runGH(ctx, run.Worktree, args...); err != nil {
		return ProviderAction{}, fmt.Errorf("gh run rerun: %w", err)
	}
	now := time.Now().UTC()
	state.LastRerunSHA = sha
	state.LastRerunAt = now
	state.LastRerunRunID = ref.RunID
	state.UpdatedAt = now
	g.p.save(run, g.p.runDir(run))
	meta := map[string]any{
		"sha":             sha,
		"reason":          "transient",
		"provider":        "github",
		"provider_run_id": ref.RunID,
	}
	if ref.JobID != "" {
		meta["provider_job_id"] = ref.JobID
	}
	g.p.emitCIAudit(run, "ci.rerun", meta)
	return ProviderAction{
		Kind:          "rerun",
		Provider:      "github",
		ProviderRunID: ref.RunID,
		ProviderJobID: ref.JobID,
		SHA:           sha,
		Reason:        "transient",
	}, nil
}

func (g *githubCIProvider) Refresh(ctx context.Context, run *RunState, status prStatus, sha string) (ProviderAction, error) {
	state := g.p.ciFixState(run)
	if strings.TrimSpace(sha) == "" {
		sha = strings.TrimSpace(status.HeadRefOid)
	}
	if sha != "" && strings.TrimSpace(state.LastRefreshSHA) == sha {
		g.p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": sha, "reason": "already_refreshed", "provider": "github"})
		return ProviderAction{Kind: "skip", Provider: "github", SHA: sha, Reason: "already_refreshed"}, nil
	}

	if strings.TrimSpace(run.Worktree) != "" {
		if _, err := os.Stat(run.Worktree); err == nil {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			changed, changedErr := wt.Changed(ctx)
			canPush := false
			if remote := remoteEfetivo(run); remote != "" {
				ahead, aheadErr := wt.BranchAheadOfRemote(ctx, remote, run.Branch)
				canPush = aheadErr == nil && ahead
			}
			if changedErr == nil && !changed && canPush {
				if err := g.p.checkPushPins(ctx, run, wt, baseBranch(ctx, run)); err != nil {
					return ProviderAction{}, fmt.Errorf("push bloqueado: %w", err)
				}
				if err := wt.Push(ctx); err == nil {
					head, _ := wt.Head(ctx)
					now := time.Now().UTC()
					state.LastRefreshSHA = sha
					state.LastRefreshAt = now
					state.LastRefreshKind = "push"
					state.LastHead = strings.TrimSpace(head)
					state.LastHeadSource = "pushed"
					state.UpdatedAt = now
					g.p.save(run, g.p.runDir(run))
					g.p.emitCIAudit(run, "ci.refresh", map[string]any{"sha": sha, "reason": "stale", "kind": "push", "provider": "github"})
					g.p.emitCIAudit(run, "ci.head.pushed", map[string]any{"head": state.LastHead, "provider": "github"})
					return ProviderAction{Kind: "refresh", Provider: "github", SHA: sha, Reason: "push"}, nil
				}
			}
		}
	}

	if strings.EqualFold(status.State, "OPEN") && !prHasConflict(status) {
		if strings.TrimSpace(run.PRURL) != "" {
			baseSHA := strings.TrimSpace(status.BaseRefOid)
			if g.p.prContainsBase(ctx, run, status, baseSHA) {
				g.p.emitCIAudit(run, "ci.refresh.skipped", map[string]any{"sha": sha, "reason": "base_already_in_branch", "provider": "github"})
				return ProviderAction{Kind: "skip", Provider: "github", SHA: sha, Reason: "base_already_in_branch"}, nil
			}
			if _, err := runGH(ctx, run.Worktree, "pr", "update-branch", run.PRURL); err != nil {
				return ProviderAction{}, fmt.Errorf("gh pr update-branch: %w", err)
			}
			now := time.Now().UTC()
			state.LastRefreshSHA = sha
			state.LastRefreshAt = now
			state.LastRefreshKind = "update-branch"
			state.UpdatedAt = now
			g.p.save(run, g.p.runDir(run))
			g.p.emitCIAudit(run, "ci.refresh", map[string]any{"sha": sha, "reason": "stale", "kind": "update-branch", "provider": "github"})
			return ProviderAction{Kind: "refresh", Provider: "github", SHA: sha, Reason: "update-branch"}, nil
		}
	}
	return ProviderAction{}, ErrRefreshUnavailable
}

func (p *Pipeline) emitCIAudit(run *RunState, event string, meta map[string]any) {
	if run == nil {
		return
	}
	appendEvent(p.runDir(run), event, meta)
}

func (p *Pipeline) freshnessChecks(status prStatus) []prCheck {
	required := p.Cfg.Delivery.RequiredChecks
	if len(required) == 0 {
		return append([]prCheck(nil), status.StatusChecks...)
	}
	var checks []prCheck
	for _, name := range required {
		for _, check := range status.StatusChecks {
			if checkName(check) == name {
				checks = append(checks, check)
			}
		}
	}
	return checks
}

func classifyFreshness(checks []prCheck, currentHead, currentBase, branchBase string) FreshnessResult {
	baseAhead := currentBase != "" && branchBase != "" && !strings.EqualFold(currentBase, branchBase)
	return classifyFreshnessDetailed(checks, currentHead, currentBase, branchBase, baseAhead, false)
}

func classifyFreshnessDetailed(checks []prCheck, currentHead, currentBase, branchBase string, baseAhead, baseUnverifiable bool) FreshnessResult {
	result := FreshnessResult{
		CurrentHead:      currentHead,
		CurrentBase:      currentBase,
		BranchBase:       branchBase,
		BaseAhead:        baseAhead,
		BaseUnverifiable: baseUnverifiable,
	}
	rank := map[FreshnessState]int{
		FreshnessFresh:       0,
		FreshnessInProgress:  1,
		FreshnessTransient:   2,
		FreshnessRealFailure: 3,
		FreshnessStale:       4,
	}
	bestRank := -1
	best := FreshnessFresh
	for _, check := range checks {
		state, reason, cause := classifyCheckDetailed(check, currentHead, currentBase, branchBase, baseAhead)
		result.Checks = append(result.Checks, CheckFreshness{
			Name:    checkName(check),
			State:   state,
			HeadSHA: check.HeadSHA,
			Reason:  reason,
			Cause:   cause,
		})
		if state == FreshnessStale {
			switch cause {
			case "stale_base":
				result.BaseAhead = true
				if result.Cause == "" || result.Cause == "stale_head" {
					result.Cause = "stale_base"
				}
			case "stale_head":
				result.HeadStale = true
				if result.Cause == "" {
					result.Cause = "stale_head"
				}
			}
		}
		if rank[state] > bestRank {
			bestRank = rank[state]
			best = state
			result.Reason = reason
		}
	}
	if bestRank < 0 {
		result.State = FreshnessFresh
		result.Reason = "no_checks"
		return result
	}
	result.State = best
	return result
}

func classifyCheck(check prCheck, currentHead, currentBase, branchBase string) (FreshnessState, string) {
	baseAhead := currentBase != "" && branchBase != "" && !strings.EqualFold(currentBase, branchBase)
	state, reason, _ := classifyCheckDetailed(check, currentHead, currentBase, branchBase, baseAhead)
	return state, reason
}

func classifyCheckDetailed(check prCheck, currentHead, currentBase, branchBase string, baseAhead bool) (FreshnessState, string, string) {
	name := checkName(check)
	if strings.EqualFold(check.TypeName, "StatusContext") {
		state := strings.ToUpper(strings.TrimSpace(check.State))
		switch state {
		case "PENDING", "EXPECTED":
			return FreshnessInProgress, name + ": pendente", ""
		}
		if check.HeadSHA != "" && currentHead != "" && !strings.EqualFold(check.HeadSHA, currentHead) {
			return FreshnessStale, name + ": commit testado difere do head", "stale_head"
		}
		switch state {
		case "SUCCESS":
			return FreshnessFresh, name + ": sucesso", ""
		case "FAILURE":
			return FreshnessRealFailure, name + ": falhou", ""
		case "ERROR":
			return FreshnessTransient, name + ": erro transitório", ""
		default:
			return FreshnessTransient, name + ": estado " + strings.ToLower(state), ""
		}
	}
	if !strings.EqualFold(strings.TrimSpace(check.Status), "COMPLETED") {
		return FreshnessInProgress, name + ": em andamento", ""
	}
	if check.HeadSHA != "" && currentHead != "" && !strings.EqualFold(check.HeadSHA, currentHead) {
		return FreshnessStale, name + ": resultado de outro head", "stale_head"
	}
	if baseAhead {
		return FreshnessStale, name + ": base avançou", "stale_base"
	}
	switch strings.ToUpper(strings.TrimSpace(check.Conclusion)) {
	case "SUCCESS", "SKIPPED", "NEUTRAL":
		return FreshnessFresh, name + ": " + strings.ToLower(strings.TrimSpace(check.Conclusion)), ""
	case "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STALE":
		return FreshnessTransient, name + ": " + strings.ToLower(strings.TrimSpace(check.Conclusion)), ""
	case "FAILURE", "STARTUP_FAILURE":
		return FreshnessRealFailure, name + ": " + strings.ToLower(strings.TrimSpace(check.Conclusion)), ""
	default:
		return FreshnessTransient, name + ": conclusão " + strings.ToLower(strings.TrimSpace(check.Conclusion)), ""
	}
}

func hasCheckForHead(status prStatus, sha string) bool {
	if strings.TrimSpace(sha) == "" {
		return false
	}
	for _, check := range status.StatusChecks {
		if strings.EqualFold(strings.TrimSpace(check.HeadSHA), sha) {
			return true
		}
	}
	return false
}

func runGH(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	if strings.TrimSpace(dir) != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		base := fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
		return stdout.Bytes(), netcheck.ClassifyOutput("gh", msg, exitCode(err), base)
	}
	return stdout.Bytes(), nil
}

// stubCIProvider é um fake determinístico e injetável para testes.
type stubCIProvider struct {
	Status      prStatus
	StatusFn    func(ctx context.Context, run *RunState) (prStatus, error)
	FreshnessFn func(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error)
	RerunFn     func(ctx context.Context, run *RunState, check prCheck, sha string) (ProviderAction, error)
	RefreshFn   func(ctx context.Context, run *RunState, status prStatus, sha string) (ProviderAction, error)

	ChecksCalls    int
	FreshnessCalls int
	RerunCalls     int
	RefreshCalls   int
	LastRerunSHA   string
	LastRefresh    string
}

func (s *stubCIProvider) Checks(ctx context.Context, run *RunState) (prStatus, error) {
	s.ChecksCalls++
	if s.StatusFn != nil {
		return s.StatusFn(ctx, run)
	}
	return s.Status, nil
}

func (s *stubCIProvider) Freshness(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error) {
	s.FreshnessCalls++
	if s.FreshnessFn != nil {
		return s.FreshnessFn(ctx, run, status)
	}
	return FreshnessResult{State: FreshnessFresh, CurrentHead: status.HeadRefOid, BranchBase: run.BaseCommit}, nil
}

func (s *stubCIProvider) Rerun(ctx context.Context, run *RunState, check prCheck, sha string) (ProviderAction, error) {
	s.RerunCalls++
	s.LastRerunSHA = sha
	if s.RerunFn != nil {
		return s.RerunFn(ctx, run, check, sha)
	}
	return ProviderAction{Kind: "rerun", Provider: "stub", SHA: sha}, nil
}

func (s *stubCIProvider) Refresh(ctx context.Context, run *RunState, status prStatus, sha string) (ProviderAction, error) {
	s.RefreshCalls++
	s.LastRefresh = sha
	if s.RefreshFn != nil {
		return s.RefreshFn(ctx, run, status, sha)
	}
	return ProviderAction{Kind: "refresh", Provider: "stub", SHA: sha}, nil
}
