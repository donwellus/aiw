package opencode

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/install"
)

const CoordinatorVersion = "15"

//go:embed templates/agents/aiw-coordinator.md
var coordinatorTemplate []byte

//go:embed templates/aiw-agents.md
var agentsInstructionsTemplate []byte

//go:embed templates/opencode.jsonc
var configTemplate string

// Target implementa install.Target para o OpenCode.
type Target struct{}

// NewTarget devolve o target OpenCode.
func NewTarget() Target { return Target{} }

// Name devolve o identificador do target.
func (Target) Name() string { return "opencode" }

// Install grava o coordinator, as instruções compartilhadas e o
// opencode.jsonc.
func (Target) Install(ctx context.Context, root string, opts install.Options) (install.Result, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return install.Result{}, err
		}
	}
	baseDir, configPath, err := paths(root, opts.Global)
	if err != nil {
		return install.Result{}, err
	}
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary, err = os.Executable()
		if err != nil || strings.TrimSpace(binary) == "" {
			binary = "aiw"
		}
	}
	result := install.Result{}
	agentPath := filepath.Join(baseDir, "agents", "aiw-coordinator.md")
	agent := install.FileResult{Kind: install.FileAgent, Label: "agente", Path: agentPath}
	result.Files = append(result.Files, agent)
	if err := os.MkdirAll(filepath.Dir(agentPath), 0o755); err != nil {
		return result, err
	}
	existing, readErr := os.ReadFile(agentPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		return result, readErr
	}
	if readErr == nil && !bytes.Equal(existing, coordinatorTemplate) {
		if !opts.Force {
			return result, fmt.Errorf("coordinator já existe em %s com conteúdo diferente; use --force para substituir", agentPath)
		}
	}
	if readErr != nil || !bytes.Equal(existing, coordinatorTemplate) {
		if err := os.WriteFile(agentPath, coordinatorTemplate, 0o644); err != nil {
			return result, err
		}
		result.Files[0].Changed = true
	}

	instructionsPath := filepath.Join(baseDir, "aiw-agents.md")
	instructions := install.FileResult{Kind: install.FileInstructions, Label: "instruções", Path: instructionsPath}
	result.Files = append(result.Files, instructions)
	existingInstructions, instructionsErr := os.ReadFile(instructionsPath)
	if instructionsErr != nil && !os.IsNotExist(instructionsErr) {
		return result, instructionsErr
	}
	if instructionsErr == nil && !bytes.Equal(existingInstructions, agentsInstructionsTemplate) {
		if !opts.Force {
			return result, fmt.Errorf("instruções já existem em %s com conteúdo diferente; use --force para substituir", instructionsPath)
		}
	}
	if instructionsErr != nil || !bytes.Equal(existingInstructions, agentsInstructionsTemplate) {
		if err := os.WriteFile(instructionsPath, agentsInstructionsTemplate, 0o644); err != nil {
			return result, err
		}
		result.Files[1].Changed = true
	}

	config, err := renderConfig(binary, instructionsRef(configPath, instructionsPath))
	if err != nil {
		return result, err
	}
	configFile := install.FileResult{Kind: install.FileConfig, Label: "config", Path: configPath}
	result.Files = append(result.Files, configFile)
	existingConfig, configErr := os.ReadFile(configPath)
	if configErr != nil && !os.IsNotExist(configErr) {
		return result, configErr
	}
	switch {
	case configErr != nil || opts.Force:
		if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
			return result, err
		}
		if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
			return result, err
		}
		result.Files[2].Changed = true
	case bytes.Equal(existingConfig, []byte(config)):
		result.AlreadyCurrent = true
	default:
		result.Files[2].Preserved = true
		result.Message = "opencode.jsonc existente preservado; use --force para substituir"
	}
	if result.Message == "" {
		result.Message = "coordinator instalado"
	}
	if !opts.Global {
		result.Hint = "commite .opencode/agents/aiw-coordinator.md, .opencode/aiw-agents.md e opencode.jsonc no repositório"
	}
	return result, nil
}

// Inspect inspeciona o coordinator instalado.
func (Target) Inspect(ctx context.Context, root string, opts install.Options) (install.Status, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return install.Status{}, err
		}
	}
	baseDir, _, err := paths(root, opts.Global)
	if err != nil {
		return install.Status{}, err
	}
	path := filepath.Join(baseDir, "agents", "aiw-coordinator.md")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return install.Status{Path: path, ExpectedVersion: CoordinatorVersion}, nil
	}
	if err != nil {
		return install.Status{}, err
	}
	version := commentVersion(string(data))
	return install.Status{
		Path:            path,
		Installed:       true,
		Version:         version,
		ExpectedVersion: CoordinatorVersion,
		Current:         bytes.Equal(data, coordinatorTemplate) && version == CoordinatorVersion,
	}, nil
}

func renderConfig(binary, instructionsRef string) (string, error) {
	encodedBinary, err := json.Marshal(binary)
	if err != nil {
		return "", err
	}
	encodedInstructions, err := json.Marshal(instructionsRef)
	if err != nil {
		return "", err
	}
	rendered := strings.ReplaceAll(configTemplate, "{{AIW_BIN_JSON}}", string(encodedBinary))
	rendered = strings.ReplaceAll(rendered, "{{AIW_INSTRUCTIONS_JSON}}", string(encodedInstructions))
	return rendered, nil
}

func instructionsRef(configPath, instructionsPath string) string {
	rel, err := filepath.Rel(filepath.Dir(configPath), instructionsPath)
	if err != nil {
		return filepath.ToSlash(instructionsPath)
	}
	return filepath.ToSlash(rel)
}

func paths(root string, global bool) (string, string, error) {
	if global {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		base := filepath.Join(home, ".config", "opencode")
		return base, filepath.Join(base, "opencode.jsonc"), nil
	}
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(abs, ".opencode"), filepath.Join(abs, "opencode.jsonc"), nil
}

func commentVersion(content string) string {
	marker := "<!-- aiw-coordinator: v"
	index := strings.Index(content, marker)
	if index < 0 {
		return ""
	}
	rest := content[index+len(marker):]
	end := strings.Index(rest, " -->")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}
