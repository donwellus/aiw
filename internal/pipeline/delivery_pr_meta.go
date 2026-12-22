package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/donwellus/aiw/internal/telemetry"
)

// prMetadata é o metadado de entrega lido/gerado do `.aiw-run/pr.md`. Valid
// indica que o artefato passou na validação; quando false, a entrega usa o
// `.aiw-run/pr.json` (se válido) e o diagnóstico fica em
// `delivery.pr_meta_fallback`.
type prMetadata struct {
	Title string
	Body  string
	Valid bool
}

const prArtifactName = "pr.md"

// parsePRArtifact interpreta o formato title: <título> + linha em branco +
// corpo. detail vazio indica sucesso; caso contrário contém o motivo
// específico do fallback (empty_file, title_missing, etc.).
func parsePRArtifact(content string) (title, body, detail string) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	if strings.TrimSpace(content) == "" {
		return "", "", "empty_file"
	}
	lines := strings.Split(content, "\n")
	titleIndex := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		titleIndex = i
		break
	}
	if titleIndex < 0 {
		return "", "", "empty_file"
	}
	titleLine := lines[titleIndex]
	if !strings.HasPrefix(titleLine, "title:") {
		return "", "", "title_missing"
	}
	title = strings.TrimSpace(strings.TrimPrefix(titleLine, "title:"))
	if title == "" {
		return "", "", "title_empty"
	}
	if hasAIWPrefix(title) {
		return "", "", "title_aiw_prefix"
	}
	if utf8.RuneCountInString(title) > 256 {
		return "", "", "title_too_long"
	}
	if titleIndex+1 >= len(lines) {
		return "", "", "body_empty"
	}
	if strings.TrimSpace(lines[titleIndex+1]) != "" {
		return "", "", "title_multiline"
	}
	body = strings.TrimSpace(strings.Join(lines[titleIndex+2:], "\n"))
	if body == "" {
		return "", "", "body_empty"
	}
	return title, body, ""
}

// resolvePRMetadata resolve o metadado de entrega no máximo uma vez por
// invocação do deliver. Retorna nil quando delivery.pr_meta é fixed ou o modo
// não é pr. Pausa e erros de contexto (cancelamento/deadline) propagam;
// qualquer outra falha vira fallback auditável e retorna &prMetadata{Valid:false}.
func (p *Pipeline) resolvePRMetadata(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64) (*prMetadata, error) {
	if run == nil {
		return nil, nil
	}
	if p.deliveryModeOf(run) != DeliveryModePR || p.Cfg.Delivery.PRMetaValue() != "agent" {
		return nil, nil
	}
	path := p.workArtifact(run, prArtifactName)

	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			p.prMetaFallback(run, path, "read_error", fmt.Sprintf("%s é um diretório", path))
			return &prMetadata{Valid: false}, nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			p.prMetaFallback(run, path, "read_error", readErr.Error())
			return &prMetadata{Valid: false}, nil
		}
		title, body, detail := parsePRArtifact(string(data))
		if detail != "" {
			p.prMetaFallback(run, path, "invalid", detail)
			return &prMetadata{Valid: false}, nil
		}
		return &prMetadata{Title: title, Body: p.prepareAgentPRBody(run, body), Valid: true}, nil
	}

	data := p.promptData(run)
	data.Diff = p.readWork(run, "diff.patch")
	data.TestLog = p.readWork(run, "test.log")
	prompt, err := p.renderPrompt(run, "pr", data)
	if err != nil {
		p.prMetaFallback(run, path, "render_error", err.Error())
		return &prMetadata{Valid: false}, nil
	}
	engineName, model := p.engineFor(run, "deliver")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "pr", engineName, model, prompt, budget)
	if err != nil {
		p.removePRAttifact(run)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPauseRequested) {
			return nil, err
		}
		p.prMetaFallback(run, path, "engine_error", err.Error())
		return &prMetadata{Valid: false}, nil
	}

	if _, statErr := os.Stat(path); statErr == nil {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			p.prMetaFallback(run, path, "read_error", readErr.Error())
			return &prMetadata{Valid: false}, nil
		}
		title, body, detail := parsePRArtifact(string(data))
		if detail != "" {
			p.prMetaFallback(run, path, "invalid", detail)
			return &prMetadata{Valid: false}, nil
		}
		return &prMetadata{Title: title, Body: p.prepareAgentPRBody(run, body), Valid: true}, nil
	}

	output := strings.TrimSpace(res.Output)
	if output == "" {
		p.prMetaFallback(run, path, "missing", "")
		return &prMetadata{Valid: false}, nil
	}
	if err := writeFile(path, output+"\n"); err != nil {
		p.prMetaFallback(run, path, "write_error", err.Error())
		return &prMetadata{Valid: false}, nil
	}
	title, body, detail := parsePRArtifact(output)
	if detail != "" {
		p.prMetaFallback(run, path, "invalid", detail)
		return &prMetadata{Valid: false}, nil
	}
	return &prMetadata{Title: title, Body: p.prepareAgentPRBody(run, body), Valid: true}, nil
}

