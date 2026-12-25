package mcpserver

import (
	"context"
	"fmt"
	"slices"

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/dependency"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

// syncDependencies reconcilia o estado local da tarefa com as dependências
// recém-gravadas na fonte, sem esperar o próximo ciclo de coleta.
func (s *Server) syncDependencies(ctx context.Context, src source.Source, sourceName, issueID string, deps []string) (state.TaskRecord, bool, error) {
	deps = source.NormalizeDependencies(deps)
	current, found := s.store.Get(sourceName, issueID)

	var fetched *source.Task
	needFetch := !found || current.Title == "" || current.ContentHash == "" || current.Key == ""
	if needFetch {
		task, err := src.Fetch(ctx, source.Ref{Source: sourceName, ID: issueID})
		if err != nil {
			if !found {
				return state.TaskRecord{}, false, fmt.Errorf("erro ao materializar tarefa %s: %w", issueID, err)
			}
			// Registro existente mas incompleto: segue com os campos atuais.
		} else {
			fetched = task
			if !found && task.ClaimKey != "" {
				if byKey, ok := s.store.FindByKey(task.ClaimKey); ok {
					current, found = byKey, true
				}
			}
		}
	}

	target := &source.Task{Source: sourceName, ExternalID: issueID, DependsOn: deps}
	if fetched != nil {
		target.ClaimKey = fetched.ClaimKey
	} else if found {
		target.ClaimKey = current.Key
	}

	result := dependency.New(s.cfg, s.store, src).EvaluateScoped(
		ctx, map[string]*source.Task{issueID: target}, target,
		dependency.Scope{Source: sourceName, Repo: codebase.SelectPath(s.cfg, "")})

	record := applyDependencyResult(current, result, deps, fetched, sourceName, issueID)
	if found && sameTaskRecord(current, record) {
		return record, false, nil
	}
	if err := s.store.Put(record); err != nil {
		return state.TaskRecord{}, false, err
	}
	return record, true, nil
}

// applyDependencyResult compõe o TaskRecord final a partir do registro atual e
// do resultado da avaliação, respeitando o mapa fechado de status do spec.
func applyDependencyResult(current state.TaskRecord, result dependency.Result, deps []string, fetched *source.Task, sourceName, issueID string) state.TaskRecord {
	record := current
	record.Source = sourceName
	record.ID = issueID
	record.DependsOn = append([]string(nil), deps...)
	if fetched != nil {
		if record.Key == "" {
			record.Key = fetched.ClaimKey
		}
		if record.Title == "" {
			record.Title = fetched.Title
		}
		if record.ContentHash == "" {
			record.ContentHash = fetched.ContentHash
		}
	}
	if record.Key == "" {
		record.Key = sourceName + ":" + issueID
	}
	switch record.Status {
	case "", "todo", "queued", "blocked":
		if result.Blocked {
			record.Status = "blocked"
			record.BlockedBy = append([]string(nil), result.BlockedBy...)
			record.BlockedReason = result.Reason
		} else {
			if record.Status != "queued" {
				record.Status = "todo"
			}
			record.BlockedBy = nil
			record.BlockedReason = ""
		}
	case "paused":
		if result.Blocked {
			record.BlockedBy = append([]string(nil), result.BlockedBy...)
			record.BlockedReason = result.Reason
		} else {
			record.BlockedBy = nil
			record.BlockedReason = ""
		}
	}
	return record
}

// sameTaskRecord compara os campos relevantes ignorando UpdatedAt, seguindo o
// mesmo critério de runner.sameBlockedRecord.
func sameTaskRecord(left, right state.TaskRecord) bool {
	return left.Key == right.Key &&
		left.Source == right.Source &&
		left.ID == right.ID &&
		left.Title == right.Title &&
		left.Status == right.Status &&
		left.RunID == right.RunID &&
		left.ContentHash == right.ContentHash &&
		slices.Equal(left.DependsOn, right.DependsOn) &&
		slices.Equal(left.BlockedBy, right.BlockedBy) &&
		left.BlockedReason == right.BlockedReason
}
