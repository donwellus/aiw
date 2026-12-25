// Package envfile lê o arquivo de variáveis de ambiente opcional configurado
// em env_file. O formato é restrito e literal: CHAVE=valor, sem shell,
// export, aspas, escapes, expansão ou multilinha.
package envfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrEnvFile identifica qualquer erro de caminho, leitura ou sintaxe do
// env_file. Use errors.Is(err, envfile.ErrEnvFile) para classificar.
var ErrEnvFile = errors.New("env_file")

// Kind classifica o erro do env_file.
type Kind string

const (
	KindPath     Kind = "path"
	KindNotFound Kind = "not_found"
	KindRead     Kind = "read"
	KindSyntax   Kind = "syntax"
)

// Error carrega apenas metadados seguros do erro (caminho relativo, linha e,
// quando aplicável, nome da chave). Valores, linha crua e conteúdo do arquivo
// nunca são incluídos.
type Error struct {
	Path    string // caminho relativo normalizado
	Line    int    // 1-based; 0 quando não aplicável
	Key     string // opcional; apenas a chave, nunca o valor
	Kind    Kind
	Message string // mensagem pública, sem valor/linha crua
	Cause   error  // causa de leitura, se houver
}

func (e *Error) Error() string {
	if e == nil {
		return "env_file"
	}
	if e.Kind == KindPath || (e.Path == "" && e.Line == 0) {
		if e.Message != "" {
			return "env_file: " + e.Message
		}
		return "env_file"
	}
	prefix := "env_file " + e.Path
	if e.Line > 0 {
		prefix = fmt.Sprintf("%s:%d", prefix, e.Line)
	}
	message := e.Message
	if message == "" {
		message = "erro desconhecido"
	}
	if e.Kind == KindRead && e.Cause != nil {
		return prefix + ": " + message + ": " + e.Cause.Error()
	}
	return prefix + ": " + message
}

// Is permite errors.Is(err, ErrEnvFile).
func (e *Error) Is(target error) bool {
	return target == ErrEnvFile
}

// Unwrap expõe a causa de sistema (quando houver) sem afetar Error().
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

const maxKeyDisplayRunes = 64

// Snapshot é o resultado imutável de uma carga do env_file. Os valores ficam
// apenas em memória e nunca são persistidos pelo aiw.
type Snapshot struct {
	RelPath string
	vars    map[string]string
}

// Names devolve uma cópia ordenada dos nomes de variáveis carregadas.
func (s *Snapshot) Names() []string {
	if s == nil {
		return nil
	}
	names := make([]string, 0, len(s.vars))
	for name := range s.vars {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Len devolve a quantidade de variáveis carregadas.
func (s *Snapshot) Len() int {
	if s == nil {
		return 0
	}
	return len(s.vars)
}

// Lookup devolve o valor de uma variável do snapshot.
func (s *Snapshot) Lookup(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	value, ok := s.vars[name]
	return value, ok
}

// Env mescla o snapshot sobre base; conveniência para MergeEnv.
func (s *Snapshot) Env(base []string) []string {
	return MergeEnv(base, s)
}

// NormalizePath aplica trim e filepath.Clean e rejeita caminho absoluto ou que
// escape da raiz do projeto. Vazio desliga o recurso.
func NormalizePath(rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", nil
	}
	if filepath.IsAbs(trimmed) {
		return "", &Error{Kind: KindPath, Message: "caminho absoluto não é permitido"}
	}
	clean := filepath.Clean(trimmed)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", &Error{Kind: KindPath, Message: "caminho escapa da raiz do projeto"}
	}
	if clean == "." {
		return "", &Error{Kind: KindPath, Message: "caminho inválido"}
	}
	return clean, nil
}

// Load normaliza configured, lê o arquivo relativo a root e faz Parse.
func Load(root, configured string) (*Snapshot, error) {
	rel, err := NormalizePath(configured)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, &Error{Kind: KindPath, Message: "caminho vazio"}
	}
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{Path: rel, Kind: KindNotFound, Message: "arquivo não encontrado", Cause: err}
		}
		return nil, &Error{Path: rel, Kind: KindRead, Message: "não foi possível ler", Cause: err}
	}
	return Parse(rel, data)
}

// Parse interpreta o conteúdo do arquivo. rel é usado apenas nas mensagens de
// erro e no Snapshot.
func Parse(rel string, data []byte) (*Snapshot, error) {
	raw := string(data)
	lines := strings.Split(raw, "\n")
	vars := map[string]string{}
	for index, line := range lines {
		lineNumber := index + 1
		// Tolerar CRLF removendo apenas o \r final; o restante da linha
		// (inclusive espaços à direita do valor) é preservado.
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		trimmedLeft := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(trimmedLeft, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			return nil, &Error{
				Path:    rel,
				Line:    lineNumber,
				Kind:    KindSyntax,
				Message: "linha inválida: esperado CHAVE=valor",
			}
		}
		key := strings.TrimSpace(line[:eq])
		if !keyPattern.MatchString(key) {
			safeKey := truncateKey(key)
			return nil, &Error{
				Path:    rel,
				Line:    lineNumber,
				Key:     safeKey,
				Kind:    KindSyntax,
				Message: fmt.Sprintf("chave inválida %q", safeKey),
			}
		}
		// Valor literal: sem trim, sem remoção de aspas, sem escapes/expansão.
		vars[key] = line[eq+1:]
	}
	return &Snapshot{RelPath: rel, vars: vars}, nil
}

func truncateKey(key string) string {
	if utf8.RuneCountInString(key) <= maxKeyDisplayRunes {
		return key
	}
	runes := []rune(key)
	return string(runes[:maxKeyDisplayRunes]) + "...(truncado)"
}

func entryKey(entry string) string {
	if idx := strings.Index(entry, "="); idx >= 0 {
		return entry[:idx]
	}
	return entry
}

// MergeEnv mescla snapshot sobre base. Variáveis do snapshot vencem as
// herdadas; variáveis herdadas não citadas permanecem; não há chaves
// duplicadas no resultado. base não é mutado.
func MergeEnv(base []string, snapshot *Snapshot) []string {
	if snapshot == nil {
		return append([]string(nil), base...)
	}
	positions := make(map[string]int, len(base)+snapshot.Len())
	entries := make([]string, 0, len(base)+snapshot.Len())
	for _, entry := range base {
		key := entryKey(entry)
		if idx, ok := positions[key]; ok {
			entries[idx] = entry
			continue
		}
		positions[key] = len(entries)
		entries = append(entries, entry)
	}
	for _, name := range snapshot.Names() {
		entry := name + "=" + snapshot.vars[name]
		if idx, ok := positions[name]; ok {
			entries[idx] = entry
			continue
		}
		positions[name] = len(entries)
		entries = append(entries, entry)
	}
	return entries
}
