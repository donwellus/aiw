package dependency

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type StackDecision struct {
	ParentTaskID string `json:"parent_task_id"`
	ParentRunID  string `json:"parent_run_id"`
	ParentBranch string `json:"parent_branch"`
}

type Result struct {
	DependsOn []string       `json:"depends_on,omitempty"`
	Blocked   bool           `json:"blocked"`
	BlockedBy []string       `json:"blocked_by,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	Stack     *StackDecision `json:"stack,omitempty"`
}

// Scope identifica a source e o codebase da tarefa dependente. A comparação
// evita empilhar dependências entre roots/sources/codebases diferentes.
type Scope struct {
	Source string
	Repo   string
}

// ParentPRInfo é o mínimo observado do PR pai para decidir empilhamento.
type ParentPRInfo struct {
	State          string
	HeadRefName    string
	BaseRefName    string
	ReviewDecision string
}

type ParentPRReader func(ctx context.Context, cfg *config.Config, run *pipeline.RunState) (ParentPRInfo, error)

type Resolver struct {
	cfg            *config.Config
	store          *state.Store
	src            source.Source
	parentPRReader ParentPRReader
}

func New(cfg *config.Config, store *state.Store, src source.Source) *Resolver {
	return &Resolver{cfg: cfg, store: store, src: src, parentPRReader: defaultParentPRReader}
}

// WithParentPRReader injeta a leitura do PR pai (usada em testes).
func (r *Resolver) WithParentPRReader(reader ParentPRReader) *Resolver {
	if reader != nil {
		r.parentPRReader = reader
	}
	return r
}

func defaultParentPRReader(ctx context.Context, cfg *config.Config, run *pipeline.RunState) (ParentPRInfo, error) {
	_ = cfg
	if run == nil || strings.TrimSpace(run.PRURL) == "" {
		return ParentPRInfo{}, fmt.Errorf("run sem PR")
	}
	info, err := pipeline.ReadPRStatusInfo(ctx, run.PRURL)
	if err != nil {
		return ParentPRInfo{}, err
	}
	return ParentPRInfo{
		State:          info.State,
		HeadRefName:    info.HeadRefName,
		BaseRefName:    info.BaseRefName,
		ReviewDecision: info.ReviewDecision,
	}, nil
}

func (r *Resolver) Evaluate(ctx context.Context, tasks map[string]*source.Task, task *source.Task) Result {
	sourceName := ""
	if task != nil {
		sourceName = task.Source
	}
	if sourceName == "" && r.src != nil {
		sourceName = r.src.Name()
	}
	return r.EvaluateScoped(ctx, tasks, task, Scope{
		Source: sourceName,
		Repo:   codebase.SelectPath(r.cfg, ""),
	})
}

func (r *Resolver) EvaluateScoped(ctx context.Context, tasks map[string]*source.Task, task *source.Task, scope Scope) Result {
	result := Result{}
	if task == nil {
		return result
	}
	result.DependsOn = append([]string(nil), task.DependsOn...)
	if len(task.DependsOn) == 0 {
		return result
	}
	sourceName := strings.TrimSpace(scope.Source)
	if sourceName == "" {
		sourceName = strings.TrimSpace(task.Source)
	}
	if sourceName == "" && r.src != nil {
		sourceName = r.src.Name()
	}
	repo := strings.TrimSpace(scope.Repo)
	if repo == "" {
		repo = codebase.SelectPath(r.cfg, "")
	}
	if repo != "" {
		repo = filepath.Clean(repo)
	}
	mode := "done"
	if r.cfg != nil {
		mode = r.cfg.Dependencies.StartAfterValue()
	}
	switch mode {
	case "pr_open", "pr_approved":
	default:
		mode = "done"
	}

	cycles := detectCycles(tasks)
	satisfied := make(map[string]bool)
	type pendingDep struct {
		id      string
		reason  string
		invalid bool
	}
	var pending []pendingDep
	for _, dep := range source.NormalizeDependencies(task.DependsOn) {
		if dep == task.ExternalID {
			pending = append(pending, pendingDep{id: dep, reason: "auto-dependência", invalid: true})
			continue
		}
		if satisfied[dep] {
			continue
		}
		if r.satisfiedByState(ctx, sourceName, dep) {
			satisfied[dep] = true
			continue
		}
		if _, known := tasks[dep]; known {
			if cycle, ok := cycles[dep]; ok {
				pending = append(pending, pendingDep{id: dep, reason: "ciclo de dependências: " + cycle, invalid: true})
				continue
			}
			pending = append(pending, pendingDep{id: dep, reason: fmt.Sprintf("#%s ainda não concluída", dep)})
			continue
		}
		location, err := r.locate(ctx, dep)
		if err != nil {
			pending = append(pending, pendingDep{id: dep, reason: fmt.Sprintf("falha ao verificar #%s: %v", dep, err), invalid: true})
			continue
		}
		if !location.Exists {
			pending = append(pending, pendingDep{id: dep, reason: fmt.Sprintf("dependência #%s não encontrada", dep), invalid: true})
			continue
		}
		if location.Location == "done" {
			satisfied[dep] = true
			continue
		}
		pending = append(pending, pendingDep{id: dep, reason: fmt.Sprintf("#%s ainda não concluída", dep)})
	}
	if len(pending) == 0 {
		return result
	}

	if mode == "done" {
		blockers := make([]string, 0, len(pending))
		reasons := make([]string, 0, len(pending))
		for _, item := range pending {
			blockers = appendUnique(blockers, item.id)
			reasons = appendUnique(reasons, item.reason)
		}
		result.Blocked = true
		result.BlockedBy = blockers
		result.Reason = strings.Join(reasons, "; ")
		return result
	}

	ids := make([]string, 0, len(pending))
	reasons := make([]string, 0, len(pending))

	for _, item := range pending {
		ids = appendUnique(ids, item.id)
		reasons = appendUnique(reasons, item.reason)
	}
	if len(pending) != 1 || pending[0].invalid {
		result.Blocked = true
		result.BlockedBy = ids
		reason := fmt.Sprintf("aguardando conclusão de %d dependências pendentes: %s; a liberação antecipada exige uma única dependência pendente", len(ids), formatDependencyIDs(ids))
		if len(reasons) > 0 {
			reason += "; " + strings.Join(reasons, "; ")
		}
		result.Reason = reason
		return result
	}

	dep := pending[0].id
	decision, reason := r.stackDecision(ctx, tasks, task, sourceName, repo, dep, mode)
	if reason != "" {
		result.Blocked = true
		result.BlockedBy = []string{dep}
		result.Reason = reason
		return result
	}
	result.Blocked = false
	result.BlockedBy = nil
	result.Reason = ""
	result.Stack = &decision
	return result
}

func formatDependencyIDs(ids []string) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "#"+id)
	}
	return strings.Join(parts, ", ")
}

func (r *Resolver) stackDecision(
	ctx context.Context,
	tasks map[string]*source.Task,
	task *source.Task,
	sourceName, repo, dep, mode string,
) (StackDecision, string) {
	depTask := tasks[dep]
	if depTask != nil && strings.TrimSpace(depTask.Source) != "" && depTask.Source != sourceName {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	if task != nil && strings.TrimSpace(task.Source) != "" && task.Source != sourceName {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	record, found := r.store.Get(sourceName, dep)
	if !found {
		// Distingue cross-source de ausência para o motivo explícito.
		if other, otherFound := r.findRecordAnySource(dep); otherFound {
			if strings.TrimSpace(other.Source) != "" && other.Source != sourceName {
				return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
			}
			record, found = other, true
		}
	}
	if !found {
		return StackDecision{}, fmt.Sprintf("#%s ainda não tem PR aberto", dep)
	}
	if strings.TrimSpace(record.Source) != "" && record.Source != sourceName {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	if strings.TrimSpace(record.RunID) == "" {
		return StackDecision{}, fmt.Sprintf("#%s ainda não tem PR aberto", dep)
	}
	run, err := pipeline.LoadRun(r.cfg, record.RunID)
	if err != nil || run == nil {
		return StackDecision{}, fmt.Sprintf("#%s ainda não tem PR aberto", dep)
	}
	if strings.TrimSpace(run.Source) != "" && run.Source != sourceName {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	if strings.TrimSpace(run.Task.Source) != "" && run.Task.Source != sourceName {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	runRepo := strings.TrimSpace(run.Repo)
	if repo == "" || runRepo == "" || filepath.Clean(repo) != filepath.Clean(runRepo) {
		return StackDecision{}, fmt.Sprintf("não é possível empilhar #%s: codebase/source diferente", dep)
	}
	if strings.TrimSpace(run.PRURL) == "" {
		return StackDecision{}, fmt.Sprintf("#%s ainda não tem PR aberto", dep)
	}
	if run.PRMerged {
		return StackDecision{}, fmt.Sprintf("PR de #%s está MERGED; aguardando conclusão", dep)
	}
	info, err := r.parentPRReader(ctx, r.cfg, run)
	if err != nil {
		return StackDecision{}, fmt.Sprintf("falha ao verificar PR de #%s: %v", dep, err)
	}
	state := strings.ToUpper(strings.TrimSpace(info.State))
	if state != "OPEN" {
		if state == "" {
			state = "sem estado"
		}
		return StackDecision{}, fmt.Sprintf("PR de #%s está %s; aguardando conclusão", dep, state)
	}
	if mode == "pr_approved" {
		if !strings.EqualFold(strings.TrimSpace(info.ReviewDecision), "APPROVED") {
			observed := strings.TrimSpace(info.ReviewDecision)
			if observed == "" {
				observed = "vazio"
			}
			return StackDecision{}, fmt.Sprintf("aguardando aprovação do PR de #%s (reviewDecision=%s)", dep, observed)
		}
	}
	head := strings.TrimSpace(info.HeadRefName)
	if head == "" {
		head = strings.TrimSpace(run.Branch)
	}
	if head == "" {
		return StackDecision{}, fmt.Sprintf("PR de #%s sem branch head para empilhar", dep)
	}
	return StackDecision{
		ParentTaskID: dep,
		ParentRunID:  run.ID,
		ParentBranch: head,
	}, ""
}

func (r *Resolver) findRecordAnySource(id string) (state.TaskRecord, bool) {
	if r.store == nil {
		return state.TaskRecord{}, false
	}
	var best state.TaskRecord
	found := false
	for _, record := range r.store.All() {
		if record.ID != id {
			continue
		}
		if !found || record.UpdatedAt.After(best.UpdatedAt) {
			best = record
			found = true
		}
	}
	return best, found
}

func (r *Resolver) satisfiedByState(ctx context.Context, sourceName, id string) bool {
	if err := ctx.Err(); err != nil {
		return false
	}
	record, found := r.store.Get(sourceName, id)
	if !found {
		return false
	}
	if record.Status == "succeeded" {
		return true
	}
	if record.RunID == "" {
		return false
	}
	run, err := pipeline.LoadRun(r.cfg, record.RunID)
	if err != nil {
		return false
	}
	return run.Status == "succeeded" || run.PRMerged
}

func (r *Resolver) locate(ctx context.Context, id string) (source.DependencyLocation, error) {
	locator, ok := r.src.(source.DependencyLocator)
	if !ok {
		return source.DependencyLocation{Exists: true}, nil
	}
	return locator.LocateDependency(ctx, id)
}

func detectCycles(tasks map[string]*source.Task) map[string]string {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	colors := make(map[string]int, len(tasks))
	stack := make([]string, 0, len(tasks))
	cycles := make(map[string]string)
	var visit func(string)
	visit = func(id string) {
		if colors[id] == black {
			return
		}
		if colors[id] == gray {
			index := 0
			for index < len(stack) && stack[index] != id {
				index++
			}
			if index == len(stack) {
				return
			}
			cycle := append([]string(nil), stack[index:]...)
			cycle = append(cycle, id)
			text := "#" + strings.Join(cycle, " -> #")
			for _, member := range cycle {
				if _, exists := cycles[member]; !exists {
					cycles[member] = text
				}
			}
			return
		}
		colors[id] = gray
		stack = append(stack, id)
		task := tasks[id]
		if task != nil {
			for _, dep := range source.NormalizeDependencies(task.DependsOn) {
				visit(dep)
			}
		}
		stack = stack[:len(stack)-1]
		colors[id] = black
	}
	ids := make([]string, 0, len(tasks))
	for id := range tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if colors[id] == white {
			visit(id)
		}
	}
	return cycles
}

func appendUnique(values []string, value string) []string {
	for _, current := range values {
		if current == value {
			return values
		}
	}
	return append(values, value)
}
