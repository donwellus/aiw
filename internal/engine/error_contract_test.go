package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func writeErrorScript(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-engine.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestErrorContractConstants(t *testing.T) {
	if MaxErrorStderrBytes != 4096 || MaxErrorRawBytes != 32768 || MaxErrorCommandBytes != 512 || MaxErrorTextBytes != 2048 {
		t.Fatalf("constantes inesperadas: %d %d %d %d", MaxErrorStderrBytes, MaxErrorRawBytes, MaxErrorCommandBytes, MaxErrorTextBytes)
	}
}

func TestOpencodeErrorContract(t *testing.T) {
	bin := writeErrorScript(t, `printf '%s\n' '{"type":"session","sessionID":"ses_err"}'
printf '%s\n' '{"type":"text","text":"parcial"}'
printf '%s\n' 'falha com ghp_opencode123456' >&2
exit 2
`)
	eng, err := NewOpencode("opencode", config.EngineConfig{Driver: "opencode", Bin: bin}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{Stage: "implement", Prompt: "prompt-sentinel", Workdir: t.TempDir()})
	if err == nil {
		t.Fatal("esperava erro")
	}
	if res.ExitCode != 2 {
		t.Fatalf("ExitCode = %d; esperado 2", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "ghp_opencode123456") {
		t.Fatalf("Stderr = %q", res.Stderr)
	}
	if !strings.Contains(string(res.Raw), "parcial") {
		t.Fatalf("Raw = %q", res.Raw)
	}
	if strings.Contains(res.Command, "prompt-sentinel") {
		t.Fatalf("Command não deveria conter prompt: %q", res.Command)
	}
	if res.ArtifactPaths == nil {
		t.Fatal("ArtifactPaths deveria ser slice não nil")
	}
}

func TestClaudeProcessErrorContract(t *testing.T) {
	bin := writeErrorScript(t, `printf '%s\n' 'stdout parcial'
printf '%s\n' 'falha claude ghp_claude123456' >&2
exit 1
`)
	eng, err := NewClaude("claude", config.EngineConfig{Driver: "claude", Bin: bin}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{Stage: "implement", Prompt: "prompt-sentinel", Workdir: t.TempDir()})
	if err == nil {
		t.Fatal("esperava erro")
	}
	if res.ExitCode != 1 {
		t.Fatalf("ExitCode = %d; esperado 1", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "ghp_claude123456") {
		t.Fatalf("Stderr = %q", res.Stderr)
	}
	if !strings.Contains(string(res.Raw), "stdout parcial") {
		t.Fatalf("Raw = %q", res.Raw)
	}
}

func TestClaudeLogicalErrorContract(t *testing.T) {
	bin := writeErrorScript(t, `printf '%s\n' '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"erro lógico sk-ant-secret","session_id":"sess-logic"}'
exit 0
`)
	eng, err := NewClaude("claude", config.EngineConfig{Driver: "claude", Bin: bin}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{Stage: "implement", Prompt: "prompt-sentinel", Workdir: t.TempDir()})
	if err == nil {
		t.Fatal("esperava erro lógico")
	}
	if res.ExitCode != -1 {
		t.Fatalf("ExitCode = %d; esperado -1", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "sk-ant-secret") {
		t.Fatalf("Stderr = %q", res.Stderr)
	}
	if res.SessionID != "sess-logic" {
		t.Fatalf("SessionID = %q", res.SessionID)
	}
	if !strings.Contains(string(res.Raw), "error_during_execution") {
		t.Fatalf("Raw = %q", res.Raw)
	}
}

func TestExecErrorContract(t *testing.T) {
	bin := writeErrorScript(t, `printf '%s\n' 'falha exec ghp_exec123456' >&2
exit 3
`)
	eng, err := NewExec("exec", config.EngineConfig{Driver: "exec", Command: []string{bin, "{{prompt}}"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{Stage: "implement", Prompt: "prompt-sentinel", Workdir: t.TempDir()})
	if err == nil {
		t.Fatal("esperava erro")
	}
	if res.ExitCode != 3 {
		t.Fatalf("ExitCode = %d; esperado 3", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "ghp_exec123456") {
		t.Fatalf("Stderr = %q", res.Stderr)
	}
	if !strings.Contains(res.Command, "prompt-sentinel") {
		t.Fatalf("Command = %q; esperado conter prompt para o pipeline mascarar", res.Command)
	}
	if res.ArtifactPaths == nil {
		t.Fatal("ArtifactPaths deveria ser slice não nil")
	}
}

func TestFakeErrorContract(t *testing.T) {
	eng := NewFake("fake")
	t.Setenv("AIW_FAKE_PR_ERROR", "boom")
	res, err := eng.Run(context.Background(), Request{Stage: "pr", Prompt: "prompt", Workdir: t.TempDir()})
	if err == nil {
		t.Fatal("esperava erro")
	}
	if res.ExitCode == 0 || res.Stderr == "" {
		t.Fatalf("result = %+v; esperado ExitCode != 0 e Stderr", res)
	}
	t.Setenv("AIW_FAKE_PR_ERROR", "canceled")
	res, err = eng.Run(context.Background(), Request{Stage: "pr", Prompt: "prompt", Workdir: t.TempDir()})
	if err == nil || res.ExitCode != -1 || res.Stderr == "" {
		t.Fatalf("canceled result = %+v err=%v", res, err)
	}
	t.Setenv("AIW_FAKE_PR_ERROR", "")
	res, err = eng.Run(context.Background(), Request{Stage: "review", Prompt: "prompt", Workdir: t.TempDir()})
	if err != nil || res.Output == "" {
		t.Fatalf("sucesso alterado: %+v err=%v", res, err)
	}
}
