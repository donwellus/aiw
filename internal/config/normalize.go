package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/donwellus/aiw/internal/envfile"
)

// Normalize migra campos legados, aplica defaults e materializa a projeção
// interna Sources/DefaultSource de exatamente um tasks. É reutilizável fora do
// loader (builders de teste, eval) e idempotente: projeção estrutural +
// espelhamento de Tasks + dedupe de warnings por texto.
func (c *Config) Normalize() error {
	normalized, err := envfile.NormalizePath(c.EnvFile)
	if err != nil {
		return fmt.Errorf("env_file inválido: %w", err)
	}
	c.EnvFile = normalized
	if err := c.normalizeTasks(); err != nil {
		return err
	}
	c.normalizeCodebase()
	c.normalizeTestCommands()
	c.normalizeDelivery()
	c.applyDefaults()
	c.normalizeStages()
	c.mirrorTasks()
	return nil
}

// normalizeStages aplica trim em agent e nos itens de mcp sem colapsar nil em
// slice vazio, preservando a semântica ausente vs mcp: [].
func (c *Config) normalizeStages() {
	for stage, sc := range c.Stages {
		sc.Agent = strings.TrimSpace(sc.Agent)
		if sc.MCP != nil {
			normalized := make([]string, len(sc.MCP))
			for i, item := range sc.MCP {
				normalized[i] = strings.TrimSpace(item)
			}
			sc.MCP = normalized
		}
		for name, sub := range sc.Substeps {
			sub.Agent = strings.TrimSpace(sub.Agent)
			if sub.MCP != nil {
				normalized := make([]string, len(sub.MCP))
				for i, item := range sub.MCP {
					normalized[i] = strings.TrimSpace(item)
				}
				sub.MCP = normalized
			}
			sc.Substeps[name] = sub
		}
		c.Stages[stage] = sc
	}
}

func (c *Config) addWarning(message string) {
	if message == "" {
		return
	}
	for _, existing := range c.Warnings {
		if existing == message {
			return
		}
	}
	c.Warnings = append(c.Warnings, message)
}

func singleSource(sources map[string]SourceConfig) (string, SourceConfig, bool) {
	if len(sources) != 1 {
		return "", SourceConfig{}, false
	}
	for key, value := range sources {
		return key, value, true
	}
	return "", SourceConfig{}, false
}

// checkDefaultSource valida o default_source legado contra o nome normalizado
// do tasks. original precisa ser o valor capturado ANTES de qualquer
// materialização em normalizeTasks; nunca consultar c.DefaultSource aqui.
func (c *Config) checkDefaultSource(original, name string) error {
	if original == "" {
		return nil
	}
	if original != name {
		return fmt.Errorf(
			"default_source %q não corresponde ao tasks %q; remova default_source",
			original, name,
		)
	}
	c.addWarning(fmt.Sprintf("default_source é legado; o tasks deste root é %q", name))
	return nil
}

func (c *Config) normalizeTasks() error {
	originalDefault := c.DefaultSource // capturar ANTES de sobrescrever

	if c.Tasks != nil {
		switch len(c.Sources) {
		case 0:
			t := *c.Tasks
			t.Driver = strings.TrimSpace(t.Driver)
			if t.Driver == "" {
				t.Driver = "folder"
			}
			if err := c.checkDefaultSource(originalDefault, t.Driver); err != nil {
				return err
			}
			c.Tasks = &t
			c.Sources = map[string]SourceConfig{t.Driver: t}
			c.DefaultSource = t.Driver
			return nil
		case 1:
			key, val, _ := singleSource(c.Sources)
			projection := reflect.DeepEqual(val, *c.Tasks) &&
				(originalDefault == "" || originalDefault == key)
			if !projection {
				return fmt.Errorf("config ambíguo: tasks e sources definidos; use apenas tasks (um root = um tasks)")
			}
			if c.DefaultSource == "" {
				c.DefaultSource = key
			}
			// Retorna apenas de normalizeTasks: Normalize continua com
			// codebase, test_commands, delivery, defaults e espelhamento.
			return nil
		default:
			return fmt.Errorf("config ambíguo: tasks e sources definidos; use apenas tasks (um root = um tasks)")
		}
	}

	switch len(c.Sources) {
	case 0:
		t := SourceConfig{
			Driver:    "folder",
			Path:      "./tasks",
			DoneDir:   "./tasks/done",
			FailedDir: "./tasks/failed",
		}
		c.Tasks = &t
		// Materialização explícita ANTES de applyDefaults: applyDefaults não
		// injeta folder quando Tasks != nil.
		c.Sources = map[string]SourceConfig{"folder": t}
		c.DefaultSource = "folder"
		c.addWarning("tasks ausente; usando driver folder")
		return c.checkDefaultSource(originalDefault, "folder")
	case 1:
		key, val, _ := singleSource(c.Sources)
		if strings.TrimSpace(val.Driver) == "" {
			val.Driver = key
		}
		c.Tasks = &val
		c.DefaultSource = key
		c.addWarning(fmt.Sprintf("sources é legado; migrado para tasks (source %q)", key))
		return c.checkDefaultSource(originalDefault, key)
	default:
		return fmt.Errorf("sources com %d itens; um root = um tasks (use um config por projeto)", len(c.Sources))
	}
}

