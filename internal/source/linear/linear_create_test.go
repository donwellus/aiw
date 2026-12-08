package linear

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

func newCreateServer(t *testing.T, configure func(*linearServer)) (*linearServer, *httptest.Server) {
	t.Helper()
	collector := &linearServer{
		teams: []linearTeamFixture{{
			ID:       "team-1",
			Key:      "ENG",
			Name:     "Engenharia",
			Projects: []linearNamed{{ID: "proj-app", Name: "App"}},
			Labels:   []linearNamed{{ID: "label-aiw", Name: "aiw"}},
			Members:  []linearMember{{ID: "member-ana", Name: "Ana", DisplayName: "Ana", Email: "ana@example.com"}},
		}},
		createdIssue: linearIssueNode{
			ID:          "uuid-created",
			Identifier:  "ENG-123",
			Title:       "Tarefa criada",
			Description: "Corpo",
			URL:         "https://linear.app/eng/issue/ENG-123",
			CreatedAt:   time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			UpdatedAt:   time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC),
			State:       linearNamed{ID: "state-todo", Name: "Todo"},
			Labels:      []linearNamed{{ID: "label-aiw", Name: "aiw"}},
			Assignee:    &linearNamed{ID: "member-ana", Name: "Ana"},
		},
	}
	if configure != nil {
		configure(collector)
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	t.Cleanup(server.Close)
	return collector, server
}

func asStringSlice(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func assertInputKeys(t *testing.T, input map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(input))
	for key := range input {
		got = append(got, key)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("chaves do input = %v, esperado %v", got, want)
	}
}

func baseDraft() source.TaskDraft {
	return source.TaskDraft{
		Title:       "Nova feature",
		Description: "Contexto.",
		Acceptance:  []string{"Funciona."},
	}
}

func TestCapsCreate(t *testing.T) {
	_, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)
	caps := driver.Caps()
	if !caps.Create {
		t.Fatal("Caps().Create deveria ser true")
	}
	if !caps.Dependencies {
		t.Fatal("Caps().Dependencies deveria ser true")
	}
	if caps.Attachments {
		t.Fatalf("attachments deveria ser false: %+v", caps)
	}
	if !caps.Comments || !caps.Pagination || !caps.WriteBack {
		t.Fatalf("caps de leitura/write-back deveriam estar ativos: %+v", caps)
	}
}

func TestCreateTaskResolvesIDs(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Members = []linearMember{{ID: "member-ana", Name: "Ana", DisplayName: "ana", Email: "ANA@example.com"}}
		s.createdIssue.Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}, {ID: "label-backend", Name: "backend"}}
	})
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = "App"
	})
	draft := baseDraft()
	draft.Labels = []string{"aiw", "AIW", "backend"}
	draft.Assignee = "ana@example.com"

	if _, err := driver.CreateTask(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	if got := collector.count("query TeamCreateMeta"); got != 1 {
		t.Fatalf("TeamCreateMeta = %d, esperado 1", got)
	}
	if got := collector.countLabelCreates(); got != 1 {
		t.Fatalf("CreateIssueLabel = %d, esperado 1", got)
	}
	labelRequest, ok := collector.lastRequest("mutation CreateIssueLabel(")
	if !ok {
		t.Fatal("mutation CreateIssueLabel não registrada")
	}
	if labelRequest.Variables["teamId"] != "team-1" || labelRequest.Variables["name"] != "backend" {
		t.Fatalf("variáveis do label inesperadas: %+v", labelRequest.Variables)
	}
	input := collector.issueInput(t)
	if input["teamId"] != "team-1" {
		t.Fatalf("teamId = %v", input["teamId"])
	}
	if input["projectId"] != "proj-app" {
		t.Fatalf("projectId = %v", input["projectId"])
	}
	labelIDs := asStringSlice(input["labelIds"])
	if strings.Join(labelIDs, ",") != "label-aiw,label-backend" {
		t.Fatalf("labelIds = %v", labelIDs)
	}
	if input["assigneeId"] != "member-ana" {
		t.Fatalf("assigneeId = %v", input["assigneeId"])
	}
	if input["title"] != strings.TrimSpace(draft.Title) {
		t.Fatalf("title = %v", input["title"])
	}
	if input["description"] != source.RenderTaskBody(draft) {
		t.Fatalf("description = %v", input["description"])
	}
	if input["stateId"] != "state-todo" {
		t.Fatalf("stateId = %v, esperado state-todo", input["stateId"])
	}
	assertInputKeys(t, input, "teamId", "title", "description", "projectId", "labelIds", "assigneeId", "stateId")
}

