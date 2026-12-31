package control

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
)

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"

	ActionResume         = "resume"
	ActionResumeAll      = "resume_all"
	ActionRerun          = "rerun"
	ActionRefine         = "refine"
	ActionScopeAmend     = "scope_amend"
	ActionMerge          = "merge"
	ActionSyncBranch     = "sync_branch"
	ActionBaseUpdate     = "base_update"
	ActionDeliveryPoll   = "delivery_poll"
	ActionReviewDecision = "review_decision"
)

type Operation struct {
	ID          string         `json:"id"`
	Action      string         `json:"action"`
	RunID       string         `json:"run_id,omitempty"`
	Status      string         `json:"status"`
	Priority    int            `json:"priority,omitempty"`
	Args        map[string]any `json:"args,omitempty"`
	RequestedAt time.Time      `json:"requested_at"`
	StartedAt   *time.Time     `json:"started_at,omitempty"`
	FinishedAt  *time.Time     `json:"finished_at,omitempty"`
	Result      map[string]any `json:"result,omitempty"`
	Error       string         `json:"error,omitempty"`
}

type OperationStore struct {
	dir    string
	leases *runLeases
}

func OpenOperationStore(cfg *config.Config) (*OperationStore, error) {
	dir := filepath.Join(cfg.DataDir(), "control", "operations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	leases, err := newRunLeases(cfg)
	if err != nil {
		return nil, err
	}
	return &OperationStore{dir: dir, leases: leases}, nil
}

func (s *OperationStore) AcquireLease(runID string) (bool, error) {
	return s.leases.Acquire(runID)
}

func (s *OperationStore) ReleaseLease(runID string) {
	s.leases.Release(runID)
}

func (s *OperationStore) RenewLease(runID string) {
	s.leases.Renew(runID)
}

func (s *OperationStore) Dir() string {
	return s.dir
}

func (s *OperationStore) Enqueue(action, runID string, args map[string]any, priority ...int) (*Operation, error) {
	if !validAction(action) {
		return nil, fmt.Errorf("ação de operação desconhecida: %s", action)
	}
	operation := newQueuedOperation(action, runID, args, priority...)
	if err := s.write(operation); err != nil {
		return nil, err
	}
	return operation, nil
}

// optionalPriority devolve a prioridade opcional informada (no máximo um
// valor) com ausência equivalente a 0.
func optionalPriority(priorities []int) int {
	if len(priorities) == 0 {
		return 0
	}
	return priorities[0]
}

// newQueuedOperation monta a operação inicial na fila.
func newQueuedOperation(action, runID string, args map[string]any, priority ...int) *Operation {
	return &Operation{
		ID:          newOperationID(),
		Action:      action,
		RunID:       runID,
		Status:      StatusQueued,
		Priority:    optionalPriority(priority),
		Args:        args,
		RequestedAt: time.Now().UTC(),
	}
}

// validAction lista as ações de controle aceitas pela fila.
func validAction(action string) bool {
	switch action {
	case ActionResume, ActionResumeAll, ActionRerun, ActionRefine, ActionScopeAmend, ActionMerge, ActionSyncBranch, ActionBaseUpdate, ActionDeliveryPoll, ActionReviewDecision:
		return true
	default:
		return false
	}
}

// EnqueueIfIdle enfileira somente se não houver operação queued/running para a
// própria run. A recusa é por operação/lease da run; um resume_all apenas
// queued não bloqueia outra run. Durante o enfileiramento do resume_all,
// Acquire ainda encontra o lease global e recusa chamadas externas. A checagem,
// o prepare e a publicação da operação acontecem sob o lease por run, o mesmo
// usado por ClaimNext, o que serializa também entre processos. prepare, quando
// não nil, roda depois da checagem de idle e ANTES de a operação ficar visível
// ao executor.
func (s *OperationStore) EnqueueIfIdle(action, runID string, args map[string]any, prepare func() error, priority ...int) (*Operation, bool, error) {
	if !validAction(action) {
		return nil, false, fmt.Errorf("ação de operação desconhecida: %s", action)
	}
	if strings.TrimSpace(runID) == "" {
		return nil, false, errors.New("run_id obrigatório para enfileiramento condicional")
	}
	acquired, err := s.leases.Acquire(runID)
	if err != nil {
		return nil, false, err
	}
	if !acquired {
		return nil, false, nil
	}
	defer s.leases.Release(runID)

	operations, err := s.List(0)
	if err != nil {
		return nil, false, err
	}
	for _, operation := range operations {
		if operation.Status != StatusQueued && operation.Status != StatusRunning {
			continue
		}
		if operation.RunID == runID {
			return nil, false, nil
		}
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return nil, false, err
		}
	}
	operation := newQueuedOperation(action, runID, args, priority...)
	if err := s.write(operation); err != nil {
		return nil, false, err
	}
	return operation, true, nil
}

