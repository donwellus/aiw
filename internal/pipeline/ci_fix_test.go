package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestParseCIVerdict(t *testing.T) {
	t.Parallel()
	verdict := parseCIVerdict("DECISION: FIX_TEST\nDETAILS:\nO golden usa markup antigo.\n- arquivo: golden.spec.ts\n")
	if verdict.Decision != "FIX_TEST" {
		t.Fatalf("decision = %q", verdict.Decision)
	}
	if !strings.Contains(verdict.Details, "golden.spec.ts") {
		t.Fatalf("details = %q", verdict.Details)
	}
}

func TestParseCIVerdictCommit(t *testing.T) {
	t.Parallel()
	verdict := parseCIVerdict(strings.Join([]string{
		"DECISION: FIX_CODE",
		"commit: fix(ci): primeiro",
		"DETAILS:",
		"COMMIT: não entra nos detalhes",
		"COMMIT: fix(ci): último",
	}, "\n"))
	if !verdict.CommitPresent || verdict.Commit != "fix(ci): último" {
		t.Fatalf("verdict = %+v; esperado a última linha COMMIT", verdict)
	}
	if verdict.Decision != "FIX_CODE" {
		t.Fatalf("decision = %q", verdict.Decision)
	}
	if got := parseCIVerdict("DECISION: RETRY_CI\nDETAILS: x\n"); got.CommitPresent {
		t.Fatalf("COMMIT inexistente não deveria ser marcado: %+v", got)
	}
}

func TestCIVerdictCommitInsideDetails(t *testing.T) {
	t.Parallel()
	verdict := parseCIVerdict("DECISION: FIX_CODE\nDETAILS:\nCOMMIT: fix(ci): capturado\nresto\n")
	if !verdict.CommitPresent || verdict.Commit != "fix(ci): capturado" {
		t.Fatalf("verdict = %+v; COMMIT dentro de DETAILS deveria ser capturado", verdict)
	}
	if strings.Contains(verdict.Details, "COMMIT:") {
		t.Fatalf("Details = %q; COMMIT não deveria entrar no texto de detalhes", verdict.Details)
	}
}

func TestValidateCIFixFiles(t *testing.T) {
	t.Parallel()
	if _, err := validateCIFixFiles("FIX_TEST", []string{"apps/e2e/e2e/golden.spec.ts", "apps/reader/e2e/offline.spec.ts"}, nil); err != nil {
		t.Fatalf("testes deveriam ser permitidos: %v", err)
	}
	if _, err := validateCIFixFiles("FIX_TEST", []string{"apps/reader/src/features/sheet/index.tsx"}, nil); err == nil {
		t.Fatal("FIX_TEST não deveria alterar source")
	}
	if _, err := validateCIFixFiles("FIX_CODE", []string{".github/workflows/ci.yml"}, nil); err == nil {
		t.Fatal("workflow deveria ser proibido")
	}
}

func TestValidateCIFixFilesAllowlist(t *testing.T) {
	t.Parallel()
	allowlist := []string{"internal/engine/fake.go", "scripts/smoke.sh"}
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"internal/engine/fake.go", "scripts/smoke.sh"}, allowlist)
	if err != nil {
		t.Fatalf("arquivos da allowlist deveriam ser permitidos: %v", err)
	}
	if len(allowlisted) != 2 || allowlisted[0] != "internal/engine/fake.go" || allowlisted[1] != "scripts/smoke.sh" {
		t.Fatalf("allowlisted = %v", allowlisted)
	}
}

func TestValidateCIFixFilesAllowlistStrictDefault(t *testing.T) {
	t.Parallel()
	files := []string{"internal/engine/fake.go", "scripts/smoke.sh"}
	for _, allowlist := range [][]string{nil, {}} {
		_, err := validateCIFixFiles("FIX_TEST", files, allowlist)
		if err == nil {
			t.Fatalf("allowlist %v: esperava rejeição", allowlist)
		}
		if !strings.Contains(err.Error(), "FIX_TEST só pode alterar testes/fixtures") {
			t.Fatalf("mensagem inesperada: %v", err)
		}
	}
}

