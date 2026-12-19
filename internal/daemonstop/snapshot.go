package daemonstop

import (
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

type ActiveRun struct {
	RunID          string        `json:"run_id"`
	TaskID         string        `json:"task_id"`
	Title          string        `json:"title"`
	Stage          string        `json:"stage"`
	Status         string        `json:"status"`
	StageStartedAt *time.Time    `json:"stage_started_at,omitempty"`
	Elapsed        time.Duration `json:"elapsed"`
	Gate           string        `json:"gate"`
	Delivery       string        `json:"delivery"`
}

type QueuedTask struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	Source string `json:"source"`
	Status string `json:"status"`
}

type StageTransition struct {
	RunID  string    `json:"run_id"`
	TaskID string    `json:"task_id"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
}

// collectSnapshot lê o estado local e devolve as runs ativas e as tarefas na
// fila. Erros de leitura são silenciosos: a observabilidade nunca derruba o
// stop e devolve slices vazios (nunca nil).
func collectSnapshot(cfg *config.Config, now time.Time) ([]ActiveRun, []QueuedTask) {
	if cfg == nil {
		return []ActiveRun{}, []QueuedTask{}
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		return []ActiveRun{}, []QueuedTask{}
	}
	records := store.All()

	queued := make([]QueuedTask, 0)
	for _, record := range records {
		if record.Status == "queued" && record.RunID == "" {
			queued = append(queued, QueuedTask{
				TaskID: record.ID,
				Title:  record.Title,
				Source: record.Source,
				Status: record.Status,
			})
		}
	}

	// Deduplica por RunID mantendo o registro com UpdatedAt mais recente e a
	// posição da primeira ocorrência em store.All().
	candidates := make([]state.TaskRecord, 0)
	index := make(map[string]int)
	for _, record := range records {
		if record.RunID == "" || control.IsTerminalStatus(record.Status) {
			continue
		}
		if pos, ok := index[record.RunID]; ok {
			if record.UpdatedAt.After(candidates[pos].UpdatedAt) {
				candidates[pos] = record
			}
			continue
		}
		index[record.RunID] = len(candidates)
		candidates = append(candidates, record)
	}

	runs := make([]ActiveRun, 0, len(candidates))
	for _, record := range candidates {
		runs = append(runs, buildActiveRun(cfg, record, now))
	}
	return runs, queued
}

// buildActiveRun enriquece o registro do store com run.json quando disponível.
// run.json ausente, parcial ou inválido mantém apenas os dados do store.
func buildActiveRun(cfg *config.Config, record state.TaskRecord, now time.Time) ActiveRun {
	run := ActiveRun{
		RunID:  record.RunID,
		TaskID: record.ID,
		Title:  record.Title,
		Status: record.Status,
	}
	loaded, err := pipeline.LoadRun(cfg, record.RunID)
	if err != nil {
		return run
	}
	if run.TaskID == "" {
		run.TaskID = loaded.Task.ExternalID
	}
	if run.Title == "" {
		run.Title = loaded.Task.Title
	}
	run.Stage = loaded.Stage
	if loaded.Status != "" {
		run.Status = loaded.Status
	}
	run.Gate = scaledGate(loaded)
	if loaded.Delivery != nil {
		run.Delivery = loaded.Delivery.Status
	}
	if start, ok := stageStart(loaded); ok {
		startedAt := start
		run.StageStartedAt = &startedAt
		if now.After(start) {
			run.Elapsed = now.Sub(start)
		}
	}
	return run
}

// stageStart devolve o início do estágio atual, caindo para CreatedAt quando o
// estágio não tem StartedAt.
func stageStart(run *pipeline.RunState) (time.Time, bool) {
	if run == nil {
		return time.Time{}, false
	}
	for i := range run.Stages {
		if run.Stages[i].Name == run.Stage && !run.Stages[i].StartedAt.IsZero() {
			return run.Stages[i].StartedAt, true
		}
	}
	if !run.CreatedAt.IsZero() {
		return run.CreatedAt, true
	}
	return time.Time{}, false
}

// scaledGate replica a ordem de mcpserver.escalatedGate sem criar dependência
// invertida do pacote.
func scaledGate(run *pipeline.RunState) string {
	if run == nil {
		return ""
	}
	for _, gate := range []string{"spec", "plan", "intake", "size"} {
		if strings.EqualFold(run.Gates[gate], "escalated") {
			return gate
		}
	}
	return ""
}
