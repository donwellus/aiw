package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
)

func TestCILogWaitBackoffFormula(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		CIPollInterval: config.Duration(10 * time.Second),
	}}}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 80 * time.Second}
	for i, expected := range want {
		if got := p.ciTransientBackoff(i + 1); got != expected {
			t.Fatalf("backoff(%d) = %s, esperado %s", i+1, got, expected)
		}
	}
	zeroPoll := &Pipeline{Cfg: &config.Config{}}
	if got := zeroPoll.ciTransientBackoff(1); got != 10*time.Second {
		t.Fatalf("poll zero deveria usar 10s: %s", got)
	}
	if got := (&Pipeline{Cfg: &config.Config{}}).ciTransientAttemptLimit(); got != 12 {
		t.Fatalf("limite default = %d, esperado 12", got)
	}
	if got := (&Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{MaxCIFixRounds: 3}}}).ciTransientAttemptLimit(); got != 12 {
		t.Fatalf("limite com 3 rodadas = %d, esperado 12", got)
	}
	if got := (&Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{MaxCIFixRounds: 1}}}).ciTransientAttemptLimit(); got != 4 {
		t.Fatalf("limite com 1 rodada = %d, esperado 4", got)
	}
}

func TestRecordCILogTransientResetsOnTargetChangeAndSuccess(t *testing.T) {
	_, _, p, run := setupCIFixEnv(t)
	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}

	if got := p.recordCILogTransient(run, check); got != 1 {
		t.Fatalf("tentativas = %d, esperado 1", got)
	}
	if got := p.recordCILogTransient(run, check); got != 2 {
		t.Fatalf("tentativas = %d, esperado 2", got)
	}
	first := run.CIFix.CILogWaits["verify"]
	if first.Attempts != 2 || first.FirstAttemptAt.IsZero() {
		t.Fatalf("estado = %+v", first)
	}

	run.CIFix.LastHead = "new-head"
	if got := p.recordCILogTransient(run, check); got != 1 {
		t.Fatalf("após mudar head, tentativas = %d, esperado 1", got)
	}
	if entry := run.CIFix.CILogWaits["verify"]; entry.Head != "new-head" || entry.Attempts != 1 {
		t.Fatalf("estado após head = %+v", entry)
	}

	check2 := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/999/job/888"}
	if got := p.recordCILogTransient(run, check2); got != 1 {
		t.Fatalf("após mudar URL, tentativas = %d, esperado 1", got)
	}
	if entry := run.CIFix.CILogWaits["verify"]; entry.URL != check2.DetailsURL || entry.Attempts != 1 {
		t.Fatalf("estado após URL = %+v", entry)
	}

	p.CI = &fakeCIProvider{result: ci.LogResult{
		Log:      "log ok\n",
		Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "999", ProviderJobID: "888", CapturedAt: time.Now().UTC()},
	}}
	if _, err := p.captureCIFailureLog(context.Background(), run, check2); err != nil {
		t.Fatal(err)
	}
	if len(run.CIFix.CILogWaits) != 0 {
		t.Fatalf("CILogWaits deveria zerar no sucesso: %+v", run.CIFix.CILogWaits)
	}
	loaded, err := LoadRun(p.Cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.CIFix.CILogWaits) != 0 {
		t.Fatalf("CILogWaits persistido deveria zerar: %+v", loaded.CIFix.CILogWaits)
	}
}

func deliveryStatusEvents(t *testing.T, root, runID string) []string {
	t.Helper()
	var statuses []string
	for _, event := range readCIFixEvents(t, root, runID) {
		if event["name"] == "delivery.status" {
			status, _ := event["status"].(string)
			statuses = append(statuses, status)
		}
	}
	return statuses
}

