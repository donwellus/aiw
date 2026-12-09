package daemonstop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/worktree"
)

const DefaultTimeout = 5 * time.Minute

const pollInterval = 100 * time.Millisecond

var (
	forceGrace = 5 * time.Second
	killWait   = 5 * time.Second
)

type Options struct {
	Force             bool
	Timeout           time.Duration
	OnEvent           func(Event)   // nil = sem apresentação, mas ainda observa
	ObserveInterval   time.Duration // <= 0 usa defaultObserveInterval
	HeartbeatInterval time.Duration // 0 desabilita heartbeat
}

type Result struct {
	PID          int           `json:"pid"`
	Drained      bool          `json:"drained"`
	Forced       bool          `json:"forced"`
	TimedOut     bool          `json:"timed_out,omitempty"`
	Elapsed      time.Duration `json:"elapsed"`
	RemovedState bool          `json:"removed_state"`
	Warning      string        `json:"warning,omitempty"`

	ActiveRuns  []ActiveRun       `json:"active_runs"`
	QueuedTasks []QueuedTask      `json:"queued_tasks"`
	Transitions []StageTransition `json:"transitions"`
}

// newResult inicializa os arrays de observabilidade como slices vazios para
// que o JSON e o structuredContent do MCP nunca serializem null.
func newResult() *Result {
	return &Result{
		ActiveRuns:  []ActiveRun{},
		QueuedTasks: []QueuedTask{},
		Transitions: []StageTransition{},
	}
}

func Stop(ctx context.Context, cfg *config.Config, options Options) (*Result, error) {
	started := time.Now()
	if err := validateRoot(ctx, cfg); err != nil {
		return nil, err
	}
	timeout, timeoutOrigin := resolveTimeout(cfg, options)
	lock, err := draining.AcquireLock(cfg.DataDir())
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	result := newResult()
	info, ok := control.ReadDaemonInfo(cfg)
	targetPID := 0
	alive := false
	if ok {
		targetPID = info.PID
		if info.PID > 0 && processAlive(info.PID) {
			result.PID = info.PID
			alive = true
		}
	}

	if !alive {
		_ = draining.Clear(cfg.DataDir())
		result.Elapsed = time.Since(started)
		return finishStop(cfg, result, targetPID, nil)
	}

	activeRuns, queuedTasks := collectSnapshot(cfg, time.Now())
	result.ActiveRuns = activeRuns
	result.QueuedTasks = queuedTasks

	if options.Force {
		result.Forced = true
		emitEvent(options, Event{
			Kind:        EventSnapshot,
			PID:         targetPID,
			Forced:      true,
			Timeout:     timeout,
			ActiveRuns:  result.ActiveRuns,
			QueuedTasks: result.QueuedTasks,
			At:          time.Now(),
		})
		if escalateErr := escalate(ctx, targetPID); escalateErr != nil {
			result.Elapsed = time.Since(started)
			_ = draining.Clear(cfg.DataDir())
			return finishStop(cfg, result, targetPID, escalateErr)
		}
		_ = draining.Clear(cfg.DataDir())
		_ = daemonevents.RecordWithConfig(context.Background(), cfg, daemonevents.Event{
			Name: daemonevents.EventStopped,
			PID:  targetPID,
			Meta: map[string]any{"reason": "forced", "forced": true},
		})
		result.Elapsed = time.Since(started)
		return finishStop(cfg, result, targetPID, nil)
	}

	requestedAt := time.Now().UTC()
	state := draining.State{
		PID:           targetPID,
		RequesterPID:  os.Getpid(),
		RequestedAt:   requestedAt,
		DeadlineAt:    requestedAt.Add(timeout),
		Reason:        "stop",
		Timeout:       timeout.String(),
		TimeoutOrigin: timeoutOrigin,
	}
	if err := draining.Write(cfg.DataDir(), state); err != nil {
		result.Elapsed = time.Since(started)
		return result, fmt.Errorf("registrando pedido de drain: %w", err)
	}

	emitEvent(options, Event{
		Kind:        EventSnapshot,
		PID:         targetPID,
		Timeout:     timeout,
		ActiveRuns:  result.ActiveRuns,
		QueuedTasks: result.QueuedTasks,
		At:          time.Now(),
	})
	stopObservation := startObservation(cfg, options, result, targetPID, started)

	exited, ctxErr := waitExit(ctx, targetPID, timeout)
	stopObservation()
	if !exited && !processAlive(targetPID) {
		exited = true
	}
	if exited {
		result.Drained = true
		_ = draining.Clear(cfg.DataDir())
		result.Elapsed = time.Since(started)
		return finishStop(cfg, result, targetPID, nil)
	}

	// Timeout sem --force: aborta o drain e mantém o daemon vivo.
	_ = draining.Clear(cfg.DataDir())
	_ = daemonevents.RecordWithConfig(context.Background(), cfg, daemonevents.Event{
		Name: daemonevents.EventDrainTimeout,
		PID:  targetPID,
		Meta: map[string]any{"timeout": timeout.String(), "timeout_origin": timeoutOrigin, "reason": "stop"},
	})
	result.TimedOut = true
	result.Elapsed = time.Since(started)
	if ctxErr != nil {
		return result, fmt.Errorf("stop cancelado após %s; daemon %d mantido vivo", timeout, targetPID)
	}
	return result, fmt.Errorf("drain excedeu %s; daemon %d foi mantido vivo e retomará o funcionamento (use --force para encerrar)", timeout, targetPID)
}

