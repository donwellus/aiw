package prompts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
)

// Source identifica a origem de um prompt selecionado.
type Source string

const (
	SourceEmbedded Source = "embedded"
	SourceCustom   Source = "custom"
)

// allowlist é a lista fixa e ordenada dos prompts conhecidos pelo AIW.
var allowlist = []string{
	"intake",
	"requirements",
	"spec-validator",
	"architect",
	"plan-validator",
	"implement",
	"review",
	"correct",
	"ci-correct",
	"conflict-correct",
	"external-correct",
	"review-decision-preview",
	"proportional-review",
	"external-sync",
	"pr",
	"eval-judge",
}

// Selection é um prompt resolvido no início do processo. Body é imutável
// durante toda a vida do processo.
type Selection struct {
	Name   string
	Source Source
	Path   string // absoluto para custom; "embedded:<name>.md" para embedded
	SHA256 string // hex minúsculo dos bytes crus do template
	Body   string // bytes crus; imutável durante a vida do processo
}

// Warning descreve um arquivo .md fora da allowlist que foi ignorado.
type Warning struct {
	Name    string // nome sem ".md"
	Path    string // caminho absoluto do arquivo
	Message string // motivo legível
}

// Set é o conjunto imutável de prompts selecionados.
type Set struct {
	selections map[string]Selection
}

var (
	embeddedOnce sync.Once
	embeddedSet  *Set
)

// Embedded retorna o conjunto somente com os templates embutidos. É construído
// uma única vez; qualquer falha de leitura/validação é defeito de build e causa
// panic na inicialização.
func Embedded() *Set {
	embeddedOnce.Do(func() {
		selections := make(map[string]Selection, len(allowlist))
		for _, name := range allowlist {
			raw, err := FS.ReadFile(name + ".md")
			if err != nil {
				panic(fmt.Sprintf("prompt embedded %q ausente: %v", name, err))
			}
			sel := Selection{
				Name:   name,
				Source: SourceEmbedded,
				Path:   "embedded:" + name + ".md",
				SHA256: hashBody(raw),
				Body:   string(raw),
			}
			if err := validateSelection(sel); err != nil {
				panic(err.Error())
			}
			selections[name] = sel
		}
		embeddedSet = &Set{selections: selections}
	})
	return embeddedSet
}

// Selected retorna a seleção de um prompt pelo nome.
func (s *Set) Selected(name string) (Selection, bool) {
	if s == nil {
		return Selection{}, false
	}
	sel, ok := s.selections[name]
	return sel, ok
}

// Names retorna uma cópia da allowlist na ordem canônica.
func (s *Set) Names() []string {
	return append([]string(nil), allowlist...)
}

// Load carrega e valida o conjunto de prompts. dir é o diretório de prompts
// (ex.: <repo>/.aiw/prompts), não o repositório. Um diretório ausente ou vazio
// cai no conjunto embedded.
func Load(dir string) (*Set, []Warning, error) {
	if strings.TrimSpace(dir) == "" {
		return Embedded(), nil, nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolvendo diretório de prompts %s: %w", dir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Embedded(), nil, nil
		}
		return nil, nil, fmt.Errorf("acessando diretório de prompts %s: %w", absDir, err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("diretório de prompts %s não é um diretório", absDir)
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, nil, fmt.Errorf("lendo diretório de prompts %s: %w", absDir, err)
	}

	var warnings []Warning
	known := make(map[string]bool, len(allowlist))
	for _, name := range allowlist {
		known[name] = true
	}
	custom := make(map[string]string, len(allowlist))

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		base := strings.TrimSuffix(name, ".md")
		path := filepath.Join(absDir, name)
		if !known[base] {
			// Subdiretórios com .md no nível superior não são varridos
			// recursivamente e não geram warning.
			if entry.Type().IsRegular() {
				warnings = append(warnings, Warning{
					Name:    base,
					Path:    path,
					Message: fmt.Sprintf("%s não é um prompt conhecido; ignorado", name),
				})
			}
			continue
		}
		if !entry.Type().IsRegular() {
			return nil, warnings, fmt.Errorf("prompt custom %q em %s não é arquivo regular", base, path)
		}
		custom[base] = path
	}

	embedded := Embedded()
	selections := make(map[string]Selection, len(allowlist))
	for _, name := range allowlist {
		if path, ok := custom[name]; ok {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil, warnings, fmt.Errorf("lendo prompt custom %s: %w", path, readErr)
			}
			if len(bytes.TrimSpace(raw)) == 0 {
				return nil, warnings, fmt.Errorf("prompt custom %q vazio em %s", name, path)
			}
			selections[name] = Selection{
				Name:   name,
				Source: SourceCustom,
				Path:   path,
				SHA256: hashBody(raw),
				Body:   string(raw),
			}
			continue
		}
		sel, ok := embedded.Selected(name)
		if !ok {
			return nil, warnings, fmt.Errorf("prompt embedded %q ausente", name)
		}
		selections[name] = sel
	}

	set := &Set{selections: selections}
	for _, name := range allowlist {
		sel := selections[name]
		if err := validateSelection(sel); err != nil {
			return nil, warnings, err
		}
	}
	return set, warnings, nil
}

// LogWarnings emite cada warning em nível Warn. nil usa slog.Default().
func LogWarnings(logger *slog.Logger, warnings []Warning) {
	if logger == nil {
		logger = slog.Default()
	}
	for _, warning := range warnings {
		logger.Warn(warning.Message, "prompt", warning.Name, "path", warning.Path)
	}
}

func hashBody(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validateSelection(sel Selection) error {
	tmpl, err := template.New(sel.Name).Option("missingkey=error").Parse(sel.Body)
	if err != nil {
		return promptError(sel, err)
	}
	var data any = Data{}
	if sel.Name == "eval-judge" {
		data = JudgeData{}
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return promptError(sel, err)
	}
	return nil
}

func promptError(sel Selection, cause error) error {
	if sel.Source == SourceEmbedded {
		return fmt.Errorf("prompt embedded %q inválido (%s): %w", sel.Name, sel.Path, cause)
	}
	return fmt.Errorf("prompt custom %q inválido em %s: %w", sel.Name, sel.Path, cause)
}
