package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Fake struct {
	name string
}

func NewFake(name string) *Fake {
	return &Fake{name: name}
}

func (f *Fake) Name() string {
	return f.name
}

func fakeError(err error, exitCode int, stderr string, artifacts ...string) (Result, error) {
	if stderr == "" && err != nil {
		stderr = err.Error()
	}
	if artifacts == nil {
		artifacts = []string{}
	}
	return Result{ExitCode: exitCode, Stderr: stderr, ArtifactPaths: artifacts}, err
}

func (f *Fake) Run(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return fakeError(err, -1, err.Error())
	}
	switch req.Stage {
	case "intake":
		lowerPrompt := strings.ToLower(req.Prompt)
		if strings.Contains(lowerPrompt, "needs-input") {
			return Result{Output: `# Intake (fake)

## Critérios de aceite

- Ainda não definidos.

## Perguntas abertas

- Qual é o comportamento esperado?

## Decisão

DECISION: NEEDS_INPUT
RISK: MEDIUM
`}, nil
		}
		scopeLines := ""
		if strings.Contains(lowerPrompt, "scope-bounded") {
			scopeLines = "SCOPE: BOUNDED\nSCOPE_REASON: fluxo existente em internal/pipeline/pipeline.go\n"
		} else if strings.Contains(lowerPrompt, "scope-architectural") {
			scopeLines = "SCOPE: ARCHITECTURAL\nSCOPE_REASON: mudança estrutural no fluxo\n"
		} else if strings.Contains(lowerPrompt, "scope-invalid") {
			scopeLines = "SCOPE: TALVEZ\nSCOPE_REASON: valor fora do contrato\n"
		}
		return Result{Output: `# Intake (fake)

## Resumo

Tarefa pronta para implementação.

## Escopo

Ajuste incremental no fluxo existente de intake.

## Fora de escopo

Refatorações amplas.

## Critérios de aceite

- O pipeline executa e produz o artefato esperado.

## Perguntas abertas

## Decisão

DECISION: READY
RISK: LOW
` + scopeLines}, nil
	case "eval-judge":
		return Result{Output: "SCORE: 9\n"}, nil
	case "spec-validator":
		if strings.Contains(strings.ToLower(req.Prompt), "validator-rejects") {
			return Result{Output: "DECISION: REJECTED\nBLOCKING: falta critério verificável\n"}, nil
		}
		return Result{Output: "DECISION: APPROVED\n"}, nil
	case "plan-validator":
		lowerPrompt := strings.ToLower(req.Prompt)
		if strings.Contains(lowerPrompt, "validator-splits") {
			return Result{Output: `DECISION: SPLIT
ESTIMATE: 1800
BLOCKING: estimativa de 1800 linhas adicionadas sem testes excede o limite de 1000
SPLIT:
PART P1: Base do recurso
  ESCOPO: Implementar a base do recurso
PART P2: Integração
  ESCOPO: Integrar a base ao fluxo
  DEPENDS_ON: P1
`}, nil
		}
		if strings.Contains(strings.ToLower(req.Prompt), "scope-escalate-validator") {
			return Result{Output: "DECISION: APPROVED\nSCOPE_ESCALATE: complexidade estrutural detectada pelo validador\n"}, nil
		}
		return Result{Output: "DECISION: APPROVED\n"}, nil
	case "requirements":
		return Result{Output: "# Spec (fake)\n\n## Contexto\n\nGerado pelo engine fake para validar o pipeline.\n\n## Critérios de aceite\n\n- Pipeline executa todos os estágios.\n"}, nil
	case "architect":
		if strings.Contains(strings.ToLower(req.Prompt), "scope-escalate-plan") {
			return Result{Output: "# Plano (fake)\n\n1. Ajuste incremental no fluxo existente.\n\nSCOPE_ESCALATE: complexidade estrutural escondida no plano\n"}, nil
		}
		return Result{Output: "# Plano (fake)\n\n1. Criar arquivo de demonstração.\n2. Validar pipeline.\n"}, nil
	case "implement":
		if err := writeFakePRJSONFromEnv(req.Workdir, "AIW_FAKE_PRJSON_IMPLEMENT"); err != nil {
			return fakeError(err, -1, err.Error(), filepath.Join(req.Workdir, ".aiw-run", "pr.json"))
		}
		name := "AIW_FAKE_CHANGE.md"
		if strings.TrimSpace(os.Getenv("AIW_FAKE_UNIQUE")) != "" {
			name = "AIW_FAKE_CHANGE-" + filepath.Base(req.Workdir) + ".md"
		}
		path := filepath.Join(req.Workdir, name)
		content := "# Alteração simulada\n\nO engine fake executou o estágio de implementação.\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fakeError(err, -1, err.Error(), path)
		}
		if preexisting := os.Getenv("AIW_FAKE_PR_PREEXISTING"); preexisting != "" {
			if err := writeFakePRArtifact(req.Workdir, preexisting); err != nil {
				return fakeError(err, -1, err.Error(), filepath.Join(req.Workdir, ".aiw-run", "pr.md"))
			}
		}
		if os.Getenv("AIW_FAKE_PR_PREEXISTING_DIR") != "" {
			prPath := filepath.Join(req.Workdir, ".aiw-run", "pr.md")
			if err := os.MkdirAll(prPath, 0o755); err != nil {
				return fakeError(err, -1, err.Error(), prPath)
			}
		}
		return Result{Output: "implementação simulada criada em " + name + "\n"}, nil
	case "review":
		return Result{Output: "APROVADO\n\nRevisão simulada pelo engine fake.\n"}, nil
	case "external-sync":
		lowerPrompt := strings.ToLower(req.Prompt)
		if strings.Contains(lowerPrompt, "external-sync-conflict") {
			return Result{Output: "DECISION: CONFLICT\nREASON: commits externos contrariam a especificação\nSUMMARY: commits externos desfazem parte da entrega\n"}, nil
		}
		if strings.Contains(lowerPrompt, "external-sync-invalid") {
			return Result{Output: "sem decisão válida\n"}, nil
		}
		return Result{Output: "DECISION: ABSORB\nREASON: compatível com spec/plano\nSUMMARY: commits externos compatíveis com a entrega\n"}, nil
	case "pr":
		if strings.Contains(req.Prompt, "Regeneração obrigatória do pr.json") {
			return fakePRJSONRetry(req.Workdir)
		}
		if os.Getenv("AIW_FAKE_PR_BLOCK_ARTIFACT_DIR") != "" {
			runDir := filepath.Join(req.Workdir, ".aiw-run")
			if err := os.RemoveAll(runDir); err != nil {
				return fakeError(err, -1, err.Error(), runDir)
			}
			if err := os.WriteFile(runDir, []byte("bloqueado\n"), 0o644); err != nil {
				return fakeError(err, -1, err.Error(), runDir)
			}
		}
		if failure := os.Getenv("AIW_FAKE_PR_ERROR"); failure != "" {
			// Emula engine que grava um artefato válido mas termina com erro:
			// o pipeline deve ignorar/remover o arquivo e cair no fallback.
			if raw, configured := os.LookupEnv("AIW_FAKE_PR_META"); configured && raw != "" &&
				raw != "-" && raw != "empty" && !strings.HasPrefix(raw, "stdout:") {
				if err := writeFakePRArtifact(req.Workdir, raw); err != nil {
					return fakeError(err, -1, err.Error(), filepath.Join(req.Workdir, ".aiw-run", "pr.md"))
				}
			}
			switch failure {
			case "canceled":
				return fakeError(context.Canceled, -1, context.Canceled.Error())
			case "deadline":
				return fakeError(context.DeadlineExceeded, -1, context.DeadlineExceeded.Error())
			case "wrapped_canceled":
				err := fmt.Errorf("engine falhou: %w", context.Canceled)
				return fakeError(err, -1, err.Error())
			case "wrapped_deadline":
				err := fmt.Errorf("engine falhou: %w", context.DeadlineExceeded)
				return fakeError(err, -1, err.Error())
			default:
				err := fmt.Errorf("falha simulada do engine pr: %s", failure)
				return fakeError(err, 1, failure)
			}
		}
		raw, configured := os.LookupEnv("AIW_FAKE_PR_META")
		if !configured {
			raw = "title: feat(fake): metadado de PR\n\n## Resumo\n\nMetadado gerado pelo engine fake.\n"
		}
		if raw == "-" {
			return Result{Output: "ok (fake)\n"}, nil
		}
		if raw == "empty" {
			return Result{}, nil
		}
		if strings.HasPrefix(raw, "stdout:") {
			return Result{Output: strings.TrimPrefix(raw, "stdout:")}, nil
		}
		if err := writeFakePRArtifact(req.Workdir, raw); err != nil {
			return fakeError(err, -1, err.Error(), filepath.Join(req.Workdir, ".aiw-run", "pr.md"))
		}
		return Result{Output: "metadado de PR criado\n"}, nil
	case "external-review":
		if strings.Contains(req.Prompt, "force-conflict") {
			return Result{Output: "DECISION: CONFLICT\nREPLY: conflito de escopo\nDETAILS: o pedido muda a spec\n"}, nil
		}
		ids := externalPromptFeedbackIDs(req.Prompt)
		if len(ids) == 0 {
			return Result{Output: "DECISION: NO_ACTION\nREPLY: feedback já atendido\nDETAILS: sem mudança necessária\n"}, nil
		}
		var builder strings.Builder
		builder.WriteString("DECISION: NO_ACTION\nREPLY: feedback já atendido\n")
		for _, id := range ids {
			fmt.Fprintf(&builder, "ITEM_REPLY: %s | DEFENDED | já atendido; sem mudança necessária\n", id)
		}
		builder.WriteString("DETAILS: sem mudança necessária\n")
		return Result{Output: builder.String()}, nil
	default:
		return Result{Output: "ok (fake)\n"}, nil
	}
}

