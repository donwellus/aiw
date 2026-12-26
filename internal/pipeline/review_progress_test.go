package pipeline

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewStageLabel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		progress *ReviewProgressState
		want     string
	}{
		{"sem progresso", nil, "review#1"},
		{"parte e total", &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 3, Total: 7}, "review#1:3/7"},
		{"passada única", &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 1, Total: 1}, "review#1:1/1"},
		{"review sem parte", &ReviewProgressState{Round: 0, Step: ReviewStepReview}, "review#1"},
		{"correct", &ReviewProgressState{Round: 1, Step: ReviewStepCorrect}, "review#1:fixing"},
		{"tests", &ReviewProgressState{Round: 1, Step: ReviewStepTests}, "review#1:testing"},
		{"segunda rodada", &ReviewProgressState{Round: 1, Step: ReviewStepReview, Part: 1, Total: 7}, "review#2:1/7"},
		{"correct sem rodada normaliza", &ReviewProgressState{Round: 0, Step: ReviewStepCorrect}, "review#1"},
		{"tests sem rodada normaliza", &ReviewProgressState{Round: 0, Step: ReviewStepTests}, "review#1"},
		{"parte sem total", &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 3, Total: 0}, "review#1"},
		{"total sem parte", &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 0, Total: 7}, "review#1"},
		{"correct ignora parte", &ReviewProgressState{Round: 1, Step: ReviewStepCorrect, Part: 2, Total: 5}, "review#1:fixing"},
		{"rodada negativa", &ReviewProgressState{Round: -2, Step: ReviewStepReview, Part: 2, Total: 5}, "review#1:2/5"},
		{"step desconhecido", &ReviewProgressState{Round: 0, Step: "outro", Part: 2, Total: 5}, "review#1:2/5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReviewStageLabel(tc.progress); got != tc.want {
				t.Fatalf("ReviewStageLabel(%+v) = %q; esperado %q", tc.progress, got, tc.want)
			}
		})
	}
}

func TestReviewProgressBlockedRoundSinglePass(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := internalRetryFixture(t, "run-review-progress-blocked", 1)
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	testScript := writeRetryScript(t, state, "test-pass.sh", "#!/bin/sh\nexit 0\n")
	cfg.Codebase.TestCommands = []string{testScript}

	var review1, correct1, test1, review2 ReviewProgressState
	probe := probeCalls(p)
	capture := func(target *ReviewProgressState) {
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Errorf("LoadRun: %v", err)
			return
		}
		if loaded.ReviewProgress != nil {
			*target = *loaded.ReviewProgress
		}
	}
	probe.during("stage.review#1", func() { capture(&review1) })
	probe.during("stage.correction#1", func() { capture(&correct1) })
	probe.during("stage.test#1", func() { capture(&test1) })
	probe.during("stage.review#2", func() { capture(&review2) })

	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	if got := ReviewStageLabel(&review1); got != "review#1:1/1" {
		t.Fatalf("label primeira revisão = %q; progresso=%+v", got, review1)
	}
	if review1.Round != 0 || review1.Step != ReviewStepReview || review1.Part != 1 || review1.Total != 1 {
		t.Fatalf("progresso primeira revisão = %+v", review1)
	}
	if got := ReviewStageLabel(&correct1); got != "review#1:fixing" {
		t.Fatalf("label correção = %q; progresso=%+v", got, correct1)
	}
	if correct1.Round != 1 || correct1.Step != ReviewStepCorrect || correct1.Part != 0 || correct1.Total != 0 {
		t.Fatalf("progresso correção = %+v", correct1)
	}
	if got := ReviewStageLabel(&test1); got != "review#1:testing" {
		t.Fatalf("label testes = %q; progresso=%+v", got, test1)
	}
	if test1.Round != 1 || test1.Step != ReviewStepTests || test1.Part != 0 || test1.Total != 0 {
		t.Fatalf("progresso testes = %+v", test1)
	}
	if got := ReviewStageLabel(&review2); got != "review#2:1/1" {
		t.Fatalf("label segunda revisão = %q; progresso=%+v", got, review2)
	}
	if review2.Round != 1 || review2.Step != ReviewStepReview || review2.Part != 1 || review2.Total != 1 {
		t.Fatalf("progresso segunda revisão = %+v", review2)
	}

	dones := reviewEventsNamed(t, cfg, run.ID, "review.part.done")
	if len(dones) != 2 {
		t.Fatalf("review.part.done = %d; esperado 2: %+v", len(dones), dones)
	}
	if dones[0]["round"] != float64(0) || dones[0]["part"] != float64(1) || dones[0]["total"] != float64(1) ||
		dones[0]["result"] != "blocked" || dones[0]["blockers"] != float64(1) {
		t.Fatalf("done rodada 0 = %+v", dones[0])
	}
	if dones[1]["round"] != float64(1) || dones[1]["part"] != float64(1) || dones[1]["total"] != float64(1) ||
		dones[1]["result"] != "approved" || dones[1]["blockers"] != float64(0) {
		t.Fatalf("done rodada 1 = %+v", dones[1])
	}
	if got := countEvents(t, cfg, run.ID, "review.blocking"); got != 1 {
		t.Fatalf("review.blocking = %d; esperado 1", got)
	}
}

