package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func envValue(env []string, key string) (string, int) {
	count := 0
	value := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, key+"=") {
			count++
			value = strings.TrimPrefix(entry, key+"=")
		}
	}
	return value, count
}

func TestMergeEnvLastWinsAndDedupe(t *testing.T) {
	base := []string{"A=1", "B=2", "A=3", "SEMIGUAL"}
	got := mergeEnv(base, []string{"B=override", "C=4"}, []string{"B=reserved"})
	if value, count := envValue(got, "A"); value != "3" || count != 1 {
		t.Fatalf("A = %q count=%d: %v", value, count, got)
	}
	if value, count := envValue(got, "B"); value != "reserved" || count != 1 {
		t.Fatalf("B = %q count=%d: %v", value, count, got)
	}
	if value, count := envValue(got, "C"); value != "4" || count != 1 {
		t.Fatalf("C = %q count=%d: %v", value, count, got)
	}
	foundRaw := false
	for _, entry := range got {
		if entry == "SEMIGUAL" {
			foundRaw = true
		}
	}
	if !foundRaw {
		t.Fatalf("entrada sem = perdida: %v", got)
	}
}

func TestCommandEnvReservedWins(t *testing.T) {
	got := commandEnv([]string{"OPENCODE_CONFIG=/req", "EXTRA=1"}, "OPENCODE_CONFIG=/reserved")
	if value, count := envValue(got, "OPENCODE_CONFIG"); value != "/reserved" || count != 1 {
		t.Fatalf("OPENCODE_CONFIG = %q count=%d", value, count)
	}
	if value, _ := envValue(got, "EXTRA"); value != "1" {
		t.Fatalf("EXTRA = %q", value)
	}
}

func writeEnvScript(t *testing.T) (script, outPath string) {
	t.Helper()
	dir := t.TempDir()
	script = filepath.Join(dir, "engine.sh")
	outPath = filepath.Join(dir, "out.txt")
	body := "#!/bin/sh\nprintf '%s' \"$TEST_ENV_VAR\" > \"$1\"\nprintf 'ok'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, outPath
}

func TestExecEngineRequestEnvOverridesHereditary(t *testing.T) {
	script, outPath := writeEnvScript(t)
	t.Setenv("TEST_ENV_VAR", "herdado")
	eng, err := NewExec("custom", config.EngineConfig{
		Driver:    "exec",
		Command:   []string{script, outPath},
		PromptVia: "stdin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Request{
		Stage:   "test",
		Prompt:  "p",
		Workdir: t.TempDir(),
		Env:     []string{"TEST_ENV_VAR=arquivo=com $ e 'aspas'"},
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "arquivo=com $ e 'aspas'" {
		t.Fatalf("valor recebido = %q", data)
	}
}

func TestExecEngineWithoutRequestEnvInherits(t *testing.T) {
	script, outPath := writeEnvScript(t)
	t.Setenv("TEST_ENV_VAR", "herdado")
	eng, err := NewExec("custom", config.EngineConfig{
		Driver:    "exec",
		Command:   []string{script, outPath},
		PromptVia: "stdin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Request{Stage: "test", Prompt: "p", Workdir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "herdado" {
		t.Fatalf("valor recebido = %q", data)
	}
}
