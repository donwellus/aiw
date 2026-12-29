package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type externalSyncFixture struct {
	t      *testing.T
	p      *Pipeline
	cfg    *config.Config
	run    *RunState
	wt     *worktree.Worktree
	bare   string
	extDir string
}

func installExternalSyncDefaultGH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
  "api user")
    echo "aiw-bot"
    ;;
  "api repos/"*"/commits/"*)
    echo "external"
    ;;
  "api repos/"*"/collaborators/"*"/permission")
    echo "push"
    ;;
  *)
    echo "{}"
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newExternalSyncFixture(t *testing.T, runID, mergeMode string) *externalSyncFixture {
	t.Helper()
	installExternalSyncDefaultGH(t)
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	repo := filepath.Join(root, "demo")
	bare := addBareRemote(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = mergeMode
	cfg.Delivery.RequireCI = boolPtr(false)
	run, wt := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/200"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.BaseBranch = "main"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, wt.Path, "push", "-u", "origin", run.Branch)
	extDir := filepath.Join(t.TempDir(), "ext")
	runTestGit(t, root, "clone", bare, extDir)
	runTestGit(t, extDir, "config", "user.email", "ext@example.com")
	runTestGit(t, extDir, "config", "user.name", "External")
	runTestGit(t, extDir, "checkout", run.Branch)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	return &externalSyncFixture{t: t, p: p, cfg: cfg, run: run, wt: wt, bare: bare, extDir: extDir}
}

func (f *externalSyncFixture) externalCommit(file, content string) string {
	f.t.Helper()
	writeTestFile(f.t, filepath.Join(f.extDir, file), content)
	runTestGit(f.t, f.extDir, "add", "-A")
	runTestGit(f.t, f.extDir, "commit", "-m", "external: "+file)
	runTestGit(f.t, f.extDir, "push", "origin", f.run.Branch)
	return strings.TrimSpace(runTestGit(f.t, f.extDir, "rev-parse", "HEAD"))
}

func (f *externalSyncFixture) localCommit(file, content string) string {
	f.t.Helper()
	writeTestFile(f.t, filepath.Join(f.wt.Path, file), content)
	runTestGit(f.t, f.wt.Path, "add", "-A")
	runTestGit(f.t, f.wt.Path, "commit", "-m", "local: "+file)
	return strings.TrimSpace(runTestGit(f.t, f.wt.Path, "rev-parse", "HEAD"))
}

func (f *externalSyncFixture) reload() *RunState {
	f.t.Helper()
	run, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return run
}

func TestExternalSyncFastForwardWithoutEngine(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-ff", "manual")
	before := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	ext := f.externalCommit("external.txt", "external\n")
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatalf("absorb: %v", err)
	}
	if !outcome.Absorbed || !outcome.Changed {
		t.Fatalf("outcome = %+v", outcome)
	}
	head := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	if head != ext {
		t.Fatalf("HEAD = %s, esperado %s", head, ext)
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, "external.txt")); err != nil {
		t.Fatal(err)
	}
	loaded := f.reload()
	if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusFastForward {
		t.Fatalf("external_sync = %+v", loaded.ExternalSync)
	}
	if loaded.ExternalSync.NewHead != ext || loaded.ExternalSync.RemoteHead != ext {
		t.Fatalf("heads = %+v", loaded.ExternalSync)
	}
	if loaded.CIFix == nil || loaded.CIFix.LastHead != ext || loaded.CIFix.LastHeadSource != "absorbed" {
		t.Fatalf("cifix = %+v", loaded.CIFix)
	}
	events := readCIFixEvents(t, f.cfg.Root, f.run.ID)
	names := map[string]int{}
	for _, event := range events {
		if name, _ := event["name"].(string); name != "" {
			names[name]++
		}
	}
	if names["external.sync.detected"] != 1 || names["external.sync.fast_forward"] != 1 {
		t.Fatalf("eventos = %+v", names)
	}
	if names["ci.head.external"] != 0 {
		t.Fatalf("não deveria emitir ci.head.external: %+v", names)
	}
	if got := extEngineCalls(events); got != 1 {
		t.Fatalf("fast-forward comum deve chamar o modelo de análise uma vez, chamadas=%d", got)
	}
	analysisCalls := extEventsNamed(events, "engine.call")
	for _, event := range analysisCalls {
		if event["step"] == "external-sync" {
			extRequireFields(t, event, map[string]any{"stage": "external-sync", "step": "external-sync"})
		}
	}
	if loaded.ExternalSync.Decision != externalSyncDecisionAbsorb || loaded.ExternalSync.AnalysisMode != externalSyncAnalysisModeModel || loaded.ExternalSync.Summary == "" {
		t.Fatalf("análise em external_sync = %+v", loaded.ExternalSync)
	}
	if len(loaded.ExternalSync.Commits) != 1 || loaded.ExternalSync.Commits[0].SHA != ext || loaded.ExternalSync.Commits[0].Login != "external" {
		t.Fatalf("commits da análise = %+v", loaded.ExternalSync.Commits)
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, ".aiw-run", "external-sync.md")); err != nil {
		t.Fatalf("artefato external-sync.md ausente: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.RunsDir(), f.run.ID, "external-sync.md")); err != nil {
		t.Fatalf("espelho external-sync.md ausente: %v", err)
	}
	if loaded.Artifacts["external-sync.md"] == "" {
		t.Fatalf("run.Artifacts sem external-sync.md: %+v", loaded.Artifacts)
	}
	detected := extEventsNamed(events, "external.sync.detected")
	extRequireFields(t, detected[0], map[string]any{
		"provider": "github",
		"old_head": before,
		"new_head": ext,
		"strategy": "fast_forward",
	})
	fastForward := extEventsNamed(events, "external.sync.fast_forward")
	extRequireFields(t, fastForward[0], map[string]any{
		"provider": "github",
		"old_head": before,
		"new_head": ext,
		"strategy": "fast_forward",
	})
	invalidated := extEventsNamed(events, "tests.invalidated")
	if len(invalidated) != 1 {
		t.Fatalf("tests.invalidated = %+v", invalidated)
	}
	extRequireFields(t, invalidated[0], map[string]any{
		"reason": "external_sync",
		"head":   ext,
		"files":  []string{"external.txt"},
	})
	parents := strings.Fields(runTestGit(t, f.wt.Path, "rev-list", "--parents", "-n", "1", "HEAD"))
	if len(parents) != 2 {
		t.Fatalf("fast-forward não pode criar merge commit: parents=%v", parents)
	}
}

