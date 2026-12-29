package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func writeEnvFileForTest(t *testing.T, root, content string) {
	t.Helper()
	path := filepath.Join(root, ".aiw", "env")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func envContains(env []string, key, value string) bool {
	for _, entry := range env {
		if entry == key+"="+value {
			return true
		}
	}
	return false
}

const (
	envProbeEngineLiteral = `motor=com "aspas" e 'simples' $LITERAL # fim`
	envProbeTestLiteral   = `teste=com "aspas" e 'simples' $LITERAL # fim`
)

func envFileProbeSetup(t *testing.T, cfg *config.Config, engineLiteral, testLiteral string) (engineOut, testOut string) {
	t.Helper()
	cfg.EnvFile = ".aiw/env"
	writeEnvFileForTest(t, cfg.Root, "ARQ_ENGINE="+engineLiteral+"\nARQ_TESTE="+testLiteral+"\n")
	t.Setenv("ARQ_ENGINE", "herdado-engine")
	t.Setenv("ARQ_TESTE", "herdado-teste")
	dir := t.TempDir()
	return filepath.Join(dir, "engine-env.txt"), filepath.Join(dir, "test-env.txt")
}

func installEnvProbeResolver(t *testing.T, f *branchSyncFixture, conflictFile, engineOut string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "resolve-env.sh")
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$ARQ_ENGINE\" > '%s'\nprintf 'resolved\\n' > \"$PWD/%s\"\nprintf 'DECISION: RESOLVED\\n'\n", engineOut, conflictFile)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
}

func assertEnvProbeValues(t *testing.T, engineOut, testOut, wantEngine, wantTest string) {
	t.Helper()
	gotEngine, err := os.ReadFile(engineOut)
	if err != nil {
		t.Fatalf("engine não observou as variáveis do env_file: %v", err)
	}
	if string(gotEngine) != wantEngine {
		t.Fatalf("engine recebeu %q; esperado %q", gotEngine, wantEngine)
	}
	gotTest, err := os.ReadFile(testOut)
	if err != nil {
		t.Fatalf("comando de teste não observou as variáveis do env_file: %v", err)
	}
	if string(gotTest) != wantTest {
		t.Fatalf("teste recebeu %q; esperado %q", gotTest, wantTest)
	}
}

func assertFileHasNoSecret(t *testing.T, path, secret string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(secret)) {
		t.Fatalf("%s vazou valor sentinela %q", path, secret)
	}
}

func assertDirHasNoSecret(t *testing.T, dir, secret string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		assertFileHasNoSecret(t, path, secret)
		return nil
	})
}

func TestEnvFilePropagatesToTestsAndIsPrivate(t *testing.T) {
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	cfg.EnvFile = ".aiw/env"
	const secret = "SEGREDO_SENTINELA_198"
	literal := `a=b "c" 'd' ` + secret + ` $HOME # fim  `
	writeEnvFileForTest(t, root, "ARQ_TESTE="+literal+"\nOUTRA=arquivo\n")
	outPath := filepath.Join(t.TempDir(), "observed.txt")
	cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s|%%s' "$ARQ_TESTE" "$OUTRA" > '%s'`, outPath)}
	t.Setenv("ARQ_TESTE", "herdado")
	t.Setenv("OUTRA", "herdada")

	var logBuf bytes.Buffer
	p := New(cfg).WithLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("comando de teste não executou: %v", err)
	}
	want := literal + "|arquivo"
	if string(data) != want {
		t.Fatalf("valor recebido = %q, esperado %q", data, want)
	}

	events := readEvents(t, cfg, res.RunID)
	loaded := false
	for _, event := range events {
		if event["name"] == "env_file.loaded" {
			loaded = true
			if event["path"] != ".aiw/env" {
				t.Fatalf("evento path = %v", event["path"])
			}
			vars, _ := event["variables"].([]any)
			if len(vars) != 2 || vars[0] != "ARQ_TESTE" || vars[1] != "OUTRA" {
				t.Fatalf("variables = %v", event["variables"])
			}
			if _, has := event["value"]; has {
				t.Fatalf("evento não deveria expor valor: %+v", event)
			}
		}
	}
	if !loaded {
		t.Fatalf("evento env_file.loaded ausente: %+v", events)
	}

	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	runDir := p.runDir(run)
	assertFileHasNoSecret(t, filepath.Join(runDir, "events.jsonl"), secret)
	assertFileHasNoSecret(t, filepath.Join(runDir, "run.json"), secret)
	assertDirHasNoSecret(t, runDir, secret)
	assertDirHasNoSecret(t, filepath.Join(run.Worktree, ".aiw-run"), secret)
	if strings.Contains(logBuf.String(), secret) {
		t.Fatalf("log vazou valor: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "env_file carregado") || !strings.Contains(logBuf.String(), "ARQ_TESTE") {
		t.Fatalf("log não registrou caminho/nomes: %s", logBuf.String())
	}
}

