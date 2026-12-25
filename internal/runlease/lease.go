// Package runlease coordena mutações de run.json entre o executor de controle,
// o pool de workers e os hooks de pilha. Ele usa o mesmo arquivo de lease por
// run do OperationStore e, adicionalmente, o claim de tarefa do runner, para
// serializar contra operações que só seguram um dos dois.
package runlease

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/state"
)

const defaultTTL = 2 * time.Hour

// Guard representa os locks adquiridos para uma run. Release é idempotente.
type Guard struct {
	leasePath string
	claim     *state.Claim
}

func validRunID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return false
	}
	return true
}

// Acquire tenta adquirir o lease de controle por run (mesmo caminho de
// OperationStore.AcquireLease) e, quando houver identidade de tarefa, o claim
// do runner (state.Store.ClaimByKey). Retorna ok=false sem erro quando algum
// deles está ocupado.
func Acquire(cfg *config.Config, runID, claimKey, claimSource, claimID string) (*Guard, bool, error) {
	if cfg == nil {
		return nil, false, errors.New("runlease: config ausente")
	}
	if !validRunID(runID) {
		return nil, false, errors.New("run_id inválido")
	}
	dir := filepath.Join(cfg.DataDir(), "control", "locks", "runs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	ttl := cfg.Defaults.ClaimTTL.Std()
	if ttl <= 0 {
		ttl = defaultTTL
	}
	path := filepath.Join(dir, strings.TrimSpace(runID)+".lock")
	if globalPath := filepath.Join(filepath.Dir(dir), "global.lock"); globalPath != "" {
		if _, err := os.Stat(globalPath); err == nil {
			return nil, false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
	}
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > ttl {
		_ = os.Remove(path)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	metadata := map[string]any{
		"run_id":     runID,
		"pid":        os.Getpid(),
		"started_at": time.Now().UTC(),
	}
	data, _ := jsonfile.Marshal(metadata)
	_, _ = file.Write(data)
	_ = file.Close()

	guard := &Guard{leasePath: path}
	claimSource = strings.TrimSpace(claimSource)
	claimID = strings.TrimSpace(claimID)
	claimKey = strings.TrimSpace(claimKey)
	if claimKey != "" || claimSource != "" || claimID != "" {
		if claimSource == "" || claimID == "" {
			_ = os.Remove(path)
			return nil, false, errors.New("runlease: claim sem source/id")
		}
		store, err := state.Open(cfg.StateDir())
		if err != nil {
			_ = os.Remove(path)
			return nil, false, err
		}
		claim, acquired, err := store.ClaimByKey(claimKey, claimSource, claimID, runID, ttl)
		if err != nil {
			_ = os.Remove(path)
			return nil, false, err
		}
		if !acquired {
			_ = os.Remove(path)
			return nil, false, nil
		}
		guard.claim = claim
	}
	return guard, true, nil
}

// Release libera claim e lease (best effort, idempotente).
func (g *Guard) Release() {
	if g == nil {
		return
	}
	if g.claim != nil {
		_ = g.claim.Release()
		g.claim = nil
	}
	if g.leasePath != "" {
		_ = os.Remove(g.leasePath)
		g.leasePath = ""
	}
}