func TestExternalSyncDivergePublishAndTestsFailure(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-diverge", "manual")
	// local commit first, external commit from previous pushed head -> divergente
	writeTestFile(t, filepath.Join(f.extDir, "remote-note.txt"), "base\n")
	runTestGit(t, f.extDir, "add", "-A")
	runTestGit(t, f.extDir, "commit", "-m", "ext base")
	runTestGit(t, f.extDir, "push", "origin", f.run.Branch)
	remote := strings.TrimSpace(runTestGit(t, f.extDir, "rev-parse", "HEAD"))
	local := f.localCommit("local.txt", "local\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	writeTestFile(t, filepath.Join(f.wt.Path, ".aiw-run", "test.log"), "old log\n")
	f.run.Artifacts["test.log"] = filepath.Join(f.cfg.RunsDir(), f.run.ID, "test.log")
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "tests_failed") {
		t.Fatalf("absorb err = %v outcome=%+v", err, outcome)
	}
	loaded := f.reload()
	if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusFailed || loaded.ExternalSync.ReasonCode != externalSyncReasonTestsFailed {
		t.Fatalf("external_sync = %+v", loaded.ExternalSync)
	}
	if !loaded.ExternalSync.TestsInvalidated {
		t.Fatalf("tests_invalidated deveria ser true: %+v", loaded.ExternalSync)
	}
	if loaded.ExternalSync.RemoteHead == loaded.ExternalSync.NewHead {
		t.Fatalf("push não deveria ter acontecido: %+v", loaded.ExternalSync)
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, ".aiw-run", "test.log")); err != nil {
		t.Fatalf("test.log da falha deveria existir: %v", err)
	}
	remoteSHA, err := worktreeRemoteSHA(t, f.wt.Path, "origin", f.run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != remote {
		t.Fatalf("push não deveria ter ocorrido após tests_failed: remote=%s, esperado R=%s", remoteSHA, remote)
	}
	if loaded.ExternalSync.RemoteHead != remote {
		t.Fatalf("RemoteHead=%s, esperado R=%s", loaded.ExternalSync.RemoteHead, remote)
	}
	if loaded.ExternalSync.NewHead == remote || loaded.ExternalSync.NewHead == "" {
		t.Fatalf("NewHead deveria ser N (merge local) diferente de R: %+v", loaded.ExternalSync)
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, "external-note.txt")); !os.IsNotExist(err) {
		t.Fatalf("arquivo externo inesperado: %v", err)
	}
	mergedEvents := extEventsNamed(readCIFixEvents(t, f.cfg.Root, f.run.ID), "external.sync.merged")
	if len(mergedEvents) != 1 {
		t.Fatalf("external.sync.merged = %+v", mergedEvents)
	}
	extRequireFields(t, mergedEvents[0], map[string]any{
		"provider": "github",
		"old_head": local,
		"new_head": loaded.ExternalSync.NewHead,
		"strategy": "merge",
	})

	// Próxima entrada ainda com testes quebrados preserva failed e não sobrescreve por up_to_date.
	f.cfg.Codebase.TestCommands = []string{"false"}
	outcome, err = f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err == nil || !strings.Contains(err.Error(), "tests_failed") {
		t.Fatalf("segunda entrada err = %v outcome=%+v", err, outcome)
	}
	loaded = f.reload()
	if loaded.ExternalSync.Status != externalSyncStatusFailed || loaded.ExternalSync.ReasonCode != externalSyncReasonTestsFailed {
		t.Fatalf("estado failed deveria persistir: %+v", loaded.ExternalSync)
	}

	// Com testes passando: rerun, limpa motivo, publica N e restaura merged.
	f.cfg.Codebase.TestCommands = []string{"true"}
	writeTestFile(t, filepath.Join(f.wt.Path, ".aiw-run", "test.log"), "old log\n")
	outcome, err = f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatalf("terceira entrada: %v (outcome=%+v)", err, outcome)
	}
	loaded = f.reload()
	if loaded.ExternalSync.Status != externalSyncStatusMerged || loaded.ExternalSync.ReasonCode != "" || loaded.ExternalSync.Reason != "" || loaded.ExternalSync.TestsInvalidated {
		t.Fatalf("estado final = %+v", loaded.ExternalSync)
	}
	if loaded.ExternalSync.NewHead == "" || loaded.ExternalSync.RemoteHead != loaded.ExternalSync.NewHead {
		t.Fatalf("publicação não refletida: %+v", loaded.ExternalSync)
	}
	localHead := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	if localHead != loaded.ExternalSync.NewHead {
		t.Fatalf("local head=%s new_head=%s", localHead, loaded.ExternalSync.NewHead)
	}
	remoteHead, err := worktreeRemoteSHA(t, f.wt.Path, "origin", f.run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteHead) != localHead {
		t.Fatalf("remote=%s local=%s", remoteHead, localHead)
	}
	if loaded.CIFix == nil || loaded.CIFix.LastHead != localHead || loaded.CIFix.LastHeadSource != "pushed" {
		t.Fatalf("cifix final = %+v", loaded.CIFix)
	}
	// Ambos os commits (externo e local) preservados no merge e publicados.
	for _, sha := range []string{remote, local} {
		if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", sha, localHead); err != nil {
			t.Fatalf("commit %s perdido no HEAD final %s: %v", sha, localHead, err)
		}
	}
	finalEvents := readCIFixEvents(t, f.cfg.Root, f.run.ID)
	if extEventCount(finalEvents, "ci.head.pushed") != 1 || extEventCount(finalEvents, "ci.head.external") != 0 {
		t.Fatalf("eventos finais de head inesperados: pushed=%d external=%d", extEventCount(finalEvents, "ci.head.pushed"), extEventCount(finalEvents, "ci.head.external"))
	}
}

