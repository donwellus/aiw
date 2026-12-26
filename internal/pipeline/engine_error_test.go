package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/telemetry"
)

func writePipelineScript(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "engine.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readJSONLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var out []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("linha JSON inválida em %s: %v", path, err)
		}
		out = append(out, item)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEngineErrorEventAndArtifact(t *testing.T) {
	longOut := strings.Repeat("x", engine.MaxErrorRawBytes+500)
	longErr := strings.Repeat("e", engine.MaxErrorStderrBytes+200)

	cases := []struct {
		name       string
		driver     string
		engineName string
		cfg        func(bin string) config.EngineConfig
		script     string
		prompt     string
		env        map[string]string
		wantExit   int
		wantSess   string
	}{
		{
			name:       "opencode",
			driver:     "opencode",
			engineName: "opencode",
			cfg:        func(bin string) config.EngineConfig { return config.EngineConfig{Driver: "opencode", Bin: bin} },
			script: "printf '%s\\n' '{\"type\":\"session\",\"sessionID\":\"ses-pipe\"}'\n" +
				"printf '%s\\n' '{\"type\":\"text\",\"text\":\"" + longOut + " ghp_pipe123456\"}'\n" +
				"printf '%s' '" + longErr + " password=supersecreta' >&2\n" +
				"exit 2\n",
			prompt:   "prompt-sentinel-opencode",
			wantExit: 2,
			wantSess: "ses-pipe",
		},
		{
			name:       "claude",
			driver:     "claude",
			engineName: "claude",
			cfg:        func(bin string) config.EngineConfig { return config.EngineConfig{Driver: "claude", Bin: bin} },
			script: "printf '%s\\n' '{\"type\":\"result\",\"is_error\":true,\"result\":\"falha sk-pipe123456\",\"session_id\":\"sess-pipe\"}'\n" +
				"printf '%s\\n' 'stderr ghp_claudepipe123456' >&2\n" +
				"exit 1\n",
			prompt:   "prompt-sentinel-claude",
			wantExit: 1,
			wantSess: "sess-pipe",
		},
		{
			name:       "exec",
			driver:     "exec",
			engineName: "exec",
			cfg: func(bin string) config.EngineConfig {
				return config.EngineConfig{Driver: "exec", Command: []string{bin, "{{prompt}}"}}
			},
			script:   "printf '%s\\n' 'falha exec ghp_execpipe123456' >&2\nexit 3\n",
			prompt:   "prompt-sentinel-exec",
			wantExit: 3,
		},
		{
			name:       "fake",
			driver:     "fake",
			engineName: "fake",
			cfg:        func(bin string) config.EngineConfig { return config.EngineConfig{Driver: "fake"} },
			script:     "exit 0\n",
			prompt:     "prompt-sentinel-fake",
			env:        map[string]string{"AIW_FAKE_PR_ERROR": "boom"},
			wantExit:   1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			root := t.TempDir()
			worktree := t.TempDir()
			bin := writePipelineScript(t, tc.script)
			cfg := &config.Config{
				Root: root,
				Engines: map[string]config.EngineConfig{
					tc.engineName: tc.cfg(bin),
				},
				Defaults:  config.Defaults{Engine: tc.engineName, Timeout: config.Duration(time.Minute)},
				Telemetry: config.TelemetryConfig{Provider: "noop"},
			}
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			run := newCallEngineRun(t, root, worktree)
			trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-error"})

			step := "implement"
			if tc.engineName == "fake" {
				step = "pr"
			}
			res, err := p.callEngineNamed(context.Background(), run, trace, step, step, tc.engineName, "provider/model", tc.prompt, 0)
			if err == nil {
				t.Fatal("esperava erro de engine")
			}
			if res.ExitCode != tc.wantExit {
				t.Fatalf("res.ExitCode = %d; esperado %d", res.ExitCode, tc.wantExit)
			}
			if tc.wantSess != "" && res.SessionID != tc.wantSess {
				t.Fatalf("res.SessionID = %q; esperado %q", res.SessionID, tc.wantSess)
			}

			events := readEvents(t, cfg, run.ID)
			var callEvent, errorEvent map[string]any
			for _, event := range events {
				if event["name"] == "engine.call" && event["step"] == step {
					callEvent = event
				}
				if event["name"] == "engine.error" && event["step"] == step {
					errorEvent = event
				}
			}
			if callEvent == nil {
				t.Fatalf("engine.call ausente: %+v", events)
			}
			for _, key := range []string{"stage", "step", "engine", "model", "cost_usd", "input_tokens", "output_tokens", "duration_ms"} {
				if _, ok := callEvent[key]; !ok {
					t.Fatalf("engine.call sem campo %s: %+v", key, callEvent)
				}
			}
			if tc.wantSess != "" && callEvent["session_id"] != tc.wantSess {
				t.Fatalf("engine.call session_id = %v", callEvent["session_id"])
			}
			if errorEvent == nil {
				t.Fatalf("engine.error ausente: %+v", events)
			}
			for _, key := range []string{"stage", "step", "engine", "model", "command", "exit_code", "stderr", "artifact_paths"} {
				if _, ok := errorEvent[key]; !ok {
					t.Fatalf("engine.error sem campo %s: %+v", key, errorEvent)
				}
			}
			if _, ok := errorEvent["artifact_paths"].([]any); !ok {
				t.Fatalf("artifact_paths deveria ser slice: %T", errorEvent["artifact_paths"])
			}
			if int(errorEvent["exit_code"].(float64)) != tc.wantExit {
				t.Fatalf("exit_code = %v; esperado %d", errorEvent["exit_code"], tc.wantExit)
			}

			runDir := filepath.Join(cfg.RunsDir(), run.ID)
			artifactPath := filepath.Join(runDir, "engine-errors.jsonl")
			if _, err := os.Stat(artifactPath); err != nil {
				t.Fatalf("engine-errors.jsonl ausente: %v", err)
			}
			if _, err := os.Stat(filepath.Join(worktree, ".aiw-run", "engine-errors.jsonl")); err != nil {
				t.Fatalf("cópia em worktree ausente: %v", err)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Artifacts["engine-errors.jsonl"] != artifactPath {
				t.Fatalf("run.Artifacts = %+v", loaded.Artifacts)
			}

			artifactEvents := readEvents(t, cfg, run.ID)
			all := append(artifactEvents, readJSONLines(t, artifactPath)...)
			for _, item := range all {
				data, _ := json.Marshal(item)
				text := string(data)
				if strings.Contains(text, tc.prompt) {
					t.Fatalf("prompt vazou em %s", text)
				}
				for _, secret := range []string{"ghp_pipe123456", "sk-pipe123456", "supersecreta", "ghp_claudepipe123456", "ghp_execpipe123456"} {
					if strings.Contains(text, secret) {
						t.Fatalf("segredo %q vazou em %s", secret, text)
					}
				}
			}
			if strings.Contains(fmt.Sprint(errorEvent["command"]), tc.prompt) {
				t.Fatalf("command com prompt: %v", errorEvent["command"])
			}
			if stderrText, _ := errorEvent["stderr"].(string); len(stderrText) > engine.MaxErrorStderrBytes+len("\n...(truncado)\n") {
				t.Fatalf("stderr excede limite: %d", len(stderrText))
			}

			records := readJSONLines(t, artifactPath)
			if len(records) != 1 {
				t.Fatalf("esperava 1 registro em engine-errors.jsonl, obtive %d", len(records))
			}
			record := records[0]
			for _, key := range []string{
				"stage", "step", "engine", "model", "command", "exit_code", "stderr",
				"artifact_paths", "raw", "raw_truncated", "raw_original_bytes",
			} {
				if _, ok := record[key]; !ok {
					t.Fatalf("registro sem campo %s: %+v", key, record)
				}
			}
			if rawText, _ := record["raw"].(string); len(rawText) > engine.MaxErrorRawBytes+len("\n...(truncado)\n") {
				t.Fatalf("raw excede limite: %d", len(rawText))
			}
			paths, _ := record["artifact_paths"].([]any)
			foundArtifact := false
			for _, value := range paths {
				if value == artifactPath {
					foundArtifact = true
				}
			}
			if !foundArtifact {
				t.Fatalf("artifact_paths sem engine-errors.jsonl: %v", paths)
			}
			// Argumentos do exec aparecem no comando mascarado.
			if tc.engineName == "exec" {
				if !strings.Contains(fmt.Sprint(record["command"]), "<prompt>") {
					t.Fatalf("command do exec não mascarou prompt: %v", record["command"])
				}
			}
			if tc.engineName == "opencode" {
				if record["raw_truncated"] != true {
					t.Fatalf("raw_truncated deveria ser true: %v", record["raw_truncated"])
				}
				if orig, _ := record["raw_original_bytes"].(float64); int(orig) <= engine.MaxErrorRawBytes {
					t.Fatalf("raw_original_bytes = %v; esperado > %d", record["raw_original_bytes"], engine.MaxErrorRawBytes)
				}
			}
		})
	}
}