func TestCreateTaskTeamCreateMetaQueryHasFirst(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)

	if _, err := driver.CreateTask(context.Background(), baseDraft()); err != nil {
		t.Fatal(err)
	}
	request, ok := collector.lastRequest("query TeamCreateMeta")
	if !ok {
		t.Fatal("query TeamCreateMeta não registrada")
	}
	// Exige first explícito >= 2 imediatamente antes do filtro por key/$team.
	pattern := regexp.MustCompile(`teams\(\s*first:\s*(?:[2-9]|[1-9][0-9]+)\s*,\s*filter:\s*\{key:\s*\{eq:\s*\$team\}\s*\}\s*\)`)
	if !pattern.MatchString(request.Query) {
		t.Fatalf("TeamCreateMeta sem teams(first >= 2) e filtro por $team:\n%s", request.Query)
	}
}

func TestCreateTaskProjectExactMatchPreferred(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.teams[0].Projects = []linearNamed{{ID: "proj-app", Name: "App"}, {ID: "proj-lower", Name: "app"}}
	})
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = "App"
	})
	if _, err := driver.CreateTask(context.Background(), baseDraft()); err != nil {
		t.Fatal(err)
	}
	input := collector.issueInput(t)
	if input["projectId"] != "proj-app" {
		t.Fatalf("projectId = %v, esperado proj-app", input["projectId"])
	}
}

func TestCreateTaskWithoutProjectAndAssignee(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = ""
	})
	// sc.Labels só é injetado por taskcreate.normalizeDraft; no driver direto
	// não entra, então o draft sem labels não resolve nenhum label.
	if _, err := driver.CreateTask(context.Background(), baseDraft()); err != nil {
		t.Fatal(err)
	}
	input := collector.issueInput(t)
	assertInputKeys(t, input, "teamId", "title", "description", "stateId")
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
}

func TestCreateTaskResolutionErrors(t *testing.T) {
	cases := []struct {
		name             string
		configure        func(*linearServer)
		mutate           func(*config.SourceConfig)
		draft            source.TaskDraft
		wantErr          string
		wantLabelCreates int
	}{
		{
			name:      "team inexistente",
			configure: func(s *linearServer) { s.teams = nil },
			draft:     baseDraft(),
			wantErr:   "time ENG não encontrado",
		},
		{
			name: "team ambíguo",
			configure: func(s *linearServer) {
				s.teams = append(s.teams, s.teams[0])
			},
			draft:   baseDraft(),
			wantErr: "time ENG ambíguo",
		},
		{
			name: "projeto inexistente",
			mutate: func(sc *config.SourceConfig) {
				sc.Project = "Mobile"
			},
			draft:   baseDraft(),
			wantErr: `projeto "Mobile" não encontrado`,
		},
		{
			name: "projeto ambíguo (fallback)",
			configure: func(s *linearServer) {
				s.teams[0].Projects = []linearNamed{{ID: "proj-app", Name: "App"}, {ID: "proj-lower", Name: "app"}}
			},
			mutate: func(sc *config.SourceConfig) {
				sc.Project = "APP"
			},
			draft:   baseDraft(),
			wantErr: `projeto "APP" ambíguo`,
		},
		{
			name: "projeto ambíguo (exato duplicado)",
			configure: func(s *linearServer) {
				s.teams[0].Projects = []linearNamed{{ID: "proj-app", Name: "App"}, {ID: "proj-app-2", Name: "App"}}
			},
			mutate: func(sc *config.SourceConfig) {
				sc.Project = "App"
			},
			draft:   baseDraft(),
			wantErr: `projeto "App" ambíguo`,
		},
		{
			name: "label ambíguo",
			configure: func(s *linearServer) {
				s.teams[0].Labels = []linearNamed{{ID: "label-aiw", Name: "aiw"}, {ID: "label-upper", Name: "AIW"}}
			},
			draft: func() source.TaskDraft {
				draft := baseDraft()
				draft.Labels = []string{"aiw"}
				return draft
			}(),
			wantErr: `label "aiw" ambíguo`,
		},
		{
			name: "falha ao criar label",
			configure: func(s *linearServer) {
				s.teams[0].Labels = nil
				s.labelCreateFails = true
			},
			draft: func() source.TaskDraft {
				draft := baseDraft()
				draft.Labels = []string{"aiw"}
				return draft
			}(),
			wantErr:          `erro ao criar label "aiw"`,
			wantLabelCreates: 1,
		},
		{
			name: "assignee inexistente",
			draft: func() source.TaskDraft {
				draft := baseDraft()
				draft.Assignee = "zzz"
				return draft
			}(),
			wantErr: `assignee "zzz" não encontrado`,
		},
		{
			name: "assignee ambíguo",
			configure: func(s *linearServer) {
				s.teams[0].Members = []linearMember{
					{ID: "member-ana-2", Name: "Ana", Email: "ana2@example.com"},
					{ID: "member-ana-3", Name: "Ana", Email: "ana3@example.com"},
				}
			},
			draft: func() source.TaskDraft {
				draft := baseDraft()
				draft.Assignee = "Ana"
				return draft
			}(),
			wantErr: `assignee "Ana" ambíguo`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, tc.configure)
			driver := newTestDriverWithConfig(t, server, tc.mutate)
			task, err := driver.CreateTask(context.Background(), tc.draft)
			if err == nil {
				t.Fatal("esperava erro")
			}
			if task != nil {
				t.Fatalf("task deveria ser nil: %+v", task)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %q, esperado conter %q", err.Error(), tc.wantErr)
			}
			if got := collector.countIssueCreates(); got != 0 {
				t.Fatalf("CreateIssue = %d, esperado 0", got)
			}
			if got := collector.countLabelCreates(); got != tc.wantLabelCreates {
				t.Fatalf("CreateIssueLabel = %d, esperado %d", got, tc.wantLabelCreates)
			}
		})
	}
}

