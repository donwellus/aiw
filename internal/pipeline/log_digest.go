package pipeline

import (
	"fmt"
	"strings"

	"github.com/donwellus/aiw/internal/ci"
)

// digestPromptLog gera o extrato determinístico do log e registra o evento
// log.digest com as métricas de redução.
func (p *Pipeline) digestPromptLog(run *RunState, use, logPath, raw string, maxBytes int) ci.LogDigest {
	d := ci.DigestLogForPrompt(raw, maxBytes)
	if run == nil {
		return d
	}
	meta := map[string]any{
		"original_bytes": d.OriginalBytes,
		"shown_bytes":    d.ShownBytes,
		"lines_total":    d.LinesTotal,
		"lines_shown":    d.LinesShown,
		"strategy":       string(d.Strategy),
		"truncated":      d.Truncated,
		"use":            use,
		"log_path":       logPath,
	}
	if run.Stage != "" {
		meta["stage"] = run.Stage
	}
	appendEvent(p.runDir(run), "log.digest", meta)
	return d
}

// digestLogNote descreve o extrato e a leitura sob demanda do log completo.
func digestLogNote(d ci.LogDigest, logPath string) string {
	if d.Strategy == ci.LogDigestFull && !d.Truncated {
		return ""
	}
	return fmt.Sprintf("[extrato do log: estratégia=%s, %d de %d bytes, %d de %d linhas; linhas citadas [L<n>] referem-se ao log completo em %s]",
		d.Strategy, d.ShownBytes, d.OriginalBytes, d.LinesShown, d.LinesTotal, logPath)
}

// digestLogBlock devolve o extrato com a nota de leitura sob demanda quando o
// log não é curto o suficiente para a estratégia full limpa.
func (p *Pipeline) digestLogBlock(run *RunState, use, logPath, raw string, maxBytes int) string {
	d := p.digestPromptLog(run, use, logPath, raw, maxBytes)
	note := digestLogNote(d, logPath)
	if note == "" {
		return d.Text
	}
	if strings.TrimSpace(d.Text) == "" {
		return note
	}
	return d.Text + "\n\n" + note
}

// promptLogPathForFailure escolhe o caminho do log local da validação que
// falhou.
func (p *Pipeline) promptLogPathForFailure(run *RunState, failure string) string {
	if failure == "lint" {
		return p.workArtifact(run, "lint.log")
	}
	return p.workArtifact(run, "test.log")
}