func TestValidateCIFixFilesAllowlistDoesNotOpenProduction(t *testing.T) {
	t.Parallel()
	allowlist := []string{"internal/engine/fake.go", "scripts/smoke.sh"}
	_, err := validateCIFixFiles("FIX_TEST", []string{"internal/pipeline/ci_fix.go"}, allowlist)
	if err == nil {
		t.Fatal("arquivo de produção fora da allowlist deveria ser rejeitado")
	}
	if !strings.Contains(err.Error(), "FIX_TEST só pode alterar testes/fixtures") {
		t.Fatalf("mensagem inesperada: %v", err)
	}
}

func TestValidateCIFixFilesAllowlistGlob(t *testing.T) {
	t.Parallel()
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"scripts/smoke.sh"}, []string{"scripts/*.sh"})
	if err != nil {
		t.Fatalf("glob deveria permitir scripts/smoke.sh: %v", err)
	}
	if len(allowlisted) != 1 || allowlisted[0] != "scripts/smoke.sh" {
		t.Fatalf("allowlisted = %v", allowlisted)
	}
}

func TestValidateCIFixFilesAllowlistNormalizedPath(t *testing.T) {
	t.Parallel()
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"internal/engine/../engine/fake.go"}, []string{"internal/engine/fake.go"})
	if err != nil {
		t.Fatalf("caminho normalizado deveria ser aceito: %v", err)
	}
	if len(allowlisted) != 1 || allowlisted[0] != "internal/engine/../engine/fake.go" {
		t.Fatalf("allowlisted = %v", allowlisted)
	}
}

func TestValidateCIFixFilesFIXCODENotAffected(t *testing.T) {
	t.Parallel()
	allowlist := []string{"internal/engine/fake.go"}
	if _, err := validateCIFixFiles("FIX_CODE", []string{"internal/engine/fake.go"}, allowlist); err != nil {
		t.Fatalf("FIX_CODE não deveria consultar a allowlist: %v", err)
	}
	if _, err := validateCIFixFiles("FIX_CODE", []string{".github/workflows/ci.yml"}, allowlist); err == nil {
		t.Fatal("workflow deveria ser proibido em FIX_CODE")
	}
	if _, err := validateCIFixFiles("FIX_CODE", []string{".aiw-run/spec.md"}, allowlist); err == nil {
		t.Fatal(".aiw-run deveria ser proibido em FIX_CODE")
	}
}

func TestCIFixTestAllowlistEvent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	appendCIFixTestAllowlistEvent(dir, []string{"internal/engine/fake.go"}, 2, "verify")

	file, err := os.Open(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		t.Fatal("esperava um evento")
	}
	var event map[string]any
	if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["name"] != "ci.fix.test_allowlist" {
		t.Fatalf("name = %v", event["name"])
	}
	files, ok := event["files"].([]any)
	if !ok || len(files) != 1 || files[0] != "internal/engine/fake.go" {
		t.Fatalf("files = %v", event["files"])
	}
	if event["round"] != float64(2) || event["check"] != "verify" {
		t.Fatalf("round/check = %v/%v", event["round"], event["check"])
	}
}

func TestValidateCIFixFilesTestOnlyNoAllowlistResult(t *testing.T) {
	t.Parallel()
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"apps/e2e/e2e/golden.spec.ts"}, []string{"apps/e2e/e2e/golden.spec.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if len(allowlisted) != 0 {
		t.Fatalf("arquivo aceito por isTestFile não deveria entrar na allowlist: %v", allowlisted)
	}
}

func TestFailedCIFixChecksOnlyConfiguredChecks(t *testing.T) {
	t.Parallel()
	yes := true
	cfg := &config.Config{Delivery: config.DeliveryConfig{
		CIFix:       &yes,
		CIFixChecks: []string{"verify"},
	}}
	p := &Pipeline{Cfg: cfg}
	status := prStatus{StatusChecks: []prCheck{
		{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/1/job/2"},
		{Name: "security", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/3/job/4"},
	}}
	failed := p.failedCIFixChecks(status)
	if len(failed) != 1 || failed[0].Name != "verify" {
		t.Fatalf("failed = %+v", failed)
	}
	cfg.Delivery.CIFix = nil
	if len(p.failedCIFixChecks(status)) != 0 {
		t.Fatal("ci_fix desabilitado não deveria retornar checks")
	}
}

func cifixPipeline(patterns ...string) *Pipeline {
	yes := true
	return &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		CIFix:       &yes,
		CIFixChecks: patterns,
	}}}
}