func TestCreateTaskCreateIssueErrors(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*linearServer)
		wantErr   string
	}{
		{
			name:      "success=false",
			configure: func(s *linearServer) { s.issueCreateFails = true },
			wantErr:   "success=false",
		},
		{
			name:      "id vazio",
			configure: func(s *linearServer) { s.createdIssue.ID = "" },
			wantErr:   "sem id/identifier",
		},
		{
			name:      "identifier vazio",
			configure: func(s *linearServer) { s.createdIssue.Identifier = "" },
			wantErr:   "sem id/identifier",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, tc.configure)
			driver := newTestDriverWithConfig(t, server, nil)
			task, err := driver.CreateTask(context.Background(), baseDraft())
			if err == nil {
				t.Fatal("esperava erro")
			}
			if task != nil {
				t.Fatalf("task deveria ser nil: %+v", task)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %q, esperado conter %q", err.Error(), tc.wantErr)
			}
			if got := collector.countIssueCreates(); got != 1 {
				t.Fatalf("CreateIssue = %d, esperado 1", got)
			}
		})
	}
}

func TestCreateTaskRejectsEmptyTitleWithoutRequests(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)
	for _, title := range []string{"", "   "} {
		draft := baseDraft()
		draft.Title = title
		if _, err := driver.CreateTask(context.Background(), draft); err == nil || !strings.Contains(err.Error(), "título") {
			t.Fatalf("título %q: erro = %v", title, err)
		}
	}
	if requests := collector.snapshot(); len(requests) != 0 {
		t.Fatalf("requisições inesperadas: %+v", requests)
	}
}

func TestCreateTaskRejectsAttachments(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, nil)
	draft := baseDraft()
	draft.Attachments = []string{"/tmp/x.png"}
	if _, err := driver.CreateTask(context.Background(), draft); err == nil || !strings.Contains(err.Error(), "não suporta anexos") {
		t.Fatalf("erro = %v", err)
	}
	if requests := collector.snapshot(); len(requests) != 0 {
		t.Fatalf("requisições inesperadas: %+v", requests)
	}
}

