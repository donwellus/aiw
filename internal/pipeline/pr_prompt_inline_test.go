package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/prompts"
)

func installPRPromptCaptureEngine(t *testing.T, cfg *config.Config, promptOut, response string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pr-capture.sh")
	body := "#!/bin/sh\ncat > \"$1\"\nmkdir -p .aiw-run\n" + response
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("gravando script de captura: %v", err)
	}
	if cfg.Engines == nil {
		cfg.Engines = map[string]config.EngineConfig{}
	}
	cfg.Engines["pr-capture"] = config.EngineConfig{
		Driver:    "exec",
		Command:   []string{script, promptOut},
		PromptVia: "stdin",
	}
	if cfg.Stages == nil {
		cfg.Stages = map[string]config.StageConfig{}
	}
	cfg.Stages["deliver"] = config.StageConfig{Engine: "pr-capture"}
}

func assertPromptSelectedWithoutInline(t *testing.T, eventsPath string) {
	t.Helper()
	events := readPromptEvents(t, eventsPath)
	var prEvents []map[string]any
	for _, event := range events {
		if event["prompt"] == "pr" {
			prEvents = append(prEvents, event)
		}
	}
	if len(prEvents) != 1 {
		t.Fatalf("eventos prompt.selected com prompt=pr = %d, esperado 1: %+v", len(prEvents), events)
	}
	event := prEvents[0]
	sel, ok := prompts.Embedded().Selected("pr")
	if !ok {
		t.Fatal("prompt pr embedded ausente")
	}
	if event["source"] != string(sel.Source) {
		t.Fatalf("source = %v, esperado %q", event["source"], sel.Source)
	}
	if event["path"] != sel.Path {
		t.Fatalf("path = %v, esperado %q", event["path"], sel.Path)
	}
	if event["sha256"] != sel.SHA256 {
		t.Fatalf("sha256 = %v, esperado %q", event["sha256"], sel.SHA256)
	}
	if bytesValue, ok := event["prompt_bytes"].(float64); !ok || bytesValue <= 0 {
		t.Fatalf("prompt_bytes = %v, esperado > 0", event["prompt_bytes"])
	}
	if tokens, ok := event["prompt_tokens_estimate"].(float64); !ok || tokens <= 0 {
		t.Fatalf("prompt_tokens_estimate = %v, esperado > 0", event["prompt_tokens_estimate"])
	}
	for _, key := range []string{"inline_diff_bytes", "inline_test_log_bytes"} {
		raw, present := event[key]
		if !present {
			continue
		}
		value, ok := raw.(float64)
		if !ok || value > 0 {
			t.Fatalf("%s = %v, esperado ausente ou <= 0", key, raw)
		}
	}
}