func TestAwaitAndMergePRTransientLogBackoffLimitPausesOnce(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	setupFakePRGH(t, failedPRStatus(url))
	provider := &fakeCIProvider{
		result: ci.LogResult{Transient: true, Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "123", ProviderJobID: "456"}},
		err:    ci.ErrTransient,
	}
	yes := true
	cfg := &config.Config{Root: root, Delivery: config.DeliveryConfig{
		CIFix:          &yes,
		CIFixChecks:    []string{"verify"},
		RequiredChecks: []string{"verify"},
		MaxCIFixRounds: 1,
		CITimeout:      config.Duration(2 * time.Second),
		CIPollInterval: config.Duration(time.Millisecond),
	}}
	p := &Pipeline{Cfg: cfg, CI: provider, CheckProvider: &stubCIProvider{Status: failedPRStatus(url)}}
	run := &RunState{
		ID:       "run-ci-transient-limit",
		Repo:     root,
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	if calls := len(provider.requests()); calls != 4 {
		t.Fatalf("provider chamado %d vez(es), esperado 4", calls)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	entry := loaded.CIFix.CILogWaits["verify"]
	if entry.Attempts != 4 || !entry.Paused || entry.PauseReason == "" {
		t.Fatalf("estado persistido = %+v", entry)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 {
		t.Fatalf("ci.fix.blocked = %+v, esperado 1", blocked)
	}
	if blocked[0]["kind"] != "timeout" || blocked[0]["check"] != "verify" {
		t.Fatalf("blocked = %+v", blocked[0])
	}
	reason, _ := blocked[0]["reason"].(string)
	for _, want := range []string{"run 123", "verify", "job 456", "limite de 4"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason sem %q: %q", want, reason)
		}
	}
	if _, statErr := os.Stat(filepath.Join(worktree, ".aiw-run", "ci-blockers.md")); statErr != nil {
		t.Fatalf("ci-blockers.md ausente: %v", statErr)
	}
	statuses := deliveryStatusEvents(t, root, run.ID)
	for _, status := range statuses {
		if status == "remediating" {
			t.Fatalf("delivery.status não deveria alternar para remediating: %v", statuses)
		}
	}
	if len(statuses) != 2 || statuses[0] != DeliveryStatusWaitingCI || statuses[1] != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery.status = %v, esperado [%s %s]", statuses, DeliveryStatusWaitingCI, DeliveryStatusNeedsDecision)
	}
}

func TestAwaitAndMergePRTransientLogDeadlinePauses(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	setupFakePRGH(t, failedPRStatus(url))
	provider := &fakeCIProvider{result: ci.LogResult{Transient: true}, err: ci.ErrTransient}
	yes := true
	cfg := &config.Config{Root: root, Delivery: config.DeliveryConfig{
		CIFix:          &yes,
		CIFixChecks:    []string{"verify"},
		RequiredChecks: []string{"verify"},
		MaxCIFixRounds: 3,
		CIPollInterval: config.Duration(20 * time.Millisecond),
		CITimeout:      config.Duration(30 * time.Millisecond),
	}}
	p := &Pipeline{Cfg: cfg, CI: provider, CheckProvider: &stubCIProvider{Status: failedPRStatus(url)}}
	run := &RunState{
		ID:       "run-ci-transient-deadline",
		Repo:     root,
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	entry := run.CIFix.CILogWaits["verify"]
	if entry.Attempts >= 12 || !entry.Paused {
		t.Fatalf("estado = %+v, esperado pausa antes do limite de 12", entry)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "timeout" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
	reason, _ := blocked[0]["reason"].(string)
	for _, want := range []string{"run 123", "verify", "job 456"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason sem %q: %q", want, reason)
		}
	}
}

func newTransientLogPollFixture(t *testing.T, runID string, manual bool) *deliveryPollFixture {
	t.Helper()
	var f *deliveryPollFixture
	if manual {
		f = newManualDeliveryPollFixture(t, runID)
	} else {
		f = newDeliveryPollFixture(t, runID)
	}
	yes := true
	f.cfg.Delivery.CIFix = &yes
	f.cfg.Delivery.CIFixChecks = []string{"verify"}
	f.cfg.Delivery.MaxCIFixRounds = 1
	f.cfg.Delivery.CIPollInterval = config.Duration(10 * time.Second)
	f.pipeline.CI = &fakeCIProvider{
		result: ci.LogResult{Transient: true, Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "123", ProviderJobID: "456"}},
		err:    ci.ErrTransient,
	}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}},
	}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestDeliveryPollManualTransientLogKeepsStatusStable(t *testing.T) {
	t.Parallel()
	f := newTransientLogPollFixture(t, "run-poll-manual-transient-log", true)
	provider := f.pipeline.CI.(*fakeCIProvider)

	first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if first.Result != DeliveryPollChecksPending {
		t.Fatalf("primeira = %+v", first)
	}
	if calls := len(provider.requests()); calls != 1 {
		t.Fatalf("provider chamado %d vez(es), esperado 1", calls)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI {
		t.Fatalf("delivery.status = %q", loaded.Delivery.Status)
	}
	entry := loaded.CIFix.CILogWaits["verify"]
	if entry.Attempts != 1 || !entry.NextAttemptAt.After(time.Now()) {
		t.Fatalf("estado = %+v", entry)
	}

	second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery 2: %v", err)
	}
	if second.Result != DeliveryPollChecksPending {
		t.Fatalf("segunda = %+v", second)
	}
	if calls := len(provider.requests()); calls != 1 {
		t.Fatalf("provider não deveria ser chamado no backoff: %d", calls)
	}
	loaded = f.reload(t)
	if loaded.CIFix.CILogWaits["verify"].Attempts != 1 {
		t.Fatalf("attempts = %d, esperado 1", loaded.CIFix.CILogWaits["verify"].Attempts)
	}
	statuses := deliveryStatusEvents(t, f.cfg.Root, f.run.ID)
	if len(statuses) != 1 || statuses[0] != DeliveryStatusWaitingCI {
		t.Fatalf("delivery.status = %v, esperado apenas waiting_ci na classificação do legado", statuses)
	}
	for _, event := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if event["name"] == "delivery.manual_review" {
			t.Fatalf("delivery.manual_review não deveria ser emitido: %+v", event)
		}
	}
}

