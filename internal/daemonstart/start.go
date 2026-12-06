package daemonstart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/worktree"
)

const DefaultTimeout = 60 * time.Second

type Options struct {
	Workers        int
	ControlWorkers int
	Interval       time.Duration
	Source         string
	Repo           string
	Engine         string
	BudgetUSD      float64
	MaxTasks       int
	AutoApprove    bool
	NoWriteBack    bool
	Force          bool
	StatusAddr     string
	WebhookAddr    string
	Timeout        time.Duration
}

type Result struct {
	PID            int    `json:"pid"`
	Version        string `json:"version,omitempty"`
	Source         string `json:"source,omitempty"`
	Root           string `json:"root,omitempty"`
	ConfigPath     string `json:"config_path,omitempty"`
	Workers        int    `json:"workers"`
	ControlWorkers int    `json:"control_workers"`
	Interval       string `json:"interval"`
	StatusAddr     string `json:"status_addr,omitempty"`
	LogPath        string `json:"log_path"`
}

func Start(ctx context.Context, cfg *config.Config, options Options) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, active := control.DaemonActive(cfg, 15*time.Second)
	if active {
		return nil, fmt.Errorf("daemon já está ativo (PID %d)", info.PID)
	}
	if stale, ok := control.ReadDaemonInfo(cfg); ok && stale.PID > 0 && processAlive(stale.PID) {
		return nil, fmt.Errorf("processo %d está registrado como daemon, mas o heartbeat está expirado; use aiw daemon restart", stale.PID)
	}
	spec, err := buildSpec(cfg, options)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o755); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(spec.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	binary, err := os.Executable()
	if err != nil || strings.TrimSpace(binary) == "" {
		binary = "aiw"
	}
	cmd := exec.Command(binary, spec.Args...)
	cmd.Dir = spec.WorkDir
	cmd.Env = os.Environ()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("iniciando daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			return nil, err
		}
		current, currentActive := control.DaemonActive(cfg, 5*time.Second)
		if currentActive && current.PID == pid {
			return &Result{
				PID:            pid,
				Version:        current.Version,
				Source:         current.Source,
				Root:           current.Root,
				ConfigPath:     current.ConfigPath,
				Workers:        current.Workers,
				ControlWorkers: current.ControlWorkers,
				Interval:       current.Interval,
				StatusAddr:     current.StatusAddr,
				LogPath:        spec.LogPath,
			}, nil
		}
		if !processAlive(pid) {
			return nil, fmt.Errorf("daemon %d encerrou antes de publicar heartbeat; log: %s", pid, spec.LogPath)
		}
		time.Sleep(150 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	return nil, fmt.Errorf("daemon %d não publicou heartbeat em %s; log: %s", pid, timeout, spec.LogPath)
}

type spec struct {
	Args    []string
	WorkDir string
	LogPath string
}

func buildSpec(cfg *config.Config, options Options) (spec, error) {
	if cfg == nil {
		return spec{}, errors.New("configuração vazia")
	}
	if main, err := worktree.CanonicalProjectRoot(context.Background(), cfg.Root); err == nil && main != "" && main != cfg.Root {
		return spec{}, fmt.Errorf("root %s é uma worktree AIW; inicie o daemon a partir do repositório principal %s", cfg.Root, main)
	}
	workers := options.Workers
	if workers == 0 {
		workers = cfg.Defaults.Workers
	}
	if workers < 1 {
		return spec{}, errors.New("workers precisa ser >= 1")
	}
	controlWorkers := options.ControlWorkers
	if controlWorkers <= 0 {
		controlWorkers = cfg.Defaults.ControlWorkers
	}
	if controlWorkers < 1 {
		return spec{}, errors.New("--control-workers precisa ser >= 1")
	}
	interval := options.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	sourceName := strings.TrimSpace(options.Source)
	if sourceName == "" {
		sourceName = cfg.DefaultSource
	}
	if sourceName == "" {
		return spec{}, errors.New("source não configurada")
	}
	sourceCfg, err := cfg.SourceConfig(sourceName)
	if err != nil {
		return spec{}, err
	}
	if strings.TrimSpace(options.WebhookAddr) != "" && sourceCfg.Driver != "github" {
		return spec{}, errors.New("webhook disponível apenas para source github")
	}
	args := []string{"--root", cfg.Root}
	if cfg.Path != "" {
		configPath := cfg.Path
		if !filepath.IsAbs(configPath) {
			if abs, absErr := filepath.Abs(configPath); absErr == nil {
				configPath = abs
			}
		}
		args = append(args, "--config", configPath)
	}
	args = append(args,
		"daemon",
		"--workers", strconv.Itoa(workers),
		"--control-workers", strconv.Itoa(controlWorkers),
		"--interval", interval.String(),
		"--source", sourceName,
	)
	if repo := strings.TrimSpace(options.Repo); repo != "" {
		args = append(args, "--repo", repo)
	}
	if engine := strings.TrimSpace(options.Engine); engine != "" {
		args = append(args, "--engine", engine)
	}
	if options.BudgetUSD > 0 {
		args = append(args, "--budget", strconv.FormatFloat(options.BudgetUSD, 'f', -1, 64))
	}
	if options.MaxTasks > 0 {
		args = append(args, "--max-tasks", strconv.Itoa(options.MaxTasks))
	}
	if options.AutoApprove {
		args = append(args, "--auto")
	}
	if options.NoWriteBack {
		args = append(args, "--no-write-back")
	}
	if options.Force {
		args = append(args, "--force")
	}
	if statusAddr := strings.TrimSpace(options.StatusAddr); statusAddr != "" {
		args = append(args, "--status-addr", statusAddr)
	}
	if webhookAddr := strings.TrimSpace(options.WebhookAddr); webhookAddr != "" {
		args = append(args, "--webhook-addr", webhookAddr)
	}
	return spec{
		Args:    args,
		WorkDir: cfg.Root,
		LogPath: filepath.Join(cfg.DataDir(), "daemon.log"),
	}, nil
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
