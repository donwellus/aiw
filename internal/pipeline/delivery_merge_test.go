package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

type mergeSeamCapture struct {
	Calls  [][]string
	Stderr string
	Err    error
}

func installMergeSeam(p *Pipeline) *mergeSeamCapture {
	capture := &mergeSeamCapture{}
	p.mergePRFn = func(ctx context.Context, dir string, args []string) (string, string, error) {
		_ = ctx
		_ = dir
		capture.Calls = append(capture.Calls, append([]string(nil), args...))
		if capture.Err != nil {
			return "", capture.Stderr, capture.Err
		}
		return "", "", nil
	}
	return capture
}

func (c *mergeSeamCapture) mergeCalls() [][]string {
	var calls [][]string
	for _, args := range c.Calls {
		if len(args) >= 2 && args[0] == "pr" && args[1] == "merge" {
			calls = append(calls, args)
		}
	}
	return calls
}

func boolPtr(value bool) *bool {
	return &value
}

func TestMergeModeHelpers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		merge      string
		method     string
		wantMode   string
		wantAuto   bool
		wantDeleg  bool
		wantMethod string
	}{
		{merge: "auto", method: "merge", wantMode: MergeModeAuto, wantAuto: true, wantMethod: "merge"},
		{merge: " AUTO ", method: "rebase", wantMode: MergeModeAuto, wantAuto: true, wantMethod: "rebase"},
		{merge: "manual", method: "", wantMode: MergeModeManual, wantMethod: "squash"},
		{merge: "delegated", method: "squash", wantMode: MergeModeDelegated, wantDeleg: true, wantMethod: "squash"},
		{merge: " DELEGATED ", method: "bogus", wantMode: MergeModeDelegated, wantDeleg: true, wantMethod: "squash"},
		{merge: "", method: "merge", wantMode: MergeModeManual, wantMethod: "merge"},
	}
	for _, tc := range cases {
		p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{Merge: tc.merge, Method: tc.method}}}
		if got := p.mergeMode(); got != tc.wantMode {
			t.Fatalf("mergeMode(%q) = %q, esperado %q", tc.merge, got, tc.wantMode)
		}
		if got := p.autoMerge(); got != tc.wantAuto {
			t.Fatalf("autoMerge(%q) = %v, esperado %v", tc.merge, got, tc.wantAuto)
		}
		if got := p.delegatedMerge(); got != tc.wantDeleg {
			t.Fatalf("delegatedMerge(%q) = %v, esperado %v", tc.merge, got, tc.wantDeleg)
		}
		if got := p.mergeMethod(); got != tc.wantMethod {
			t.Fatalf("mergeMethod(%q) = %q, esperado %q", tc.method, got, tc.wantMethod)
		}
	}
	if (&Pipeline{}).mergeMode() != MergeModeManual || (&Pipeline{}).mergeMethod() != "squash" {
		t.Fatal("helpers deveriam ser nil-safe")
	}
}

func TestDeliveryStateAutoMergeJSON(t *testing.T) {
	t.Parallel()
	legacy := []byte(`{"provider":"github","kind":"pull_request","status":"pr_review"}`)
	var delivery DeliveryState
	if err := json.Unmarshal(legacy, &delivery); err != nil {
		t.Fatalf("run.json antigo não carregou: %v", err)
	}
	if delivery.AutoMergeEnabled || delivery.AutoMergeMethod != "" || !delivery.AutoMergeEnabledAt.IsZero() {
		t.Fatalf("estado antigo carregou auto-merge inesperado: %+v", delivery)
	}
	encoded, err := json.Marshal(DeliveryState{Status: DeliveryStatusPRReview})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"auto_merge_enabled":true`) || strings.Contains(string(encoded), `"auto_merge_method"`) {
		t.Fatalf("omitempty não aplicado: %s", encoded)
	}
	withAuto, err := json.Marshal(DeliveryState{
		Status:             DeliveryStatusAutoMergeEnabled,
		AutoMergeEnabled:   true,
		AutoMergeMethod:    "squash",
		AutoMergeEnabledAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"auto_merge_enabled":true`, `"auto_merge_method":"squash"`, `"auto_merge_enabled_at":"2026-01-02T03:04:05Z"`} {
		if !strings.Contains(string(withAuto), fragment) {
			t.Fatalf("json sem %s: %s", fragment, withAuto)
		}
	}
}