func TestCIFixCheckAllowedPatterns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"test*", "test (macos-latest, go stable)", true},
		{"test*", "test (ubuntu-latest, go stable)", true},
		{"TEST*", "test (ubuntu-latest, go stable)", true},
		{"verify", "verify", true},
		{"verify", "Verify ", true},
		{"test*", "verify", false},
		{"test*", "security", false},
		{`re:^test \(.*\)$`, "test (macos-latest, go stable)", true},
		{"re:[", "test (x)", false},
		{"", "", false},
	}
	for _, tc := range cases {
		p := cifixPipeline(tc.pattern)
		if got := p.ciFixCheckAllowed(tc.name); got != tc.want {
			t.Errorf("padrão %q check %q = %v, esperado %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func TestFailedCIFixChecksGlobMatchesMatrix(t *testing.T) {
	t.Parallel()
	p := cifixPipeline("test*")
	status := prStatus{StatusChecks: []prCheck{
		{Name: "test (macos-latest, go stable)", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/1/job/2"},
		{Name: "test (ubuntu-latest, go stable)", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/3/job/4"},
		{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/5/job/6"},
	}}
	failed := p.failedCIFixChecks(status)
	if len(failed) != 2 {
		t.Fatalf("failed = %+v", failed)
	}
	names := map[string]bool{failed[0].Name: true, failed[1].Name: true}
	if !names["test (macos-latest, go stable)"] || !names["test (ubuntu-latest, go stable)"] {
		t.Fatalf("failed = %+v", failed)
	}
}

func TestFailedCIFixChecksRejectsUnmatched(t *testing.T) {
	t.Parallel()
	p := cifixPipeline("test*")
	status := prStatus{StatusChecks: []prCheck{
		{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/1/job/2"},
		{Name: "security", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/3/job/4"},
	}}
	if failed := p.failedCIFixChecks(status); len(failed) != 0 {
		t.Fatalf("failed = %+v", failed)
	}
}

func TestCIFixCommitSubject(t *testing.T) {
	for _, decision := range []string{"FIX_CODE", "FIX_TEST"} {
		t.Run(decision, func(t *testing.T) {
			p, cfg, run, wt, check, trace := newCIFixCommitScenario(t, "run-ci-commit-"+decision, decision, false)
			ok, err := p.remediateCIFailure(context.Background(), run, trace, wt, check, 0)
			if err != nil || !ok {
				t.Fatalf("remediateCIFailure = %v, %v", ok, err)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if subject := strings.TrimSpace(runTestGit(t, loaded.Worktree, "log", "-1", "--format=%s")); subject != "fix(ci): segunda tentativa" {
				t.Fatalf("assunto do commit = %q", subject)
			}
			if loaded.CIFix == nil || loaded.CIFix.Rounds != 1 {
				t.Fatalf("Rounds = %+v; esperado 1", loaded.CIFix)
			}
			if calls := countStepEngineCalls(t, cfg, run.ID, "ci-correct"); calls != 2 {
				t.Fatalf("engine ci-correct chamado %d vez(es); esperado 2", calls)
			}
			if events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "ci.fix.commit_invalid"); len(events) != 1 {
				t.Fatalf("eventos ci.fix.commit_invalid = %d; esperado 1", len(events))
			}
		})
	}
}

func TestCIFixCommitInvalidBlocks(t *testing.T) {
	p, cfg, run, wt, check, trace := newCIFixCommitScenario(t, "run-ci-commit-blocked", "FIX_CODE", true)
	headBefore := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))

	ok, err := p.remediateCIFailure(context.Background(), run, trace, wt, check, 0)
	if ok || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("remediateCIFailure = %v, %v; esperado ErrDeliveryPending", ok, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("não deveria criar commit: antes=%s depois=%s", headBefore, headAfter)
	}
	if loaded.CIFix == nil || loaded.CIFix.Rounds != 1 {
		t.Fatalf("Rounds = %+v; esperado 1", loaded.CIFix)
	}
	if loaded.CIFix.BlockersPath == "" {
		t.Fatal("BlockersPath vazio")
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "ci-blockers.md")); err != nil {
		t.Fatalf("ci-blockers.md ausente: %v", err)
	}
	events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "ci.fix.commit_invalid")
	if len(events) != 2 || events[1]["blocked"] != true {
		t.Fatalf("eventos ci.fix.commit_invalid = %+v; esperado 2 com blocked=true", events)
	}
	if blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "ci.fix.blocked"); len(blocked) != 1 {
		t.Fatalf("eventos ci.fix.blocked = %d; esperado 1", len(blocked))
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "ci-correct"); calls != 2 {
		t.Fatalf("engine ci-correct chamado %d vez(es); esperado 2", calls)
	}
}

func newCIFixCommitScenario(t *testing.T, runID, decision string, alwaysInvalid bool) (*Pipeline, *config.Config, *RunState, *worktree.Worktree, prCheck, telemetry.Trace) {
	t.Helper()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.CIFix = boolPtr(true)
	cfg.Delivery.CIFixChecks = []string{"verify"}
	cfg.Delivery.MaxCIFixRounds = 2

	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	script := filepath.Join(dir, "fixer.sh")
	second := "printf 'COMMIT: fix(ci): segunda tentativa\\nDETAILS: ajuste\\n'"
	if alwaysInvalid {
		second = "printf 'DECISION: " + decision + "\\nDETAILS: ainda sem commit\\n'"
	}
	changeFile := "ci-fix-retry.txt"
	if decision == "FIX_TEST" {
		changeFile = "ci_fix_retry.spec.ts"
	}
	body := "#!/bin/sh\n" +
		"N=$(cat \"$AIW_TEST_COUNT\" 2>/dev/null || echo 0)\n" +
		"N=$((N+1))\n" +
		"echo \"$N\" > \"$AIW_TEST_COUNT\"\n" +
		"printf 'correção ci\\n' >> " + changeFile + "\n" +
		"if [ \"$N\" -eq 1 ]; then\n" +
		"  printf 'DECISION: " + decision + "\\nDETAILS: ajuste inicial\\n'\n" +
		"else\n" +
		"  " + second + "\n" +
		"fi\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_TEST_COUNT", counter)
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}

	run, wt := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	wt.Remote = "origin"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.PRURL = "https://github.com/owner/repo/pull/90"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CI = &fakeCIProvider{result: ci.LogResult{
		Log:      "verify falhou\n",
		Metadata: ci.LogMetadata{Provider: "github", Check: "verify", Conclusion: "FAILURE"},
	}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.ci-fix"})
	check := prCheck{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/owner/repo/actions/runs/1/job/2"}
	return p, cfg, run, wt, check, trace
}

func TestValidateCompletionRequiresDeliveredPR(t *testing.T) {
	t.Parallel()
	yes := true
	cfg := &config.Config{Delivery: config.DeliveryConfig{Merge: "auto", RequireCI: &yes}}
	p := &Pipeline{Cfg: cfg}
	run := &RunState{DeliveryMode: DeliveryModePR}
	if err := p.validateCompletion(run); err == nil {
		t.Fatal("run sem PR não deveria concluir")
	}
	run.PRURL = "https://github.com/o/r/pull/1"
	if err := p.validateCompletion(run); err == nil {
		t.Fatal("PR não mergeado deveria bloquear auto merge")
	}
	run.PRMerged = true
	if err := p.validateCompletion(run); err != nil {
		t.Fatal(err)
	}
	if err := p.validateCompletion(&RunState{DeliveryMode: DeliveryModeLocal}); err != nil {
		t.Fatalf("run local deveria concluir: %v", err)
	}
}

func TestAdoptPRRequiresURLAndBranch(t *testing.T) {
	t.Parallel()
	p := &Pipeline{}
	if _, err := p.AdoptPR(context.Background(), "missing", ""); err == nil {
		t.Fatal("URL vazia deveria falhar")
	}
}
