package configedit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
)

func resolveConfigPath(cfg *config.Config) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("config ausente")
	}
	if strings.TrimSpace(cfg.Path) == "" {
		return "", fmt.Errorf("caminho do config vazio")
	}
	if hasDotDot(cfg.Path) {
		return "", fmt.Errorf("caminho do config inválido: %s", cfg.Path)
	}
	absPath, err := filepath.Abs(cfg.Path)
	if err != nil {
		return "", err
	}
	absPath = filepath.Clean(absPath)
	absRoot, err := filepath.Abs(cfg.Root)
	if err != nil {
		return "", err
	}
	absRoot = filepath.Clean(absRoot)
	if err := ensureWithin(absRoot, absPath); err != nil {
		return "", err
	}
	worktrees := filepath.Join(absRoot, ".aiw", "worktrees")
	if within(worktrees, absPath) {
		return "", fmt.Errorf("config em worktree AIW não é editável: %s", absPath)
	}
	if realRoot, rootErr := filepath.EvalSymlinks(absRoot); rootErr == nil {
		if realPath, pathErr := filepath.EvalSymlinks(absPath); pathErr == nil {
			realPath = filepath.Clean(realPath)
			realRoot = filepath.Clean(realRoot)
			if err := ensureWithin(realRoot, realPath); err != nil {
				return "", err
			}
			if within(filepath.Join(realRoot, ".aiw", "worktrees"), realPath) {
				return "", fmt.Errorf("config em worktree AIW não é editável: %s", realPath)
			}
		}
	}
	return absPath, nil
}

func hasDotDot(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if part == ".." {
			return true
		}
	}
	return false
}

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func ensureWithin(parent, child string) error {
	if !within(parent, child) {
		return fmt.Errorf("config fora da raiz do projeto: %s", child)
	}
	return nil
}

func configControlDir(cfg *config.Config) string {
	return filepath.Join(cfg.DataDir(), "control", "config")
}

func previewsDir(cfg *config.Config) string {
	return filepath.Join(configControlDir(cfg), "previews")
}

func backupsDir(cfg *config.Config) string {
	return filepath.Join(configControlDir(cfg), "backups")
}

func changesDir(cfg *config.Config) string {
	return filepath.Join(configControlDir(cfg), "changes")
}

func applyLockPath(cfg *config.Config) string {
	return filepath.Join(configControlDir(cfg), "apply.lock")
}

func ensureDir(path string) error {
	return os.MkdirAll(path, 0o755)
}

func ensureConfigControlDirs(cfg *config.Config) error {
	for _, dir := range []string{configControlDir(cfg), previewsDir(cfg), backupsDir(cfg), changesDir(cfg)} {
		if err := ensureDir(dir); err != nil {
			return err
		}
	}
	return nil
}
