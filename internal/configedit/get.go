package configedit

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/state"
)

// Get lê o config bruto, redige segredos e informa se um restart é necessário.
func Get(cfg *config.Config, store *state.Store) (Info, error) {
	_ = store
	path, err := resolveConfigPath(cfg)
	if err != nil {
		return Info{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Info{}, fmt.Errorf("config não encontrado em %s", path)
		}
		return Info{}, err
	}
	hash := BytesHash(data)
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return Info{}, fmt.Errorf("config inválida: %w", err)
	}
	redactSecrets(raw)
	state := readDaemonState(cfg)
	var mtime time.Time
	if fileInfo, statErr := os.Stat(path); statErr == nil {
		mtime = fileInfo.ModTime()
	}
	return Info{
		Config:           raw,
		Path:             path,
		Root:             cfg.Root,
		Hash:             hash,
		DaemonActive:     state.Active,
		DaemonConfigHash: state.ConfigHash,
		RestartRequired:  restartRequired(state, hash, hash, mtime, false),
		Warnings:         append([]string(nil), cfg.Warnings...),
	}, nil
}

func redactSecrets(raw map[string]any) {
	if raw == nil {
		return
	}
	if telemetry, ok := raw["telemetry"].(map[string]any); ok {
		if _, ok := telemetry["public_key"]; ok {
			telemetry["public_key"] = RedactedMarker
		}
		if _, ok := telemetry["secret_key"]; ok {
			telemetry["secret_key"] = RedactedMarker
		}
	}
	engines, ok := raw["engines"].(map[string]any)
	if !ok {
		return
	}
	for _, engine := range engines {
		engineMap, ok := engine.(map[string]any)
		if !ok {
			continue
		}
		mcp, ok := engineMap["mcp"].(map[string]any)
		if !ok {
			continue
		}
		for _, server := range mcp {
			serverMap, ok := server.(map[string]any)
			if !ok {
				continue
			}
			headers, ok := serverMap["headers"].(map[string]any)
			if !ok {
				continue
			}
			for key := range headers {
				headers[key] = RedactedMarker
			}
		}
	}
}
