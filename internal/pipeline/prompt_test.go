package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/prompts"
)

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func readPromptEvents(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("lendo %s: %v", path, err)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("linha inválida %q: %v", line, err)
		}
		if entry["name"] == "prompt.selected" {
			events = append(events, entry)
		}
	}
	return events
}

func TestRenderImplementPromptIncludesPRJSONArtifact(t *testing.T) {
	t.Parallel()
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	run := &RunState{
		ID:       "run-prjson-prompt",
		Task:     *task,
		Repo:     cfg.Root,
		Worktree: filepath.Join(cfg.Root, "demo"),
	}
	rendered, err := p.renderPrompt(run, "implement", p.promptData(run))
	if err != nil {
		t.Fatalf("renderPrompt: %v", err)
	}
	path := filepath.Join(run.Worktree, ".aiw-run", "pr.json")
	if !strings.Contains(rendered, path) {
		t.Fatalf("prompt de implement não contém %q:\n%s", path, rendered)
	}
	for _, want := range []string{"labels", "256", "não faça commit", "sobrescreva"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("prompt de implement não contém %q:\n%s", want, rendered)
		}
	}
}

func TestRenderPromptRecordsComposition(t *testing.T) {
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	run := &RunState{ID: "run-prompt-composition", Task: *task}
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	data := p.promptData(run)
	data.Diff = "diff-inline-conteudo"
	data.TestLog = "log-de-testes-inline"
	data.ExternalFeedback = "feedback-externo"
	rendered, err := p.renderPrompt(run, "review", data)
	if err != nil {
		t.Fatal(err)
	}
	events := readPromptEvents(t, filepath.Join(p.runDir(run), "events.jsonl"))
	if len(events) != 1 {
		t.Fatalf("eventos = %d, esperado 1", len(events))
	}
	event := events[0]
	if int(event["prompt_bytes"].(float64)) != len(rendered) {
		t.Fatalf("prompt_bytes = %v, esperado %d", event["prompt_bytes"], len(rendered))
	}
	if int(event["prompt_tokens_estimate"].(float64)) != (len(rendered)+3)/4 {
		t.Fatalf("prompt_tokens_estimate = %v", event["prompt_tokens_estimate"])
	}
	if int(event["inline_diff_bytes"].(float64)) != len(data.Diff) {
		t.Fatalf("inline_diff_bytes = %v, esperado %d", event["inline_diff_bytes"], len(data.Diff))
	}
	if int(event["inline_test_log_bytes"].(float64)) != len(data.TestLog) {
		t.Fatalf("inline_test_log_bytes = %v, esperado %d", event["inline_test_log_bytes"], len(data.TestLog))
	}
	if int(event["inline_feedback_bytes"].(float64)) != len(data.ExternalFeedback) {
		t.Fatalf("inline_feedback_bytes = %v, esperado %d", event["inline_feedback_bytes"], len(data.ExternalFeedback))
	}
	if _, exists := event["inline_ci_log_bytes"]; exists {
		t.Fatalf("inline_ci_log_bytes zerado não deveria ser emitido: %+v", event)
	}
}

func TestRenderUsesCustomPrompt(t *testing.T) {
	t.Parallel()
	root, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	dir := filepath.Join(root, ".aiw", "prompts")
	const marker = "CUSTOM-PIPELINE-MARKER-91cd"
	writeTestFile(t, filepath.Join(dir, "implement.md"), marker+"\nTarefa: {{.Task.Title}}\n")

	set, _, err := prompts.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := NewWithPrompts(cfg, set)
	run := &RunState{ID: "run-custom-prompt", Task: *task}

	rendered, err := p.renderPrompt(run, "implement", p.promptData(run))
	if err != nil {
		t.Fatalf("renderPrompt: %v", err)
	}
	if !strings.Contains(rendered, marker) {
		t.Fatalf("render não usou o custom:\n%s", rendered)
	}

	embedded := New(cfg)
	embeddedRun := &RunState{ID: "run-embedded-prompt", Task: *task}
	rendered, err = embedded.renderPrompt(embeddedRun, "implement", embedded.promptData(embeddedRun))
	if err != nil {
		t.Fatalf("renderPrompt embedded: %v", err)
	}
	if strings.Contains(rendered, marker) {
		t.Fatalf("pipeline sem set não deveria ver o custom:\n%s", rendered)
	}
	if !strings.Contains(rendered, "Você é o agente de implementação") {
		t.Fatalf("render embedded inesperado:\n%s", rendered)
	}
}

