package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func engineSteps(events []map[string]any) map[string]int {
	steps := map[string]int{}
	for _, event := range events {
		if event["name"] != "engine.call" {
			continue
		}
		step, _ := event["step"].(string)
		steps[step]++
	}
	return steps
}

func scopeEvents(events []map[string]any) []map[string]any {
	var found []map[string]any
	for _, event := range events {
		name, _ := event["name"].(string)
		if strings.HasPrefix(name, "scope.") {
			found = append(found, event)
		}
	}
	return found
}

func runBoundedProject(t *testing.T, mode, gates, description string, mutate func(*config.Config, *source.Task)) (*Result, *RunState, []map[string]any, *config.Config) {
	t.Helper()
	root, cfg, ref, task := setupProject(t, gates)
	cfg.Intake.ScopeMode = mode
	task.Description = description
	if mutate != nil {
		mutate(cfg, task)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatalf("LoadRun: %v", err)
	}
	return res, run, readEvents(t, cfg, res.RunID), cfg
}

func TestParseIntakeScope(t *testing.T) {
	t.Parallel()
	text := `# Intake

## Resumo

Ajuste no fluxo existente.

## Critérios de aceite

- O fluxo funciona.

## Decisão

DECISION: READY
RISK: LOW
SCOPE: BOUNDED
SCOPE_REASON: ajuste em internal/pipeline/pipeline.go
`
	verdict := parseIntake(text)
	if verdict.Decision != "READY" || verdict.Risk != "LOW" {
		t.Fatalf("decisão/risco = %q/%q", verdict.Decision, verdict.Risk)
	}
	if verdict.Scope != "BOUNDED" || verdict.ScopeReason != "ajuste em internal/pipeline/pipeline.go" {
		t.Fatalf("scope = %q reason = %q", verdict.Scope, verdict.ScopeReason)
	}
	if len(verdict.Acceptance) != 1 || !strings.Contains(verdict.Acceptance[0], "fluxo funciona") {
		t.Fatalf("acceptance = %v", verdict.Acceptance)
	}

	tolerant := parseIntake("## Critérios de aceite\n\n- critério\n\n" +
		"DECISION: ready\n" +
		"RISK: low\n" +
		"- **SCOPE:** `architectural`\n" +
		"* __SCOPE_REASON :__ mudança estrutural\n")
	if tolerant.Decision != "READY" || tolerant.Risk != "LOW" {
		t.Fatalf("tolerante decision/risk = %q/%q", tolerant.Decision, tolerant.Risk)
	}
	if tolerant.Scope != "ARCHITECTURAL" || tolerant.ScopeReason != "mudança estrutural" {
		t.Fatalf("tolerante scope = %q reason = %q", tolerant.Scope, tolerant.ScopeReason)
	}

	needsInput := parseIntake("DECISION: NEEDS_INPUT\nRISK: MEDIUM\nSCOPE: ARCHITECTURAL\nSCOPE_REASON: decisão humana\n")
	if needsInput.Decision != "NEEDS_INPUT" || needsInput.Scope != "ARCHITECTURAL" {
		t.Fatalf("needs_input = %+v", needsInput)
	}

	absent := parseIntake("DECISION: READY\nRISK: LOW\n")
	if absent.Scope != "" || absent.ScopeReason != "" {
		t.Fatalf("ausente = %q/%q", absent.Scope, absent.ScopeReason)
	}
	invalid := parseIntake("DECISION: READY\nRISK: LOW\nSCOPE: OUTRO\nSCOPE_REASON: x\n")
	if invalid.Scope != "OUTRO" {
		t.Fatalf("inválido deveria preservar valor bruto normalizado: %q", invalid.Scope)
	}
}

func TestParseScopeEscalateTolerant(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"SCOPE_ESCALATE: mudou arquitetura",
		"- **SCOPE_ESCALATE:** mudou arquitetura",
		"* scope_escalate :   mudou arquitetura",
		"`SCOPE_ESCALATE` : mudou arquitetura",
	} {
		reason, ok := parseScopeEscalate("texto\n" + input + "\n")
		if !ok || reason != "mudou arquitetura" {
			t.Fatalf("%q => (%q, %v)", input, reason, ok)
		}
	}
	reason, ok := parseScopeEscalate("SCOPE_ESCALATE:\n")
	if !ok || reason != scopeEscalateFallbackReason {
		t.Fatalf("motivo vazio => (%q, %v)", reason, ok)
	}
	if _, ok := parseScopeEscalate("SCOPE_ESCALATE sem dois pontos"); ok {
		t.Fatal("linha inválida não deveria casar")
	}
}