func forceNextAttemptNow(t *testing.T, f *deliveryPollFixture) {
	t.Helper()
	loaded := f.reload(t)
	entry, ok := loaded.CIFix.CILogWaits["verify"]
	if !ok {
		return
	}
	entry.NextAttemptAt = time.Now().Add(-time.Second)
	loaded.CIFix.CILogWaits["verify"] = entry
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryPollManualTransientLogLimitPausesOnce(t *testing.T) {
	t.Parallel()
	f := newTransientLogPollFixture(t, "run-poll-manual-transient-limit", true)
	f.cfg.Delivery.CIPollInterval = config.Duration(time.Millisecond)
	provider := f.pipeline.CI.(*fakeCIProvider)

	for i := 0; i < 4; i++ {
		if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err != nil {
			t.Fatalf("PollDelivery %d: %v", i+1, err)
		}
		forceNextAttemptNow(t, f)
	}
	loaded := f.reload(t)
	if loaded.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", loaded.CIFix.Rounds)
	}
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery.status = %q", loaded.Delivery.Status)
	}
	entry := loaded.CIFix.CILogWaits["verify"]
	if entry.Attempts != 4 || !entry.Paused {
		t.Fatalf("estado = %+v", entry)
	}
	blocked := blockerEvents(t, f.cfg.Root, f.run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "timeout" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
	reason, _ := blocked[0]["reason"].(string)
	for _, want := range []string{"run 123", "verify", "job 456"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason sem %q: %q", want, reason)
		}
	}
	if _, err := os.Stat(filepath.Join(f.run.Worktree, ".aiw-run", "ci-blockers.md")); err != nil {
		t.Fatalf("ci-blockers.md ausente: %v", err)
	}
	if calls := len(provider.requests()); calls != 4 {
		t.Fatalf("provider chamado %d vez(es), esperado 4", calls)
	}

	fifth, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery 5: %v", err)
	}
	if fifth.Result != DeliveryPollNeedsDecision {
		t.Fatalf("quinta = %+v", fifth)
	}
	if calls := len(provider.requests()); calls != 4 {
		t.Fatalf("provider não deveria ser chamado após pausa: %d", calls)
	}
	if blocked := blockerEvents(t, f.cfg.Root, f.run.ID); len(blocked) != 1 {
		t.Fatalf("ci.fix.blocked repetido: %+v", blocked)
	}
}