func TestCreateTaskBodyHasNoDependencyBlock(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.issueNodes = []linearIssueNode{{
			ID:         "uuid-eng-70",
			Identifier: "ENG-70",
			Title:      "Dependência",
			State:      linearNamed{Name: "Todo"},
			StateType:  "unstarted",
		}}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := source.TaskDraft{
		Title:       "Fase 2",
		Description: "Contexto da fase.",
		Acceptance:  []string{"Funciona."},
		Pending:     []string{"repo"},
		DependsOn:   []string{"#ENG-70"},
	}
	if _, err := driver.CreateTask(context.Background(), draft); err != nil {
		t.Fatal(err)
	}
	input := collector.issueInput(t)
	body, _ := input["description"].(string)
	if body != source.RenderTaskBody(draft) {
		t.Fatalf("description inesperada:\n%s", body)
	}
	for _, want := range []string{"Contexto da fase.", "## Critérios de aceite", "- [ ] Funciona.", "## Campos pendentes"} {
		if !strings.Contains(body, want) {
			t.Fatalf("description sem %q:\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"aiw:depends-on", "## Dependências", "#ENG-70"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("description contém %q:\n%s", forbidden, body)
		}
	}
	if got := collector.count("mutation CreateIssueRelation("); got != 1 {
		t.Fatalf("CreateIssueRelation = %d, esperado 1", got)
	}
}

func TestCreateTaskTaskFields(t *testing.T) {
	createdAt := time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	url := "https://linear.app/eng/issue/ENG-123"
	_, server := newCreateServer(t, func(s *linearServer) {
		s.createdIssue = linearIssueNode{
			ID:          "uuid-123",
			Identifier:  "ENG-123",
			Title:       "Tarefa",
			Description: "Corpo remoto",
			URL:         url,
			CreatedAt:   createdAt,
			UpdatedAt:   updatedAt,
			State:       linearNamed{ID: "state-todo", Name: "Todo"},
			Labels:      []linearNamed{{ID: "label-aiw", Name: "aiw"}, {ID: "label-backend", Name: "backend"}},
			Assignee:    &linearNamed{ID: "member-ana", Name: "Ana"},
		}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := source.TaskDraft{
		Title:       "Tarefa",
		Description: "Descrição.",
		Acceptance:  []string{"Funciona."},
	}
	task, err := driver.CreateTask(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	body := source.RenderTaskBody(draft)
	if task.SchemaVersion != 1 || task.Source != "linear" {
		t.Fatalf("schema/source inesperados: %+v", task)
	}
	if task.ExternalID != "ENG-123" {
		t.Fatalf("ExternalID = %q", task.ExternalID)
	}
	if task.ProviderMeta["id"] != "uuid-123" || task.ProviderMeta["team"] != "ENG" || task.ProviderMeta["state"] != "Todo" {
		t.Fatalf("ProviderMeta = %+v", task.ProviderMeta)
	}
	if len(task.URLs) != 1 || task.URLs[0] != url {
		t.Fatalf("URLs = %v", task.URLs)
	}
	if task.Status != "Todo" {
		t.Fatalf("Status = %q", task.Status)
	}
	if !strings.HasSuffix(task.RepoHint, "app") {
		t.Fatalf("RepoHint = %q", task.RepoHint)
	}
	if strings.Join(task.Labels, ",") != "aiw,backend" {
		t.Fatalf("Labels = %v", task.Labels)
	}
	if task.Assignee != "Ana" {
		t.Fatalf("Assignee = %q", task.Assignee)
	}
	if len(task.Acceptance) != 1 || task.Acceptance[0] != "Funciona." {
		t.Fatalf("Acceptance = %v", task.Acceptance)
	}
	if !task.CreatedAt.Equal(createdAt) || !task.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("timestamps = %v/%v", task.CreatedAt, task.UpdatedAt)
	}
	if task.ContentHash != source.HashContent("Tarefa", body, draft.Acceptance) || task.ContentHash == "" {
		t.Fatalf("ContentHash = %q", task.ContentHash)
	}
	if task.Description != body {
		t.Fatalf("Description = %q", task.Description)
	}
	if task.Priority != "" || task.Attachments != nil || task.DependsOn != nil {
		t.Fatalf("campos fora de escopo preenchidos: %+v", task)
	}
}

func TestCreateTaskIncompleteResponseFallbacks(t *testing.T) {
	_, server := newCreateServer(t, func(s *linearServer) {
		s.createdIssue = linearIssueNode{ID: "uuid-999", Identifier: "ENG-999"}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := source.TaskDraft{
		Title:       "Tarefa pendente",
		Description: "Contexto.",
		Acceptance:  []string{"Funciona."},
		Labels:      []string{"aiw"},
		Assignee:    "ana@example.com",
	}
	before := time.Now().UTC()
	task, err := driver.CreateTask(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	body := source.RenderTaskBody(draft)
	if task.Title != "Tarefa pendente" {
		t.Fatalf("Title = %q", task.Title)
	}
	if task.Description != body {
		t.Fatalf("Description = %q", task.Description)
	}
	if len(task.Labels) != 1 || task.Labels[0] != "aiw" {
		t.Fatalf("Labels = %v", task.Labels)
	}
	if task.Assignee != "Ana" {
		t.Fatalf("Assignee = %q", task.Assignee)
	}
	if task.Status != "" {
		t.Fatalf("Status = %q, esperado vazio", task.Status)
	}
	if task.ProviderMeta["state"] != "" {
		t.Fatalf("ProviderMeta[state] = %q", task.ProviderMeta["state"])
	}
	if task.CreatedAt.IsZero() || task.CreatedAt.Before(before) || time.Since(task.CreatedAt) > time.Minute {
		t.Fatalf("CreatedAt = %v", task.CreatedAt)
	}
	if task.UpdatedAt.IsZero() || task.UpdatedAt.Before(before) || time.Since(task.UpdatedAt) > time.Minute {
		t.Fatalf("UpdatedAt = %v", task.UpdatedAt)
	}
}

func TestCreateTaskIgnoresPriority(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = ""
	})
	draft := baseDraft()
	draft.Priority = "urgent"
	task, err := driver.CreateTask(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	input := collector.issueInput(t)
	assertInputKeys(t, input, "teamId", "title", "description", "stateId")
	if task.Priority != "" {
		t.Fatalf("Priority = %q", task.Priority)
	}
}

func TestCreateTaskCachesTeamMeta(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = ""
	})
	draft := baseDraft()
	draft.Labels = []string{"backend"}
	for i := 0; i < 2; i++ {
		if _, err := driver.CreateTask(context.Background(), draft); err != nil {
			t.Fatal(err)
		}
	}
	if got := collector.count("query TeamCreateMeta"); got != 1 {
		t.Fatalf("TeamCreateMeta = %d, esperado 1", got)
	}
	if got := collector.count("query States"); got != 1 {
		t.Fatalf("query States = %d, esperado 1 (cache do stateID)", got)
	}
	if got := collector.countLabelCreates(); got != 1 {
		t.Fatalf("CreateIssueLabel = %d, esperado 1", got)
	}
	if got := collector.countIssueCreates(); got != 2 {
		t.Fatalf("CreateIssue = %d, esperado 2", got)
	}
}

func TestCreateTaskSendsFirstConfiguredState(t *testing.T) {
	cases := []struct {
		name        string
		states      []string
		wantStateID string
	}{
		{
			name:        "primeiro estado",
			states:      []string{"In Progress", "Todo"},
			wantStateID: "state-progress",
		},
		{
			name:        "normaliza espaços",
			states:      []string{" In Progress ", "Todo"},
			wantStateID: "state-progress",
		},
		{
			name:        "só o primeiro é validado",
			states:      []string{"In Progress", "Backlog"},
			wantStateID: "state-progress",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, nil)
			driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
				sc.States = tc.states
			})
			if _, err := driver.CreateTask(context.Background(), baseDraft()); err != nil {
				t.Fatal(err)
			}
			input := collector.issueInput(t)
			if input["stateId"] != tc.wantStateID {
				t.Fatalf("stateId = %v, esperado %q", input["stateId"], tc.wantStateID)
			}
			if got := collector.count("query States"); got != 1 {
				t.Fatalf("query States = %d, esperado 1", got)
			}
			if got := collector.countIssueCreates(); got != 1 {
				t.Fatalf("CreateIssue = %d, esperado 1", got)
			}
			if got := collector.countLabelCreates(); got != 0 {
				t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
			}
		})
	}
}