func TestParseValidatorDecisionScopeEscalate(t *testing.T) {
	t.Parallel()
	decision := parseValidatorDecision("DECISION: REJECTED\nBLOCKING: falta\nSCOPE_ESCALATE: complexidade\n")
	if !decision.ScopeEscalate || decision.ScopeEscalateReason != "complexidade" {
		t.Fatalf("decisão = %+v", decision)
	}
	if decision.Kind != validatorRejected || len(decision.Blockers) != 1 {
		t.Fatalf("escalada não deveria alterar blockers/kind: %+v", decision)
	}
	approved := parseValidatorDecision("DECISION: APPROVED\n- **SCOPE_ESCALATE:** subir\n")
	if !approved.ScopeEscalate || approved.Kind != validatorApproved {
		t.Fatalf("approved = %+v", approved)
	}
	split := parseValidatorDecision("DECISION: SPLIT\nSCOPE_ESCALATE: subir\nBLOCKING: x\nSPLIT:\nPART P1: a\n  ESCOPO: b\nPART P2: c\n  ESCOPO: d\n")
	if !split.ScopeEscalate || split.Kind != validatorSplit || len(split.Parts) != 2 {
		t.Fatalf("split = %+v", split)
	}
	empty := parseValidatorDecision("DECISION: APPROVED\nSCOPE_ESCALATE:\n")
	if !empty.ScopeEscalate || empty.ScopeEscalateReason != scopeEscalateFallbackReason {
		t.Fatalf("vazio = %+v", empty)
	}
}

func TestClassifyAndPersistScopePrecedence(t *testing.T) {
	t.Parallel()
	_, cfg, _, _ := setupProject(t, "    spec: false\n    plan: false\n")
	cfg.Intake.ScopeMode = config.ScopeModeShortcut
	p := New(cfg)
	cases := []struct {
		name       string
		verdict    intakeVerdict
		labels     []string
		risky      []string
		wantClass  string
		wantOrigin string
		wantReason string
	}{
		{
			name:       "label vence bounded",
			verdict:    intakeVerdict{Scope: "BOUNDED", ScopeReason: "x"},
			labels:     []string{"AIW:ARCHITECTURAL"},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginLabel,
			wantReason: "aiw:architectural",
		},
		{
			name:       "risco alto",
			verdict:    intakeVerdict{Risk: "HIGH", Scope: "BOUNDED", ScopeReason: "x"},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginFallback,
			wantReason: "RISK: HIGH",
		},
		{
			name:       "risk labels",
			verdict:    intakeVerdict{Scope: "BOUNDED", ScopeReason: "x"},
			risky:      []string{"security"},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginFallback,
			wantReason: "security",
		},
		{
			name:       "scope ausente",
			verdict:    intakeVerdict{},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginFallback,
			wantReason: "ausente",
		},
		{
			name:       "scope inválido",
			verdict:    intakeVerdict{Scope: "TALVEZ"},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginFallback,
			wantReason: "inválido",
		},
		{
			name:       "architectural do intake",
			verdict:    intakeVerdict{Scope: "ARCHITECTURAL", ScopeReason: "mudança estrutural"},
			wantClass:  ScopeArchitectural,
			wantOrigin: ScopeOriginIntake,
			wantReason: "mudança estrutural",
		},
		{
			name:       "bounded sem motivo",
			verdict:    intakeVerdict{Scope: "BOUNDED"},
			wantClass:  ScopeBounded,
			wantOrigin: ScopeOriginIntake,
			wantReason: scopeReasonFallback,
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := &RunState{
				ID:        "run-classify-" + string(rune('a'+i)),
				Task:      source.Task{Labels: tc.labels},
				Status:    "running",
				Stages:    []StageState{{Name: "requirements", Status: "pending"}},
				Gates:     map[string]string{},
				Artifacts: map[string]string{},
			}
			p.classifyAndPersistScope(run, nil, tc.verdict, tc.risky)
			if run.Scope == nil {
				t.Fatal("scope não persistido")
			}
			if run.Scope.Class != tc.wantClass || run.Scope.Origin != tc.wantOrigin || run.Scope.Mode != ScopeModeShortcut {
				t.Fatalf("scope = %+v", run.Scope)
			}
			if !strings.Contains(run.Scope.Reason, tc.wantReason) {
				t.Fatalf("reason = %q; esperado conter %q", run.Scope.Reason, tc.wantReason)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatalf("LoadRun: %v", err)
			}
			if loaded.Scope == nil || loaded.Scope.Class != tc.wantClass {
				t.Fatalf("scope não persistido em run.json: %+v", loaded.Scope)
			}
			events := readEvents(t, cfg, run.ID)
			classified := eventsNamed(events, "scope.classified")
			if len(classified) != 1 {
				t.Fatalf("scope.classified = %d", len(classified))
			}
			if classified[0]["class"] != tc.wantClass || classified[0]["origin"] != tc.wantOrigin || classified[0]["mode"] != ScopeModeShortcut {
				t.Fatalf("evento = %+v", classified[0])
			}
		})
	}
}

