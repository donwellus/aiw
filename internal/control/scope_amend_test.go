package control

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type scopeAmendFixtureState struct {
	cfg             *config.Config
	run             *pipeline.RunState
	runDir          string
	worktree        string
	specPath        string
	planPath        string
	eventsPath      string
	checkpointsPath string
	statePath       string
	markerPath      string
}

func scopeAmendFixture(t *testing.T, status, stage string) *scopeAmendFixtureState {
	t.Helper()
	cfg := testConfig(t)
	worktree := filepath.Join(cfg.Root, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitOut(t, worktree, "init", "-b", "main")
	runGitOut(t, worktree, "config", "user.email", "test@example.com")
	runGitOut(t, worktree, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitOut(t, worktree, "add", "-A")
	runGitOut(t, worktree, "commit", "-m", "base")
	base := strings.TrimSpace(runGitOut(t, worktree, "rev-parse", "HEAD"))

	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(worktree, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/source/attachments.go", "package source\n\nfunc attach() {}\n")
	write("internal/source/attachments_test.go", "package source\n\nfunc TestAttach(t *testing.T) {}\n")
	write("internal/worktree/snapshot_test.go", "package worktree\n\nfunc TestUmask(t *testing.T) {}\n")
	write(".aiw-run/spec.md", "# Spec\n\nAlterar `internal/source/attachments.go` e `internal/source/attachments_test.go`.\n")
	write(".aiw-run/plan.md", "# Plano\n\nImplementar em internal/source/attachments.go e internal/source/attachments_test.go.\n")

	run := &pipeline.RunState{
		ID:         "run-scope",
		Task:       source.Task{Source: "folder", ExternalID: "task-scope", Title: "Scope"},
		Source:     "folder",
		Repo:       worktree,
		Worktree:   worktree,
		Branch:     "main",
		BaseCommit: base,
		Status:     status,
		Stage:      stage,
		Gates:      map[string]string{"spec": "approved", "plan": "approved"},
		CreatedAt:  time.Now().UTC(),
	}
	for _, name := range []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"} {
		stageStatus := "pending"
		switch name {
		case "intake", "requirements", "architect", "implement", "test":
			stageStatus = "done"
		case "review":
			stageStatus = "gated"
		}
		run.Stages = append(run.Stages, pipeline.StageState{Name: name, Status: stageStatus})
	}
	run.ReviewProgress = &pipeline.ReviewProgressState{
		Round:    1,
		Step:     pipeline.ReviewStepReview,
		Part:     1,
		Total:    1,
		Blockers: []string{"BLOCKING: internal/worktree/snapshot_test.go:1: normalizar umask"},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	checkpointsPath := filepath.Join(worktree, ".aiw-run", pipeline.ReviewCheckpointsFile)
	statePath := filepath.Join(worktree, ".aiw-run", pipeline.ReviewStateFile)
	markerPath := filepath.Join(worktree, ".aiw-run", pipeline.ReviewStateInvalidatedFile)
	checkpoints := `{"version":2,"entries":[{"round":1,"files":["internal/worktree/snapshot_test.go"],"hash":"h","content":"APROVADO"}]}` + "\n"
	for _, path := range []string{checkpointsPath, filepath.Join(runDir, pipeline.ReviewCheckpointsFile)} {
		if err := os.WriteFile(path, []byte(checkpoints), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	state := `{"version":1,"round":1,"tree":"t","base_commit":"` + base + `","spec_sha256":"s","plan_sha256":"p"}` + "\n"
	for _, path := range []string{statePath, filepath.Join(runDir, pipeline.ReviewStateFile)} {
		if err := os.WriteFile(path, []byte(state), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &scopeAmendFixtureState{
		cfg:             cfg,
		run:             run,
		runDir:          runDir,
		worktree:        worktree,
		specPath:        filepath.Join(worktree, ".aiw-run", "spec.md"),
		planPath:        filepath.Join(worktree, ".aiw-run", "plan.md"),
		eventsPath:      filepath.Join(runDir, "events.jsonl"),
		checkpointsPath: checkpointsPath,
		statePath:       statePath,
		markerPath:      markerPath,
	}
}

func readScopeEvents(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		out = append(out, entry)
	}
	return out
}

func TestPreviewScopeAmendReadOnlyAndFields(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	runPath := filepath.Join(f.runDir, "run.json")
	runBefore, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "  autorizar normalização de umask  ", []string{"./internal//worktree/snapshot_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preview.PreviewID, "sp-") || len(preview.PreviewID) != len("sp-")+16 {
		t.Fatalf("preview_id = %q", preview.PreviewID)
	}
	if preview.Status != "paused" || preview.Stage != "review" {
		t.Fatalf("preview status/stage = %+v", preview)
	}
	if preview.Feedback != "autorizar normalização de umask" {
		t.Fatalf("feedback = %q", preview.Feedback)
	}
	if len(preview.Paths) != 1 || preview.Paths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("paths = %v", preview.Paths)
	}
	if len(preview.CurrentBlockers) != 1 || !strings.Contains(preview.CurrentBlockers[0], "snapshot_test.go") {
		t.Fatalf("blockers = %v", preview.CurrentBlockers)
	}
	if len(preview.DiffFiles) != 3 {
		t.Fatalf("diff_files = %v", preview.DiffFiles)
	}
	if len(preview.OutOfScopePaths) != 1 || preview.OutOfScopePaths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("out_of_scope = %v", preview.OutOfScopePaths)
	}
	if len(preview.UncoveredPaths) != 0 {
		t.Fatalf("uncovered = %v", preview.UncoveredPaths)
	}
	if preview.ReviewProgress == nil || preview.ReviewProgress.Round != 1 || preview.ReviewProgress.Part != 1 {
		t.Fatalf("review_progress = %+v", preview.ReviewProgress)
	}
	if len(preview.ReviewCheckpoints) != 1 || preview.ReviewCheckpoints[0].Round != 1 {
		t.Fatalf("checkpoints = %+v", preview.ReviewCheckpoints)
	}
	if len(preview.AffectedReviewParts) != 1 || preview.AffectedReviewParts[0] != 1 {
		t.Fatalf("affected_parts = %v", preview.AffectedReviewParts)
	}
	if len(preview.StagesReset) != 1 || preview.StagesReset[0] != "review" {
		t.Fatalf("stages_reset = %v", preview.StagesReset)
	}
	artifactSet := map[string]bool{}
	for _, artifact := range preview.ArtifactsRemoved {
		artifactSet[artifact] = true
	}
	if !artifactSet[pipeline.ReviewCheckpointsFile] || !artifactSet[pipeline.ReviewStateFile] {
		t.Fatalf("artifacts_removed = %v", preview.ArtifactsRemoved)
	}
	if len(preview.Warnings) < 2 {
		t.Fatalf("warnings = %v", preview.Warnings)
	}
	second, err := PreviewScopeAmend(f.cfg, f.run.ID, "autorizar normalização de umask", []string{"internal/worktree/snapshot_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if second.PreviewID != preview.PreviewID {
		t.Fatalf("preview não determinístico: %q != %q", second.PreviewID, preview.PreviewID)
	}

	runAfter, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(runBefore) != string(runAfter) {
		t.Fatal("preview alterou run.json")
	}
	for _, path := range []string{f.checkpointsPath, f.statePath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("preview removeu %s: %v", path, err)
		}
	}
	if _, err := os.Stat(f.markerPath); !os.IsNotExist(err) {
		t.Fatalf("preview criou marcador: %v", err)
	}
	if len(readScopeEvents(t, f.eventsPath)) != 0 {
		t.Fatal("preview emitiu eventos")
	}
}

func TestPreviewScopeAmendUncoveredWarningAndBlockerFallback(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	f.run.ReviewProgress = nil
	if err := pipeline.SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.worktree, ".aiw-run", "review-blockers.md"), []byte("# Revisão bloqueada\n\n- BLOCKING: internal/worktree/snapshot_test.go:1: umask\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "justificativa", []string{"internal/source/attachments.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.CurrentBlockers) != 1 || !strings.Contains(preview.CurrentBlockers[0], "snapshot_test.go") {
		t.Fatalf("fallback blockers = %v", preview.CurrentBlockers)
	}
	if len(preview.UncoveredPaths) != 1 || preview.UncoveredPaths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("uncovered = %v", preview.UncoveredPaths)
	}
	foundWarning := false
	for _, warning := range preview.Warnings {
		if strings.Contains(warning, "não cobrem") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("warning de uncovered ausente: %v", preview.Warnings)
	}
}

func TestNormalizeScopeTokenTrimsMarkdownWrappers(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"`internal/source/attachments_test.go`.", "internal/source/attachments_test.go"},
		{"(`internal/foo.go`)", "internal/foo.go"},
		{"(`internal/foo.go`).", "internal/foo.go"},
		{`"internal/foo.go",`, "internal/foo.go"},
		{"'internal/foo.go').", "internal/foo.go"},
		{"`internal/foo.go`;", "internal/foo.go"},
		{"[internal/foo.go].", "internal/foo.go"},
		{"./internal/foo.go", "internal/foo.go"},
	}
	for _, tc := range cases {
		got, ok := normalizeScopeToken(tc.input)
		if !ok || got != tc.want {
			t.Errorf("normalizeScopeToken(%q) = %q, %v; esperado %q, true", tc.input, got, ok, tc.want)
		}
	}
}