func TestCreateTaskWithoutStatesOmitsStateID(t *testing.T) {
	cases := []struct {
		name   string
		states []string
	}{
		{name: "nil", states: nil},
		{name: "slice vazio", states: []string{}},
		{name: "só espaços", states: []string{"", "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, nil)
			driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
				sc.States = tc.states
			})
			if _, err := driver.CreateTask(context.Background(), baseDraft()); err != nil {
				t.Fatal(err)
			}
			input := collector.issueInput(t)
			if _, ok := input["stateId"]; ok {
				t.Fatalf("input não deveria conter stateId: %+v", input)
			}
			assertInputKeys(t, input, "teamId", "title", "description")
			if got := collector.count("query States"); got != 0 {
				t.Fatalf("query States = %d, esperado 0", got)
			}
			if got := collector.countIssueCreates(); got != 1 {
				t.Fatalf("CreateIssue = %d, esperado 1", got)
			}
			if got := collector.countLabelCreates(); got != 0 {
				t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
			}
		})
	}
}

func TestCreateTaskUnknownConfiguredStateFailsBeforeLabels(t *testing.T) {
	collector, server := newCreateServer(t, nil)
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.States = []string{"Backlog"}
	})
	draft := baseDraft()
	draft.Labels = []string{"backend"}

	task, err := driver.CreateTask(context.Background(), draft)
	if err == nil {
		t.Fatal("esperava erro")
	}
	if task != nil {
		t.Fatalf("task deveria ser nil: %+v", task)
	}
	if !strings.Contains(err.Error(), `estado "Backlog" não encontrado no time ENG`) {
		t.Fatalf("erro = %q", err.Error())
	}
	if got := collector.count("query States"); got != 1 {
		t.Fatalf("query States = %d, esperado 1", got)
	}
	if got := collector.count("query TeamCreateMeta"); got != 1 {
		t.Fatalf("TeamCreateMeta = %d, esperado 1", got)
	}
	if got := collector.countIssueCreates(); got != 0 {
		t.Fatalf("CreateIssue = %d, esperado 0", got)
	}
	if got := collector.countLabelCreates(); got != 0 {
		t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
	}
}