func TestShortcutBoundedSkipsSpecEngineAndValidator(t *testing.T) {
	t.Parallel()
	gates := "    spec: auto\n    plan: auto\n"
	desc := "scope-bounded Implemente algo simples para validar o pipeline."
	res, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, gates, desc, nil)
	if run.Scope == nil || run.Scope.Class != ScopeBounded || run.Scope.Origin != ScopeOriginIntake || run.Scope.Mode != ScopeModeShortcut {
		t.Fatalf("scope = %+v", run.Scope)
	}
	if !strings.Contains(run.Scope.Reason, "internal/pipeline/pipeline.go") {
		t.Fatalf("reason = %q", run.Scope.Reason)
	}
	steps := engineSteps(events)
	if steps["requirements"] != 0 || steps["spec-validator"] != 0 {
		t.Fatalf("atalho chamou requirements/spec-validator: %v", steps)
	}
	if steps["architect"] != 1 || steps["plan-validator"] != 1 {
		t.Fatalf("architect/plan-validator = %v", steps)
	}
	specPath := filepath.Join(res.Worktree, ".aiw-run", "spec.md")
	spec, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("spec.md no worktree: %v", err)
	}
	for _, want := range []string{"derivada do intake no atalho BOUNDED", "Ajuste incremental no fluxo existente de intake", "O pipeline executa e produz o artefato esperado"} {
		if !strings.Contains(string(spec), want) {
			t.Fatalf("spec.md sem %q:\n%s", want, spec)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Artifacts["spec.md"])); err != nil {
		t.Fatalf("spec.md espelhado ausente: %v", err)
	}
	if got := len(eventsNamed(events, "scope.classified")); got != 1 {
		t.Fatalf("scope.classified = %d", got)
	}
	shortcut := eventsNamed(events, "scope.shortcut")
	if len(shortcut) != 1 || shortcut[0]["class"] != ScopeBounded || shortcut[0]["mode"] != ScopeModeShortcut || shortcut[0]["stage"] != "requirements" {
		t.Fatalf("scope.shortcut = %+v", shortcut)
	}
	if st := run.stage("requirements"); st == nil || st.Status != "done" || st.CostUSD != 0 {
		t.Fatalf("estágio requirements = %+v", st)
	}

	_, _, offEvents, _ := runBoundedProject(t, config.ScopeModeOff, gates, desc, nil)
	offSteps := engineSteps(offEvents)
	shortcutTotal, offTotal := 0, 0
	for _, count := range steps {
		shortcutTotal += count
	}
	for _, count := range offSteps {
		offTotal += count
	}
	if offSteps["requirements"] != 1 || offSteps["spec-validator"] != 1 {
		t.Fatalf("modo off não executou requirements/spec-validator: %v", offSteps)
	}
	if offTotal-shortcutTotal != 2 {
		t.Fatalf("atalho deveria economizar 2 chamadas: off=%v shortcut=%v", offSteps, steps)
	}
}