func TestPreviewScopeAmendSingleMarkdownScopeToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spec   string
		plan   string
		hidden string
	}{
		{
			name:   "backtick seguido de ponto",
			spec:   "# Spec\n\n`internal/source/attachments_test.go`.\n",
			plan:   "# Plano\n\n`internal/source/attachments_test.go`.\n",
			hidden: "internal/source/attachments_test.go",
		},
		{
			name:   "parenteses e backtick",
			spec:   "# Spec\n\n(`internal/source/attachments_test.go`).\n",
			plan:   "# Plano\n\n(`internal/source/attachments_test.go`).\n",
			hidden: "internal/source/attachments_test.go",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := scopeAmendFixture(t, "paused", "review")
			if err := os.WriteFile(f.specPath, []byte(tc.spec), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.planPath, []byte(tc.plan), 0o644); err != nil {
				t.Fatal(err)
			}
			preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", []string{"internal/worktree/snapshot_test.go"})
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range preview.OutOfScopePaths {
				if path == tc.hidden {
					t.Fatalf("token de escopo %q não reconhecido; out_of_scope=%v", tc.hidden, preview.OutOfScopePaths)
				}
			}
			foundSnapshot := false
			for _, path := range preview.OutOfScopePaths {
				if path == "internal/worktree/snapshot_test.go" {
					foundSnapshot = true
				}
			}
			if !foundSnapshot {
				t.Fatalf("snapshot_test.go deveria estar fora de escopo: %v", preview.OutOfScopePaths)
			}
		})
	}
}

