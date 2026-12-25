package control

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
)

type DaemonInfo struct {
	PID            int                `json:"pid"`
	StartedAt      time.Time          `json:"started_at"`
	HeartbeatAt    time.Time          `json:"heartbeat_at"`
	Workers        int                `json:"workers"`
	ControlWorkers int                `json:"control_workers,omitempty"`
	Interval       string             `json:"interval"`
	Source         string             `json:"source,omitempty"`
	Root           string             `json:"root,omitempty"`
	ConfigPath     string             `json:"config_path,omitempty"`
	StatusAddr     string             `json:"status_addr,omitempty"`
	Version        string             `json:"version,omitempty"`
	Commit         string             `json:"commit,omitempty"`
	ConfigHash     string             `json:"config_hash,omitempty"`
	CreatePR       bool               `json:"create_pr,omitempty"`
	Binary         string             `json:"binary,omitempty"`
	Args           []string           `json:"args,omitempty"`
	WorkDir        string             `json:"work_dir,omitempty"`
	LogPath        string             `json:"log_path,omitempty"`
	ConfigWarnings []string           `json:"config_warnings,omitempty"`
	Network        *NetworkHealthInfo `json:"network,omitempty"`
}

// NetworkHealthInfo é o estado de conectividade observado pelo daemon.
type NetworkHealthInfo struct {
	Enabled     bool      `json:"enabled"`
	Available   bool      `json:"available"`
	Attempts    int       `json:"attempts,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	Target      string    `json:"target,omitempty"`
	LastCheckAt time.Time `json:"last_check_at,omitempty"`
	NextCheckAt time.Time `json:"next_check_at,omitempty"`
}

func DaemonPath(cfg *config.Config) string {
	return filepath.Join(cfg.DataDir(), "daemon.json")
}

func WriteDaemonInfo(cfg *config.Config, info DaemonInfo) error {
	info.HeartbeatAt = time.Now().UTC()
	data, err := jsonfile.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(DaemonPath(cfg), data)
}

func ReadDaemonInfo(cfg *config.Config) (DaemonInfo, bool) {
	data, err := os.ReadFile(DaemonPath(cfg))
	if err != nil {
		return DaemonInfo{}, false
	}
	var info DaemonInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return DaemonInfo{}, false
	}
	if info.PID == 0 {
		return DaemonInfo{}, false
	}
	return info, true
}

func RemoveDaemonInfo(cfg *config.Config, pid int) {
	info, ok := ReadDaemonInfo(cfg)
	if !ok || info.PID != pid {
		return
	}
	_ = os.Remove(DaemonPath(cfg))
}

func DaemonActive(cfg *config.Config, maxAge time.Duration) (DaemonInfo, bool) {
	info, ok := ReadDaemonInfo(cfg)
	if !ok {
		return DaemonInfo{}, false
	}
	if maxAge <= 0 {
		maxAge = 15 * time.Second
	}
	if info.HeartbeatAt.IsZero() || time.Since(info.HeartbeatAt) > maxAge {
		return info, false
	}
	return info, true
}
