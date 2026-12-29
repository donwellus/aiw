package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newFileDiff(path string, lines ...string) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "diff --git a/%s b/%s\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n",
		path, path, path, len(lines))
	for _, line := range lines {
		builder.WriteString("+" + line + "\n")
	}
	return builder.String()
}

func readDeliverySizeEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	path := filepath.Join(cfg.RunsDir(), runID, "events.jsonl")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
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

func eventsNamed(events []map[string]any, name string) []map[string]any {
	var found []map[string]any
	for _, event := range events {
		if event["name"] == name {
			found = append(found, event)
		}
	}
	return found
}

func TestCountAddedLines(t *testing.T) {
	t.Parallel()
	diff := `diff --git a/src/app.go b/src/app.go
index 1111111..2222222 100644
--- a/src/app.go
+++ b/src/app.go
@@ -1,3 +1,5 @@
 package main
-old1
-old2
+new1
+new2
+++ not a header inside hunk
+new3
diff --git a/deleted.go b/deleted.go
deleted file mode 100644
--- a/deleted.go
+++ /dev/null
@@ -1,2 +0,0 @@
-line1
-line2
diff --git a/img.png b/img.png
new file mode 100644
index 0000000..abcdef1
GIT binary patch
literal 5
+payload not counted
literal 0
HcmV?d00001
diff --git a/photo.jpg b/photo.jpg
index 1111111..2222222 100644
Binary files a/photo.jpg and b/photo.jpg differ
` + newFileDiff("contest/foo.go", "a", "b") +
		newFileDiff("specification.md", "s") +
		newFileDiff("mytest.go", "x", "y", "z") +
		newFileDiff("src/attest/file.go", "a") +
		newFileDiff("src/testsupport/foo.go", "t") +
		newFileDiff("pkg/foo_test.go", "1", "2") +
		newFileDiff("web/a.test.ts", "1") +
		newFileDiff("web/b.spec.js", "1") +
		newFileDiff("test/root.go", "1") +
		newFileDiff("pkg/tests/x.go", "1") +
		newFileDiff("pkg/testdata/data.json", "1") +
		newFileDiff("pkg/__tests__/x.js", "1") +
		newFileDiff("pkg/spec/s.go", "1") +
		newFileDiff("pkg/specs/s.go", "1") +
		newFileDiff("Dir/TEST/File.go", "1")

	total, files := countAddedLines(diff)
	want := []DeliverySizeFile{
		{Path: "contest/foo.go", AddedLines: 2},
		{Path: "mytest.go", AddedLines: 3},
		{Path: "specification.md", AddedLines: 1},
		{Path: "src/app.go", AddedLines: 4},
		{Path: "src/attest/file.go", AddedLines: 1},
		{Path: "src/testsupport/foo.go", AddedLines: 1},
	}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %+v, esperado %+v", files, want)
	}
	if total != 12 {
		t.Fatalf("total = %d, esperado 12", total)
	}
	sum := 0
	for _, file := range files {
		sum += file.AddedLines
	}
	if sum != total {
		t.Fatalf("soma das quebras = %d, total = %d", sum, total)
	}

	exclusionCases := map[string]bool{
		"foo_test.go":         true,
		"web/a.test.ts":       true,
		"web/b.spec.js":       true,
		"test/root.go":        true,
		"pkg/tests/x.go":      true,
		"pkg/testdata/a.json": true,
		"pkg/__tests__/x.js":  true,
		"pkg/spec/s.go":       true,
		"pkg/specs/s.go":      true,
		"Dir/TEST/File.go":    true,
		"contest/foo.go":      false,
		"specification.md":    false,
		"mytest.go":           false,
	}
	for path, wantExcluded := range exclusionCases {
		if got := isExcludedTestPath(path); got != wantExcluded {
			t.Fatalf("isExcludedTestPath(%q) = %v, esperado %v", path, got, wantExcluded)
		}
	}
}

