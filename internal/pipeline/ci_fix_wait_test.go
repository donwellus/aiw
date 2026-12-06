package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func setupFakeCIFixGH(t *testing.T) (logPath, fixtures string) {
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
  "run rerun")
    exit 0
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
	ghPath := filepath.Join(bin, "gh")
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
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

func newCIFixPipeline(t *testing.T, root string) *Pipeline {
	t.Helper()
	yes := true
	cfg := &config.Config{
		Root: root,
		Delivery: config.DeliveryConfig{
			CIFix:       &yes,
			CIFixChecks: []string{"verify"},
		},
	}
	return &Pipeline{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func newCIFixRun(worktree string) *RunState {
	return &RunState{
		ID:       "run-test-1",
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}
}

func setupCIFixEnv(t *testing.T) (logPath, fixtures string, p *Pipeline, run *RunState) {
	t.Helper()
	logPath, fixtures = setupFakeCIFixGH(t)
	root := t.TempDir()
	worktree := t.TempDir()
	p = newCIFixPipeline(t, root)
	run = newCIFixRun(worktree)
	return logPath, fixtures, p, run
}

func readGHCalls(t *testing.T, logPath string) string {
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

func readCIFixEvents(t *testing.T, root, runID string) []map[string]any {
	t.Helper()
	path := filepath.Join(root, ".aiw", "runs", runID, "events.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		events = append(events, entry)
	}
	return events
}

func TestParseCIRunRef(t *testing.T) {
	withJob, err := parseCIRunRef("https://github.com/o/r/actions/runs/123/job/456")
	if err != nil {
		t.Fatal(err)
	}
	if withJob.Owner != "o" || withJob.Repo != "r" || withJob.RunID != "123" || withJob.JobID != "456" {
		t.Fatalf("ref = %+v", withJob)
	}

	withoutJob, err := parseCIRunRef("https://github.com/o/r/actions/runs/123")
	if err != nil {
		t.Fatal(err)
	}
	if withoutJob.RunID != "123" || withoutJob.JobID != "" {
		t.Fatalf("ref = %+v", withoutJob)
	}

	invalid := "https://example.com/not-a-run"
	if _, err := parseCIRunRef(invalid); !errors.Is(err, ErrCIPermanent) {
		t.Fatalf("erro = %v, esperado ErrCIPermanent", err)
	} else if !strings.Contains(err.Error(), invalid) {
		t.Fatalf("mensagem sem URL: %v", err)
	}
}

func TestClassifyCILogError(t *testing.T) {
	cases := []struct {
		name     string
		stderr   string
		exitCode int
		want     error
	}{
		{"auth", "HTTP 401: Bad credentials", 1, ErrCIPermanent},
		{"forbidden", "status code 403", 1, ErrCIPermanent},
		{"notfound", "HTTP 404: Not Found", 1, ErrCIPermanent},
		{"invalidarg", "unknown flag: --foo", 1, ErrCIPermanent},
		{"inprogress", "run 123 is still in progress", 1, ErrCITransient},
		{"logs", "logs will be available when it is complete", 1, ErrCITransient},
		{"network", "dial tcp: i/o timeout", 1, ErrCITransient},
		{"server", "HTTP 503: Service Unavailable", 1, ErrCITransient},
		{"ratelimit", "API rate limit exceeded", 1, ErrCITransient},
		{"ambiguous", "some unexpected failure", 1, ErrCITransient},
		{"empty", "", 1, ErrCITransient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyCILogError(tc.stderr, tc.exitCode)
			if !errors.Is(err, tc.want) {
				t.Fatalf("erro = %v, esperado %v", err, tc.want)
			}
		})
	}
}

func TestRerunCIFailureUsesRunIDFromParse(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		wantRun string
		wantJob string
	}{
		{"with job", "https://github.com/o/r/actions/runs/123/job/456", "123", "456"},
		{"without job", "https://github.com/o/r/actions/runs/123", "123", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath, _, _, run := setupCIFixEnv(t)
			check := prCheck{Name: "verify", DetailsURL: tc.url}
			if err := rerunCIFailure(context.Background(), run, check); err != nil {
				t.Fatal(err)
			}
			calls := readGHCalls(t, logPath)
			if !strings.Contains(calls, "run rerun "+tc.wantRun+" --failed") {
				t.Fatalf("chamadas = %q", calls)
			}
			if tc.wantJob != "" && !strings.Contains(calls, "--job "+tc.wantJob) {
				t.Fatalf("chamadas sem --job: %q", calls)
			}
		})
	}
}