func TestResolvePRMetadataPromptOmitsInlineDiffAndTestLog(t *testing.T) {
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	cfg.Delivery.PRMeta = "agent"
	promptOut := filepath.Join(t.TempDir(), "prompt-pr-meta.txt")
	response := "printf 'title: feat(delivery): metadado\\n\\nCorpo do metadado.\\n' > .aiw-run/pr.md\nprintf 'ok\\n'\n"
	installPRPromptCaptureEngine(t, cfg, promptOut, response)

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	run := &RunState{
		ID:           "run-pr-inline-meta",
		Task:         *task,
		Repo:         cfg.Root,
		Worktree:     filepath.Join(cfg.Root, "demo"),
		DeliveryMode: DeliveryModePR,
	}
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(run.Worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p.workArtifact(run, "pr.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeTestFile(t, p.workArtifact(run, "diff.patch"), "DIFF_INLINE_SENTINELA_246")
	writeTestFile(t, p.workArtifact(run, "test.log"), "LOG_INLINE_SENTINELA_246")

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.pr-inline-meta"})
	meta, err := p.resolvePRMetadata(context.Background(), run, trace, 0)
	if err != nil {
		t.Fatalf("resolvePRMetadata: %v", err)
	}
	if meta == nil || !meta.Valid {
		t.Fatalf("meta = %+v, esperado válido", meta)
	}
	if meta.Title != "feat(delivery): metadado" {
		t.Fatalf("title = %q", meta.Title)
	}

	promptData, err := os.ReadFile(promptOut)
	if err != nil {
		t.Fatalf("lendo prompt capturado: %v", err)
	}
	prompt := string(promptData)
	for _, sentinel := range []string{"DIFF_INLINE_SENTINELA_246", "LOG_INLINE_SENTINELA_246"} {
		if strings.Contains(prompt, sentinel) {
			t.Fatalf("prompt de pr.md não deveria conter %q", sentinel)
		}
	}
	for _, want := range []string{
		p.workArtifact(run, "diff.patch"),
		p.workArtifact(run, "test.log"),
		p.workArtifact(run, "implement.md"),
		p.workArtifact(run, "review.md"),
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt de pr.md sem caminho %q", want)
		}
	}
	assertPromptSelectedWithoutInline(t, filepath.Join(p.runDir(run), "events.jsonl"))
}

func TestRetryPRJSONOncePromptOmitsInlineDiffAndTestLog(t *testing.T) {
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	promptOut := filepath.Join(t.TempDir(), "prompt-pr-json.txt")
	response := "printf '%s\\n' '{\"title\":\"fix(delivery): regenerado\",\"labels\":[\"aiw\"]}' > .aiw-run/pr.json\nprintf 'ok\\n'\n"
	installPRPromptCaptureEngine(t, cfg, promptOut, response)

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	run := &RunState{
		ID:           "run-pr-inline-retry",
		Task:         *task,
		Repo:         cfg.Root,
		Worktree:     filepath.Join(cfg.Root, "demo"),
		DeliveryMode: DeliveryModePR,
	}
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(run.Worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, p.workArtifact(run, "diff.patch"), "DIFF_INLINE_SENTINELA_246")
	writeTestFile(t, p.workArtifact(run, "test.log"), "LOG_INLINE_SENTINELA_246")

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.pr-inline-retry"})
	failure := &deliveryMetadataFailure{
		Reason:     "missing",
		PRJSONPath: p.workArtifact(run, "pr.json"),
		PRMDPath:   p.workArtifact(run, "pr.md"),
		PRMDValid:  false,
	}
	attempted, exhausted, failed, err := p.retryPRJSONOnce(context.Background(), run, trace, 0, failure, true, true)
	if err != nil {
		t.Fatalf("retryPRJSONOnce: %v", err)
	}
	if !attempted || exhausted || failed {
		t.Fatalf("attempted=%v exhausted=%v failed=%v; esperado true/false/false", attempted, exhausted, failed)
	}

	artifact, prFailure := resolvePRJSONFile(p.workArtifact(run, "pr.json"))
	if !artifact.Valid {
		t.Fatalf("pr.json inválido: %+v", prFailure)
	}
	if artifact.Title != "fix(delivery): regenerado" {
		t.Fatalf("title = %q", artifact.Title)
	}

	promptData, err := os.ReadFile(promptOut)
	if err != nil {
		t.Fatalf("lendo prompt capturado: %v", err)
	}
	prompt := string(promptData)
	for _, sentinel := range []string{"DIFF_INLINE_SENTINELA_246", "LOG_INLINE_SENTINELA_246"} {
		if strings.Contains(prompt, sentinel) {
			t.Fatalf("prompt de retry do pr.json não deveria conter %q", sentinel)
		}
	}
	for _, want := range []string{
		p.workArtifact(run, "diff.patch"),
		p.workArtifact(run, "test.log"),
		"Regeneração obrigatória do pr.json",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt de retry do pr.json sem %q", want)
		}
	}
	assertPromptSelectedWithoutInline(t, filepath.Join(p.runDir(run), "events.jsonl"))

	retryEvents := 0
	for _, event := range readPRMetaEvents(t, cfg, run.ID) {
		if event["name"] == "delivery.pr_json_retry" {
			retryEvents++
		}
	}
	if retryEvents != 1 {
		t.Fatalf("eventos delivery.pr_json_retry = %d, esperado 1", retryEvents)
	}
}
