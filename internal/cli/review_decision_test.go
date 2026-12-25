package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func TestParseReviewDecisionFlag(t *testing.T) {
	decision, err := parseReviewDecisionFlag("review:R_1=ACCEPT:manter critério: a=b")
	if err != nil {
		t.Fatal(err)
	}
	if decision.ItemID != "review:R_1" || decision.Decision != "ACCEPT" || decision.Reason != "manter critério: a=b" {
		t.Fatalf("decision = %+v", decision)
	}
	for _, raw := range []string{"", "sem igual", "review:R1=ACCEPT", "review:R1=ACCEPT:", "=ACCEPT:motivo", "review:R1=BANANA:motivo"} {
		if _, err := parseReviewDecisionFlag(raw); err == nil {
			t.Fatalf("deveria rejeitar %q", raw)
		}
	}
}

func TestReviewDecisionCommandsRegistered(t *testing.T) {
	root := NewRoot()
	for _, name := range []string{"review-decision-preview", "review-decision", "run-show"} {
		found := false
		for _, cmd := range root.Commands() {
			if cmd.Name() == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("comando %s não registrado", name)
		}
	}
}

func setupCLIReviewDecisionRun(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	engineDir := filepath.Join(root, "engine")
	if err := os.MkdirAll(engineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	previewJSON, err := json.Marshal(map[string]any{
		"scope":        "OK",
		"scope_reason": "",
		"spec":         "# Spec\n\nbase\n- emenda cli\n",
		"plan":         "# Plano\n\nbase\n- emenda cli\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(engineDir, "preview.json"), previewJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	engineScript := "#!/bin/sh\ncat '" + filepath.Join(engineDir, "preview.json") + "'\n"
	if err := os.WriteFile(filepath.Join(engineDir, "engine.sh"), []byte(engineScript), 0o755); err != nil {
		t.Fatal(err)
	}
	content := `engines:
  rd-engine:
    driver: exec
    command: ["` + filepath.Join(engineDir, "engine.sh") + `"]
defaults:
  engine: rd-engine
stages:
  correct:
    engine: rd-engine
  review:
    engine: rd-engine
tasks:
  driver: folder
codebase:
  path: .
delivery:
  mode: local
  external_review: consume
  external_reply: never
`
	configDir := filepath.Join(root, ".aiw")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runID := "run-cli-rd"
	worktree := filepath.Join(root, "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"spec.md":   "# Spec\n\nbase\n",
		"plan.md":   "# Plano\n\nbase\n",
		"intake.md": "# Intake\n",
	} {
		if err := os.WriteFile(filepath.Join(worktree, ".aiw-run", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: "task-cli-rd"},
		Source:           "folder",
		Repo:             root,
		Worktree:         worktree,
		Branch:           "aiw/" + runID,
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/1",
		ExternalReview:   &pipeline.ExternalReviewState{PendingDecision: []string{"review:R1"}},
		CreatedAt:        time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	reviewJSON := `{"data":{"repository":{"pullRequest":{"reviewDecision":"CHANGES_REQUESTED","reviews":{"nodes":[{"id":"R1","state":"CHANGES_REQUESTED","body":"Ajuste o parser.","submittedAt":"2026-01-02T00:00:00Z","url":"u1","author":{"login":"bia"},"commit":{"oid":"abc"}}]},"reviewThreads":{"nodes":[]},"comments":{"nodes":[]}}}}}`
	bin := filepath.Join(root, "fakebin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewFile := filepath.Join(bin, "review.json")
	if err := os.WriteFile(reviewFile, []byte(reviewJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncat '"+reviewFile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return root, runID
}

func TestReviewDecisionPreviewCommandPrintsPreviewAndUsesDecidedBy(t *testing.T) {
	root, runID := setupCLIReviewDecisionRun(t)
	out, err := runCLI(t, "", "--root", root, "review-decision-preview", runID,
		"--decision", "review:R1=ACCEPT:manter critério: a=b", "--decided-by", "alice")
	if err != nil {
		t.Fatalf("preview: %v\n%s", err, out)
	}
	for _, fragment := range []string{"preview_id: rd-", "scope: OK", "feedback_fingerprint: ff-", "## Diff spec.md", "## Diff plan.md", "emenda cli"} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("saída do preview sem %q:\n%s", fragment, out)
		}
	}
	previewID := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "preview_id: ") {
			previewID = strings.TrimSpace(strings.TrimPrefix(line, "preview_id: "))
		}
	}
	if previewID == "" {
		t.Fatalf("preview_id ausente:\n%s", out)
	}
	previewPath := filepath.Join(root, ".aiw", "runs", runID, "previews", "review-decision", previewID+".json")
	data, err := os.ReadFile(previewPath)
	if err != nil {
		t.Fatal(err)
	}
	var preview pipeline.ReviewDecisionPreview
	if err := json.Unmarshal(data, &preview); err != nil {
		t.Fatal(err)
	}
	if len(preview.Decisions) != 1 || preview.Decisions[0].DecidedBy != "alice" {
		t.Fatalf("--decided-by não sobrescreveu ator cli: %+v", preview.Decisions)
	}
}

func TestReviewDecisionCommandRequiresFlagsAndRevalidates(t *testing.T) {
	root, runID := setupCLIReviewDecisionRun(t)
	if _, err := runCLI(t, "", "--root", root, "review-decision", runID, "--confirm"); err == nil || !strings.Contains(err.Error(), "preview-id") {
		t.Fatalf("sem preview-id deveria falhar: %v", err)
	}
	if _, err := runCLI(t, "", "--root", root, "review-decision", runID, "--preview-id", "rd-0000000000000000"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("sem --confirm deveria falhar: %v", err)
	}
	out, err := runCLI(t, "", "--root", root, "review-decision-preview", runID, "--decision", "review:R1=REJECT:fora do escopo")
	if err != nil {
		t.Fatalf("preview: %v\n%s", err, out)
	}
	previewID := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "preview_id: ") {
			previewID = strings.TrimSpace(strings.TrimPrefix(line, "preview_id: "))
		}
	}
	if previewID == "" {
		t.Fatalf("preview_id ausente:\n%s", out)
	}
	if _, err := runCLI(t, "", "--root", root, "review-decision-preview", runID, "--decision", "review:R1=BANANA:motivo"); err == nil {
		t.Fatal("ação inválida no preview deveria falhar")
	}
	if _, err := runCLI(t, "", "--root", root, "review-decision", runID, "--preview-id", previewID, "--confirm"); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("daemon inativo deveria retornar erro claro: %v", err)
	}
	// Simula mudança no review do host entre preview e apply: revalidação recusa.
	reviewFile := filepath.Join(root, "fakebin", "review.json")
	data, err := os.ReadFile(reviewFile)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "Ajuste o parser.", "Corpo editado.", 1)
	if err := os.WriteFile(reviewFile, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "", "--root", root, "review-decision", runID, "--preview-id", previewID, "--confirm"); err == nil || !strings.Contains(err.Error(), "preview expirado ou inválido") {
		t.Fatalf("revalidação deveria recusar feedback alterado: %v", err)
	}
}