func TestScopeAmendEligibility(t *testing.T) {
	cases := []struct {
		name    string
		status  string
		stage   string
		wantErr bool
	}{
		{name: "running", status: "running", stage: "review", wantErr: true},
		{name: "needs_input", status: "needs_input", stage: "review", wantErr: true},
		{name: "succeeded", status: "succeeded", stage: "review", wantErr: true},
		{name: "paused architect", status: "paused", stage: "architect", wantErr: true},
		{name: "paused implement", status: "paused", stage: "implement", wantErr: true},
		{name: "paused test", status: "paused", stage: "test", wantErr: true},
		{name: "paused deliver", status: "paused", stage: "deliver", wantErr: true},
		{name: "paused review", status: "paused", stage: "review"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := scopeAmendFixture(t, tc.status, tc.stage)
			_, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", []string{"internal/worktree/snapshot_test.go"})
			if tc.wantErr && err == nil {
				t.Fatal("esperava erro")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("erro inesperado: %v", err)
			}
		})
	}
	f := scopeAmendFixture(t, "paused", "review")
	if _, err := PreviewScopeAmend(f.cfg, f.run.ID, "  ", []string{"internal/worktree/snapshot_test.go"}); err == nil {
		t.Fatal("feedback vazio deveria falhar")
	}
	if _, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", nil); err == nil {
		t.Fatal("paths vazio deveria falhar")
	}
}

