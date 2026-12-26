package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/worktree"
)

// deliveryRound guarda o que uma rodada de correção do deliver altera, para que
// a pausa no meio dela não deixe rastro e o resume refaça a mesma rodada.
type deliveryRound struct {
	p         *Pipeline
	run       *RunState
	wt        *worktree.Worktree
	snapshot  *worktree.Snapshot
	state     func()
	artifacts []roundArtifact
}

type roundArtifact struct {
	name   string
	mirror string
	files  map[string][]byte // conteúdo por caminho; nil = arquivo ausente
}

// beginDeliveryRound registra worktree e artefatos antes da rodada. state
// restaura os contadores em run (veja keepState).
func (p *Pipeline) beginDeliveryRound(ctx context.Context, run *RunState, wt *worktree.Worktree, state func(), artifacts ...string) (*deliveryRound, error) {
	snapshot, err := wt.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("registrando worktree antes da rodada: %w", err)
	}
	round := &deliveryRound{p: p, run: run, wt: wt, snapshot: snapshot, state: state}
	for _, name := range artifacts {
		artifact := roundArtifact{name: name, mirror: run.Artifacts[name], files: map[string][]byte{}}
		for _, path := range []string{p.workArtifact(run, name), filepath.Join(p.runDir(run), name)} {
			data, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("registrando artefato da rodada: %w", err)
			}
			if err == nil && data == nil {
				data = []byte{}
			}
			artifact.files[path] = data
		}
		round.artifacts = append(round.artifacts, artifact)
	}
	return round, nil
}

// settle encerra a rodada. Se ela parou por pausa, desfaz tudo; se não der para
// desfazer, o erro deixa de ser pausa, porque a run não está íntegra.
func (r *deliveryRound) settle(ctx context.Context, err error) error {
	if !errors.Is(err, ErrPauseRequested) {
		return err
	}
	if undoErr := r.undo(context.WithoutCancel(ctx)); undoErr != nil {
		return fmt.Errorf("desfazendo rodada interrompida pela pausa: %w", undoErr)
	}
	return err
}

func (r *deliveryRound) undo(ctx context.Context) error {
	if err := r.wt.RestoreSnapshot(ctx, r.snapshot); err != nil {
		return err
	}
	for _, artifact := range r.artifacts {
		for path, data := range artifact.files {
			if err := restoreFile(path, data); err != nil {
				return err
			}
		}
		if artifact.mirror == "" {
			delete(r.run.Artifacts, artifact.name)
		} else {
			r.run.Artifacts[artifact.name] = artifact.mirror
		}
	}
	r.state()
	r.p.save(r.run, r.p.runDir(r.run))
	return nil
}

func restoreFile(path string, data []byte) error {
	if data != nil {
		return os.WriteFile(path, data, 0o644)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// keepState copia o valor apontado por slot e devolve a função que o restaura
// no mesmo endereço, ou volta a nil.
func keepState[T any](slot **T) func() {
	pointer := *slot
	if pointer == nil {
		return func() { *slot = nil }
	}
	value := *pointer
	return func() {
		*pointer = value
		*slot = pointer
	}
}

// restoreStatusIfPaused devolve delivery.status ao valor anterior à ação que a
// pausa interrompeu.
func (p *Pipeline) restoreStatusIfPaused(run *RunState, previous string, err error) {
	if !errors.Is(err, ErrPauseRequested) || run.Delivery == nil {
		return
	}
	if previous != "" {
		p.setDeliveryStatus(run, previous)
		return
	}
	run.Delivery.Status = ""
	p.save(run, p.runDir(run))
}

// restoreDeliveryStateIfPaused restaura o snapshot completo de delivery quando
// a ação foi interrompida por pausa, sem deixar worktree_in_use preso.
func (p *Pipeline) restoreDeliveryStateIfPaused(run *RunState, previous *DeliveryState, err error) {
	if !errors.Is(err, ErrPauseRequested) || run == nil || run.Delivery == nil {
		return
	}
	if previous != nil && strings.TrimSpace(previous.Status) != "" {
		p.restoreDeliverySnapshot(run, previous, "")
		return
	}
	run.Delivery.Status = ""
	run.Delivery.WorktreeInUse = false
	run.Delivery.WorktreeReason = ""
	p.save(run, p.runDir(run))
}

func truncateReason(value string, max int) string {
	value = strings.TrimSpace(value)
	if max <= 0 || len(value) <= max {
		return value
	}
	if max <= 3 {
		return value[:max]
	}
	return strings.TrimSpace(value[:max-3]) + "..."
}

// restoreDeliveryStatusSilent desfaz uma transição transitória (remediating)
// sem emitir delivery.status; usado no rollback de rodada interrompida por
// pausa e no início de rodada que falhou antes do engine.
func (p *Pipeline) restoreDeliveryStatusSilent(run *RunState, previous string) {
	if run == nil || run.Delivery == nil {
		return
	}
	if run.Delivery.Status == previous {
		return
	}
	run.Delivery.Status = previous
	p.save(run, p.runDir(run))
}
