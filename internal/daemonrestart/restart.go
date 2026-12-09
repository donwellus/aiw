package daemonrestart

import (
	"context"
	"encoding/json"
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
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/daemonstart"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/prompts"
)

const DefaultTimeout = 15 * time.Minute

type State struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	OldPID     int       `json:"old_pid,omitempty"`
	NewPID     int       `json:"new_pid,omitempty"`
	OldArgs    []string  `json:"old_args,omitempty"`
	NewArgs    []string  `json:"new_args,omitempty"`
	Workers    int       `json:"workers,omitempty"`
	Message    string    `json:"message,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}

type Spec struct {
	Binary  string   `json:"binary"`
	Args    []string `json:"args"`
	WorkDir string   `json:"work_dir"`
	LogPath string   `json:"log_path"`
}

type RestartPlan struct {
	Spec       Spec
	OldArgs    []string
	NewArgs    []string
	Workers    int
	PromptsDir string
}

// RunOptions controla o restart gracioso.
type RunOptions struct {
	Force     bool
	Timeout   time.Duration
	Overrides daemonstart.Options
	RequestID string
}

// Run mantém a assinatura histórica; equivale a um restart gracioso sem force.
func Run(cfg *config.Config, id string, timeout time.Duration, overrides daemonstart.Options) error {
	return RunWithOptions(cfg, RunOptions{RequestID: id, Timeout: timeout, Overrides: overrides})
}

// resolveTimeouts separa o prazo do drain (flag > config > 15m) da espera de
// heartbeat do novo daemon (flag > 15m; config nunca encurta o heartbeat).
func resolveTimeouts(cfg *config.Config, explicit time.Duration) (drain time.Duration, drainOrigin string, heartbeat time.Duration) {
	configured, configuredSet := cfg.Defaults.DrainTimeoutValue()
	drain, drainOrigin = draining.ResolveTimeout(explicit, explicit > 0, configured, configuredSet, DefaultTimeout)
	heartbeat = explicit
	if heartbeat <= 0 {
		heartbeat = DefaultTimeout
	}
	return drain, drainOrigin, heartbeat
}

func RunWithOptions(cfg *config.Config, opts RunOptions) error {
	id := opts.RequestID
	if strings.TrimSpace(id) == "" {
		id = NewID()
	}
	drainTimeout, drainOrigin, heartbeatTimeout := resolveTimeouts(cfg, opts.Timeout)
	state := State{ID: id, Status: "running", StartedAt: time.Now().UTC()}
	if err := writeState(cfg, state); err != nil {
		return err
	}
	lock, err := draining.AcquireLock(cfg.DataDir())
	if err != nil {
		state.Status = "failed"
		state.Message = err.Error()
		state.FinishedAt = time.Now().UTC()
		_ = writeState(cfg, state)
		return err
	}
	defer lock.Release()

	info, active := control.DaemonActive(cfg, 0)
	if !active {
		return failState(cfg, state, errors.New("daemon não está ativo"))
	}
	plan, err := BuildRestartPlan(cfg, info, opts.Overrides)
	if err != nil {
		return failState(cfg, state, err)
	}
	// Valida os prompts antes de escrever drain, sinalizar o daemon antigo ou
	// escalar --force. Em erro o daemon antigo permanece vivo.
	_, warnings, err := prompts.Load(plan.PromptsDir)
	prompts.LogWarnings(nil, warnings)
	if err != nil {
		return failState(cfg, state, err)
	}
	state.OldPID = info.PID
	state.OldArgs = plan.OldArgs
	state.NewArgs = plan.NewArgs
	state.Workers = plan.Workers
	if err := writeState(cfg, state); err != nil {
		return err
	}
	if err := appendAuditLog(cfg, id, plan); err != nil {
		return failState(cfg, state, err)
	}

	if opts.Force {
		if err := escalate(info.PID); err != nil {
			return failState(cfg, state, err)
		}
		_ = draining.Clear(cfg.DataDir())
	} else {
		requestedAt := time.Now().UTC()
		drainState := draining.State{
			RequestID:     id,
			PID:           info.PID,
			RequesterPID:  os.Getpid(),
			RequestedAt:   requestedAt,
			DeadlineAt:    requestedAt.Add(drainTimeout),
			Reason:        "restart",
			Timeout:       drainTimeout.String(),
			TimeoutOrigin: drainOrigin,
		}
		if err := draining.Write(cfg.DataDir(), drainState); err != nil {
			return failState(cfg, state, err)
		}
		deadline := time.Now().Add(drainTimeout)
		for processAlive(info.PID) {
			if time.Now().After(deadline) {
				_ = draining.Clear(cfg.DataDir())
				_ = daemonevents.RecordWithConfig(context.Background(), cfg, daemonevents.Event{
					Name:      daemonevents.EventDrainTimeout,
					PID:       info.PID,
					RequestID: id,
					Meta:      map[string]any{"timeout": drainTimeout.String(), "timeout_origin": drainOrigin, "reason": "restart"},
				})
				return failState(cfg, state, fmt.Errorf("daemon %d não encerrou após %s; daemon mantido vivo e novo daemon não foi iniciado (use --force)", info.PID, drainTimeout))
			}
			time.Sleep(250 * time.Millisecond)
		}
	}

	// Nunca herdar o estado de drain para o novo processo.
	_ = draining.Clear(cfg.DataDir())
	logFile, err := os.OpenFile(logPath(cfg, plan.Spec), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return failState(cfg, state, err)
	}
	defer logFile.Close()
	cmd := exec.Command(plan.Spec.Binary, plan.Spec.Args...)
	cmd.Dir = plan.Spec.WorkDir
	cmd.Env = os.Environ()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return failState(cfg, state, fmt.Errorf("iniciando novo daemon: %w", err))
	}
	newPID := cmd.Process.Pid
	_ = cmd.Process.Release()
	state.NewPID = newPID
	if err := writeState(cfg, state); err != nil {
		return err
	}
	deadline := time.Now().Add(heartbeatTimeout)
	for time.Now().Before(deadline) {
		next, nextActive := control.DaemonActive(cfg, 5*time.Second)
		if nextActive && next.PID != info.PID {
			state.Status = "succeeded"
			state.Message = "daemon reiniciado"
			state.FinishedAt = time.Now().UTC()
			_ = writeState(cfg, state)
			return nil
		}
		if !processAlive(newPID) {
			return failState(cfg, state, errors.New("novo daemon encerrou antes de publicar heartbeat"))
		}
		time.Sleep(250 * time.Millisecond)
	}
	return failState(cfg, state, errors.New("novo daemon não publicou heartbeat dentro do timeout"))
}

func escalate(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("enviando SIGTERM ao daemon: %w", err)
	}
	if !waitGone(pid, 5*time.Second) {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("enviando SIGKILL ao daemon: %w", err)
		}
		if !waitGone(pid, 5*time.Second) {
			return fmt.Errorf("processo %d continua vivo após SIGKILL", pid)
		}
	}
	return nil
}

func waitGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !processAlive(pid)
}

func Latest(cfg *config.Config) (State, bool) {
	data, err := os.ReadFile(filepath.Join(restartsDir(cfg), "latest.json"))
	if err != nil {
		return State{}, false
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, false
	}
	return state, true
}

func StatePath(cfg *config.Config, id string) string {
	return filepath.Join(restartsDir(cfg), id+".json")
}

func LogPath(cfg *config.Config, id string) string {
	return filepath.Join(restartsDir(cfg), id+".log")
}

func NewID() string {
	return fmt.Sprintf("rs-%s-%d", time.Now().UTC().Format("20060102-150405"), time.Now().UnixNano()%1_000_000)
}

func resolveBase(info control.DaemonInfo) (Spec, error) {
	spec := Spec{Binary: info.Binary, Args: append([]string(nil), info.Args...), WorkDir: info.WorkDir, LogPath: info.LogPath}
	if spec.Binary == "" {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(info.PID), "cmdline"))
		if err != nil {
			return Spec{}, fmt.Errorf("lendo cmdline do daemon: %w", err)
		}
		parts := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
		if len(parts) == 0 || parts[0] == "" {
			return Spec{}, errors.New("cmdline do daemon vazia")
		}
		spec.Binary = parts[0]
		spec.Args = parts[1:]
	}
	if spec.WorkDir == "" {
		if target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(info.PID), "cwd")); err == nil {
			spec.WorkDir = target
		}
	}
	if spec.LogPath == "" {
		if target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(info.PID), "fd", "1")); err == nil && filepath.IsAbs(target) && !strings.HasPrefix(target, "/dev/") && !strings.HasPrefix(target, "pipe:") {
			spec.LogPath = target
		}
	}
	if spec.WorkDir == "" {
		spec.WorkDir = "."
	}
	if spec.Binary == "" || len(spec.Args) == 0 {
		return Spec{}, errors.New("launch spec do daemon incompleta")
	}
	return spec, nil
}

// BuildRestartPlan reconstrói os argumentos gerenciados a partir da config e
// dos overrides, preservando apenas as flags não gerenciadas do processo antigo.
func BuildRestartPlan(cfg *config.Config, info control.DaemonInfo, overrides daemonstart.Options) (RestartPlan, error) {
	base, err := resolveBase(info)
	if err != nil {
		return RestartPlan{}, err
	}
	oldArgs := append([]string(nil), base.Args...)
	inherited, raw := parseOldArgs(oldArgs)

	merged := overrides
	merged.Repo = inherited.Repo
	merged.AutoApprove = inherited.AutoApprove
	merged.NoWriteBack = inherited.NoWriteBack
	merged.StatusAddr = inherited.StatusAddr
	merged.WebhookAddr = inherited.WebhookAddr

	resolved, err := daemonstart.ResolveOptions(cfg, merged)
	if err != nil {
		return RestartPlan{}, err
	}
	managed, err := daemonstart.BuildArgs(cfg, resolved)
	if err != nil {
		return RestartPlan{}, err
	}
	newArgs := append(append([]string(nil), managed...), raw...)
	base.Args = newArgs
	return RestartPlan{
		Spec:       base,
		OldArgs:    oldArgs,
		NewArgs:    newArgs,
		Workers:    resolved.Workers,
		PromptsDir: cfg.PromptDirectory(resolved.Repo),
	}, nil
}

func splitFlag(token string) (name, value string, hasValue bool) {
	if strings.HasPrefix(token, "--") {
		if idx := strings.Index(token, "="); idx >= 0 {
			return token[:idx], token[idx+1:], true
		}
	}
	return token, "", false
}

func boolFlagValue(hasValue bool, value string) bool {
	if !hasValue {
		return true
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return true
	}
	return parsed
}

func parseOldArgs(args []string) (daemonstart.Options, []string) {
	var inherited daemonstart.Options
	var raw []string
	for i := 0; i < len(args); i++ {
		token := args[i]
		if token == "daemon" || !strings.HasPrefix(token, "-") {
			continue
		}
		name, value, hasValue := splitFlag(token)
		switch name {
		case "--root", "--config",
			"--workers", "--control-workers", "--interval", "--source", "--engine", "--budget", "--max-tasks":
			if !hasValue && i+1 < len(args) {
				i++
			}
		case "--force":
			continue
		case "--repo":
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
				i++
			}
			inherited.Repo = value
		case "--auto":
			inherited.AutoApprove = boolFlagValue(hasValue, value)
		case "--no-write-back":
			inherited.NoWriteBack = boolFlagValue(hasValue, value)
		case "--status-addr":
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
				i++
			}
			inherited.StatusAddr = value
		case "--webhook-addr":
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
				i++
			}
			inherited.WebhookAddr = value
		case "--drain-timeout", "--pause-poll":
			raw = append(raw, token)
			if !hasValue && i+1 < len(args) {
				raw = append(raw, args[i+1])
				i++
			}
		default:
			raw = append(raw, token)
			if !hasValue && i+1 < len(args) {
				next := args[i+1]
				if !strings.HasPrefix(next, "-") && next != "daemon" {
					raw = append(raw, next)
					i++
				}
			}
		}
	}
	return inherited, raw
}

func appendAuditLog(cfg *config.Config, id string, plan RestartPlan) error {
	path := LogPath(cfg, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintf(file, "%s old_args=%q new_args=%q workers=%d\n",
		time.Now().UTC().Format(time.RFC3339), plan.OldArgs, plan.NewArgs, plan.Workers)
	return err
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !procfsAvailable() {
			return !childExited(pid)
		}
		return false
	}
	fields := strings.Fields(string(data))
	return len(fields) < 3 || fields[2] != "Z"
}

func procfsAvailable() bool {
	_, err := os.Stat("/proc")
	return err == nil
}

func childExited(pid int) bool {
	var status syscall.WaitStatus
	wpid, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
	return err == nil && wpid == pid
}

func writeState(cfg *config.Config, state State) error {
	if err := os.MkdirAll(restartsDir(cfg), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	statePath := StatePath(cfg, state.ID)
	if err := os.WriteFile(statePath, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(restartsDir(cfg), "latest.json"), append(data, '\n'), 0o644)
}

func failState(cfg *config.Config, state State, err error) error {
	state.Status = "failed"
	state.Message = err.Error()
	state.FinishedAt = time.Now().UTC()
	_ = writeState(cfg, state)
	return err
}

func restartsDir(cfg *config.Config) string {
	return filepath.Join(cfg.DataDir(), "control", "restarts")
}

func logPath(cfg *config.Config, spec Spec) string {
	if spec.LogPath != "" {
		return spec.LogPath
	}
	return filepath.Join(cfg.DataDir(), "daemon.log")
}