func TestExternalSyncDirtyDeferredPollAndMergePR(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-dirty", "manual")
	f.run.Delivery.Status = DeliveryStatusManualReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.externalCommit("external.txt", "external\n")
	writeTestFile(t, filepath.Join(f.wt.Path, "late.txt"), "local dirty\n")
	headBefore := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))

	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.Deferred || outcome.ReasonCode != externalSyncReasonDirtyWorktree {
		t.Fatalf("outcome = %+v", outcome)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("HEAD mudou com worktree sujo: %s != %s", headAfter, headBefore)
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, "late.txt")); err != nil {
		t.Fatal("arquivo sujo perdido")
	}
	loaded := f.reload()
	if loaded.ExternalSync.Status != externalSyncStatusDeferred || loaded.ExternalSync.ReasonCode != externalSyncReasonDirtyWorktree {
		t.Fatalf("external_sync = %+v", loaded.ExternalSync)
	}
	deferred := lastEvent(t, f.cfg.Root, f.run.ID, "external.sync.deferred")
	extRequireFields(t, deferred, map[string]any{
		"provider":    "github",
		"old_head":    headBefore,
		"strategy":    "none",
		"reason_code": "dirty_worktree",
	})
	if strings.TrimSpace(fmt.Sprint(deferred["new_head"])) == "" || strings.TrimSpace(fmt.Sprint(deferred["reason"])) == "" {
		t.Fatalf("deferred sem new_head/reason: %+v", deferred)
	}
	detected := lastEvent(t, f.cfg.Root, f.run.ID, "external.sync.detected")
	extRequireFields(t, detected, map[string]any{
		"provider":    "github",
		"old_head":    headBefore,
		"strategy":    "none",
		"reason_code": "dirty_worktree",
	})
	if detected["new_head"] != deferred["new_head"] {
		t.Fatalf("detected/deferred new_head divergem: %+v / %+v", detected, deferred)
	}

	// PollDelivery manual mantém elegibilidade e checks_pending com dirty_worktree.
	result, err := f.p.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChecksPending || !strings.Contains(result.Reason, "dirty_worktree") {
		t.Fatalf("poll result = %+v", result)
	}
	loaded = f.reload()
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery status = %+v", loaded.Delivery)
	}

	// MergePR nos três modos retorna pendência dirty_worktree sem chamar gh.
	for _, mode := range []string{MergeModeManual, MergeModeDelegated, MergeModeAuto} {
		f.cfg.Delivery.Merge = mode
		seam := installMergeSeam(f.p)
		err := f.p.MergePR(context.Background(), f.run.ID)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "dirty_worktree") {
			t.Fatalf("MergePR(%s) = %v", mode, err)
		}
		if len(seam.Calls) != 0 {
			t.Fatalf("MergePR(%s) chamou gh: %+v", mode, seam.Calls)
		}
		if headAfter := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD")); headAfter != headBefore {
			t.Fatalf("MergePR(%s) alterou HEAD", mode)
		}
	}
}