func TestEnvFilePropagatesToEngineRequest(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	outPath := filepath.Join(t.TempDir(), "engine-observed.txt")
	const value = `valor=com "aspas" e $literal # fim`
	writeEnvFileForTest(t, root, "ARQ_TESTE="+value+"\n")
	script := filepath.Join(t.TempDir(), "engine.sh")
	body := "#!/bin/sh\nprintf '%s' \"$ARQ_TESTE\" > \"$1\"\nprintf 'ok'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARQ_TESTE", "herdado")
	cfg := &config.Config{
		Root:      root,
		EnvFile:   ".aiw/env",
		Engines:   map[string]config.EngineConfig{"rec": {Driver: "exec", Command: []string{script, outPath}, PromptVia: "stdin"}},
		Defaults:  config.Defaults{Engine: "rec", Timeout: config.Duration(time.Minute)},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	ctx, err := p.prepareExecutionEnv(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.env-file-engine"})
	if _, err := p.callEngineNamed(ctx, run, trace, "implement", "implement", "rec", "", "prompt", 0); err != nil {
		t.Fatalf("callEngineNamed: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != value {
		t.Fatalf("engine recebeu %q, esperado %q", data, value)
	}
}

func TestEnvFileFailurePausesNewRunWithoutEngineOrTests(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content string
		write   bool
		frag    string
	}{
		{name: "arquivo ausente", frag: "não encontrado"},
		{name: "chave inválida", content: "OK=1\nBAD KEY=SEGREDO_SENTINELA_198\n", write: true, frag: "chave inválida"},
		{name: "linha sem igual", content: "OK=1\nSEGREDO_SENTINELA_198\n", write: true, frag: "esperado CHAVE=valor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			cfg.EnvFile = ".aiw/env"
			if tc.write {
				writeEnvFileForTest(t, root, tc.content)
			}
			marker := filepath.Join(t.TempDir(), "test-ran")
			cfg.Codebase.TestCommands = []string{fmt.Sprintf("touch '%s'", marker)}
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()

			res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
			if err == nil {
				t.Fatal("Run deveria falhar por env_file")
			}
			if !errors.Is(err, ErrPaused) || !IsEnvFileError(err) {
				t.Fatalf("erro = %v; esperado ErrPaused + env_file", err)
			}
			if strings.Contains(err.Error(), "SEGREDO_SENTINELA_198") {
				t.Fatalf("erro vazou valor: %v", err)
			}
			if res.Status != "paused" {
				t.Fatalf("res.Status = %q", res.Status)
			}
			run, loadErr := LoadRun(cfg, res.RunID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if run.Status != "paused" || !strings.Contains(run.Error, ".aiw/env") || !strings.Contains(run.Error, tc.frag) {
				t.Fatalf("run = status %q error %q", run.Status, run.Error)
			}
			if strings.Contains(run.Error, "SEGREDO_SENTINELA_198") {
				t.Fatalf("run.Error vazou valor: %q", run.Error)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("comando de teste não deveria executar")
			}
			if _, statErr := os.Stat(filepath.Join(run.Worktree, "AIW_FAKE_CHANGE.md")); statErr == nil {
				t.Fatal("engine não deveria executar")
			}
			for _, st := range run.Stages {
				if st.Rounds != 0 {
					t.Fatalf("rodada consumida: %+v", st)
				}
			}
			events := readEvents(t, cfg, res.RunID)
			foundError, foundPaused := false, false
			for _, event := range events {
				switch event["name"] {
				case "env_file.error":
					foundError = true
				case "run.paused":
					foundPaused = true
				}
			}
			if !foundError || !foundPaused {
				t.Fatalf("eventos esperados ausentes: %+v", events)
			}
			assertFileHasNoSecret(t, filepath.Join(p.runDir(run), "events.jsonl"), "SEGREDO_SENTINELA_198")
			assertFileHasNoSecret(t, filepath.Join(p.runDir(run), "run.json"), "SEGREDO_SENTINELA_198")
		})
	}
}

func TestEnvFileResumeRereadsAndFailureDoesNotConsumeProgress(t *testing.T) {
	root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	cfg.Delivery.Merge = "auto"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.EnvFile = ".aiw/env"
	outPath := filepath.Join(t.TempDir(), "resume-observed.txt")
	cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, outPath)}
	t.Setenv("ARQ_TESTE", "herdado")
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-env-resume", DeliveryModeLocal)

	// Sem arquivo: falha sem consumir nada e sem chamar testes.
	before := run.Stages
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	if _, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); err == nil {
		t.Fatal("Resume sem env_file deveria falhar")
	} else if !errors.Is(err, ErrPaused) || !IsEnvFileError(err) {
		t.Fatalf("erro = %v", err)
	}
	if _, statErr := os.Stat(outPath); statErr == nil {
		t.Fatal("teste não deveria rodar antes do env_file válido")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run após falha = %q %q", loaded.Status, loaded.Error)
	}
	if len(loaded.Stages) != len(before) {
		t.Fatalf("estágios alterados: %+v", loaded.Stages)
	}
	for _, st := range loaded.Stages {
		if st.Rounds != 0 {
			t.Fatalf("rodada consumida em falha: %+v", st)
		}
	}

	// Criar arquivo e editar antes do resume: resume relê e usa o valor novo.
	writeEnvFileForTest(t, root, "ARQ_TESTE=antigo\n")
	writeEnvFileForTest(t, root, "ARQ_TESTE=novo\n")
	if _, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); err != nil {
		t.Fatalf("Resume com env_file válido: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "novo" {
		t.Fatalf("resume usou %q, esperado novo", data)
	}
}

