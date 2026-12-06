package config

import (
	"testing"
	"time"
)

func TestNetworkDefaultsApplied(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte("defaults:\n  engine: fake\nengines:\n  fake:\n    driver: fake\n"))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if !cfg.Network.EnabledValue() {
		t.Fatal("network deveria estar habilitado por default")
	}
	if cfg.Network.MaxRetries != 5 {
		t.Fatalf("max_retries = %d", cfg.Network.MaxRetries)
	}
	if cfg.Network.Timeout.Std() != 30*time.Second {
		t.Fatalf("timeout = %s", cfg.Network.Timeout.Std())
	}
	if cfg.Network.InitialBackoff.Std() != 5*time.Second {
		t.Fatalf("initial_backoff = %s", cfg.Network.InitialBackoff.Std())
	}
	if cfg.Network.MaxBackoff.Std() != 5*time.Minute {
		t.Fatalf("max_backoff = %s", cfg.Network.MaxBackoff.Std())
	}
	if cfg.Network.JitterValue() != 0.2 {
		t.Fatalf("jitter = %v", cfg.Network.JitterValue())
	}
	if cfg.Network.HealthcheckInterval.Std() != 30*time.Second {
		t.Fatalf("healthcheck_interval = %s", cfg.Network.HealthcheckInterval.Std())
	}
}

func TestNetworkValidation(t *testing.T) {
	base := "defaults:\n  engine: fake\nengines:\n  fake:\n    driver: fake\nnetwork:\n"
	cases := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"max_retries negativo", "  max_retries: -1\n", true},
		{"initial maior que max", "  initial_backoff: 10m\n  max_backoff: 1m\n", true},
		{"jitter alto", "  jitter: 1.5\n", true},
		{"jitter negativo", "  jitter: -0.1\n", true},
		{"timeout negativo", "  timeout: -1s\n  max_retries: 1\n", true},
		{"valido", "  max_retries: 3\n  initial_backoff: 2s\n  max_backoff: 1m\n  jitter: 0.5\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBytes(t.TempDir(), []byte(base+tc.body))
			if tc.wantErr && err == nil {
				t.Fatal("esperava erro de validação")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("erro inesperado: %v", err)
			}
		})
	}
}

func TestNetworkDisabledPreservesBehavior(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte("defaults:\n  engine: fake\nengines:\n  fake:\n    driver: fake\nnetwork:\n  enabled: false\n  max_retries: -1\n"))
	if err != nil {
		t.Fatalf("enabled:false deveria ignorar validação: %v", err)
	}
	if cfg.Network.EnabledValue() {
		t.Fatal("network deveria estar desabilitado")
	}
}