func TestCustomPRPromptIsSelected(t *testing.T) {
	t.Parallel()
	root, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	dir := filepath.Join(root, ".aiw", "prompts")
	const marker = "CUSTOM-PR-MARKER-0a1b"
	path := filepath.Join(dir, "pr.md")
	writeTestFile(t, path, marker+"\nTarefa: {{.Task.Title}}\nRun: {{.RunID}}\nBranch: {{.Branch}}\n")

	set, _, err := prompts.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := NewWithPrompts(cfg, set)
	run := &RunState{ID: "run-pr-custom", Task: *task, Branch: "fix/run-pr-custom"}
	run.Worktree = filepath.Join(root, "demo")
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	rendered, err := p.renderPrompt(run, "pr", p.promptData(run))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, marker) || !strings.Contains(rendered, "Branch: fix/run-pr-custom") {
		t.Fatalf("render = %q", rendered)
	}
	events := readPromptEvents(t, filepath.Join(p.runDir(run), "events.jsonl"))
	if len(events) != 1 || events[0]["prompt"] != "pr" || events[0]["source"] != "custom" || events[0]["path"] != path {
		t.Fatalf("events = %+v", events)
	}
}

func TestRenderEmitsPromptSelected(t *testing.T) {
	t.Parallel()
	t.Run("custom", func(t *testing.T) {
		root, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
		dir := filepath.Join(root, ".aiw", "prompts")
		const marker = "CUSTOM-EVENT-MARKER-5511"
		body := marker + "\nTarefa: {{.Task.Title}}\n"
		path := filepath.Join(dir, "implement.md")
		writeTestFile(t, path, body)

		set, _, err := prompts.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		p := NewWithPrompts(cfg, set)
		run := &RunState{ID: "run-event-custom", Task: *task}
		if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := p.renderPrompt(run, "implement", p.promptData(run)); err != nil {
			t.Fatal(err)
		}
		if _, err := p.renderPrompt(run, "implement", p.promptData(run)); err != nil {
			t.Fatal(err)
		}

		eventsPath := filepath.Join(p.runDir(run), "events.jsonl")
		events := readPromptEvents(t, eventsPath)
		if len(events) != 2 {
			t.Fatalf("eventos = %d, esperado 2", len(events))
		}
		for _, event := range events {
			if event["prompt"] != "implement" {
				t.Fatalf("prompt = %v", event["prompt"])
			}
			if event["source"] != "custom" {
				t.Fatalf("source = %v", event["source"])
			}
			if event["path"] != path {
				t.Fatalf("path = %v, esperado %v", event["path"], path)
			}
			if event["sha256"] != sha256Hex(body) {
				t.Fatalf("sha256 = %v", event["sha256"])
			}
		}
		raw, err := os.ReadFile(eventsPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), marker) {
			t.Fatalf("evento não deveria conter o corpo do template:\n%s", raw)
		}
	})

	t.Run("embedded", func(t *testing.T) {
		_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
		p := New(cfg)
		run := &RunState{ID: "run-event-embedded", Task: *task}
		if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
			t.Fatal(err)
		}
		embeddedSel, _ := prompts.Embedded().Selected("implement")
		if _, err := p.renderPrompt(run, "implement", p.promptData(run)); err != nil {
			t.Fatal(err)
		}
		events := readPromptEvents(t, filepath.Join(p.runDir(run), "events.jsonl"))
		if len(events) != 1 {
			t.Fatalf("eventos = %d, esperado 1", len(events))
		}
		event := events[0]
		if event["source"] != "embedded" {
			t.Fatalf("source = %v", event["source"])
		}
		if event["path"] != "embedded:implement.md" {
			t.Fatalf("path = %v", event["path"])
		}
		if event["sha256"] != embeddedSel.SHA256 {
			t.Fatalf("sha256 = %v, esperado %v", event["sha256"], embeddedSel.SHA256)
		}
	})
}
