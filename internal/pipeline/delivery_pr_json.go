package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/donwellus/aiw/internal/telemetry"
)

const (
	prJSONMaxTitleRunes = 256
	prJSONMaxLabels     = 50
	prJSONMaxLabelRunes = 100
	prLabelsTimeout     = 20 * time.Second
)

// prJSONArtifact é o resultado validado de .aiw-run/pr.json.
type prJSONArtifact struct {
	Title  string
	Labels []string
	Valid  bool
}

// prJSONFailure descreve por que o artefato inteiro foi descartado.
type prJSONFailure struct {
	// Reason é um token estável: missing|read_error|empty_file|invalid_json|
	// title_invalid|labels_invalid.
	Reason string
	Detail string
}

// prJSONFile é o formato bruto aceito. Campos desconhecidos são ignorados.
type prJSONFile struct {
	Title  string   `json:"title"`
	Labels []string `json:"labels"`
}

// resolvePRJSONFile lê e valida o arquivo de forma atômica. Qualquer falha
// invalida título e labels juntos; não há aproveitamento parcial.
func resolvePRJSONFile(path string) (prJSONArtifact, prJSONFailure) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return prJSONArtifact{}, prJSONFailure{Reason: "missing", Detail: err.Error()}
		}
		return prJSONArtifact{}, prJSONFailure{Reason: "read_error", Detail: err.Error()}
	}
	if strings.TrimSpace(string(data)) == "" {
		return prJSONArtifact{}, prJSONFailure{Reason: "empty_file"}
	}
	var file prJSONFile
	if err := json.Unmarshal(data, &file); err != nil {
		return prJSONArtifact{}, prJSONFailure{Reason: "invalid_json", Detail: err.Error()}
	}
	title, err := validatePRJSONTitle(file.Title)
	if err != nil {
		return prJSONArtifact{}, prJSONFailure{Reason: "title_invalid", Detail: err.Error()}
	}
	labels, err := validatePRJSONLabels(file.Labels)
	if err != nil {
		return prJSONArtifact{}, prJSONFailure{Reason: "labels_invalid", Detail: err.Error()}
	}
	return prJSONArtifact{Title: title, Labels: labels, Valid: true}, prJSONFailure{}
}

func validatePRJSONTitle(raw string) (string, error) {
	title := strings.TrimSpace(raw)
	if title == "" {
		return "", errors.New("title vazio")
	}
	if strings.ContainsAny(title, "\n\r\x00") {
		return "", errors.New("title deve ter uma única linha e não pode conter NUL")
	}
	if count := utf8.RuneCountInString(title); count > prJSONMaxTitleRunes {
		return "", fmt.Errorf("title com %d runas; limite %d", count, prJSONMaxTitleRunes)
	}
	if hasAIWPrefix(title) {
		return "", errors.New("title não pode começar com aiw")
	}
	return title, nil
}

func validatePRJSONLabels(raw []string) ([]string, error) {
	labels := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		label := strings.TrimSpace(item)
		if label == "" {
			return nil, errors.New("label vazio")
		}
		if strings.ContainsAny(label, "\n\r\x00") {
			return nil, fmt.Errorf("label %q deve ter uma única linha e não pode conter NUL", label)
		}
		if count := utf8.RuneCountInString(label); count > prJSONMaxLabelRunes {
			return nil, fmt.Errorf("label com %d runas; limite %d", count, prJSONMaxLabelRunes)
		}
		key := strings.ToLower(label)
		if seen[key] {
			continue
		}
		seen[key] = true
		labels = append(labels, label)
	}
	if len(labels) > prJSONMaxLabels {
		return nil, fmt.Errorf("%d labels únicos; limite %d", len(labels), prJSONMaxLabels)
	}
	return labels, nil
}

// deliveryMetadata é a fonte única de título/corpo/labels da entrega. Source
// indica a procedência ("pr.md" ou "pr.json"); nenhum caminho sintetiza aiw:.
type deliveryMetadata struct {
	Title  string
	Body   string
	Labels []string
	Valid  bool
	Source string
}

// deliveryMetadataFailure descreve por que o metadado exigido não foi
// resolvido. Reason usa os tokens de prJSONFailure ou "missing".
type deliveryMetadataFailure struct {
	Reason     string
	Detail     string
	PRJSONPath string
	PRMDPath   string
	PRMDValid  bool
}

