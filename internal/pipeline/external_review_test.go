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

	"github.com/donwellus/aiw/internal/codebase"
	"github.com/donwellus/aiw/internal/config"
	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

const externalReviewFeedbackFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "CHANGES_REQUESTED",
        "reviews": {
          "nodes": [
            {"id":"R_changes","state":"CHANGES_REQUESTED","body":"Ajuste o erro de parsing.","submittedAt":"2026-01-02T00:00:00Z","url":"https://github.com/owner/repo/pull/42#pullrequestreview-2","author":{"login":"bia"},"commit":{"oid":"abc"}}
          ]
        },
        "reviewThreads": {
          "nodes": [
            {
              "id":"THREAD_open",
              "isResolved":false,
              "isOutdated":false,
              "comments":{"nodes":[
                {"id":"C_external","body":"Cubra o caso de timeout.","path":"a.go","line":10,"createdAt":"2026-01-03T00:00:00Z","url":"u2","author":{"login":"ana"}}
              ]}
            }
          ]
        },
        "comments": {
          "nodes": [
            {"id":"IC_external","body":"Comentário geral externo.","createdAt":"2026-01-04T00:00:00Z","url":"u4","author":{"login":"caio"}},
            {"id":"IC_bot","body":"automatic reviews paused","createdAt":"2026-01-04T00:00:00Z","url":"u6","author":{"login":"review-app","__typename":"Bot"}}
          ]
        }
      }
    }
  }
}`

const externalReviewApprovedFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "APPROVED",
        "reviews": {"nodes": []},
        "reviewThreads": {"nodes": []},
        "comments": {"nodes": []}
      }
    }
  }
}`

const externalReviewRequiredFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "REVIEW_REQUIRED",
        "reviews": {"nodes": []},
        "reviewThreads": {"nodes": []},
        "comments": {"nodes": []}
      }
    }
  }
}`

func TestExternalReviewerUsesCodebaseNotSource(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Delivery: config.DeliveryConfig{ExternalReview: "consume"}}
	p := New(cfg)
	p.Sources = netTestOpener{err: errors.New("source não deveria ser aberta")}
	run := &RunState{
		Source:           "linear",
		Repo:             t.TempDir(),
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/7",
	}
	reviewer, err := p.externalReviewer(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if reviewer == nil {
		t.Fatal("reviewer nulo")
	}
	if _, ok := reviewer.(*hostgithub.Reviewer); !ok {
		t.Fatalf("reviewer = %T; esperado *hostgithub.Reviewer", reviewer)
	}
}

func TestExternalReviewerRejectsNonGitHubProvider(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"local", "unsupported", ""} {
		t.Run(provider, func(t *testing.T) {
			cfg := &config.Config{Delivery: config.DeliveryConfig{ExternalReview: "consume"}}
			p := New(cfg)
			p.Sources = netTestOpener{err: errors.New("source não deveria ser aberta")}
			run := &RunState{
				Source:           "linear",
				Repo:             t.TempDir(),
				CodebaseProvider: provider,
				PRURL:            "https://github.com/owner/repo/pull/7",
			}
			_, err := p.externalReviewer(context.Background(), run)
			var externalErr *codebase.ExternalReviewError
			if !errors.As(err, &externalErr) {
				t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
			}
			for _, fragment := range []string{"delivery.external_review", "consume", "codebase.remote"} {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("mensagem sem %q: %v", fragment, err)
				}
			}
			if provider != "" && !strings.Contains(err.Error(), provider) {
				t.Fatalf("mensagem sem provider %q: %v", provider, err)
			}
		})
	}
}

func TestExternalReviewerIgnoreSkipsResolution(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Delivery: config.DeliveryConfig{ExternalReview: "ignore"}}
	p := New(cfg)
	p.Sources = netTestOpener{err: errors.New("source não deveria ser aberta")}
	run := &RunState{Source: "linear", CodebaseProvider: "local", Repo: t.TempDir()}
	reviewer, err := p.externalReviewer(context.Background(), run)
	if err != nil || reviewer != nil {
		t.Fatalf("reviewer = %v, err = %v; esperado nil, nil", reviewer, err)
	}
}

func TestExternalReviewerFallsBackToCodebaseRemote(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	_ = root
	repo := cfg.ResolvePath(cfg.Codebase.Path)
	runTestGit(t, repo, "remote", "add", "origin", "https://github.com/owner/repo.git")
	cfg.Delivery.ExternalReview = "consume"
	p := New(cfg)
	run := &RunState{
		Source:           "linear",
		Repo:             repo,
		CodebaseProvider: "github",
		CodebaseRemote:   "origin",
	}
	reviewer, err := p.externalReviewer(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reviewer.(*hostgithub.Reviewer); !ok {
		t.Fatalf("reviewer = %T; esperado *hostgithub.Reviewer", reviewer)
	}
}

func TestExternalReviewerRequiresGitHubPRReference(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	_ = root
	repo := cfg.ResolvePath(cfg.Codebase.Path)
	runTestGit(t, repo, "remote", "add", "origin", "https://gitlab.com/owner/repo.git")
	cfg.Delivery.ExternalReview = "consume"
	p := New(cfg)
	run := &RunState{
		Source:           "linear",
		Repo:             repo,
		CodebaseProvider: "github",
		CodebaseRemote:   "origin",
	}
	_, err := p.externalReviewer(context.Background(), run)
	if err == nil || !strings.Contains(err.Error(), "exige PR GitHub") {
		t.Fatalf("err = %v", err)
	}
}

// externalReviewFixture monta uma run delegada com codebase GitHub, source
// arbitrária e gh fake no PATH.
func externalReviewFixture(t *testing.T, runID, sourceName, reviewJSON string) (*Pipeline, *config.Config, *RunState, *stubCIProvider, string, string) {
	t.Helper()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "delegated"
	cfg.Delivery.ExternalReview = "consume"
	cfg.Delivery.RequireCI = boolPtr(false)

	fixer := filepath.Join(t.TempDir(), "fixer.sh")
	script := "#!/bin/sh\nprintf 'correção externa\\n' >> external-fix.txt\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste externo\\nREPLY: corrigido\\nITEM_REPLY: review:R_changes | FIXED | parsing corrigido\\nITEM_REPLY: thread-comment:C_external | FIXED | timeout coberto\\nITEM_REPLY: pr-comment:IC_external | FIXED | comentário geral tratado\\nDETAILS: ajuste aplicado\\n'\n"
	if err := os.WriteFile(fixer, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{fixer}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}

	run, wt := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	run.Source = sourceName
	run.Task.Source = sourceName
	run.PRURL = "https://github.com/owner/repo/pull/42"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusOpen}
	run.ExternalReview = nil
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	ghDir := t.TempDir()
	reviewFile := filepath.Join(ghDir, "review.json")
	if err := os.WriteFile(reviewFile, []byte(reviewJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(ghDir, "gh.log")
	ghScript := `#!/bin/sh
echo "$@" >> "$GH_LOG"
case "$1 $2" in
  "api graphql")
    case "$*" in
      *addPullRequestReviewThreadReply*) printf '{"data":{}}\n' ;;
      *) cat "$GH_REVIEW_FILE" ;;
    esac
    ;;
  "pr comment") exit 0 ;;
  "pr merge") exit 0 ;;
  *) exit 0 ;;