func TestRecordPRMergedIdempotent(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	_ = root
	cfg.Delivery.Merge = "delegated"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-record-merged", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/10"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	changed, err := p.recordPRMerged(context.Background(), run, prStatus{})
	if err != nil || !changed {
		t.Fatalf("recordPRMerged = %v, %v", changed, err)
	}
	if !run.PRMerged || run.Delivery.Status != DeliveryStatusMerged || run.Delivery.MergedAt.IsZero() {
		t.Fatalf("run não reconciliada: %+v %+v", run, run.Delivery)
	}
	if run.Status == "succeeded" {
		t.Fatal("recordPRMerged não deve marcar a run como succeeded")
	}
	changed, err = p.recordPRMerged(context.Background(), run, prStatus{})
	if err != nil || changed {
		t.Fatalf("segunda chamada = %v, %v; esperado idempotente", changed, err)
	}
	events := readCIFixEvents(t, cfg.Root, run.ID)
	counts := map[string]int{}
	for _, event := range events {
		name, _ := event["name"].(string)
		counts[name]++
	}
	if counts["delivery.merged"] != 1 || counts["pr.merged"] != 1 {
		t.Fatalf("eventos duplicados: %+v", counts)
	}
	if counts["run.succeeded"] != 0 {
		t.Fatalf("run.succeeded não deveria ser emitido: %+v", counts)
	}
}

func TestValidateCompletionDelegatedRequiresMerged(t *testing.T) {
	t.Parallel()
	cases := []struct {
		merge   string
		merged  bool
		wantErr bool
	}{
		{merge: "delegated", merged: false, wantErr: true},
		{merge: "delegated", merged: true},
		{merge: "auto", merged: false, wantErr: true},
		{merge: "manual", merged: false},
	}
	for _, tc := range cases {
		p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{Merge: tc.merge}}}
		run := &RunState{DeliveryMode: DeliveryModePR, PRURL: "https://github.com/o/r/pull/1", PRMerged: tc.merged}
		err := p.validateCompletion(run)
		if tc.wantErr && !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("%s/%v: err = %v", tc.merge, tc.merged, err)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("%s/%v: err inesperado = %v", tc.merge, tc.merged, err)
		}
	}
}

func newMergeModeFixture(t *testing.T, merge, runID string) (*Pipeline, *config.Config, *RunState, *mergeSeamCapture, *stubCIProvider) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = merge
	cfg.Delivery.RequireCI = boolPtr(false)
	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/33"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusOpen}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}}
	p.CheckProvider = stub
	seam := installMergeSeam(p)
	return p, cfg, run, seam, stub
}

func TestMergePRManualOpenDoesNotMerge(t *testing.T) {
	t.Parallel()
	p, _, run, seam, _ := newMergeModeFixture(t, "manual", "run-manual-open")
	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("MergePR = %v; esperado ErrDeliveryPending", err)
	}
	if !strings.Contains(err.Error(), "faça merge no host") {
		t.Fatalf("mensagem sem orientação de merge no host: %v", err)
	}
	if len(seam.Calls) != 0 {
		t.Fatalf("manual não deveria chamar gh pr merge: %+v", seam.Calls)
	}
}

func TestMergePRManualMergedReconciles(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "manual", "run-manual-merged")
	stub.Status = prStatus{State: "MERGED", Mergeable: "MERGEABLE"}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não reconciliada: %+v %+v", loaded, loaded.Delivery)
	}
	if len(seam.Calls) != 0 {
		t.Fatalf("manual não deveria chamar gh pr merge: %+v", seam.Calls)
	}
	lastEvent(t, cfg.Root, run.ID, "delivery.merged")
}

func TestMergePRAutoStillMerges(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, _ := newMergeModeFixture(t, "auto", "run-auto-merge")
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("chamadas de merge = %+v", calls)
	}
	got := strings.Join(calls[0], " ")
	if !strings.Contains(got, "--squash") || strings.Contains(got, "--auto") || strings.Contains(got, "--admin") {
		t.Fatalf("merge auto inesperado: %q", got)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não concluída: %+v %+v", loaded, loaded.Delivery)
	}
}

