package clean

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/taskkey"
	"github.com/donwellus/aiw/internal/worktree"
)

var defaultStatuses = []string{"succeeded", "failed", "canceled"}

var terminalStatuses = map[string]bool{
	"succeeded": true,
	"failed":    true,
	"canceled":  true,
}

var activeStatuses = map[string]bool{
	"running":     true,
	"paused":      true,
	"needs_input": true,
}

var supersedableStatuses = map[string]bool{
	"needs_input": true,
	"paused":      true,
}

var supersedingStatuses = map[string]bool{
	"succeeded": true,
	"failed":    true,
}

type Options struct {
	Statuses              []string
	DryRun                bool
	Force                 bool
	KeepBranches          bool
	SkipSuperseded        bool
	OnlyRunID             string
	RequireMergedDelivery bool
	Record                *RecordOptions
}

// RecordOptions liga a persistência do último resultado e a emissão de eventos
// de cleanup. nil preserva o contrato das tools MCP e de callers antigos.
type RecordOptions struct {
	Trigger string
}

type Action struct {
	RunID          string `json:"run_id"`
	Status         string `json:"status"`
	Repo           string `json:"repo,omitempty"`
	Worktree       string `json:"worktree,omitempty"`
	Branch         string `json:"branch,omitempty"`
	SupersededBy   string `json:"superseded_by,omitempty"`
	WorktreeAction string `json:"worktree_action"`
	BranchAction   string `json:"branch_action"`
	Reason         string `json:"reason,omitempty"`
	Error          string `json:"error,omitempty"`
}

type Summary struct {
	Runs             int `json:"runs"`
	WorktreesRemoved int `json:"worktrees_removed"`
	BranchesDeleted  int `json:"branches_deleted"`
	WorktreesSkipped int `json:"worktrees_skipped"`
	BranchesSkipped  int `json:"branches_skipped"`
	Superseded       int `json:"superseded"`
	Errors           int `json:"errors"`
}

type Result struct {
	DryRun  bool     `json:"dry_run"`
	Summary Summary  `json:"summary"`
	Actions []Action `json:"actions"`
	Errors  []string `json:"errors,omitempty"`
}

func ParseStatuses(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return append([]string(nil), defaultStatuses...), nil
	}
	seen := map[string]bool{}
	statuses := make([]string, 0)
	for _, status := range strings.Split(value, ",") {
		status = strings.TrimSpace(status)
		if status == "" {
			continue
		}
		if !terminalStatuses[status] {
			return nil, fmt.Errorf("status %q não pode ser limpo; use succeeded, failed ou canceled", status)
		}
		if !seen[status] {
			seen[status] = true
			statuses = append(statuses, status)
		}
	}
	if len(statuses) == 0 {
		return append([]string(nil), defaultStatuses...), nil
	}
	return statuses, nil
}

