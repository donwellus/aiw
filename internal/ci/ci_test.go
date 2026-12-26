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
    case "$2" in
      */actions/jobs/*/logs)
        if [ -f "$GH_FIXTURES/job-log-error" ]; then
          cat "$GH_FIXTURES/job-log-error" >&2
          exit 1
        fi
        if [ -f "$GH_FIXTURES/job-log.txt" ]; then
          cat "$GH_FIXTURES/job-log.txt"
          exit 0
        fi
        echo "HTTP 404: Not Found" >&2
        exit 1
        ;;
      *)
        if [ -f "$GH_FIXTURES/api-error" ]; then
          cat "$GH_FIXTURES/api-error" >&2
          exit 1
        fi
        cat "$GH_FIXTURES/jobs.json"
        ;;
    esac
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

func TestFetchJobLogAPIWhileRunInProgress(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), []byte("lint failure log line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"in_progress","conclusion":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:    t.TempDir(),
		CheckName:  "lint",
		CheckURL:   "https://github.com/o/r/actions/runs/51853234795/job/160310750323",
		Conclusion: "FAILURE",
	})
	if err != nil {
		t.Fatalf("erro = %v, esperado sucesso", err)
	}
	if !strings.Contains(res.Log, "lint failure log line") {
		t.Fatalf("log = %q", res.Log)
	}
	if res.Status != "completed" || res.Metadata.ProviderRunID != "51853234795" || res.Metadata.ProviderJobID != "160310750323" {
		t.Fatalf("resultado = %+v", res)
	}
	if res.Metadata.Conclusion != "FAILURE" || res.Metadata.Check != "lint" {
		t.Fatalf("metadados = %+v", res.Metadata)
	}
	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "api repos/o/r/actions/jobs/160310750323/logs") {
		t.Fatalf("API de logs do job não chamada: %q", calls)
	}
	if strings.Contains(calls, "--log-failed") {
		t.Fatalf("fallback não deveria ser chamado: %q", calls)
	}
}

func TestFetchJobLogAPIResolvedJobIDWhileRunInProgress(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	jobs := `{"jobs":[{"id":789,"name":"lint","status":"completed","conclusion":"failure"},{"id":790,"name":"test (macos-latest, go stable)","status":"in_progress","conclusion":""}]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), []byte("lint log resolved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "lint",
		CheckURL:  "https://github.com/o/r/actions/runs/51853234795",
	})
	if err != nil {
		t.Fatalf("erro = %v", err)
	}
	if res.Metadata.ProviderJobID != "789" || !strings.Contains(res.Log, "lint log resolved") {
		t.Fatalf("resultado = %+v", res)
	}
	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "api repos/o/r/actions/runs/51853234795/jobs") {
		t.Fatalf("lista de jobs não consultada: %q", calls)
	}
	if !strings.Contains(calls, "api repos/o/r/actions/jobs/789/logs") {
		t.Fatalf("API de logs do job resolvido não chamada: %q", calls)
	}
}

func TestFetchJobLogAPIEmptyFallsBackToRunView(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
	})
	if err != nil {
		t.Fatalf("erro = %v", err)
	}
	if !strings.Contains(res.Log, "failure log line") {
		t.Fatalf("log = %q", res.Log)
	}
	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "run view 123 --log-failed --job 456") {
		t.Fatalf("fallback --job não chamado: %q", calls)
	}
}

func TestFetchJobLogAPIFailureFallsBack(t *testing.T) {
	logPath, fixtures := setupFakeGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "job-log-error"), []byte("HTTP 500: Internal Server Error\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
	})
	if err != nil {
		t.Fatalf("erro = %v", err)
	}
	if !strings.Contains(res.Log, "failure log line") {
		t.Fatalf("log = %q", res.Log)
	}
	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "api repos/o/r/actions/jobs/456/logs") || !strings.Contains(calls, "run view 123 --log-failed --job 456") {
		t.Fatalf("ordem API → fallback não observada: %q", calls)
	}
}

func TestFetchJobLogAPIAndFallbackClassification(t *testing.T) {
	cases := []struct {
		name          string
		jobErr        string
		fallbackErr   string
		wantPermanent bool
		wantMsg       string
	}{
		{"job 500 + fallback still in progress", "HTTP 500: Internal Server Error\n", "run 123 is still in progress\n", false, "still in progress"},
		{"job 404 + fallback still in progress", "HTTP 404: Not Found\n", "run 123 is still in progress\n", true, "Not Found"},
		{"job 500 + fallback 403", "HTTP 500: Internal Server Error\n", "HTTP 403: Forbidden\n", true, "Forbidden"},
		{"job 404 + fallback 404", "HTTP 404: Not Found\n", "HTTP 404: Not Found\n", true, "Not Found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fixtures := setupFakeGH(t)
			if err := os.WriteFile(filepath.Join(fixtures, "job-log-error"), []byte(tc.jobErr), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte(tc.fallbackErr), 0o644); err != nil {
				t.Fatal(err)
			}
			provider := NewGitHubProvider()
			res, err := provider.FetchFailureLog(context.Background(), LogRequest{
				Workdir:   t.TempDir(),
				CheckName: "verify",
				CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
			})
			if err == nil {
				t.Fatal("esperava erro")
			}
			if tc.wantPermanent {
				if !errors.Is(err, ErrPermanent) || errors.Is(err, ErrTransient) {
					t.Fatalf("erro = %v, esperado ErrPermanent", err)
				}
				if res.Transient {
					t.Fatalf("Transient = true: %+v", res)
				}
			} else {
				if !errors.Is(err, ErrTransient) || errors.Is(err, ErrPermanent) {
					t.Fatalf("erro = %v, esperado ErrTransient", err)
				}
				if !res.Transient {
					t.Fatalf("Transient = false: %+v", res)
				}
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("erro = %v, esperado conter %q", err, tc.wantMsg)
			}
		})
	}
}

func TestFetchJobLogAPIRedactionAndTruncation(t *testing.T) {
	_, fixtures := setupFakeGH(t)
	secret := "ghp_abcdefghijklmnop"
	payload := "token " + secret + "\n" + strings.Repeat("log line\n", CaptureMaxLogBytes/9+1000) + "--- FAIL: TestEnd"
	if len(payload) <= CaptureMaxLogBytes {
		t.Fatalf("payload de teste tem %d bytes, quer > %d", len(payload), CaptureMaxLogBytes)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
	})
	if err != nil {
		t.Fatalf("erro = %v", err)
	}
	if strings.Contains(res.Log, secret) {
		t.Fatal("segredo não redigido")
	}
	if !res.Truncated || res.OriginalBytes != len(payload) {
		t.Fatalf("truncamento = %v original=%d esperado=%d", res.Truncated, res.OriginalBytes, len(payload))
	}
	if len(res.Log) > CaptureMaxLogBytes {
		t.Fatalf("log excede teto de captura: %d", len(res.Log))
	}
	if !strings.Contains(res.Log, "linhas omitidas") && !strings.Contains(res.Log, "bytes omitidos") {
		t.Fatalf("sem marcador explícito de omissão: %.200q", res.Log)
	}
	if !strings.Contains(res.Log, "--- FAIL: TestEnd") {
		t.Fatalf("falha no fim não preservada: %.200q", res.Log[len(res.Log)-200:])
	}
	if res.Metadata.ProviderRunID != "123" || res.Metadata.ProviderJobID != "456" {
		t.Fatalf("metadados = %+v", res.Metadata)
	}
}

func TestFetchJobLogAPIBelowCaptureMaxNotTruncated(t *testing.T) {
	_, fixtures := setupFakeGH(t)
	secret := "ghp_abcdefghijklmnop"
	payload := "token " + secret + "\n" + strings.Repeat("log line\n", DefaultMaxLogBytes/9) + "end"
	if len(payload) <= DefaultMaxLogBytes || len(payload) >= CaptureMaxLogBytes {
		t.Fatalf("payload de teste tem %d bytes, quer entre %d e %d", len(payload), DefaultMaxLogBytes, CaptureMaxLogBytes)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewGitHubProvider()
	res, err := provider.FetchFailureLog(context.Background(), LogRequest{
		Workdir:   t.TempDir(),
		CheckName: "verify",
		CheckURL:  "https://github.com/o/r/actions/runs/123/job/456",
	})
	if err != nil {
		t.Fatalf("erro = %v", err)
	}
	if res.Truncated {
		t.Fatalf("log abaixo do teto de captura não deveria truncar: log=%d original=%d", len(res.Log), res.OriginalBytes)
	}
	if res.OriginalBytes != len(payload) {
		t.Fatalf("OriginalBytes = %d, quer %d", res.OriginalBytes, len(payload))
	}
	if strings.Contains(res.Log, secret) {
		t.Fatal("segredo não redigido")
	}
	if len(res.Log) <= DefaultMaxLogBytes {
		t.Fatalf("log de captura deveria exceder o teto de exibição (%d): %d", DefaultMaxLogBytes, len(res.Log))
	}
	// O teto de exibição/MCP continua cortando em 64 KiB.
	display, truncated, original := TruncateLog(res.Log, DefaultMaxLogBytes)
	if !truncated || original != len(res.Log) || len(display) > DefaultMaxLogBytes {
		t.Fatalf("TruncateLog de exibição regrediu: truncated=%v original=%d len=%d", truncated, original, len(display))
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
