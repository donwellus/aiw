package configedit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/state"
)

var previewIDPattern = regexp.MustCompile(`^cp-[0-9a-f]{16}$`)

// afterRenameHook é um gancho de teste executado após o rename atômico.
var afterRenameHook func(path string)

// Apply aplica um preview de forma atômica, com lock, backup e auditoria.
func Apply(cfg *config.Config, store *state.Store, opts ApplyOptions) (*ApplyResult, error) {
	previewID := strings.TrimSpace(opts.PreviewID)
	reason := strings.TrimSpace(opts.Reason)
	if !opts.Confirm {
		return nil, errors.New("apply exige confirm=true")
	}
	if previewID == "" {
		return nil, errors.New("preview_id obrigatório")
	}
	if reason == "" {
		return nil, errors.New("motivo obrigatório")
	}
	if opts.Origin != OriginCLI && opts.Origin != OriginCoordinator {
		return nil, fmt.Errorf("origem inválida: %q", opts.Origin)
	}
	if !previewIDPattern.MatchString(previewID) {
		return nil, fmt.Errorf("preview_id inválido: %q", previewID)
	}
	path, err := resolveConfigPath(cfg)
	if err != nil {
		return nil, err
	}
	if err := ensureConfigControlDirs(cfg); err != nil {
		return nil, err
	}
	lock, err := acquireApplyLock(cfg)
	if err != nil {
		return nil, err
	}
	defer releaseApplyLock(lock)

	preview, err := readPreview(cfg, previewID)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(preview.ConfigPath) != path {
		return nil, fmt.Errorf("preview pertence a outro config: %s", preview.ConfigPath)
	}
	if filepath.Clean(preview.Root) != filepath.Clean(cfg.Root) {
		return nil, fmt.Errorf("preview pertence a outra raiz: %s", preview.Root)
	}
	now := time.Now().UTC()
	if now.After(preview.ExpiresAt) {
		return nil, fmt.Errorf("preview %s expirado", previewID)
	}

	currentHash, err := FileHash(path)
	if err != nil {
		recordAudit(cfg, preview, opts, false, err.Error())
		return nil, err
	}
	if currentHash != preview.BaseHash {
		message := "config alterado desde o preview (hash divergente)"
		recordAudit(cfg, preview, opts, false, message)
		return nil, errors.New(message)
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		recordAudit(cfg, preview, opts, false, err.Error())
		return nil, err
	}
	newBytes, err := applyPatchToRaw(rawBytes, cfg, preview.Patch)
	if err != nil {
		recordAudit(cfg, preview, opts, false, err.Error())
		return nil, err
	}
	if BytesHash(newBytes) != preview.NewHash {
		message := "conteúdo recalculado diverge do preview (hash inconsistente)"
		recordAudit(cfg, preview, opts, false, message)
		return nil, errors.New(message)
	}

	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(path); statErr == nil {
		mode = info.Mode().Perm()
	}

	backupPath, err := writeBackup(cfg, previewID, rawBytes)
	if err != nil {
		recordAudit(cfg, preview, opts, false, err.Error())
		return nil, err
	}
	if err := atomicWriteConfig(cfg.Root, path, newBytes, mode); err != nil {
		recordAudit(cfg, preview, opts, false, err.Error())
		return nil, err
	}
	if afterRenameHook != nil {
		afterRenameHook(path)
	}
	writtenHash, hashErr := FileHash(path)
	if hashErr != nil || writtenHash != preview.NewHash {
		restoreErr := atomicWriteConfig(cfg.Root, path, rawBytes, mode)
		message := "hash gravado diverge do preview"
		if hashErr != nil {
			message = hashErr.Error()
		}
		if restoreErr != nil {
			message = fmt.Sprintf("%s; falha ao restaurar backup: %v", message, restoreErr)
		}
		recordAudit(cfg, preview, opts, false, message)
		return nil, errors.New(message)
	}

	daemonState := readDaemonState(cfg)
	var mtime time.Time
	if info, statErr := os.Stat(path); statErr == nil {
		mtime = info.ModTime()
	}
	auditPath, err := writeAudit(cfg, preview, opts, true, "")
	if err != nil {
		return nil, err
	}
	result := &ApplyResult{
		Applied:         true,
		PreviewID:       previewID,
		ConfigPath:      path,
		BaseHash:        preview.BaseHash,
		NewHash:         preview.NewHash,
		BackupPath:      backupPath,
		AuditPath:       auditPath,
		RestartRequired: restartRequired(daemonState, preview.NewHash, preview.BaseHash, mtime, false),
		ActiveRuns:      preview.ActiveRuns,
		Message:         "config aplicado; reinicie o daemon separadamente com aiw daemon restart ou aiw_daemon_restart",
	}
	if err := os.Remove(previewPath(cfg, previewID)); err != nil && !os.IsNotExist(err) {
		return result, err
	}
	return result, nil
}

func acquireApplyLock(cfg *config.Config) (*os.File, error) {
	path := applyLockPath(cfg)
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("já existe um apply em andamento")
		}
		return nil, err
	}
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	return file, nil
}

func releaseApplyLock(file *os.File) {
	if file == nil {
		return
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
}

func writeBackup(cfg *config.Config, previewID string, data []byte) (string, error) {
	if err := ensureDir(backupsDir(cfg)); err != nil {
		return "", err
	}
	path := filepath.Join(backupsDir(cfg), time.Now().UTC().Format("20060102T150405Z")+"-"+previewID+".yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func writeAudit(cfg *config.Config, preview *Preview, opts ApplyOptions, applied bool, errorMessage string) (string, error) {
	if err := ensureDir(changesDir(cfg)); err != nil {
		return "", err
	}
	record := auditRecord{
		Origin:     opts.Origin,
		Reason:     strings.TrimSpace(opts.Reason),
		Patch:      preview.Patch,
		BaseHash:   preview.BaseHash,
		NewHash:    preview.NewHash,
		ConfigPath: preview.ConfigPath,
		ActiveRuns: preview.ActiveRuns,
		Applied:    applied,
		Error:      errorMessage,
		CreatedAt:  preview.CreatedAt,
		FinishedAt: time.Now().UTC(),
	}
	path := filepath.Join(changesDir(cfg), time.Now().UTC().Format("20060102T150405Z")+"-"+preview.PreviewID+".json")
	data, err := jsonfile.MarshalIndent(record, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func recordAudit(cfg *config.Config, preview *Preview, opts ApplyOptions, applied bool, errorMessage string) {
	_, _ = writeAudit(cfg, preview, opts, applied, errorMessage)
}

func atomicWriteConfig(root, path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*")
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
	written, err := os.ReadFile(tmpName)
	if err != nil {
		return err
	}
	if _, err := config.ParseBytes(root, written); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