func Run(ctx context.Context, cfg *config.Config, store *state.Store, opts Options) (*Result, error) {
	statuses := opts.Statuses
	if opts.RequireMergedDelivery {
		// A automação nunca habilita failed/canceled por engano.
		statuses = []string{"succeeded"}
	}
	if len(statuses) == 0 {
		statuses = defaultStatuses
	}
	selected := make(map[string]bool, len(statuses))
	for _, status := range statuses {
		if !terminalStatuses[status] {
			return nil, fmt.Errorf("status %q não pode ser limpo", status)
		}
		selected[status] = true
	}

	result := &Result{DryRun: opts.DryRun, Actions: []Action{}}
	if opts.Record != nil {
		defer func() {
			if result != nil {
				recordAndEmit(cfg, opts, result)
			}
		}()
	}

	keys := taskkey.New(cfg)
	records := latestRecords(store.All(), keys)
	bases := map[baseKey]string{}
	prune := map[string]bool{}

	if opts.OnlyRunID != "" {
		run, err := pipeline.LoadRun(cfg, opts.OnlyRunID)
		if err != nil {
			reason := "falha ao carregar run.json: " + err.Error()
			if errors.Is(err, os.ErrNotExist) {
				reason = "run não encontrada"
			}
			addAction(result, Action{
				RunID:          opts.OnlyRunID,
				WorktreeAction: "skip",
				BranchAction:   "skip",
				Reason:         reason,
			})
			pruneWorktrees(ctx, result, prune, opts.DryRun)
			return result, nil
		}
		if opts.RequireMergedDelivery {
			if reason, ok := automationEligibility(ctx, cfg, store, run, records, keys, true); !ok {
				addAction(result, Action{
					RunID:          run.ID,
					Status:         run.Status,
					Repo:           run.Repo,
					Worktree:       run.Worktree,
					Branch:         run.Branch,
					WorktreeAction: "skip",
					BranchAction:   "skip",
					Reason:         reason,
				})
				pruneWorktrees(ctx, result, prune, opts.DryRun)
				return result, nil
			}
		}
		addAction(result, processRun(ctx, cfg, store, run, opts, keys, bases, prune, true, ""))
		pruneWorktrees(ctx, result, prune, opts.DryRun)
		return result, nil
	}

	runs, err := loadRuns(cfg)
	if err != nil {
		// loadRuns fatal não grava último resultado; o caller (cleanup.Sweep)
		// registra o erro via clean.RecordError.
		result = nil
		return nil, err
	}
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.Before(runs[j].CreatedAt)
		}
		return runs[i].ID < runs[j].ID
	})
	for _, run := range runs {
		if opts.RequireMergedDelivery {
			if _, ok := automationEligibility(ctx, cfg, store, run, records, keys, true); !ok {
				continue
			}
			addAction(result, processRun(ctx, cfg, store, run, opts, keys, bases, prune, true, ""))
			continue
		}
		byStatus := selected[run.Status]
		supersededByRun := ""
		if !byStatus {
			if opts.SkipSuperseded || !supersedableStatuses[run.Status] {
				continue
			}
			supersededByRun = supersededBy(run, records, keys)
			if supersededByRun == "" {
				continue
			}
		}
		addAction(result, processRun(ctx, cfg, store, run, opts, keys, bases, prune, byStatus, supersededByRun))
	}
	pruneWorktrees(ctx, result, prune, opts.DryRun)
	return result, nil
}

// addAction é o único ponto que contabiliza Summary, evitando duplicação.
func addAction(result *Result, action Action) {
	result.Summary.Runs++
	switch action.WorktreeAction {
	case "remove":
		result.Summary.WorktreesRemoved++
	case "skip":
		result.Summary.WorktreesSkipped++
	}
	switch action.BranchAction {
	case "delete":
		result.Summary.BranchesDeleted++
	case "skip":
		result.Summary.BranchesSkipped++
	}
	if action.SupersededBy != "" {
		result.Summary.Superseded++
	}
	if action.Error != "" {
		result.Summary.Errors++
	}
	result.Actions = append(result.Actions, action)
}

func pruneWorktrees(ctx context.Context, result *Result, prune map[string]bool, dryRun bool) {
	if dryRun {
		return
	}
	repos := make([]string, 0, len(prune))
	for repo := range prune {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		if err := worktree.Prune(ctx, repo); err != nil {
			result.Errors = append(result.Errors, err.Error())
			result.Summary.Errors++
		}
	}
}

// delivered indica entrega confirmada pelo estado persistido da run. É a
// única fonte para reconhecer squash merge, sem rede.
func delivered(run *pipeline.RunState) bool {
	if run == nil {
		return false
	}
	if run.Delivery != nil && run.Delivery.Status == "merged" {
		return true
	}
	return run.PRMerged
}