func newSizeCheckFixture(t *testing.T, limit int, runID string) (*Pipeline, *config.Config, *RunState) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Root:     root,
		Delivery: config.DeliveryConfig{MaxAddedLines: &limit},
	}
	wt := filepath.Join(root, "worktree")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	run := &RunState{
		ID:        runID,
		Task:      source.Task{Source: "folder", ExternalID: "task-" + runID, Title: "Tarefa"},
		Source:    "folder",
		Worktree:  wt,
		Status:    "running",
		Stage:     "review",
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	return p, cfg, run
}

func TestCheckDeliverySizeBlocksAboveLimit(t *testing.T) {
	t.Parallel()
	p, cfg, run := newSizeCheckFixture(t, 3, "run-size-blocked")
	diff := newFileDiff("src/a.go", "l1", "l2", "l3", "l4")

	err := p.checkDeliverySize(run, diff)
	if !errors.Is(err, ErrPaused) || !errors.Is(err, errDeliverySizeBlocked) {
		t.Fatalf("err = %v; esperado ErrPaused + errDeliverySizeBlocked", err)
	}
	if run.Gates["size"] != "escalated" {
		t.Fatalf("gate size = %q", run.Gates["size"])
	}
	if run.DeliverySize == nil || run.DeliverySize.AddedLines != 4 || run.DeliverySize.Limit != 3 ||
		run.DeliverySize.Status != "blocked" || run.DeliverySize.EvaluatedAt.IsZero() {
		t.Fatalf("DeliverySize = %+v", run.DeliverySize)
	}
	if len(run.DeliverySize.Files) != 1 || run.DeliverySize.Files[0].Path != "src/a.go" || run.DeliverySize.Files[0].AddedLines != 4 {
		t.Fatalf("quebra = %+v", run.DeliverySize.Files)
	}

	artifactPath := filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md")
	artifact, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("artefato no worktree: %v", err)
	}
	for _, want := range []string{
		"4", "3", "src/a.go: 4",
		"aiw approve run-size-blocked size",
		"aiw resume run-size-blocked",
		"depends_on", "start_after",
		"não cria issues automaticamente",
	} {
		if !strings.Contains(string(artifact), want) {
			t.Fatalf("artefato sem %q:\n%s", want, artifact)
		}
	}
	mirrored := filepath.Join(cfg.RunsDir(), run.ID, "delivery-size-blocked.md")
	if data, err := os.ReadFile(mirrored); err != nil || !strings.Contains(string(data), "aiw approve run-size-blocked size") {
		t.Fatalf("artefato espelhado inválido: err=%v content=%s", err, data)
	}
	if _, ok := run.Artifacts["delivery-size-blocked.md"]; !ok {
		t.Fatalf("artefato não registrado em run.Artifacts: %+v", run.Artifacts)
	}

	events := readDeliverySizeEvents(t, cfg, run.ID)
	blocked := eventsNamed(events, "delivery_size.blocked")
	if len(blocked) != 1 {
		t.Fatalf("eventos blocked = %+v", blocked)
	}
	if blocked[0]["added_lines"] != float64(4) || blocked[0]["limit"] != float64(3) ||
		blocked[0]["artifact"] != "delivery-size-blocked.md" {
		t.Fatalf("evento blocked = %+v", blocked[0])
	}

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatalf("LoadRun: %v", err)
	}
	if loaded.Gates["size"] != "escalated" || loaded.DeliverySize == nil || loaded.DeliverySize.Status != "blocked" {
		t.Fatalf("estado persistido = gates:%v size:%+v", loaded.Gates, loaded.DeliverySize)
	}
}

