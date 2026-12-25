package configedit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/state"
)

// ActiveRuns lista runs não terminais registradas no store, deduplicadas.
func ActiveRuns(store *state.Store) []ActiveRun {
	if store == nil {
		return []ActiveRun{}
	}
	seen := map[string]bool{}
	runs := make([]ActiveRun, 0)
	for _, record := range store.All() {
		if record.RunID == "" || seen[record.RunID] {
			continue
		}
		if control.IsTerminalStatus(record.Status) {
			continue
		}
		seen[record.RunID] = true
		runs = append(runs, ActiveRun{
			RunID:  record.RunID,
			Source: record.Source,
			TaskID: record.ID,
			Status: record.Status,
		})
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].RunID < runs[j].RunID })
	return runs
}

// BuildPreview valida o patch, calcula o diff/hashes e persiste o preview.
func BuildPreview(cfg *config.Config, store *state.Store, patch Patch) (*Preview, error) {
	path, err := resolveConfigPath(cfg)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("config não encontrado em %s", path)
		}
		return nil, err
	}
	normalized, err := normalizePatch(cfg, patch)
	if err != nil {
		return nil, err
	}
	newBytes, err := applyPatchToRaw(rawBytes, cfg, normalized)
	if err != nil {
		return nil, err
	}
	// Reinterpreta o config resultante para capturar avisos de chaves
	// desconhecidas que o patch possa preservar ou introduzir.
	parsed, err := config.ParseBytes(cfg.Root, newBytes)
	if err != nil {
		return nil, err
	}
	baseHash := BytesHash(rawBytes)
	newHash := BytesHash(newBytes)
	relPath, relErr := filepath.Rel(cfg.Root, path)
	if relErr != nil {
		relPath = filepath.Base(path)
	}
	diff := unifiedDiff(relPath, rawBytes, newBytes)

	daemonState := readDaemonState(cfg)
	var mtime time.Time
	if info, statErr := os.Stat(path); statErr == nil {
		mtime = info.ModTime()
	}
	runs := ActiveRuns(store)
	warnings := []string{
		"o preview não aplica nada; use apply com preview_id e confirmação",
		"o restart é uma ação separada via aiw_daemon_restart",
	}
	if len(runs) > 0 {
		warnings = append(warnings, "há runs ativas que serão afetadas por um restart")
	}
	if diff == "" {
		warnings = append(warnings, "patch não altera o config")
	}
	warnings = appendUniqueWarnings(warnings, parsed.Warnings...)

	createdAt := time.Now().UTC()
	preview := &Preview{
		ConfigPath:       path,
		Root:             cfg.Root,
		BaseHash:         baseHash,
		NewHash:          newHash,
		Patch:            normalized,
		Diff:             diff,
		RestartRequired:  restartRequired(daemonState, newHash, baseHash, mtime, true),
		DaemonActive:     daemonState.Active,
		DaemonConfigHash: daemonState.ConfigHash,
		ActiveRuns:       runs,
		Warnings:         warnings,
		CreatedAt:        createdAt,
		ExpiresAt:        createdAt.Add(PreviewTTL),
	}
	preview.PreviewID = previewID(path, baseHash, normalized, newHash)
	if err := persistPreview(cfg, preview); err != nil {
		return nil, err
	}
	return preview, nil
}

func previewID(path, baseHash string, patch Patch, newHash string) string {
	canonical, _ := json.Marshal(patch)
	sum := sha256.Sum256([]byte(path + "\x00" + baseHash + "\x00" + string(canonical) + "\x00" + newHash))
	return previewPrefix + hex.EncodeToString(sum[:])[:16]
}

func previewPath(cfg *config.Config, id string) string {
	return filepath.Join(previewsDir(cfg), id+".json")
}

func persistPreview(cfg *config.Config, preview *Preview) error {
	if err := ensureDir(previewsDir(cfg)); err != nil {
		return err
	}
	data, err := jsonfile.MarshalIndent(preview, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(previewPath(cfg, preview.PreviewID), data, 0o644)
}

func readPreview(cfg *config.Config, id string) (*Preview, error) {
	data, err := os.ReadFile(previewPath(cfg, id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("preview %s não encontrado", id)
		}
		return nil, err
	}
	var preview Preview
	if err := json.Unmarshal(data, &preview); err != nil {
		return nil, fmt.Errorf("preview %s inválido: %w", id, err)
	}
	return &preview, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