func TestReviewProgressByPartsPersistsAndEmitsEvents(t *testing.T) {
	t.Parallel()
	p, cfg, run, _ := reviewResumeFixture(t, "run-review-progress-parts", 260, 1, approvePartReviewerTail(""), "")
	writeThreePartWorktreeFiles(t, run)
	progresses := map[int]ReviewProgressState{}
	probe := probeCalls(p)
	for i := 1; i <= 3; i++ {
		part := i
		probe.during(fmt.Sprintf("stage.review#%d", part), func() {
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Errorf("LoadRun: %v", err)
				return
			}
			if loaded.ReviewProgress != nil {
				progresses[part] = *loaded.ReviewProgress
			}
		})
	}
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	for i := 1; i <= 3; i++ {
		progress, ok := progresses[i]
		if !ok || progress.Round != 0 || progress.Step != ReviewStepReview || progress.Part != i || progress.Total != 3 {
			t.Fatalf("progresso da parte %d = %+v", i, progress)
		}
	}
	started := reviewEventsNamed(t, cfg, run.ID, "review.part.started")
	dones := reviewEventsNamed(t, cfg, run.ID, "review.part.done")
	if len(started) != 3 || len(dones) != 3 {
		t.Fatalf("started=%d done=%d; esperado 3 de cada", len(started), len(dones))
	}
	for i := 0; i < 3; i++ {
		part := float64(i + 1)
		if started[i]["round"] != float64(0) || started[i]["part"] != part || started[i]["total"] != float64(3) {
			t.Fatalf("started[%d] = %+v", i, started[i])
		}
		if dones[i]["round"] != float64(0) || dones[i]["part"] != part || dones[i]["total"] != float64(3) ||
			dones[i]["result"] != "approved" || dones[i]["blockers"] != float64(0) {
			t.Fatalf("done[%d] = %+v", i, dones[i])
		}
	}
	var order []string
	for _, event := range readEvents(t, cfg, run.ID) {
		switch event["name"] {
		case "review.part.started", "review.part.done":
			order = append(order, event["name"].(string))
		}
	}
	wantOrder := []string{
		"review.part.started", "review.part.done",
		"review.part.started", "review.part.done",
		"review.part.started", "review.part.done",
	}
	if len(order) != len(wantOrder) {
		t.Fatalf("ordem de eventos = %v", order)
	}
	for i, want := range wantOrder {
		if order[i] != want {
			t.Fatalf("ordem de eventos = %v; esperado %v", order, wantOrder)
		}
	}
}

