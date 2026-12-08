package cli

import (
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/selfupdate"
)

type daemonInfoParams struct {
	PID            int
	Workers        int
	ControlWorkers int
	Interval       string
	Source         string
	Root           string
	ConfigPath     string
	StatusAddr     string
	CreatePR       bool
	Binary         string
	Args           []string
	WorkDir        string
	LogPath        string
}

// buildDaemonInfo monta o DaemonInfo do start do daemon. O hash do config é
// calculado uma única vez aqui; o heartbeat apenas reescreve o mesmo struct.
func buildDaemonInfo(cfg *config.Config, p daemonInfoParams) control.DaemonInfo {
	version := versionString()
	commit := selfupdate.CurrentCommit()
	if commit == "" {
		commit, _ = selfupdate.BinaryIdentity(version)
	}
	configHash, err := config.FileHash(cfg.Path)
	if err != nil {
		configHash = ""
	}
	return control.DaemonInfo{
		PID:            p.PID,
		StartedAt:      time.Now().UTC(),
		Workers:        p.Workers,
		ControlWorkers: p.ControlWorkers,
		Interval:       p.Interval,
		Source:         p.Source,
		Root:           p.Root,
		ConfigPath:     p.ConfigPath,
		StatusAddr:     p.StatusAddr,
		Version:        version,
		Commit:         commit,
		ConfigHash:     configHash,
		CreatePR:       p.CreatePR,
		Binary:         p.Binary,
		Args:           append([]string(nil), p.Args...),
		WorkDir:        p.WorkDir,
		LogPath:        p.LogPath,
		ConfigWarnings: append([]string(nil), cfg.Warnings...),
	}
}