// externalPromptFeedbackIDs extrai os IDs dos cabeçalhos
// `### <id> — ...` do feedback externo enviado ao corretor.
func externalPromptFeedbackIDs(prompt string) []string {
	seen := map[string]bool{}
	ids := make([]string, 0)
	for _, raw := range strings.Split(prompt, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "### ") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "### "))
		if len(fields) == 0 {
			continue
		}
		id := strings.TrimSpace(fields[0])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func writeFakePRArtifact(workdir, raw string) error {
	path := filepath.Join(workdir, ".aiw-run", "pr.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(raw), 0o644)
}

const defaultFakePRJSON = `{"title":"feat(fake): metadado de PR","labels":[]}`

// writeFakePRJSONFromEnv grava o .aiw-run/pr.json simulado. Modos:
// ausente (default do pr), "missing" (não grava), "invalid" (`{`),
// "raw:<json>" e "valid" (JSON válido padrão).
func writeFakePRJSONFromEnv(workdir, envName string) error {
	mode, configured := os.LookupEnv(envName)
	if !configured || mode == "" {
		mode = "valid"
	}
	switch mode {
	case "missing":
		return nil
	case "invalid":
		return writeFakePRJSON(workdir, "{")
	case "valid":
		return writeFakePRJSON(workdir, defaultFakePRJSON)
	default:
		if strings.HasPrefix(mode, "raw:") {
			return writeFakePRJSON(workdir, strings.TrimPrefix(mode, "raw:"))
		}
		return writeFakePRJSON(workdir, mode)
	}
}

func fakePRJSONRetry(workdir string) (Result, error) {
	mode, configured := os.LookupEnv("AIW_FAKE_PRJSON_RETRY")
	if !configured || mode == "" {
		mode = "valid"
	}
	if strings.HasPrefix(mode, "stdout:") {
		return Result{Output: strings.TrimPrefix(mode, "stdout:")}, nil
	}
	if err := writeFakePRJSONFromEnv(workdir, "AIW_FAKE_PRJSON_RETRY"); err != nil {
		return fakeError(err, -1, err.Error(), filepath.Join(workdir, ".aiw-run", "pr.json"))
	}
	return Result{Output: "pr.json regenerado (fake)\n"}, nil
}

func writeFakePRJSON(workdir, raw string) error {
	path := filepath.Join(workdir, ".aiw-run", "pr.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(raw), 0o644)
}
