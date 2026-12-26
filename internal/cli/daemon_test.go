package cli

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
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

func TestDeliveryPollLoopEnabled(t *testing.T) {
	cases := []struct {
		name     string
		once     bool
		interval time.Duration
		want     bool
	}{
		{name: "periodic", once: false, interval: 5 * time.Minute, want: true},
		{name: "once_disables", once: true, interval: 5 * time.Minute, want: false},
		{name: "zero_disables", once: false, interval: 0, want: false},
		{name: "negative_disables", once: false, interval: -time.Second, want: false},
		{name: "once_zero_disables", once: true, interval: 0, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deliveryPollLoopEnabled(tc.once, tc.interval); got != tc.want {
				t.Fatalf("deliveryPollLoopEnabled(%v, %v) = %v, esperado %v", tc.once, tc.interval, got, tc.want)
			}
		})
	}
}

func newDaemonDeliveryFixture(t *testing.T, runID string) (*config.Config, *state.Store, *control.OperationStore, *pipeline.RunState) {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	cfg.Delivery.Mode = pipeline.DeliveryModePR
	cfg.Delivery.Merge = pipeline.MergeModeDelegated
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:           runID,
		Task:         sourceTaskForDaemonTest("001"),
		Source:       "folder",
		Status:       "paused",
		Stage:        "deliver",
		DeliveryMode: pipeline.DeliveryModePR,
		PRURL:        "https://github.com/owner/repo/pull/9",
		Delivery: &pipeline.DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/9",
			Branch:   "aiw/" + runID,
			Status:   "conflict",
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Key:    "folder:001",
		Source: "folder",
		ID:     "001",
		Title:  "Tarefa",
		Status: "paused",
		RunID:  run.ID,
	}); err != nil {
		t.Fatal(err)
	}
	return cfg, store, ops, run
}

