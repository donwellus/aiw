package config

import (
	"strings"
	"testing"
	"time"
)

const cleanupBaseYAML = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
`

func parseCleanupConfig(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	return ParseBytes(t.TempDir(), []byte(cleanupBaseYAML+extra))
}

func TestCleanupDefaults(t *testing.T) {
	cfg, err := parseCleanupConfig(t, "")
	if err != nil {
		t.Fatal(err)
	}
	cleanup := cfg.Cleanup
	if cleanup.Enabled {
		t.Fatal("enabled deveria ser false por default")
	}
	if !cleanup.OnSuccessEnabled() {
		t.Fatal("on_success ausente deveria valer true")
	}
	if got := cleanup.IntervalValue(); got != 10*time.Minute {
		t.Fatalf("interval = %s, esperado 10m", got)
	}
	if cleanup.KeepBranches || cleanup.Force {
		t.Fatalf("keep_branches/force deveriam ser false: %+v", cleanup)
	}
}

func TestCleanupExplicitValues(t *testing.T) {
	cfg, err := parseCleanupConfig(t, `cleanup:
  enabled: true
  on_success: false
  interval: 0
  keep_branches: true
  force: true
`)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := cfg.Cleanup
	if !cleanup.Enabled || cleanup.OnSuccessEnabled() || !cleanup.KeepBranches || !cleanup.Force {
		t.Fatalf("valores explícitos perdidos: %+v", cleanup)
	}
	if got := cleanup.IntervalValue(); got != 0 {
		t.Fatalf("interval explícito 0 virou %s", got)
	}
}

func TestCleanupNegativeInterval(t *testing.T) {
	_, err := parseCleanupConfig(t, "cleanup:\n  interval: -1s\n")
	if err == nil {
		t.Fatal("interval negativo deveria falhar")
	}
	if !strings.Contains(err.Error(), "cleanup.interval") {
		t.Fatalf("mensagem sem cleanup.interval: %v", err)
	}
}

func TestDefaultConfigYAMLIncludesCleanup(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "cleanup:") {
		t.Fatal("DefaultConfigYAML sem bloco cleanup")
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cleanup.Enabled || !cfg.Cleanup.OnSuccessEnabled() || cfg.Cleanup.IntervalValue() != 10*time.Minute {
		t.Fatalf("defaults do template inesperados: %+v", cfg.Cleanup)
	}
}
