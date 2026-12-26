package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

// deliverScenario é uma ação do deliver que chama a engine.
type deliverScenario struct {
	p     *Pipeline
	cfg   *config.Config
	run   *RunState
	probe *callProbe
	act   func(ctx context.Context, trace telemetry.Trace) error
}

func (s *deliverScenario) do(ctx context.Context) error {
	return s.act(ctx, s.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: s.run.ID, Name: "test.deliver"}))
}

// roundState reúne o que uma rodada interrompida não pode deixar diferente.
type roundState struct {
	Head, Status, Diff      string
	Artifacts               []string
	CIRounds                int
	CIDecision              string
	CIError                 string
	ExternalRounds          int
	ExternalDecision        string
	ExternalAnalysisSeq     int
	ExternalNoProgress      map[string]int
	ExternalProcessed       []string
	ExternalPendingDecision []string
	ExternalLastFeedback    time.Time
	Conflict                ConflictState
	BaseSync                BaseSyncState
	PRJSONRetry             bool
	DeliveryStatus          string
	BaseCommit              string
}

func (s *deliverScenario) state(t *testing.T, run *RunState) roundState {
	t.Helper()
	out := roundState{
		Head:           strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")),
		Status:         runTestGit(t, run.Worktree, "status", "--porcelain", "-uall"),
		Diff:           runTestGit(t, run.Worktree, "diff", "HEAD"),
		DeliveryStatus: deliveryStatusOf(run),
		BaseCommit:     run.BaseCommit,
		PRJSONRetry:    run.PRJSONRetry != nil && run.PRJSONRetry.Attempted,
	}
	for _, dir := range []string{filepath.Join(run.Worktree, ".aiw-run"), s.p.runDir(run)} {
		for _, pattern := range []string{"*-round-*", "conflict*.md", "pr.md", "test.log", "external-review-conflict.md", "external-review-limit.md", "external-review-blocked.md"} {
			matches, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				t.Fatal(err)
			}
			out.Artifacts = append(out.Artifacts, matches...)
		}
	}
	if run.CIFix != nil {
		out.CIRounds, out.CIDecision, out.CIError = run.CIFix.Rounds, run.CIFix.LastDecision, run.CIFix.LastError
	}
	if run.ExternalReview != nil {
		out.ExternalRounds = run.ExternalReview.Rounds
		out.ExternalDecision = run.ExternalReview.LastDecision
		out.ExternalAnalysisSeq = run.ExternalReview.AnalysisSeq
		out.ExternalLastFeedback = run.ExternalReview.LastFeedbackAt
		if len(run.ExternalReview.NoProgress) > 0 {
			out.ExternalNoProgress = make(map[string]int, len(run.ExternalReview.NoProgress))
			for id, count := range run.ExternalReview.NoProgress {
				out.ExternalNoProgress[id] = count
			}
		}
		out.ExternalProcessed = append([]string(nil), run.ExternalReview.Processed...)
		out.ExternalPendingDecision = append([]string(nil), run.ExternalReview.PendingDecision...)
	}
	if run.Conflict != nil {
		out.Conflict = *run.Conflict
	}
	if run.BaseSync != nil {
		out.BaseSync = *run.BaseSync
	}
	return out
}

