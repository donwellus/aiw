package daemonrestart

import (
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
	"github.com/donwellus/aiw/internal/daemonstart"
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
	Spec    Spec
	OldArgs []string
	NewArgs []string
	Workers int
}

func Run(cfg *config.Config, id string, timeout time.Duration, overrides daemonstart.Options) error {
	if strings.TrimSpace(id) == "" {
		id = NewID()
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	state := State{ID: id, Status: "running", StartedAt: time.Now().UTC()}
	if err := writeState(cfg, state); err != nil {
		return err
	}
	lock, err := acquireLock(cfg)
	if err != nil {
		state.Status = "failed"
		state.Message = err.Error()
		state.FinishedAt = time.Now().UTC()
		_ = writeState(cfg, state)
		return err
	}
	defer releaseLock(lock)

	info, active := control.DaemonActive(cfg, 0)
	if !active {
		return failState(cfg, state, errors.New("daemon não está ativo"))
	}
	plan, err := BuildRestartPlan(cfg, info, overrides)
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
	if err := syscall.Kill(info.PID, syscall.SIGINT); err != nil && !errors.Is(err, syscall.ESRCH) {
		return failState(cfg, state, fmt.Errorf("enviando SIGINT ao daemon: %w", err))
	}
	deadline := time.Now().Add(timeout)
	for processAlive(info.PID) {
		if time.Now().After(deadline) {
			return failState(cfg, state, fmt.Errorf("daemon %d não encerrou após %s; novo daemon não foi iniciado", info.PID, timeout))
		}
		time.Sleep(250 * time.Millisecond)
	}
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
	return RestartPlan{Spec: base, OldArgs: oldArgs, NewArgs: newArgs, Workers: resolved.Workers}, nil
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

func acquireLock(cfg *config.Config) (*os.File, error) {
	dir := filepath.Join(cfg.DataDir(), "control")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "restart.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("já existe um restart em andamento")
		}
		return nil, err
	}
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	return file, nil
}

func releaseLock(file *os.File) {
	if file == nil {
		return
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
}
