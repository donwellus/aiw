package pipeline

import (
	"errors"
	"fmt"
	pathpkg "path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DeliverySizeFile é a quebra de linhas adicionadas por arquivo considerada
// na avaliação de delivery.max_added_lines.
type DeliverySizeFile struct {
	Path       string `json:"path"`
	AddedLines int    `json:"added_lines"`
}

// DeliverySizeState registra a última avaliação de tamanho da run em run.json.
type DeliverySizeState struct {
	AddedLines  int                `json:"added_lines"`
	Limit       int                `json:"limit"`
	Files       []DeliverySizeFile `json:"files,omitempty"`
	Status      string             `json:"status,omitempty"`
	EvaluatedAt time.Time          `json:"evaluated_at,omitempty"`
}

// errDeliverySizeBlocked identifica a pausa específica do gate de processo
// `size`, para que o estágio fique pending em vez de gated.
var errDeliverySizeBlocked = errors.New("delivery size bloqueado")

var hunkHeaderRe = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

type diffFileState struct {
	path       string
	hasNewPath bool
	excluded   bool
	binary     bool
	inHunk     bool
	oldRemain  int
	newRemain  int
}

// countAddedLines conta apenas linhas adicionadas de hunks no diff unificado,
// excluindo arquivos de teste e binários. Devolve o total e a quebra por
// arquivo em ordem determinística (caminho ascendente), incluindo somente
// arquivos com linhas adicionadas.
func countAddedLines(diff string) (int, []DeliverySizeFile) {
	counts := map[string]int{}
	var state diffFileState

	reset := func() {
		state = diffFileState{}
	}
	consumeHunkLine := func(line string) {
		if state.binary {
			return
		}
		if strings.HasPrefix(line, "\\") {
			return
		}
		if line == "" {
			return
		}
		switch line[0] {
		case '+':
			if state.hasNewPath && !state.excluded && state.path != "" {
				counts[state.path]++
			}
			state.newRemain--
		case '-':
			state.oldRemain--
		case ' ':
			state.oldRemain--
			state.newRemain--
		default:
			return
		}
		if state.oldRemain <= 0 && state.newRemain <= 0 {
			state.inHunk = false
		}
	}

	for _, raw := range strings.Split(diff, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.HasPrefix(line, "diff --git ") {
			reset()
			continue
		}
		if state.binary {
			continue
		}
		if state.inHunk {
			consumeHunkLine(line)
			continue
		}
		if strings.HasPrefix(line, "--- ") {
			reset()
			continue
		}
		if strings.HasPrefix(line, "Binary files ") ||
			strings.HasPrefix(line, "Binary file ") ||
			strings.HasPrefix(line, "GIT binary patch") {
			state.binary = true
			state.inHunk = false
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			match := hunkHeaderRe.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			oldCount := 1
			if match[2] != "" {
				if parsed, err := strconv.Atoi(match[2]); err == nil {
					oldCount = parsed
				}
			}
			newCount := 1
			if match[4] != "" {
				if parsed, err := strconv.Atoi(match[4]); err == nil {
					newCount = parsed
				}
			}
			state.inHunk = true
			state.oldRemain = oldCount
			state.newRemain = newCount
			continue
		}
		if strings.HasPrefix(line, "+++ ") {
			rawPath := strings.TrimPrefix(line, "+++ ")
			normalized := normalizeDiffPath(rawPath)
			state.path = normalized
			state.hasNewPath = normalized != ""
			state.excluded = normalized != "" && isExcludedTestPath(normalized)
		}
	}

	total := 0
	files := make([]DeliverySizeFile, 0, len(counts))
	for file, added := range counts {
		if added <= 0 {
			continue
		}
		total += added
		files = append(files, DeliverySizeFile{Path: file, AddedLines: added})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return total, files
}

func normalizeDiffPath(raw string) string {
	if idx := strings.IndexByte(raw, '\t'); idx >= 0 {
		raw = raw[:idx]
	}
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			raw = unquoted
		} else {
			raw = strings.Trim(raw, `"`)
		}
	}
	if raw == "" || raw == "/dev/null" {
		return ""
	}
	raw = strings.ReplaceAll(raw, `\`, "/")
	raw = strings.TrimPrefix(raw, "b/")
	if raw == "" || raw == "/dev/null" {
		return ""
	}
	return raw
}

// isExcludedTestPath identifica caminhos de teste que não entram na contagem
// de delivery.max_added_lines. A comparação é case-insensitive sobre o caminho
// normalizado com `/`:
//   - basename com sufixo `_test.go`, ou contendo `*.test.*`/`*.spec.*`
//     (por exemplo `foo.test.ts`, `bar.spec.js`);
//   - qualquer segmento de diretório igual a `test`, `tests`, `testdata`,
//     `__tests__`, `spec` ou `specs`, em qualquer nível inclusive na raiz.
func isExcludedTestPath(filePath string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(filePath, `\`, "/"))
	normalized = strings.TrimPrefix(normalized, "./")
	if normalized == "" {
		return false
	}
	base := pathpkg.Base(normalized)
	if strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") {
		return true
	}
	dir := pathpkg.Dir(normalized)
	if dir == "." || dir == "/" {
		return false
	}
	for _, segment := range strings.Split(dir, "/") {
		switch segment {
		case "test", "tests", "testdata", "__tests__", "spec", "specs":
			return true
		}
	}
	return false
}

// checkDeliverySize aplica delivery.max_added_lines ao diff atual. Acima do
// limite e sem o gate `size` aprovado, grava o artefato, escala o gate e pausa
// a run sem avançar para review/PR.
func (p *Pipeline) checkDeliverySize(run *RunState, diff string) error {
	limit := p.Cfg.Delivery.MaxAddedLinesValue()
	if limit <= 0 {
		return nil
	}
	total, files := countAddedLines(diff)
	state := &DeliverySizeState{
		AddedLines:  total,
		Limit:       limit,
		Files:       files,
		EvaluatedAt: time.Now().UTC(),
	}
	if total <= limit {
		state.Status = "ok"
		run.DeliverySize = state
		p.save(run, p.runDir(run))
		return nil
	}
	if strings.EqualFold(run.Gates["size"], "approved") {
		state.Status = "approved"
		run.DeliverySize = state
		p.save(run, p.runDir(run))
		return nil
	}

	state.Status = "blocked"
	run.DeliverySize = state
	if run.Gates == nil {
		run.Gates = map[string]string{}
	}
	run.Gates["size"] = "escalated"

	p.writeWork(run, "delivery-size-blocked.md", deliverySizeBlockedArtifact(run.ID, total, limit, files))
	p.mirror(run)
	p.save(run, p.runDir(run))
	appendEvent(p.runDir(run), "delivery_size.blocked", map[string]any{
		"added_lines": total,
		"limit":       limit,
		"files":       files,
		"artifact":    "delivery-size-blocked.md",
	})
	return fmt.Errorf(
		"%w: %w: diff com %d linhas adicionadas excede o limite %d; veja .aiw-run/delivery-size-blocked.md; aprove com 'aiw approve %s size' e 'aiw resume %s'",
		ErrPaused, errDeliverySizeBlocked, total, limit, run.ID, run.ID,
	)
}

func deliverySizeBlockedArtifact(runID string, total, limit int, files []DeliverySizeFile) string {
	var builder strings.Builder
	builder.WriteString("# Delivery bloqueada por tamanho\n\n")
	fmt.Fprintf(&builder, "Run: %s\n\n", runID)
	fmt.Fprintf(&builder, "Linhas adicionadas consideradas: %d\n", total)
	fmt.Fprintf(&builder, "Limite efetivo (delivery.max_added_lines): %d\n\n", limit)
	builder.WriteString("A contagem considera apenas linhas adicionadas de hunks do `.aiw-run/diff.patch`, excluindo arquivos de teste e binários.\n\n")
	builder.WriteString("## Quebra por arquivo\n\n")
	if len(files) == 0 {
		builder.WriteString("- (sem arquivos considerados)\n")
	} else {
		for _, file := range files {
			fmt.Fprintf(&builder, "- %s: %d\n", file.Path, file.AddedLines)
		}
	}
	builder.WriteString("\n## Saída 1: aprovar e seguir acima do limite\n\n")
	fmt.Fprintf(&builder, "1. Aprove o gate `size`: `aiw approve %s size` (ou MCP `aiw_approve` com `gate: \"size\"`).\n", runID)
	fmt.Fprintf(&builder, "2. Retome a run: `aiw resume %s` (ou MCP `aiw_resume`).\n\n", runID)
	builder.WriteString("A aprovação persiste para as checagens seguintes da mesma run, inclusive a rechecagem antes do PR.\n\n")
	builder.WriteString("## Saída 2: dividir manualmente/coordenador em partes\n\n")
	builder.WriteString("Divida a entrega em issues/PRs empilhados usando `depends_on`/`start_after` (fluxo manual ou do coordenador). A pipeline não cria issues automaticamente.\n")
	return builder.String()
}