func TestEnvFileSnapshotHeldDuringExecutionAndReloadedNext(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeEnvFileForTest(t, root, "ARQ_TESTE=antigo\n")
	cfg := &config.Config{
		Root:      root,
		EnvFile:   ".aiw/env",
		Telemetry: config.TelemetryConfig{Provider: "noop"},
		Defaults:  config.Defaults{Timeout: config.Duration(time.Minute)},
	}
	p := New(cfg)
	run := &RunState{ID: "run-env-snapshot", Repo: root, Worktree: t.TempDir(), Status: "paused"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	ctx, err := p.prepareExecutionEnv(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	env1, enabled, err := p.effectiveEnv(ctx)
	if err != nil || !enabled {
		t.Fatalf("effectiveEnv: %v enabled=%v", err, enabled)
	}
	if !envContains(env1, "ARQ_TESTE", "antigo") {
		t.Fatalf("env inicial não contém valor antigo")
	}
	// Idempotência: mesmo contexto não relê nem reemite evento.
	ctxSame, err := p.prepareExecutionEnv(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if ctxSame != ctx {
		t.Fatal("prepareExecutionEnv deveria reutilizar o contexto com snapshot")
	}
	loadedCount := 0
	for _, event := range readEvents(t, cfg, run.ID) {
		if event["name"] == "env_file.loaded" {
			loadedCount++
		}
	}
	if loadedCount != 1 {
		t.Fatalf("env_file.loaded emitido %d vezes", loadedCount)
	}

	writeEnvFileForTest(t, root, "ARQ_TESTE=novo\n")
	envStill, _, err := p.effectiveEnv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !envContains(envStill, "ARQ_TESTE", "antigo") {
		t.Fatal("edição no meio da execução alterou snapshot corrente")
	}
	ctx2, err := p.prepareExecutionEnv(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	env2, _, err := p.effectiveEnv(ctx2)
	if err != nil {
		t.Fatal(err)
	}
	if !envContains(env2, "ARQ_TESTE", "novo") {
		t.Fatal("nova execução não releu o arquivo")
	}
}

func TestEnvFileSyncBranchPropagationAndFailure(t *testing.T) {
	t.Run("propaga para testes no sync", func(t *testing.T) {
		ctx := context.Background()
		f := newBranchSyncFixture(t, nil)
		f.cfg.EnvFile = ".aiw/env"
		writeEnvFileForTest(t, f.cfg.Root, "ARQ_TESTE=valor-sync\n")
		outPath := filepath.Join(t.TempDir(), "sync-observed.txt")
		f.cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, outPath)}
		t.Setenv("ARQ_TESTE", "herdado")
		f.advanceMain(t, "change.txt", "main\n")
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err != nil {
			t.Fatalf("SyncBranch: %v", err)
		}
		if res.Result != "synced" {
			t.Fatalf("result = %+v", res)
		}
		data, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "valor-sync" {
			t.Fatalf("teste recebeu %q", data)
		}
	})

	t.Run("falha pausa run e nao executa testes", func(t *testing.T) {
		ctx := context.Background()
		f := newBranchSyncFixture(t, nil)
		f.cfg.EnvFile = ".aiw/env"
		marker := filepath.Join(t.TempDir(), "sync-test-ran")
		f.cfg.Codebase.TestCommands = []string{fmt.Sprintf("touch '%s'", marker)}
		f.advanceMain(t, "change.txt", "main\n")
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err == nil || !IsEnvFileError(err) {
			t.Fatalf("erro = %v", err)
		}
		if res.Result != "failed" || !strings.Contains(res.Error, ".aiw/env") {
			t.Fatalf("result = %+v", res)
		}
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatal("teste não deveria rodar")
		}
		run := f.reload(t)
		if run.Status != "paused" || !strings.Contains(run.Error, ".aiw/env") {
			t.Fatalf("run = %q %q", run.Status, run.Error)
		}
		if run.BranchSync != nil && run.BranchSync.Status != "" {
			t.Fatalf("BranchSync não deveria mudar: %+v", run.BranchSync)
		}
	})
}

func TestEnvFileMergeLocalAndMergeRunFailure(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"merge_run", "merge_local"} {
		t.Run(op, func(t *testing.T) {
			root, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			cfg.Delivery.Merge = "auto"
			cfg.Delivery.Mode = DeliveryModeLocal
			cfg.EnvFile = ".aiw/env"
			marker := filepath.Join(t.TempDir(), "merge-test-ran")
			cfg.Codebase.TestCommands = []string{fmt.Sprintf("touch '%s'", marker)}
			run, _ := seedDeliveryRun(t, cfg, task, ref, "run-env-"+op, DeliveryModeLocal)
			_ = root
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			var err error
			if op == "merge_run" {
				_, err = p.MergeRun(context.Background(), run.ID)
			} else {
				_, err = p.MergeLocal(context.Background(), run.ID)
			}
			if err == nil || !IsEnvFileError(err) {
				t.Fatalf("erro = %v", err)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("teste não deveria rodar")
			}
			loaded, loadErr := LoadRun(cfg, run.ID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
				t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
			}
		})
	}
}

