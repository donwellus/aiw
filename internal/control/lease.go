package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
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

// pruneLocked remove leases órfãos (mtime mais antigo que o TTL) que não
// estejam em posse deste processo.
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
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	if now.Sub(info.ModTime()) <= l.ttl {
		return
	}
	_ = os.Remove(path)
}

func leaseKey(operation *Operation) string {
	if operation == nil || operation.Action == ActionResumeAll {
		return ""
	}
	return operation.RunID
}
