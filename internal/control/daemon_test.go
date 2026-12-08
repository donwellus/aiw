package control

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func TestDaemonInfoConfigWarningsRoundTrip(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	info := DaemonInfo{
		PID:            12345,
		StartedAt:      time.Now().Add(-time.Hour).UTC(),
		Workers:        2,
		Interval:       "1m",
		ConfigWarnings: []string{"chave desconhecida em tasks.failed_sate"},
	}
	if err := WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}
	read, ok := ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon info não encontrado")
	}
	if !reflect.DeepEqual(read.ConfigWarnings, info.ConfigWarnings) {
		t.Fatalf("config_warnings = %v; want %v", read.ConfigWarnings, info.ConfigWarnings)
	}

	// O heartbeat reescreve o mesmo struct e deve preservar o campo.
	if err := WriteDaemonInfo(cfg, read); err != nil {
		t.Fatal(err)
	}
	again, ok := ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon info não encontrado após heartbeat")
	}
	if !reflect.DeepEqual(again.ConfigWarnings, info.ConfigWarnings) {
		t.Fatalf("config_warnings perdido no heartbeat: %v", again.ConfigWarnings)
	}
}

func TestDaemonInfoLegacyFileWithoutConfigWarnings(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	if err := os.MkdirAll(cfg.DataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{
		"pid":          12345,
		"started_at":   time.Now().Add(-time.Hour).UTC(),
		"heartbeat_at": time.Now().UTC(),
		"workers":      1,
		"interval":     "1m",
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.DataDir(), "daemon.json"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	read, ok := ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon.json antigo deveria ser lido")
	}
	if len(read.ConfigWarnings) != 0 {
		t.Fatalf("config_warnings = %v; want vazio", read.ConfigWarnings)
	}
}