func TestEnvFilePollDeliveryFailure(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-env-poll")
	f.cfg.EnvFile = ".aiw/env"
	before := f.reload(t)
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err == nil || !IsEnvFileError(err) {
		t.Fatalf("erro = %v", err)
	}
	if result == nil || result.Result != DeliveryPollError || !strings.Contains(result.Reason, ".aiw/env") {
		t.Fatalf("result = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || !strings.Contains(loaded.Error, ".aiw/env") {
		t.Fatalf("run = %q %q", loaded.Status, loaded.Error)
	}
	if loaded.ExternalReview != nil && loaded.ExternalReview.Rounds != 0 {
		t.Fatalf("revisão externa mudou: %+v", loaded.ExternalReview)
	}
	if loaded.CIFix != nil && loaded.CIFix.Rounds != 0 {
		t.Fatalf("CI fix mudou: %+v", loaded.CIFix)
	}
	if loaded.Conflict != nil && loaded.Conflict.Attempts != 0 {
		t.Fatalf("conflito mudou: %+v", loaded.Conflict)
	}
	if before.Stage != loaded.Stage {
		t.Fatalf("stage mudou: %q -> %q", before.Stage, loaded.Stage)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	foundEnvError := false
	for _, event := range events {
		if event["name"] == "env_file.error" {
			foundEnvError = true
		}
	}
	if !foundEnvError {
		t.Fatalf("env_file.error ausente: %+v", events)
	}
}

func TestEnvFileNoConfigKeepsBehavior(t *testing.T) {
	root := t.TempDir()
	outPath := filepath.Join(t.TempDir(), "herdada.txt")
	t.Setenv("HERDADA_TESTE", "mantida")
	cfg := &config.Config{
		Root:      root,
		Codebase:  config.CodebaseConfig{TestCommands: []string{fmt.Sprintf(`printf '%%s' "$HERDADA_TESTE" > '%s'`, outPath)}},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
		Defaults:  config.Defaults{Timeout: config.Duration(time.Minute)},
		Workspace: config.WorkspaceConfig{MaxTestConcurrency: 1},
	}
	p := New(cfg)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: "run-no-env-file"})
	worktree := t.TempDir()
	run := &RunState{ID: "run-no-env-file", Worktree: worktree, Repo: worktree}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil || !ok {
		t.Fatalf("runTests ok=%v err=%v log=%s", ok, err, log)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "mantida" {
		t.Fatalf("valor herdado = %q", data)
	}
	for _, event := range readEvents(t, cfg, run.ID) {
		if strings.HasPrefix(fmt.Sprint(event["name"]), "env_file.") {
			t.Fatalf("evento env_file inesperado sem config: %+v", event)
		}
	}
}

func newEnvConflictBranchSyncFixture(t *testing.T) *branchSyncFixture {
	t.Helper()
	return newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, ".gitignore"), ".aiw/\n")
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
}