func (c *Config) normalizeCodebase() {
	canonical := c.Sources[c.DefaultSource]

	hint := "."
	origin := "default"
	switch {
	case strings.TrimSpace(canonical.RepoPath) != "":
		hint = strings.TrimSpace(canonical.RepoPath)
		origin = "tasks.repo_path"
	case strings.TrimSpace(c.Workspace.DefaultRepo) != "":
		hint = strings.TrimSpace(c.Workspace.DefaultRepo)
		origin = "workspace.default_repo"
	}

	path := strings.TrimSpace(c.Codebase.Path)
	remote := strings.TrimSpace(c.Codebase.Remote)
	branch := strings.TrimSpace(c.Codebase.Branch)
	if path == "" && remote == "" && branch == "" && len(c.Codebase.TestCommands) == 0 && len(c.Codebase.LintCommands) == 0 {
		c.Codebase.Path = hint
		c.addWarning(fmt.Sprintf("codebase ausente; usando path %q (origem %s)", hint, origin))
		return
	}
	if path == "" {
		c.Codebase.Path = hint
		c.addWarning(fmt.Sprintf("codebase.path ausente; usando %q (origem %s)", hint, origin))
		return
	}
	c.Codebase.Path = path
	if filepath.Clean(hint) != filepath.Clean(path) {
		c.addWarning(fmt.Sprintf(
			"codebase.path %q diverge de %q (origem %s); usando codebase.path",
			path, hint, origin,
		))
	}
}

func (c *Config) normalizeTestCommands() {
	legacy := c.Workspace.TestCommands
	if len(legacy) == 0 {
		return
	}
	switch {
	case len(c.Codebase.TestCommands) == 0:
		c.Codebase.TestCommands = append([]string(nil), legacy...)
		c.addWarning("workspace.test_commands é legado; use codebase.test_commands")
	case !slices.Equal(legacy, c.Codebase.TestCommands):
		c.addWarning("workspace.test_commands difere de codebase.test_commands; codebase.test_commands vence")
	}
	c.Workspace.TestCommands = nil
}

func (c *Config) normalizeDelivery() {
	c.Dependencies.StartAfter = strings.ToLower(strings.TrimSpace(c.Dependencies.StartAfter))
	if c.Dependencies.StartAfter == "" {
		c.Dependencies.StartAfter = "done"
	}
	mode := strings.ToLower(strings.TrimSpace(c.Delivery.Mode))
	derived := ""
	if c.Delivery.PR != nil {
		if *c.Delivery.PR {
			derived = "pr"
		} else {
			derived = "local"
		}
	}
	switch {
	case mode == "" && derived == "":
		c.Delivery.Mode = "auto"
	case mode == "":
		c.Delivery.Mode = derived
		c.addWarning(fmt.Sprintf("delivery.pr é legado; use delivery.mode (derivado %q)", derived))
	default:
		c.Delivery.Mode = mode
		if derived != "" && derived != mode {
			c.addWarning(fmt.Sprintf(
				"delivery.mode %q conflita com delivery.pr; modo explícito vence",
				mode,
			))
		}
	}
	c.Delivery.PRMeta = strings.TrimSpace(c.Delivery.PRMeta)
	c.Delivery.BranchPrefix = strings.TrimSpace(c.Delivery.BranchPrefix)
	if c.Delivery.BaseUpdate.DefaultBranch != nil {
		normalized := strings.ToLower(strings.TrimSpace(*c.Delivery.BaseUpdate.DefaultBranch))
		c.Delivery.BaseUpdate.DefaultBranch = &normalized
	}
	if c.Delivery.BaseUpdate.Stacked != nil {
		normalized := strings.ToLower(strings.TrimSpace(*c.Delivery.BaseUpdate.Stacked))
		c.Delivery.BaseUpdate.Stacked = &normalized
	}
}

func (c *Config) mirrorTasks() {
	if len(c.Sources) != 1 {
		return
	}
	key, _, ok := singleSource(c.Sources)
	if !ok {
		return
	}
	if c.DefaultSource == "" {
		c.DefaultSource = key
	}
	if c.DefaultSource != key {
		return
	}
	val := c.Sources[key] // cópia local: Go não permite &c.Sources[key]
	c.Tasks = &val
}
