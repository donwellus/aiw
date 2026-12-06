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
	"github.com/donwellus/aiw/internal/worktree"
)

const DefaultTimeout = 5 * time.Minute

const pollInterval = 100 * time.Millisecond

var (
	forceGrace = 5 * time.Second
	killWait   = 5 * time.Second
)

type Options struct {
	Force   bool
	Timeout time.Duration
}

type Result struct {
	PID          int           `json:"pid"`
	Drained      bool          `json:"drained"`
	Forced       bool          `json:"forced"`
	Elapsed      time.Duration `json:"elapsed"`
	RemovedState bool          `json:"removed_state"`
	Warning      string        `json:"warning,omitempty"`
}

func Stop(ctx context.Context, cfg *config.Config, options Options) (*Result, error) {
	started := time.Now()
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if err := validateRoot(ctx, cfg); err != nil {
		return nil, err
	}

	result := &Result{}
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

	var stopErr error
	if alive {
		if options.Force {
			result.Forced = true
			if err := escalate(ctx, targetPID); err != nil {
				stopErr = err
			}
		} else if err := syscall.Kill(targetPID, syscall.SIGINT); err != nil && !errors.Is(err, syscall.ESRCH) {
			stopErr = fmt.Errorf("enviando SIGINT ao daemon: %w", err)
		} else {
			exited, ctxErr := waitExit(ctx, targetPID, timeout)
			switch {
			case ctxErr != nil:
				_ = syscall.Kill(targetPID, syscall.SIGKILL)
				_, _ = waitExit(context.Background(), targetPID, killWait)
				result.Forced = true
				stopErr = fmt.Errorf("stop cancelado: %w", ctxErr)
			case exited:
				result.Drained = true
			default:
				result.Forced = true
				if err := escalate(ctx, targetPID); err != nil {
					stopErr = fmt.Errorf("drain excedeu %s; %w", timeout, err)
				} else {
					stopErr = fmt.Errorf("drain excedeu %s; processo %d encerrado por escalonamento (SIGTERM/SIGKILL)", timeout, targetPID)
				}
			}
		}
	}

	removed, warning, rmErr := removeState(cfg, targetPID)
	result.RemovedState = removed
	result.Warning = warning
	result.Elapsed = time.Since(started)

	if rmErr != nil {
		if stopErr != nil {
			return result, fmt.Errorf("%v; falha ao limpar daemon.json: %w", stopErr, rmErr)
		}
		return result, rmErr
	}
	return result, stopErr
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