func TestEnvFileSyncBranchConflictPropagatesToEngineAndTests(t *testing.T) {
	ctx := context.Background()
	f := newEnvConflictBranchSyncFixture(t)
	engineOut, testOut := envFileProbeSetup(t, f.cfg, envProbeEngineLiteral, envProbeTestLiteral)
	installEnvProbeResolver(t, f, "conflict.txt", engineOut)
	f.cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, testOut)}
	f.causeConflict(t, "feature\n", "main\n")

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("SyncBranch: %v", err)
	}
	if res.Result != "synced" {
		t.Fatalf("result = %+v", res)
	}
	assertEnvProbeValues(t, engineOut, testOut, envProbeEngineLiteral, envProbeTestLiteral)
}

func TestEnvFileMergeLocalConflictPropagatesToEngineAndTests(t *testing.T) {
	ctx := context.Background()
	f := newEnvConflictBranchSyncFixture(t)
	engineOut, testOut := envFileProbeSetup(t, f.cfg, envProbeEngineLiteral, envProbeTestLiteral)
	installEnvProbeResolver(t, f, "conflict.txt", engineOut)
	f.cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, testOut)}
	f.run.DeliveryMode = DeliveryModeLocal
	f.run.PRURL = ""
	f.run.Delivery = nil
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.causeConflict(t, "feature\n", "main\n")

	run, err := f.pipeline.MergeLocal(ctx, f.run.ID)
	if err != nil {
		t.Fatalf("MergeLocal: %v", err)
	}
	if run == nil || run.Status != "succeeded" {
		t.Fatalf("run = %+v", run)
	}
	assertEnvProbeValues(t, engineOut, testOut, envProbeEngineLiteral, envProbeTestLiteral)
}