func TestCheckDeliverySizeBelowEqualAndDisabled(t *testing.T) {
	t.Parallel()
	t.Run("igual ao limite", func(t *testing.T) {
		p, cfg, run := newSizeCheckFixture(t, 4, "run-size-equal")
		if err := p.checkDeliverySize(run, newFileDiff("src/a.go", "l1", "l2", "l3", "l4")); err != nil {
			t.Fatalf("err = %v", err)
		}
		if run.DeliverySize == nil || run.DeliverySize.Status != "ok" || run.DeliverySize.AddedLines != 4 {
			t.Fatalf("DeliverySize = %+v", run.DeliverySize)
		}
		if _, ok := run.Gates["size"]; ok {
			t.Fatalf("gate size não deveria existir: %+v", run.Gates)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md")); !os.IsNotExist(err) {
			t.Fatalf("artefato não deveria existir: %v", err)
		}
		if got := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked"); len(got) != 0 {
			t.Fatalf("evento blocked inesperado: %+v", got)
		}
	})

	t.Run("abaixo do limite", func(t *testing.T) {
		p, _, run := newSizeCheckFixture(t, 10, "run-size-below")
		if err := p.checkDeliverySize(run, newFileDiff("src/a.go", "l1")); err != nil {
			t.Fatalf("err = %v", err)
		}
		if run.DeliverySize == nil || run.DeliverySize.Status != "ok" || run.DeliverySize.AddedLines != 1 {
			t.Fatalf("DeliverySize = %+v", run.DeliverySize)
		}
	})

	t.Run("desativado", func(t *testing.T) {
		p, cfg, run := newSizeCheckFixture(t, 0, "run-size-disabled")
		lines := make([]string, 0, 50)
		for i := 0; i < 50; i++ {
			lines = append(lines, fmt.Sprintf("line %d", i))
		}
		if err := p.checkDeliverySize(run, newFileDiff("src/a.go", lines...)); err != nil {
			t.Fatalf("err = %v", err)
		}
		if run.DeliverySize != nil {
			t.Fatalf("DeliverySize deveria ficar nil: %+v", run.DeliverySize)
		}
		if _, ok := run.Gates["size"]; ok {
			t.Fatalf("gate size não deveria existir: %+v", run.Gates)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md")); !os.IsNotExist(err) {
			t.Fatalf("artefato não deveria existir: %v", err)
		}
		if got := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked"); len(got) != 0 {
			t.Fatalf("evento blocked inesperado: %+v", got)
		}
	})
}

func TestCheckDeliverySizeApprovedPersists(t *testing.T) {
	t.Parallel()
	p, cfg, run := newSizeCheckFixture(t, 3, "run-size-approved")
	run.Gates["size"] = "approved"
	if err := p.checkDeliverySize(run, newFileDiff("src/a.go", "l1", "l2", "l3", "l4")); err != nil {
		t.Fatalf("err = %v", err)
	}
	if run.Gates["size"] != "approved" {
		t.Fatalf("gate size = %q", run.Gates["size"])
	}
	if run.DeliverySize == nil || run.DeliverySize.Status != "approved" || run.DeliverySize.AddedLines != 4 {
		t.Fatalf("DeliverySize = %+v", run.DeliverySize)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md")); !os.IsNotExist(err) {
		t.Fatalf("artefato não deveria existir: %v", err)
	}
	if got := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked"); len(got) != 0 {
		t.Fatalf("evento blocked inesperado: %+v", got)
	}
}

