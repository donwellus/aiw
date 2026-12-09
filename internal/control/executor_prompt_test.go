package control

import (
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/prompts"
)

func TestExecutorNewPipelinePrompts(t *testing.T) {
	t.Run("custom", func(t *testing.T) {
		cfg := testConfig(t)
		dir := filepath.Join(cfg.Root, ".aiw", "prompts")
		path := filepath.Join(dir, "implement.md")
		writeControlFile(t, path, "CUSTOM-EXECUTOR-MARKER\nTarefa: {{ .Task.Title }}\n")

		set, _, err := prompts.Load(dir)
		if err != nil {
			t.Fatal(err)
		}

		executor := NewExecutor(cfg, nil, nil, nil, nil, nil, set)
		sel, ok := executor.newPipeline().Prompts().Selected("implement")
		if !ok {
			t.Fatal("prompt implement ausente no pipeline do executor")
		}
		if sel.Source != prompts.SourceCustom || sel.Path != path {
			t.Fatalf("seleção = %+v, esperado custom em %s", sel, path)
		}
	})

	t.Run("embedded", func(t *testing.T) {
		cfg := testConfig(t)
		executor := NewExecutor(cfg, nil, nil, nil, nil, nil, nil)
		sel, ok := executor.newPipeline().Prompts().Selected("implement")
		if !ok || sel.Source != prompts.SourceEmbedded || sel.Path != "embedded:implement.md" {
			t.Fatalf("seleção = %+v ok=%v, esperado embedded", sel, ok)
		}
	})
}
