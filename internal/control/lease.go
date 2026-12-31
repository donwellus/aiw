package control

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/process"
)

// ErrInvalidRunID é retornado quando um run_id inseguro é usado para compor o
// caminho do lease.
var ErrInvalidRunID = errors.New("run_id inválido")

// errGlobalLeaseRequired indica que o caminho interno de fan-out do resume_all
// foi chamado por uma instância que não detém o lease global.
var errGlobalLeaseRequired = errors.New("lease global não está em posse deste processo")

const defaultLeaseTTL = 2 * time.Hour

// runLeases coordena leases em filesystem por run (e um lease global para
// resume_all). O lease global cobre apenas o enfileiramento das filhas de
// resume_all; cada filha executa sob o lease da própria run. A exclusão mútua
// intra-processo é garantida pelo mutex.
type runLeases struct {
	mu    sync.Mutex
	base  string
	runs  string
	ttl   time.Duration
	held  map[string]bool
	clock func() time.Time
}

type leaseMetadata struct {
	RunID     string    `json:"run_id"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

func newRunLeases(cfg *config.Config) (*runLeases, error) {
	base := filepath.Join(cfg.DataDir(), "control", "locks")
	runs := filepath.Join(base, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return nil, err
	}
	ttl := cfg.Defaults.ClaimTTL.Std()
	if ttl <= 0 {
		ttl = defaultLeaseTTL
	}
	return &runLeases{
		base:  base,
		runs:  runs,
		ttl:   ttl,
		held:  map[string]bool{},
		clock: time.Now,
	}, nil
}

func (l *runLeases) path(runID string) (string, error) {
	if runID == "" {
		return filepath.Join(l.base, "global.lock"), nil
	}
	if err := ValidateRunID(runID); err != nil {
		return "", ErrInvalidRunID
	}
	return filepath.Join(l.runs, runID+".lock"), nil
}

// Acquire tenta obter o lease da run (runID == "" é o lease global de
// resume_all). A checagem e a criação ocorrem sob o mesmo mutex.
func (l *runLeases) Acquire(runID string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	return l.acquireLocked(runID, true)
}

// acquireRunUnderGlobal adquire apenas o lease da run filha de resume_all.
// Exige que esta instância já detenha o lease global; não consulta
// global.lock, pois o próprio pai o detém. Uso restrito a runResumeAll.
func (l *runLeases) acquireRunUnderGlobal(runID string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held[""] {
		return false, errGlobalLeaseRequired
	}
	if runID == "" {
		return false, ErrInvalidRunID
	}
	l.pruneLocked()
	return l.acquireLocked(runID, false)
}

// acquireLocked cria o arquivo de lease em O_CREATE|O_EXCL. Pressupõe l.mu
// travado. checkGlobal controla a checagem cruzada com global.lock; o caminho
// de fan-out do resume_all passa false porque o chamador é o dono do global.
func (l *runLeases) acquireLocked(runID string, checkGlobal bool) (bool, error) {
	path, err := l.path(runID)
	if err != nil {
		return false, err
	}

	if runID == "" {
		busy, err := l.hasRunLeasesLocked()
		if err != nil {
			return false, err
		}
		if busy {
			return false, nil
		}
	} else if checkGlobal {
		if _, err := os.Stat(filepath.Join(l.base, "global.lock")); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	metadata := leaseMetadata{RunID: runID, PID: os.Getpid(), StartedAt: l.clock().UTC()}
	data, err := jsonfile.Marshal(metadata)
	if err == nil {
		_, err = file.Write(data)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return false, err
	}
	l.held[runID] = true
	return true, nil
}

// Release remove o lease (best effort).
func (l *runLeases) Release(runID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, runID)
	path, err := l.path(runID)
	if err != nil {
		return
	}
	_ = os.Remove(path)
}

// Renew atualiza o mtime do lease, apenas se ele estiver em posse deste
// processo (best effort).
func (l *runLeases) Renew(runID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held[runID] {
		return
	}
	path, err := l.path(runID)
	if err != nil {
		return
	}
	now := l.clock()
	_ = os.Chtimes(path, now, now)
}

func (l *runLeases) hasRunLeasesLocked() (bool, error) {
	entries, err := os.ReadDir(l.runs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		return true, nil
	}
	return false, nil
}

// pruneLocked remove leases órfãos (PID morto ou mtime mais antigo que o TTL)
// que não estejam em posse deste processo.
func (l *runLeases) pruneLocked() {
	now := l.clock()
	l.pruneFileLocked(filepath.Join(l.base, "global.lock"), "", now)
	entries, err := os.ReadDir(l.runs)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		runID := strings.TrimSuffix(entry.Name(), ".lock")
		l.pruneFileLocked(filepath.Join(l.runs, entry.Name()), runID, now)
	}
}

func (l *runLeases) pruneFileLocked(path, runID string, now time.Time) {
	if l.held[runID] {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	if l.leaseFileLive(path, now) {
		return
	}
	_ = os.Remove(path)
}

// leaseFileLive informa se o arquivo existe e está vivo: dentro do TTL e, se
// houver PID no metadata, com processo vivo.
func (l *runLeases) leaseFileLive(path string, now time.Time) bool {
	if l == nil {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if now.IsZero() {
		now = l.clock()
	}
	if now.Sub(info.ModTime()) > l.ttl {
		return false
	}
	data, err := os.ReadFile(path)
	if err == nil {
		var meta leaseMetadata
		if json.Unmarshal(data, &meta) == nil && meta.PID > 0 && !process.Alive(meta.PID) {
			return false
		}
	}
	return true
}

func (l *runLeases) metadataAt(path string) (leaseMetadata, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return leaseMetadata{}, false
	}
	var meta leaseMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return leaseMetadata{}, false
	}
	return meta, true
}

type releasedLease struct {
	key    string
	reason string
	pid    int
}

// pruneOrphansDetailed remove leases órfãos (global e por run) que não estão
// em posse deste processo nem vivos, devolvendo chave, motivo e PID.
func (l *runLeases) pruneOrphansDetailed(now time.Time) []releasedLease {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.IsZero() {
		now = l.clock()
	}
	released := make([]releasedLease, 0)
	tryRemove := func(path, key string) {
		if l.held[key] {
			return
		}
		if _, err := os.Stat(path); err != nil {
			return
		}
		if l.leaseFileLive(path, now) {
			return
		}
		reason := "ttl_expirado"
		pid := 0
		if meta, ok := l.metadataAt(path); ok {
			pid = meta.PID
			if meta.PID > 0 && !process.Alive(meta.PID) {
				reason = "pid_morto"
			}
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return
		}
		released = append(released, releasedLease{key: key, reason: reason, pid: pid})
	}
	tryRemove(filepath.Join(l.base, "global.lock"), "")
	entries, err := os.ReadDir(l.runs)
	if err != nil {
		return released
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		key := strings.TrimSuffix(entry.Name(), ".lock")
		tryRemove(filepath.Join(l.runs, entry.Name()), key)
	}
	return released
}

func (l *runLeases) pruneOrphans(now time.Time) []string {
	detailed := l.pruneOrphansDetailed(now)
	keys := make([]string, 0, len(detailed))
	for _, item := range detailed {
		keys = append(keys, item.key)
	}
	return keys
}

func leaseKey(operation *Operation) string {
	if operation == nil || operation.Action == ActionResumeAll {
		return ""
	}
	return operation.RunID
}

// inspectLease informa se o arquivo de lease existe e se está vivo (não
// expirado e, quando há PID no metadata, com processo vivo).
func (l *runLeases) inspectLease(runID string, now time.Time) (exists bool, live bool) {
	if l == nil {
		return false, false
	}
	path, err := l.path(runID)
	if err != nil {
		return false, false
	}
	if _, err := os.Stat(path); err != nil {
		return false, false
	}
	exists = true
	if now.IsZero() {
		now = l.clock()
	}
	return exists, l.leaseFileLive(path, now)
}

// PruneOrphanLeases remove leases órfãos (PID morto ou TTL vencido) que não
// estejam em posse deste processo e devolve as chaves removidas ("" é o
// lease global).
func (s *OperationStore) PruneOrphanLeases(now time.Time) []string {
	if s == nil || s.leases == nil {
		return nil
	}
	return s.leases.pruneOrphans(now)
}

// ReleaseLeaseIfDead remove o lease da run somente se existir e não estiver
// vivo (PID morto ou TTL vencido), sem tocar em lease desta instância.
func (s *OperationStore) ReleaseLeaseIfDead(runID string, now time.Time) bool {
	if s == nil || s.leases == nil {
		return false
	}
	l := s.leases
	l.mu.Lock()
	defer l.mu.Unlock()
	path, err := l.path(runID)
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); err != nil {
		return false
	}
	if l.leaseFileLive(path, now) {
		return false
	}
	if err := os.Remove(path); err != nil {
		return false
	}
	delete(l.held, runID)
	return true
}

// LeaseLive informa se há lease válido para a run.
func (s *OperationStore) LeaseLive(runID string, now time.Time) bool {
	if s == nil || s.leases == nil {
		return false
	}
	_, live := s.leases.inspectLease(runID, now)
	return live
}

// FailOrphanOperation marca uma operação remanescente de processo encerrado
// como falha/interrompida e libera o lease.
func (s *OperationStore) FailOrphanOperation(id, reason string) error {
	operation, err := s.Get(id)
	if err != nil {
		return err
	}
	if operation.Status != StatusQueued && operation.Status != StatusRunning {
		return nil
	}
	if reason == "" {
		reason = "operação interrompida (processo encerrado)"
	}
	result := map[string]any{"interrupted": true, "orphan": true, "reason": reason}
	if err := s.finish(id, StatusFailed, result, reason, false); err != nil {
		return err
	}
	s.ReleaseLeaseIfDead(leaseKey(operation), time.Now().UTC())
	return nil
}