func TestDeliveryPollDelegatedTransientLogKeepsPRReview(t *testing.T) {
	t.Parallel()
	f := newTransientLogPollFixture(t, "run-poll-delegated-transient-log", false)
	provider := f.pipeline.CI.(*fakeCIProvider)

	for i := 0; i < 2; i++ {
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery %d: %v", i+1, err)
		}
		if result.Result != DeliveryPollChecksPending {
			t.Fatalf("resultado %d = %+v", i+1, result)
		}
		forceNextAttemptNow(t, f)
	}
	if calls := len(provider.requests()); calls != 2 {
		t.Fatalf("provider chamado %d vez(es), esperado 2", calls)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery.status = %q, esperado awaiting_review", loaded.Delivery.Status)
	}
	if loaded.CIFix.CILogWaits["verify"].Attempts != 2 {
		t.Fatalf("attempts = %d, esperado 2", loaded.CIFix.CILogWaits["verify"].Attempts)
	}
	if got := len(deliveryStatusEvents(t, f.cfg.Root, f.run.ID)); got != 0 {
		t.Fatalf("delivery.status emitido %d vez(es)", got)
	}
	for _, event := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if event["name"] == "delivery.pr_review" {
			t.Fatalf("delivery.pr_review não deveria ser emitido: %+v", event)
		}
	}
}

func TestPRReviewPassRequestedResetsCILogWait(t *testing.T) {
	t.Parallel()
	const failureURL = "https://github.com/owner/repo/actions/runs/1/job/2"

	env := newCIFixPushEnv(t, "run-ci-wait-reset-requested", []string{"verify"}, []string{"verify"})
	env.cfg.Delivery.MaxCIFixRounds = 1
	env.run.CIFix = &CIFixState{}
	env.run.CIFix.CILogWaits = map[string]CILogWaitState{
		"verify": {
			Check:          "verify",
			URL:            failureURL,
			Head:           env.run.CIFix.LastHead,
			Attempts:       4,
			FirstAttemptAt: time.Now().UTC(),
			Paused:         true,
			PauseReason:    "timeout anterior",
		},
	}
	env.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: failureURL}},
	}
	out, err := env.p.prReviewPass(context.Background(), env.run, env.trace, 0, true, passRequested)
	if err != nil {
		t.Fatalf("prReviewPass: %v", err)
	}
	if !out.Changed || out.Result != DeliveryPollChanged {
		t.Fatalf("out = %+v", out)
	}
	if env.run.CIFix.Rounds != 1 {
		t.Fatalf("Rounds = %d, esperado 1", env.run.CIFix.Rounds)
	}
	if len(env.run.CIFix.CILogWaits) != 0 {
		t.Fatalf("CILogWaits não zerado: %+v", env.run.CIFix.CILogWaits)
	}
	pushed := findPRJSONEvent(prJSONDeliveryEvents(t, env.cfg, env.run.ID), "ci.fix.pushed")
	if len(pushed) != 1 || pushed[0]["check"] != "verify" {
		t.Fatalf("ci.fix.pushed = %+v", pushed)
	}

	periodic := newCIFixPushEnv(t, "run-ci-wait-reset-periodic", []string{"verify"}, []string{"verify"})
	periodic.cfg.Delivery.MaxCIFixRounds = 1
	periodic.run.CIFix = &CIFixState{}
	periodic.run.CIFix.CILogWaits = map[string]CILogWaitState{
		"verify": {
			Check:          "verify",
			URL:            failureURL,
			Head:           periodic.run.CIFix.LastHead,
			Attempts:       4,
			FirstAttemptAt: time.Now().UTC(),
			Paused:         true,
			PauseReason:    "timeout anterior",
		},
	}
	periodic.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: failureURL}},
	}
	if _, err := periodic.p.prReviewPass(context.Background(), periodic.run, periodic.trace, 0, false, passPeriodic); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("prReviewPass periódico: err = %v, esperado ErrDeliveryPending", err)
	}
	if periodic.run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", periodic.run.CIFix.Rounds)
	}
	if calls := len(periodic.ci.requests()); calls != 0 {
		t.Fatalf("provider não deveria ser chamado: %d", calls)
	}
	if blocked := blockerEvents(t, periodic.cfg.Root, periodic.run.ID); len(blocked) != 0 {
		t.Fatalf("ci.fix.blocked repetido: %+v", blocked)
	}
}