// automationEligibility aplica a elegibilidade estrita do cleanup automático.
// checkClaims deve ser true apenas antes de adquirir o claim.
func automationEligibility(ctx context.Context, cfg *config.Config, store *state.Store, run *pipeline.RunState, records map[string]state.TaskRecord, keys *taskkey.Keyer, checkClaims bool) (string, bool) {
	if run == nil {
		return "run ausente", false
	}
	if run.Status != "succeeded" {
		return fmt.Sprintf("status %s não elegível para cleanup automático", run.Status), false
	}
	if !worktree.IsRunBranchForID(run.Branch, run.ID) {
		return "branch fora do padrão de run do AIW", false
	}
	if run.Delivery != nil {
		if run.Delivery.Status != "merged" {
			return fmt.Sprintf("entrega mergeada não confirmada (status %s)", run.Delivery.Status), false
		}
	} else if !run.PRMerged {
		return "entrega mergeada não confirmada", false
	}
	if latest, found := records[runKey(run, keys)]; found && latest.Status != "succeeded" {
		return "tarefa com estado " + latest.Status + " (não succeeded)", false
	}
	if strings.TrimSpace(run.Task.Source) == "" || strings.TrimSpace(run.Task.ExternalID) == "" {
		return "run sem identidade de tarefa", false
	}
	if checkClaims {
		identity := source.IdentityKey(run.Ref, &run.Task)
		for _, claim := range store.Claims() {
			if claim.RunID == run.ID {
				return fmt.Sprintf("claim ativo (pid %d)", claim.PID), false
			}
			if claim.Key != "" && claim.Key == identity {
				return "claim ativo: outra execução está com a tarefa", false
			}
			if claim.Source == run.Task.Source && claim.ID == run.Task.ExternalID {
				return "claim ativo: outra execução está com a tarefa", false
			}
		}
	}
	if _, err := worktree.TopLevel(ctx, run.Repo); err != nil {
		return "repo inválido: " + err.Error(), false
	}
	if run.Worktree != "" && !within(cfg.WorktreesDir(), run.Worktree) {
		return "worktree fora de .aiw/worktrees", false
	}
	return "", true
}

type baseKey struct {
	Repo   string
	Remote string
}

// runRemote devolve o remote efetivo da run, com fallback para a config
// apenas em runs antigas (sem CodebaseProvider persistido).
func runRemote(cfg *config.Config, run *pipeline.RunState) string {
	remote := worktree.NormalizeRemote(run.CodebaseRemote)
	if remote == "" && strings.TrimSpace(run.CodebaseProvider) == "" && cfg != nil {
		remote = worktree.NormalizeRemote(cfg.Codebase.Remote)
	}
	return remote
}

// baseBranchForRun resolve a base da branch ideal para a run: BaseBranch
// persistida ou o default do remote efetivo. O cache é por (repo, remote).
func baseBranchForRun(ctx context.Context, cfg *config.Config, run *pipeline.RunState, bases map[baseKey]string) string {
	if branch := strings.TrimSpace(run.BaseBranch); branch != "" {
		return branch
	}
	remote := runRemote(cfg, run)
	key := baseKey{Repo: run.Repo, Remote: remote}
	if cached, ok := bases[key]; ok {
		return cached
	}
	branch := worktree.DefaultBranch(ctx, run.Repo, remote)
	bases[key] = branch
	return branch
}

