package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/selfupdate"
)

func TestConfigHashNotRecalculatedOnHeartbeat(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("defaults:\n  engine: fake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Root: root, Path: configPath}
	info := buildDaemonInfo(cfg, daemonInfoParams{
		PID:        os.Getpid(),
		Workers:    1,
		Interval:   "1s",
		Source:     "folder",
		Root:       root,
		ConfigPath: configPath,
	})
	if info.ConfigHash == "" {
		t.Fatal("config_hash vazio no start")
	}
	startHash := info.ConfigHash

	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("defaults:\n  engine: fake\n  workers: 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}

	read, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon info não encontrado")
	}
	if read.ConfigHash != startHash {
		t.Fatalf("config_hash mudou no heartbeat: %q != %q", read.ConfigHash, startHash)
	}
	diskHash, err := config.FileHash(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if diskHash == startHash {
		t.Fatal("teste não alterou o arquivo de config")
	}

	runner := func(ctx context.Context, dir string, args ...string) (string, error) {
		return "", errors.New("sem rede no teste")
	}
	diskBinary := filepath.Join(root, "bin", "aiw")
	if err := os.MkdirAll(filepath.Dir(diskBinary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskBinary, []byte("#!/bin/sh\necho dev\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	diskCommit := strings.Repeat("a", 40)
	status := selfupdate.Probe(context.Background(), selfupdate.Input{
		Config:             cfg,
		Daemon:             read,
		DaemonActive:       true,
		CoordinatorVersion: versionString(),
		CoordinatorCommit:  selfupdate.CurrentCommit(),
		BinaryRunner: func(ctx context.Context, dir, binary string, args ...string) (string, error) {
			return "dev (" + diskCommit + ")", nil
		},
		Runner: runner,
	})
	if status.ConfigChanged == nil || !*status.ConfigChanged {
		t.Fatalf("config_changed esperado true: %+v", status)
	}
	if status.NeedsRestart == nil || !*status.NeedsRestart {
		t.Fatalf("needs_restart esperado true: %+v", status)
	}
}