// enqueueResumeAllChild é exclusivo do fan-out de resume_all. Só funciona na
// instância que detém o lease global; adquire o lease da run, checa operação
// ativa daquela run, grava a filha e libera o lease da run antes de retornar.
// Não é API pública e não deve ser usado por ClaimNext, MCP ou CLI.
func (s *OperationStore) enqueueResumeAllChild(runID string, args map[string]any) (*Operation, bool, error) {
	if err := ValidateRunID(runID); err != nil {
		return nil, false, err
	}
	acquired, err := s.leases.acquireRunUnderGlobal(runID)
	if err != nil {
		return nil, false, err
	}
	if !acquired {
		return nil, false, nil
	}
	defer s.leases.Release(runID)

	operations, err := s.List(0)
	if err != nil {
		return nil, false, err
	}
	for _, operation := range operations {
		if operation.Status != StatusQueued && operation.Status != StatusRunning {
			continue
		}
		if operation.RunID == runID {
			return nil, false, nil
		}
	}

	operation := newQueuedOperation(ActionResume, runID, args)
	if err := s.write(operation); err != nil {
		return nil, false, err
	}
	return operation, true, nil
}

func (s *OperationStore) Get(id string) (*Operation, error) {
	if !ValidOperationID(id) {
		return nil, errors.New("operation_id inválido")
	}
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, err
	}
	var operation Operation
	if err := json.Unmarshal(data, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (s *OperationStore) List(limit int) ([]Operation, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	operations := make([]Operation, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if !ValidOperationID(id) {
			continue
		}
		operation, err := s.Get(id)
		if err != nil {
			continue
		}
		operations = append(operations, *operation)
	}
	sort.Slice(operations, func(i, j int) bool {
		if !operations[i].RequestedAt.Equal(operations[j].RequestedAt) {
			return operations[i].RequestedAt.After(operations[j].RequestedAt)
		}
		return operations[i].ID > operations[j].ID
	})
	if limit > 0 && len(operations) > limit {
		operations = operations[:limit]
	}
	return operations, nil
}

func (s *OperationStore) HasActive(action, runID string) bool {
	operations, err := s.List(0)
	if err != nil {
		return false
	}
	for _, operation := range operations {
		if operation.Action != action || operation.RunID != runID {
			continue
		}
		if operation.Status == StatusQueued || operation.Status == StatusRunning {
			return true
		}
	}
	return false
}

func (s *OperationStore) ClaimNext() (*Operation, error) {
	operations, err := s.List(0)
	if err != nil {
		return nil, err
	}
	// A fila canônica ordena por prioridade desc, RequestedAt asc e ID asc.
	// seen guarda a chave de lease (run) da operação elegível mais antiga já
	// encontrada, garantindo FIFO dentro da mesma run mesmo com vários workers.
	seen := map[string]bool{}
	canonical := queuedCanonical(operations)
	for i := range canonical {
		operation := &canonical[i]
		if operation.Status != StatusQueued {
			continue
		}
		key := leaseKey(operation)
		if seen[key] {
			continue
		}
		seen[key] = true
		claimPath := s.claimPath(operation.ID)
		file, err := os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, err
		}
		_ = file.Close()
		stored, loadErr := s.Get(operation.ID)
		if loadErr != nil || stored.Status != StatusQueued {
			_ = os.Remove(claimPath)
			continue
		}
		if key != "" {
			if err := ValidateRunID(key); err != nil {
				now := time.Now().UTC()
				stored.Status = StatusFailed
				stored.FinishedAt = &now
				stored.Error = "run_id inválido"
				_ = s.write(stored)
				_ = os.Remove(claimPath)
				continue
			}
		}
		acquired, err := s.leases.Acquire(key)
		if err != nil {
			_ = os.Remove(claimPath)
			return nil, err
		}
		if !acquired {
			_ = os.Remove(claimPath)
			continue
		}
		stored, loadErr = s.Get(operation.ID)
		if loadErr != nil || stored.Status != StatusQueued {
			_ = os.Remove(claimPath)
			s.leases.Release(key)
			continue
		}
		now := time.Now().UTC()
		stored.Status = StatusRunning
		stored.StartedAt = &now
		if err := s.write(stored); err != nil {
			_ = os.Remove(claimPath)
			s.leases.Release(key)
			return nil, err
		}
		return stored, nil
	}
	return nil, nil
}

func (s *OperationStore) Finish(id, status string, result map[string]any, errMessage string) error {
	return s.finish(id, status, result, errMessage, true)
}

