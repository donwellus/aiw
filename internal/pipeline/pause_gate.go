package pipeline

import (
	"context"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
)

// pauseMarkerPoll é o intervalo de consulta aos marcadores em disco enquanto
// uma chamada espera vaga. O canal Drain é observado diretamente.
const pauseMarkerPoll = 500 * time.Millisecond

// PauseSources declara, além da pausa global (sempre consultada), quais fontes
// de pausa valem para as chamadas de engine feitas com um contexto.
type PauseSources struct {
	RunMarker bool            // runs/<id>/PAUSE
	Drain     <-chan struct{} // fechado quando a drenagem começa
	DrainFile bool            // .aiw/control/draining.json

	// cancelMarker liga a consulta a runs/<id>/CANCEL. Só runPipeline usa: um
	// marcador residual em run pausada não pode derrubar merge, sync ou poll.
	cancelMarker bool
}

type pauseSourcesKey struct{}

// WithPauseSources associa as fontes ao contexto. Sem declaração, vale só a
// pausa global.
func WithPauseSources(ctx context.Context, sources PauseSources) context.Context {
	return context.WithValue(ctx, pauseSourcesKey{}, sources)
}

func pauseSourcesFrom(ctx context.Context) PauseSources {
	sources, _ := ctx.Value(pauseSourcesKey{}).(PauseSources)
	return sources
}

// PauseRequestedError preserva errors.Is(err, ErrPauseRequested) e carrega o
// request_id do drain que causou a pausa, quando houver.
type PauseRequestedError struct {
	DrainRequestID string
}

func (e *PauseRequestedError) Error() string { return ErrPauseRequested.Error() }
func (e *PauseRequestedError) Unwrap() error { return ErrPauseRequested }

// stopRequested informa por que a run deve parar agora: cancelamento, depois
// pausa. Recebe o diretório, e não a run, para poder ser chamada em paralelo.
func (p *Pipeline) stopRequested(ctx context.Context, runDir string) error {
	// A pausa é lida antes: um cancelamento anterior a ela, mesmo que chegue no
	// meio desta consulta, ainda é visto abaixo e vence.
	paused, drainRequestID := p.pauseRequested(ctx, runDir)
	if err := ctx.Err(); err != nil {
		return err
	}
	if pauseSourcesFrom(ctx).cancelMarker && p.cancelRequested(runDir) {
		return context.Canceled
	}
	if paused {
		if drainRequestID != "" {
			return &PauseRequestedError{DrainRequestID: drainRequestID}
		}
		return ErrPauseRequested
	}
	return nil
}

func (p *Pipeline) pauseRequested(ctx context.Context, runDir string) (bool, string) {
	sources := pauseSourcesFrom(ctx)
	dataDir := p.Cfg.DataDir()
	// Pausa explícita do usuário (global ou marcador da run) prevalece e não
	// associa causa de drain.
	if pause.Active(dataDir) || (sources.RunMarker && fileExists(filepath.Join(runDir, PauseMarker))) {
		return true, ""
	}
	drainingActive := false
	select {
	case <-sources.Drain:
		drainingActive = true
	default:
	}
	if !drainingActive && sources.DrainFile && draining.Active(dataDir) {
		drainingActive = true
	}
	if !drainingActive {
		return false, ""
	}
	if state, ok := draining.Read(dataDir); ok && state.Reason == "restart" && state.RequestID != "" {
		return true, state.RequestID
	}
	return true, ""
}

// acquireEngineSlot espera vaga para a engine e desiste se a pausa ou o
// cancelamento chegarem antes ou junto com ela. A vaga nunca fica retida em erro.
func (p *Pipeline) acquireEngineSlot(ctx context.Context, runDir, key string, limit int) (func(), error) {
	if limit <= 0 {
		return p.Limiter.Acquire(ctx, key, limit) // sem fila: não há espera a interromper
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stopErr error
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		ticker := time.NewTicker(pauseMarkerPoll)
		defer ticker.Stop()
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-pauseSourcesFrom(ctx).Drain:
			case <-ticker.C:
			}
			if stopErr = p.stopRequested(ctx, runDir); stopErr != nil {
				cancel()
				return
			}
		}
	}()

	release, err := p.Limiter.Acquire(waitCtx, key, limit)
	cancel()
	<-watched
	if stopErr == nil {
		stopErr = p.stopRequested(ctx, runDir)
	}
	if stopErr == nil {
		return release, err
	}
	if err == nil {
		release()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	return nil, stopErr
}

// waitPoll espera o próximo ciclo de consulta, exceto se a run deve parar.
func (p *Pipeline) waitPoll(ctx context.Context, runDir string, poll time.Duration) error {
	if err := p.stopRequested(ctx, runDir); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(poll):
		return nil
	}
}
