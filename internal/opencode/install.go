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

const CoordinatorVersion = "19"

// ResearchVersion é a versão do agente de pesquisa read-only aiw-research.
const ResearchVersion = "1"

//go:embed templates/agents/aiw-coordinator.md
var coordinatorTemplate []byte

//go:embed templates/agents/aiw-research.md
var researchAgentTemplate []byte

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
	if err := installManagedFile(
		&result,
		install.FileAgent,
		"agente",
		filepath.Join(baseDir, "agents", "aiw-coordinator.md"),
		coordinatorTemplate,
		"coordinator",
		opts.Force,
	); err != nil {
		return result, err
	}
	if err := installManagedFile(
		&result,
		install.FileResearchAgent,
		"agente de pesquisa",
		filepath.Join(baseDir, "agents", "aiw-research.md"),
		researchAgentTemplate,
		"agente de pesquisa",
		opts.Force,
	); err != nil {
		return result, err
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
		result.Files[len(result.Files)-1].Changed = true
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
		result.Files[len(result.Files)-1].Changed = true
	case bytes.Equal(existingConfig, []byte(config)):
		result.AlreadyCurrent = true
	default:
		result.Files[len(result.Files)-1].Preserved = true
		result.Message = "opencode.jsonc existente preservado; use --force para substituir"
	}
	if result.Message == "" {
		result.Message = "coordinator instalado"
	}
	if !opts.Global {
		result.Hint = "commite .opencode/agents/aiw-coordinator.md, .opencode/agents/aiw-research.md, .opencode/aiw-agents.md e opencode.jsonc no repositório"
	}
	return result, nil
}

func installManagedFile(result *install.Result, kind install.FileKind, label, path string, content []byte, name string, force bool) error {
	file := install.FileResult{Kind: kind, Label: label, Path: path}
	result.Files = append(result.Files, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	existing, readErr := os.ReadFile(path)
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	if readErr == nil && !bytes.Equal(existing, content) {
		if !force {
			return fmt.Errorf("%s já existe em %s com conteúdo diferente; use --force para substituir", name, path)
		}
	}
	if readErr != nil || !bytes.Equal(existing, content) {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return err
		}
		result.Files[len(result.Files)-1].Changed = true
	}
	return nil
}

// Inspect inspeciona o coordinator e o agente de pesquisa instalados.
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
	researchPath := filepath.Join(baseDir, "agents", "aiw-research.md")
	research := inspectManagedFile(researchPath, researchAgentTemplate, ResearchVersion, "<!-- aiw-research: v")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return install.Status{
			Path:            path,
			ExpectedVersion: CoordinatorVersion,
			Research:        research,
		}, nil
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
		Research:        research,
	}, nil
}

func inspectManagedFile(path string, template []byte, expectedVersion, marker string) install.FileStatus {
	status := install.FileStatus{Path: path, ExpectedVersion: expectedVersion}
	data, err := os.ReadFile(path)
	if err != nil {
		return status
	}
	version := markerVersion(string(data), marker)
	status.Installed = true
	status.Version = version
	status.Current = bytes.Equal(data, template) && version == expectedVersion
	return status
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
	return markerVersion(content, "<!-- aiw-coordinator: v")
}

func markerVersion(content, marker string) string {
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
