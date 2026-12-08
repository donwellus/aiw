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

// deliveryCommitSubject devolve exatamente o title quando o artefato é válido;
// senão preserva "aiw: <título> (<run>)".
func deliveryCommitSubject(run *RunState, artifact prJSONArtifact) string {
	if artifact.Valid {
		return artifact.Title
	}
	return fmt.Sprintf("aiw: %s (%s)", run.Task.Title, run.ID)
}

// deliveryPRTitle devolve exatamente o title quando o artefato é válido; senão
// preserva "aiw: <título>".
func deliveryPRTitle(run *RunState, artifact prJSONArtifact) string {
	if artifact.Valid {
		return artifact.Title
	}
	return fmt.Sprintf("aiw: %s", run.Task.Title)
}

// resolvePRJSON lê o artefato do worktree e, quando inválido, registra o
// fallback auditável. A leitura nunca retorna erro para o deliver.
func (p *Pipeline) resolvePRJSON(run *RunState) prJSONArtifact {
	path := p.workArtifact(run, "pr.json")
	artifact, failure := resolvePRJSONFile(path)
	if artifact.Valid {
		return artifact
	}
	if p.Log != nil {
		p.Log.Warn("artefato pr.json inválido; usando o formato padrão de entrega",
			"path", path, "reason", failure.Reason, "detail", failure.Detail)
	}
	meta := map[string]any{"path": path, "reason": failure.Reason}
	if failure.Detail != "" {
		meta["detail"] = failure.Detail
	}
	appendEvent(p.runDir(run), "delivery.pr_json_fallback", meta)
	return artifact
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
