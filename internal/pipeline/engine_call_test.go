package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func writeFakeOpencode(t *testing.T, ndjson ...string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "opencode-fake.sh")
	body := "#!/bin/sh\n"
	for _, line := range ndjson {
		body += "printf '%s\\n' '" + line + "'\n"
	}
	// Segura o ForkLock para que nenhum fork concorrente herde o fd de
	// escrita aberto e provoque ETXTBSY ao executar o script logo em seguida.
	syscall.ForkLock.Lock()
	err := os.WriteFile(script, []byte(body), 0o755)
	syscall.ForkLock.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return script
}

func newCallEngineRun(t *testing.T, root, worktree string) *RunState {
	t.Helper()
	run := newRunState("run-call", &source.Task{Source: "folder", Title: "t"}, source.Ref{Source: "folder", ID: "t"}, "folder", "repo")
	run.Worktree = worktree
	if err := SaveRun(&config.Config{Root: root}, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func newCallEnginePipeline(t *testing.T, root, bin string, pricing map[string]config.ModelPricing, cfgModel string) *Pipeline {
	t.Helper()
	cfg := &config.Config{
		Root: root,
		Engines: map[string]config.EngineConfig{
			"opencode": {Driver: "opencode", Bin: bin, Model: cfgModel, Pricing: pricing},
		},
		Defaults:  config.Defaults{Engine: "opencode", Timeout: config.Duration(time.Minute)},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
	}
	return New(cfg)
}

func TestEngineCallRecordsEffectiveModel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0,"tokens":{"input":100,"output":50}}}`)
	p := newCallEnginePipeline(t, root, bin, nil, "")
	recorder := telemetry.NewRecorder()
	p.Telemetry = recorder
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	res, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "provider/model#max", "prompt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Model != "provider/model#max" || res.ModelVariant != "max" {
		t.Fatalf("res.Model = %q variant = %q", res.Model, res.ModelVariant)
	}

	loaded, err := LoadRun(p.Cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := loaded.stage("implement"); st == nil || st.Model != "provider/model#max" {
		t.Fatalf("StageState.Model = %+v", loaded.stage("implement"))
	}

	events := readEvents(t, p.Cfg, run.ID)
	found := false
	for _, event := range events {
		if event["name"] == "engine.call" && event["step"] == "implement" {
			found = true
			if event["model"] != "provider/model#max" {
				t.Fatalf("event model = %v", event["model"])
			}
			if event["model_variant"] != "max" {
				t.Fatalf("event model_variant = %v", event["model_variant"])
			}
		}
	}
	if !found {
		t.Fatalf("evento engine.call ausente: %+v", events)
	}

	traces := recorder.Traces()
	if len(traces) == 0 || len(traces[0].Spans) == 0 || len(traces[0].Spans[0].Generations) == 0 {
		t.Fatalf("telemetria sem geração: %+v", traces)
	}
	if got := traces[0].Spans[0].Generations[0].Model; got != "provider/model#max" {
		t.Fatalf("telemetry model = %q", got)
	}
}

func TestEngineCallRecordsPromptMetricsAndCacheUsage(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":120,"output":30,"reasoning":9,"cache":{"read":70,"write":30}}}}`)
	p := newCallEnginePipeline(t, root, bin, nil, "provider/model")
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	prompt := "prompt-metricas-1234567890"
	if _, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", prompt, 0); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadRun(p.Cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Usage.CacheReadInputTokens != 70 || loaded.Usage.CacheCreationInputTokens != 30 || loaded.Usage.ReasoningTokens != 9 {
		t.Fatalf("usage acumulado de cache inesperado: %+v", loaded.Usage)
	}

	wantPromptTokens := (len(prompt) + 3) / 4
	events := readEvents(t, p.Cfg, run.ID)
	for _, event := range events {
		if event["name"] != "engine.call" || event["step"] != "implement" {
			continue
		}
		if int(event["prompt_bytes"].(float64)) != len(prompt) {
			t.Fatalf("prompt_bytes = %v, esperado %d", event["prompt_bytes"], len(prompt))
		}
		if int(event["prompt_tokens_estimate"].(float64)) != wantPromptTokens {
			t.Fatalf("prompt_tokens_estimate = %v, esperado %d", event["prompt_tokens_estimate"], wantPromptTokens)
		}
		if int(event["cache_read_input_tokens"].(float64)) != 70 || int(event["cache_creation_input_tokens"].(float64)) != 30 || int(event["reasoning_tokens"].(float64)) != 9 {
			t.Fatalf("evento sem cache/reasoning esperados: %+v", event)
		}
		return
	}
	t.Fatalf("evento engine.call ausente: %+v", events)
}

func TestEngineCallRecordsConfiguredModel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"text","text":"ok"}`)
	p := newCallEnginePipeline(t, root, bin, nil, "provider/model")
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	res, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Model != "provider/model" {
		t.Fatalf("res.Model = %q", res.Model)
	}
	loaded, err := LoadRun(p.Cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := loaded.stage("implement"); st == nil || st.Model != "provider/model" {
		t.Fatalf("StageState.Model = %+v", loaded.stage("implement"))
	}
}

func TestEngineCallWithoutModel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"text","text":"ok"}`)
	p := newCallEnginePipeline(t, root, bin, nil, "")
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	res, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Model != "" || res.ModelVariant != "" {
		t.Fatalf("res.Model = %q variant = %q; esperado vazio", res.Model, res.ModelVariant)
	}

	events := readEvents(t, p.Cfg, run.ID)
	for _, event := range events {
		if event["name"] == "engine.call" && event["step"] == "implement" {
			if event["model"] != "" {
				t.Fatalf("event model = %v; esperado vazio", event["model"])
			}
			if _, ok := event["model_variant"]; ok {
				t.Fatalf("model_variant deveria ser omitido: %+v", event)
			}
		}
	}
}

func TestEngineCallBudgetAfterAccumulatedCost(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":10,"output":5}}}`)
	p := newCallEnginePipeline(t, root, bin, nil, "")
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	if _, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 1); err != nil {
		t.Fatalf("primeira chamada: %v", err)
	}
	if run.Usage.CostUSD < 0.0009 || run.Usage.CostUSD > 0.0011 {
		t.Fatalf("custo acumulado = %v", run.Usage.CostUSD)
	}

	before := countEngineCalls(t, p.Cfg, run.ID, "implement")
	if _, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 0.0005); err == nil {
		t.Fatal("segunda chamada deveria falhar por orçamento")
	} else if !strings.Contains(err.Error(), "orçamento") {
		t.Fatalf("erro = %v; esperado mencionar orçamento", err)
	}
	after := countEngineCalls(t, p.Cfg, run.ID, "implement")
	if after != before {
		t.Fatalf("chamada bloqueada gerou evento engine.call (%d -> %d)", before, after)
	}
}

func TestEngineCallBudgetZeroDoesNotLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":10,"output":5}}}`)
	p := newCallEnginePipeline(t, root, bin, nil, "")
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	run.Usage.CostUSD = 5
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-call"})

	for i := 0; i < 2; i++ {
		if _, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 0); err != nil {
			t.Fatalf("budget 0 não deveria limitar (chamada %d): %v", i+1, err)
		}
	}
}

func countEngineCalls(t *testing.T, cfg *config.Config, runID, step string) int {
	t.Helper()
	count := 0
	for _, event := range readEvents(t, cfg, runID) {
		if event["name"] == "engine.call" && event["step"] == step {
			count++
		}
	}
	return count
}
