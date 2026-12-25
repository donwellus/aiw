package clean

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/pipeline"
)

// RecordFileName é o nome do último resultado de cleanup no control dir.
const RecordFileName = "cleanup.json"

// Record é o último resultado persistido em .aiw/control/cleanup.json.
type Record struct {
	UpdatedAt time.Time `json:"updated_at"`
	Trigger   string    `json:"trigger"`
	RunID     string    `json:"run_id,omitempty"`
	DryRun    bool      `json:"dry_run"`
	Summary   Summary   `json:"summary"`
	Actions   []Action  `json:"actions"`
	Errors    []string  `json:"errors,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

// RecordPath devolve o caminho do último resultado para o root do config.
func RecordPath(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return filepath.Join(cfg.DataDir(), "control", RecordFileName)
}

// ReadRecord lê o último resultado. Arquivo ausente, JSON inválido ou erro de
// leitura devolvem (Record{}, false) sem falhar o comando.
func ReadRecord(cfg *config.Config) (Record, bool) {
	path := RecordPath(cfg)
	if path == "" {
		return Record{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, false
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return Record{}, false
	}
	return record, true
}

func normalizeTrigger(trigger string) string {
	switch trigger {
	case "manual", "on_success", "sweep":
		return trigger
	default:
		return "manual"
	}
}

func recordAndEmit(cfg *config.Config, opts Options, result *Result) {
	if opts.Record == nil {
		return
	}
	trigger := normalizeTrigger(opts.Record.Trigger)
	if err := persistRecord(cfg, trigger, opts.OnlyRunID, result, ""); err != nil {
		result.Errors = append(result.Errors, err.Error())
	}
	result.Errors = append(result.Errors, emitResultEvents(cfg, trigger, result)...)
}

// RecordSkip registra um skip de nível superior (pausa/drain, run ausente) e
// emite cleanup.skipped. É best-effort: falhas vão para Result.Errors.
func RecordSkip(cfg *config.Config, trigger, runID, reason string) *Result {
	result := &Result{Actions: []Action{}}
	if runID != "" {
		addAction(result, Action{
			RunID:          runID,
			WorktreeAction: "skip",
			BranchAction:   "skip",
			Reason:         reason,
		})
	}
	normalized := normalizeTrigger(trigger)
	if err := persistRecord(cfg, normalized, runID, result, reason); err != nil {
		result.Errors = append(result.Errors, err.Error())
	}
	result.Errors = append(result.Errors, emitTopLevelSkip(cfg, normalized, runID, reason, "", result)...)
	return result
}

// RecordError registra uma falha fatal do cleanup (por exemplo, loadRuns) e
// emite cleanup.skipped. Nunca altera o status da run.
func RecordError(cfg *config.Config, trigger, runID string, cause error) *Result {
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	result := &Result{Actions: []Action{}, Summary: Summary{Errors: 1}}
	if message != "" {
		result.Errors = append(result.Errors, message)
	}
	normalized := normalizeTrigger(trigger)
	if err := persistRecord(cfg, normalized, runID, result, ""); err != nil {
		result.Errors = append(result.Errors, err.Error())
	}
	result.Errors = append(result.Errors, emitTopLevelSkip(cfg, normalized, runID, "", message, result)...)
	return result
}

func persistRecord(cfg *config.Config, trigger, runID string, result *Result, reason string) error {
	if cfg == nil || result == nil {
		return nil
	}
	actions := result.Actions
	if actions == nil {
		actions = []Action{}
	}
	record := Record{
		UpdatedAt: time.Now().UTC(),
		Trigger:   trigger,
		RunID:     runID,
		DryRun:    result.DryRun,
		Summary:   result.Summary,
		Actions:   actions,
		Errors:    append([]string(nil), result.Errors...),
		Reason:    reason,
	}
	data, err := jsonfile.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	path := RecordPath(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cleanup-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func emitResultEvents(cfg *config.Config, trigger string, result *Result) []string {
	if cfg == nil || result == nil {
		return nil
	}
	var failures []string
	for _, action := range result.Actions {
		removal := action.WorktreeAction == "remove" || action.BranchAction == "delete"
		skipped := action.WorktreeAction == "skip" || action.BranchAction == "skip" || action.Error != ""
		name := ""
		switch {
		case removal:
			name = daemonevents.EventCleanupDone
		case skipped:
			name = daemonevents.EventCleanupSkipped
		default:
			continue
		}
		meta := map[string]any{
			"trigger":         trigger,
			"dry_run":         result.DryRun,
			"status":          action.Status,
			"worktree_action": action.WorktreeAction,
			"branch_action":   action.BranchAction,
			"reason":          action.Reason,
			"error":           action.Error,
			"summary":         summaryMeta(result.Summary),
		}
		if action.RunID != "" {
			meta["run_id"] = action.RunID
		}
		failures = append(failures, appendEvent(cfg, action.RunID, name, meta)...)
	}
	return failures
}

func emitTopLevelSkip(cfg *config.Config, trigger, runID, reason, errMessage string, result *Result) []string {
	if cfg == nil || result == nil {
		return nil
	}
	meta := map[string]any{
		"trigger": trigger,
		"dry_run": result.DryRun,
		"reason":  reason,
		"error":   errMessage,
		"summary": summaryMeta(result.Summary),
	}
	if runID != "" {
		meta["run_id"] = runID
	}
	return appendEvent(cfg, runID, daemonevents.EventCleanupSkipped, meta)
}

func appendEvent(cfg *config.Config, runID, name string, meta map[string]any) []string {
	var failures []string
	if err := daemonevents.Append(cfg, daemonevents.Event{Name: name, Meta: meta}); err != nil {
		failures = append(failures, fmt.Sprintf("evento %s: %v", name, err))
	}
	if runID != "" {
		pipeline.AppendRunEvent(cfg, runID, name, meta)
	}
	return failures
}

func summaryMeta(summary Summary) map[string]any {
	return map[string]any{
		"runs":              summary.Runs,
		"worktrees_removed": summary.WorktreesRemoved,
		"branches_deleted":  summary.BranchesDeleted,
		"worktrees_skipped": summary.WorktreesSkipped,
		"branches_skipped":  summary.BranchesSkipped,
		"superseded":        summary.Superseded,
		"errors":            summary.Errors,
	}
}
