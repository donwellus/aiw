package cli

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonstop"
	"github.com/donwellus/aiw/internal/draining"
)

type drainState struct {
	drain     chan struct{}
	done      chan struct{}
	sigs      chan os.Signal
	term      chan os.Signal
	cancel    context.CancelFunc
	once      sync.Once
	pauseOnce sync.Once
}

func newDrainState(timeout time.Duration) (*drainState, context.Context) {
	ctx, cancel := context.WithCancel(context.Background())
	state := &drainState{
		drain:  make(chan struct{}),
		done:   make(chan struct{}),
		sigs:   make(chan os.Signal, 2),
		term:   make(chan os.Signal, 1),
		cancel: cancel,
	}
	// SIGINT mantém o drain gracioso one-shot (work/Ctrl+C).
	signal.Notify(state.sigs, os.Interrupt)
	// SIGTERM é cancelamento imediato, usado pelo caminho --force.
	signal.Notify(state.term, syscall.SIGTERM)
	go func() {
		select {
		case <-state.term:
			cancel()
			return
		case <-state.sigs:
			state.Pause()
			select {
			case <-state.sigs:
				cancel()
			case <-state.term:
				cancel()
			case <-time.After(timeout):
				cancel()
			case <-state.done:
			}
		case <-state.done:
		}
	}()
	return state, ctx
}

func (d *drainState) Pause() {
	d.pauseOnce.Do(func() { close(d.drain) })
}

func (d *drainState) Draining() bool {
	select {
	case <-d.drain:
		return true
	default:
		return false
	}
}

func (d *drainState) Close() {
	d.once.Do(func() {
		close(d.done)
		signal.Stop(d.sigs)
		signal.Stop(d.term)
		d.cancel()
	})
}

// resolveDrainTimeout resolve --drain-timeout: flag informada (inclusive 0)
// > defaults.drain_timeout > 5m.
func resolveDrainTimeout(changed bool, flagValue time.Duration, cfg *config.Config) (time.Duration, string) {
	if cfg == nil {
		return draining.ResolveTimeout(flagValue, changed, 0, false, daemonstop.DefaultTimeout)
	}
	configured, configuredSet := cfg.Defaults.DrainTimeoutValue()
	return draining.ResolveTimeout(flagValue, changed, configured, configuredSet, daemonstop.DefaultTimeout)
}

// drainEventMeta mantém reason/requester_pid e acrescenta timeout/origem.
// Estado antigo sem Timeout deriva o prazo de DeadlineAt - RequestedAt.
func drainEventMeta(state draining.State) map[string]any {
	meta := map[string]any{
		"reason":        state.Reason,
		"requester_pid": state.RequesterPID,
	}
	switch {
	case state.Timeout != "":
		meta["timeout"] = state.Timeout
	case !state.DeadlineAt.IsZero() && !state.RequestedAt.IsZero():
		meta["timeout"] = state.DeadlineAt.Sub(state.RequestedAt).String()
	}
	if state.TimeoutOrigin != "" {
		meta["timeout_origin"] = state.TimeoutOrigin
	}
	return meta
}