func TestDeliveryPollLoopTickReconciles(t *testing.T) {
	t.Run("tick_and_gates", func(t *testing.T) {
		cfg, store, ops, run := newDaemonDeliveryFixture(t, "run-daemon-reconcile")
		now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
		n, err := deliveryPollTick(context.Background(), cfg, store, ops, false, now)
		if err != nil || n != 1 {
			t.Fatalf("tick: n=%d err=%v", n, err)
		}
		operations, err := ops.List(0)
		if err != nil || len(operations) != 1 {
			t.Fatalf("operations=%+v err=%v", operations, err)
		}
		if operations[0].Action != control.ActionDeliveryPoll || operations[0].Args["reconcile"] != "merged_pr" {
			t.Fatalf("operação = %+v", operations[0])
		}
		loaded, err := pipeline.LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !loaded.Delivery.NextPollAt.IsZero() {
			t.Fatalf("reconciliação não deveria gravar next_poll_at: %v", loaded.Delivery.NextPollAt)
		}
		if n, err := deliveryPollTick(context.Background(), cfg, store, ops, true, now.Add(time.Minute)); err != nil || n != 0 {
			t.Fatalf("drain ativo: n=%d err=%v", n, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if n, err := deliveryPollTick(ctx, cfg, store, ops, false, now.Add(2*time.Minute)); err != nil || n != 0 {
			t.Fatalf("ctx cancelado: n=%d err=%v", n, err)
		}
	})
	t.Run("poll_interval_zero_disables", func(t *testing.T) {
		cfg, store, ops, _ := newDaemonDeliveryFixture(t, "run-daemon-reconcile-zero")
		zero := config.Duration(0)
		cfg.Delivery.PollInterval = &zero
		if deliveryPollLoopEnabled(false, cfg.Delivery.PollIntervalValue()) {
			t.Fatal("poll_interval: 0 não deveria habilitar o loop")
		}
		if n, err := deliveryPollTick(context.Background(), cfg, store, ops, false, time.Now().UTC()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v; esperado 0", n, err)
		}
		if operations, err := ops.List(0); err != nil || len(operations) != 0 {
			t.Fatalf("operations=%+v err=%v", operations, err)
		}
	})
	t.Run("once_disables_loop", func(t *testing.T) {
		cfg, _, ops, _ := newDaemonDeliveryFixture(t, "run-daemon-reconcile-once")
		if deliveryPollLoopEnabled(true, cfg.Delivery.PollIntervalValue()) {
			t.Fatal("--once não deveria habilitar o loop")
		}
		if operations, err := ops.List(0); err != nil || len(operations) != 0 {
			t.Fatalf("operations=%+v err=%v", operations, err)
		}
	})
	t.Run("merge_auto_reconciles", func(t *testing.T) {
		cfg, store, ops, run := newDaemonDeliveryFixture(t, "run-daemon-reconcile-auto")
		cfg.Delivery.Merge = pipeline.MergeModeAuto
		now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
		n, err := deliveryPollTick(context.Background(), cfg, store, ops, false, now)
		if err != nil || n != 1 {
			t.Fatalf("tick auto: n=%d err=%v", n, err)
		}
		operations, err := ops.List(0)
		if err != nil || len(operations) != 1 {
			t.Fatalf("operations=%+v err=%v", operations, err)
		}
		if operations[0].Action != control.ActionDeliveryPoll || operations[0].Args["reconcile"] != "merged_pr" {
			t.Fatalf("operação = %+v", operations[0])
		}
		loaded, err := pipeline.LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !loaded.Delivery.NextPollAt.IsZero() {
			t.Fatalf("reconciliação em auto não deveria gravar next_poll_at: %v", loaded.Delivery.NextPollAt)
		}
		if n, err := deliveryPollTick(context.Background(), cfg, store, ops, true, now.Add(time.Minute)); err != nil || n != 0 {
			t.Fatalf("drain ativo auto: n=%d err=%v", n, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if n, err := deliveryPollTick(ctx, cfg, store, ops, false, now.Add(2*time.Minute)); err != nil || n != 0 {
			t.Fatalf("ctx cancelado auto: n=%d err=%v", n, err)
		}
		if deliveryPollLoopEnabled(true, cfg.Delivery.PollIntervalValue()) {
			t.Fatal("--once não deveria habilitar o loop em auto")
		}
		zero := config.Duration(0)
		cfg.Delivery.PollInterval = &zero
		if deliveryPollLoopEnabled(false, cfg.Delivery.PollIntervalValue()) {
			t.Fatal("poll_interval: 0 não deveria habilitar o loop em auto")
		}
		if n, err := deliveryPollTick(context.Background(), cfg, store, ops, false, now.Add(3*time.Minute)); err != nil || n != 0 {
			t.Fatalf("poll_interval zero em auto: n=%d err=%v", n, err)
		}
	})
	t.Run("periodic_ticks", func(t *testing.T) {
		cfg, store, ops, _ := newDaemonDeliveryFixture(t, "run-daemon-reconcile-periodic")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDeliveryPollLoop(ctx, 5*time.Millisecond, func() {
				_, _ = deliveryPollTick(ctx, cfg, store, ops, false, time.Now().UTC())
			})
		}()
		defer func() {
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("loop não encerrou")
			}
		}()

		waitFor := func(want int) {
			deadline := time.After(2 * time.Second)
			for {
				operations, err := ops.List(0)
				if err != nil {
					t.Fatal(err)
				}
				if len(operations) >= want {
					return
				}
				select {
				case <-deadline:
					t.Fatalf("operações=%d, esperado ao menos %d", len(operations), want)
				case <-time.After(2 * time.Millisecond):
				}
			}
		}
		waitFor(1)
		claimed, err := ops.ClaimNext()
		if err != nil || claimed == nil {
			t.Fatalf("claim: %+v err=%v", claimed, err)
		}
		if err := ops.Finish(claimed.ID, control.StatusSucceeded, map[string]any{"status": "paused", "result": pipeline.DeliveryReconcileOpen}, ""); err != nil {
			t.Fatal(err)
		}
		waitFor(2)
	})
}

func sourceTaskForDaemonTest(id string) source.Task {
	return source.Task{Source: "folder", ExternalID: id, Title: "Tarefa", ClaimKey: "folder:" + id}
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