esac
`
	ghPath := filepath.Join(ghDir, "gh")
	if err := os.WriteFile(ghPath, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_REVIEW_FILE", reviewFile)

	head := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
	stub := &stubCIProvider{
		Status: prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			ReviewDecision: "CHANGES_REQUESTED",
			HeadRefOid:     head,
		},
		RefreshFn: func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
			return ProviderAction{Kind: "skip"}, nil
		},
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.Sources = netTestOpener{err: errors.New("source não deveria ser aberta para review")}
	p.CheckProvider = stub
	return p, cfg, run, stub, logPath, reviewFile
}

func ghLogContains(t *testing.T, path, fragment string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		t.Fatal(err)
	}
	return strings.Contains(string(data), fragment)
}

func assertExternalReviewFlow(t *testing.T, sourceName string) {
	t.Helper()
	p, cfg, run, stub, logPath, reviewFile := externalReviewFixture(t, "run-external-review-"+sourceName, sourceName, externalReviewFeedbackFixture)

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeira passagem = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if len(loaded.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("FIXED deveria limpar PendingDecision: %+v", loaded.ExternalReview.PendingDecision)
	}
	processed := map[string]bool{}
	for _, id := range loaded.ExternalReview.Processed {
		processed[id] = true
	}
	for _, want := range []string{"review:R_changes", "thread-comment:C_external", "pr-comment:IC_external"} {
		if !processed[want] {
			t.Fatalf("feedback %q não processado: %v", want, loaded.ExternalReview.Processed)
		}
	}
	if processed["pr-comment:IC_bot"] {
		t.Fatalf("feedback de bot não pode entrar em Processed: %v", loaded.ExternalReview.Processed)
	}
	if !ghLogContains(t, logPath, "api graphql") {
		t.Fatalf("leitura do review não chamou gh api graphql:\n%s", readMaybe(logPath))
	}
	if !ghLogContains(t, logPath, "thread=THREAD_open") || !ghLogContains(t, logPath, "timeout coberto") {
		t.Fatalf("resposta na thread com ITEM_REPLY não ocorreu:\n%s", readMaybe(logPath))
	}
	log := readMaybe(logPath)
	if count := strings.Count(log, "pr comment"); count != 1 {
		t.Fatalf("pr comment chamado %d vez(es); esperado uma única vez por rodada:\n%s", count, log)
	}
	for _, want := range []string{"review:R_changes", "pr-comment:IC_external", "parsing corrigido", "comentário geral tratado"} {
		if !strings.Contains(log, want) {
			t.Fatalf("comentário agregado sem %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "IC_bot") || strings.Contains(log, "automatic reviews paused") {
		t.Fatalf("feedback de bot não deveria ser respondido:\n%s", log)
	}
	feedbackArtifact, err := os.ReadFile(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-feedback-round-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	artifactText := string(feedbackArtifact)
	for _, want := range []string{"review:R_changes", "thread-comment:C_external", "pr-comment:IC_external"} {
		if !strings.Contains(artifactText, want) {
			t.Fatalf("artefato da rodada sem %q:\n%s", want, artifactText)
		}
	}
	if strings.Contains(artifactText, "IC_bot") || strings.Contains(artifactText, "automatic reviews paused") {
		t.Fatalf("artefato da rodada não pode conter o aviso de bot:\n%s", artifactText)
	}
	if !ghLogContains(t, logPath, source.ExternalReplyMarker) {
		t.Fatalf("marcador de resposta ausente:\n%s", readMaybe(logPath))
	}
	if ghLogContains(t, logPath, "pr merge") {
		t.Fatalf("primeira passagem não deveria chamar merge:\n%s", readMaybe(logPath))
	}
	localHead := strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD"))
	if subject := strings.TrimSpace(runTestGit(t, loaded.Worktree, "log", "-1", "--format=%s")); subject != "fix(review): ajuste externo" {
		t.Fatalf("assunto do commit = %q; esperado o COMMIT do corretor", subject)
	}
	remoteSHA, remoteErr := worktreeRemoteSHA(t, filepath.Join(cfg.Root, "demo"), "origin", loaded.Branch)
	if remoteErr != nil {
		t.Fatal(remoteErr)
	}
	if strings.TrimSpace(remoteSHA) != localHead {
		t.Fatalf("head remoto = %q, esperado %q", strings.TrimSpace(remoteSHA), localHead)
	}
	if !ghLogContains(t, logPath, "Corrigido em "+localHead+".") {
		t.Fatalf("resposta FIXED sem o SHA da rodada:\n%s", readMaybe(logPath))
	}
	for _, login := range []string{"bia", "ana", "caio"} {
		if !ghLogContains(t, logPath, "--add-reviewer "+login) {
			t.Fatalf("pedido de nova revisão ausente para %q:\n%s", login, readMaybe(logPath))
		}
	}
	if count := strings.Count(readMaybe(logPath), "pr edit"); count != 1 {
		t.Fatalf("gh pr edit chamado %d vez(es); esperado um lote por rodada:\n%s", count, readMaybe(logPath))
	}

	if err := os.WriteFile(reviewFile, []byte(externalReviewApprovedFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	newHead := strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD"))
	stub.Status.HeadRefOid = newHead
	stub.Status.ReviewDecision = "APPROVED"

	res, err = p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %+v, %v; esperado ErrDeliveryPending do auto-merge", res, err)
	}
	loaded, loadErr = LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if !loaded.Delivery.AutoMergeEnabled || loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled {
		t.Fatalf("auto-merge não armado: %+v", loaded.Delivery)
	}
	if count := strings.Count(readMaybe(logPath), "pr comment"); count != 1 {
		t.Fatalf("segunda passagem publicou novo comentário de topo (%d):\n%s", count, readMaybe(logPath))
	}
	if !ghLogContains(t, logPath, "pr merge https://github.com/owner/repo/pull/42 --auto --squash") {
		t.Fatalf("auto-merge sem --auto --squash:\n%s", readMaybe(logPath))
	}
	if ghLogContains(t, logPath, "--admin") {
		t.Fatalf("auto-merge não deveria usar --admin:\n%s", readMaybe(logPath))
	}
}

func readMaybe(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("(erro lendo %s: %v)", path, err)
	}
	return string(data)
}

func TestExternalReviewLinearSourceFixedAndAdvances(t *testing.T) {
	assertExternalReviewFlow(t, "linear")
}

func TestExternalReviewGitHubSourceRegression(t *testing.T) {
	assertExternalReviewFlow(t, "github")
}

func TestExternalReviewFixedCommitSubject(t *testing.T) {
	p, cfg, run, _, _, _ := externalReviewFixture(t, "run-external-commit-subject", "linear", externalReviewFeedbackFixture)
	script := filepath.Join(t.TempDir(), "fixer.sh")
	body := "#!/bin/sh\nprintf 'correção\\n' >> external-fix-subject.txt\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): assunto exato\\nREPLY: corrigido\\nITEM_REPLY: review:R_changes | FIXED | parsing corrigido\\nITEM_REPLY: thread-comment:C_external | FIXED | timeout coberto\\nITEM_REPLY: pr-comment:IC_external | FIXED | comentário geral tratado\\nDETAILS: ajuste\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if subject := strings.TrimSpace(runTestGit(t, loaded.Worktree, "log", "-1", "--format=%s")); subject != "fix(review): assunto exato" {
		t.Fatalf("assunto do commit = %q", subject)
	}
	if loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d; esperado 1", loaded.ExternalReview.Rounds)
	}
	if countStepEngineCalls(t, cfg, run.ID, "external-review") != 1 {
		t.Fatalf("engine external-review chamado %d vez(es); esperado 1", countStepEngineCalls(t, cfg, run.ID, "external-review"))
	}
	for _, want := range []string{"review:R_changes", "thread-comment:C_external", "pr-comment:IC_external"} {
		found := false
		for _, id := range loaded.ExternalReview.Processed {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("feedback %q não processado: %v", want, loaded.ExternalReview.Processed)
		}
	}
}

func externalReviewRetryScript(t *testing.T, alwaysInvalid bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	script := filepath.Join(dir, "fixer.sh")
	second := "printf 'COMMIT: fix(review): segunda tentativa\\nREPLY: corrigido\\nDETAILS: ajuste\\n'"
	if alwaysInvalid {
		second = "printf 'DECISION: FIXED\\nREPLY: ainda sem commit\\nDETAILS: ajuste\\n'"
	}
	body := "#!/bin/sh\n" +
		"N=$(cat \"$AIW_TEST_COUNT\" 2>/dev/null || echo 0)\n" +
		"N=$((N+1))\n" +
		"echo \"$N\" > \"$AIW_TEST_COUNT\"\n" +
		"printf 'correção retry\\n' >> external-fix-retry.txt\n" +
		"if [ \"$N\" -eq 1 ]; then\n" +
		"  printf 'DECISION: FIXED\\nREPLY: sem commit\\nDETAILS: ajuste\\n'\n" +
		"else\n" +
		"  " + second + "\n" +
		"fi\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_TEST_COUNT", counter)
	return script, counter
}

func TestExternalReviewCommitRetryThenFixed(t *testing.T) {
	p, cfg, run, _, _, _ := externalReviewFixture(t, "run-external-commit-retry", "linear", externalReviewFeedbackFixture)
	script, _ := externalReviewRetryScript(t, false)
	cfg.Engines["retry-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "retry-fixer"}}

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if subject := strings.TrimSpace(runTestGit(t, loaded.Worktree, "log", "-1", "--format=%s")); subject != "fix(review): segunda tentativa" {
		t.Fatalf("assunto do commit = %q", subject)
	}
	if loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d; retry não pode incrementar", loaded.ExternalReview.Rounds)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "external-review"); calls != 2 {
		t.Fatalf("engine external-review chamado %d vez(es); esperado 2", calls)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	invalid := findPRJSONEvent(events, "external_review.commit_invalid")
	if len(invalid) != 1 || invalid[0]["attempt"] != float64(1) || invalid[0]["blocked"] != false || invalid[0]["counted"] != true || invalid[0]["round"] != float64(1) {
		t.Fatalf("eventos external_review.commit_invalid = %+v", invalid)
	}
	if fixed := findPRJSONEvent(events, "external_review.fixed"); len(fixed) != 1 || fixed[0]["counted"] != true || fixed[0]["round"] != float64(1) {
		t.Fatalf("eventos external_review.fixed = %+v", fixed)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-blocked.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry válido não pode criar external-review-blocked.md: %v", err)
	}
	if loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("AnalysisSeq = %d; esperado 1", loaded.ExternalReview.AnalysisSeq)
	}
}

func TestExternalReviewCommitInvalidBlocks(t *testing.T) {
	p, cfg, run, _, logPath, _ := externalReviewFixture(t, "run-external-commit-blocked", "linear", externalReviewFeedbackFixture)
	script, _ := externalReviewRetryScript(t, true)
	cfg.Engines["retry-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "retry-fixer"}}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("não deveria criar commit: antes=%s depois=%s", headBefore, headAfter)
	}
	if len(loaded.ExternalReview.Processed) != 0 {
		t.Fatalf("bloqueio não pode marcar Processed: %v", loaded.ExternalReview.Processed)
	}
	if loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d; esperado 1", loaded.ExternalReview.Rounds)
	}
	if loaded.ExternalReview.ConflictPath == "" {
		t.Fatal("ConflictPath vazio")
	}
	if loaded.Delivery == nil || loaded.Delivery.Status == DeliveryStatusNeedsDecision || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v; esperado awaiting_review sem needs_decision", loaded.Delivery)
	}
	if len(loaded.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("PendingDecision = %v; esperado vazio", loaded.ExternalReview.PendingDecision)
	}
	ended := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.round.ended")
	if len(ended) == 0 || ended[len(ended)-1]["outcome"] != "commit_invalid" {
		t.Fatalf("external_review.round.ended = %+v; esperado outcome commit_invalid", ended)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-blocked.md")); err != nil {
		t.Fatalf("artefato de bloqueio ausente: %v", err)
	}
	allEvents := prJSONDeliveryEvents(t, cfg, run.ID)
	events := findPRJSONEvent(allEvents, "external_review.commit_invalid")
	if len(events) != 2 {
		t.Fatalf("eventos external_review.commit_invalid = %d; esperado 2", len(events))
	}
	if events[0]["attempt"] != float64(1) || events[0]["blocked"] != false || events[0]["counted"] != true || events[0]["round"] != float64(1) {
		t.Fatalf("primeiro evento inesperado: %+v", events[0])
	}
	if events[1]["attempt"] != float64(2) || events[1]["blocked"] != true || events[1]["counted"] != true || events[1]["round"] != float64(1) {
		t.Fatalf("segundo evento deveria ter attempt=2, blocked=true, counted=true: %+v", events[1])
	}
	if fixed := findPRJSONEvent(allEvents, "external_review.fixed"); len(fixed) != 0 {
		t.Fatalf("bloqueio não pode emitir fixed: %+v", fixed)
	}
	if loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("AnalysisSeq = %d; esperado 1", loaded.ExternalReview.AnalysisSeq)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "external-review"); calls != 2 {
		t.Fatalf("engine external-review chamado %d vez(es); esperado 2", calls)
	}
	if ghLogContains(t, logPath, "addPullRequestReviewThreadReply") || ghLogContains(t, logPath, "pr comment") {
		t.Fatalf("bloqueio não pode responder ao revisor:\n%s", readMaybe(logPath))
	}
}

func TestExternalReviewNoActionDoesNotRequireCommit(t *testing.T) {
	p, cfg, run, _, _, _ := externalReviewFixture(t, "run-external-noaction-commit", "linear", externalReviewFeedbackFixture)
	script := filepath.Join(t.TempDir(), "no-action.sh")
	body := "#!/bin/sh\nprintf 'DECISION: NO_ACTION\\nREPLY: sem mudança\\nITEM_REPLY: review:R_changes | DEFENDED | já atendido\\nDETAILS: já atendido\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["no-action"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "no-action"}}

	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume erro = %v; esperado pendência de entrega, não bloqueio de COMMIT", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.Processed) == 0 {
		t.Fatal("NO_ACTION deveria marcar feedback como processado")
	}
	if loaded.ExternalReview.Rounds != 0 {
		t.Fatalf("Rounds = %d; NO_ACTION não consome rodada", loaded.ExternalReview.Rounds)
	}
	if loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("AnalysisSeq = %d; esperado 1", loaded.ExternalReview.AnalysisSeq)
	}
	noActionEvents := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.no_action")
	if len(noActionEvents) != 1 || noActionEvents[0]["counted"] != false || noActionEvents[0]["round"] != float64(1) {
		t.Fatalf("eventos external_review.no_action = %+v", noActionEvents)
	}
	if events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.commit_invalid"); len(events) != 0 {
		t.Fatalf("NO_ACTION não pode emitir commit_invalid: %+v", events)
	}
	if countStepEngineCalls(t, cfg, run.ID, "external-review") != 1 {
		t.Fatalf("NO_ACTION não deveria fazer retry")
	}
}

func TestExternalReviewConflictResumesNextRound(t *testing.T) {
	p, cfg, run, _, logPath, _ := externalReviewFixture(t, "run-external-conflict-resume", "linear", externalReviewFeedbackFixture)

	conflictFixer := filepath.Join(t.TempDir(), "conflict-fixer.sh")
	script := "#!/bin/sh\nprintf 'DECISION: CONFLICT\\nREPLY: conflito de escopo\\nITEM_REPLY: thread-comment:C_external | precisa decidir\\nDETAILS: o pedido muda a spec\\n'\n"
	if err := os.WriteFile(conflictFixer, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["conflict-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{conflictFixer}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "conflict-fixer"}}
	cfg.Delivery.ExternalReply = "auto"
	p.Cfg.Delivery.ExternalReply = "auto"

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeira passagem = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.Processed) != 0 {
		t.Fatalf("conflito não pode marcar Processed: %+v", loaded.ExternalReview.Processed)
	}
	wantPending := []string{"review:R_changes", "thread-comment:C_external", "pr-comment:IC_external"}
	assertIDs(t, loaded.ExternalReview.PendingDecision, wantPending)
	if loaded.ExternalReview.ConflictPath == "" {
		t.Fatalf("ConflictPath vazio: %+v", loaded.ExternalReview)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-conflict.md")); err != nil {
		t.Fatalf("artefato de conflito ausente: %v", err)
	}
	log := readMaybe(logPath)
	if !strings.Contains(log, "addPullRequestReviewThreadReply") {
		t.Fatalf("resposta na thread ausente:\n%s", log)
	}
	if count := strings.Count(log, "pr comment"); count != 1 {
		t.Fatalf("pr comment chamado %d vez(es); esperado exatamente um agregado:\n%s", count, log)
	}
	if strings.Contains(log, "pr merge") {
		t.Fatalf("conflito não deveria chamar merge:\n%s", log)
	}

	res, err = p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	loaded, err = LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalReview.Rounds != 0 {
		t.Fatalf("Rounds = %d; conflito não consome rodada de correção", loaded.ExternalReview.Rounds)
	}
	if loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("AnalysisSeq = %d; esperado 1 (pendência de decisão não pode reanalisar)", loaded.ExternalReview.AnalysisSeq)
	}
	if _, err := os.Stat(filepath.Join(loaded.Worktree, ".aiw-run", "external-review-round-2.md")); !os.IsNotExist(err) {
		t.Fatalf("nova rodada não deveria ser gerada com pending_decision: %v", err)
	}
	if len(loaded.ExternalReview.Processed) != 0 {
		t.Fatalf("conflito não pode marcar Processed: %+v", loaded.ExternalReview.Processed)
	}
	assertIDs(t, loaded.ExternalReview.PendingDecision, wantPending)
}

func TestExternalReviewFixedFailsWhenSHAUnavailable(t *testing.T) {
	p, cfg, run, _, logPath, _ := externalReviewFixture(t, "run-external-sha-fail", "linear", externalReviewFeedbackFixture)
	sentinel := filepath.Join(t.TempDir(), "sha-fail")
	t.Setenv("AIW_SHA_FAIL_SENTINEL", sentinel)

	fixer := filepath.Join(t.TempDir(), "sha-fixer.sh")
	script := "#!/bin/sh\nprintf 'correção externa\\n' >> external-fix.txt\ntouch \"$AIW_SHA_FAIL_SENTINEL\"\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste externo\\nREPLY: corrigido\\nITEM_REPLY: review:R_changes | FIXED | parsing corrigido\\nITEM_REPLY: thread-comment:C_external | FIXED | timeout coberto\\nITEM_REPLY: pr-comment:IC_external | FIXED | comentário geral tratado\\nDETAILS: ajuste aplicado\\n'\n"
	if err := os.WriteFile(fixer, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["sha-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{fixer}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "sha-fixer"}}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapperDir := t.TempDir()
	wrapper := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"rev-parse\" ] && [ \"$2\" = \"HEAD\" ] && [ -e \"$AIW_SHA_FAIL_SENTINEL\" ]; then\n  echo 'falha simulada de SHA' >&2\n  exit 1\nfi\nexec %q \"$@\"\n", realGit)
	if err := os.WriteFile(filepath.Join(wrapperDir, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	originalHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	remoteBefore, err := worktreeRemoteSHA(t, filepath.Join(cfg.Root, "demo"), "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %v; esperado ErrDeliveryPending", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.Processed) != 0 {
		t.Fatalf("falha de SHA não pode marcar Processed: %+v", loaded.ExternalReview.Processed)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status == DeliveryStatusAnswering ||
		loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("erro após answering deixou estado ativo preso: %+v", loaded.Delivery)
	}
	if view := DeriveDeliveryStateView(loaded); view == nil || view.Status != DeliveryStatusAwaitingReview ||
		view.WorktreeInUse || view.WorktreeReason != "" || view.Reason == "" {
		t.Fatalf("delivery_state após falha de SHA = %+v", view)
	}
	log := readMaybe(logPath)
	for _, unwanted := range []string{"addPullRequestReviewThreadReply", "pr comment", "pr edit"} {
		if strings.Contains(log, unwanted) {
			t.Fatalf("falha de SHA não pode publicar (%q):\n%s", unwanted, log)
		}
	}
	if err := os.Remove(sentinel); err != nil {
		t.Fatal(err)
	}
	remoteSHA, remoteErr := worktreeRemoteSHA(t, filepath.Join(cfg.Root, "demo"), "origin", loaded.Branch)
	if remoteErr != nil {
		t.Fatal(remoteErr)
	}
	if strings.TrimSpace(remoteSHA) != strings.TrimSpace(remoteBefore) {
		t.Fatalf("head remoto = %q; esperado inalterado %q", strings.TrimSpace(remoteSHA), strings.TrimSpace(remoteBefore))
	}
	// O commit local da correção existe, mas não foi empurrado.
	if head := strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD")); head == originalHead {
		t.Fatalf("commit da correção deveria existir localmente antes da falha de SHA")
	}
}

func TestExternalReviewRequireLinearBlocksUntilApproved(t *testing.T) {
	p, cfg, run, stub, logPath, reviewFile := externalReviewFixture(t, "run-external-review-require", "linear", externalReviewRequiredFixture)
	cfg.Delivery.ExternalReview = "require"
	p.Cfg.Delivery.ExternalReview = "require"
	stub.Status.ReviewDecision = "REVIEW_REQUIRED"

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeira passagem = %+v, %v; esperado pendente", res, err)
	}
	if ghLogContains(t, logPath, "pr merge") {
		t.Fatalf("review pendente não deveria armar merge:\n%s", readMaybe(logPath))
	}

	if err := os.WriteFile(reviewFile, []byte(externalReviewApprovedFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, loadErr := LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	stub.Status.HeadRefOid = strings.TrimSpace(runTestGit(t, loaded.Worktree, "rev-parse", "HEAD"))
	stub.Status.ReviewDecision = "APPROVED"

	res, err = p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %+v, %v; esperado pendente do auto-merge", res, err)
	}
	loaded, loadErr = LoadRun(cfg, run.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if !loaded.Delivery.AutoMergeEnabled || loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled {
		t.Fatalf("auto-merge não armado: %+v", loaded.Delivery)
	}
	if !ghLogContains(t, logPath, "--auto --squash") {
		t.Fatalf("auto-merge ausente:\n%s", readMaybe(logPath))
	}
}

func TestExternalReviewRunFailsForLocalCodebase(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.ExternalReview = "consume"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	_, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	var externalErr *codebase.ExternalReviewError
	if !errors.As(err, &externalErr) {
		t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
	}
	if errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro de config não pode ser ErrDeliveryPending: %v", err)
	}
	assertNoRunDirs(t, cfg)
}

func TestExternalReviewRunFailsForUnsupportedCodebase(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	runTestGit(t, repo, "remote", "add", "origin", "https://gitlab.com/owner/repo.git")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.ExternalReview = "require"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	_, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	var externalErr *codebase.ExternalReviewError
	if !errors.As(err, &externalErr) {
		t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
	}
	if !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("mensagem sem provider unsupported: %v", err)
	}
	assertNoRunDirs(t, cfg)
}

func TestExternalReviewResumeFailsForLocalCodebase(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.ExternalReview = "consume"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-external-local-resume", DeliveryModePR)
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	var externalErr *codebase.ExternalReviewError
	if !errors.As(err, &externalErr) {
		t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
	}
	if !strings.Contains(err.Error(), "delivery.external_review") || !strings.Contains(err.Error(), "local") {
		t.Fatalf("mensagem inespecífica: %v", err)
	}
	if errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro de config não pode ser ErrDeliveryPending: %v", err)
	}
}

func TestExternalReviewMergePRFailsForLocalCodebase(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	_ = root
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.ExternalReview = "consume"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-external-local-mergepr", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/42"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusOpen}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	err := p.MergePR(context.Background(), run.ID)
	var externalErr *codebase.ExternalReviewError
	if !errors.As(err, &externalErr) {
		t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
	}
	if errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro de config não pode ser ErrDeliveryPending: %v", err)
	}
}

func TestExternalReviewMergeRunFailsForLocalCodebase(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.ExternalReview = "consume"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-external-local-mergerun", DeliveryModeLocal)
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	_, err := p.MergeRun(context.Background(), run.ID)
	var externalErr *codebase.ExternalReviewError
	if !errors.As(err, &externalErr) {
		t.Fatalf("err = %v (%T); esperado *ExternalReviewError", err, err)
	}
}
