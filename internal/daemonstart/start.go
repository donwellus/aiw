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
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/worktree"
	"github.com/donwellus/aiw/prompts"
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
	if stale, ok := control.ReadDaemonInfo(cfg); ok && stale.PID > 0 && process.Alive(stale.PID) {
		return nil, fmt.Errorf("processo %d está registrado como daemon, mas o heartbeat está expirado; use aiw daemon restart", stale.PID)
	}
	// Valida o env_file antes de qualquer efeito colateral do start (limpar
	// drain, criar log ou spawnar o processo filho).
	if err := cfg.ValidateEnvFile(); err != nil {
		return nil, err
	}
	// Valida o conjunto de prompts antes de qualquer efeito colateral do start
	// (limpar drain, criar log ou spawnar o processo filho).
	resolved, err := ResolveOptions(cfg, options)
	if err != nil {
		return nil, err
	}
	_, warnings, err := prompts.Load(cfg.PromptDirectory(resolved.Repo))
	prompts.LogWarnings(nil, warnings)
	if err != nil {
		return nil, err
	}
	// Sem daemon ativo, qualquer drain é resíduo de crash/stop abortado.
	_ = draining.Clear(cfg.DataDir())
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
	pid, err := process.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("iniciando daemon: %w", err)
	}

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
		if !process.Alive(pid) {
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

// ResolveOptions aplica a precedência override > config > default e valida os
// valores efetivos do daemon. Engine é a exceção: só existe quando há override
// explícito, preservando a resolução por estágio no pipeline.
func ResolveOptions(cfg *config.Config, overrides Options) (Options, error) {
	if cfg == nil {
		return Options{}, errors.New("configuração vazia")
	}
	resolved := overrides

	if overrides.Workers < 0 {
		return Options{}, errors.New("workers precisa ser >= 1")
	}
	resolved.Workers = overrides.Workers
	if resolved.Workers == 0 {
		resolved.Workers = cfg.Defaults.Workers
	}
	if resolved.Workers < 1 {
		return Options{}, errors.New("workers precisa ser >= 1")
	}

	controlWorkers := overrides.ControlWorkers
	if controlWorkers <= 0 {
		controlWorkers = cfg.Defaults.ControlWorkers
	}
	if controlWorkers < 1 {
		return Options{}, errors.New("--control-workers precisa ser >= 1")
	}
	resolved.ControlWorkers = controlWorkers

	if overrides.Interval < 0 {
		return Options{}, errors.New("interval inválido")
	}
	resolved.Interval = overrides.Interval
	if resolved.Interval == 0 {
		resolved.Interval = cfg.Defaults.Interval.Std()
	}
	if resolved.Interval <= 0 {
		resolved.Interval = time.Minute
	}

	resolved.Source = strings.TrimSpace(overrides.Source)
	if resolved.Source == "" {
		resolved.Source = cfg.DefaultSource
	}
	if resolved.Source == "" {
		return Options{}, errors.New("source não configurada")
	}
	sourceCfg, err := cfg.SourceConfig(resolved.Source)
	if err != nil {
		return Options{}, err
	}

	resolved.Engine = strings.TrimSpace(overrides.Engine)
	if resolved.Engine != "" {
		if _, err := cfg.EngineConfig(resolved.Engine); err != nil {
			return Options{}, err
		}
	}

	if overrides.BudgetUSD < 0 {
		return Options{}, errors.New("budget inválido")
	}
	resolved.BudgetUSD = overrides.BudgetUSD
	if resolved.BudgetUSD == 0 {
		resolved.BudgetUSD = cfg.Defaults.BudgetUSD
	}

	if overrides.MaxTasks < 0 {
		return Options{}, errors.New("max-tasks inválido")
	}
	resolved.MaxTasks = overrides.MaxTasks
	resolved.Force = overrides.Force

	if strings.TrimSpace(resolved.WebhookAddr) != "" && sourceCfg.Driver != "github" {
		return Options{}, errors.New("webhook disponível apenas para source github")
	}
	return resolved, nil
}

// BuildArgs monta os argumentos do processo daemon a partir de opções já
// resolvidas por ResolveOptions.
func BuildArgs(cfg *config.Config, opts Options) ([]string, error) {
	if cfg == nil {
		return nil, errors.New("configuração vazia")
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
		"--workers", strconv.Itoa(opts.Workers),
		"--control-workers", strconv.Itoa(opts.ControlWorkers),
		"--interval", opts.Interval.String(),
		"--source", opts.Source,
	)
	if repo := strings.TrimSpace(opts.Repo); repo != "" {
		args = append(args, "--repo", repo)
	}
	if engine := strings.TrimSpace(opts.Engine); engine != "" {
		args = append(args, "--engine", engine)
	}
	if opts.BudgetUSD > 0 {
		args = append(args, "--budget", strconv.FormatFloat(opts.BudgetUSD, 'f', -1, 64))
	}
	if opts.MaxTasks > 0 {
		args = append(args, "--max-tasks", strconv.Itoa(opts.MaxTasks))
	}
	if opts.AutoApprove {
		args = append(args, "--auto")
	}
	if opts.NoWriteBack {
		args = append(args, "--no-write-back")
	}
	if opts.Force {
		args = append(args, "--force")
	}
	if statusAddr := strings.TrimSpace(opts.StatusAddr); statusAddr != "" {
		args = append(args, "--status-addr", statusAddr)
	}
	if webhookAddr := strings.TrimSpace(opts.WebhookAddr); webhookAddr != "" {
		args = append(args, "--webhook-addr", webhookAddr)
	}
	return args, nil
}

func buildSpec(cfg *config.Config, options Options) (spec, error) {
	if cfg == nil {
		return spec{}, errors.New("configuração vazia")
	}
	if main, err := worktree.CanonicalProjectRoot(context.Background(), cfg.Root); err == nil && main != "" && main != cfg.Root {
		return spec{}, fmt.Errorf("root %s é uma worktree AIW; inicie o daemon a partir do repositório principal %s", cfg.Root, main)
	}
	resolved, err := ResolveOptions(cfg, options)
	if err != nil {
		return spec{}, err
	}
	args, err := BuildArgs(cfg, resolved)
	if err != nil {
		return spec{}, err
	}
	return spec{
		Args:    args,
		WorkDir: cfg.Root,
		LogPath: filepath.Join(cfg.DataDir(), "daemon.log"),
	}, nil
}