func TestReviewBlocksSizeBeforeReview(t *testing.T) {
	t.Parallel()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	limit := 2
	cfg.Delivery.MaxAddedLines = &limit
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, filepath.Join(root, "demo"), Options{AutoApprove: true})
	if !errors.Is(err, ErrPaused) || !errors.Is(err, errDeliverySizeBlocked) {
		t.Fatalf("Run = %+v, %v; esperado ErrPaused + errDeliverySizeBlocked", res, err)
	}
	if res == nil || res.Status != "paused" {
		t.Fatalf("res = %+v", res)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.Gates["size"] != "escalated" {
		t.Fatalf("status=%q gates=%+v", run.Status, run.Gates)
	}
	reviewStage := run.stage("review")
	if reviewStage == nil || reviewStage.Status != "pending" {
		t.Fatalf("estágio review = %+v", reviewStage)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review.md")); !os.IsNotExist(err) {
		t.Fatalf("review.md não deveria existir: %v", err)
	}
	for _, path := range []string{
		filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md"),
		filepath.Join(cfg.RunsDir(), run.ID, "delivery-size-blocked.md"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("artefato %s: %v", path, err)
		}
		if !strings.Contains(string(data), "aiw approve "+run.ID+" size") || !strings.Contains(string(data), "depends_on") {
			t.Fatalf("artefato %s incompleto:\n%s", path, data)
		}
	}
	blockedEvents := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked")
	if len(blockedEvents) != 1 || blockedEvents[0]["added_lines"] != float64(3) || blockedEvents[0]["limit"] != float64(2) {
		t.Fatalf("eventos blocked = %+v", blockedEvents)
	}

	// Resume sem aprovação permanece pausado e não exige gate review/deliver.
	p2 := New(cfg)
	p2.Telemetry = telemetry.NewRecorder()
	res2, err := p2.Resume(context.Background(), run.ID, Options{AutoApprove: true})
	if !errors.Is(err, ErrPaused) || !errors.Is(err, errDeliverySizeBlocked) {
		t.Fatalf("Resume sem aprovação = %+v, %v", res2, err)
	}
	if res2 == nil || res2.Status != "paused" {
		t.Fatalf("res2 = %+v", res2)
	}
	reloaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Status != "paused" || reloaded.Gates["size"] != "escalated" {
		t.Fatalf("status=%q gates=%+v", reloaded.Status, reloaded.Gates)
	}
	if reloaded.Gates["review"] == "approved" || reloaded.Gates["deliver"] == "approved" {
		t.Fatalf("resume não deveria aprovar review/deliver: %+v", reloaded.Gates)
	}
	for _, event := range eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "gate.approved") {
		if event["gate"] == "review" || event["gate"] == "deliver" {
			t.Fatalf("gate.approved indevido: %+v", event)
		}
	}

	// Aprovação do gate size permite prosseguir mesmo acima do limite,
	// inclusive na rechecagem do deliver.
	reloaded.Gates["size"] = "approved"
	if err := SaveRun(cfg, reloaded); err != nil {
		t.Fatal(err)
	}
	p3 := New(cfg)
	p3.Telemetry = telemetry.NewRecorder()
	res3, err := p3.Resume(context.Background(), run.ID, Options{AutoApprove: true})
	if err != nil {
		t.Fatalf("Resume aprovado: %v", err)
	}
	if res3 == nil || res3.Status != "succeeded" {
		t.Fatalf("res3 = %+v", res3)
	}
	final, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "succeeded" || final.Gates["size"] != "approved" {
		t.Fatalf("final status=%q gates=%+v", final.Status, final.Gates)
	}
	if final.DeliverySize == nil || final.DeliverySize.Status != "approved" {
		t.Fatalf("DeliverySize final = %+v", final.DeliverySize)
	}
	if got := len(eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked")); got != 2 {
		t.Fatalf("eventos blocked após aprovação = %d, esperado 2 (inicial + resume sem aprovação)", got)
	}
}