func TestExternalSyncPreconditionsNoRemoteBranch(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	_ = root
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-ext-noop", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/1"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.BaseBranch = "main"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	headBefore := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
	outcome, err := p.absorbExternalHead(context.Background(), run, nil, externalSyncResume, nil)
	if err != nil || outcome != (externalSyncOutcome{}) {
		t.Fatalf("no-op esperado: outcome=%+v err=%v", outcome, err)
	}
	if run.ExternalSync != nil {
		t.Fatalf("não deveria criar estado: %+v", run.ExternalSync)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatal("HEAD não deveria mudar")
	}
}

func TestExternalSyncResumeDirtyNonDeliver(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-resume-dirty", "manual")
	f.externalCommit("external.txt", "external\n")
	f.run.Stage = "implement"
	f.run.Status = "paused"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(f.wt.Path, "dirty.txt"), "dirty\n")
	before := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	_, err := f.p.Resume(context.Background(), f.run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "dirty_worktree") {
		t.Fatalf("Resume = %v", err)
	}
	if after := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD")); after != before {
		t.Fatal("HEAD não deveria mudar")
	}
	if _, err := os.Stat(filepath.Join(f.wt.Path, "dirty.txt")); err != nil {
		t.Fatal("arquivo sujo perdido")
	}
}

