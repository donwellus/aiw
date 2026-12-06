package cli

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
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