func TestCIJobLogAPIToFixWhenAnotherJobInProgress(t *testing.T) {
	env := newCIFixPushEnv(t, "run-ci-188", []string{"lint"}, []string{"lint", "test (macos-latest, go stable)"})
	logPath, fixtures := setupFakeCIFixGH(t)
	if err := os.WriteFile(filepath.Join(fixtures, "job-log.txt"), []byte("lint: erro\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "status.json"), []byte(`{"status":"in_progress","conclusion":""}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env.p.CI = nil
	env.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{
			{Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/owner/repo/actions/runs/51853234795/job/160310750323"},
			{Name: "test (macos-latest, go stable)", Status: "IN_PROGRESS", DetailsURL: "https://github.com/owner/repo/actions/runs/51853234795/job/160310750324"},
		},
	}

	out, err := env.p.prReviewPass(context.Background(), env.run, env.trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass: %v", err)
	}
	if !out.Changed || out.Result != DeliveryPollChanged {
		t.Fatalf("out = %+v", out)
	}
	if env.run.CIFix.Rounds != 1 {
		t.Fatalf("Rounds = %d, esperado 1", env.run.CIFix.Rounds)
	}
	if calls := readGHCalls(t, logPath); !strings.Contains(calls, "api repos/owner/repo/actions/jobs/160310750323/logs") {
		t.Fatalf("API de logs do job do lint não chamada: %q", calls)
	}
	events := prJSONDeliveryEvents(t, env.cfg, env.run.ID)
	pushed := findPRJSONEvent(events, "ci.fix.pushed")
	if len(pushed) != 1 || pushed[0]["check"] != "lint" {
		t.Fatalf("ci.fix.pushed = %+v", pushed)
	}
	if blocked := findPRJSONEvent(events, "ci.fix.blocked"); len(blocked) != 0 {
		t.Fatalf("ci.fix.blocked inesperado: %+v", blocked)
	}
	statuses := deliveryStatusEvents(t, env.cfg.Root, env.run.ID)
	remediating := 0
	for _, status := range statuses {
		if status == "remediating" {
			remediating++
		}
		if status == DeliveryStatusFixing || status == DeliveryStatusAnswering {
			t.Fatalf("correção de CI não deveria passar por %s: %v", status, statuses)
		}
	}
	if remediating != 1 {
		t.Fatalf("delivery.status remediating = %d em %v; esperado 1 (rodada real)", remediating, statuses)
	}
	if !containsSubsequence(statuses, []string{DeliveryStatusWaitingCI, DeliveryStatusRemediating, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v, esperado waiting_ci -> remediating -> waiting_ci", statuses)
	}
	if _, err := os.Stat(filepath.Join(env.run.Worktree, "ci-fix-change.txt")); err != nil {
		t.Fatalf("alteração do corretor ausente: %v", err)
	}
}

func TestTransientCaptureDoesNotCountRoundOrEmitRepeatedStatus(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	url := "https://github.com/o/r/actions/runs/123/job/456"
	setupFakePRGH(t, failedPRStatus(url))
	no := false
	cfg := &config.Config{Root: root, Delivery: config.DeliveryConfig{
		CIFix:          &no,
		RequiredChecks: []string{"verify"},
		CITimeout:      config.Duration(2 * time.Second),
		CIPollInterval: config.Duration(time.Millisecond),
	}}
	calls := 0
	provider := &routingCIProvider{fetch: func(req ci.LogRequest) (ci.LogResult, error) {
		calls++
		if calls <= 2 {
			return ci.LogResult{Transient: true}, ci.ErrTransient
		}
		return ci.LogResult{Log: "log final\n", Metadata: ci.LogMetadata{Provider: "github", ProviderRunID: "123", ProviderJobID: "456"}}, nil
	}}
	p := &Pipeline{Cfg: cfg, CI: provider, CheckProvider: &stubCIProvider{Status: failedPRStatus(url)}}
	run := &RunState{
		ID:       "run-ci-nonallow-transient",
		Repo:     root,
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if calls != 3 {
		t.Fatalf("provider chamado %d vez(es), esperado 3", calls)
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	if len(run.CIFix.CILogWaits) != 0 {
		t.Fatalf("CILogWaits deveria zerar no sucesso: %+v", run.CIFix.CILogWaits)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "blocked" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".aiw", "runs", run.ID, "ci-failure-verify.log")); statErr != nil {
		t.Fatalf("log persistido ausente: %v", statErr)
	}
	statuses := deliveryStatusEvents(t, root, run.ID)
	if len(statuses) != 2 || statuses[0] != DeliveryStatusWaitingCI || statuses[1] != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery.status = %v, esperado [%s %s]", statuses, DeliveryStatusWaitingCI, DeliveryStatusNeedsDecision)
	}
}