func TestEnvFilePollDeliveryConflictPropagatesViaPrReviewPass(t *testing.T) {
	ctx := context.Background()
	f := newEnvConflictBranchSyncFixture(t)
	engineOut, testOut := envFileProbeSetup(t, f.cfg, envProbeEngineLiteral, envProbeTestLiteral)
	installEnvProbeResolver(t, f, "conflict.txt", engineOut)
	f.cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, testOut)}
	f.cfg.Delivery.Merge = MergeModeDelegated
	f.cfg.Delivery.ResolveConflicts = "auto"
	f.cfg.Delivery.ExternalReview = "ignore"
	f.cfg.Delivery.RequireCI = boolPtr(false)
	f.run.DeliveryMode = DeliveryModePR
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	f.run.PRURL = f.run.Delivery.URL
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.causeConflict(t, "feature\n", "main\n")
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.pipeline.Telemetry = telemetry.NewRecorder()
	f.pipeline.CheckProvider = &stubCIProvider{Status: prStatus{
		State:          "OPEN",
		Mergeable:      "CONFLICTING",
		ReviewDecision: "CHANGES_REQUESTED",
		HeadRefOid:     head,
	}}

	res, err := f.pipeline.PollDelivery(ctx, f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if res == nil || res.Result != DeliveryPollChanged {
		t.Fatalf("result = %+v", res)
	}
	assertEnvProbeValues(t, engineOut, testOut, envProbeEngineLiteral, envProbeTestLiteral)
}

func TestEnvFileResumeExternalReviewPropagatesToEngineAndTests(t *testing.T) {
	ctx := context.Background()
	p, cfg, run, _, _, _ := externalReviewFixture(t, "run-env-external", "linear", externalReviewFeedbackFixture)
	engineOut, testOut := envFileProbeSetup(t, cfg, envProbeEngineLiteral, envProbeTestLiteral)
	fixer := filepath.Join(t.TempDir(), "fixer-env.sh")
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$ARQ_ENGINE\" > '%s'\nprintf 'correção externa\\n' >> external-fix.txt\n"+
		"printf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste externo\\nREPLY: corrigido\\n"+
		"ITEM_REPLY: review:R_changes | FIXED | parsing corrigido\\n"+
		"ITEM_REPLY: thread-comment:C_external | FIXED | timeout coberto\\n"+
		"ITEM_REPLY: pr-comment:IC_external | FIXED | comentário geral tratado\\n"+
		"DETAILS: ajuste aplicado\\n'\n", engineOut)
	if err := os.WriteFile(fixer, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{fixer}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}
	cfg.Codebase.TestCommands = []string{fmt.Sprintf(`printf '%%s' "$ARQ_TESTE" > '%s'`, testOut)}

	if _, err := p.Resume(ctx, run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %v; esperado ErrDeliveryPending", err)
	}
	assertEnvProbeValues(t, engineOut, testOut, envProbeEngineLiteral, envProbeTestLiteral)
}
