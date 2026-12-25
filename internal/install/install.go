// Package install define o contrato comum e o registro de targets de
// instalação dos clients do coordinator. O pacote é intencionalmente
// independente das implementações de client: ele não importa
// internal/opencode nem os assets de cada target.
package install

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Options são as opções comuns repassadas ao target.
type Options struct {
	Global bool
	Force  bool
	Binary string
}

// FileKind identifica um arquivo gerenciado por um target.
type FileKind string

const (
	FileAgent         FileKind = "agent"
	FileResearchAgent FileKind = "research-agent"
	FileInstructions  FileKind = "instructions"
	FileConfig        FileKind = "config"
)

// FileResult descreve o resultado de um arquivo gerenciado.
type FileResult struct {
	Kind      FileKind
	Label     string // rótulo humano: "agente", "instruções", "config"
	Path      string
	Changed   bool
	Preserved bool
}

// Result é o resultado genérico de uma instalação.
type Result struct {
	Files   []FileResult
	Message string
	Hint    string // linha extra opcional, ex.: "commite ..."
	// AlreadyCurrent é true quando o config existente já é byte a byte
	// idêntico ao conteúdo gerado.
	AlreadyCurrent bool
}

// File devolve o resultado do arquivo do tipo informado.
func (r Result) File(kind FileKind) (FileResult, bool) {
	for _, file := range r.Files {
		if file.Kind == kind {
			return file, true
		}
	}
	return FileResult{}, false
}

// FileStatus descreve a inspeção de um arquivo gerenciado adicional.
type FileStatus struct {
	Path            string
	Installed       bool
	Version         string
	ExpectedVersion string
	Current         bool
}

// Status descreve a inspeção de um target, usada pelo doctor.
type Status struct {
	Path            string
	Installed       bool
	Version         string
	ExpectedVersion string
	Current         bool
	Research        FileStatus
}

// Target é um client instalável do coordinator.
type Target interface {
	Name() string
	Install(ctx context.Context, root string, opts Options) (Result, error)
	Inspect(ctx context.Context, root string, opts Options) (Status, error)
}

// Registry indexa targets por nome e centraliza o dispatch.
type Registry struct {
	targets map[string]Target
}

// NewRegistry indexa os targets pelo Name(). Nome vazio ou duplicado é erro de
// programação e provoca panic para falhar cedo em testes.
func NewRegistry(targets ...Target) *Registry {
	registry := &Registry{targets: make(map[string]Target, len(targets))}
	for _, target := range targets {
		if target == nil {
			panic("install: target nil")
		}
		name := strings.TrimSpace(target.Name())
		if name == "" {
			panic("install: target com nome vazio")
		}
		if _, ok := registry.targets[name]; ok {
			panic("install: target duplicado: " + name)
		}
		registry.targets[name] = target
	}
	return registry
}

// Names devolve os nomes dos targets em ordem alfabética.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.targets))
	for name := range r.targets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *Registry) available() string {
	names := r.Names()
	if len(names) == 0 {
		return "nenhum target disponível"
	}
	return "disponíveis: " + strings.Join(names, ", ")
}

// Get resolve um target por nome.
func (r *Registry) Get(name string) (Target, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("informe um client; %s", r.available())
	}
	target, ok := r.targets[name]
	if !ok {
		return nil, fmt.Errorf("client %q desconhecido; %s", name, r.available())
	}
	return target, nil
}

// ClientError valida os argumentos posicionais do comando install: exatamente
// um client conhecido.
func (r *Registry) ClientError(args []string) error {
	switch len(args) {
	case 0:
		return fmt.Errorf("informe um client; %s", r.available())
	case 1:
		_, err := r.Get(args[0])
		return err
	default:
		return fmt.Errorf("informe apenas um client; %s", r.available())
	}
}

// Install resolve o target pelo nome e delega a instalação.
func (r *Registry) Install(ctx context.Context, name, root string, opts Options) (Result, error) {
	target, err := r.Get(name)
	if err != nil {
		return Result{}, err
	}
	return target.Install(ctx, root, opts)
}

// Inspect resolve o target pelo nome e delega a inspeção.
func (r *Registry) Inspect(ctx context.Context, name, root string, opts Options) (Status, error) {
	target, err := r.Get(name)
	if err != nil {
		return Status{}, err
	}
	return target.Inspect(ctx, root, opts)
}