func TestClassifyAndOffModes(t *testing.T) {
	t.Parallel()
	gates := "    spec: auto\n    plan: auto\n"
	desc := "scope-bounded Implemente algo simples para validar o pipeline."

	_, classifyRun, classifyEvents, _ := runBoundedProject(t, config.ScopeModeClassify, gates, desc, nil)
	if classifyRun.Scope == nil || classifyRun.Scope.Class != ScopeBounded || classifyRun.Scope.Mode != ScopeModeClassify {
		t.Fatalf("classify scope = %+v", classifyRun.Scope)
	}
	if got := len(eventsNamed(classifyEvents, "scope.classified")); got != 1 {
		t.Fatalf("scope.classified = %d", got)
	}
	if got := len(eventsNamed(classifyEvents, "scope.shortcut")); got != 0 {
		t.Fatalf("classify não deveria emitir scope.shortcut: %d", got)
	}
	classifySteps := engineSteps(classifyEvents)
	if classifySteps["requirements"] != 1 || classifySteps["spec-validator"] != 1 {
		t.Fatalf("classify não manteve o caminho completo: %v", classifySteps)
	}

	_, offRun, offEvents, _ := runBoundedProject(t, config.ScopeModeOff, gates, desc, nil)
	if offRun.Scope != nil {
		t.Fatalf("off persistiu scope: %+v", offRun.Scope)
	}
	if got := len(scopeEvents(offEvents)); got != 0 {
		t.Fatalf("off emitiu eventos scope.*: %+v", scopeEvents(offEvents))
	}
	offSteps := engineSteps(offEvents)
	if offSteps["requirements"] != 1 || offSteps["spec-validator"] != 1 || offSteps["architect"] != 1 || offSteps["plan-validator"] != 1 {
		t.Fatalf("off mudou sequência: %v", offSteps)
	}
}

func TestScopeFallbacksRunFullPath(t *testing.T) {
	t.Parallel()
	gates := "    spec: auto\n    plan: auto\n"
	t.Run("scope ausente", func(t *testing.T) {
		_, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, gates, "Implemente algo simples para validar o pipeline.", nil)
		if run.Scope == nil || run.Scope.Class != ScopeArchitectural || run.Scope.Origin != ScopeOriginFallback {
			t.Fatalf("scope = %+v", run.Scope)
		}
		if len(eventsNamed(events, "scope.shortcut")) != 0 {
			t.Fatal("fallback não deveria usar atalho")
		}
		if steps := engineSteps(events); steps["requirements"] != 1 || steps["spec-validator"] != 1 {
			t.Fatalf("fallback deveria rodar caminho completo: %v", steps)
		}
	})
	t.Run("label architectural", func(t *testing.T) {
		_, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, gates, "scope-bounded Implemente algo simples para validar o pipeline.", func(_ *config.Config, task *source.Task) {
			task.Labels = append(task.Labels, "aiw:architectural")
		})
		if run.Scope == nil || run.Scope.Class != ScopeArchitectural || run.Scope.Origin != ScopeOriginLabel {
			t.Fatalf("scope = %+v", run.Scope)
		}
		if len(eventsNamed(events, "scope.shortcut")) != 0 {
			t.Fatal("label architectural não deveria usar atalho")
		}
		if steps := engineSteps(events); steps["requirements"] != 1 || steps["spec-validator"] != 1 {
			t.Fatalf("caminho completo esperado: %v", steps)
		}
	})
	t.Run("risco alto por label", func(t *testing.T) {
		_, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, gates, "scope-bounded Implemente algo simples para validar o pipeline.", func(_ *config.Config, task *source.Task) {
			task.Labels = append(task.Labels, "risk:high")
		})
		if run.Scope == nil || run.Scope.Class != ScopeArchitectural || run.Scope.Origin != ScopeOriginFallback {
			t.Fatalf("scope = %+v", run.Scope)
		}
		if steps := engineSteps(events); steps["requirements"] != 1 || steps["spec-validator"] != 1 {
			t.Fatalf("caminho completo esperado: %v", steps)
		}
	})
}

