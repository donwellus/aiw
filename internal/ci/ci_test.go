package ci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupFakeGH(t *testing.T) (logPath, fixtures string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	fixtures = filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixtures, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath = filepath.Join(dir, "gh.log")
	script := `#!/bin/sh
echo "pwd=$PWD" >> "$GH_LOG"
echo "$@" >> "$GH_LOG"
case "$1 $2" in
  "run view")
    for a in "$@"; do
      if [ "$a" = "--json" ]; then
        cat "$GH_FIXTURES/status.json"
        exit 0
      fi
    done
    if [ -f "$GH_FIXTURES/log-error" ]; then
      cat "$GH_FIXTURES/log-error" >&2
      exit 1
    fi
    cat "$GH_FIXTURES/log.txt"
    ;;
  "api repos"*)
    if [ -f "$GH_FIXTURES/api-error" ]; then
      cat "$GH_FIXTURES/api-error" >&2
      exit 1
    fi
    cat "$GH_FIXTURES/jobs.json"
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"completed","conclusion":"failure"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "log.txt"), []byte("failure log line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(`{"jobs":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_FIXTURES", fixtures)
	return logPath, fixtures
}

func readCalls(t *testing.T, logPath string) string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

func TestParseRunRef(t *testing.T) {
	withJob, err := ParseRunRef("https://github.com/o/r/actions/runs/123/job/456")
	if err != nil {
		t.Fatal(err)
	}
	if withJob.Owner != "o" || withJob.Repo != "r" || withJob.RunID != "123" || withJob.JobID != "456" {
		t.Fatalf("ref = %+v", withJob)
	}

	withoutJob, err := ParseRunRef("https://github.com/o/r/actions/runs/123")
	if err != nil {
		t.Fatal(err)
	}
	if withoutJob.RunID != "123" || withoutJob.JobID != "" {
		t.Fatalf("ref = %+v", withoutJob)
	}

	invalid := "https://example.com/not-a-run"
	if _, err := ParseRunRef(invalid); !errors.Is(err, ErrPermanent) {
		t.Fatalf("erro = %v, esperado ErrPermanent", err)
	} else if !strings.Contains(err.Error(), invalid) {
		t.Fatalf("mensagem sem URL: %v", err)
	}
}

func TestResolveRunAndJobFromCheckURL(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	jobs := `{"jobs":[{"id":456,"name":"test (macos-latest, go stable)","status":"completed","conclusion":"failure"}]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "test (macos-latest, go stable)",
		CheckURL:  "https://github.com/o/r/actions/runs/123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Metadata.ProviderRunID != "123" || res.Metadata.ProviderJobID != "456" {
		t.Fatalf("metadados = %+v", res.Metadata)
	}
	if calls := readCalls(t, logPath); !strings.Contains(calls, "--job 456") {
		t.Fatalf("chamadas = %q", calls)
	}
}

func TestFetchWorksWithoutRunIDHint(t *testing.T) {
	_, fixtures := setupFakeGH(t)
	jobs := `{"jobs":[{"id":456,"name":"verify","conclusion":"failure"}]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Provider:  "github",
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(res.Log) == "" {
		t.Fatal("log vazio")
	}
	if res.Metadata.ProviderJobID != "456" {
		t.Fatalf("job = %q", res.Metadata.ProviderJobID)
	}
}

func TestFetchFailureLogInProgressIsTransient(t *testing.T) {
	_, fixtures := setupFakeGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"in_progress","conclusion":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123",
	})
	if !errors.Is(err, ErrTransient) {
		t.Fatalf("erro = %v, esperado ErrTransient", err)
	}
	if !res.Transient || res.Status != "in_progress" {
		t.Fatalf("resultado = %+v", res)
	}
}

func TestFetchFailureLogPermanent(t *testing.T) {
	_, fixtures := setupFakeGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("HTTP 403: Forbidden\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	_, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
	})
	if !errors.Is(err, ErrPermanent) {
		t.Fatalf("erro = %v, esperado ErrPermanent", err)
	}
}

func TestGitHubProviderUsesWorkdirAndRepository(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	jobs := `{"jobs":[{"id":456,"name":"verify","conclusion":"failure"}]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	provider := NewGitHubProvider()
	if _, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:    workdir,
		Repository: "o/r",
		CheckName:  "verify",
		RunID:      "123",
	}); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "pwd="+workdir) {
		t.Fatalf("workdir não propagado: %q", calls)
	}
	if !strings.Contains(calls, "api repos/o/r/actions/runs/123/jobs") {
		t.Fatalf("repository não usado como fallback: %q", calls)
	}
}

func TestRedactSecrets(t *testing.T) {
	input := strings.Join([]string{
		"token ghp_abcdefghijklmnop",
		"pat github_pat_abc_123",
		"header Bearer abc.def-ghi",
		"Authorization: token super-secret",
		"password=hunter2",
		"api_key = \"vazou\"",
		"safe value stays",
	}, "\n")
	out := RedactSecrets(input)
	for _, leaked := range []string{"ghp_abcdefghijklmnop", "github_pat_abc_123", "abc.def-ghi", "super-secret", "hunter2", "vazou"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("segredo %q não foi redigido:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "safe value stays") {
		t.Fatalf("conteúdo seguro removido:\n%s", out)
	}
	if !strings.Contains(out, "password=") || !strings.Contains(out, "<redacted>") {
		t.Fatalf("chave não preservada:\n%s", out)
	}
}

func TestTruncateLog(t *testing.T) {
	value := strings.Repeat("a", 100)
	out, truncated, original := TruncateLog(value, 40)
	if !truncated || original != 100 {
		t.Fatalf("truncated=%v original=%d", truncated, original)
	}
	if len(out) > 40 {
		t.Fatalf("log truncado excede limite: %d", len(out))
	}
	if !strings.Contains(out, "truncado") {
		t.Fatalf("sem marcador de truncamento: %q", out)
	}

	small := "curto"
	out, truncated, original = TruncateLog(small, 40)
	if truncated || original != len(small) || out != small {
		t.Fatalf("log curto alterado: %q %v %d", out, truncated, original)
	}
}
