package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

const (
	scopeArchitecturalLabel     = "aiw:architectural"
	scopeEscalateKey            = "SCOPE_ESCALATE"
	scopeEscalateFallbackReason = "subida de classe solicitada sem motivo informado"
	scopeReasonFallback         = "motivo não informado pelo intake"
	scopeSectionMissing         = "Não informado no intake."
)

var errScopeEscalated = errors.New("escopo promovido para ARCHITECTURAL")

// normalizeControlLine remove marcadores de lista markdown do início da linha.
func normalizeControlLine(raw string) string {
	line := strings.TrimSpace(raw)
	for {
		switch {
		case strings.HasPrefix(line, "- "), strings.HasPrefix(line, "* "), strings.HasPrefix(line, "+ "):
			line = strings.TrimSpace(line[2:])
		default:
			return line
		}
	}
}

// controlLineValue lê "CHAVE: valor" de forma tolerante a caixa, listas,
// negrito/código e espaços antes/depois dos dois-pontos.
func controlLineValue(rawLine, key string) (string, bool) {
	line := normalizeControlLine(rawLine)
	for {
		changed := false
		for _, marker := range []string{"**", "__", "`", "*", "_"} {
			if strings.HasPrefix(line, marker) {
				line = strings.TrimSpace(line[len(marker):])
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	if !strings.HasPrefix(strings.ToUpper(line), strings.ToUpper(key)) {
		return "", false
	}
	rest := line[len(key):]
	rest = strings.TrimLeft(rest, " \t")
	for {
		matched := false
		for _, marker := range []string{"**", "__", "`", "*", "_"} {
			if strings.HasPrefix(rest, marker) {
				candidate := strings.TrimLeft(rest[len(marker):], " \t")
				if strings.HasPrefix(candidate, ":") {
					rest = candidate
					matched = true
				}
				break
			}
		}
		if !matched {
			break
		}
	}
	if !strings.HasPrefix(rest, ":") {
		return "", false
	}
	value := strings.TrimSpace(rest[1:])
	value = strings.Trim(value, "*_` ")
	return strings.TrimSpace(value), true
}

// parseScopeEscalate devolve o motivo da primeira linha SCOPE_ESCALATE.
func parseScopeEscalate(text string) (string, bool) {
	for _, rawLine := range strings.Split(text, "\n") {
		value, ok := controlLineValue(rawLine, scopeEscalateKey)
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			value = scopeEscalateFallbackReason
		}
		return value, true
	}
	return "", false
}

func (p *Pipeline) classifyAndPersistScope(run *RunState, trace telemetry.Trace, verdict intakeVerdict, risky []string) {
	mode := p.Cfg.Intake.ScopeModeValue()
	if mode != ScopeModeClassify && mode != ScopeModeShortcut {
		return
	}
	class, reason, origin := classifyIntakeScope(run, verdict, risky)
	scope := &ScopeState{
		Class:  class,
		Reason: reason,
		Origin: origin,
		Mode:   mode,
	}
	if existing := run.Scope; existing != nil && (existing.Class == ScopeArchitectural || existing.Escalated) {
		scope.Class = ScopeArchitectural
		scope.Escalated = existing.Escalated
		if strings.TrimSpace(existing.Reason) != "" {
			scope.Reason = existing.Reason
		}
		if strings.TrimSpace(existing.Origin) != "" {
			scope.Origin = existing.Origin
		}
	}
	run.Scope = scope
	dir := p.runDir(run)
	p.save(run, dir)
	meta := map[string]any{
		"class":  scope.Class,
		"reason": scope.Reason,
		"origin": scope.Origin,
		"mode":   scope.Mode,
	}
	if verdict.Scope != "" {
		meta["scope_raw"] = verdict.Scope
	}
	appendEvent(dir, "scope.classified", meta)
	if trace != nil {
		trace.Event("scope.classified", meta)
	}
}

func classifyIntakeScope(run *RunState, verdict intakeVerdict, risky []string) (class, reason, origin string) {
	if source.HasLabel(run.Task.Labels, scopeArchitecturalLabel) {
		return ScopeArchitectural, fmt.Sprintf("label %s presente na tarefa", scopeArchitecturalLabel), ScopeOriginLabel
	}
	riskHigh := strings.EqualFold(strings.TrimSpace(verdict.Risk), "HIGH")
	if riskHigh || len(risky) > 0 {
		var details []string
		if riskHigh {
			details = append(details, "risco alto (RISK: HIGH)")
		}
		if len(risky) > 0 {
			details = append(details, "labels de risco: "+strings.Join(risky, ", "))
		}
		return ScopeArchitectural, strings.Join(details, "; "), ScopeOriginFallback
	}
	raw := strings.ToUpper(strings.TrimSpace(verdict.Scope))
	switch raw {
	case ScopeBounded, ScopeArchitectural:
		reason = strings.TrimSpace(verdict.ScopeReason)
		if reason == "" {
			reason = scopeReasonFallback
		}
		return raw, reason, ScopeOriginIntake
	case "":
		return ScopeArchitectural, "SCOPE ausente no intake", ScopeOriginFallback
	default:
		return ScopeArchitectural, fmt.Sprintf("SCOPE inválido no intake: %q", raw), ScopeOriginFallback
	}
}

func (p *Pipeline) runRequirementsStage(ctx context.Context, run *RunState, trace telemetry.Trace, budget float64, opts Options) error {
	if !ScopeShortcutActive(run) {
		return p.runValidatedStage(ctx, run, trace, "requirements", "spec.md", "spec-validator", "spec", budget, opts)
	}
	if err := p.prepareRequirementsAttachments(ctx, run); err != nil {
		return err
	}
	content := buildBoundedSpec(run, p.readWork(run, "intake.md"))
	p.writeWork(run, "spec.md", content)
	p.mirror(run)
	dir := p.runDir(run)
	meta := map[string]any{
		"class":  ScopeBounded,
		"origin": run.Scope.Origin,
		"mode":   ScopeModeShortcut,
		"stage":  "requirements",
		"reason": run.Scope.Reason,
	}
	appendEvent(dir, "scope.shortcut", meta)
	if trace != nil {
		trace.Event("scope.shortcut", meta)
	}
	p.save(run, dir)
	return p.gate(ctx, run, "spec", trace, opts.AutoApprove)
}

func buildBoundedSpec(run *RunState, intakeText string) string {
	verdict := parseIntake(intakeText)
	summary := extractIntakeSection(intakeText, func(heading string) bool {
		return strings.Contains(heading, "resumo")
	})
	scopeBody := extractIntakeSection(intakeText, func(heading string) bool {
		return strings.Contains(heading, "escopo") && !strings.Contains(heading, "fora")
	})
	outOfScope := extractIntakeSection(intakeText, func(heading string) bool {
		return strings.Contains(heading, "fora") && strings.Contains(heading, "escopo")
	})
	if strings.TrimSpace(summary) == "" {
		summary = scopeSectionMissing
	}
	if strings.TrimSpace(scopeBody) == "" {
		scopeBody = scopeSectionMissing
	}
	if strings.TrimSpace(outOfScope) == "" {
		outOfScope = scopeSectionMissing
	}

	var criteria []string
	seen := map[string]bool{}
	for _, item := range append(append([]string(nil), verdict.Acceptance...), run.Task.Acceptance...) {
		item = strings.Join(strings.Fields(strings.TrimSpace(item)), " ")
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		criteria = append(criteria, item)
	}

	var questions []string
	for _, item := range verdict.Questions {
		item = strings.Join(strings.Fields(strings.TrimSpace(item)), " ")
		if item == "" {
			continue
		}
		questions = append(questions, item)
	}

	var builder strings.Builder
	builder.WriteString("# Especificação — ")
	builder.WriteString(strings.TrimSpace(run.Task.Title))
	builder.WriteString("\n\n")
	builder.WriteString("> Especificação derivada do intake no atalho BOUNDED (sem chamada de engine de requirements e sem spec-validator).\n\n")
	fmt.Fprintf(&builder, "## Contexto\n\n%s\n\n", strings.TrimSpace(summary))
	fmt.Fprintf(&builder, "## Objetivo\n\n%s\n\n", strings.TrimSpace(run.Task.Title))
	fmt.Fprintf(&builder, "## Escopo\n\n%s\n\n", strings.TrimSpace(scopeBody))
	fmt.Fprintf(&builder, "## Fora de escopo\n\n%s\n\n", strings.TrimSpace(outOfScope))
	builder.WriteString("## Critérios de aceite verificáveis\n\n")
	if len(criteria) == 0 {
		fmt.Fprintf(&builder, "%s\n\n", scopeSectionMissing)
	} else {
		for _, item := range criteria {
			fmt.Fprintf(&builder, "- %s\n", item)
		}
		builder.WriteString("\n")
	}
	builder.WriteString("## Perguntas abertas\n\n")
	if len(questions) == 0 {
		builder.WriteString("Nenhuma.\n")
	} else {
		for _, item := range questions {
			fmt.Fprintf(&builder, "- %s\n", item)
		}
	}
	return builder.String()
}

func extractIntakeSection(text string, match func(string) bool) string {
	lines := strings.Split(text, "\n")
	var out []string
	capturing := false
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "#") {
			if capturing {
				break
			}
			heading := strings.ToLower(strings.TrimSpace(strings.TrimLeft(trimmed, "#")))
			if match(heading) {
				capturing = true
			}
			continue
		}
		if capturing {
			out = append(out, raw)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (p *Pipeline) escalateScope(run *RunState, trace telemetry.Trace, reason, origin, stage string) {
	if !ScopeShortcutActive(run) {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = scopeEscalateFallbackReason
	}
	from := run.Scope.Class
	run.Scope.Class = ScopeArchitectural
	run.Scope.Reason = reason
	run.Scope.Origin = origin
	run.Scope.Escalated = true
	dir := p.runDir(run)
	meta := map[string]any{
		"from":   from,
		"to":     ScopeArchitectural,
		"reason": reason,
		"origin": origin,
		"stage":  stage,
	}
	appendEvent(dir, "scope.escalated", meta)
	if trace != nil {
		trace.Event("scope.escalated", meta)
	}
	for _, name := range []string{"spec.md", "spec-review.md", "plan.md", "plan-review.md"} {
		_ = os.Remove(filepath.Join(run.Worktree, ".aiw-run", name))
		_ = os.Remove(filepath.Join(dir, name))
		if run.Artifacts != nil {
			delete(run.Artifacts, name)
		}
	}
	for _, name := range []string{"requirements", "architect"} {
		if st := run.stage(name); st != nil {
			st.Status = "pending"
			st.Error = ""
			st.Rounds = 0
			st.CostUSD = 0
			st.StartedAt = time.Time{}
			st.EndedAt = time.Time{}
		}
	}
	run.Stage = "requirements"
	if run.Gates == nil {
		run.Gates = map[string]string{}
	}
	run.Gates["spec"] = "pending"
	run.Gates["plan"] = "pending"
	p.save(run, dir)
}