func TestDelegatedLocalModeInert(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "delegated"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if p.autoMerge() || !p.delegatedMerge() {
		t.Fatalf("helpers: auto=%v delegated=%v", p.autoMerge(), p.delegatedMerge())
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Delivery == nil || run.Delivery.Status != DeliveryStatusManualReview || run.PRURL != "" {
		t.Fatalf("entrega local alterada: %+v %q", run.Delivery, run.PRURL)
	}
}

// reviewTestSource implementa Source e PullRequestReviewer para testes sem rede.
type reviewTestSource struct {
	review  source.PullRequestReview
	replies []string
}

func (s *reviewTestSource) Name() string      { return "review-test" }
func (s *reviewTestSource) Caps() source.Caps { return source.Caps{} }
func (s *reviewTestSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (s *reviewTestSource) Fetch(context.Context, source.Ref) (*source.Task, error) {
	return nil, errors.New("fetch não deveria ser chamado")
}
func (s *reviewTestSource) ReadPullRequestReview(context.Context, source.PullRequest) (*source.PullRequestReview, error) {
	review := s.review
	return &review, nil
}
func (s *reviewTestSource) ReplyPullRequestFeedback(_ context.Context, _ source.PullRequest, _ source.PullRequestFeedback, body string) error {
	s.replies = append(s.replies, body)
	return nil
}

func TestDelegatedPRCreationReturnsPending(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "delegated"
	cfg.Delivery.ExternalReview = "require"
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/88")
	mergeSeam := installMergeSeam(p)
	stub := &stubCIProvider{StatusFn: func(context.Context, *RunState) (prStatus, error) {
		return prStatus{}, errors.New("pipeline não deveria consultar CI na abertura")
	}}
	p.CheckProvider = stub
	p.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return nil, errors.New("reviewer não deveria ser chamado na abertura do PR")
	}

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if seam.Calls != 1 || stub.ChecksCalls != 0 || len(mergeSeam.Calls) != 0 {
		t.Fatalf("abertura chamou CI/merge: pr=%d checks=%d merge=%+v", seam.Calls, stub.ChecksCalls, mergeSeam.Calls)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Delivery == nil || run.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.ExternalReview != nil && len(run.ExternalReview.Processed) != 0 {
		t.Fatalf("review externo processado na abertura: %+v", run.ExternalReview)
	}
	event := lastEvent(t, cfg.Root, run.ID, "delivery.pr_review")
	if event["pr_url"] != run.PRURL {
		t.Fatalf("evento = %+v", event)
	}
}

func TestEnsurePRReviewIdempotentForLegacyStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		status      string
		pending     bool
		wantRaw     string
		wantEvent   bool
		wantStarted string
	}{
		{name: "awaiting_review", status: DeliveryStatusAwaitingReview, wantRaw: DeliveryStatusAwaitingReview},
		{name: "legacy_pr_review", status: DeliveryStatusPRReview, wantRaw: DeliveryStatusPRReview},
		{name: "legacy_manual_review", status: DeliveryStatusManualReview, wantRaw: DeliveryStatusManualReview},
		{name: "legacy_pr_review_pending", status: DeliveryStatusPRReview, pending: true, wantRaw: DeliveryStatusPRReview},
		{name: "legacy_manual_review_pending", status: DeliveryStatusManualReview, pending: true, wantRaw: DeliveryStatusManualReview},
		{name: "open", status: DeliveryStatusOpen, wantRaw: DeliveryStatusAwaitingReview, wantEvent: true, wantStarted: DeliveryStatusAwaitingReview},
		{name: "raw_needs_decision", status: DeliveryStatusNeedsDecision, wantRaw: DeliveryStatusAwaitingReview, wantEvent: true, wantStarted: DeliveryStatusAwaitingReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Root: t.TempDir()}
			run := &RunState{
				ID:           "run-ensure-review-" + tc.name,
				DeliveryMode: DeliveryModePR,
				PRURL:        "https://github.com/o/r/pull/1",
				Status:       "paused",
				Delivery: &DeliveryState{
					Provider: "github",
					Kind:     "pull_request",
					URL:      "https://github.com/o/r/pull/1",
					Status:   tc.status,
				},
			}
			if tc.pending {
				run.ExternalReview = &ExternalReviewState{PendingDecision: []string{"c1"}}
			}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			p := New(cfg)
			p.ensurePRReviewWithReason(run, "motivo")
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Delivery.Status != tc.wantRaw {
				t.Fatalf("delivery.status = %q, esperado %q", loaded.Delivery.Status, tc.wantRaw)
			}
			events := readCIFixEvents(t, cfg.Root, run.ID)
			prReviewEvents := 0
			startedAwaiting := false
			for _, ev := range events {
				if ev["name"] == "delivery.pr_review" {
					prReviewEvents++
				}
				if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusAwaitingReview {
					startedAwaiting = true
				}
			}
			if tc.wantEvent {
				if prReviewEvents != 1 {
					t.Fatalf("delivery.pr_review emitido %d vez(es), esperado 1", prReviewEvents)
				}
				if !startedAwaiting {
					t.Fatal("transição para awaiting_review não emitida")
				}
			} else if prReviewEvents != 0 || len(events) != 0 {
				t.Fatalf("estado idempotente não deveria emitir eventos: %+v", events)
			}
		})
	}
}