func (s *deliverScenario) assertUndone(t *testing.T, before roundState) {
	t.Helper()
	saved, err := LoadRun(s.cfg, s.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]*RunState{"memória": s.run, "run.json": saved} {
		if got := s.state(t, run); !reflect.DeepEqual(got, before) {
			t.Fatalf("estado em %s após a pausa:\n%s\nesperado:\n%s", name, asJSON(t, got), asJSON(t, before))
		}
	}
	for _, event := range []string{"conflict.failed", "base.conflict", "delivery.local_conflict", "delivery.pr_meta_fallback", "delivery.pr_json_blocked"} {
		if got := countEvents(t, s.cfg, s.run.ID, event); got != 0 {
			t.Fatalf("%s = %d", event, got)
		}
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func ciFixScenario(t *testing.T, runID string) *deliverScenario {
	t.Helper()
	p, cfg, run, wt, check, _ := newCIFixCommitScenario(t, runID, "FIX_CODE", false)
	return &deliverScenario{p: p, cfg: cfg, run: run, probe: probeCalls(p), act: func(ctx context.Context, trace telemetry.Trace) error {
		_, err := p.remediateCIFailure(ctx, run, trace, wt, check, 0)
		return err
	}}
}

func externalScenario(t *testing.T, runID string) *deliverScenario {
	t.Helper()
	p, cfg, run, wt, reviewer, _, _ := externalRetryFixture(t, runID, 1, "#!/bin/sh\nexit 0\n")
	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário geral externo."}}
	return &deliverScenario{p: p, cfg: cfg, run: run, probe: probeCalls(p), act: func(ctx context.Context, trace telemetry.Trace) error {
		_, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
		return err
	}}
}

func conflictedBranch(t *testing.T) *branchSyncFixture {
	t.Helper()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved")
	f.causeConflict(t, "feature\n", "main\n")
	return f
}

func conflictScenario(t *testing.T, act func(ctx context.Context, f *branchSyncFixture, trace telemetry.Trace) error) *deliverScenario {
	t.Helper()
	f := conflictedBranch(t)
	return &deliverScenario{p: f.pipeline, cfg: f.cfg, run: f.run, probe: probeCalls(f.pipeline), act: func(ctx context.Context, trace telemetry.Trace) error {
		return act(ctx, f, trace)
	}}
}

func metadataScenario(t *testing.T, runID, prMeta string) *deliverScenario {
	t.Helper()
	p, cfg, run, _, _ := newPRJSONDelivery(t, runID, DeliveryModePR, false)
	cfg.Delivery.PRMeta = prMeta
	runTestGit(t, run.Worktree, "add", "-A", "-N") // efeito do snapshot de diff que abre o deliver
	return &deliverScenario{p: p, cfg: cfg, run: run, probe: probeCalls(p), act: func(ctx context.Context, trace telemetry.Trace) error {
		return p.deliver(ctx, run, trace, Options{}, 0)
	}}
}

func TestDeliverPauseBeforeCall(t *testing.T) {
	cases := []struct {
		name  string
		span  string
		build func(t *testing.T) *deliverScenario
	}{
		{"ci", "stage.ci-correct", func(t *testing.T) *deliverScenario { return ciFixScenario(t, "run-pause-ci") }},
		{"review externo", "stage.external-review", func(t *testing.T) *deliverScenario { return externalScenario(t, "run-pause-ext") }},
		{"conflito do PR", "stage.conflict", func(t *testing.T) *deliverScenario {
			return conflictScenario(t, func(ctx context.Context, f *branchSyncFixture, trace telemetry.Trace) error {
				_, err := f.pipeline.resolveMergeConflict(ctx, f.run, trace, f.wt, prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
				return err
			})
		}},
		{"conflito da base", "stage.conflict", func(t *testing.T) *deliverScenario {
			return conflictScenario(t, func(ctx context.Context, f *branchSyncFixture, trace telemetry.Trace) error {
				return f.pipeline.syncBaseWorktree(ctx, f.run, trace, Options{SyncBase: true}, 0, true)
			})
		}},
		{"conflito local", "stage.conflict", func(t *testing.T) *deliverScenario {
			return conflictScenario(t, func(ctx context.Context, f *branchSyncFixture, trace telemetry.Trace) error {
				_, err := f.pipeline.prepareLocalDelivery(ctx, f.run, trace, "main", 0)
				return err
			})
		}},
		{"pr.md", "stage.pr", func(t *testing.T) *deliverScenario { return metadataScenario(t, "run-pause-prmd", "agent") }},
		{"pr.json", "stage.pr", func(t *testing.T) *deliverScenario { return metadataScenario(t, "run-pause-prjson", "fixed") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			sw := newPauseSwitch(t, "run", s.cfg, s.run.ID)
			ctx := WithPauseSources(context.Background(), sw.sources())
			before := s.state(t, s.run)
			sw.on()
			if err := s.do(ctx); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested", err)
			}
			if got := s.probe.count(tc.span); got != 0 {
				t.Fatalf("%s chamado %d vez(es) com a pausa ligada", tc.span, got)
			}
			s.assertUndone(t, before)
			sw.off()
			if err := s.do(ctx); errors.Is(err, ErrPauseRequested) {
				t.Fatalf("pausa desligada, err = %v", err)
			}
			if got := s.probe.count(tc.span); got == 0 {
				t.Fatalf("%s não foi chamado após a pausa", tc.span)
			}
		})
	}
}

// twoPhaseEngine instala um corretor cuja primeira resposta é gravada no
// artefato da rodada e as seguintes saem só por stdout.
func twoPhaseEngine(t *testing.T, cfg *config.Config, artifact, first, second string) {
	t.Helper()
	dir := t.TempDir()
	script := writeRetryScript(t, dir, "two-phase.sh", "#!/bin/sh\n"+retryCounterScript(dir, "count")+
		"mkdir -p .aiw-run\nif [ \"$n\" -eq 1 ]; then\n"+
		"  printf 'desfeito\\n' > desfeito.txt\n  printf '"+first+"' >> .aiw-run/"+artifact+"\n"+
		"else\n  printf 'novo\\n' > novo.txt\n  printf '"+second+"'\nfi\n")
	cfg.Engines["two-phase"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages["correct"] = config.StageConfig{Engine: "two-phase"}
}

func TestDeliverPauseUndoesRound(t *testing.T) {
	const (
		ciFirst        = `DECISION: FIX_CODE\nDETAILS: sem commit\n`
		ciSecond       = `DECISION: FIX_CODE\nCOMMIT: fix(ci): rodada refeita\nDETAILS: ok\n`
		externalFirst  = `DECISION: FIXED\nREPLY: veredito antigo\n`
		externalCommit = externalFirst + `COMMIT: fix(review): veredito antigo\n`
		externalSecond = `DECISION: FIXED\nCOMMIT: fix(review): rodada refeita\nREPLY: novo\nITEM_REPLY: pr-comment:IC_external | FIXED | novo\n`
	)
	cases := []struct {
		name     string
		span     string
		artifact string
		first    string
		second   string
		subject  string
		redTests bool
		build    func(t *testing.T) *deliverScenario
		rounds   func(run *RunState) int
	}{
		{"commit de ci", "stage.ci-correct", "ci-fix-round-1.md", ciFirst, ciSecond, "fix(ci): rodada refeita", false,
			func(t *testing.T) *deliverScenario { return ciFixScenario(t, "run-undo-ci") },
			func(run *RunState) int { return run.CIFix.Rounds }},
		{"commit externo", "stage.external-review", "external-review-round-1.md", externalFirst, externalSecond, "fix(review): rodada refeita", false,
			func(t *testing.T) *deliverScenario { return externalScenario(t, "run-undo-ext") },
			func(run *RunState) int { return run.ExternalReview.Rounds }},
		{"teste vermelho externo", "stage.external-review", "external-review-round-1.md", externalCommit, externalSecond, "fix(review): rodada refeita", true,
			func(t *testing.T) *deliverScenario { return externalScenario(t, "run-undo-red") },
			func(run *RunState) int { return run.ExternalReview.Rounds }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			twoPhaseEngine(t, s.cfg, tc.artifact, tc.first, tc.second)
			if tc.redTests {
				failingOnce(t, s.cfg)
			}
			sw := newPauseSwitch(t, "run", s.cfg, s.run.ID)
			ctx := WithPauseSources(context.Background(), sw.sources())
			before := s.state(t, s.run)
			s.probe.during(tc.span+"#1", sw.on)
			if err := s.do(ctx); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested", err)
			}
			if got := s.probe.count(tc.span); got != 1 {
				t.Fatalf("chamadas = %d; esperado 1", got)
			}
			s.assertUndone(t, before)
			if strings.HasPrefix(tc.span, "stage.external-review") {
				ended := findPRJSONEvent(prJSONDeliveryEvents(t, s.cfg, s.run.ID), "external_review.round.ended")
				if len(ended) == 0 || ended[len(ended)-1]["outcome"] != "pause" {
					t.Fatalf("external_review.round.ended = %+v; esperado outcome pause", ended)
				}
				saved, err := LoadRun(s.cfg, s.run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if saved.Delivery != nil && (saved.Delivery.WorktreeInUse || saved.Delivery.WorktreeReason != "") {
					t.Fatalf("delivery snapshot não restaurado: %+v", saved.Delivery)
				}
			}

			sw.off()
			if err := s.do(ctx); err != nil {
				t.Fatalf("rodada refeita: %v", err)
			}
			if got := tc.rounds(s.run); got != 1 {
				t.Fatalf("rodadas = %d; a interrompida não deveria contar", got)
			}
			if got := s.probe.count(tc.span); got != 2 {
				t.Fatalf("chamadas = %d; o veredito antigo não deveria pedir nova tentativa", got)
			}
			if got := strings.TrimSpace(runTestGit(t, s.run.Worktree, "log", "-1", "--format=%s")); got != tc.subject {
				t.Fatalf("commit = %q; esperado %q", got, tc.subject)
			}
			files := runTestGit(t, s.run.Worktree, "show", "--name-only", "--format=", "HEAD")
			if !strings.Contains(files, "novo.txt") || strings.Contains(files, "desfeito.txt") {
				t.Fatalf("arquivos do commit:\n%s", files)
			}
		})
	}
}

func TestDeliverPauseUndoFailureIsNotPause(t *testing.T) {
	s := ciFixScenario(t, "run-undo-fail")
	sw := newPauseSwitch(t, "run", s.cfg, s.run.ID)
	s.probe.during("stage.ci-correct#1", func() {
		sw.on()
		runTestGit(t, s.run.Worktree, "checkout", "-q", "-b", "outra")
	})
	err := s.do(WithPauseSources(context.Background(), sw.sources()))
	if err == nil || errors.Is(err, ErrPauseRequested) || !strings.Contains(err.Error(), "desfazendo rodada interrompida pela pausa") {
		t.Fatalf("err = %v; esperado erro ao desfazer, sem pausa", err)
	}
}

func installGitPauseHook(t *testing.T, action, marker string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	arm := filepath.Join(t.TempDir(), "arm")
	if err := os.WriteFile(arm, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\n%s \"$@\"\ncode=$?\nif [ $code -eq 0 ] && [ \"$1\" = %q ] && [ -f \"$AIW_PAUSE_ARM\" ]; then\n  rm -f \"$AIW_PAUSE_ARM\"\n  : > \"$AIW_PAUSE_MARKER\"\nfi\nexit $code\n", realGit, action)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_PAUSE_ARM", arm)
	t.Setenv("AIW_PAUSE_MARKER", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDeliverPauseCheckpointsBeforeCommit(t *testing.T) {
	cases := []struct {
		name     string
		span     string
		artifact string
		first    string
		build    func(t *testing.T) *deliverScenario
	}{
		{"ci", "stage.ci-correct", "ci-fix-round-1.md", `DECISION: FIX_CODE\nCOMMIT: fix(ci): completa\nDETAILS: ok\n`,
			func(t *testing.T) *deliverScenario { return ciFixScenario(t, "run-complete-ci") }},
		{"review externo", "stage.external-review", "external-review-round-1.md", `DECISION: FIXED\nCOMMIT: fix(review): completa\nREPLY: ok\nITEM_REPLY: pr-comment:IC_external | FIXED | ok\n`,
			func(t *testing.T) *deliverScenario { return externalScenario(t, "run-complete-ext") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			twoPhaseEngine(t, s.cfg, tc.artifact, tc.first, "")
			sw := newPauseSwitch(t, "run", s.cfg, s.run.ID)
			ctx := WithPauseSources(context.Background(), sw.sources())
			before := s.state(t, s.run)
			s.probe.during(tc.span+"#1", sw.on)
			if err := s.do(ctx); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested no checkpoint antes do commit", err)
			}
			if got := s.probe.count(tc.span); got != 1 {
				t.Fatalf("engine chamada %d vez(es); esperado 1", got)
			}
			if got := s.probe.count("stage.test"); got != 1 {
				t.Fatalf("testes = %d; deveriam terminar antes do checkpoint", got)
			}
			s.assertUndone(t, before)
			if got := s.probe.count("stage.test"); got != 1 {
				t.Fatalf("testes refeitos no rollback: %d", got)
			}
			sw.off()
		})
	}
}

func TestDeliverPauseBeforePushUndoesLocalCommit(t *testing.T) {
	cases := []struct {
		name     string
		artifact string
		first    string
		second   string
		subject  string
		build    func(t *testing.T) *deliverScenario
	}{
		{
			"ci", "ci-fix-round-1.md",
			`DECISION: FIX_CODE\nCOMMIT: fix(ci): primeira\nDETAILS: ok\n`,
			`DECISION: FIX_CODE\nCOMMIT: fix(ci): refeita\nDETAILS: ok\n`,
			"fix(ci): refeita",
			func(t *testing.T) *deliverScenario { return ciFixScenario(t, "run-pause-push-ci") },
		},
		{
			"review externo", "external-review-round-1.md",
			`DECISION: FIXED\nCOMMIT: fix(review): primeira\nREPLY: ok\nITEM_REPLY: pr-comment:IC_external | FIXED | ok\n`,
			`DECISION: FIXED\nCOMMIT: fix(review): refeita\nREPLY: ok\nITEM_REPLY: pr-comment:IC_external | FIXED | ok\n`,
			"fix(review): refeita",
			func(t *testing.T) *deliverScenario { return externalScenario(t, "run-pause-push-ext") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			twoPhaseEngine(t, s.cfg, tc.artifact, tc.first, tc.second)
			initialHead := strings.TrimSpace(runTestGit(t, s.run.Worktree, "rev-parse", "HEAD"))
			remoteBefore, err := worktreeRemoteSHA(t, filepath.Join(s.cfg.Root, "demo"), "origin", s.run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(s.cfg.RunsDir(), s.run.ID, PauseMarker)
			installGitPauseHook(t, "commit", marker)
			ctx := WithPauseSources(context.Background(), PauseSources{RunMarker: true})
			before := s.state(t, s.run)
			if err := s.do(ctx); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested no checkpoint antes do push", err)
			}
			s.assertUndone(t, before)
			if head := strings.TrimSpace(runTestGit(t, s.run.Worktree, "rev-parse", "HEAD")); head != initialHead {
				t.Fatalf("commit local não foi desfeito: head=%s inicial=%s", head, initialHead)
			}
			remoteAfter, err := worktreeRemoteSHA(t, filepath.Join(s.cfg.Root, "demo"), "origin", s.run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(remoteAfter) != strings.TrimSpace(remoteBefore) {
				t.Fatalf("remote mudou: %q -> %q", remoteBefore, remoteAfter)
			}
			if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}

			if err := s.do(ctx); err != nil {
				t.Fatalf("análise refeita: %v", err)
			}
			if got := strings.TrimSpace(runTestGit(t, s.run.Worktree, "log", "-1", "--format=%s")); got != tc.subject {
				t.Fatalf("commit = %q; esperado %q", got, tc.subject)
			}
			head := strings.TrimSpace(runTestGit(t, s.run.Worktree, "rev-parse", "HEAD"))
			remoteAfter, err = worktreeRemoteSHA(t, filepath.Join(s.cfg.Root, "demo"), "origin", s.run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(remoteAfter) != head {
				t.Fatalf("head remoto = %q; esperado %q", remoteAfter, head)
			}
			loaded, err := LoadRun(s.cfg, s.run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "review externo" {
				if loaded.ExternalReview.AnalysisSeq != 1 {
					t.Fatalf("AnalysisSeq = %d; esperado 1 (mesma análise)", loaded.ExternalReview.AnalysisSeq)
				}
				if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-round-1.md")); err != nil {
					t.Fatalf("artefato da análise refeita ausente: %v", err)
				}
			} else if loaded.CIFix.Rounds != 1 {
				t.Fatalf("CIFix.Rounds = %d; esperado 1", loaded.CIFix.Rounds)
			}
		})
	}
}

func TestDeliverPauseAfterPushConcludesAnalysis(t *testing.T) {
	cases := []struct {
		name     string
		artifact string
		first    string
		build    func(t *testing.T) *deliverScenario
	}{
		{"ci", "ci-fix-round-1.md", `DECISION: FIX_CODE\nCOMMIT: fix(ci): completa\nDETAILS: ok\n`,
			func(t *testing.T) *deliverScenario { return ciFixScenario(t, "run-pause-after-push-ci") }},
		{"review externo", "external-review-round-1.md", `DECISION: FIXED\nCOMMIT: fix(review): completa\nREPLY: ok\nITEM_REPLY: pr-comment:IC_external | FIXED | ok\n`,
			func(t *testing.T) *deliverScenario { return externalScenario(t, "run-pause-after-push-ext") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			twoPhaseEngine(t, s.cfg, tc.artifact, tc.first, "")
			marker := filepath.Join(s.cfg.RunsDir(), s.run.ID, PauseMarker)
			installGitPauseHook(t, "push", marker)
			ctx := WithPauseSources(context.Background(), PauseSources{RunMarker: true})
			if err := s.do(ctx); err != nil {
				t.Fatalf("pausa após push não pode desfazer a análise: %v", err)
			}
			head := strings.TrimSpace(runTestGit(t, s.run.Worktree, "rev-parse", "HEAD"))
			remoteAfter, err := worktreeRemoteSHA(t, filepath.Join(s.cfg.Root, "demo"), "origin", s.run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(remoteAfter) != head {
				t.Fatalf("head remoto = %q; esperado %q", remoteAfter, head)
			}
			loaded, err := LoadRun(s.cfg, s.run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "review externo" {
				if loaded.ExternalReview.AnalysisSeq != 1 || loaded.ExternalReview.Rounds != 1 {
					t.Fatalf("estado = %+v", loaded.ExternalReview)
				}
				if len(loaded.ExternalReview.Processed) != 1 || loaded.ExternalReview.Processed[0] != "pr-comment:IC_external" {
					t.Fatalf("Processed = %+v", loaded.ExternalReview.Processed)
				}
				events := findPRJSONEvent(prJSONDeliveryEvents(t, s.cfg, s.run.ID), "external_review.fixed")
				if len(events) != 1 || events[0]["counted"] != true {
					t.Fatalf("external_review.fixed = %+v", events)
				}
			} else {
				if loaded.CIFix.Rounds != 1 || loaded.CIFix.LastHead != head {
					t.Fatalf("CIFix = %+v", loaded.CIFix)
				}
				if countEvents(t, s.cfg, s.run.ID, "ci.fix.pushed") != 1 {
					t.Fatal("ci.fix.pushed ausente")
				}
			}
			if err := s.p.stopRequested(ctx, s.p.runDir(s.run)); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("pausa ativa não seria observada no próximo checkpoint: %v", err)
			}
			if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}

func verifyCheck(status, conclusion string) []prCheck {
	return []prCheck{{Name: "verify", Status: status, Conclusion: conclusion}}
}

func TestPauseWhileWaitingCI(t *testing.T) {
	t.Parallel()
	open := prStatus{State: "OPEN", Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN", HeadRefOid: "h1"}
	with := func(checks []prCheck) prStatus {
		status := open
		status.StatusChecks = checks
		return status
	}
	pending, failed, ready := with(verifyCheck("IN_PROGRESS", "")), with(verifyCheck("COMPLETED", "FAILURE")), with(verifyCheck("COMPLETED", "SUCCESS"))
	await := func(ctx context.Context, p *Pipeline, run *RunState, trace telemetry.Trace) error {
		return p.awaitAndMergePR(ctx, run, trace, 0, false)
	}
	cases := []struct {
		name     string
		statuses []prStatus
		ciFix    bool
		act      func(ctx context.Context, p *Pipeline, run *RunState, trace telemetry.Trace) error
	}{
		{"checks pendentes", []prStatus{pending}, false, await},
		{"log transitório na correção", []prStatus{failed}, true, await},
		{"log transitório no bloqueio", []prStatus{failed}, false, await},
		{"regressão antes do merge", []prStatus{ready, pending}, false, await},
		{"refresh da base", []prStatus{ready, pending}, false, func(ctx context.Context, p *Pipeline, run *RunState, trace telemetry.Trace) error {
			return p.ensureBaseInBranch(ctx, run, nil, trace)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			provider := &stubCIProvider{}
			p := newResumePipeline(t, root, provider)
			p.Cfg.Delivery.CIFix = boolPtr(tc.ciFix)
			p.Cfg.Delivery.CITimeout = config.Duration(time.Hour)
			p.Cfg.Delivery.CIPollInterval = config.Duration(time.Hour)
			p.CI = &fakeCIProvider{err: ci.ErrTransient}
			run := newResumeRun(root, filepath.Join(root, "ausente"))
			if err := SaveRun(p.Cfg, run); err != nil {
				t.Fatal(err)
			}
			sw := newPauseSwitch(t, "run", p.Cfg, run.ID)
			provider.StatusFn = func(context.Context, *RunState) (prStatus, error) {
				call := provider.ChecksCalls
				if call >= len(tc.statuses) {
					sw.on()
					call = len(tc.statuses)
				}
				return tc.statuses[call-1], nil
			}
			ctx, cancel := context.WithTimeout(WithPauseSources(context.Background(), sw.sources()), 5*time.Second)
			defer cancel()
			trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.wait"})
			if err := tc.act(ctx, p, run, trace); !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested", err)
			}
			if got := deliveryStatusOf(run); got != "" && got != "waiting_ci" {
				t.Fatalf("delivery.status = %q", got)
			}
			if got := provider.ChecksCalls; got != len(tc.statuses) {
				t.Fatalf("consultas ao PR = %d; esperado %d", got, len(tc.statuses))
			}
		})
	}
}

func TestPauseRestoresDeliveryStatusWhileAwaiting(t *testing.T) {
	cases := []struct {
		name   string
		build  func(t *testing.T) (*Pipeline, *config.Config, *RunState)
		status prStatus
	}{
		{"ci", func(t *testing.T) (*Pipeline, *config.Config, *RunState) {
			s := ciFixScenario(t, "run-await-ci")
			return s.p, s.cfg, s.run
		}, prStatus{State: "OPEN", Mergeable: "MERGEABLE", StatusChecks: verifyCheck("COMPLETED", "FAILURE")}},
		{"conflito", func(t *testing.T) (*Pipeline, *config.Config, *RunState) {
			f := conflictedBranch(t)
			f.run.PRURL = "https://github.com/owner/repo/pull/7"
			f.run.DeliveryMode = DeliveryModePR
			return f.pipeline, f.cfg, f.run
		}, prStatus{State: "OPEN", Mergeable: "CONFLICTING", BaseRefName: "main"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, cfg, run := tc.build(t)
			cfg.Delivery.ExternalReview = "ignore"
			cfg.Delivery.ResolveConflicts = "auto"
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			sw := newPauseSwitch(t, "run", cfg, run.ID)
			p.CheckProvider = &stubCIProvider{StatusFn: func(context.Context, *RunState) (prStatus, error) {
				sw.on()
				return tc.status, nil
			}}
			probe := probeCalls(p)
			ctx := WithPauseSources(context.Background(), sw.sources())
			err := p.awaitAndMergePR(ctx, run, p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID}), 0, false)
			if !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested", err)
			}
			if got := deliveryStatusOf(run); got != "waiting_ci" {
				t.Fatalf("delivery.status = %q; esperado waiting_ci", got)
			}
			if probe.count("stage.ci-correct")+probe.count("stage.conflict") != 0 {
				t.Fatal("engine chamada com a pausa ligada")
			}
		})
	}
}

func TestMergeReadyPRWithGlobalPause(t *testing.T) {
	t.Parallel()
	for _, cancelMarker := range []bool{false, true} {
		f := newDeliveryPollFixture(t, "run-merge-ready")
		f.cfg.Delivery.Merge = MergeModeAuto
		f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
			status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}
			if len(f.seam.mergeCalls()) > 0 {
				status.State = "MERGED"
			}
			return status, nil
		}
		newPauseSwitch(t, "global", f.cfg, f.run.ID).on()
		if cancelMarker {
			writeTestFile(t, filepath.Join(f.cfg.RunsDir(), f.run.ID, CancelMarker), "")
		}
		if err := f.pipeline.MergePR(context.Background(), f.run.ID); err != nil {
			t.Fatalf("merge de PR pronto com pausa global (CANCEL=%v): %v", cancelMarker, err)
		}
		if loaded := f.reload(t); !loaded.PRMerged || loaded.Status != "succeeded" {
			t.Fatalf("run = %s, merged = %v", loaded.Status, loaded.PRMerged)
		}
	}
}

func TestDeliveryPollPausedMidPass(t *testing.T) {
	t.Parallel()
	fixtures := map[string]func(*testing.T, string) *deliveryPollFixture{
		MergeModeManual:    newManualDeliveryPollFixture,
		MergeModeDelegated: newDeliveryPollFixture,
	}
	for mode, build := range fixtures {
		for _, kind := range []string{"global", "run", "drain-file"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				f := build(t, "run-poll-mid")
				f.cfg.Delivery.CIFix = boolPtr(true)
				f.cfg.Delivery.CIFixChecks = []string{"verify"}
				f.cfg.Delivery.MaxCIFixRounds = 2
				f.pipeline.CI = &fakeCIProvider{result: ci.LogResult{Log: "falhou\n"}}
				probe := probeCalls(f.pipeline)
				sw := newPauseSwitch(t, kind, f.cfg, f.run.ID)
				f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
					sw.on()
					return prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", StatusChecks: verifyCheck("COMPLETED", "FAILURE")}, nil
				}
				result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
				if err != nil || !result.Skipped || result.Reason != ErrPauseRequested.Error() {
					t.Fatalf("PollDelivery = %+v, %v; esperado skipped por pausa", result, err)
				}
				if got := deliveryPollEvents(t, f.cfg, f.run.ID); len(got) != 0 {
					t.Fatalf("delivery.poll = %+v", got)
				}
				loaded := f.reload(t)
				if ok, reason := DeliveryPollEligible(loaded, mode); !ok {
					t.Fatalf("run deixou de ser elegível: %s", reason)
				}
				if loaded.CIFix != nil && loaded.CIFix.Rounds != 0 {
					t.Fatalf("rodadas de CI = %d", loaded.CIFix.Rounds)
				}
				if got := probe.count("stage.ci-correct"); got != 0 {
					t.Fatalf("engine chamada %d vez(es)", got)
				}
			})
		}
	}
}

