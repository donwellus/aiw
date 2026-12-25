package pipeline

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
)

type diffFile struct {
	Path    string
	Added   int
	Removed int
	Binary  bool
	Bytes   int
}

type reviewPart struct {
	Number int
	Files  []string
	Bytes  int
}

// splitDiffLines preserva o offset inicial e o conteúdo bruto (com newline) de
// cada linha para segmentar o patch sem alterar os bytes.
type diffLine struct {
	start int
	raw   string
	text  string
}

func splitDiffLines(patch string) []diffLine {
	var lines []diffLine
	for offset := 0; offset < len(patch); {
		next := strings.IndexByte(patch[offset:], '\n')
		end := len(patch)
		if next >= 0 {
			end = offset + next + 1
		}
		raw := patch[offset:end]
		text := strings.TrimSuffix(raw, "\n")
		text = strings.TrimSuffix(text, "\r")
		lines = append(lines, diffLine{start: offset, raw: raw, text: text})
		offset = end
	}
	return lines
}

type diffSection struct {
	startLine   int
	endLine     int
	startOffset int
	endOffset   int
}

// diffSections segmenta o patch nas mesmas seções de arquivo usadas por
// parseDiffFiles, preservando offsets brutos para hashing e contagem de bytes.
func diffSections(patch string, lines []diffLine) []diffSection {
	if len(lines) == 0 {
		return nil
	}

	var starts []int
	hasGitHeader := false
	for i, line := range lines {
		if strings.HasPrefix(line.text, "diff --git ") {
			hasGitHeader = true
			starts = append(starts, i)
		}
	}
	if !hasGitHeader {
		for i := 0; i+1 < len(lines); i++ {
			if strings.HasPrefix(lines[i].text, "--- ") && strings.HasPrefix(lines[i+1].text, "+++ ") {
				starts = append(starts, i)
			}
		}
	}
	if len(starts) == 0 {
		return nil
	}

	sections := make([]diffSection, 0, len(starts))
	for idx, start := range starts {
		endLine := len(lines)
		endOffset := len(patch)
		if idx+1 < len(starts) {
			endLine = starts[idx+1]
			endOffset = lines[endLine].start
		}
		sections = append(sections, diffSection{
			startLine:   start,
			endLine:     endLine,
			startOffset: lines[start].start,
			endOffset:   endOffset,
		})
	}
	return sections
}

func parseDiffFiles(patch string) []diffFile {
	lines := splitDiffLines(patch)
	if len(lines) == 0 {
		return nil
	}
	sections := diffSections(patch, lines)
	if len(sections) == 0 {
		return nil
	}

	type aggregated struct {
		file  diffFile
		order int
	}
	byPath := map[string]*aggregated{}
	var order []string
	for _, section := range sections {
		raw := patch[section.startOffset:section.endOffset]
		f := parseDiffSection(lines[section.startLine:section.endLine])
		if f.Path == "" {
			continue
		}
		f.Bytes = len(raw)
		if existing, ok := byPath[f.Path]; ok {
			existing.file.Added += f.Added
			existing.file.Removed += f.Removed
			existing.file.Bytes += f.Bytes
			existing.file.Binary = existing.file.Binary || f.Binary
			continue
		}
		entry := &aggregated{file: f, order: len(order)}
		byPath[f.Path] = entry
		order = append(order, f.Path)
	}

	files := make([]diffFile, 0, len(order))
	for _, p := range order {
		entry := byPath[p]
		if entry.file.Binary {
			entry.file.Added = 0
			entry.file.Removed = 0
		}
		files = append(files, entry.file)
	}
	return files
}

// diffRawSectionsByPath agrega os trechos crus do diff por caminho, na ordem
// do patch, usando a mesma segmentação de parseDiffFiles.
func diffRawSectionsByPath(patch string) map[string]string {
	lines := splitDiffLines(patch)
	sections := diffSections(patch, lines)
	out := map[string]string{}
	for _, section := range sections {
		f := parseDiffSection(lines[section.startLine:section.endLine])
		if f.Path == "" {
			continue
		}
		out[f.Path] += patch[section.startOffset:section.endOffset]
	}
	return out
}

