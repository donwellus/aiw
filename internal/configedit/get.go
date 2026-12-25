package configedit

import (
	"fmt"
	"os"
	"strings"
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
	if raw == nil {
		raw = map[string]any{}
	}
	injectEffectiveDependencies(raw, cfg)
	injectBaseUpdateEffective(raw)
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

// injectEffectiveDependencies garante que raw["dependencies"] exiba o modo
// efetivo de dependencies.start_after: valor explícito normalizado do disco
// quando presente; default efetivo ("done") quando ausente/vazio. Preserva as
// demais chaves cruas e não modifica segredos já redigidos.
func injectEffectiveDependencies(raw map[string]any, cfg *config.Config) {
	if raw == nil {
		return
	}
	dependencies, ok := raw["dependencies"].(map[string]any)
	if !ok {
		dependencies = map[string]any{}
		raw["dependencies"] = dependencies
	}
	effective := ""
	if value, ok := dependencies["start_after"].(string); ok {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			effective = strings.ToLower(trimmed)
		}
	}
	if effective == "" {
		effective = "done"
		if cfg != nil {
			effective = cfg.Dependencies.StartAfterValue()
		}
	}
	dependencies["start_after"] = effective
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
			for _, field := range []string{"headers", "environment"} {
				values, ok := serverMap[field].(map[string]any)
				if !ok {
					continue
				}
				for key := range values {
					values[key] = RedactedMarker
				}
			}
		}
	}
}

// injectBaseUpdateEffective normaliza somente as chaves presentes de
// delivery.base_update.default_branch/stacked no YAML bruto. Ausência de bloco
// ou de chave é significativa (legado) e não é preenchida/inventada.
func injectBaseUpdateEffective(raw map[string]any) {
	if raw == nil {
		return
	}
	delivery, ok := raw["delivery"].(map[string]any)
	if !ok {
		return
	}
	baseUpdate, ok := delivery["base_update"].(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"default_branch", "stacked"} {
		value, ok := baseUpdate[key].(string)
		if !ok {
			continue
		}
		baseUpdate[key] = strings.ToLower(strings.TrimSpace(value))
	}
}
