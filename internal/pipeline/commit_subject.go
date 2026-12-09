package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// commitSubjectMaxRunes é o limite estrutural do assunto de commit devolvido
// pelo corretor em `COMMIT:`. Não valida gramática de Conventional Commits:
// tipo, escopo, idioma e changelog são regras do repositório.
const commitSubjectMaxRunes = 72

const aiwCommitPrefix = "aiw:"

// commitSubjectFailure descreve por que um assunto de commit foi rejeitado.
// Reason é um token estável para eventos/artefatos:
// missing|empty|multiline|too_long|aiw_prefix.
type commitSubjectFailure struct {
	Reason string
	Detail string
}

func (f commitSubjectFailure) ok() bool { return f.Reason == "" }

// hasAIWPrefix informa se o valor começa, após remover espaços nas pontas, com
// o prefixo `aiw:` em qualquer combinação de maiúsculas/minúsculas.
func hasAIWPrefix(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.HasPrefix(value, aiwCommitPrefix)
}

// normalizeCommitSubject valida e normaliza o valor de uma linha `COMMIT:`.
// A comparação de tamanho é em runas Unicode, não bytes.
func normalizeCommitSubject(raw string) (string, commitSubjectFailure) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", commitSubjectFailure{Reason: "empty", Detail: "COMMIT: vazio"}
	}
	if strings.ContainsAny(value, "\n\r\x00") {
		return "", commitSubjectFailure{Reason: "multiline", Detail: "COMMIT: deve ter uma única linha e não pode conter NUL"}
	}
	if count := utf8.RuneCountInString(value); count > commitSubjectMaxRunes {
		return "", commitSubjectFailure{
			Reason: "too_long",
			Detail: fmt.Sprintf("COMMIT: com %d runas; limite %d", count, commitSubjectMaxRunes),
		}
	}
	if hasAIWPrefix(value) {
		return "", commitSubjectFailure{Reason: "aiw_prefix", Detail: "COMMIT: não pode começar com aiw:"}
	}
	return value, commitSubjectFailure{}
}

// validateDeliveryTitle é a guarda final de títulos usados em commit/PR. O
// limite de 256 runas é aplicado pelos validadores de pr.md/pr.json; aqui
// garantimos apenas uma linha, não vazio e ausência do prefixo aiw:.
func validateDeliveryTitle(value string) (string, error) {
	title := strings.TrimSpace(value)
	if title == "" {
		return "", errors.New("título vazio")
	}
	if strings.ContainsAny(title, "\n\r\x00") {
		return "", errors.New("título deve ter uma única linha e não pode conter NUL")
	}
	if hasAIWPrefix(title) {
		return "", errors.New("título não pode começar com aiw:")
	}
	return title, nil
}

// commitSubjectRetryInstruction monta o bloco adicional enviado ao corretor na
// única nova tentativa quando `COMMIT:` está ausente ou inválido.
func commitSubjectRetryInstruction(failure commitSubjectFailure) string {
	reason := failure.Reason
	detail := failure.Detail
	if reason == "" {
		reason = "invalid"
	}
	var builder strings.Builder
	builder.WriteString("\n\n## Correção obrigatória da resposta\n\n")
	builder.WriteString("A resposta anterior não pôde ser usada porque o assunto do commit era inválido.\n")
	fmt.Fprintf(&builder, "Motivo: %s", reason)
	if strings.TrimSpace(detail) != "" {
		fmt.Fprintf(&builder, " (%s)", detail)
	}
	builder.WriteString("\n\n")
	builder.WriteString("Refaça a resposta completa mantendo a mesma decisão e incluindo uma linha:\n")
	builder.WriteString("COMMIT: <assunto do commit>\n\n")
	builder.WriteString("Regras do assunto: uma única linha, não vazio, no máximo 72 caracteres (runas), ")
	builder.WriteString("sem começar com `aiw:` e sem o ID da run. Siga a convenção e o idioma do repositório ")
	builder.WriteString("(leia `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md` e regras de changelog quando existirem).\n")
	return builder.String()
}