func TestEngineSuccessDoesNotPersistErrorArtifact(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writePipelineScript(t, `printf '%s\n' '{"type":"text","text":"ok"}'
`)
	cfg := &config.Config{
		Root: root,
		Engines: map[string]config.EngineConfig{
			"opencode": {Driver: "opencode", Bin: bin},
		},
		Defaults:  config.Defaults{Engine: "opencode", Timeout: config.Duration(time.Minute)},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.engine-success"})
	if _, err := p.callEngineNamed(context.Background(), run, trace, "implement", "implement", "opencode", "", "prompt", 0); err != nil {
		t.Fatal(err)
	}
	events := readEvents(t, cfg, run.ID)
	for _, event := range events {
		if event["name"] == "engine.error" {
			t.Fatalf("sucesso não deveria emitir engine.error: %+v", event)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, "engine-errors.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("sucesso não deveria criar engine-errors.jsonl: %v", err)
	}
}

func TestPersistedCILogHelper(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := &config.Config{Root: root}
	run := &RunState{ID: "run-ci-log", Worktree: worktree}
	entryPath := filepath.Join(t.TempDir(), "explicit.log")
	if err := os.WriteFile(entryPath, []byte("explicit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runLog := filepath.Join(runDir, "ci-failure-verify.log")
	if err := os.WriteFile(runLog, []byte("run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	content, path, ok := ReadPersistedCILog(cfg, run, "verify", CILogState{Path: entryPath})
	if !ok || path != entryPath || content != "explicit\n" {
		t.Fatalf("explicit: content=%q path=%q ok=%v", content, path, ok)
	}
	content, path, ok = ReadPersistedCILog(cfg, run, "verify", CILogState{})
	if !ok || path != runLog || content != "run\n" {
		t.Fatalf("runDir: content=%q path=%q ok=%v", content, path, ok)
	}
	workLog := filepath.Join(worktree, ".aiw-run", "ci-failure-verify.log")
	if err := os.MkdirAll(filepath.Dir(workLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workLog, []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(runLog)
	content, path, ok = ReadPersistedCILog(cfg, run, "verify", CILogState{})
	if !ok || path != workLog || content != "work\n" {
		t.Fatalf("worktree: content=%q path=%q ok=%v", content, path, ok)
	}
	parkedLog := filepath.Join(runDir, ParkedArtifactsDirName, "ci-failure-verify.log")
	candidates := PersistedCILogCandidates(cfg, run, "verify", CILogState{Path: entryPath})
	if len(candidates) != 4 || candidates[0] != entryPath || candidates[1] != runLog || candidates[2] != parkedLog || candidates[3] != workLog {
		t.Fatalf("candidates = %v", candidates)
	}
}