func TestCreateTaskStateIsCollectedByList(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.createdIssue.State = linearNamed{ID: "state-progress", Name: "In Progress"}
		s.issueNodes = []linearIssueNode{{
			ID:         "uuid-created",
			Identifier: "ENG-123",
			Title:      "Tarefa criada",
			URL:        "https://linear.app/eng/issue/ENG-123",
			UpdatedAt:  time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC),
			State:      linearNamed{ID: "state-progress", Name: "In Progress"},
			Labels:     []linearNamed{{ID: "label-aiw", Name: "aiw"}},
		}}
		s.applyIssueFilter = true
	})
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.States = []string{"In Progress", "Todo"}
	})

	task, err := driver.CreateTask(context.Background(), baseDraft())
	if err != nil {
		t.Fatal(err)
	}
	if got := collector.issueInput(t)["stateId"]; got != "state-progress" {
		t.Fatalf("stateId = %v, esperado state-progress", got)
	}
	if task.Status != "In Progress" || task.ProviderMeta["state"] != "In Progress" {
		t.Fatalf("Status/ProviderMeta[state] = %q/%q, esperado In Progress", task.Status, task.ProviderMeta["state"])
	}

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].ID != "ENG-123" || refs[0].ProviderID != "uuid-created" {
		t.Fatalf("refs inesperados: %+v", refs)
	}
}

func TestCreateTaskWithDependencies(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.issueNodes = []linearIssueNode{
			dependencyNode("uuid-eng-70", "ENG-70", "Todo", "unstarted"),
			dependencyNode("uuid-eng-71", "ENG-71", "Todo", "unstarted"),
		}
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := baseDraft()
	draft.DependsOn = []string{"#ENG-70", "ENG-71", "eng-70"}

	task, err := driver.CreateTask(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	if task.DependsOn != nil {
		t.Fatalf("DependsOn do retorno deveria ser nil: %v", task.DependsOn)
	}
	inputs := collector.relationCreateInputsSnapshot()
	if len(inputs) != 2 {
		t.Fatalf("CreateIssueRelation = %d, esperado 2", len(inputs))
	}
	wantBlockers := []string{"uuid-eng-70", "uuid-eng-71"}
	for index, input := range inputs {
		if input["issueId"] != wantBlockers[index] {
			t.Fatalf("input[%d].issueId = %v, esperado %q", index, input["issueId"], wantBlockers[index])
		}
		if input["relatedIssueId"] != "uuid-created" {
			t.Fatalf("input[%d].relatedIssueId = %v", index, input["relatedIssueId"])
		}
		if input["type"] != "blocks" {
			t.Fatalf("input[%d].type = %v", index, input["type"])
		}
	}
	body, _ := collector.issueInput(t)["description"].(string)
	for _, forbidden := range []string{"aiw:depends-on", "## Dependências", "#ENG-70"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("description contém %q:\n%s", forbidden, body)
		}
	}
}

