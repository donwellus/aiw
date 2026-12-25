package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestLoadSmokeSuite(t *testing.T) {
	suite, err := Load(filepath.Join("..", "..", "evals", "smoke", "suite.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if suite.Name != "smoke" || suite.Engine != "fake" {
		t.Fatalf("suite inesperada: %+v", suite)
	}
	if len(suite.Cases) != 1 || suite.Cases[0].ID != "fake-change" {
		t.Fatalf("casos inesperados: %+v", suite.Cases)
	}
	if _, err := os.Stat(suite.Cases[0].Task); err != nil {
		t.Fatalf("task não resolvida: %v", err)
	}
	if _, err := os.Stat(suite.Cases[0].Repo); err != nil {
		t.Fatalf("repo não resolvido: %v", err)
	}
}

func TestLoadInvalidSuite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "suite.yaml")
	if err := os.WriteFile(path, []byte("name: x\ncases:\n  - id: a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("esperava erro para caso sem task/repo")
	}
}

func TestRunHarnessWithFakeEngine(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "001.md"), []byte(`---
id: 001
title: Teste de eval
repo: .
labels: [eval]
acceptance:
  - O engine fake cria AIW_FAKE_CHANGE.md.
---

Descrição suficientemente longa para o intake e o pipeline fake executarem.
`), 0o644); err != nil {
		t.Fatal(err)
	}
	suitePath := filepath.Join(dir, "suite.yaml")
	if err := os.WriteFile(suitePath, []byte(`name: test
engine: fake
timeout: 1m
judge:
  engine: fake
  threshold: 7
  rubric: "A mudança deve cumprir a tarefa."
cases:
  - id: fake
    task: tasks/001.md
    repo: fixture
    verify: test -f AIW_FAKE_CHANGE.md
`), 0o644); err != nil {
		t.Fatal(err)
	}
	suite, err := Load(suitePath)
	if err != nil {
		t.Fatal(err)
	}
	base, err := config.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	results, summary, err := Run(context.Background(), suite, Options{
		Base:   base,
		Engine: "fake",
		OutDir: outDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 1 || summary.Passed != 1 || summary.Failed != 0 {
		t.Fatalf("summary inesperado: %+v", summary)
	}
	if results[0].Status != "passed" || results[0].VerifyExit != 0 {
		t.Fatalf("resultado inesperado: %+v", results[0])
	}
	if results[0].JudgeScore == nil || *results[0].JudgeScore != 9 {
		t.Fatalf("judge inesperado: %+v", results[0])
	}
	if _, err := os.Stat(filepath.Join(outDir, "results.json")); err != nil {
		t.Fatalf("results.json ausente: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(outDir, "results.json")); err != nil {
		t.Fatal(err)
	} else if !bytes.HasSuffix(data, []byte("\n")) || !json.Valid(data) {
		t.Fatalf("results.json sem newline/JSON válido: %q", data)
	}
	if _, err := os.Stat(filepath.Join(results[0].ArtifactsDir, "diff.patch")); err != nil {
		t.Fatalf("artefatos não copiados: %v", err)
	}
}

func TestDiffSimilarity(t *testing.T) {
	a := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new\n"
	if score := diffSimilarity(a, a); score != 1 {
		t.Fatalf("score = %v", score)
	}
	b := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+other\n"
	score := diffSimilarity(a, b)
	if score <= 0 || score >= 1 {
		t.Fatalf("score deveria ser parcial: %v", score)
	}
	if score := diffSimilarity("", ""); score != 1 {
		t.Fatalf("vazio = %v", score)
	}
}

func evalFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "001.md"), []byte(`---
id: 001
title: Teste de eval
repo: .
labels: [eval]
acceptance:
  - O engine fake cria AIW_FAKE_CHANGE.md.
---

Descrição suficientemente longa para o intake e o pipeline fake executarem.
`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeEvalSuite(t *testing.T, dir, extra string) *Suite {
	t.Helper()
	path := filepath.Join(dir, "suite.yaml")
	if err := os.WriteFile(path, []byte(extra), 0o644); err != nil {
		t.Fatal(err)
	}
	suite, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return suite
}

func TestEvalJudgeCustomPrompt(t *testing.T) {
	dir := evalFixture(t)
	capture := filepath.Join(dir, "judge-prompt.txt")
	script := "cat > " + capture + "; printf 'SCORE: 9\\n'"
	suite := writeEvalSuite(t, dir, `name: test
engine: fake
timeout: 1m
judge:
  engine: capture
  threshold: 7
  rubric: "A mudança deve cumprir a tarefa."
cases:
  - id: fake
    task: tasks/001.md
    repo: fixture
    verify: test -f AIW_FAKE_CHANGE.md
`)
	base, err := config.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	base.Engines["capture"] = config.EngineConfig{
		Driver:    "exec",
		Command:   []string{"/bin/sh", "-c", script},
		PromptVia: "stdin",
	}
	const marker = "CUSTOM-EVAL-JUDGE-MARKER-42ab"
	promptsDir := filepath.Join(base.Root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := marker + "\nTarefa: {{.TaskTitle}}\nRubrica: {{.Rubric}}\nSpec: {{.Spec}}\nDiff: {{.Diff}}\nSCORE: <0-10>\n"
	if err := os.WriteFile(filepath.Join(promptsDir, "eval-judge.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	results, summary, err := Run(context.Background(), suite, Options{
		Base:   base,
		Engine: "fake",
		OutDir: filepath.Join(dir, "out"),
		Keep:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Passed != 1 || len(results) != 1 {
		t.Fatalf("summary = %+v results = %+v", summary, results)
	}
	captured, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("prompt do judge não capturado: %v", err)
	}
	if !strings.Contains(string(captured), marker) {
		t.Fatalf("custom eval-judge não chegou ao engine: %q", captured)
	}
	events, err := os.ReadFile(filepath.Join(results[0].RunDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"prompt":"eval-judge"`) || !strings.Contains(string(events), `"source":"custom"`) {
		t.Fatalf("evento prompt.selected do judge ausente: %s", events)
	}
}

func TestEvalRejectsInvalidPrompt(t *testing.T) {
	dir := evalFixture(t)
	suite := writeEvalSuite(t, dir, `name: test
engine: fake
timeout: 1m
cases:
  - id: fake
    task: tasks/001.md
    repo: fixture
`)
	base, err := config.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	promptsDir := filepath.Join(base.Root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(promptsDir, "implement.md")
	if err := os.WriteFile(promptPath, []byte("{{ .NaoExiste }}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	results, _, err := Run(context.Background(), suite, Options{
		Base:   base,
		Engine: "fake",
		OutDir: outDir,
	})
	if err == nil {
		t.Fatal("eval com prompt inválido deveria abortar")
	}
	if len(results) != 0 {
		t.Fatalf("nenhum caso deveria rodar: %+v", results)
	}
	if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
		t.Fatalf("erro sem caminho/motivo: %v", err)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("outDir não deveria ser criado: %v", statErr)
	}
}

func TestEvalStageUsesCustomPrompt(t *testing.T) {
	dir := evalFixture(t)
	suite := writeEvalSuite(t, dir, `name: test
engine: fake
timeout: 1m
cases:
  - id: fake
    task: tasks/001.md
    repo: fixture
`)
	base, err := config.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	promptsDir := filepath.Join(base.Root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(promptsDir, "intake.md"), []byte("custom intake: needs-input\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	results, _, err := Run(context.Background(), suite, Options{
		Base:   base,
		Engine: "fake",
		OutDir: filepath.Join(dir, "out"),
		Keep:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].PipelineStatus != "needs_input" {
		t.Fatalf("pipeline status = %q, esperado needs_input", results[0].PipelineStatus)
	}
	events, err := os.ReadFile(filepath.Join(results[0].RunDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"prompt":"intake"`) || !strings.Contains(string(events), `"source":"custom"`) {
		t.Fatalf("evento do intake custom ausente: %s", events)
	}
}