func parseDiffSection(lines []diffLine) diffFile {
	var file diffFile
	var oldPath, newPath, gitOld, gitNew, binaryPath string
	inHunk := false
	for i, line := range lines {
		text := line.text
		switch {
		case strings.HasPrefix(text, "diff --git "):
			if gitOld == "" && gitNew == "" {
				gitOld, gitNew = parseDiffGitPaths(text)
			}
			continue
		case strings.HasPrefix(text, "Binary files "):
			file.Binary = true
			if binaryPath == "" {
				binaryPath = parseBinaryDiffPath(text)
			}
			continue
		case strings.HasPrefix(text, "GIT binary patch"):
			file.Binary = true
			continue
		case !inHunk && strings.HasPrefix(text, "@@"):
			inHunk = true
			continue
		case !inHunk && strings.HasPrefix(text, "--- "):
			oldPath = cleanDiffPath(strings.TrimSpace(strings.TrimPrefix(text, "--- ")))
			continue
		case !inHunk && strings.HasPrefix(text, "+++ "):
			newPath = cleanDiffPath(strings.TrimSpace(strings.TrimPrefix(text, "+++ ")))
			continue
		}
		if inHunk {
			if strings.HasPrefix(text, "+") {
				file.Added++
			} else if strings.HasPrefix(text, "-") {
				file.Removed++
			}
		}
		_ = i
	}

	switch {
	case newPath != "" && newPath != "/dev/null":
		file.Path = newPath
	case oldPath != "" && oldPath != "/dev/null":
		file.Path = oldPath
	case gitNew != "" && gitNew != "/dev/null":
		file.Path = gitNew
	case gitOld != "" && gitOld != "/dev/null":
		file.Path = gitOld
	case binaryPath != "" && binaryPath != "/dev/null":
		file.Path = binaryPath
	}
	return file
}

func cleanDiffPath(value string) string {
	value = strings.Trim(value, "\"")
	if value == "/dev/null" {
		return value
	}
	if strings.HasPrefix(value, "a/") || strings.HasPrefix(value, "b/") {
		return value[2:]
	}
	return value
}

// parseDiffGitPaths extrai os caminhos do header `diff --git a/... b/...`.
func parseDiffGitPaths(line string) (string, string) {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))
	if !strings.HasPrefix(rest, "\"") && strings.HasPrefix(rest, "a/") {
		if idx := strings.LastIndex(rest, " b/"); idx > 1 {
			return cleanDiffPath(rest[:idx]), cleanDiffPath(rest[idx+1:])
		}
	}
	tokens := tokenizeGitHeader(rest)
	if len(tokens) < 2 {
		return "", ""
	}
	oldPath := tokens[len(tokens)-2]
	newPath := tokens[len(tokens)-1]
	// Caso comum com exatamente dois tokens.
	if len(tokens) == 2 {
		return cleanDiffPath(oldPath), cleanDiffPath(newPath)
	}
	// Caminhos com espaços: tenta o par com prefixos a/ e b/.
	for i := 0; i+1 < len(tokens); i++ {
		if strings.HasPrefix(tokens[i], "a/") && strings.HasPrefix(tokens[i+1], "b/") {
			return cleanDiffPath(tokens[i]), cleanDiffPath(tokens[i+1])
		}
	}
	return cleanDiffPath(oldPath), cleanDiffPath(newPath)
}

func tokenizeGitHeader(value string) []string {
	var tokens []string
	for i := 0; i < len(value); {
		for i < len(value) && (value[i] == ' ' || value[i] == '\t') {
			i++
		}
		if i >= len(value) {
			break
		}
		if value[i] == '"' {
			i++
			var b strings.Builder
			for i < len(value) && value[i] != '"' {
				if value[i] == '\\' && i+1 < len(value) {
					i++
					switch value[i] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					case 'r':
						b.WriteByte('\r')
					default:
						b.WriteByte(value[i])
					}
					i++
					continue
				}
				b.WriteByte(value[i])
				i++
			}
			if i < len(value) && value[i] == '"' {
				i++
			}
			tokens = append(tokens, b.String())
			continue
		}
		j := i
		for j < len(value) && value[j] != ' ' && value[j] != '\t' {
			j++
		}
		tokens = append(tokens, value[i:j])
		i = j
	}
	return tokens
}

func parseBinaryDiffPath(line string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "Binary files "))
	tokens := tokenizeGitHeader(rest)
	for _, token := range tokens {
		if token == "and" || token == "differ" {
			continue
		}
		if strings.HasPrefix(token, "a/") || strings.HasPrefix(token, "b/") {
			return cleanDiffPath(token)
		}
	}
	if len(tokens) > 0 {
		return cleanDiffPath(tokens[0])
	}
	return ""
}

// DiffFilePaths devolve os caminhos de arquivo do patch, ordenados e
// deduplicados, usando o mesmo parser de parseDiffFiles.
func DiffFilePaths(patch string) []string {
	return diffFilePaths(parseDiffFiles(patch))
}

// ReviewPartsForFiles particiona o patch com o mesmo algoritmo do review e
// devolve as partes únicas (ordenadas) que contêm algum dos arquivos pedidos.
func ReviewPartsForFiles(patch string, files []string, limit int) []int {
	if len(files) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = config.DefaultReviewMaxDiffBytes
	}
	parts := partitionReviewParts(sortDiffFiles(parseDiffFiles(patch)), limit)
	wanted := make(map[string]bool, len(files))
	for _, file := range files {
		wanted[file] = true
	}
	seen := map[int]bool{}
	var out []int
	for _, part := range parts {
		for _, file := range part.Files {
			if wanted[file] {
				if !seen[part.Number] {
					seen[part.Number] = true
					out = append(out, part.Number)
				}
				break
			}
		}
	}
	sort.Ints(out)
	return out
}