func processRun(ctx context.Context, cfg *config.Config, store *state.Store, run *pipeline.RunState, opts Options, keys *taskkey.Keyer, bases map[baseKey]string, prune map[string]bool, byStatus bool, supersededByRun string) (action Action) {
	action = Action{
		RunID:        run.ID,
		Status:       run.Status,
		Repo:         run.Repo,
		Worktree:     run.Worktree,
		Branch:       run.Branch,
		SupersededBy: supersededByRun,
	}
	skip := func(reason string) Action {
		action.WorktreeAction = "skip"
		action.BranchAction = "skip"
		action.Reason = appendReason(action.Reason, reason)
		return action
	}

	if run.Worktree != "" && !within(cfg.WorktreesDir(), run.Worktree) {
		return skip("worktree fora de .aiw/worktrees")
	}
	if claim, found := store.FindClaimByRunID(run.ID); found {
		return skip(fmt.Sprintf("claim ativo (pid %d)", claim.PID))
	}
	if strings.TrimSpace(run.Task.Source) == "" || strings.TrimSpace(run.Task.ExternalID) == "" {
		return skip("run sem identidade de tarefa")
	}
	if latest, found := latestRecords(store.All(), keys)[runKey(run, keys)]; found && activeStatuses[latest.Status] {
		return skip("tarefa com estado ativo: " + latest.Status)
	}

	var claim *state.Claim
	if !opts.DryRun {
		key := source.IdentityKey(run.Ref, &run.Task)
		acquiredClaim, acquired, err := store.ClaimByKey(key, run.Task.Source, run.Task.ExternalID, run.ID, 5*time.Minute)
		if err != nil {
			action.Error = err.Error()
			return skip("falha ao adquirir claim")
		}
		if !acquired {
			return skip("claim ativo: outra execução está com a tarefa")
		}
		claim = acquiredClaim
		defer func() {
			if err := claim.Release(); err != nil {
				action.Error = appendError(action.Error, err.Error())
			}
		}()
		fresh, err := pipeline.LoadRun(cfg, run.ID)
		if err != nil {
			action.Error = err.Error()
			return skip("falha ao reler run.json")
		}
		run = fresh
		action.Status = run.Status
		action.Repo = run.Repo
		action.Worktree = run.Worktree
		action.Branch = run.Branch
		records := latestRecords(store.All(), keys)
		if opts.RequireMergedDelivery {
			if reason, ok := automationEligibility(ctx, cfg, store, run, records, keys, false); !ok {
				return skip(reason)
			}
			action.SupersededBy = ""
		} else {
			latest, hasLatest := records[runKey(run, keys)]
			if hasLatest && activeStatuses[latest.Status] {
				return skip("tarefa com estado ativo: " + latest.Status)
			}
			if byStatus {
				if !terminalStatuses[run.Status] {
					return skip("status mudou para " + run.Status)
				}
				action.SupersededBy = ""
			} else {
				if terminalStatuses[run.Status] {
					action.SupersededBy = ""
				} else if supersedableStatuses[run.Status] {
					if hasLatest {
						action.SupersededBy = supersededByRecord(run, latest)
					} else {
						action.SupersededBy = ""
					}
					if action.SupersededBy == "" {
						return skip("run não está mais superada")
					}
				} else {
					return skip("status mudou para " + run.Status)
				}
			}
		}
	}

	if run.Worktree == "" {
		action.WorktreeAction = "none"
	} else {
		if _, err := os.Stat(run.Worktree); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				action.Error = err.Error()
				return skip("falha ao inspecionar worktree")
			}
			action.WorktreeAction = "missing"
			prune[run.Repo] = true
		} else {
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, Remote: runRemote(cfg, run)}
			status, err := wt.Status(ctx)
			if err != nil {
				action.Error = err.Error()
				return skip("falha ao verificar worktree")
			}
			if strings.TrimSpace(status) != "" && !opts.Force {
				action.WorktreeAction = "skip"
				action.BranchAction = "skip"
				action.Reason = appendReason(action.Reason, "worktree sujo; use --force para remover")
				return action
			}
			if opts.DryRun {
				action.WorktreeAction = "remove"
			} else {
				// A remoção técnica é sempre forçada para permitir submódulos e
				// diretórios somente leitura; o portão de segurança é o status
				// validado acima (e opts.Force para worktree suja).
				if err := wt.Remove(ctx, true); err != nil {
					action.Error = err.Error()
					action.WorktreeAction = "skip"
					action.BranchAction = "skip"
					action.Reason = appendReason(action.Reason, "falha ao remover worktree")
					return action
				}
				action.WorktreeAction = "remove"
				prune[run.Repo] = true
			}
		}
	}

	if opts.KeepBranches {
		action.BranchAction = "keep"
		return action
	}
	if run.Branch == "" || !worktree.IsRunBranchForID(run.Branch, run.ID) {
		action.BranchAction = "skip"
		action.Reason = appendReason(action.Reason, "branch fora do padrão de run do AIW")
		return action
	}
	exists, err := worktree.BranchExists(ctx, run.Repo, run.Branch)
	if err != nil {
		action.Error = err.Error()
		action.BranchAction = "skip"
		return action
	}
	if !exists {
		action.BranchAction = "none"
		return action
	}
	base := baseBranchForRun(ctx, cfg, run, bases)
	remote := runRemote(cfg, run)
	merged, baseFound, err := worktree.BranchMergedInBase(ctx, run.Repo, run.Branch, base, remote)
	if err != nil {
		action.Error = err.Error()
		action.BranchAction = "skip"
		return action
	}
	isDelivered := delivered(run)
	if !baseFound && !isDelivered && !opts.Force {
		action.BranchAction = "skip"
		action.Reason = appendReason(action.Reason, fmt.Sprintf("base %s não encontrada; use --force", base))
		return action
	}
	if !merged && !isDelivered && !opts.Force {
		action.BranchAction = "skip"
		action.Reason = appendReason(action.Reason, fmt.Sprintf("branch não merged em %s; use --force", base))
		return action
	}
	if isDelivered && !merged {
		action.Reason = appendReason(action.Reason, "branch entregue (squash); apagada com -D")
	}
	if opts.DryRun {
		action.BranchAction = "delete"
		return action
	}
	if err := worktree.DeleteBranch(ctx, run.Repo, run.Branch, !merged); err != nil {
		action.Error = err.Error()
		action.BranchAction = "skip"
		return action
	}
	action.BranchAction = "delete"
	return action
}
func latestRecords(records []state.TaskRecord, keys *taskkey.Keyer) map[string]state.TaskRecord {
	latest := make(map[string]state.TaskRecord, len(records))
	for _, record := range records {
		key := keys.Key(record.Source, record.ID, record.Key)
		current, ok := latest[key]
		if !ok || record.UpdatedAt.After(current.UpdatedAt) {
			latest[key] = record
		}
	}
	return latest
}

