package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func assertNoRunDirs(t *testing.T, cfg *config.Config) {
	t.Helper()
	entries, err := os.ReadDir(cfg.RunsDir())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("nenhuma run deveria ter sido criada: %v", entries)
	}
}

// seedDeliveryRun cria uma run pausada no estágio deliver com todas as etapas
// anteriores concluídas e um commit no worktree.
func seedDeliveryRun(t *testing.T, cfg *config.Config, task *source.Task, ref source.Ref, runID, mode string) (*RunState, *worktree.Worktree) {
	t.Helper()
	ctx := context.Background()
	repo := cfg.ResolvePath(cfg.Codebase.Path)
	if strings.TrimSpace(repo) == "" {
		repo = cfg.Root
	}
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), runID, "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wt.Path, "change-"+runID+".txt"), "change\n")
	runTestGit(t, wt.Path, "add", "-A")
	runTestGit(t, wt.Path, "commit", "-m", "implement")
	now := time.Now().UTC()
	run := &RunState{
		ID:               runID,
		Task:             *task,
		Source:           task.Source,
		Ref:              ref,
		Repo:             repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseProvider: "local",
		Status:           "paused",
		Stage:            "deliver",
		DeliveryMode:     mode,
		Gates:            map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts:        map[string]string{},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	for _, name := range stageOrder {
		status := "done"
		if name == "deliver" {
			status = "pending"
		}
		run.Stages = append(run.Stages, StageState{Name: name, Status: status})
	}
	dir := filepath.Join(cfg.RunsDir(), runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, dir); err != nil {
		t.Fatal(err)
	}
	return run, wt
}

func TestDeliveryModeMatrix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		configured string
		remote     string
		provider   string
		want       string
		wantErr    []string
	}{
		{name: "none sem remote", configured: "none", want: DeliveryModeNone},
		{name: "none com remote", configured: "none", remote: "origin", provider: "github", want: DeliveryModeNone},
		{name: "local sem remote", configured: "local", provider: "local", want: DeliveryModeLocal},
		{name: "local github", configured: "local", remote: "origin", provider: "github", want: DeliveryModeLocal},
		{name: "local unsupported", configured: "local", remote: "upstream", provider: "unsupported", want: DeliveryModeLocal},
		{name: "pr sem remote", configured: "pr", provider: "local", wantErr: []string{"delivery.mode: pr", "provider GitHub"}},
		{name: "pr unsupported", configured: "pr", remote: "upstream", provider: "unsupported", wantErr: []string{"delivery.mode: pr", "provider GitHub"}},
		{name: "pr github", configured: "pr", remote: "origin", provider: "github", want: DeliveryModePR},
		{name: "auto sem remote", configured: "auto", provider: "local", want: DeliveryModeLocal},
		{name: "auto github", configured: "auto", remote: "origin", provider: "github", want: DeliveryModePR},
		{name: "auto unsupported", configured: "auto", remote: "upstream", provider: "unsupported", wantErr: []string{"delivery.mode: auto", "local ou none"}},
		{name: "remote none equivale vazio", configured: "auto", remote: "none", provider: "local", want: DeliveryModeLocal},
		{name: "mode vazio equivale auto", configured: "", provider: "local", want: DeliveryModeLocal},
		{name: "mode desconhecido", configured: "bogus", wantErr: []string{"delivery.mode inválido"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDeliveryMode(tc.configured, tc.remote, tc.provider)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("esperava erro, obteve %q", got)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("erro %q não contém %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("erro inesperado: %v", err)
			}
			if got != tc.want {
				t.Fatalf("mode = %q, esperado %q", got, tc.want)
			}
		})
	}

	enabled := true
	disabled := false
	configuredCases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{name: "config nil", cfg: nil, want: DeliveryModeAuto},
		{name: "mode explícito vence", cfg: &config.Config{Delivery: config.DeliveryConfig{Mode: " local ", PR: &enabled}}, want: DeliveryModeLocal},
		{name: "legado true", cfg: &config.Config{Delivery: config.DeliveryConfig{PR: &enabled}}, want: DeliveryModePR},
		{name: "legado false", cfg: &config.Config{Delivery: config.DeliveryConfig{PR: &disabled}}, want: DeliveryModeLocal},
		{name: "legado ausente", cfg: &config.Config{Delivery: config.DeliveryConfig{}}, want: DeliveryModeAuto},
	}
	for _, tc := range configuredCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := configuredDeliveryMode(tc.cfg); got != tc.want {
				t.Fatalf("configuredDeliveryMode = %q, esperado %q", got, tc.want)
			}
		})
	}

	providerCases := []struct {
		run  *RunState
		want string
	}{
		{run: nil, want: "local"},
		{run: &RunState{CodebaseProvider: "github"}, want: "github"},
		{run: &RunState{CodebaseProvider: "unsupported"}, want: "unsupported"},
		{run: &RunState{CodebaseProvider: "LOCAL"}, want: "local"},
		{run: &RunState{CodebaseProvider: "folder"}, want: "local"},
		{run: &RunState{}, want: "local"},
	}
	for _, tc := range providerCases {
		if got := codebaseProvider(tc.run); got != tc.want {
			t.Fatalf("codebaseProvider(%+v) = %q, esperado %q", tc.run, got, tc.want)
		}
	}
}