func TestShortcutPreservesAttachmentBlocking(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Intake.ScopeMode = config.ScopeModeShortcut
	task.Description = "scope-bounded Siga o wireframe da tela."
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("erro = %v; esperado ErrNeedsInput", err)
	}
	if res == nil || res.RunID == "" {
		t.Fatalf("resultado = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "needs_input" {
		t.Fatalf("status = %q", run.Status)
	}
	if run.Scope == nil || run.Scope.Class != ScopeBounded || run.Scope.Mode != ScopeModeShortcut {
		t.Fatalf("scope = %+v", run.Scope)
	}
	events := readEvents(t, cfg, res.RunID)
	st := engineSteps(events)
	if st["requirements"] != 0 || st["spec-validator"] != 0 || st["plan-validator"] != 0 {
		t.Fatalf("bloqueio de anexo não deveria chamar engine de spec/plano: %v", st)
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", "spec.md")); !os.IsNotExist(err) {
		t.Fatalf("spec.md não deveria existir: %v", err)
	}
	for _, name := range []string{"requirements-blockers.md", "questions.md"} {
		if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", name)); err != nil {
			t.Fatalf("%s ausente: %v", name, err)
		}
	}
}

func TestShortcutEscalatesFromPlan(t *testing.T) {
	t.Parallel()
	t.Run("plano", func(t *testing.T) {
		res, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, "    spec: auto\n    plan: auto\n", "scope-bounded Implemente algo simples para validar o pipeline.", func(c *config.Config, task *source.Task) {
			c.Defaults.MaxGateRounds = 1
			task.Title += " scope-escalate-plan"
		})
		if run.Scope == nil || run.Scope.Class != ScopeArchitectural || !run.Scope.Escalated || run.Scope.Origin != ScopeOriginPlan {
			t.Fatalf("scope = %+v", run.Scope)
		}
		escalated := eventsNamed(events, "scope.escalated")
		if len(escalated) != 1 {
			t.Fatalf("scope.escalated = %d: %+v", len(escalated), escalated)
		}
		if escalated[0]["from"] != ScopeBounded || escalated[0]["to"] != ScopeArchitectural || escalated[0]["origin"] != ScopeOriginPlan || escalated[0]["stage"] != "architect" {
			t.Fatalf("evento = %+v", escalated[0])
		}
		steps := engineSteps(events)
		if steps["requirements"] < 1 || steps["spec-validator"] < 1 || steps["architect"] < 2 || steps["plan-validator"] < 1 {
			t.Fatalf("subida deveria refazer requirements/architect: %v", steps)
		}
		if got := len(eventsNamed(events, "validation.rejected")); got != 0 {
			t.Fatalf("rodada de subida não deveria contar validation.rejected: %d", got)
		}
		spec, err := os.ReadFile(filepath.Join(res.Worktree, ".aiw-run", "spec.md"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(spec), "derivada do intake no atalho BOUNDED") || !strings.Contains(string(spec), "# Spec (fake)") {
			t.Fatalf("spec final não deveria ser a do atalho:\n%s", spec)
		}
	})
	t.Run("validador", func(t *testing.T) {
		_, run, events, _ := runBoundedProject(t, config.ScopeModeShortcut, "    spec: auto\n    plan: auto\n", "scope-bounded Implemente algo simples para validar o pipeline.", func(c *config.Config, task *source.Task) {
			c.Defaults.MaxGateRounds = 1
			task.Title += " scope-escalate-validator"
		})
		if run.Scope == nil || run.Scope.Class != ScopeArchitectural || !run.Scope.Escalated || run.Scope.Origin != ScopeOriginPlanValidator {
			t.Fatalf("scope = %+v", run.Scope)
		}
		escalated := eventsNamed(events, "scope.escalated")
		if len(escalated) != 1 || escalated[0]["origin"] != ScopeOriginPlanValidator {
			t.Fatalf("scope.escalated = %+v", escalated)
		}
		steps := engineSteps(events)
		if steps["requirements"] < 1 || steps["spec-validator"] < 1 || steps["architect"] < 2 || steps["plan-validator"] < 2 {
			t.Fatalf("subida pelo validador deveria refazer tudo: %v", steps)
		}
		if got := len(eventsNamed(events, "validation.rejected")); got != 0 {
			t.Fatalf("validation.rejected = %d", got)
		}
	})
}