func sortDiffFiles(files []diffFile) []diffFile {
	out := append([]diffFile(nil), files...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func formatDiffIndex(files []diffFile) string {
	sorted := sortDiffFiles(files)
	var b strings.Builder
	b.WriteString("| Arquivo | Adicionadas | Removidas | Binário |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, f := range sorted {
		binary := "não"
		if f.Binary {
			binary = "sim"
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %s |\n", escapeTableCell(f.Path), f.Added, f.Removed, binary)
	}
	return b.String()
}

func escapeTableCell(value string) string {
	value = strings.ReplaceAll(value, "|", "\\|")
	value = strings.ReplaceAll(value, "\n", " ")
	return value
}

func partitionReviewParts(files []diffFile, limit int) []reviewPart {
	sorted := sortDiffFiles(files)
	groups := map[string][]diffFile{}
	for _, f := range sorted {
		dir := path.Dir(f.Path)
		groups[dir] = append(groups[dir], f)
	}
	dirs := make([]string, 0, len(groups))
	for dir := range groups {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var parts []reviewPart
	addPart := func(group []diffFile) {
		if len(group) == 0 {
			return
		}
		part := reviewPart{Number: len(parts) + 1}
		for _, f := range group {
			part.Files = append(part.Files, f.Path)
			part.Bytes += f.Bytes
		}
		parts = append(parts, part)
	}

	var accumulated []diffFile
	accumulatedBytes := 0
	flushAccumulated := func() {
		if len(accumulated) == 0 {
			return
		}
		addPart(accumulated)
		accumulated = nil
		accumulatedBytes = 0
	}

	for _, dir := range dirs {
		group := groups[dir]
		groupBytes := 0
		for _, f := range group {
			groupBytes += f.Bytes
		}
		if groupBytes <= limit {
			if len(accumulated) > 0 && accumulatedBytes+groupBytes > limit {
				flushAccumulated()
			}
			accumulated = append(accumulated, group...)
			accumulatedBytes += groupBytes
			continue
		}
		flushAccumulated()
		var current []diffFile
		currentBytes := 0
		for _, f := range group {
			if len(current) > 0 && currentBytes+f.Bytes > limit {
				addPart(current)
				current = nil
				currentBytes = 0
			}
			current = append(current, f)
			currentBytes += f.Bytes
		}
		addPart(current)
	}
	flushAccumulated()
	return parts
}

func validateCoverage(files []diffFile, parts []reviewPart) error {
	if len(files) == 0 {
		if len(parts) != 0 {
			return fmt.Errorf("cobertura inválida: diff sem arquivos não pode ter %d parte(s)", len(parts))
		}
		return nil
	}
	fileSet := make(map[string]bool, len(files))
	for _, f := range files {
		if fileSet[f.Path] {
			return fmt.Errorf("cobertura inválida: arquivo duplicado no diff: %s", f.Path)
		}
		fileSet[f.Path] = true
	}
	seen := make(map[string]bool, len(files))
	for i, part := range parts {
		if part.Number != i+1 {
			return fmt.Errorf("cobertura inválida: parte %d fora da numeração consecutiva (esperado %d)", part.Number, i+1)
		}
		if len(part.Files) == 0 {
			return fmt.Errorf("cobertura inválida: parte %d sem arquivos", part.Number)
		}
		for _, file := range part.Files {
			if !fileSet[file] {
				return fmt.Errorf("cobertura inválida: arquivo desconhecido %s na parte %d", file, part.Number)
			}
			if seen[file] {
				return fmt.Errorf("cobertura inválida: arquivo duplicado %s", file)
			}
			seen[file] = true
		}
	}
	for _, f := range files {
		if !seen[f.Path] {
			return fmt.Errorf("cobertura inválida: arquivo sem parte: %s", f.Path)
		}
	}
	return nil
}

func renderCoverageTable(files []diffFile, parts []reviewPart) (string, error) {
	return renderCoverageTableWithPrevious(files, parts, nil)
}

// renderCoverageTableWithPrevious renderiza a cobertura distinguindo arquivos
// revisados nesta rodada (número da parte) de arquivos revisados anteriormente
// ("anterior"), usados na re-revisão por diferença.
func renderCoverageTableWithPrevious(files []diffFile, parts []reviewPart, previous []string) (string, error) {
	if err := validateCoverage(files, parts); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("## Cobertura\n\n")
	b.WriteString("| Arquivo | Parte |\n")
	b.WriteString("|---|---|\n")
	seen := map[string]bool{}
	for _, part := range parts {
		for _, file := range part.Files {
			fmt.Fprintf(&b, "| %s | %d |\n", escapeTableCell(file), part.Number)
			seen[file] = true
		}
	}
	sortedPrevious := uniqueSorted(previous)
	for _, file := range sortedPrevious {
		if seen[file] {
			continue
		}
		fmt.Fprintf(&b, "| %s | anterior |\n", escapeTableCell(file))
		seen[file] = true
	}
	return b.String(), nil
}