func TestAutoWithoutRemoteIsLocal(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Mode = DeliveryModeAuto
	cfg.Delivery.Merge = "auto"
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal || run.CreatePR {
		t.Fatalf("mode=%q create_pr=%v", run.DeliveryMode, run.CreatePR)
	}
	if run.PRURL != "" {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Kind != "local" || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after == before {
		t.Fatal("main local não avançou")
	}
}

func TestAutoWithGitHubRemoteCreatesPR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeAuto
	cfg.Delivery.Merge = "manual"
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/42")

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModePR || !run.CreatePR {
		t.Fatalf("mode=%q create_pr=%v", run.DeliveryMode, run.CreatePR)
	}
	if run.PRURL != "https://github.com/owner/repo/pull/42" {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Kind != "pull_request" || run.Delivery.Provider != "github" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if seam.Calls != 1 || seam.Base != "main" || seam.Head != run.Branch {
		t.Fatalf("seam = %+v", seam)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("modo pr não deveria avançar a main local")
	}
	remoteSHA, err := worktreeRemoteSHA(t, repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) == "" {
		t.Fatal("push real da branch não chegou ao remote")
	}
}

func TestAutoUnsupportedHostErrors(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModeAuto
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err == nil {
		t.Fatal("auto com host não suportado deveria falhar")
	}
	for _, want := range []string{"delivery.mode: auto", "local ou none"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	assertNoRunDirs(t, cfg)
}

func TestPRModeWithoutRemoteErrors(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err == nil {
		t.Fatal("pr sem remote deveria falhar")
	}
	for _, want := range []string{"delivery.mode: pr", "provider GitHub"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	assertNoRunDirs(t, cfg)
}

func TestPRModeWithNonGitHubRemoteErrors(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addBareRemote(t, repo, "upstream")
	cfg.Codebase.Remote = "upstream"
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err == nil {
		t.Fatal("pr com remote não-GitHub deveria falhar")
	}
	for _, want := range []string{"delivery.mode: pr", "provider GitHub"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	assertNoRunDirs(t, cfg)
}

func TestNoneModeDoesNotDeliver(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Mode = DeliveryModeNone
	cfg.Delivery.Merge = "auto"
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeNone || run.CreatePR {
		t.Fatalf("mode=%q create_pr=%v", run.DeliveryMode, run.CreatePR)
	}
	if run.Delivery != nil || run.PRURL != "" {
		t.Fatalf("none não deveria entregar: delivery=%+v pr=%q", run.Delivery, run.PRURL)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("none não deveria avançar a main")
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("worktree deveria ser preservado: %v", err)
	}
	runTestGit(t, repo, "rev-parse", "--verify", run.Branch)
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "001.md")); err != nil {
		t.Fatalf("task deveria ir para done: %v", err)
	}
	for _, event := range readCIFixEvents(t, cfg.Root, res.RunID) {
		if name, _ := event["name"].(string); strings.HasPrefix(name, "delivery.") {
			t.Fatalf("none emitiu evento de entrega: %+v", event)
		}
	}
}

func TestRunPersistsDeliveryFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mode    string
		prepare func(t *testing.T, root string, cfg *config.Config, p *Pipeline)
	}{
		{
			name: "pr",
			mode: DeliveryModePR,
			prepare: func(t *testing.T, root string, cfg *config.Config, p *Pipeline) {
				repo := filepath.Join(root, "demo")
				addGitHubRemoteMappedToBare(t, repo, "origin")
				cfg.Codebase.Remote = "origin"
				cfg.Delivery.Merge = "manual"
				installPRSeam(p, "https://github.com/owner/repo/pull/7")
			},
		},
		{
			name: "local",
			mode: DeliveryModeLocal,
			prepare: func(t *testing.T, root string, cfg *config.Config, p *Pipeline) {
				cfg.Delivery.Merge = "auto"
			},
		},
		{
			name: "none",
			mode: DeliveryModeNone,
			prepare: func(t *testing.T, root string, cfg *config.Config, p *Pipeline) {
				cfg.Delivery.Merge = "auto"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
			cfg.Delivery.Mode = tc.mode
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			tc.prepare(t, root, cfg, p)

			res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
			if tc.mode == DeliveryModePR {
				if !errors.Is(err, ErrDeliveryPending) || res == nil {
					t.Fatalf("Run = %+v, %v", res, err)
				}
			} else if err != nil {
				t.Fatalf("Run: %v", err)
			}
			run, err := LoadRun(cfg, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if run.DeliveryMode != tc.mode {
				t.Fatalf("DeliveryMode = %q, esperado %q", run.DeliveryMode, tc.mode)
			}
			if run.DeliveryMode == DeliveryModeAuto {
				t.Fatal("auto nunca deve ser persistido")
			}
			if run.CodebaseProvider == "" {
				t.Fatal("CodebaseProvider não persistido")
			}
			if run.BaseBranch != "main" {
				t.Fatalf("BaseBranch = %q", run.BaseBranch)
			}
			if run.CreatePR != (run.DeliveryMode == DeliveryModePR) {
				t.Fatalf("CreatePR = %v com mode %q", run.CreatePR, run.DeliveryMode)
			}
			raw, err := os.ReadFile(filepath.Join(cfg.RunsDir(), res.RunID, "run.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"delivery_mode"`) {
				t.Fatalf("run.json sem delivery_mode:\n%s", raw)
			}
		})
	}
}

func TestResumeKeepsLocalWhenConfigChangesToPR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-resume-local", DeliveryModeLocal)
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModeLocal || loaded.PRURL != "" {
		t.Fatalf("mode=%q pr=%q", loaded.DeliveryMode, loaded.PRURL)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "local" || loaded.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if _, err := os.Stat(filepath.Join(repo, "change-"+run.ID+".txt")); err != nil {
		t.Fatalf("main local não recebeu a mudança: %v", err)
	}
}

func TestResumeKeepsPRWhenConfigChangesToLocal(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "manual"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-resume-pr", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/9"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: "open"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	cfg.Delivery.Mode = DeliveryModeLocal
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE"}}
	stub.Status.HeadRefOid = strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	p.CheckProvider = stub

	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %v; esperado ErrDeliveryPending (review manual do PR)", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModePR || loaded.PRURL != run.PRURL {
		t.Fatalf("mode=%q pr=%q", loaded.DeliveryMode, loaded.PRURL)
	}
	if loaded.Delivery == nil || loaded.Delivery.Kind != "pull_request" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("resume de pr não deveria fazer fast-forward local")
	}
}