func (p *Pipeline) removePRAttifact(run *RunState) {
	path := p.workArtifact(run, prArtifactName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && p.Log != nil {
		p.Log.Warn("falha ao remover artefato de PR", "path", path, "error", err)
	}
}

func (p *Pipeline) prMetaFallback(run *RunState, path, reason, detail string) {
	meta := map[string]any{"path": path, "reason": reason}
	if detail != "" {
		meta["detail"] = detail
	}
	appendEvent(p.runDir(run), "delivery.pr_meta_fallback", meta)
}

// prExists informa se a run já registra um PR, seja por run.PRURL ou pelos
// campos de delivery (URL/ExternalID).
func (p *Pipeline) prExists(run *RunState) bool {
	if run == nil {
		return false
	}
	if strings.TrimSpace(run.PRURL) != "" {
		return true
	}
	if run.Delivery != nil {
		if strings.TrimSpace(run.Delivery.URL) != "" || strings.TrimSpace(run.Delivery.ExternalID) != "" {
			return true
		}
	}
	return false
}

// ensurePRURL hidrata run.PRURL a partir de run.Delivery.URL quando necessário.
func (p *Pipeline) ensurePRURL(run *RunState) {
	if run == nil || strings.TrimSpace(run.PRURL) != "" {
		return
	}
	if run.Delivery != nil {
		run.PRURL = strings.TrimSpace(run.Delivery.URL)
	}
}

// prepareAgentPRBody garante exatamente uma linha canônica de vínculo com a
// tarefa e uma referência à run, deduplicando linhas isoladas equivalentes.
func (p *Pipeline) prepareAgentPRBody(run *RunState, body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.TrimSpace(body)

	link := p.prLinkLine(run)
	linkRe := p.prLinkMatcher(run, link)
	runRe := regexp.MustCompile(`(?i)^\s*run:\s*` + regexp.QuoteMeta(run.ID) + `\s*$`)

	var out []string
	linkSeen := false
	runSeen := false
	for _, line := range strings.Split(body, "\n") {
		if linkRe != nil && linkRe.MatchString(line) {
			if !linkSeen {
				out = append(out, link)
				linkSeen = true
			}
			continue
		}
		if runRe.MatchString(line) {
			if !runSeen {
				out = append(out, "Run: "+run.ID)
				runSeen = true
			}
			continue
		}
		out = append(out, line)
	}
	prepared := strings.TrimSpace(strings.Join(out, "\n"))

	linkAdded := false
	if link != "" && !linkSeen {
		if prepared == "" {
			prepared = link
		} else {
			prepared += "\n\n" + link
		}
		linkAdded = true
	}
	if !runSeen && !strings.Contains(prepared, run.ID) {
		runLine := "Run: " + run.ID
		switch {
		case prepared == "":
			prepared = runLine
		case linkAdded:
			prepared += "\n" + runLine
		default:
			prepared += "\n\n" + runLine
		}
	}
	return strings.TrimSpace(prepared) + "\n"
}

// prLinkMatcher devolve a regex que reconhece linhas isoladas de vínculo
// equivalentes ao ID da tarefa no driver da fonte. nil quando a fonte não tem
// vínculo canônico.
func (p *Pipeline) prLinkMatcher(run *RunState, canonical string) *regexp.Regexp {
	sourceName := run.Source
	if sourceName == "" {
		sourceName = run.Task.Source
	}
	sc, err := p.Cfg.SourceConfig(sourceName)
	if err != nil {
		return nil
	}
	id := strings.TrimSpace(run.Task.ExternalID)
	switch sc.Driver {
	case "github":
		id = strings.TrimPrefix(id, "#")
		if id == "" || canonical == "" {
			return nil
		}
		return regexp.MustCompile(`(?i)^\s*(closes|fixes|resolves)\s+#?` + regexp.QuoteMeta(id) + `\s*$`)
	case "linear":
		if id == "" || canonical == "" {
			return nil
		}
		return regexp.MustCompile(`(?i)^\s*(closes|fixes|resolves)\s+` + regexp.QuoteMeta(id) + `\s*$`)
	default:
		return nil
	}
}