// resolveDeliveryMetadata resolve título/corpo/labels antes de qualquer commit,
// push ou criação de PR. Só exige metadado quando há commit pendente ou PR novo.
// Quando o pr.json exigido está ausente/inválido, faz no máximo uma tentativa
// de regeneração por run e, persistindo a falha, bloqueia a entrega.
func (p *Pipeline) resolveDeliveryMetadata(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, needsCommit, needsNewPR bool) (*deliveryMetadata, error) {
	if run == nil || (!needsCommit && !needsNewPR) {
		return nil, nil
	}
	meta, failure, err := p.tryResolveDeliveryMetadata(ctx, run, trace, budget, needsNewPR, true)
	if err != nil {
		return nil, err
	}
	if failure == nil {
		return meta, nil
	}
	retryAttempted, retryExhausted, retryFailed, retryErr := p.retryPRJSONOnce(ctx, run, trace, budget, failure, needsCommit, needsNewPR)
	if retryErr != nil {
		return nil, retryErr
	}
	if retryFailed {
		return nil, p.blockDeliveryPRJSON(run, failure, needsCommit, needsNewPR, retryAttempted, retryExhausted)
	}
	meta, failure, err = p.tryResolveDeliveryMetadata(ctx, run, trace, budget, needsNewPR, false)
	if err != nil {
		return nil, err
	}
	if failure == nil {
		return meta, nil
	}
	return nil, p.blockDeliveryPRJSON(run, failure, needsCommit, needsNewPR, retryAttempted, retryExhausted)
}

func (p *Pipeline) tryResolveDeliveryMetadata(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, needsNewPR, generatePRMD bool) (*deliveryMetadata, *deliveryMetadataFailure, error) {
	prJSONPath := p.workArtifact(run, "pr.json")
	prMDPath := p.workArtifact(run, prArtifactName)
	agentPrecedence := p.deliveryModeOf(run) == DeliveryModePR && p.Cfg.Delivery.PRMetaValue() == "agent"
	if agentPrecedence {
		var meta *prMetadata
		var err error
		if generatePRMD {
			meta, err = p.resolvePRMetadata(ctx, run, trace, budget)
		} else {
			meta = p.loadPRMetadata(run)
		}
		if err != nil {
			return nil, nil, err
		}
		if meta != nil && meta.Valid {
			if !needsNewPR {
				return &deliveryMetadata{Title: meta.Title, Body: meta.Body, Valid: true, Source: "pr.md"}, nil, nil
			}
			artifact, failure := resolvePRJSONFile(prJSONPath)
			if artifact.Valid {
				return &deliveryMetadata{
					Title:  meta.Title,
					Body:   meta.Body,
					Labels: artifact.Labels,
					Valid:  true,
					Source: "pr.md",
				}, nil, nil
			}
			if failure.Reason == "missing" {
				return &deliveryMetadata{Title: meta.Title, Body: meta.Body, Valid: true, Source: "pr.md"}, nil, nil
			}
			return nil, &deliveryMetadataFailure{
				Reason:     failure.Reason,
				Detail:     failure.Detail,
				PRJSONPath: prJSONPath,
				PRMDPath:   prMDPath,
				PRMDValid:  true,
			}, nil
		}
	}

	artifact, failure := resolvePRJSONFile(prJSONPath)
	if artifact.Valid {
		return &deliveryMetadata{
			Title:  artifact.Title,
			Labels: artifact.Labels,
			Valid:  true,
			Source: "pr.json",
		}, nil, nil
	}
	return nil, &deliveryMetadataFailure{
		Reason:     failure.Reason,
		Detail:     failure.Detail,
		PRJSONPath: prJSONPath,
		PRMDPath:   prMDPath,
		PRMDValid:  false,
	}, nil
}

// loadPRMetadata lê o pr.md existente sem gerar nem reescrever o artefato.
func (p *Pipeline) loadPRMetadata(run *RunState) *prMetadata {
	path := p.workArtifact(run, prArtifactName)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return &prMetadata{Valid: false}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return &prMetadata{Valid: false}
	}
	title, body, detail := parsePRArtifact(string(data))
	if detail != "" {
		return &prMetadata{Valid: false}
	}
	return &prMetadata{Title: title, Body: p.prepareAgentPRBody(run, body), Valid: true}
}

