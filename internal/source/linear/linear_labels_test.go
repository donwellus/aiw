package linear

import (
	"context"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/source"
)

func TestDriverImplementsLabeler(t *testing.T) {
	_, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)
	if _, ok := any(driver).(source.Labeler); !ok {
		t.Fatal("Driver deveria implementar source.Labeler")
	}
}

func TestAddLabelsSendsAddedLabelIdsOnly(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw-hold", Name: "AIW:HOLD"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.AddLabels(context.Background(), testLinearRef(), []string{" aiw:hold "}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
	input := collector.lastLabelUpdateInput(t)
	assertInputKeys(t, input, "addedLabelIds")
	if got := asStringSlice(input["addedLabelIds"]); len(got) != 1 || got[0] != "label-aiw-hold" {
		t.Fatalf("addedLabelIds = %v", got)
	}
}

func TestAddLabelsReusesWorkspaceLabel(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}}
		s.workspaceLabels = []linearNamed{{ID: "label-workspace-hold", Name: "AIW:HOLD"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.AddLabels(context.Background(), testLinearRef(), []string{"aiw:hold"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
	input := collector.lastLabelUpdateInput(t)
	assertInputKeys(t, input, "addedLabelIds")
	if got := asStringSlice(input["addedLabelIds"]); len(got) != 1 || got[0] != "label-workspace-hold" {
		t.Fatalf("addedLabelIds = %v", got)
	}
}

func TestAddLabelsCreatesMissingLabelAndCaches(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	ctx := context.Background()

	if err := driver.AddLabels(ctx, testLinearRef(), []string{"aiw:hold"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 1 {
		t.Fatalf("CreateIssueLabel = %d, esperado 1", got)
	}
	labelRequest, ok := collector.lastRequest("mutation CreateIssueLabel(")
	if !ok {
		t.Fatal("mutation CreateIssueLabel não registrada")
	}
	if labelRequest.Variables["teamId"] != "team-1" || labelRequest.Variables["name"] != "aiw:hold" {
		t.Fatalf("variáveis do label inesperadas: %+v", labelRequest.Variables)
	}
	input := collector.lastLabelUpdateInput(t)
	if got := asStringSlice(input["addedLabelIds"]); len(got) != 1 || got[0] != "label-aiw:hold" {
		t.Fatalf("addedLabelIds = %v", got)
	}

	if err := driver.AddLabels(ctx, testLinearRef(), []string{"AIW:HOLD"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 1 {
		t.Fatalf("CreateIssueLabel após cache = %d, esperado 1", got)
	}
	if got := collector.count("mutation AddIssueLabels"); got != 2 {
		t.Fatalf("AddIssueLabels = %d, esperado 2", got)
	}
}

func TestAddLabelsDeduplicatesNamesAndIsIdempotent(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw-hold", Name: "aiw:hold"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.AddLabels(context.Background(), testLinearRef(), []string{"aiw:hold", " AIW:HOLD "}); err != nil {
		t.Fatal(err)
	}
	input := collector.lastLabelUpdateInput(t)
	if got := asStringSlice(input["addedLabelIds"]); len(got) != 1 || got[0] != "label-aiw-hold" {
		t.Fatalf("addedLabelIds = %v", got)
	}
}

func TestAddLabelsNoEffectiveLabels(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.AddLabels(context.Background(), testLinearRef(), []string{"", "   "}); err != nil {
		t.Fatal(err)
	}
	if requests := collector.snapshot(); len(requests) != 0 {
		t.Fatalf("requisições inesperadas: %+v", requests)
	}
}

func TestRemoveLabelsSendsRemovedLabelIdsOnly(t *testing.T) {
	cases := []struct {
		name      string
		team      []linearNamed
		workspace []linearNamed
		wantID    string
	}{
		{
			name:   "label do time",
			team:   []linearNamed{{ID: "label-aiw-hold", Name: "AIW:HOLD"}},
			wantID: "label-aiw-hold",
		},
		{
			name:      "label do workspace",
			team:      []linearNamed{{ID: "label-aiw", Name: "aiw"}},
			workspace: []linearNamed{{ID: "label-workspace-hold", Name: "Aiw:Hold"}},
			wantID:    "label-workspace-hold",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, func(s *linearServer) {
				s.teams[0].Labels = tc.team
				s.workspaceLabels = tc.workspace
			})
			driver := newTestDriverWithConfig(t, server, nil)

			if err := driver.RemoveLabels(context.Background(), testLinearRef(), []string{" aiw:hold "}); err != nil {
				t.Fatal(err)
			}
			if got := collector.countLabelCreates(); got != 0 {
				t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
			}
			input := collector.lastLabelUpdateInput(t)
			assertInputKeys(t, input, "removedLabelIds")
			if got := asStringSlice(input["removedLabelIds"]); len(got) != 1 || got[0] != tc.wantID {
				t.Fatalf("removedLabelIds = %v", got)
			}
		})
	}
}

func TestRemoveLabelsIgnoresMissingLabel(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.RemoveLabels(context.Background(), testLinearRef(), []string{"inexistente"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
	if got := collector.count("mutation AddIssueLabels") + collector.count("mutation RemoveIssueLabels"); got != 0 {
		t.Fatalf("issueUpdate de labels = %d, esperado 0", got)
	}
}

func TestRemoveLabelsDeduplicatesAndIsIdempotent(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw-hold", Name: "aiw:hold"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)

	if err := driver.RemoveLabels(context.Background(), testLinearRef(), []string{"aiw:hold", " AIW:HOLD "}); err != nil {
		t.Fatal(err)
	}
	input := collector.lastLabelUpdateInput(t)
	if got := asStringSlice(input["removedLabelIds"]); len(got) != 1 || got[0] != "label-aiw-hold" {
		t.Fatalf("removedLabelIds = %v", got)
	}
}

func TestLabelUpdateErrors(t *testing.T) {
	t.Run("success=false", func(t *testing.T) {
		collector, server := newCreateServer(t, func(s *linearServer) {
			s.teams[0].Labels = []linearNamed{{ID: "label-aiw-hold", Name: "aiw:hold"}}
			s.labelUpdateFails = true
		})
		driver := newTestDriverWithConfig(t, server, nil)
		err := driver.AddLabels(context.Background(), testLinearRef(), []string{"aiw:hold"})
		if err == nil || !strings.Contains(err.Error(), "issueUpdate") || !strings.Contains(err.Error(), "success=false") {
			t.Fatalf("erro = %v", err)
		}
		if got := collector.count("mutation AddIssueLabels"); got != 1 {
			t.Fatalf("AddIssueLabels = %d, esperado 1", got)
		}
	})

	t.Run("erro GraphQL", func(t *testing.T) {
		collector, server := newCreateServer(t, func(s *linearServer) {
			s.teams[0].Labels = []linearNamed{{ID: "label-aiw-hold", Name: "aiw:hold"}}
			s.labelUpdateError = "permissão negada"
		})
		driver := newTestDriverWithConfig(t, server, nil)
		err := driver.RemoveLabels(context.Background(), testLinearRef(), []string{"aiw:hold"})
		if err == nil || !strings.Contains(err.Error(), "permissão negada") {
			t.Fatalf("erro = %v", err)
		}
		if got := collector.count("mutation RemoveIssueLabels"); got != 1 {
			t.Fatalf("RemoveIssueLabels = %d, esperado 1", got)
		}
	})
}

func TestCreateTaskReusesWorkspaceLabel(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}}
		s.workspaceLabels = []linearNamed{{ID: "label-workspace-hold", Name: "AIW:HOLD"}}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := baseDraft()
	draft.Labels = []string{"aiw:hold"}

	if _, err := driver.CreateTask(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
	input := collector.issueInput(t)
	if got := asStringSlice(input["labelIds"]); len(got) != 1 || got[0] != "label-workspace-hold" {
		t.Fatalf("labelIds = %v", got)
	}
}