func TestExternalSyncResumeReusesGreenCI(t *testing.T) {
	for _, mode := range []string{MergeModeAuto, MergeModeManual} {
		t.Run(mode, func(t *testing.T) {
			f := newExternalSyncFixture(t, "run-ext-186-"+mode, mode)
			f.cfg.Delivery.RequireCI = boolPtr(true)
			f.cfg.Delivery.RequiredChecks = []string{"verify"}
			f.cfg.Delivery.CIPollInterval = config.Duration(time.Hour)
			f.cfg.Delivery.CITimeout = config.Duration(time.Second)
			f.run.Delivery.Status = DeliveryStatusOpen
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			ext := f.externalCommit("external-186.txt", "external\n")
			stub := &stubCIProvider{StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
				return prStatus{
					State:          "OPEN",
					Mergeable:      "MERGEABLE",
					ReviewDecision: "APPROVED",
					HeadRefOid:     ext,
					StatusChecks: []prCheck{{
						Name:       "verify",
						Status:     "COMPLETED",
						Conclusion: "SUCCESS",
						HeadSHA:    ext,
					}},
				}, nil
			}}
			f.p.CheckProvider = stub
			seam := installMergeSeam(f.p)
			_, err := f.p.Resume(context.Background(), f.run.ID, Options{AutoApprove: true, DisableWriteBack: true})
			loaded := f.reload()
			if loaded.ExternalSync == nil {
				t.Fatalf("sem external_sync: %v", err)
			}
			if stub.RefreshCalls != 0 || stub.RerunCalls != 0 {
				t.Fatalf("refresh/rerun inesperados: %+v", stub)
			}
			if mode == MergeModeAuto {
				if err != nil {
					t.Fatalf("Resume auto: %v", err)
				}
				if !loaded.PRMerged || len(seam.mergeCalls()) != 1 {
					t.Fatalf("auto não mergeou: merged=%v calls=%+v", loaded.PRMerged, seam.mergeCalls())
				}
			} else {
				if !errors.Is(err, ErrDeliveryPending) {
					t.Fatalf("Resume manual = %v; esperado pendente", err)
				}
				if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusReadyToMerge {
					t.Fatalf("delivery = %+v", loaded.Delivery)
				}
				if len(seam.mergeCalls()) != 0 {
					t.Fatalf("manual chamou merge: %+v", seam.mergeCalls())
				}
			}
			if head := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD")); head != ext {
				t.Fatalf("HEAD=%s esperado %s", head, ext)
			}
		})
	}
}