func TestShortcutResumeAfterClassificationDoesNotRerunIntake(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	cfg.Intake.ScopeMode = config.ScopeModeShortcut
	task.Description = "scope-bounded Implemente algo simples para validar o pipeline."
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if err == nil || !strings.Contains(err.Error(), "pausada") {
		t.Fatalf("esperava pausa no gate spec: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", "spec.md")); err != nil {
		t.Fatalf("spec.md deveria existir no atalho: %v", err)
	}
	before := engineSteps(readEvents(t, cfg, res.RunID))
	if before["intake"] != 1 || before["requirements"] != 0 {
		t.Fatalf("antes do resume: %v", before)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status = %q", resumed.Status)
	}
	after := engineSteps(readEvents(t, cfg, res.RunID))
	if after["intake"] != 1 {
		t.Fatalf("resume reexecutou intake: %v", after)
	}
	if after["requirements"] != 0 || after["spec-validator"] != 0 {
		t.Fatalf("resume saiu do atalho: %v", after)
	}
}

func TestResumeAfterEscalationPersistedRunsFullPath(t *testing.T) {
	t.Setenv("AIW_NONINTERACTIVE", "1")
	root, cfg, ref, task := setupProject(t, "    spec: true\n    plan: auto\n")
	cfg.Intake.ScopeMode = config.ScopeModeShortcut
	task.Description = "scope-bounded Implemente algo simples para validar o pipeline."
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{})
	if err == nil || !strings.Contains(err.Error(), "pausada") {
		t.Fatalf("esperava pausa no gate spec: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	// Simula crash logo após persistir a subida, com requirements/architect pendentes.
	run.Scope.Class = ScopeArchitectural
	run.Scope.Escalated = true
	run.Scope.Origin = ScopeOriginPlan
	run.Scope.Reason = "subida persistida"
	run.Stage = "requirements"
	for _, name := range []string{"requirements", "architect"} {
		if st := run.stage(name); st != nil {
			st.Status = "pending"
			st.Error = ""
			st.Rounds = 0
			st.CostUSD = 0
		}
	}
	run.Gates["spec"] = "pending"
	run.Gates["plan"] = "pending"
	for _, name := range []string{"spec.md", "spec-review.md", "plan.md", "plan-review.md"} {
		_ = os.Remove(filepath.Join(run.Worktree, ".aiw-run", name))
		_ = os.Remove(filepath.Join(cfg.RunsDir(), run.ID, name))
		delete(run.Artifacts, name)
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	resumed, err := p2.Resume(context.Background(), res.RunID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != "succeeded" {
		t.Fatalf("status = %q", resumed.Status)
	}
	after := engineSteps(readEvents(t, cfg, res.RunID))
	if after["requirements"] != 1 || after["spec-validator"] != 1 {
		t.Fatalf("resume deveria rodar requirements completo: %v", after)
	}
	spec, err := os.ReadFile(filepath.Join(res.Worktree, ".aiw-run", "spec.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spec), "derivada do intake no atalho BOUNDED") {
		t.Fatalf("resume mantinha spec do atalho:\n%s", spec)
	}
	if _, err := os.Stat(filepath.Join(res.Worktree, ".aiw-run", "spec-review.md")); err != nil {
		t.Fatalf("spec-review.md deveria existir após caminho completo: %v", err)
	}
}

func TestLoadRunWithoutScopeKeepsLegacyPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "run.json")
	raw := `{"id":"legacy","task":{"external_id":"1"},"source":"folder","status":"paused","stage":"requirements","stages":[],"gates":{},"artifacts":{}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := loadRun(path)
	if err != nil {
		t.Fatalf("loadRun: %v", err)
	}
	if run.Scope != nil {
		t.Fatalf("scope legado = %+v", run.Scope)
	}
	if ScopeShortcutActive(run) {
		t.Fatal("run legado não pode usar atalho")
	}
}