// retryPRJSONOnce consome a tentativa única de regeneração do pr.json por run.
// O marcador é persistido antes da chamada para que cancelamento/deadline ou
// uma nova passagem não repitam a regeneração. Pausa antes da chamada devolve a
// tentativa.
func (p *Pipeline) retryPRJSONOnce(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, failure *deliveryMetadataFailure, needsCommit, needsNewPR bool) (attempted, exhausted, failed bool, err error) {
	if run.PRJSONRetry != nil && run.PRJSONRetry.Attempted {
		return false, true, false, nil
	}
	meta := map[string]any{
		"pr_json_path": failure.PRJSONPath,
		"reason":       failure.Reason,
		"needs_commit": needsCommit,
		"needs_pr":     needsNewPR,
		"attempt":      1,
	}
	if failure.Detail != "" {
		meta["detail"] = failure.Detail
	}
	appendEvent(p.runDir(run), "delivery.pr_json_retry", meta)
	restoreRetry := keepState(&run.PRJSONRetry)
	run.PRJSONRetry = &PRJSONRetryState{Attempted: true}
	p.save(run, p.runDir(run))

	data := p.promptData(run)
	data.Diff = p.readWork(run, "diff.patch")
	data.TestLog = p.readWork(run, "test.log")
	prompt, renderErr := p.renderPrompt(run, "pr", data)
	if renderErr != nil {
		return true, false, true, nil
	}
	prompt += prJSONRetryInstruction(failure, needsNewPR)
	engineName, model := p.engineFor(run, "deliver")
	res, callErr := p.callEngineNamed(ctx, run, trace, "deliver", "pr", engineName, model, prompt, budget)
	if callErr != nil {
		if errors.Is(callErr, ErrPauseRequested) {
			restoreRetry()
			p.save(run, p.runDir(run))
			return true, false, false, callErr
		}
		if errors.Is(callErr, context.Canceled) || errors.Is(callErr, context.DeadlineExceeded) {
			return true, false, false, callErr
		}
		return true, false, true, nil
	}
	path := p.workArtifact(run, "pr.json")
	if output := strings.TrimSpace(res.Output); strings.HasPrefix(output, "{") {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			_ = writeFile(path, output+"\n")
		}
	}
	return true, false, false, nil
}

func prJSONRetryInstruction(failure *deliveryMetadataFailure, needsNewPR bool) string {
	var builder strings.Builder
	builder.WriteString("\n\n## Regeneração obrigatória do pr.json\n\n")
	builder.WriteString("Esta chamada existe porque `.aiw-run/pr.json` está ausente ou inválido")
	if needsNewPR {
		builder.WriteString(" e será usado para criar um PR novo")
	}
	builder.WriteString(".\n")
	fmt.Fprintf(&builder, "Motivo atual: %s", failure.Reason)
	if strings.TrimSpace(failure.Detail) != "" {
		fmt.Fprintf(&builder, " (%s)", failure.Detail)
	}
	builder.WriteString("\n\n")
	builder.WriteString("Grave `.aiw-run/pr.json` (UTF-8, JSON puro, sem cercas de código e sem comentários), ")
	builder.WriteString("sobrescrevendo o arquivo com o estado final (não concatene), no formato:\n\n")
	builder.WriteString("{\"title\": \"tipo(escopo): descrição\", \"labels\": [\"label-existente\"]}\n\n")
	builder.WriteString("Regras:\n")
	builder.WriteString("- `title` de uma única linha, não vazio, até 256 caracteres (runas), seguindo a convenção do repositório ")
	builder.WriteString("(leia `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md` e regras de changelog quando existirem).\n")
	builder.WriteString("- Não use o prefixo `aiw:` nem o ID da run no título.\n")
	builder.WriteString("- `labels` deve listar apenas labels existentes no repositório; use `[]` quando nenhum for necessário.\n")
	builder.WriteString("- Nesta chamada o artefato obrigatório é o `pr.json`; isso prevalece sobre a instrução normal de gravar o `pr.md`. ")
	builder.WriteString("Não é necessário gravar nem alterar o `pr.md`.\n")
	builder.WriteString("- Não altere arquivos de código, não faça commit nem push.\n")
	return builder.String()
}