func TestNormalizeScopeAmendPathsValidation(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	if err := os.Symlink("/tmp/fora-do-worktree", filepath.Join(f.worktree, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.worktree, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.worktree, "internal", "source"), filepath.Join(f.worktree, "link-interno")); err != nil {
		t.Fatal(err)
	}
	rejected := [][]string{
		{},
		{""},
		{"   "},
		{"/etc/passwd"},
		{`C:\temp\x`},
		{`\\server\share`},
		{"../x"},
		{"internal/../x"},
		{"."},
		{"./"},
		{"a\nb"},
		{"link/segredo.txt"},
		{"link/**/*.go"},
		{".aiw-run/x"},
		{".aiw/x"},
		{".git/config"},
		{"foo/.git/config"},
		{".env"},
		{"foo/.env.local"},
		{"cert.pem"},
		{"dir/a.key"},
		{"id_rsa"},
		{"id_ed25519_x"},
		{".ssh/config"},
		{"x/.aws/credentials"},
		{".gnupg/foo"},
	}
	for _, paths := range rejected {
		if _, err := NormalizeScopeAmendPaths(f.worktree, paths); err == nil {
			t.Errorf("paths %v deveriam ser rejeitados", paths)
		}
	}
	accepted := [][]string{
		{"internal/*.go"},
		{"internal/**/*_test.go"},
		{"internal/worktree/"},
		{"link-interno/attachments.go"},
	}
	for _, paths := range accepted {
		if _, err := NormalizeScopeAmendPaths(f.worktree, paths); err != nil {
			t.Errorf("paths %v deveriam ser aceitos: %v", paths, err)
		}
	}
	normalized, err := NormalizeScopeAmendPaths(f.worktree, []string{"./internal//worktree/snapshot_test.go", "internal/worktree/snapshot_test.go", "internal/*.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(normalized) != 2 || normalized[0] != "internal/worktree/snapshot_test.go" || normalized[1] != "internal/*.go" {
		t.Fatalf("normalized = %v", normalized)
	}
}

func TestValidateAndApplyScopeAmendInvalidations(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	paths := []string{"internal/worktree/snapshot_test.go"}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", paths)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, ""); err == nil || !strings.Contains(err.Error(), "preview_id obrigatório") {
		t.Fatalf("preview_id vazio = %v", err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, "sp-0000000000000000"); err == nil || !strings.Contains(err.Error(), "preview expirado ou inválido") {
		t.Fatalf("preview inválido = %v", err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "outro", paths, preview.PreviewID); err == nil {
		t.Fatal("feedback alterado deveria invalidar preview")
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", []string{"internal/source/attachments.go"}, preview.PreviewID); err == nil {
		t.Fatal("paths alterados deveriam invalidar preview")
	}

	// run.json alterado
	runPath := filepath.Join(f.runDir, "run.json")
	runBefore, _ := os.ReadFile(runPath)
	loaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Gates["spec"] = "pending"
	if err := pipeline.SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err == nil {
		t.Fatal("mudança de run.json deveria invalidar preview")
	}
	if err := os.WriteFile(runPath, runBefore, 0o644); err != nil {
		t.Fatal(err)
	}

	// diff alterado
	snapshotTest := filepath.Join(f.worktree, "internal", "worktree", "snapshot_test.go")
	if err := os.WriteFile(snapshotTest, []byte("package worktree\n// mudou\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err == nil {
		t.Fatal("mudança no diff deveria invalidar preview")
	}
	if err := os.WriteFile(snapshotTest, []byte("package worktree\n\nfunc TestUmask(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// spec alterado
	specBefore, _ := os.ReadFile(f.specPath)
	if err := os.WriteFile(f.specPath, []byte("# mudou\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err == nil {
		t.Fatal("mudança em spec.md deveria invalidar preview")
	}
	if err := os.WriteFile(f.specPath, specBefore, 0o644); err != nil {
		t.Fatal(err)
	}

	// plan alterado
	planBefore, _ := os.ReadFile(f.planPath)
	if err := os.WriteFile(f.planPath, []byte("# plano mudou\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err == nil {
		t.Fatal("mudança em plan.md deveria invalidar preview")
	}
	if err := os.WriteFile(f.planPath, planBefore, 0o644); err != nil {
		t.Fatal(err)
	}

	restoreRun := func() {
		t.Helper()
		if err := os.WriteFile(runPath, runBefore, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mutateRun := func(t *testing.T, label string, mutate func(*pipeline.RunState)) {
		t.Helper()
		loaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		mutate(loaded)
		if err := pipeline.SaveRun(f.cfg, loaded); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateScopeAmendPreview(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err == nil {
			t.Fatalf("mudança de %s deveria invalidar preview", label)
		}
		restoreRun()
	}

	// status, estágio, status de estágio, progresso e emendas em run.json
	mutateRun(t, "status", func(run *pipeline.RunState) { run.Status = "running" })
	mutateRun(t, "estágio", func(run *pipeline.RunState) { run.Stage = "implement" })
	mutateRun(t, "status de estágio", func(run *pipeline.RunState) {
		for i := range run.Stages {
			if run.Stages[i].Name == "review" {
				run.Stages[i].Status = "done"
				break
			}
		}
	})
	mutateRun(t, "ReviewProgress", func(run *pipeline.RunState) {
		run.ReviewProgress.Round = 2
	})
	mutateRun(t, "ScopeAmendments", func(run *pipeline.RunState) {
		run.ScopeAmendments = append(run.ScopeAmendments, pipeline.ScopeAmendment{
			Paths:     []string{"internal/source/attachments.go"},
			Feedback:  "emenda anterior",
			Round:     1,
			Origin:    pipeline.ScopeAmendmentOriginHuman,
			CreatedAt: time.Now().UTC(),
		})
	})

	// apply com preview inválido não muta nada
	eventsBefore := readScopeEvents(t, f.eventsPath)
	if _, _, err := ApplyScopeAmend(f.cfg, f.run.ID, "feedback", paths, "sp-invalido"); err == nil {
		t.Fatal("apply com preview inválido deveria falhar")
	}
	reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ScopeAmendments) != 0 || reloaded.ReviewProgress == nil {
		t.Fatalf("apply inválido mutou run: %+v", reloaded)
	}
	if len(readScopeEvents(t, f.eventsPath)) != len(eventsBefore) {
		t.Fatal("apply inválido emitiu evento")
	}
}

func TestApplyScopeAmendPersistsAuditsAndResetsOnlyReview(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	// Give implement/test state that must be preserved.
	f.run.Stages[3].Rounds = 2 // implement
	f.run.Stages[3].CostUSD = 1.5
	f.run.Stages[3].Error = "erro antigo"
	f.run.Stages[4].Rounds = 3 // test
	f.run.Stages[4].CostUSD = 0.75
	f.run.Stages[5].Rounds = 2 // review
	f.run.Stages[5].CostUSD = 0.5
	f.run.Stages[5].Error = "review bloqueado"
	f.run.Stages[5].StartedAt = time.Now().Add(-time.Hour)
	f.run.Stages[5].EndedAt = time.Now()
	if err := pipeline.SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	paths := []string{"./internal/worktree/snapshot_test.go"}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "  normalizar umask  ", paths)
	if err != nil {
		t.Fatal(err)
	}
	appliedRun, result, err := ApplyScopeAmend(f.cfg, f.run.ID, "  normalizar umask  ", paths, preview.PreviewID)
	if err != nil {
		t.Fatal(err)
	}
	if result.PreviewID != preview.PreviewID || result.Stage != "review" || result.Round != 1 {
		t.Fatalf("result = %+v", result)
	}
	if len(appliedRun.ScopeAmendments) != 1 {
		t.Fatalf("amendments = %+v", appliedRun.ScopeAmendments)
	}
	amendment := appliedRun.ScopeAmendments[0]
	if amendment.Feedback != "normalizar umask" || amendment.Round != 1 || amendment.Origin != pipeline.ScopeAmendmentOriginHuman || amendment.CreatedAt.IsZero() || amendment.CreatedAt.Location() != time.UTC {
		t.Fatalf("amendment = %+v", amendment)
	}
	if len(amendment.Paths) != 1 || amendment.Paths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("amendment paths = %v", amendment.Paths)
	}
	reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ScopeAmendments) != 1 {
		t.Fatalf("persisted amendments = %+v", reloaded.ScopeAmendments)
	}
	if reloaded.Status != "paused" || reloaded.Stage != "review" || reloaded.Error != "" || reloaded.ReviewProgress != nil {
		t.Fatalf("run após apply = %+v", reloaded)
	}
	if reloaded.Stages[3].Status != "done" || reloaded.Stages[3].Rounds != 2 || reloaded.Stages[3].CostUSD != 1.5 || reloaded.Stages[3].Error != "erro antigo" {
		t.Fatalf("implement alterado: %+v", reloaded.Stages[3])
	}
	if reloaded.Stages[4].Status != "done" || reloaded.Stages[4].Rounds != 3 || reloaded.Stages[4].CostUSD != 0.75 {
		t.Fatalf("test alterado: %+v", reloaded.Stages[4])
	}
	review := reloaded.Stages[5]
	if review.Status != "pending" || review.Rounds != 0 || review.CostUSD != 0 || review.Error != "" || !review.StartedAt.IsZero() || !review.EndedAt.IsZero() {
		t.Fatalf("review não resetado: %+v", review)
	}
	if reloaded.Gates["spec"] != "approved" || reloaded.Gates["plan"] != "approved" {
		t.Fatalf("gates alterados: %+v", reloaded.Gates)
	}
	for _, path := range []string{f.checkpointsPath, f.statePath, filepath.Join(f.runDir, pipeline.ReviewCheckpointsFile), filepath.Join(f.runDir, pipeline.ReviewStateFile)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("artefato não removido %s: %v", path, err)
		}
	}
	for _, path := range []string{f.markerPath, filepath.Join(f.runDir, pipeline.ReviewStateInvalidatedFile)} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("marcador ausente %s: %v", path, err)
		}
		if string(data) != "{\"reason\":\"scope_amend\"}\n" {
			t.Fatalf("marcador %s = %q", path, data)
		}
	}
	// spec/plan/diff and worktree files preserved
	for _, path := range []string{f.specPath, f.planPath, filepath.Join(f.worktree, "internal", "worktree", "snapshot_test.go")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("artefato preservado ausente %s: %v", path, err)
		}
	}
	events := readScopeEvents(t, f.eventsPath)
	var amended []map[string]any
	for _, event := range events {
		if event["name"] == "scope.amended" {
			amended = append(amended, event)
		}
	}
	if len(amended) != 1 {
		t.Fatalf("eventos scope.amended = %v", amended)
	}
	if amended[0]["stage"] != "review" || amended[0]["origin"] != "human" || amended[0]["round"] != float64(1) || amended[0]["preview_id"] != preview.PreviewID {
		t.Fatalf("evento = %+v", amended[0])
	}

	// A segunda emenda preserva a anterior.
	f2 := scopeAmendFixture(t, "paused", "review")
	first, err := PreviewScopeAmend(f2.cfg, f2.run.ID, "primeira", []string{"internal/worktree/snapshot_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApplyScopeAmend(f2.cfg, f2.run.ID, "primeira", []string{"internal/worktree/snapshot_test.go"}, first.PreviewID); err != nil {
		t.Fatal(err)
	}
	// after apply review is pending/not gated; mark paused review again for second amendment
	loaded2, err := pipeline.LoadRun(f2.cfg, f2.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	loaded2.Status = "paused"
	loaded2.Stage = "review"
	if err := pipeline.SaveRun(f2.cfg, loaded2); err != nil {
		t.Fatal(err)
	}
	second, err := PreviewScopeAmend(f2.cfg, f2.run.ID, "segunda", []string{"internal/source/attachments.go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApplyScopeAmend(f2.cfg, f2.run.ID, "segunda", []string{"internal/source/attachments.go"}, second.PreviewID); err != nil {
		t.Fatal(err)
	}
	final, err := pipeline.LoadRun(f2.cfg, f2.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.ScopeAmendments) != 2 || final.ScopeAmendments[0].Feedback != "primeira" || final.ScopeAmendments[1].Feedback != "segunda" {
		t.Fatalf("append amendments = %+v", final.ScopeAmendments)
	}
}

func TestApplyScopeAmendRestoresParkedArtifactsAndSkipsParkedMarker(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	parked := filepath.Join(f.runDir, pipeline.ParkedArtifactsDirName)
	if err := os.RemoveAll(filepath.Join(f.worktree, ".aiw-run")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(parked, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{pipeline.ReviewCheckpointsFile, pipeline.ReviewStateFile, "spec.md", "plan.md"} {
		content := "spec\n"
		if name == pipeline.ReviewCheckpointsFile {
			content = `{"version":2,"entries":[]}` + "\n"
		} else if name == pipeline.ReviewStateFile {
			content = `{"version":1}` + "\n"
		} else if name == "spec.md" {
			content = "# Spec\n\n`internal/source/attachments.go`\n"
		} else {
			content = "# Plano\n\n`internal/source/attachments.go`\n"
		}
		if err := os.WriteFile(filepath.Join(parked, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	marker := `{"version":1,"worktree":"` + f.worktree + `","parked_dir":"` + parked + `","state":"parked","updated_at":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(f.runDir, pipeline.ParkedArtifactsMarkerName), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", []string{"internal/worktree/snapshot_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.worktree, ".aiw-run")); !os.IsNotExist(err) {
		t.Fatalf("preview restaurou .aiw-run: %v", err)
	}
	if _, _, err := ApplyScopeAmend(f.cfg, f.run.ID, "feedback", []string{"internal/worktree/snapshot_test.go"}, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.worktree, ".aiw-run", "spec.md")); err != nil {
		t.Fatalf("spec restaurada ausente: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.worktree, ".aiw-run", pipeline.ReviewCheckpointsFile)); !os.IsNotExist(err) {
		t.Fatalf("checkpoint não removido: %v", err)
	}
	if _, err := os.Stat(parked); !os.IsNotExist(err) {
		t.Fatalf("parked dir recriado: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.runDir, pipeline.ParkedArtifactsDirName, pipeline.ReviewStateInvalidatedFile)); !os.IsNotExist(err) {
		t.Fatalf("marcador parked não deveria ser criado: %v", err)
	}
}

func TestApplyScopeAmendRoundZeroWhenReviewProgressAbsentOrNegative(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*pipeline.RunState)
	}{
		{
			name:   "ausente",
			mutate: func(run *pipeline.RunState) { run.ReviewProgress = nil },
		},
		{
			name: "negativo",
			mutate: func(run *pipeline.RunState) {
				run.ReviewProgress.Round = -2
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := scopeAmendFixture(t, "paused", "review")
			loaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(loaded)
			if err := pipeline.SaveRun(f.cfg, loaded); err != nil {
				t.Fatal(err)
			}
			paths := []string{"internal/worktree/snapshot_test.go"}
			preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", paths)
			if err != nil {
				t.Fatal(err)
			}
			applied, result, err := ApplyScopeAmend(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID)
			if err != nil {
				t.Fatal(err)
			}
			if result.Round != 0 || len(applied.ScopeAmendments) != 1 || applied.ScopeAmendments[0].Round != 0 {
				t.Fatalf("round deveria ser 0: result=%+v amendments=%+v", result, applied.ScopeAmendments)
			}
			reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(reloaded.ScopeAmendments) != 1 || reloaded.ScopeAmendments[0].Round != 0 {
				t.Fatalf("amendments persistidas = %+v", reloaded.ScopeAmendments)
			}
			var amended map[string]any
			for _, event := range readScopeEvents(t, f.eventsPath) {
				if event["name"] == "scope.amended" {
					amended = event
				}
			}
			if amended == nil || amended["round"] != float64(0) {
				t.Fatalf("evento scope.amended = %+v", amended)
			}
		})
	}
}

func TestApplyScopeAmendOverwritesExistingInvalidatedMarker(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	markerPaths := []string{f.markerPath, filepath.Join(f.runDir, pipeline.ReviewStateInvalidatedFile)}
	for _, path := range markerPaths {
		if err := os.WriteFile(path, []byte("{\"reason\":\"refine\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"internal/worktree/snapshot_test.go"}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", paths)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApplyScopeAmend(f.cfg, f.run.ID, "feedback", paths, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	for _, path := range markerPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("marcador ausente %s: %v", path, err)
		}
		if string(data) != "{\"reason\":\"scope_amend\"}\n" {
			t.Fatalf("marcador %s = %q; esperado motivo scope_amend", path, data)
		}
	}
}

func TestScopeAmendExecutorAppliesAndResumes(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	paths := []string{"internal/worktree/snapshot_test.go"}
	preview, err := PreviewScopeAmend(f.cfg, f.run.ID, "feedback", paths)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(f.cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	executor := &Executor{
		cfg:    f.cfg,
		log:    slog.Default(),
		runner: runner.New(f.cfg, store, pipeline.New(f.cfg)),
	}
	result, err := executor.runScopeAmend(context.Background(), &Operation{
		RunID: f.run.ID,
		Args: map[string]any{
			"feedback":   "feedback",
			"preview_id": preview.PreviewID,
			"paths":      []any{"internal/worktree/snapshot_test.go"},
		},
	})
	if err != nil {
		t.Fatalf("runScopeAmend falhou: %v", err)
	}
	if result["preview_id"] != preview.PreviewID {
		t.Fatalf("preview_id = %v; esperado %q", result["preview_id"], preview.PreviewID)
	}
	resultPaths, ok := result["paths"].([]string)
	if !ok || len(resultPaths) != 1 || resultPaths[0] != paths[0] {
		t.Fatalf("paths = %#v", result["paths"])
	}
	if result["round"] != 1 {
		t.Fatalf("round = %#v; esperado 1", result["round"])
	}
	if result["run_id"] != f.run.ID {
		t.Fatalf("run_id = %#v; runner.Resume deveria ter sido chamado", result["run_id"])
	}
	reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ScopeAmendments) != 1 || reloaded.ScopeAmendments[0].Feedback != "feedback" {
		t.Fatalf("emenda não persistida: %+v", reloaded.ScopeAmendments)
	}
}

func TestScopeAmendExecutorRejectsInvalidPreviewAndStringSliceArg(t *testing.T) {
	f := scopeAmendFixture(t, "paused", "review")
	runBefore, _ := os.ReadFile(filepath.Join(f.runDir, "run.json"))
	executor := &Executor{cfg: f.cfg, log: slog.Default()}
	_, err := executor.runScopeAmend(context.Background(), &Operation{
		RunID: f.run.ID,
		Args: map[string]any{
			"feedback":   "feedback",
			"preview_id": "sp-invalido",
			"paths":      []any{"internal/worktree/snapshot_test.go"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "preview") {
		t.Fatalf("esperava erro de preview, obtive %v", err)
	}
	runAfter, _ := os.ReadFile(filepath.Join(f.runDir, "run.json"))
	if string(runBefore) != string(runAfter) {
		t.Fatal("executor mutou run.json em preview inválido")
	}
	got, err := stringSliceArg(map[string]any{"paths": []any{"a", "b"}}, "paths")
	if err != nil || len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("stringSliceArg []any = %v %v", got, err)
	}
	got, err = stringSliceArg(map[string]any{"paths": []string{"c"}}, "paths")
	if err != nil || len(got) != 1 || got[0] != "c" {
		t.Fatalf("stringSliceArg []string = %v %v", got, err)
	}
	if _, err := stringSliceArg(map[string]any{"paths": []any{1}}, "paths"); err == nil {
		t.Fatal("stringSliceArg deveria rejeitar item não string")
	}
	if _, err := stringSliceArg(map[string]any{}, "paths"); err == nil {
		t.Fatal("stringSliceArg deveria rejeitar ausente")
	}
}
