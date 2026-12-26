package cli

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestStatusRowsStackFieldsAndOptionalColumns(t *testing.T) {
	run := &pipeline.RunState{
		ID:               "run-child",
		Task:             source.Task{Source: "folder", ExternalID: "B", DependsOn: []string{"A"}},
		BaseBranch:       "aiw/parent-A",
		StackParent:      &pipeline.StackParentState{TaskID: "A", RunID: "run-parent"},
		Status:           "blocked",
		Stage:            "intake",
		StackSyncPending: true,
	}
	records := []state.TaskRecord{{
		Source:        "folder",
		ID:            "B",
		Title:         "Filho",
		Status:        "blocked",
		RunID:         run.ID,
		BlockedBy:     []string{"A"},
		BlockedReason: "aguardando aprovação do PR de #A (reviewDecision=REVIEW_REQUIRED)",
	}}
	rows := statusRowsFromTasks(records, map[string]*pipeline.RunState{run.ID: run})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.BaseBranch != "aiw/parent-A" || !strings.Contains(row.StackParent, "A") || !strings.Contains(row.StackParent, "run-parent") {
		t.Fatalf("row = %+v", row)
	}
	if row.BlockedReason != "aguardando aprovação do PR de #A (reviewDecision=REVIEW_REQUIRED)" {
		t.Fatalf("BlockedReason preservado = %q", row.BlockedReason)
	}
	if got := statusErrorText(row); got != "" {
		t.Fatalf("statusErrorText(blocked) = %q, esperado vazio", got)
	}
	var wide strings.Builder
	renderStatusTable(&wide, rows, 220)
	text := wide.String()
	if !strings.Contains(text, "BASE") || !strings.Contains(text, "PAI") || !strings.Contains(text, "aiw/parent-A") {
		t.Fatalf("tabela sem colunas BASE/PAI:\n%s", text)
	}
	if strings.Contains(text, "ERRO") || strings.Contains(text, "reviewDecision=REVIEW_REQUIRED") {
		t.Fatalf("motivo de bloqueio apareceu em ERRO:\n%s", text)
	}
	if !strings.Contains(text, "DEPS") || !strings.Contains(text, "A") {
		t.Fatalf("tabela sem coluna DEPS com dependência:\n%s", text)
	}
	var noStack strings.Builder
	renderStatusTable(&noStack, []statusRow{{ID: "C", Status: "paused", Stage: "-", Title: "Sem pilha"}}, 220)
	if strings.Contains(noStack.String(), "BASE") || strings.Contains(noStack.String(), "PAI") {
		t.Fatalf("colunas opcionais apareceram sem valor:\n%s", noStack.String())
	}
}

func TestStatusDetailShowsBaseAndParent(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:               "run-stack-detail",
		Task:             source.Task{Source: "folder", ExternalID: "child-1", Title: "Filho"},
		Source:           "folder",
		Repo:             root,
		Branch:           "aiw/child",
		BaseBranch:       "aiw/parent",
		Status:           "paused",
		Stage:            "deliver",
		StackParent:      &pipeline.StackParentState{TaskID: "parent-1", RunID: "run-parent-detail"},
		StackSyncPending: true,
		Gates:            map[string]string{},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "status", run.ID)
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	for _, want := range []string{"base:     aiw/parent", "pai:      parent-1 (run run-parent-detail)", "stack_sync_pending: true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("saída sem %q:\n%s", want, out)
		}
	}
}

func TestStatusDetailWithoutParentShowsBaseDash(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-nostack-detail",
		Task:   source.Task{Source: "folder", ExternalID: "plain", Title: "Simples"},
		Source: "folder",
		Repo:   root,
		Branch: "aiw/plain",
		Status: "paused",
		Stage:  "implement",
		Gates:  map[string]string{},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "status", run.ID)
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if !strings.Contains(out, "base:     -") || strings.Contains(out, "pai:") {
		t.Fatalf("saída inesperada:\n%s", out)
	}
}
