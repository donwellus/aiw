// Package draining implementa o estado persistido de uma parada graciosa
// (drain) do daemon. O estado é distinto de .aiw/PAUSE: o drain é reversível e
// pode ser limpo a qualquer momento, enquanto PAUSE representa uma pausa
// intencional do operador.
package draining

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/jsonfile"
)

const (
	FileName            = "draining.json"
	LockName            = "drain.lock"
	TransitionLockName  = "drain-transition.lock"
	transitionLockWait  = 2 * time.Second
	transitionLockStale = 10 * time.Second
)

// ErrInProgress é retornado ao tentar adquirir o lock quando já há um
// stop/restart em andamento.
var ErrInProgress = errors.New("já existe stop/restart em andamento")

// ErrDrainNotActive indica que não há estado de drain ativo para confirmar o
// commit da drenagem.
var ErrDrainNotActive = errors.New("draining não está ativo")

// State é o conteúdo de draining.json.
type State struct {
	RequestID     string    `json:"request_id,omitempty"`
	PID           int       `json:"pid,omitempty"`
	RequesterPID  int       `json:"requester_pid,omitempty"`
	RequestedAt   time.Time `json:"requested_at"`
	DeadlineAt    time.Time `json:"deadline_at,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Timeout       string    `json:"timeout,omitempty"`
	TimeoutOrigin string    `json:"timeout_origin,omitempty"`
	CommittedAt   time.Time `json:"committed_at,omitempty"`
}

func controlDir(dataDir string) string {
	return filepath.Join(dataDir, "control")
}

// Path retorna o caminho de draining.json para um data dir.
func Path(dataDir string) string {
	return filepath.Join(controlDir(dataDir), FileName)
}

// LockPath retorna o caminho do lock compartilhado de stop/restart.
func LockPath(dataDir string) string {
	return filepath.Join(controlDir(dataDir), LockName)
}

// TransitionLockPath retorna o caminho do lock curto de transição de estado do
// drain (separado do drain.lock, que pertence ao processo do restart).
func TransitionLockPath(dataDir string) string {
	return filepath.Join(controlDir(dataDir), TransitionLockName)
}

// Write grava o estado de forma atômica.
func Write(dataDir string, state State) error {
	if dataDir == "" {
		return errors.New("data dir vazio")
	}
	if state.RequestedAt.IsZero() {
		state.RequestedAt = time.Now().UTC()
	}
	if err := os.MkdirAll(controlDir(dataDir), 0o755); err != nil {
		return err
	}
	data, err := jsonfile.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	path := Path(dataDir)
	tmp, err := os.CreateTemp(controlDir(dataDir), ".draining-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Read lê o estado. Um JSON inválido é tratado como ausente.
func Read(dataDir string) (State, bool) {
	data, err := os.ReadFile(Path(dataDir))
	if err != nil {
		return State{}, false
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, false
	}
	return state, true
}

// Active informa se existe um pedido de drain (arquivo presente).
func Active(dataDir string) bool {
	if dataDir == "" {
		return false
	}
	_, err := os.Stat(Path(dataDir))
	return err == nil
}

// Clear remove o estado de drain. É idempotente.
func Clear(dataDir string) error {
	if dataDir == "" {
		return nil
	}
	err := os.Remove(Path(dataDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Reconcile remove um drain cujo PID alvo não é o processo atual, evitando que
// resíduos de um crash prendam o daemon recém-iniciado.
func Reconcile(dataDir string, ownPID int) error {
	state, ok := Read(dataDir)
	if !ok {
		// JSON inválido também é resíduo.
		if Active(dataDir) {
			return Clear(dataDir)
		}
		return nil
	}
	if state.PID == 0 || state.PID != ownPID {
		return Clear(dataDir)
	}
	return nil
}

// Lock é o lock exclusivo compartilhado por stop e restart.
type Lock struct {
	file *os.File
}

// AcquireLock adquire o lock de drain. Retorna ErrInProgress se já houver um
// stop/restart em andamento.
func AcquireLock(dataDir string) (*Lock, error) {
	if dataDir == "" {
		return nil, errors.New("data dir vazio")
	}
	if err := os.MkdirAll(controlDir(dataDir), 0o755); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(LockPath(dataDir), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, ErrInProgress
		}
		return nil, err
	}
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	return &Lock{file: file}, nil
}

// AcquireTransitionLock adquire o lock curto de transição do drain. Diferente
// do drain.lock, espera por um pequeno timeout para serializar decisões curtas
// entre restart, cancelamento e daemon. Locks órfãos com mtime antigo são
// removidos para recuperação após crash.
func AcquireTransitionLock(dataDir string) (*Lock, error) {
	if dataDir == "" {
		return nil, errors.New("data dir vazio")
	}
	if err := os.MkdirAll(controlDir(dataDir), 0o755); err != nil {
		return nil, err
	}
	path := TransitionLockPath(dataDir)
	deadline := time.Now().Add(transitionLockWait)
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
			return &Lock{file: file}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > transitionLockStale {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout aguardando lock de transição do drain: %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// CommitActive marca atomicamente que a drenagem ativa foi concluída e o
// daemon vai sair. Sob o lock de transição, relê o estado: se o drain foi
// removido retorna ErrDrainNotActive; se já estava commitado é idempotente.
func CommitActive(dataDir string) error {
	lock, err := AcquireTransitionLock(dataDir)
	if err != nil {
		return err
	}
	defer lock.Release()
	state, ok := Read(dataDir)
	if !ok {
		return ErrDrainNotActive
	}
	if !state.CommittedAt.IsZero() {
		return nil
	}
	state.CommittedAt = time.Now().UTC()
	return Write(dataDir, state)
}

// Release libera o lock e remove o arquivo.
func (l *Lock) Release() {
	if l == nil || l.file == nil {
		return
	}
	name := l.file.Name()
	_ = l.file.Close()
	_ = os.Remove(name)
	l.file = nil
}
