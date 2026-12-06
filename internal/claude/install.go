package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/donwellus/aiw/internal/install"
)

// Target implementa install.Target para o Claude Code.
type Target struct{}

// NewTarget devolve o target Claude Code.
func NewTarget() Target { return Target{} }

// Name devolve o identificador do target.
func (Target) Name() string { return "claude" }

// layout descreve os caminhos gerenciados pelo target.
type layout struct {
	root         string
	skillPath    string
	settingsPath string
	mcpPath      string
	project      bool
}

func resolvePaths(root string, global bool) (layout, error) {
	if global {
		home, err := os.UserHomeDir()
		if err != nil {
			return layout{}, err
		}
		base := filepath.Join(home, ".claude")
		return layout{
			skillPath:    filepath.Join(base, "skills", "aiw-coordinator", "SKILL.md"),
			settingsPath: filepath.Join(base, "settings.json"),
		}, nil
	}
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return layout{}, err
	}
	base := filepath.Join(abs, ".claude")
	return layout{
		root:         abs,
		skillPath:    filepath.Join(base, "skills", "aiw-coordinator", "SKILL.md"),
		settingsPath: filepath.Join(base, "settings.json"),
		mcpPath:      filepath.Join(abs, ".mcp.json"),
		project:      true,
	}, nil
}

// Install grava a skill, faz o merge do settings.json e, no modo projeto, do
// .mcp.json. Toda validação que pode falhar ocorre antes da primeira escrita.
func (Target) Install(ctx context.Context, root string, opts install.Options) (install.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return install.Result{}, err
	}
	lay, err := resolvePaths(root, opts.Global)
	if err != nil {
		return install.Result{}, err
	}

	skillData, skillExists, err := readOptional(lay.skillPath)
	if err != nil {
		return install.Result{}, err
	}
	rendered := []byte(renderSkill())
	skillDiverged := skillExists && !bytes.Equal(skillData, rendered)

	settingsFile, err := readJSONObject(lay.settingsPath)
	if err != nil {
		return install.Result{}, err
	}
	mergedSettings, err := mergeSettings(settingsFile.value)
	if err != nil {
		return install.Result{}, fmt.Errorf("%s: %w; conteúdo não foi alterado", lay.settingsPath, err)
	}

	var mcpFile jsonFile
	var mergedMCP map[string]any
	if lay.project {
		mcpFile, err = readJSONObject(lay.mcpPath)
		if err != nil {
			return install.Result{}, err
		}
		mergedMCP, err = mergeMCP(mcpFile.value)
		if err != nil {
			return install.Result{}, fmt.Errorf("%s: %w; conteúdo não foi alterado", lay.mcpPath, err)
		}
	}

	if skillDiverged && !opts.Force {
		return install.Result{}, fmt.Errorf("skill já existe em %s com conteúdo diferente; use --force para substituir", lay.skillPath)
	}

	skillChanged := !skillExists || skillDiverged
	settingsChanged := !settingsFile.exists || !reflect.DeepEqual(settingsFile.value, mergedSettings)
	mcpChanged := lay.project && (!mcpFile.exists || !reflect.DeepEqual(mcpFile.value, mergedMCP))

	result := install.Result{}
	result.Files = append(result.Files, install.FileResult{
		Kind:  install.FileInstructions,
		Label: "skill",
		Path:  lay.skillPath,
	})
	result.Files = append(result.Files, install.FileResult{
		Kind:  install.FileConfig,
		Label: "config",
		Path:  lay.settingsPath,
	})
	if lay.project {
		result.Files = append(result.Files, install.FileResult{
			Kind:  install.FileConfig,
			Label: "mcp",
			Path:  lay.mcpPath,
		})
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}
	if settingsFile.exists && settingsChanged {
		if err := backupFile(lay.settingsPath, settingsFile.raw, settingsFile.mode); err != nil {
			return result, err
		}
	}
	if skillChanged {
		if err := os.MkdirAll(filepath.Dir(lay.skillPath), 0o755); err != nil {
			return result, err
		}
		if err := os.WriteFile(lay.skillPath, rendered, 0o644); err != nil {
			return result, err
		}
	}
	if settingsChanged {
		if err := writeJSONObject(lay.settingsPath, mergedSettings, settingsFile.mode); err != nil {
			return result, err
		}
	}
	if mcpChanged {
		if err := writeJSONObject(lay.mcpPath, mergedMCP, mcpFile.mode); err != nil {
			return result, err
		}
	}

	result.Files[0].Changed = skillChanged
	result.Files[1].Changed = settingsChanged
	if lay.project {
		result.Files[2].Changed = mcpChanged
		if !mcpChanged {
			result.Files[2].Preserved = true
		}
	}
	if !settingsChanged && settingsFile.exists {
		result.Files[1].Preserved = true
	}
	result.AlreadyCurrent = !skillChanged && !settingsChanged && !mcpChanged

	lines := []string{"coordinator instalado"}
	lines = append(lines, versionWarnings(versionCommand(ctx))...)
	if lay.project {
		lines = append(lines, detectInstructions(lay.root)...)
		result.Hint = "commite .mcp.json, .claude/settings.json e .claude/skills/aiw-coordinator/SKILL.md no repositório"
	}
	result.Message = strings.Join(lines, "\n")
	return result, nil
}

// Inspect inspeciona somente a skill instalada.
func (Target) Inspect(ctx context.Context, root string, opts install.Options) (install.Status, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return install.Status{}, err
	}
	lay, err := resolvePaths(root, opts.Global)
	if err != nil {
		return install.Status{}, err
	}
	data, err := os.ReadFile(lay.skillPath)
	if errors.Is(err, fs.ErrNotExist) {
		return install.Status{Path: lay.skillPath, ExpectedVersion: CoordinatorVersion}, nil
	}
	if err != nil {
		return install.Status{}, err
	}
	version := commentVersion(string(data))
	return install.Status{
		Path:            lay.skillPath,
		Installed:       true,
		Version:         version,
		ExpectedVersion: CoordinatorVersion,
		Current:         bytes.Equal(data, []byte(renderSkill())) && version == CoordinatorVersion,
	}, nil
}

func readOptional(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}