func assertSyncPaused(t *testing.T, p *Pipeline, cfg *config.Config, before *RunState, sources PauseSources) {
	t.Helper()
	probe := probeCalls(p)
	git := func(args ...string) string { return strings.TrimSpace(runTestGit(t, before.Worktree, args...)) }
	head := git("rev-parse", "HEAD")
	result, err := p.SyncBranch(WithPauseSources(context.Background(), sources), before.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if !errors.Is(err, ErrPauseRequested) || result.Result != "failed" || result.Error != ErrPauseRequested.Error() {
		t.Fatalf("SyncBranch = %+v, %v; esperado failed por pausa", result, err)
	}
	if got := probe.count("stage.conflict"); got != 0 {
		t.Fatalf("engine chamada %d vez(es)", got)
	}
	if git("rev-parse", "HEAD") != head || git("status", "--porcelain") != "" {
		t.Fatalf("worktree alterado: %s", git("status"))
	}
	after, err := LoadRun(cfg, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "paused" || !reflect.DeepEqual(after.BranchSync, before.BranchSync) ||
		!reflect.DeepEqual(after.BaseSync, before.BaseSync) || deliveryStatusOf(after) != deliveryStatusOf(before) ||
		after.StackSyncPending != before.StackSyncPending {
		t.Fatalf("run alterada: %s", asJSON(t, after))
	}
	failed := reviewEventsNamed(t, cfg, before.ID, "branch.sync.failed")
	if len(failed) != 1 || failed[0]["stage"] != "pause" {
		t.Fatalf("branch.sync.failed = %+v", failed)
	}
}

func TestSyncBranchPause(t *testing.T) {
	for _, marker := range []string{PauseMarker, CancelMarker} {
		t.Run("marcador "+marker+" não afeta", func(t *testing.T) {
			f := conflictedBranch(t)
			writeTestFile(t, filepath.Join(f.cfg.RunsDir(), f.run.ID, marker), "")
			result, err := f.pipeline.SyncBranch(context.Background(), f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
			if err != nil || result.Result != "synced" {
				t.Fatalf("SyncBranch = %+v, %v", result, err)
			}
		})
	}
	for _, kind := range []string{"global", "drain-file"} {
		t.Run(kind, func(t *testing.T) {
			f := conflictedBranch(t)
			newPauseSwitch(t, kind, f.cfg, f.run.ID).on()
			assertSyncPaused(t, f.pipeline, f.cfg, f.reload(t), PauseSources{DrainFile: true})
		})
	}
	t.Run("pilha", func(t *testing.T) {
		f := newStackedSyncFixture(t, MergeModeManual, true)
		f.cfg.Delivery.ResolveConflicts = "auto"
		newPauseSwitch(t, "global", f.cfg, f.run.ID).on()
		before, err := LoadRun(f.cfg, f.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.p.CheckProvider = &stubCIProvider{Status: prStatus{State: "OPEN"}}
		assertSyncPaused(t, f.p, f.cfg, before, PauseSources{DrainFile: true})
	})
}

func TestCancelMarkerIgnoredOutsideRun(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-cancel")
	marker := filepath.Join(f.cfg.RunsDir(), f.run.ID, CancelMarker)
	writeTestFile(t, marker, "")
	f.cfg.Delivery.CIFix = boolPtr(true)
	f.cfg.Delivery.CIFixChecks = []string{"verify"}
	f.pipeline.CI = &fakeCIProvider{result: ci.LogResult{Log: "falhou\n"}}
	probe := probeCalls(f.pipeline)
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", StatusChecks: verifyCheck("COMPLETED", "FAILURE")}
	if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); errors.Is(err, context.Canceled) {
		t.Fatalf("CANCEL residual cancelou a passagem: %v", err)
	}
	if got := probe.count("stage.ci-correct"); got == 0 {
		t.Fatal("a correção de CI deveria ter sido chamada")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marcador consumido: %v", err)
	}
}
