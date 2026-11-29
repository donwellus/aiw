package dependency

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type Result struct {
	DependsOn []string `json:"depends_on,omitempty"`
	Blocked   bool     `json:"blocked"`
	BlockedBy []string `json:"blocked_by,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type Resolver struct {
	cfg   *config.Config
	store *state.Store
	src   source.Source
}

func New(cfg *config.Config, store *state.Store, src source.Source) *Resolver {
	return &Resolver{cfg: cfg, store: store, src: src}
}

func (r *Resolver) Evaluate(ctx context.Context, tasks map[string]*source.Task, task *source.Task) Result {
	result := Result{DependsOn: append([]string(nil), task.DependsOn...)}
	if len(task.DependsOn) == 0 {
		return result
	}
	sourceName := task.Source
	if sourceName == "" {
		sourceName = r.src.Name()
	}
	cycles := detectCycles(tasks)
	satisfied := make(map[string]bool)
	locations := make(map[string]source.DependencyLocation)
	loadedLocations := make(map[string]bool)
	var blockers []string
	var reasons []string
	for _, dep := range source.NormalizeDependencies(task.DependsOn) {
		if dep == task.ExternalID {
			blockers = appendUnique(blockers, dep)
			reasons = appendUnique(reasons, "auto-dependência")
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
				blockers = appendUnique(blockers, dep)
				reasons = appendUnique(reasons, "ciclo de dependências: "+cycle)
				continue
			}
			blockers = appendUnique(blockers, dep)
			reasons = appendUnique(reasons, fmt.Sprintf("#%s ainda não concluída", dep))
			continue
		}
		location := locations[dep]
		if !loadedLocations[dep] {
			var err error
			location, err = r.locate(ctx, dep)
			if err != nil {
				blockers = appendUnique(blockers, dep)
				reasons = appendUnique(reasons, fmt.Sprintf("falha ao verificar #%s: %v", dep, err))
				continue
			}
			locations[dep] = location
			loadedLocations[dep] = true
		}
		if !location.Exists {
			blockers = appendUnique(blockers, dep)
			reasons = appendUnique(reasons, fmt.Sprintf("dependência #%s não encontrada", dep))
			continue
		}
		if location.Location == "done" {
			satisfied[dep] = true
			continue
		}
		blockers = appendUnique(blockers, dep)
		reasons = appendUnique(reasons, fmt.Sprintf("#%s ainda não concluída", dep))
	}
	if len(blockers) > 0 {
		result.Blocked = true
		result.BlockedBy = blockers
		result.Reason = strings.Join(reasons, "; ")
	}
	return result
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