func TestReviewProgressReusedPartsAndResume(t *testing.T) {
	t.Parallel()
	p, cfg, run, _ := reviewResumeFixture(t, "run-review-progress-resume", 260, 1, approvePartReviewerTail("review-part-3.md"), "")
	writeThreePartWorktreeFiles(t, run)
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err == nil {
		t.Fatal("primeira execução deveria falhar na parte 3")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 0 || loaded.ReviewProgress.Step != ReviewStepReview ||
		loaded.ReviewProgress.Part != 3 || loaded.ReviewProgress.Total != 3 {
		t.Fatalf("progresso após interrupção = %+v", loaded.ReviewProgress)
	}

	var duringRefill ReviewProgressState
	probe := probeCalls(p)
	probe.during("stage.review#1", func() {
		current, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Errorf("LoadRun: %v", err)
			return
		}
		if current.ReviewProgress != nil {
			duringRefill = *current.ReviewProgress
		}
	})
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada reviewLoop: %v", err)
	}
	if duringRefill.Round != 0 || duringRefill.Step != ReviewStepReview || duringRefill.Part != 3 || duringRefill.Total != 3 {
		t.Fatalf("progresso durante a parte 3 da retomada = %+v", duringRefill)
	}

	var partEvents []map[string]any
	for _, event := range readEvents(t, cfg, run.ID) {
		switch event["name"] {
		case "review.part.started", "review.part.reused", "review.part.done":
			partEvents = append(partEvents, event)
		}
	}
	reused := 0
	for i, event := range partEvents {
		if event["name"] != "review.part.reused" {
			continue
		}
		reused++
		if i == 0 || i+1 >= len(partEvents) {
			t.Fatalf("reused sem started/done ao redor: %+v", partEvents)
		}
		prev, next := partEvents[i-1], partEvents[i+1]
		if prev["name"] != "review.part.started" || next["name"] != "review.part.done" {
			t.Fatalf("ordem ao redor de reused = %+v", partEvents)
		}
		for _, adjacent := range []map[string]any{prev, next} {
			if adjacent["round"] != event["round"] || adjacent["part"] != event["part"] || adjacent["total"] != event["total"] {
				t.Fatalf("reused/started/done divergentes: %+v %+v", event, adjacent)
			}
		}
		if next["result"] != "approved" || next["blockers"] != float64(0) {
			t.Fatalf("done de parte reaproveitada = %+v", next)
		}
	}
	if reused != 2 {
		t.Fatalf("review.part.reused = %d; esperado 2", reused)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 0 || loaded.ReviewProgress.Step != ReviewStepReview ||
		loaded.ReviewProgress.Part != 0 || loaded.ReviewProgress.Total != 0 {
		t.Fatalf("progresso final = %+v", loaded.ReviewProgress)
	}
}