func finishStop(cfg *config.Config, result *Result, targetPID int, stopErr error) (*Result, error) {
	removed, warning, rmErr := removeState(cfg, targetPID)
	result.RemovedState = removed
	result.Warning = warning
	if rmErr != nil {
		if stopErr != nil {
			return result, fmt.Errorf("%v; falha ao limpar daemon.json: %w", stopErr, rmErr)
		}
		return result, rmErr
	}
	return result, stopErr
}

// resolveTimeout aplica flag/override > defaults.drain_timeout > 5m.
// Options.Timeout <= 0 significa "não informado" nesse caminho.
func resolveTimeout(cfg *config.Config, options Options) (time.Duration, string) {
	configured, configuredSet := cfg.Defaults.DrainTimeoutValue()
	return draining.ResolveTimeout(options.Timeout, options.Timeout > 0, configured, configuredSet, DefaultTimeout)
}

func validateRoot(ctx context.Context, cfg *config.Config) error {
	if cfg == nil {
		return errors.New("configuração vazia")
	}
	if main, err := worktree.CanonicalProjectRoot(ctx, cfg.Root); err == nil && main != "" && main != cfg.Root {
		return fmt.Errorf("root %s é uma worktree AIW; execute o stop a partir do repositório principal %s", cfg.Root, main)
	}
	return nil
}

func escalate(ctx context.Context, pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("enviando SIGTERM ao daemon: %w", err)
	}
	if exited, _ := waitExit(ctx, pid, forceGrace); exited {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("enviando SIGKILL ao daemon: %w", err)
	}
	exited, _ := waitExit(context.Background(), pid, killWait)
	if !exited {
		return fmt.Errorf("processo %d continua vivo após SIGKILL", pid)
	}
	return nil
}

func waitExit(ctx context.Context, pid int, d time.Duration) (bool, error) {
	deadline := time.Now().Add(d)
	for {
		if !processAlive(pid) {
			return true, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		time.Sleep(pollInterval)
	}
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

func removeState(cfg *config.Config, targetPID int) (bool, string, error) {
	path := control.DaemonPath(cfg)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "", nil
		}
		return false, "", err
	}

	var info control.DaemonInfo
	if err := json.Unmarshal(data, &info); err != nil || info.PID <= 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, "", err
		}
		return true, "", nil
	}

	if info.PID == targetPID {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, "", err
		}
		return true, "", nil
	}

	if processAlive(info.PID) {
		warning := fmt.Sprintf("daemon.json preservado: pertence ao processo %d em execução (não %d)", info.PID, targetPID)
		return false, warning, nil
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, "", err
	}
	return true, "", nil
}
