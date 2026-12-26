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
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/ci"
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

func TestRemediateCIFailureInProgressDoesNotBlockOrCountRound(t *testing.T) {
	_, fixtures, p, run := setupCIFixEnv(t)
	if err := os.WriteFile(filepath.Join(fixtures, "log-error"), []byte("run 123 is still in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "job-log-error"), []byte("HTTP 500: Internal Server Error\n"), 0o644); err != nil {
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

func TestCIFixTimeoutPausesWithAudit(t *testing.T) {
	t.Parallel()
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
	for _, want := range []string{reason, "Run AIW: run-test-1", "Provider: github", "Run: 123", "Job: 456"} {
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
		"check":           "verify",
		"reason":          reason,
		"kind":            "timeout",
		"aiw_run_id":      "run-test-1",
		"provider":        "github",
		"provider_run_id": "123",
		"provider_job_id": "456",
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

type fakeCIProvider struct {
	mu     sync.Mutex
	calls  []ci.LogRequest
	result ci.LogResult
	err    error
}

func (f *fakeCIProvider) FetchFailureLog(_ context.Context, req ci.LogRequest) (ci.LogResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	return f.result, f.err
}

func (f *fakeCIProvider) requests() []ci.LogRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ci.LogRequest(nil), f.calls...)
}

func setupFakePRGH(t *testing.T, status prStatus) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(dir, "pr.json")
	if err := os.WriteFile(statusPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1 $2" = "pr view" ]; then
  cat "` + statusPath + `"
  exit 0
fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func newPausablePipeline(t *testing.T, root string, provider ci.LogProvider) *Pipeline {
	t.Helper()
	no := false
	cfg := &config.Config{
		Root: root,
		Delivery: config.DeliveryConfig{
			CIFix:          &no,
			RequiredChecks: []string{"verify"},
			CITimeout:      config.Duration(2 * time.Second),
			CIPollInterval: config.Duration(time.Millisecond),
		},
	}
	return &Pipeline{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CI: provider}
}

func failedPRStatus(url string) prStatus {
	return prStatus{
		State:     "OPEN",
		Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{
			{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: url},
		},
	}
}

func TestPauseNonAllowlistedCheckPersistsCILog(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	setupFakePRGH(t, failedPRStatus(url))
	now := time.Now().UTC()
	provider := &fakeCIProvider{result: ci.LogResult{
		Metadata: ci.LogMetadata{
			Provider:      "github",
			ProviderRunID: "123",
			ProviderJobID: "456",
			Check:         "verify",
			URL:           url,
			Conclusion:    "FAILURE",
			CapturedAt:    now,
		},
		Log:           "boom log",
		OriginalBytes: 8,
		Status:        "completed",
	}}
	p := newPausablePipeline(t, root, provider)
	run := &RunState{
		ID:       "run-test-1",
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	logPath := filepath.Join(root, ".aiw", "runs", run.ID, "ci-failure-verify.log")
	if _, statErr := os.Stat(logPath); statErr != nil {
		t.Fatalf("log canônico ausente: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(worktree, ".aiw-run", "ci-failure-verify.log")); statErr != nil {
		t.Fatalf("log no worktree ausente: %v", statErr)
	}
	entry, ok := run.CIFix.CILogs["verify"]
	if !ok {
		t.Fatal("CILogs[verify] ausente")
	}
	if entry.Path != logPath {
		t.Fatalf("Path = %q, esperado %q", entry.Path, logPath)
	}
	if entry.Provider != "github" || entry.ProviderRunID != "123" || entry.ProviderJobID != "456" {
		t.Fatalf("metadados = %+v", entry)
	}
	if entry.URL != url || entry.Conclusion != "FAILURE" {
		t.Fatalf("metadados = %+v", entry)
	}

	blockers, readErr := os.ReadFile(filepath.Join(root, ".aiw", "runs", run.ID, "ci-blockers.md"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, want := range []string{
		"Arquivo do log: " + logPath,
		"Provider: github",
		"Run: 123",
		"Job: 456",
		"Check URL: " + url,
		"Conclusão: FAILURE",
	} {
		if !strings.Contains(string(blockers), want) {
			t.Fatalf("ci-blockers.md sem %q:\n%s", want, blockers)
		}
	}
}

func TestPauseAtRoundLimitPersistsCILog(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	provider := &fakeCIProvider{result: ci.LogResult{
		Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "123", ProviderJobID: "456", Check: "verify", URL: url, Conclusion: "FAILURE", CapturedAt: time.Now().UTC()},
		Log:      "boom log",
	}}
	yes := true
	cfg := &config.Config{Root: root, Delivery: config.DeliveryConfig{
		CIFix:          &yes,
		CIFixChecks:    []string{"verify"},
		MaxCIFixRounds: 2,
	}}
	p := &Pipeline{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CI: provider}
	run := &RunState{
		ID:       "run-test-2",
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{Rounds: 2},
	}
	check := prCheck{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: url}

	_, err := p.remediateCIFailure(context.Background(), run, nil, nil, check, 0)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	logPath := filepath.Join(root, ".aiw", "runs", run.ID, "ci-failure-verify.log")
	if _, statErr := os.Stat(logPath); statErr != nil {
		t.Fatalf("log canônico ausente: %v", statErr)
	}
	if entry := run.CIFix.CILogs["verify"]; entry.Path != logPath {
		t.Fatalf("Path = %q, esperado %q", entry.Path, logPath)
	}
	blockers, readErr := os.ReadFile(filepath.Join(root, ".aiw", "runs", run.ID, "ci-blockers.md"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(blockers), "Arquivo do log: "+logPath) {
		t.Fatalf("ci-blockers.md sem caminho do log:\n%s", blockers)
	}
}

func TestPauseNonAllowlistedCheckWaitsTransientUntilTimeout(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	setupFakePRGH(t, failedPRStatus(url))
	provider := &fakeCIProvider{
		result: ci.LogResult{Status: "in_progress", Transient: true},
		err:    ci.ErrTransient,
	}
	no := false
	cfg := &config.Config{Root: root, Delivery: config.DeliveryConfig{
		CIFix:          &no,
		RequiredChecks: []string{"verify"},
		CITimeout:      config.Duration(2 * time.Second),
		CIPollInterval: config.Duration(time.Millisecond),
	}}
	p := &Pipeline{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CI: provider}
	run := &RunState{
		ID:       "run-test-3",
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	if len(provider.requests()) < 2 {
		t.Fatalf("provider deveria ser consultado mais de uma vez: %d", len(provider.requests()))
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
	if blocked["kind"] != "timeout" {
		t.Fatalf("kind = %v, esperado timeout", blocked["kind"])
	}
}

func TestPauseNonAllowlistedCheckSendsCheckURL(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123"
	status := prStatus{
		State:     "OPEN",
		Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{
			{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", TargetURL: url},
		},
	}
	setupFakePRGH(t, status)
	provider := &fakeCIProvider{result: ci.LogResult{Log: "boom log", Metadata: ci.LogMetadata{CapturedAt: time.Now().UTC()}}}
	p := newPausablePipeline(t, root, provider)
	run := &RunState{
		ID:       "run-test-4",
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); err == nil {
		t.Fatal("esperava pausa")
	}
	requests := provider.requests()
	if len(requests) == 0 {
		t.Fatal("provider não foi chamado")
	}
	req := requests[0]
	if req.CheckURL != url {
		t.Fatalf("CheckURL = %q, esperado %q", req.CheckURL, url)
	}
	if req.CheckName != "verify" || req.Conclusion != "FAILURE" {
		t.Fatalf("request = %+v", req)
	}
	if req.Workdir != worktree {
		t.Fatalf("Workdir = %q, esperado %q", req.Workdir, worktree)
	}
	if req.Repository != "o/r" {
		t.Fatalf("Repository = %q, esperado o/r", req.Repository)
	}
	if req.RunID != "" || req.JobID != "" {
		t.Fatalf("hints deveriam ser vazios: %+v", req)
	}
}