func (s *OperationStore) finish(id, status string, result map[string]any, errMessage string, releaseOwnedLease bool) error {
	operation, err := s.Get(id)
	if err != nil {
		return err
	}
	if releaseOwnedLease {
		defer s.leases.Release(leaseKey(operation))
	}
	now := time.Now().UTC()
	operation.Status = status
	operation.FinishedAt = &now
	operation.Result = result
	operation.Error = errMessage
	if err := s.write(operation); err != nil {
		return err
	}
	_ = os.Remove(s.claimPath(id))
	_ = os.Remove(s.cancelPath(id))
	return nil
}

func (s *OperationStore) Cancel(id string) (*Operation, error) {
	if !ValidOperationID(id) {
		return nil, errors.New("operation_id inválido")
	}
	operation, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	switch operation.Status {
	case StatusQueued:
		claimPath := s.claimPath(id)
		file, claimErr := os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if claimErr == nil {
			_ = file.Close()
			now := time.Now().UTC()
			operation.Status = StatusCanceled
			operation.FinishedAt = &now
			if err := s.write(operation); err != nil {
				_ = os.Remove(claimPath)
				return nil, err
			}
			_ = os.Remove(claimPath)
			return operation, nil
		}
		if !errors.Is(claimErr, os.ErrExist) {
			return nil, claimErr
		}
		if err := s.writeCancelMarker(id); err != nil {
			return nil, err
		}
		return operation, nil
	case StatusRunning:
		if err := s.writeCancelMarker(id); err != nil {
			return nil, err
		}
		return operation, nil
	case StatusSucceeded, StatusFailed, StatusCanceled:
		return operation, fmt.Errorf("operação %s já finalizada com status %s", id, operation.Status)
	default:
		return nil, fmt.Errorf("status de operação desconhecido: %s", operation.Status)
	}
}

// SetPriority altera a prioridade de uma operação ainda queued, preservando
// RequestedAt e demais campos. A transição é serializada com ClaimNext e
// Cancel pelo marker .claim por operação, sem exigir o lease da run.
func (s *OperationStore) SetPriority(operationID string, priority int) (*Operation, error) {
	if !ValidOperationID(operationID) {
		return nil, errors.New("operation_id inválido")
	}
	operation, err := s.Get(operationID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("operação %s não encontrada", operationID)
		}
		return nil, err
	}
	if err := validatePriorityStatus(operation, operationID); err != nil {
		return nil, err
	}
	claimPath := s.claimPath(operationID)
	file, err := os.OpenFile(claimPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		operation, readErr := s.Get(operationID)
		if readErr != nil {
			return nil, readErr
		}
		if statusErr := validatePriorityStatus(operation, operationID); statusErr != nil {
			return nil, statusErr
		}
		return nil, fmt.Errorf("operação %s está em transição de claim/cancelamento; tente novamente", operationID)
	}
	_ = file.Close()
	defer os.Remove(claimPath)

	operation, err = s.Get(operationID)
	if err != nil {
		return nil, err
	}
	if err := validatePriorityStatus(operation, operationID); err != nil {
		return nil, err
	}
	operation.Priority = priority
	if err := s.write(operation); err != nil {
		return nil, err
	}
	return operation, nil
}

func validatePriorityStatus(operation *Operation, operationID string) error {
	switch operation.Status {
	case StatusQueued:
		return nil
	case StatusRunning, StatusSucceeded, StatusFailed, StatusCanceled:
		return fmt.Errorf("operação %s não está queued (status %s); apenas operações queued podem ter prioridade alterada", operationID, operation.Status)
	default:
		return fmt.Errorf("status de operação desconhecido: %s", operation.Status)
	}
}

func (s *OperationStore) CancelRequested(id string) bool {
	_, err := os.Stat(s.cancelPath(id))
	return err == nil
}

func (s *OperationStore) write(operation *Operation) error {
	data, err := jsonfile.MarshalIndent(operation, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.path(operation.ID), data)
}

func (s *OperationStore) writeCancelMarker(id string) error {
	return os.WriteFile(s.cancelPath(id), []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o644)
}

func (s *OperationStore) path(id string) string {
	return filepath.Join(s.dir, id+".json")
}

func (s *OperationStore) claimPath(id string) string {
	return filepath.Join(s.dir, id+".claim")
}

func (s *OperationStore) cancelPath(id string) string {
	return filepath.Join(s.dir, id+".cancel")
}

func ValidOperationID(id string) bool {
	if !strings.HasPrefix(id, "op-") || len(id) < 4 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return false
	}
	return true
}

func newOperationID() string {
	buffer := make([]byte, 4)
	if _, err := rand.Read(buffer); err != nil {
		return "op-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "op-" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(buffer)
}

func atomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".op-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