func TestDeliverRechecksSizeBeforePR(t *testing.T) {
	t.Parallel()
	t.Run("pr novo", func(t *testing.T) {
		_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
		limit := 2
		cfg.Delivery.MaxAddedLines = &limit
		runID := "run-size-pr-new"
		run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
		run.CodebaseProvider = "github"
		run.CodebaseRemote = "origin"
		run.BaseBranch = "main"
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		p := New(cfg)
		p.Telemetry = telemetry.NewRecorder()
		seam := installPRSeam(p, "https://github.com/owner/repo/pull/999")

		initialDiff, err := p.snapshotDiff(run)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.checkDeliverySize(run, initialDiff); err != nil {
			t.Fatalf("avaliação inicial: %v", err)
		}
		if run.DeliverySize == nil || run.DeliverySize.Status != "ok" {
			t.Fatalf("DeliverySize inicial = %+v", run.DeliverySize)
		}
		headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

		writeTestFile(t, filepath.Join(run.Worktree, "large.go"), "1\n2\n3\n4\n5\n")
		err = deliverWithTrace(t, p, run)
		if !errors.Is(err, ErrPaused) || !errors.Is(err, errDeliverySizeBlocked) {
			t.Fatalf("deliver = %v; esperado bloqueio de tamanho", err)
		}
		if seam.Calls != 0 {
			t.Fatalf("createPR chamado %d vez(es)", seam.Calls)
		}
		if run.PRURL != "" {
			t.Fatalf("PRURL = %q", run.PRURL)
		}
		if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
			t.Fatalf("HEAD mudou: %s -> %s", headBefore, headAfter)
		}
		if run.Gates["size"] != "escalated" {
			t.Fatalf("gate size = %q", run.Gates["size"])
		}
		if run.DeliverySize == nil || run.DeliverySize.Status != "blocked" || run.DeliverySize.AddedLines != 6 || run.DeliverySize.Limit != 2 {
			t.Fatalf("DeliverySize = %+v", run.DeliverySize)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-size-blocked.md")); err != nil {
			t.Fatalf("artefato ausente: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, "delivery-size-blocked.md")); err != nil {
			t.Fatalf("artefato espelhado ausente: %v", err)
		}
		if got := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked"); len(got) != 1 {
			t.Fatalf("eventos blocked = %+v", got)
		}
	})

	t.Run("pr existente", func(t *testing.T) {
		_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
		limit := 2
		cfg.Delivery.MaxAddedLines = &limit
		runID := "run-size-pr-existing"
		run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
		run.CodebaseProvider = "github"
		run.CodebaseRemote = "origin"
		run.BaseBranch = "main"
		run.PRURL = "https://github.com/owner/repo/pull/123"
		run.Delivery = &DeliveryState{
			Provider:   "github",
			Kind:       "pull_request",
			ExternalID: "123",
			URL:        run.PRURL,
			Branch:     run.Branch,
			Status:     DeliveryStatusAwaitingReview,
		}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		p := New(cfg)
		p.Telemetry = telemetry.NewRecorder()
		seam := installPRSeam(p, "https://github.com/owner/repo/pull/123")

		initialDiff, err := p.snapshotDiff(run)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.checkDeliverySize(run, initialDiff); err != nil {
			t.Fatalf("avaliação inicial: %v", err)
		}
		headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

		writeTestFile(t, filepath.Join(run.Worktree, "large-extra.go"), "1\n2\n3\n4\n5\n")
		err = deliverWithTrace(t, p, run)
		if !errors.Is(err, ErrPaused) || !errors.Is(err, errDeliverySizeBlocked) {
			t.Fatalf("deliver = %v; esperado bloqueio de tamanho", err)
		}
		if seam.Calls != 0 {
			t.Fatalf("createPR chamado %d vez(es)", seam.Calls)
		}
		if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
			t.Fatalf("HEAD mudou: %s -> %s", headBefore, headAfter)
		}
		if remoteSHA, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch); err != nil || remoteSHA != "" {
			t.Fatalf("push não deveria existir: sha=%q err=%v", remoteSHA, err)
		}
		if run.Delivery == nil || run.Delivery.Status != DeliveryStatusAwaitingReview {
			t.Fatalf("delivery mudou: %+v", run.Delivery)
		}
		if run.PRURL != "https://github.com/owner/repo/pull/123" {
			t.Fatalf("PRURL = %q", run.PRURL)
		}
		if run.Gates["size"] != "escalated" {
			t.Fatalf("gate size = %q", run.Gates["size"])
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.DeliverySize == nil || loaded.DeliverySize.Status != "blocked" || loaded.DeliverySize.AddedLines != 6 || loaded.DeliverySize.Limit != 2 {
			t.Fatalf("DeliverySize persistido = %+v", loaded.DeliverySize)
		}
		if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, "delivery-size-blocked.md")); err != nil {
			t.Fatalf("artefato espelhado ausente: %v", err)
		}
		if got := eventsNamed(readDeliverySizeEvents(t, cfg, run.ID), "delivery_size.blocked"); len(got) != 1 {
			t.Fatalf("eventos blocked = %+v", got)
		}
	})
}