func TestGithubProviderAutoMergeOnlyForDelegated(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %q
case "$*" in
  *autoMergeRequest*) echo '{"autoMergeRequest":{"enabledAt":"2026-01-02T03:04:05Z","mergeMethod":"SQUASH"}}' ;;
  *) echo '{}' ;;
esac
`, logPath)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	p := newResumePipeline(t, t.TempDir(), nil)
	provider := &githubCIProvider{p: p}
	run := newResumeRun(t.TempDir(), "")

	status := prStatus{}
	provider.enrichAutoMerge(context.Background(), run, &status)
	if status.AutoMergeRequest != nil {
		t.Fatalf("manual não deveria consultar auto-merge: %+v", status.AutoMergeRequest)
	}
	if data, err := os.ReadFile(logPath); err == nil && strings.TrimSpace(string(data)) != "" {
		t.Fatalf("gh chamado em manual: %s", data)
	}

	p.Cfg.Delivery.Merge = "delegated"
	status = prStatus{}
	provider.enrichAutoMerge(context.Background(), run, &status)
	if status.AutoMergeRequest == nil {
		t.Fatal("delegated deveria enriquecer autoMergeRequest")
	}
	if status.AutoMergeRequest.MergeMethod != "squash" || status.AutoMergeRequest.EnabledAt != "2026-01-02T03:04:05Z" {
		t.Fatalf("autoMergeRequest = %+v", status.AutoMergeRequest)
	}
}

func TestDelegatedRequiresApproval(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"", "REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		t.Run(decision, func(t *testing.T) {
			p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-"+strings.ToLower(strings.ReplaceAll(decision, "_", "-")))
			stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: decision}
			err := p.MergePR(context.Background(), run.ID)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("MergePR = %v; esperado ErrDeliveryPending", err)
			}
			if len(seam.mergeCalls()) != 0 {
				t.Fatalf("sem aprovação não deveria chamar merge: %+v", seam.Calls)
			}
			loaded, loadErr := LoadRun(cfg, run.ID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.PRMerged {
				t.Fatalf("delivery = %+v pr_merged=%v", loaded.Delivery, loaded.PRMerged)
			}
		})
	}
}

func TestDelegatedChangesRequestedProcessesFeedback(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-feedback")
	cfg.Delivery.ExternalReview = "consume"
	reviewer := &reviewTestSource{review: source.PullRequestReview{
		Decision: "CHANGES_REQUESTED",
		Feedback: []source.PullRequestFeedback{{ID: "review:1", Kind: "review", Body: "ajuste pequeno", Author: "reviewer"}},
	}}
	p.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return reviewer, nil
	}
	p.CheckProvider = stub
	stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED"}
	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("MergePR = %v; esperado pendente", err)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.ExternalReview == nil || len(loaded.ExternalReview.Processed) != 1 || loaded.ExternalReview.Processed[0] != "review:1" {
		t.Fatalf("feedback não processado: %+v", loaded.ExternalReview)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("CHANGES_REQUESTED não deveria armar merge: %+v", seam.Calls)
	}
}

func TestDelegatedCIFailureDoesNotEnable(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-ci-fail")
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	stub.Status = prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "APPROVED",
		StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}
	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("MergePR = %v; esperado pendente", err)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("CI vermelho não deveria armar auto-merge: %+v", seam.Calls)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
		loaded.Delivery.DecisionBlocker != DecisionBlockerCI || loaded.Delivery.AutoMergeEnabled || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if !strings.Contains(err.Error(), "verify") {
		t.Fatalf("motivo sem o check: %v", err)
	}
}

func TestDelegatedMergedPRReconciles(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-merged")
	stub.Status = prStatus{State: "MERGED", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("PR já mergeado não deveria chamar merge: %+v", seam.Calls)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não reconciliada: %+v %+v", loaded, loaded.Delivery)
	}
	event := lastEvent(t, cfg.Root, run.ID, "delivery.merged")
	if method, _ := event["method"].(string); method != "squash" {
		t.Fatalf("método do evento = %q", method)
	}
}

func TestDelegatedAlreadyArmedDoesNotRepeat(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-armed")
	stub.Status = prStatus{
		State:            "OPEN",
		Mergeable:        "MERGEABLE",
		ReviewDecision:   "APPROVED",
		AutoMergeRequest: &prAutoMergeRequest{EnabledAt: "2026-01-02T03:04:05Z", MergeMethod: "SQUASH"},
	}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR 1: %v", err)
	}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR 2: %v", err)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("auto-merge já armado não deveria repetir comando: %+v", seam.Calls)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Delivery.AutoMergeEnabled || loaded.Delivery.AutoMergeMethod != "squash" || loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled {
		t.Fatalf("estado de auto-merge = %+v", loaded.Delivery)
	}
	count := 0
	for _, event := range readCIFixEvents(t, cfg.Root, run.ID) {
		if event["name"] == "delivery.auto_merge_enabled" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("evento delivery.auto_merge_enabled emitido %d vezes", count)
	}
}

func TestDelegatedAutoMergeCommandFailure(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-fail")
	stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}
	seam.Err = errors.New("exit status 1")
	seam.Stderr = "auto-merge não permitido no repositório"
	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("MergePR = %v; esperado ErrDeliveryPending", err)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("merge calls = %+v", calls)
	}
	if !strings.Contains(strings.Join(calls[0], " "), "--auto") || strings.Contains(strings.Join(calls[0], " "), "--admin") {
		t.Fatalf("comando inesperado: %+v", calls[0])
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("falha não deveria mergear direto: %+v %+v", loaded, loaded.Delivery)
	}
}

func TestDelegatedResumeEnablesAutoMerge(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "delegated"
	cfg.Delivery.RequireCI = boolPtr(false)
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-delegated-resume", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/77"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: head}}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = stub
	seam := installMergeSeam(p)

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado pendente", res, err)
	}
	if res == nil || res.Status != "paused" {
		t.Fatalf("res = %+v", res)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "--auto --squash") {
		t.Fatalf("auto-merge não armado: %+v", calls)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled || !loaded.Delivery.AutoMergeEnabled {
		t.Fatalf("estado = %+v %+v", loaded, loaded.Delivery)
	}
	if loaded.Delivery.AutoMergeMethod != "squash" || loaded.Delivery.AutoMergeEnabledAt.IsZero() {
		t.Fatalf("auto-merge sem método/hora: %+v", loaded.Delivery)
	}
	if _, statErr := os.Stat(filepath.Join(cfg.Root, ".aiw", "runs", run.ID, "events.jsonl")); statErr != nil {
		t.Fatal(statErr)
	}
	lastEvent(t, cfg.Root, run.ID, "delivery.auto_merge_enabled")
}

func TestDelegatedRequireExternalReviewApprovedArms(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-require-approved")
	cfg.Delivery.ExternalReview = "require"
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	reviewer := &reviewTestSource{review: source.PullRequestReview{Decision: "APPROVED"}}
	p.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return reviewer, nil
	}
	stub.Status = prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "APPROVED",
		StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}

	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("chamadas de merge = %+v", calls)
	}
	got := strings.Join(calls[0], " ")
	if !strings.Contains(got, "--auto") || !strings.Contains(got, "--squash") {
		t.Fatalf("auto-merge não armado com --auto --squash: %q", got)
	}
	if strings.Contains(got, "--admin") {
		t.Fatalf("merge não deveria usar --admin: %q", got)
	}
	for _, args := range seam.mergeCalls() {
		if !strings.Contains(strings.Join(args, " "), "--auto") {
			t.Fatalf("delegated executou merge direto sem --auto: %+v", args)
		}
	}

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PRMerged {
		t.Fatalf("passagem que apenas arma auto-merge não pode mergear: %+v", loaded)
	}
	if !loaded.Delivery.AutoMergeEnabled || loaded.Delivery.AutoMergeMethod != "squash" || loaded.Delivery.AutoMergeEnabledAt.IsZero() {
		t.Fatalf("estado de auto-merge incompleto: %+v", loaded.Delivery)
	}
	if loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled {
		t.Fatalf("delivery.status = %q", loaded.Delivery.Status)
	}
	event := lastEvent(t, cfg.Root, run.ID, "delivery.auto_merge_enabled")
	if event["pr_url"] != run.PRURL || event["method"] != "squash" {
		t.Fatalf("evento delivery.auto_merge_enabled = %+v", event)
	}
}

func TestDelegatedArmedButUnapprovedStaysReview(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-armed-unapproved")
	stub.Status = prStatus{
		State:            "OPEN",
		Mergeable:        "MERGEABLE",
		ReviewDecision:   "REVIEW_REQUIRED",
		AutoMergeRequest: &prAutoMergeRequest{EnabledAt: "2026-01-02T03:04:05Z", MergeMethod: "SQUASH"},
	}

	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("MergePR = %v; esperado ErrDeliveryPending", err)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("auto-merge já armado não deveria repetir comando: %+v", seam.Calls)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("run deveria continuar em review: %+v %+v", loaded, loaded.Delivery)
	}
}

func TestDelegatedOpenPRNonResumeDoesNotArm(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-open-non-resume")
	cfg.Delivery.ExternalReview = "require"
	p.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return nil, errors.New("reviewer não deveria ser aberto sem resume")
	}
	stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}

	err := p.deliverPR(context.Background(), run, nil, Options{}, 0, nil, nil)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliverPR = %v; esperado ErrDeliveryPending", err)
	}
	if stub.ChecksCalls != 1 {
		t.Fatalf("checks consultados %d vezes; esperado 1", stub.ChecksCalls)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("sem resume não deveria armar auto-merge: %+v", seam.Calls)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v pr_merged=%v", loaded.Delivery, loaded.PRMerged)
	}
}

func TestDelegatedCIFixPushesThenNextPassEnables(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "delegated"
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	cfg.Delivery.CIFix = boolPtr(true)
	cfg.Delivery.CIFixChecks = []string{"verify"}
	cfg.Delivery.MaxCIFixRounds = 2

	fixer := filepath.Join(t.TempDir(), "fixer.sh")
	script := "#!/bin/sh\nprintf 'correção\\n' >> ci-fix.txt\nprintf 'DECISION: FIX_CODE\\nCOMMIT: fix(ci): corrige verify\\nDETAILS: ajuste de CI\\n'\n"
	if err := os.WriteFile(fixer, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{fixer}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}

	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-delegated-ci-fix", DeliveryModePR)
	head := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
	run.PRURL = "https://github.com/owner/repo/pull/90"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CI = &fakeCIProvider{result: ci.LogResult{
		Log: "verify falhou\n",
		Metadata: ci.LogMetadata{
			Provider:   "github",
			Check:      "verify",
			Conclusion: "FAILURE",
			CapturedAt: time.Now().UTC(),
		},
	}}
	stub := &stubCIProvider{Status: prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "APPROVED",
		HeadRefOid:     head,
		StatusChecks: []prCheck{{
			Name:       "verify",
			Status:     "COMPLETED",
			Conclusion: "FAILURE",
			DetailsURL: "https://github.com/owner/repo/actions/runs/1/job/2",
		}},
	}}
	p.CheckProvider = stub
	seam := installMergeSeam(p)

	err := p.MergePR(context.Background(), run.ID)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeira passagem = %v; esperado ErrDeliveryPending", err)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("CI vermelho não deveria armar auto-merge: %+v", seam.Calls)
	}
	first, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.PRMerged || first.Delivery.Status != DeliveryStatusAwaitingReview || first.Delivery.AutoMergeEnabled {
		t.Fatalf("primeira passagem deveria terminar em review: %+v %+v", first, first.Delivery)
	}
	if first.CIFix == nil || first.CIFix.Rounds != 1 {
		t.Fatalf("remediação de CI não executada: %+v", first.CIFix)
	}
	pushed := strings.TrimSpace(first.CIFix.LastHead)
	if pushed == "" || pushed == head {
		t.Fatalf("push da correção não atualizou o head: %q (antes %q)", pushed, head)
	}
	if subject := strings.TrimSpace(runTestGit(t, first.Worktree, "log", "-1", "--format=%s")); subject != "fix(ci): corrige verify" {
		t.Fatalf("assunto do commit = %q; esperado o COMMIT do corretor", subject)
	}
	remoteSHA, err := worktreeRemoteSHA(t, repo, "origin", first.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != pushed {
		t.Fatalf("head remoto = %q, esperado %q", remoteSHA, pushed)
	}

	stub.Status = prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "APPROVED",
		HeadRefOid:     pushed,
		StatusChecks: []prCheck{{
			Name:       "verify",
			Status:     "COMPLETED",
			Conclusion: "SUCCESS",
			HeadSHA:    pushed,
		}},
	}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("segunda passagem: %v", err)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("segunda passagem deveria armar auto-merge uma vez: %+v", calls)
	}
	got := strings.Join(calls[0], " ")
	if !strings.Contains(got, "--auto") || !strings.Contains(got, "--squash") || strings.Contains(got, "--admin") {
		t.Fatalf("comando inesperado: %q", got)
	}
	second, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if second.PRMerged || !second.Delivery.AutoMergeEnabled || second.Delivery.Status != DeliveryStatusAutoMergeEnabled {
		t.Fatalf("segunda passagem deveria armar auto-merge: %+v %+v", second, second.Delivery)
	}
}

func newManualResumeFixture(t *testing.T, runID string) (*Pipeline, *config.Config, *RunState, *stubCIProvider, *mergeSeamCapture) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "manual"
	cfg.Delivery.RequireCI = boolPtr(false)
	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/91"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusOpen}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: head}}
	p.CheckProvider = stub
	seam := installMergeSeam(p)
	return p, cfg, run, stub, seam
}

func TestManualResumeProcessesExternalFeedback(t *testing.T) {
	t.Parallel()
	p, cfg, run, stub, seam := newManualResumeFixture(t, "run-manual-resume-feedback")
	cfg.Delivery.ExternalReview = "require"
	reviewer := &reviewTestSource{review: source.PullRequestReview{
		Decision: "CHANGES_REQUESTED",
		Feedback: []source.PullRequestFeedback{
			{ID: "review:91", Kind: "review", Body: "ajuste o erro", Author: "reviewer"},
			{ID: "thread:91", Kind: "thread-comment", Body: "comentário na linha", Author: "reviewer"},
		},
	}}
	p.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return reviewer, nil
	}
	stub.Status.ReviewDecision = "CHANGES_REQUESTED"

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	if res == nil || res.Status != "paused" {
		t.Fatalf("res = %+v", res)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.ExternalReview == nil || len(loaded.ExternalReview.Processed) != 2 {
		t.Fatalf("feedback externo não processado: %+v", loaded.ExternalReview)
	}
	processed := map[string]bool{}
	for _, id := range loaded.ExternalReview.Processed {
		processed[id] = true
	}
	if !processed["review:91"] || !processed["thread:91"] {
		t.Fatalf("feedback processado = %v", loaded.ExternalReview.Processed)
	}
	if loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v pr_merged=%v", loaded.Delivery, loaded.PRMerged)
	}
	if loaded.Delivery.Round != 1 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("rodada/origem = %d/%s", loaded.Delivery.Round, loaded.Delivery.ReviewOrigin)
	}
	if statuses := deliveryStateStartedStatuses(t, cfg, run.ID); !containsSubsequence(statuses, []string{DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusWaitingCI, DeliveryStatusAwaitingReview}) {
		t.Fatalf("sequência = %v", statuses)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", seam.Calls)
	}
	lastEvent(t, cfg.Root, run.ID, "delivery.state.started")
}

func TestManualResumeMergedPRReconciles(t *testing.T) {
	t.Parallel()
	p, cfg, run, stub, seam := newManualResumeFixture(t, "run-manual-resume-merged")
	stub.Status = prStatus{State: "MERGED", Mergeable: "MERGEABLE"}

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res == nil || res.Status != "succeeded" {
		t.Fatalf("res = %+v", res)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não reconciliada: %+v %+v", loaded, loaded.Delivery)
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("manual não deveria chamar gh pr merge: %+v", seam.Calls)
	}
	event := lastEvent(t, cfg.Root, run.ID, "delivery.merged")
	if event["pr_url"] != run.PRURL {
		t.Fatalf("evento delivery.merged = %+v", event)
	}
}

func TestMergePRMergedWritesBack(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "manual", "run-manual-merged-writeback")
	src := &pollWriteBackSource{}
	p.Sources = netTestOpener{src: src}
	stub.Status = prStatus{State: "MERGED", Mergeable: "MERGEABLE"}
	run.Delivery.NextPollAt = time.Now().Add(5 * time.Minute).UTC()
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	if src.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", src.markDoneCount())
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("manual não deveria chamar gh pr merge: %+v", seam.mergeCalls())
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged {
		t.Fatalf("run = %+v", loaded)
	}
	if loaded.Delivery == nil || !loaded.Delivery.NextPollAt.IsZero() {
		t.Fatalf("next_poll_at deveria ser zero: %+v", loaded.Delivery)
	}
	lastEvent(t, cfg.Root, run.ID, "writeback.done")
}

func TestMergePRDelegatedMergedWritesBack(t *testing.T) {
	t.Parallel()
	p, cfg, run, seam, stub := newMergeModeFixture(t, "delegated", "run-delegated-merged-writeback")
	src := &pollWriteBackSource{}
	p.Sources = netTestOpener{src: src}
	stub.Status = prStatus{State: "MERGED", Mergeable: "MERGEABLE"}
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	if src.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", src.markDoneCount())
	}
	if len(seam.mergeCalls()) != 0 {
		t.Fatalf("PR já MERGED não deveria chamar gh pr merge: %+v", seam.mergeCalls())
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run = %+v %+v", loaded, loaded.Delivery)
	}
}

func TestRunPipelineSuccessClearsNextPoll(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	run := &RunState{
		ID:           "run-next-poll-success",
		Task:         *task,
		Source:       task.Source,
		Ref:          ref,
		Repo:         filepath.Join(cfg.Root, "demo"),
		Worktree:     t.TempDir(),
		Branch:       "aiw/run-next-poll-success",
		Status:       "running",
		Stage:        "done",
		DeliveryMode: DeliveryModeLocal,
		Delivery:     &DeliveryState{Status: DeliveryStatusMerged, NextPollAt: time.Now().Add(time.Minute).UTC()},
		Gates:        map[string]string{},
		Artifacts:    map[string]string{},
	}
	for _, name := range stageOrder {
		run.Stages = append(run.Stages, StageState{Name: name, Status: "done"})
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	if _, err := p.runPipeline(context.Background(), run, Options{DisableWriteBack: true}); err != nil {
		t.Fatalf("runPipeline: %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" {
		t.Fatalf("status = %q", loaded.Status)
	}
	if loaded.Delivery == nil || !loaded.Delivery.NextPollAt.IsZero() {
		t.Fatalf("next_poll_at deveria ser zero: %+v", loaded.Delivery)
	}
}
