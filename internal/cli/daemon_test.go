package cli

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveControlWorkers(t *testing.T) {
	tests := []struct {
		name      string
		changed   bool
		flagValue int
		cfgValue  int
		want      int
		wantErr   string
	}{
		{name: "flag ausente usa config padrão", changed: false, flagValue: 0, cfgValue: 1, want: 1},
		{name: "flag ausente usa config", changed: false, flagValue: 0, cfgValue: 5, want: 5},
		{name: "flag ausente com config inválido usa 1", changed: false, flagValue: 0, cfgValue: 0, want: 1},
		{name: "flag zero é erro", changed: true, flagValue: 0, cfgValue: 5, wantErr: "--control-workers precisa ser >= 1"},
		{name: "flag negativa é erro", changed: true, flagValue: -1, cfgValue: 5, wantErr: "--control-workers precisa ser >= 1"},
		{name: "flag sobrepõe config", changed: true, flagValue: 3, cfgValue: 5, want: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveControlWorkers(test.changed, test.flagValue, test.cfgValue)
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("err = %v, esperado %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err inesperado: %v", err)
			}
			if got != test.want {
				t.Fatalf("resolveControlWorkers = %d, esperado %d", got, test.want)
			}
		})
	}
}

func TestResolveControlWorkersMessage(t *testing.T) {
	_, err := resolveControlWorkers(true, 0, 1)
	if err == nil || !strings.Contains(err.Error(), "--control-workers precisa ser >= 1") {
		t.Fatalf("mensagem inesperada: %v", err)
	}
}

func TestRunDeliveryPollLoop(t *testing.T) {
	var ticks atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runDeliveryPollLoop(ctx, 5*time.Millisecond, func() { ticks.Add(1) })
	}()
	deadline := time.After(2 * time.Second)
	for ticks.Load() < 2 {
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("ticks = %d; esperado tick imediato + periódico", ticks.Load())
		case <-time.After(2 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop não encerrou após cancelamento")
	}
}

func TestRunDeliveryPollLoopDisabled(t *testing.T) {
	calls := 0
	runDeliveryPollLoop(context.Background(), 0, func() { calls++ })
	runDeliveryPollLoop(context.Background(), -time.Second, func() { calls++ })
	runDeliveryPollLoop(context.Background(), time.Minute, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runDeliveryPollLoop(ctx, time.Minute, func() { calls++ })
	if calls != 0 {
		t.Fatalf("calls = %d; esperado 0", calls)
	}
}