func TestFetchCIFailureLogInProgressIsTransient(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("run 123 is still in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	_, _, err := p.fetchCIFailureLog(context.Background(), run, check)
	if !errors.Is(err, ErrCITransient) {
		t.Fatalf("erro = %v, esperado ErrCITransient", err)
	}
}

func TestFetchCIFailureLogUsesJobIDFromURL(t *testing.T) {
	logPath, _, p, run := setupCIFixEnv(t)
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	logText, ref, err := p.fetchCIFailureLog(context.Background(), run, check)
	if err != nil {
		t.Fatal(err)
	}
	if logText == "" || ref.JobID != "456" {
		t.Fatalf("log=%q ref=%+v", logText, ref)
	}
	calls := readGHCalls(t, logPath)
	if !strings.Contains(calls, "run view 123 --log-failed --job 456") {
		t.Fatalf("chamadas = %q", calls)
	}
}

func TestResolveCIJobIDFromAPIByName(t *testing.T) {
	logPath, fixtures, p, run := setupCIFixEnv(t)
	jobs := `{"jobs":[{"id":456,"name":"verify","status":"completed","conclusion":"failure"}]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123"}
	if _, _, err := p.fetchCIFailureLog(context.Background(), run, check); err != nil {
		t.Fatal(err)
	}
	calls := readGHCalls(t, logPath)
	if !strings.Contains(calls, "--job 456") {
		t.Fatalf("chamadas = %q", calls)
	}
	if run.CIFix.LastJobID != "456" {
		t.Fatalf("LastJobID = %q", run.CIFix.LastJobID)
	}
}

func TestResolveCIJobIDAmbiguousFallsBackToRunCompletion(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	jobs := `{"jobs":[
		{"id":456,"name":"verify","conclusion":"failure"},
		{"id":789,"name":"verify","conclusion":"failure"}
	]}`
	if err := os.WriteFile(filepath.Join(fixtures, "jobs.json"), []byte(jobs), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"in_progress","conclusion":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123"}
	_, _, err := p.fetchCIFailureLog(context.Background(), run, check)
	if !errors.Is(err, ErrCITransient) {
		t.Fatalf("erro = %v, esperado ErrCITransient", err)
	}
	if run.CIFix.LastJobID != "" {
		t.Fatalf("LastJobID deveria ficar vazio, foi %q", run.CIFix.LastJobID)
	}
}

func TestFetchCIFailureLogWaitsRunCompletion(t *testing.T) {
	logPath, fixtures, p, run := setupCIFixEnv(t)
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123"}

	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"in_progress","conclusion":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.fetchCIFailureLog(context.Background(), run, check); !errors.Is(err, ErrCITransient) {
		t.Fatalf("erro = %v, esperado ErrCITransient", err)
	}
	if calls := readGHCalls(t, logPath); strings.Contains(calls, "--log-failed") {
		t.Fatalf("não deveria baixar log em progresso: %q", calls)
	}

	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"completed","conclusion":"failure"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	logText, _, err := p.fetchCIFailureLog(context.Background(), run, check)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(logText) == "" {
		t.Fatal("log vazio após conclusão")
	}
	if calls := readGHCalls(t, logPath); !strings.Contains(calls, "--log-failed") {
		t.Fatalf("deveria baixar log concluído: %q", calls)
	}
}

func TestRemediateCIFailureInProgressDoesNotBlockOrCountRound(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("run 123 is still in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	_, err := p.remediateCIFailure(context.Background(), run, nil, nil, check, 0)
	if !errors.Is(err, ErrCITransient) {
		t.Fatalf("erro = %v, esperado ErrCITransient", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	if _, statErr := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "ci-blockers.md")); !os.IsNotExist(statErr) {
		t.Fatalf("ci-blockers.md não deveria existir: %v", statErr)
	}
	for _, event := range readCIFixEvents(t, p.Cfg.Root, run.ID) {
		if event["name"] == "ci.fix.blocked" {
			t.Fatalf("evento ci.fix.blocked não deveria existir: %+v", event)
		}
	}
	if run.CIFix.LastRunID != "123" {
		t.Fatalf("LastRunID = %q", run.CIFix.LastRunID)
	}
}

func TestFetchCIFailureLogPermanentError(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("HTTP 403: Forbidden\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	_, _, err := p.fetchCIFailureLog(context.Background(), run, check)
	if !errors.Is(err, ErrCIPermanent) {
		t.Fatalf("erro = %v, esperado ErrCIPermanent", err)
	}
}

func TestRemediateCIFailurePermanentErrorPauses(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("HTTP 403: Forbidden\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	_, err := p.remediateCIFailure(context.Background(), run, nil, nil, check, 0)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	events := readCIFixEvents(t, p.Cfg.Root, run.ID)
	var blocked map[string]any
	for _, event := range events {
		if event["name"] == "ci.fix.blocked" {
			blocked = event
		}
	}
	if blocked == nil {
		t.Fatal("evento ci.fix.blocked ausente")
	}
	if blocked["kind"] != "permanent" {
		t.Fatalf("kind = %v", blocked["kind"])
	}
}

func TestFetchCIFailureLogMissingURIIsPermanent(t *testing.T) {
	_, _, p, run := setupCIFixEnv(t)
	check := prCheck{Name: "verify"}
	_, _, err := p.fetchCIFailureLog(context.Background(), run, check)
	if !errors.Is(err, ErrCIPermanent) {
		t.Fatalf("erro = %v, esperado ErrCIPermanent", err)
	}
}

func TestCIFixTimeoutPausesWithAudit(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	p := newCIFixPipeline(t, root)
	run := newCIFixRun(worktree)
	run.CIFix.LastRunID = "123"
	run.CIFix.LastJobID = "456"

	reason := "timeout aguardando conclusão/log do CI: run 123 check verify job 456"
	err := p.pauseCIFixKind(run, "verify", "timeout", reason, "")
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}

	data, err := os.ReadFile(filepath.Join(worktree, ".aiw-run", "ci-blockers.md"))
	if err != nil {
		t.Fatal(err)
	}
	blockers := string(data)
	for _, want := range []string{reason, "Run AIW: run-test-1", "Run GitHub: 123", "Job GitHub: 456"} {
		if !strings.Contains(blockers, want) {
			t.Fatalf("ci-blockers.md sem %q:\n%s", want, blockers)
		}
	}

	var blocked map[string]any
	for _, event := range readCIFixEvents(t, root, run.ID) {
		if event["name"] == "ci.fix.blocked" {
			blocked = event
		}
	}
	if blocked == nil {
		t.Fatal("evento ci.fix.blocked ausente")
	}
	checks := map[string]string{
		"check":      "verify",
		"reason":     reason,
		"kind":       "timeout",
		"aiw_run_id": "run-test-1",
		"gh_run_id":  "123",
		"gh_job_id":  "456",
	}
	for key, want := range checks {
		if blocked[key] != want {
			t.Fatalf("evento[%q] = %v, esperado %q (evento=%+v)", key, blocked[key], want, blocked)
		}
	}
	if _, ok := blocked["time"]; !ok {
		t.Fatalf("evento sem time: %+v", blocked)
	}
	if _, ok := blocked["name"]; !ok {
		t.Fatalf("evento sem name: %+v", blocked)
	}
}
