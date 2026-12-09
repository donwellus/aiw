package cli

import (
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonstop"
	"github.com/donwellus/aiw/internal/draining"
)

func TestResolveDrainTimeout(t *testing.T) {
	withConfig := func(value time.Duration) *config.Config {
		duration := config.Duration(value)
		return &config.Config{Defaults: config.Defaults{DrainTimeout: &duration}}
	}
	cases := []struct {
		name       string
		changed    bool
		flagValue  time.Duration
		cfg        *config.Config
		want       time.Duration
		wantOrigin string
	}{
		{
			name:       "flag vence config",
			changed:    true,
			flagValue:  10 * time.Minute,
			cfg:        withConfig(20 * time.Minute),
			want:       10 * time.Minute,
			wantOrigin: draining.OriginFlag,
		},
		{
			name:       "zero explícito cancela",
			changed:    true,
			flagValue:  0,
			cfg:        withConfig(10 * time.Minute),
			want:       0,
			wantOrigin: draining.OriginFlag,
		},
		{
			name:       "sem flag usa config",
			cfg:        withConfig(10 * time.Minute),
			want:       10 * time.Minute,
			wantOrigin: draining.OriginConfig,
		},
		{
			name:       "sem flag e sem config usa 5m",
			cfg:        &config.Config{},
			want:       daemonstop.DefaultTimeout,
			wantOrigin: draining.OriginDefault,
		},
		{
			name:       "config nil usa 5m",
			want:       daemonstop.DefaultTimeout,
			wantOrigin: draining.OriginDefault,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, origin := resolveDrainTimeout(tc.changed, tc.flagValue, tc.cfg)
			if got != tc.want || origin != tc.wantOrigin {
				t.Fatalf("(%s, %s), quer (%s, %s)", got, origin, tc.want, tc.wantOrigin)
			}
		})
	}
}

func TestDrainEventMeta(t *testing.T) {
	requestedAt := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	current := draining.State{
		RequesterPID:  42,
		RequestedAt:   requestedAt,
		DeadlineAt:    requestedAt.Add(5 * time.Minute),
		Reason:        "stop",
		Timeout:       "10m0s",
		TimeoutOrigin: draining.OriginConfig,
	}
	meta := drainEventMeta(current)
	if meta["reason"] != "stop" || meta["requester_pid"] != 42 {
		t.Fatalf("meta base = %v", meta)
	}
	if meta["timeout"] != "10m0s" || meta["timeout_origin"] != draining.OriginConfig {
		t.Fatalf("meta = %v", meta)
	}

	legacy := draining.State{
		RequesterPID: 7,
		RequestedAt:  requestedAt,
		DeadlineAt:   requestedAt.Add(10 * time.Minute),
		Reason:       "restart",
	}
	meta = drainEventMeta(legacy)
	if meta["timeout"] != "10m0s" {
		t.Fatalf("timeout derivado = %v", meta["timeout"])
	}
	if _, ok := meta["timeout_origin"]; ok {
		t.Fatalf("origem deveria ser omitida: %v", meta)
	}
}

func TestDrainTimeoutFlagDefaults(t *testing.T) {
	daemonCmd := newDaemonCommand(&rootOptions{})
	workCmd := newWorkCommand(&rootOptions{})
	stopCmd := newDaemonStopCommand(&rootOptions{})
	restartCmd := newDaemonRestartCommand(&rootOptions{})

	checkDurationDefault(t, "daemon", daemonCmd.Flags().Lookup("drain-timeout"))
	checkDurationDefault(t, "work", workCmd.Flags().Lookup("drain-timeout"))
	checkDurationDefault(t, "stop", stopCmd.Flags().Lookup("timeout"))
	checkDurationDefault(t, "restart", restartCmd.Flags().Lookup("timeout"))
}

func checkDurationDefault(t *testing.T, name string, flag *pflag.Flag) {
	t.Helper()
	if flag == nil {
		t.Fatalf("%s: flag duration ausente", name)
	}
	if flag.DefValue != "0s" {
		t.Fatalf("%s: default = %q, quer 0s", name, flag.DefValue)
	}
}
