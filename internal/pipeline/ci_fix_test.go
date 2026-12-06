package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestParseCIVerdict(t *testing.T) {
	verdict := parseCIVerdict("DECISION: FIX_TEST\nDETAILS:\nO golden usa markup antigo.\n- arquivo: golden.spec.ts\n")
	if verdict.Decision != "FIX_TEST" {
		t.Fatalf("decision = %q", verdict.Decision)
	}
	if !strings.Contains(verdict.Details, "golden.spec.ts") {
		t.Fatalf("details = %q", verdict.Details)
	}
}

func TestValidateCIFixFiles(t *testing.T) {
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
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"scripts/smoke.sh"}, []string{"scripts/*.sh"})
	if err != nil {
		t.Fatalf("glob deveria permitir scripts/smoke.sh: %v", err)
	}
	if len(allowlisted) != 1 || allowlisted[0] != "scripts/smoke.sh" {
		t.Fatalf("allowlisted = %v", allowlisted)
	}
}

func TestValidateCIFixFilesAllowlistNormalizedPath(t *testing.T) {
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"internal/engine/../engine/fake.go"}, []string{"internal/engine/fake.go"})
	if err != nil {
		t.Fatalf("caminho normalizado deveria ser aceito: %v", err)
	}
	if len(allowlisted) != 1 || allowlisted[0] != "internal/engine/../engine/fake.go" {
		t.Fatalf("allowlisted = %v", allowlisted)
	}
}

func TestValidateCIFixFilesFIXCODENotAffected(t *testing.T) {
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
	allowlisted, err := validateCIFixFiles("FIX_TEST", []string{"apps/e2e/e2e/golden.spec.ts"}, []string{"apps/e2e/e2e/golden.spec.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if len(allowlisted) != 0 {
		t.Fatalf("arquivo aceito por isTestFile não deveria entrar na allowlist: %v", allowlisted)
	}
}

func TestFailedCIFixChecksOnlyConfiguredChecks(t *testing.T) {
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
	p := cifixPipeline("test*")
	status := prStatus{StatusChecks: []prCheck{
		{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/1/job/2"},
		{Name: "security", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/3/job/4"},
	}}
	if failed := p.failedCIFixChecks(status); len(failed) != 0 {
		t.Fatalf("failed = %+v", failed)
	}
}

func TestValidateCompletionRequiresDeliveredPR(t *testing.T) {
	yes := true
	cfg := &config.Config{Delivery: config.DeliveryConfig{Merge: "auto", RequireCI: &yes}}
	p := &Pipeline{Cfg: cfg}
	run := &RunState{CreatePR: true}
	if err := p.validateCompletion(run, Options{CreatePR: true}); err == nil {
		t.Fatal("run sem PR não deveria concluir")
	}
	run.PRURL = "https://github.com/o/r/pull/1"
	if err := p.validateCompletion(run, Options{CreatePR: true}); err == nil {
		t.Fatal("PR não mergeado deveria bloquear auto merge")
	}
	run.PRMerged = true
	if err := p.validateCompletion(run, Options{CreatePR: true}); err != nil {
		t.Fatal(err)
	}
	if err := p.validateCompletion(&RunState{}, Options{}); err != nil {
		t.Fatalf("run local deveria concluir: %v", err)
	}
}

func TestAdoptPRRequiresURLAndBranch(t *testing.T) {
	p := &Pipeline{}
	if _, err := p.AdoptPR(context.Background(), "missing", ""); err == nil {
		t.Fatal("URL vazia deveria falhar")
	}
}