func TestCreateTaskDependencyValidationFailsBeforeIssueCreate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*linearServer)
		deps    []string
		wantErr []string
	}{
		{
			name:    "dependência inexistente",
			deps:    []string{"ENG-404"},
			wantErr: []string{"ENG-404", "não encontrada ou sem acesso"},
		},
		{
			name: "erro de permissão no lookup",
			mutate: func(s *linearServer) {
				s.issueLookupErrors = map[string]string{"ENG-500": "permissão negada"}
			},
			deps:    []string{"ENG-500"},
			wantErr: []string{"ENG-500", "não encontrada ou sem acesso", "permissão negada"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newCreateServer(t, func(s *linearServer) {
				s.issueNodes = []linearIssueNode{dependencyNode("uuid-eng-70", "ENG-70", "Todo", "unstarted")}
				if tc.mutate != nil {
					tc.mutate(s)
				}
			})
			driver := newTestDriverWithConfig(t, server, nil)
			draft := baseDraft()
			draft.DependsOn = tc.deps
			task, err := driver.CreateTask(context.Background(), draft)
			if err == nil {
				t.Fatal("esperava erro")
			}
			if task != nil {
				t.Fatalf("task deveria ser nil: %+v", task)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("erro = %q, esperado conter %q", err.Error(), want)
				}
			}
			if got := collector.countIssueCreates(); got != 0 {
				t.Fatalf("CreateIssue = %d, esperado 0", got)
			}
			if got := collector.countRelationCreates(); got != 0 {
				t.Fatalf("CreateIssueRelation = %d, esperado 0", got)
			}
			if got := collector.count("query TeamCreateMeta"); got != 0 {
				t.Fatalf("TeamCreateMeta = %d, esperado 0", got)
			}
			if got := collector.countLabelCreates(); got != 0 {
				t.Fatalf("CreateIssueLabel = %d, esperado 0", got)
			}
		})
	}
}

func TestCreateTaskRelationFailureRollsBack(t *testing.T) {
	collector, server := newCreateServer(t, func(s *linearServer) {
		s.issueNodes = []linearIssueNode{
			dependencyNode("uuid-eng-70", "ENG-70", "Todo", "unstarted"),
			dependencyNode("uuid-eng-71", "ENG-71", "Todo", "unstarted"),
		}
		s.relationCreateFailAt = 2
	})
	driver := newTestDriverWithConfig(t, server, nil)
	draft := baseDraft()
	draft.DependsOn = []string{"ENG-70", "ENG-71"}

	task, err := driver.CreateTask(context.Background(), draft)
	if err == nil {
		t.Fatal("esperava erro")
	}
	if task != nil {
		t.Fatalf("task deveria ser nil: %+v", task)
	}
	for _, want := range []string{"ENG-123", "ENG-71", "falha ao criar relação"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro = %q, esperado conter %q", err.Error(), want)
		}
	}
	if got := collector.countIssueCreates(); got != 1 {
		t.Fatalf("CreateIssue = %d, esperado 1", got)
	}
	if got := collector.countRelationCreates(); got != 2 {
		t.Fatalf("CreateIssueRelation = %d, esperado 2", got)
	}
	ids := collector.relationDeleteIDsSnapshot()
	if len(ids) != 1 || ids[0] != "rel-created-1" {
		t.Fatalf("DeleteIssueRelation = %v, esperado [rel-created-1]", ids)
	}
	if got := collector.count("mutation DeleteIssue("); got != 0 {
		t.Fatalf("issue criada não deveria ser apagada: %d", got)
	}
}
