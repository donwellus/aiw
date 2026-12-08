// Package reviewers contém a seleção de revisores para PRs criados pelo AIW
// e os comandos `gh` correspondentes. A seleção é pura; os comandos usam o
// mesmo `gh` autenticado que cria o PR.
package reviewers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// HistoryLimit é a janela fixa de PRs mergeados consultada no modo auto.
const HistoryLimit = 100

// Author é o autor de um PR ou review no JSON do `gh`.
type Author struct {
	Login string `json:"login"`
	IsBot bool   `json:"is_bot"`
}

// File é um arquivo alterado por um PR histórico.
type File struct {
	Path string `json:"path"`
}

// Review é uma review de um PR histórico.
type Review struct {
	Author Author `json:"author"`
}

// PR é o subconjunto do JSON do `gh pr list` usado na seleção automática.
type PR struct {
	Number  int      `json:"number"`
	Author  Author   `json:"author"`
	Files   []File   `json:"files"`
	Reviews []Review `json:"reviews"`
}

// Directories deriva os diretórios dos arquivos alterados. Usa sempre barras
// `/`, normaliza com path.Clean, mapeia a raiz para "." e devolve a lista
// ordenada e sem duplicatas. Entradas vazias são ignoradas.
func Directories(files []string) []string {
	seen := make(map[string]bool, len(files))
	dirs := make([]string, 0, len(files))
	for _, file := range files {
		trimmed := strings.TrimSpace(file)
		if trimmed == "" {
			continue
		}
		dir := path.Clean(path.Dir(trimmed))
		if dir == "" {
			dir = "."
		}
		if dir == "/" {
			dir = "."
		}
		if seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

// SelectList normaliza a lista fixa, remove o autor (case-insensitive) e
// preserva a ordem e a grafia da primeira ocorrência. Entradas vazias são
// ignoradas; a rejeição de times já ocorreu na validação da config.
func SelectList(logins []string, author string) []string {
	out := make([]string, 0, len(logins))
	seen := make(map[string]bool, len(logins))
	authorKey := strings.ToLower(strings.TrimSpace(author))
	for _, login := range logins {
		trimmed := strings.TrimSpace(login)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		if authorKey != "" && key == authorKey {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

// SelectAuto escolhe até count revisores a partir do histórico: considera PRs
// que tocam exatamente um dos diretórios, conta cada revisor uma vez por PR,
// exclui o autor atual e bots, ordena por frequência e login ascendente e
// trunca em count. count <= 0 devolve lista vazia.
func SelectAuto(history []PR, dirs []string, author string, count int) []string {
	if count <= 0 {
		return nil
	}
	dirSet := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		trimmed := strings.TrimSpace(dir)
		if trimmed == "" {
			continue
		}
		dirSet[path.Clean(trimmed)] = true
	}
	if len(dirSet) == 0 {
		return nil
	}

	authorKey := strings.ToLower(strings.TrimSpace(author))
	counts := make(map[string]int)
	spellings := make(map[string]string)
	for _, pr := range history {
		if !prMatchesDirectories(pr, dirSet) {
			continue
		}
		seenInPR := make(map[string]bool, len(pr.Reviews))
		for _, review := range pr.Reviews {
			login := strings.TrimSpace(review.Author.Login)
			if login == "" {
				continue
			}
			key := strings.ToLower(login)
			if seenInPR[key] {
				continue
			}
			seenInPR[key] = true
			if authorKey != "" && key == authorKey {
				continue
			}
			if review.Author.IsBot || strings.HasSuffix(key, "[bot]") {
				continue
			}
			if _, ok := counts[key]; !ok {
				spellings[key] = login
			}
			counts[key]++
		}
	}

	type candidate struct {
		key   string
		count int
	}
	candidates := make([]candidate, 0, len(counts))
	for key, value := range counts {
		candidates = append(candidates, candidate{key: key, count: value})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].count != candidates[j].count {
			return candidates[i].count > candidates[j].count
		}
		return candidates[i].key < candidates[j].key
	})
	limit := count
	if limit > len(candidates) {
		limit = len(candidates)
	}
	out := make([]string, 0, limit)
	for _, item := range candidates[:limit] {
		out = append(out, spellings[item.key])
	}
	return out
}

func prMatchesDirectories(pr PR, dirSet map[string]bool) bool {
	for _, file := range pr.Files {
		filePath := strings.TrimSpace(file.Path)
		if filePath == "" {
			continue
		}
		if dirSet[path.Clean(path.Dir(filePath))] {
			return true
		}
	}
	return false
}

// ParseHistory interpreta o JSON do `gh pr list`. Saída vazia vira histórico
// vazio; JSON inválido retorna erro.
func ParseHistory(data []byte) ([]PR, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []PR{}, nil
	}
	var history []PR
	if err := json.Unmarshal(trimmed, &history); err != nil {
		return nil, fmt.Errorf("histórico de PRs inválido: %w", err)
	}
	if history == nil {
		history = []PR{}
	}
	return history, nil
}