func TestResumeNoneDoesNotCreatePR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-resume-none", DeliveryModeNone)
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModeNone {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.Delivery != nil || loaded.PRURL != "" {
		t.Fatalf("none deveria concluir sem entrega: %+v %q", loaded.Delivery, loaded.PRURL)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("none não deveria avançar a main")
	}
}

func TestResumeLegacyRunInfersDeliveryMode(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-legacy-local", "")
	run.Delivery = &DeliveryState{Provider: "local", Kind: "local", Branch: run.Branch, Status: "manual_review"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	if _, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.PRURL != "" {
		t.Fatalf("PRURL = %q", loaded.PRURL)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func TestResumeRejectsCreatePRForLocalMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-create-pr-local", DeliveryModeLocal)
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, CreatePR: true, DisableWriteBack: true})
	if err == nil {
		t.Fatal("CreatePR em modo local deveria falhar")
	}
	for _, want := range []string{"create_pr exige delivery.mode: pr", `"local"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" {
		t.Fatalf("run não deveria ter executado: %s", loaded.Status)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria avançar")
	}
}

func TestResumePersistedPRWithIncompatibleCodebaseFailsEvenWithPRURL(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-pr-incompatible", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/1"
	run.CodebaseRemote = ""
	run.CodebaseProvider = "local"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{State: "MERGED"}}
	p.CheckProvider = stub

	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err == nil {
		t.Fatal("pr com codebase incompatível deveria falhar")
	}
	for _, want := range []string{"delivery_mode: pr", "provider GitHub"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	if stub.ChecksCalls != 0 {
		t.Fatalf("não deveria consultar PR: %d", stub.ChecksCalls)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria avançar")
	}
}

func TestResumeLegacyPRRunWithMissingCodebaseFails(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-legacy-pr", "")
	run.PRURL = "https://github.com/owner/repo/pull/1"
	run.CodebaseRemote = ""
	run.CodebaseProvider = ""
	run.BaseBranch = ""
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if err == nil {
		t.Fatal("run pr legada sem codebase compatível deveria falhar")
	}
	for _, want := range []string{"delivery_mode: pr", "provider GitHub"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria avançar")
	}
}

func TestEnsureDeliveryModeBackfillsCodebase(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeLocal
	now := time.Now().UTC()
	run := &RunState{
		ID:        "run-old-mode",
		Task:      source.Task{Source: "folder", ExternalID: "001", Title: "legacy"},
		Source:    "folder",
		Repo:      repo,
		Branch:    "aiw/run-old-mode",
		Status:    "paused",
		Stage:     "deliver",
		Gates:     map[string]string{},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	dir := filepath.Join(cfg.RunsDir(), run.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, dir); err != nil {
		t.Fatal(err)
	}

	mode, err := EnsureDeliveryMode(context.Background(), cfg, run, dir)
	if err != nil {
		t.Fatalf("EnsureDeliveryMode: %v", err)
	}
	if mode != DeliveryModeLocal {
		t.Fatalf("mode = %q", mode)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModeLocal {
		t.Fatalf("DeliveryMode = %q", loaded.DeliveryMode)
	}
	if loaded.CodebaseProvider != "github" || loaded.CodebaseRemote != "origin" || loaded.BaseBranch != "main" {
		t.Fatalf("codebase não backfillado: %+v", loaded)
	}
}

func TestMergeLocalLegacyRunBackfillsCodebase(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-legacy-local", "")
	run.CodebaseRemote = ""
	run.CodebaseProvider = ""
	run.BaseBranch = ""
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	merged, err := p.MergeLocal(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("MergeLocal: %v", err)
	}
	if merged.Delivery == nil || merged.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", merged.Delivery)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModeLocal || loaded.CodebaseProvider != "github" || loaded.CodebaseRemote != "origin" {
		t.Fatalf("backfill/modo não persistidos: %+v", loaded)
	}
	localHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	remoteSHA, err := worktreeRemoteSHA(t, repo, "origin", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != localHead {
		t.Fatalf("main remoto = %q, esperado %q", remoteSHA, localHead)
	}
}

func TestMergeLocalLegacyRunWithAutoAndGitHubRemoteResolvesPR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeAuto
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-legacy-auto", "")
	run.CodebaseRemote = ""
	run.CodebaseProvider = ""
	run.BaseBranch = ""
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.MergeLocal(context.Background(), run.ID)
	if err == nil {
		t.Fatal("modo pr inferido deveria rejeitar merge local")
	}
	if !strings.Contains(err.Error(), "delivery.mode pr") {
		t.Fatalf("erro = %v", err)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria ser mergeada localmente")
	}
}

func TestMergeLocalRejectsPRMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-pr", DeliveryModePR)
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.PRURL = "https://github.com/owner/repo/pull/2"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	if _, err := p.MergeLocal(context.Background(), run.ID); err == nil || !strings.Contains(err.Error(), "delivery.mode pr") {
		t.Fatalf("MergeLocal = %v", err)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria ser mergeada localmente")
	}
}

func TestMergeLocalRejectsNoneMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-none", DeliveryModeNone)
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	if _, err := p.MergeLocal(context.Background(), run.ID); err == nil || !strings.Contains(err.Error(), "delivery.mode none") {
		t.Fatalf("MergeLocal = %v", err)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria ser mergeada localmente")
	}
}

func TestMergeRunPRWithoutPRURLErrors(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-run-pr", DeliveryModePR)
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	if _, err := p.MergeRun(context.Background(), run.ID); err == nil || !strings.Contains(err.Error(), "sem PR registrado") {
		t.Fatalf("MergeRun = %v", err)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main não deveria ser mergeada localmente")
	}
}

func TestMergeRunLocalAfterConfigChange(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-merge-run-local", DeliveryModeLocal)
	run.Delivery = &DeliveryState{Provider: "local", Kind: "local", Branch: run.Branch, Status: "manual_review"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	before := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	cfg.Delivery.Mode = DeliveryModePR
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	merged, err := p.MergeRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("MergeRun: %v", err)
	}
	if merged.Delivery == nil || merged.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", merged.Delivery)
	}
	if after := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main")); after == before {
		t.Fatal("main deveria avançar com merge local")
	}
}

func TestAdoptPRPersistsPRMode(t *testing.T) {
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-adopt", DeliveryModeLocal)
	run.CodebaseProvider = "local"
	run.CodebaseRemote = ""
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	installFakeGHStatus(t, run.Branch)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	adopted, err := p.AdoptPR(context.Background(), run.ID, "https://github.com/owner/repo/pull/5")
	if err != nil {
		t.Fatalf("AdoptPR: %v", err)
	}
	if adopted.DeliveryMode != DeliveryModePR || !adopted.CreatePR {
		t.Fatalf("mode=%q create_pr=%v", adopted.DeliveryMode, adopted.CreatePR)
	}
	if adopted.CodebaseProvider != "github" || adopted.CodebaseRemote != "origin" || adopted.BaseBranch != "main" {
		t.Fatalf("codebase não persistido: %+v", adopted)
	}
	if adopted.Delivery == nil || adopted.Delivery.Provider != "github" || adopted.Delivery.Kind != "pull_request" {
		t.Fatalf("delivery = %+v", adopted.Delivery)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeliveryMode != DeliveryModePR || !loaded.CreatePR || loaded.PRURL != "https://github.com/owner/repo/pull/5" {
		t.Fatalf("run persistida = %+v", loaded)
	}
}

func TestAdoptPRTypedRunBranch(t *testing.T) {
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeLocal
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-adopt-typed", DeliveryModeLocal)
	runTestGit(t, wt.Path, "branch", "-m", "fix/"+run.ID)
	run.Branch = "fix/" + run.ID
	run.CodebaseProvider = "local"
	run.CodebaseRemote = ""
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	installFakeGHStatus(t, run.Branch)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	adopted, err := p.AdoptPR(context.Background(), run.ID, "https://github.com/owner/repo/pull/6")
	if err != nil {
		t.Fatalf("AdoptPR com branch tipada: %v", err)
	}
	if adopted.Delivery == nil || adopted.Delivery.Branch != run.Branch {
		t.Fatalf("delivery = %+v", adopted.Delivery)
	}

	installFakeGHStatus(t, "aiw/outra")
	if _, err := p.AdoptPR(context.Background(), run.ID, "https://github.com/owner/repo/pull/7"); err == nil ||
		!strings.Contains(err.Error(), "pertence à branch") {
		t.Fatalf("head divergente deveria ser rejeitado, err = %v", err)
	}
}

func TestLegacyDeliveryPRTrueCreatesPR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = ""
	enabled := true
	cfg.Delivery.PR = &enabled
	cfg.Delivery.Merge = "manual"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/11")

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModePR || run.PRURL == "" || seam.Calls != 1 {
		t.Fatalf("modo/PR inesperados: mode=%q pr=%q seam=%+v", run.DeliveryMode, run.PRURL, seam)
	}
}

func TestExplicitLocalWinsOverLegacyPR(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	enabled := true
	cfg.Delivery.PR = &enabled
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal || run.PRURL != "" {
		t.Fatalf("mode=%q pr=%q", run.DeliveryMode, run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Kind != "local" || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
}

func TestCreatePREscapeHatchRequiresPRMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true, CreatePR: true})
	if err == nil {
		t.Fatal("CreatePR em modo local deveria falhar")
	}
	for _, want := range []string{"create_pr exige delivery.mode: pr", `"local"`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro %q não contém %q", err, want)
		}
	}
	assertNoRunDirs(t, cfg)
}

func TestCreatePREscapeHatchAllowedInPRMode(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "manual"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/12")

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, CreatePR: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModePR || run.PRURL != "https://github.com/owner/repo/pull/12" || seam.Calls != 1 {
		t.Fatalf("modo/PR inesperados: mode=%q pr=%q seam=%+v", run.DeliveryMode, run.PRURL, seam)
	}
}

func TestDelegatedDoesNotAutoMerge(t *testing.T) {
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
	if p.autoMerge() {
		t.Fatal("delegated não deveria fazer auto merge")
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Delivery == nil || run.Delivery.Status != "manual_review" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
}

func TestDeliveryModeOverrideRejectsAuto(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	_, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{DeliveryModeOverride: DeliveryModeAuto})
	if err == nil || !strings.Contains(err.Error(), "override inválido") {
		t.Fatalf("Run = %v", err)
	}
	assertNoRunDirs(t, cfg)
}

func TestSyncBranchNoneDoesNotCreateDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.run.Delivery = nil
	f.run.DeliveryMode = DeliveryModeNone
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.advanceMain(t, "change.txt", "main change\n")
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
		t.Fatal(err)
	}
	if delivery := f.reload(t).Delivery; delivery != nil {
		t.Fatalf("none não deveria criar DeliveryState: %+v", delivery)
	}
}