func TestReviewProgressLegacyRunResumesAndRecordsParts(t *testing.T) {
	t.Parallel()
	p, cfg, run, _ := reviewResumeFixture(t, "run-review-progress-legacy", 100000, 1, approvePartReviewerTail(""), "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	var during ReviewProgressState
	probe := probeCalls(p)
	probe.during("stage.review#1", func() {
		current, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Errorf("LoadRun: %v", err)
			return
		}
		if current.ReviewProgress != nil {
			during = *current.ReviewProgress
		}
	})
	if err := runReviewLoopOnce(t, p, run, run.stage("review")); err != nil {
		t.Fatalf("retomada legada: %v", err)
	}
	if during.Round != 1 || during.Step != ReviewStepReview || during.Part != 1 || during.Total != 1 {
		t.Fatalf("progresso durante retomada legada = %+v", during)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Step != ReviewStepReview ||
		loaded.ReviewProgress.Part != 0 || loaded.ReviewProgress.Total != 0 {
		t.Fatalf("progresso final legado = %+v", loaded.ReviewProgress)
	}
}

func TestReviewProgressLegacyFlagsNormalizationAndPersistence(t *testing.T) {
	t.Parallel()
	var legacy RunState
	if err := json.Unmarshal([]byte(`{"id":"run-progress-legacy","status":"paused","review_progress":{"round":1,"step":"review"}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	normalized := normalizedReviewProgress(&legacy)
	if normalized.PostEvidence || normalized.AwaitingEvidence || len(normalized.CorrectionInputs) != 0 {
		t.Fatalf("flags legadas deveriam normalizar para false/vazio: %+v", normalized)
	}
	if normalized.Round != 1 || normalized.Step != ReviewStepReview {
		t.Fatalf("progresso legado normalizado = %+v", normalized)
	}

	for _, tc := range []struct {
		name     string
		progress *ReviewProgressState
	}{
		{"step vazio", &ReviewProgressState{Round: 1, PostEvidence: true, AwaitingEvidence: true, CorrectionInputs: []string{"BLOCKING: a"}}},
		{"step inválido", &ReviewProgressState{Round: 2, Step: "outro", PostEvidence: true, AwaitingEvidence: true, CorrectionInputs: []string{"BLOCKING: b"}}},
		{"parte sem total", &ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 2, PostEvidence: true, AwaitingEvidence: true, CorrectionInputs: []string{"BLOCKING: c"}}},
		{"correct sem rodada", &ReviewProgressState{Round: 0, Step: ReviewStepCorrect, PostEvidence: true, AwaitingEvidence: true, CorrectionInputs: []string{"BLOCKING: d"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeReviewProgressState(tc.progress)
			if !got.PostEvidence || !got.AwaitingEvidence {
				t.Fatalf("flags perdidas na normalização: %+v", got)
			}
			if len(got.CorrectionInputs) != 1 || got.CorrectionInputs[0] != tc.progress.CorrectionInputs[0] {
				t.Fatalf("CorrectionInputs perdidos na normalização: %+v", got)
			}
		})
	}

	p, cfg, run, _ := reviewResumeFixture(t, "run-progress-flags", 10000, 2, "", "")
	run.ReviewProgress = &ReviewProgressState{
		Round:            1,
		Step:             ReviewStepReview,
		Part:             1,
		Total:            3,
		Blockers:         []string{"BLOCKING: a"},
		PostEvidence:     true,
		AwaitingEvidence: true,
		CorrectionInputs: []string{"BLOCKING: a"},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p.persistReviewProgress(run, nil, 1, ReviewStepReview, 2, 3, []string{"BLOCKING: a"})
	if run.ReviewProgress == nil || !run.ReviewProgress.PostEvidence || !run.ReviewProgress.AwaitingEvidence {
		t.Fatalf("persistReviewProgress apagou flags: %+v", run.ReviewProgress)
	}
	if len(run.ReviewProgress.CorrectionInputs) != 1 || run.ReviewProgress.CorrectionInputs[0] != "BLOCKING: a" {
		t.Fatalf("persistReviewProgress apagou CorrectionInputs: %+v", run.ReviewProgress)
	}
	if run.ReviewProgress.Part != 2 || run.ReviewProgress.Total != 3 || run.ReviewProgress.Round != 1 {
		t.Fatalf("persistReviewProgress perdeu rodada/parte: %+v", run.ReviewProgress)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress == nil || !loaded.ReviewProgress.PostEvidence || !loaded.ReviewProgress.AwaitingEvidence ||
		len(loaded.ReviewProgress.Blockers) != 1 || loaded.ReviewProgress.Part != 2 || loaded.ReviewProgress.Total != 3 {
		t.Fatalf("flags não sobreviveram ao run.json: %+v", loaded.ReviewProgress)
	}
}

func TestReviewProgressLegacyPausedRunWithoutReviewPendingResumes(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
printf 'APROVADO\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-progress-legacy-resume", 10000, 2, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	run.Status = "paused"
	run.Stage = "review"
	run.stage("review").Status = "gated"
	run.stage("deliver").Status = "done"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	run.ReviewPending = nil
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewPending != nil || loaded.ReviewProgress == nil || loaded.ReviewProgress.PostEvidence || loaded.ReviewProgress.AwaitingEvidence {
		t.Fatalf("estado legado carregado inesperado: pending=%+v progress=%+v", loaded.ReviewPending, loaded.ReviewProgress)
	}
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err != nil {
		t.Fatalf("retomada legada: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 1 {
		t.Fatalf("review-count = %d; esperado 1", got)
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewPending != nil {
		t.Fatalf("retomada legada não deveria criar ReviewPending: %+v", after.ReviewPending)
	}
	if after.ReviewProgress == nil || after.ReviewProgress.Round != 1 || after.ReviewProgress.Step != ReviewStepReview ||
		after.ReviewProgress.PostEvidence || after.ReviewProgress.AwaitingEvidence {
		t.Fatalf("progresso final legado = %+v", after.ReviewProgress)
	}
	prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
	if !strings.Contains(prompt, "correction-round-1.md") {
		t.Fatalf("retomada legada não continuou na rodada 1:\n%s", prompt)
	}
}

func TestReviewPostEvidenceRunsAtMaxRoundAndPersistsFlagsAcrossResume(t *testing.T) {
	t.Parallel()
	reviewTail := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if [ "$n" -eq 1 ]; then
  exit 1
fi
printf 'APROVADO\n' > "$target"
`
	p, cfg, run, state := reviewResumeFixture(t, "run-post-evidence-max-round", 10000, 1, reviewTail, "")
	writeTestFile(t, filepath.Join(run.Worktree, "file.txt"), "novo\n")
	diff, err := p.snapshotDiff(run)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run.Status = "paused"
	run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview}
	run.ReviewPending = &ReviewPendingState{
		Blockers: []ReviewPendingBlocker{{ID: "b1", Text: "BLOCKING: file.txt: acesso externo", Status: ReviewBlockerStatusEvidenceRecorded, Missing: "rode setup"}},
		Evidence: []ReviewEvidenceRecord{{ID: "ev-1", BlockerIDs: []string{"b1"}, Author: "ana", RecordedAt: now, DiffHash: ReviewDiffHash(diff), Content: "dado", Bytes: 4}},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.PostEvidence || loaded.ReviewProgress.AwaitingEvidence {
		t.Fatalf("progresso legado inicial = %+v", loaded.ReviewProgress)
	}

	// Primeira passagem falha no engine depois de persistir PostEvidence=true.
	if err := runReviewLoopOnce(t, p, loaded, loaded.stage("review")); err == nil {
		t.Fatal("primeira passagem deveria falhar no engine")
	}
	pausedState, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pausedState.ReviewProgress == nil || pausedState.ReviewProgress.Round != 1 || !pausedState.ReviewProgress.PostEvidence {
		t.Fatalf("PostEvidence deveria estar persistido após falha: %+v", pausedState.ReviewProgress)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.evidence.resumed"); len(events) != 1 {
		t.Fatalf("review.evidence.resumed = %d; esperado 1: %+v", len(events), events)
	}

	// Retomada em round == max_review_rounds aprova sem incrementar round.
	if err := runReviewLoopOnce(t, p, pausedState, pausedState.stage("review")); err != nil {
		t.Fatalf("retomada pós-evidência no limite: %v", err)
	}
	if got := resetCounter(t, state, "review-count"); got != 2 {
		t.Fatalf("review-count = %d; esperado 2", got)
	}
	after, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ReviewProgress == nil || after.ReviewProgress.Round != 1 || after.ReviewProgress.PostEvidence || after.ReviewProgress.AwaitingEvidence {
		t.Fatalf("progresso final pós-evidência = %+v", after.ReviewProgress)
	}
	if after.ReviewPending == nil || len(after.ReviewPending.Blockers) != 0 || len(after.ReviewPending.Evidence) != 1 || !after.ReviewPending.Evidence[0].Applied {
		t.Fatalf("pendência final = %+v", after.ReviewPending)
	}
	if events := reviewEventsNamed(t, cfg, run.ID, "review.evidence.resumed"); len(events) != 1 {
		t.Fatalf("retomada não deveria repetir review.evidence.resumed: %d", len(events))
	}
	prompt := readReviewStateFile(t, state, "review-prompt-2.txt")
	if !strings.Contains(prompt, "EVIDENCIA ev-1") || !strings.Contains(prompt, "dado") {
		t.Fatalf("prompt da retomada sem evidência:\n%s", prompt)
	}
}