func runKey(run *pipeline.RunState, keys *taskkey.Keyer) string {
	sourceName := run.Task.Source
	if strings.TrimSpace(sourceName) == "" {
		sourceName = run.Source
	}
	claimKey := run.Task.ClaimKey
	if claimKey == "" {
		claimKey = run.Ref.ClaimKey
	}
	return keys.Key(sourceName, run.Task.ExternalID, claimKey)
}

func supersededBy(run *pipeline.RunState, records map[string]state.TaskRecord, keys *taskkey.Keyer) string {
	record, found := records[runKey(run, keys)]
	if !found {
		return ""
	}
	return supersededByRecord(run, record)
}

func supersededByRecord(run *pipeline.RunState, record state.TaskRecord) string {
	if !supersedingStatuses[record.Status] {
		return ""
	}
	if record.RunID == "" || record.RunID == run.ID {
		return ""
	}
	if record.UpdatedAt.Before(run.CreatedAt) {
		return ""
	}
	return record.RunID
}

func loadRuns(cfg *config.Config) ([]*pipeline.RunState, error) {
	entries, err := os.ReadDir(cfg.RunsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	runs := make([]*pipeline.RunState, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		run, err := pipeline.LoadRun(cfg, entry.Name())
		if err != nil {
			continue
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func within(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func appendReason(current, reason string) string {
	if strings.TrimSpace(current) == "" {
		return reason
	}
	return current + "; " + reason
}

func appendError(current, err string) string {
	if strings.TrimSpace(current) == "" {
		return err
	}
	return current + "; " + err
}