// blockDeliveryPRJSON grava o artefato e o evento de bloqueio antes de qualquer
// commit, push ou criação de PR.
func (p *Pipeline) blockDeliveryPRJSON(run *RunState, failure *deliveryMetadataFailure, needsCommit, needsNewPR, retryAttempted, retryExhausted bool) error {
	reason := failure.Reason
	if reason == "" {
		reason = "invalid"
	}
	blockedPath := p.workArtifact(run, "delivery-pr-json-blocked.md")
	var builder strings.Builder
	builder.WriteString("# Entrega bloqueada por metadado de PR\n\n")
	builder.WriteString("A entrega exige um `.aiw-run/pr.json` válido quando há commit pendente ou PR novo.\n\n")
	fmt.Fprintf(&builder, "Motivo: %s\n", reason)
	if strings.TrimSpace(failure.Detail) != "" {
		fmt.Fprintf(&builder, "Detalhe: %s\n", failure.Detail)
	}
	fmt.Fprintf(&builder, "Artefato pr.json: %s\n", failure.PRJSONPath)
	if failure.PRMDValid || failure.PRMDPath != "" {
		fmt.Fprintf(&builder, "Artefato pr.md: %s (válido com precedência: %v)\n", failure.PRMDPath, failure.PRMDValid)
	}
	fmt.Fprintf(&builder, "Commit pendente: %v\n", needsCommit)
	fmt.Fprintf(&builder, "PR novo pendente: %v\n", needsNewPR)
	fmt.Fprintf(&builder, "Tentativa de regeneração já consumida antes desta passagem: %v\n", retryExhausted)
	fmt.Fprintf(&builder, "Regeneração chamada nesta passagem: %v\n", retryAttempted)
	p.writeWork(run, "delivery-pr-json-blocked.md", builder.String())

	event := map[string]any{
		"pr_json_path":    failure.PRJSONPath,
		"blocked_path":    blockedPath,
		"reason":          reason,
		"needs_commit":    needsCommit,
		"needs_pr":        needsNewPR,
		"retry_attempted": retryAttempted,
		"retry_exhausted": retryExhausted,
	}
	if failure.Detail != "" {
		event["detail"] = failure.Detail
	}
	appendEvent(p.runDir(run), "delivery.pr_json_blocked", event)
	p.save(run, p.runDir(run))
	p.mirror(run)
	return fmt.Errorf("%w: metadado pr.json inválido (%s)", ErrDeliveryPending, reason)
}

// applyPRLabels aplica os labels ao PR recém-criado. Falha nunca bloqueia a
// entrega: vira aviso no log e evento auditável.
func (p *Pipeline) applyPRLabels(ctx context.Context, run *RunState, dir string, labels []string) {
	if run == nil || strings.TrimSpace(run.PRURL) == "" || len(labels) == 0 {
		return
	}
	if err := applyPRLabelsWithGH(ctx, dir, run.PRURL, labels); err != nil {
		p.prLabelsFailed(run, labels, err)
	}
}

func applyPRLabelsWithGH(ctx context.Context, dir, prURL string, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, prLabelsTimeout)
	defer cancel()
	args := make([]string, 0, 3+2*len(labels))
	args = append(args, "pr", "edit", prURL)
	for _, label := range labels {
		args = append(args, "--add-label", label)
	}
	cmd := exec.CommandContext(runCtx, "gh", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("gh pr edit: %s", msg)
	}
	return nil
}

// prLabelsFailed registra a falha não bloqueante da aplicação de labels no log
// e no events.jsonl da run.
func (p *Pipeline) prLabelsFailed(run *RunState, labels []string, err error) {
	if labels == nil {
		labels = []string{}
	}
	if p.Log != nil {
		p.Log.Warn("falha ao aplicar labels do PR",
			"pr_url", run.PRURL, "labels", labels, "error", err)
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	appendEvent(p.runDir(run), "delivery.pr_labels_failed", map[string]any{
		"pr_url": run.PRURL,
		"labels": labels,
		"error":  message,
	})
}