func TestExternalSyncInvalidatesReviewCheckpoints(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-checkpoints", "manual")
	f.run.ReviewProgress = &ReviewProgressState{Round: 2, Step: ReviewStepReview, Part: 1, Total: 2}
	f.run.Delivery.ReviewMain = "main-sha"
	f.run.Delivery.ReviewDiffHash = "diff-hash"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	store := reviewCheckpointStore{Version: reviewCheckpointVersion}
	putReviewCheckpoint(&store, 0, []string{"external.txt"}, "hash-a", "conteúdo A")
	putReviewCheckpoint(&store, 0, []string{"untouched.txt"}, "hash-b", "conteúdo B")
	if err := f.p.saveReviewCheckpoints(f.run, store); err != nil {
		t.Fatal(err)
	}
	ext := f.externalCommit("external.txt", "external\n")
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	if _, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil); err != nil {
		t.Fatalf("absorb: %v", err)
	}
	loaded := f.reload()
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 2 || loaded.ReviewProgress.Step != ReviewStepReview || loaded.ReviewProgress.Part != 1 || loaded.ReviewProgress.Total != 2 {
		t.Fatalf("ReviewProgress alterado: %+v", loaded.ReviewProgress)
	}
	if loaded.Delivery.ReviewDiffHash != "" || loaded.Delivery.ReviewMain != "" {
		t.Fatalf("ReviewDiffHash/Main não limpos: %+v", loaded.Delivery)
	}
	after := f.p.loadReviewCheckpoints(loaded)
	if len(after.Entries) != 1 || after.Entries[0].Hash != "hash-b" {
		t.Fatalf("checkpoints após invalidação = %+v", after.Entries)
	}
	if content, ok := findReviewCheckpoint(after, 0, []string{"untouched.txt"}, "hash-b"); !ok || content != "conteúdo B" {
		t.Fatalf("checkpoint inalterado deveria permanecer: ok=%v content=%q", ok, content)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "review.checkpoints.invalidated")
	if event["removed"] != float64(1) || event["kept"] != float64(1) {
		t.Fatalf("evento = %+v", event)
	}
	if loaded.ExternalSync.NewHead != ext {
		t.Fatalf("NewHead = %q, esperado %q", loaded.ExternalSync.NewHead, ext)
	}
}

func TestExternalSyncDiscardsSupersededBaseMerge(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-base-discard", "manual")
	repo := f.cfg.ResolvePath(f.cfg.Codebase.Path)
	writeTestFile(t, filepath.Join(repo, "base2.txt"), "base2\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "advance base")
	runTestGit(t, repo, "push", "origin", "main")
	ctx := context.Background()
	if _, err := f.wt.SyncBase(ctx, "main"); err != nil {
		t.Fatalf("SyncBase: %v", err)
	}
	mergeHead := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	ext := f.externalCommit("external-after-base.txt", "external\n")
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatalf("absorb: %v (outcome=%+v)", err, outcome)
	}
	loaded := f.reload()
	if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusBaseMergeDiscarded {
		t.Fatalf("external_sync = %+v", loaded.ExternalSync)
	}
	if loaded.ExternalSync.NewHead != ext || loaded.ExternalSync.RemoteHead != ext {
		t.Fatalf("heads = %+v", loaded.ExternalSync)
	}
	head := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-parse", "HEAD"))
	if head != ext {
		t.Fatalf("HEAD=%s esperado %s (merge descartado %s)", head, ext, mergeHead)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "external.sync.base_merge_discarded")
	if event["discarded_head"] != mergeHead {
		t.Fatalf("evento = %+v", event)
	}
}

func TestExternalSyncConflictResetFailurePropagates(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-reset-fail", "manual")
	remote := f.externalCommit("spec.md", "external\n")
	local := f.localCommit("spec.md", "local\n")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = \"reset\" ] && [ \"$2\" = \"--hard\" ]; then echo 'reset simulado falhou' >&2; exit 1; fi\nexec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	_, err = f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro esperado com falha de reset propagada: %v", err)
	}
	if !strings.Contains(err.Error(), "protected_conflict") || !strings.Contains(err.Error(), "reset simulado falhou") {
		t.Fatalf("erro deveria incorporar conflito e falha do reset: %v", err)
	}
	loaded := f.reload()
	st := loaded.ExternalSync
	if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyMerge || st.ReasonCode != externalSyncReasonProtected {
		t.Fatalf("external_sync = %+v", st)
	}
	if !strings.Contains(st.Reason, "reset simulado falhou") {
		t.Fatalf("reason deveria incorporar erro do reset: %q", st.Reason)
	}
	if f.remoteHead() != remote {
		t.Fatalf("push inesperado: remote=%s, esperado %s", f.remoteHead(), remote)
	}
	_ = local
}
