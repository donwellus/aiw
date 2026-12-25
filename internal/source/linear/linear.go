package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

var checklistPattern = regexp.MustCompile(`(?m)^\s*[-*]\s+\[[ xX]\]\s+(.+)$`)

const issueFields = `id identifier title description url createdAt updatedAt state { name type } labels { nodes { name } } assignee { name } comments { nodes { body createdAt user { name } } } inverseRelations(first: 250) { nodes { id type issue { identifier } } }`

const defaultIssuePageSize = 100

const createdIssueFields = `id identifier title description url createdAt updatedAt state { name type } labels { nodes { name } } assignee { name }`

const dependencyIssueFields = `id identifier state { name type } inverseRelations(first: 250) { nodes { id type issue { identifier } } }`

const dependencyIssueQuery = `query IssueDependency($id: String!) { issue(id: $id) { ` + dependencyIssueFields + ` } }`

const createIssueRelationMutation = `mutation CreateIssueRelation($input: IssueRelationCreateInput!) {
  issueRelationCreate(input: $input) {
    success
    issueRelation { id }
  }
}`

const deleteIssueRelationMutation = `mutation DeleteIssueRelation($id: String!) {
  issueRelationDelete(id: $id) { success }
}`

const teamCreateMetaQuery = `query TeamCreateMeta($team: String!) {
  teams(first: 2, filter: {key: {eq: $team}}) {
    nodes {
      id
      key
      name
      projects(first: 250) { nodes { id name } }
      labels(first: 250) { nodes { id name } }
      members(first: 250) { nodes { id name displayName email } }
    }
  }
}`

const createLabelMutation = `mutation CreateIssueLabel($teamId: String!, $name: String!) {
  issueLabelCreate(input: {teamId: $teamId, name: $name}) {
    success
    issueLabel { id name }
  }
}`

const workspaceLabelsQuery = `query WorkspaceLabels($after: String) {
  issueLabels(first: 250, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { id name team { id } }
  }
}`

const addIssueLabelsMutation = `mutation AddIssueLabels($id: String!, $input: IssueUpdateInput!) {
  issueUpdate(id: $id, input: $input) { success }
}`

const removeIssueLabelsMutation = `mutation RemoveIssueLabels($id: String!, $input: IssueUpdateInput!) {
  issueUpdate(id: $id, input: $input) { success }
}`

const createIssueMutation = `mutation CreateIssue($input: IssueCreateInput!) {
  issueCreate(input: $input) {
    success
    issue { ` + createdIssueFields + ` }
  }
}`

type Driver struct {
	name     string
	cfg      config.SourceConfig
	team     string
	project  string
	assignee string
	repoPath string
	endpoint string
	apiKey   string
	http     *http.Client
	pageSize int

	mu                    sync.Mutex
	stateIDs              map[string]string
	teamMeta              *teamMeta
	labelIDs              map[string]string
	workspaceLabels       []namedNode
	workspaceLabelsLoaded bool
}

type namedNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type memberNode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
}

type teamMeta struct {
	ID       string
	Projects []namedNode
	Labels   []namedNode
	Members  []memberNode
}

type issueRelation struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Issue struct {
		Identifier string `json:"identifier"`
	} `json:"issue"`
}

type issue struct {
	ID          string    `json:"id"`
	Identifier  string    `json:"identifier"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	URL         string    `json:"url"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	State       struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Assignee *struct {
		Name string `json:"name"`
	} `json:"assignee"`
	Comments struct {
		Nodes []struct {
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"createdAt"`
			User      *struct {
				Name string `json:"name"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"comments"`
	InverseRelations struct {
		Nodes []issueRelation `json:"nodes"`
	} `json:"inverseRelations"`
}

func New(name, root string, cfg config.SourceConfig) (*Driver, error) {
	team := strings.TrimSpace(cfg.Team)
	if team == "" {
		return nil, errors.New("fonte linear sem team configurado")
	}
	keyEnv := cfg.APIKeyEnv
	if keyEnv == "" {
		keyEnv = "LINEAR_API_KEY"
	}
	apiKey := strings.TrimSpace(os.Getenv(keyEnv))
	if apiKey == "" {
		return nil, fmt.Errorf("variável %s não definida para a fonte linear", keyEnv)
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://api.linear.app/graphql"
	}
	if cfg.Limit == 0 {
		cfg.Limit = 100
	}
	if cfg.RunningState == "" {
		cfg.RunningState = "In Progress"
	}
	if cfg.DoneState == "" {
		cfg.DoneState = "Done"
	}
	if cfg.FailedState == "" {
		cfg.FailedState = "Todo"
	}
	if cfg.PendingState == "" {
		cfg.PendingState = "Todo"
	}
	repoPath := ""
	if cfg.RepoPath != "" {
		if filepath.IsAbs(cfg.RepoPath) {
			repoPath = filepath.Clean(cfg.RepoPath)
		} else {
			repoPath = filepath.Join(root, cfg.RepoPath)
		}
	}
	return &Driver{
		name:     name,
		cfg:      cfg,
		team:     team,
		project:  strings.TrimSpace(cfg.Project),
		assignee: strings.TrimSpace(cfg.Assignee),
		repoPath: repoPath,
		endpoint: endpoint,
		apiKey:   apiKey,
		http:     &http.Client{Timeout: 30 * time.Second},
		pageSize: defaultIssuePageSize,
		stateIDs: map[string]string{},
		labelIDs: map[string]string{},
	}, nil
}

func (d *Driver) Name() string { return d.name }

// StateMapping devolve o mapeamento efetivo configurado para a fonte. Os
// defaults de New já foram aplicados ao cfg guardado no driver.
func (d *Driver) StateMapping() source.StateMapping {
	return source.StateMapping{
		Running:  strings.TrimSpace(d.cfg.RunningState),
		Done:     strings.TrimSpace(d.cfg.DoneState),
		Failed:   strings.TrimSpace(d.cfg.FailedState),
		Pending:  strings.TrimSpace(d.cfg.PendingState),
		Canceled: strings.TrimSpace(d.cfg.CanceledState),
	}
}

var _ source.TaskCreator = (*Driver)(nil)
var _ source.CanceledWriter = (*Driver)(nil)
var _ source.IssueCloser = (*Driver)(nil)
var _ source.StateMapper = (*Driver)(nil)
var _ source.DependencyEditor = (*Driver)(nil)
var _ source.DependencyLocator = (*Driver)(nil)
var _ source.Labeler = (*Driver)(nil)

func (d *Driver) Caps() source.Caps {
	return source.Caps{Comments: true, Pagination: true, WriteBack: true, Create: true, Dependencies: true}
}

func (d *Driver) CreateTask(ctx context.Context, draft source.TaskDraft) (*source.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(draft.Title)
	if title == "" {
		return nil, errors.New("título da issue é obrigatório")
	}
	if len(draft.Attachments) > 0 {
		return nil, errors.New("fonte linear não suporta anexos")
	}
	deps, err := d.resolveDependencies(ctx, draft.DependsOn)
	if err != nil {
		return nil, err
	}
	body := source.RenderTaskBody(draft)

	meta, err := d.resolveTeamMeta(ctx)
	if err != nil {
		return nil, err
	}
	projectID, err := d.resolveProject(meta)
	if err != nil {
		return nil, err
	}
	assignee, err := d.resolveAssignee(meta, draft.Assignee)
	if err != nil {
		return nil, err
	}
	// Cria a issue já no primeiro tasks.states para que o List a colete no
	// próximo ciclo; sem states, mantém o estado inicial do time.
	initialStateID := ""
	if states := normalizeNames(d.cfg.States); len(states) > 0 {
		initialStateID, err = d.stateID(ctx, states[0])
		if err != nil {
			return nil, err
		}
	}
	requested := normalizeNames(draft.Labels)
	labelIDs, err := d.resolveLabelIDs(ctx, meta, requested)
	if err != nil {
		return nil, err
	}

	input := map[string]any{
		"teamId":      meta.ID,
		"title":       title,
		"description": body,
	}
	if projectID != "" {
		input["projectId"] = projectID
	}
	if len(labelIDs) > 0 {
		input["labelIds"] = labelIDs
	}
	if assignee != nil && strings.TrimSpace(assignee.ID) != "" {
		input["assigneeId"] = assignee.ID
	}
	if initialStateID != "" {
		input["stateId"] = initialStateID
	}

	var data struct {
		IssueCreate struct {
			Success bool  `json:"success"`
			Issue   issue `json:"issue"`
		} `json:"issueCreate"`
	}
	if err := d.graphql(ctx, createIssueMutation, map[string]any{"input": input}, &data); err != nil {
		return nil, err
	}
	if !data.IssueCreate.Success {
		return nil, errors.New("linear: issueCreate retornou success=false")
	}
	created := data.IssueCreate.Issue
	if strings.TrimSpace(created.ID) == "" || strings.TrimSpace(created.Identifier) == "" {
		return nil, errors.New("linear: issueCreate sem id/identifier")
	}

	relationIDs := make([]string, 0, len(deps))
	for _, dep := range deps {
		relationID, err := d.createIssueRelation(ctx, dep.ID, created.ID)
		if err != nil {
			d.rollbackIssueRelations(ctx, relationIDs)
			return nil, fmt.Errorf("linear: issue %s criada, mas falha ao criar relação de dependência %s: %w", created.Identifier, dep.Identifier, err)
		}
		relationIDs = append(relationIDs, relationID)
	}

	labels := make([]string, 0, len(created.Labels.Nodes))
	for _, node := range created.Labels.Nodes {
		if name := strings.TrimSpace(node.Name); name != "" {
			labels = append(labels, name)
		}
	}
	if len(labels) == 0 && len(requested) > 0 {
		labels = append([]string(nil), requested...)
	}

	assigneeName := ""
	if created.Assignee != nil {
		assigneeName = strings.TrimSpace(created.Assignee.Name)
	}
	if assigneeName == "" && assignee != nil {
		assigneeName = canonicalMemberName(*assignee)
	}

	taskTitle := strings.TrimSpace(created.Title)
	if taskTitle == "" {
		taskTitle = title
	}
	now := time.Now().UTC()
	createdAt := created.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := created.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	return &source.Task{
		SchemaVersion: 1,
		Source:        d.name,
		ExternalID:    created.Identifier,
		Title:         taskTitle,
		Description:   body,
		Acceptance:    draft.Acceptance,
		Labels:        labels,
		Assignee:      assigneeName,
		Status:        created.State.Name,
		URLs:          []string{created.URL},
		RepoHint:      d.repoPath,
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
		ContentHash:   source.HashContent(title, body, draft.Acceptance),
		ProviderMeta: map[string]string{
			"id":    created.ID,
			"team":  d.team,
			"state": created.State.Name,
		},
	}, nil
}

func (d *Driver) cachedTeamMeta() *teamMeta {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.teamMeta == nil {
		return nil
	}
	copied := *d.teamMeta
	copied.Projects = append([]namedNode(nil), d.teamMeta.Projects...)
	copied.Labels = append([]namedNode(nil), d.teamMeta.Labels...)
	copied.Members = append([]memberNode(nil), d.teamMeta.Members...)
	return &copied
}

func (d *Driver) storeTeamMeta(meta *teamMeta) {
	d.mu.Lock()
	d.teamMeta = meta
	d.mu.Unlock()
}

func (d *Driver) cachedLabelID(name string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	d.mu.Lock()
	defer d.mu.Unlock()
	id, ok := d.labelIDs[key]
	return id, ok
}

func (d *Driver) rememberLabel(name, id string) {
	key := strings.ToLower(strings.TrimSpace(name))
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.labelIDs == nil {
		d.labelIDs = map[string]string{}
	}
	d.labelIDs[key] = id
	if d.teamMeta == nil {
		return
	}
	for _, node := range d.teamMeta.Labels {
		if strings.EqualFold(strings.TrimSpace(node.Name), strings.TrimSpace(name)) {
			return
		}
	}
	d.teamMeta.Labels = append(d.teamMeta.Labels, namedNode{ID: id, Name: name})
}

func (d *Driver) resolveTeamMeta(ctx context.Context) (*teamMeta, error) {
	if meta := d.cachedTeamMeta(); meta != nil {
		return meta, nil
	}
	var data struct {
		Teams struct {
			Nodes []struct {
				ID       string `json:"id"`
				Key      string `json:"key"`
				Name     string `json:"name"`
				Projects struct {
					Nodes []namedNode `json:"nodes"`
				} `json:"projects"`
				Labels struct {
					Nodes []namedNode `json:"nodes"`
				} `json:"labels"`
				Members struct {
					Nodes []memberNode `json:"nodes"`
				} `json:"members"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	if err := d.graphql(ctx, teamCreateMetaQuery, map[string]any{"team": d.team}, &data); err != nil {
		return nil, err
	}
	if len(data.Teams.Nodes) == 0 {
		return nil, fmt.Errorf("time %s não encontrado no Linear", d.team)
	}
	if len(data.Teams.Nodes) > 1 {
		return nil, fmt.Errorf("time %s ambíguo no Linear", d.team)
	}
	node := data.Teams.Nodes[0]
	if strings.TrimSpace(node.ID) == "" {
		return nil, fmt.Errorf("time %s não encontrado no Linear", d.team)
	}
	meta := &teamMeta{
		ID:       node.ID,
		Projects: node.Projects.Nodes,
		Labels:   node.Labels.Nodes,
		Members:  node.Members.Nodes,
	}
	d.storeTeamMeta(meta)
	return meta, nil
}

func filterNamed(nodes []namedNode, match func(name string) bool) []namedNode {
	matches := make([]namedNode, 0)
	for _, node := range nodes {
		if match(node.Name) {
			matches = append(matches, node)
		}
	}
	return matches
}

func (d *Driver) resolveProject(meta *teamMeta) (string, error) {
	wanted := strings.TrimSpace(d.project)
	if wanted == "" {
		return "", nil
	}
	matches := filterNamed(meta.Projects, func(name string) bool {
		return strings.TrimSpace(name) == wanted
	})
	if len(matches) == 0 {
		matches = filterNamed(meta.Projects, func(name string) bool {
			return strings.EqualFold(strings.TrimSpace(name), wanted)
		})
	}
	switch {
	case len(matches) == 0:
		return "", fmt.Errorf("projeto %q não encontrado no time %s", wanted, d.team)
	case len(matches) > 1:
		return "", fmt.Errorf("projeto %q ambíguo no time %s", wanted, d.team)
	}
	return matches[0].ID, nil
}

func (d *Driver) resolveAssignee(meta *teamMeta, wanted string) (*memberNode, error) {
	wanted = strings.TrimSpace(wanted)
	if wanted == "" {
		return nil, nil
	}
	matches := make([]memberNode, 0)
	for _, member := range meta.Members {
		if strings.EqualFold(strings.TrimSpace(member.Email), wanted) {
			matches = append(matches, member)
		}
	}
	if len(matches) == 0 {
		seen := make(map[string]bool, len(meta.Members))
		for _, member := range meta.Members {
			nameMatch := strings.EqualFold(strings.TrimSpace(member.Name), wanted)
			displayMatch := strings.EqualFold(strings.TrimSpace(member.DisplayName), wanted)
			if !nameMatch && !displayMatch {
				continue
			}
			key := member.ID
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(member.Name) + "\x00" + strings.TrimSpace(member.DisplayName) + "\x00" + strings.TrimSpace(member.Email))
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			matches = append(matches, member)
		}
	}
	switch {
	case len(matches) == 0:
		return nil, fmt.Errorf("assignee %q não encontrado no time %s", wanted, d.team)
	case len(matches) > 1:
		return nil, fmt.Errorf("assignee %q ambíguo no time %s", wanted, d.team)
	}
	member := matches[0]
	return &member, nil
}

func canonicalMemberName(member memberNode) string {
	if name := strings.TrimSpace(member.Name); name != "" {
		return name
	}
	if name := strings.TrimSpace(member.DisplayName); name != "" {
		return name
	}
	return strings.TrimSpace(member.Email)
}

func normalizeNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	result := make([]string, 0, len(names))
	for _, name := range names {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		result = append(result, trimmed)
	}
	return result
}

func (d *Driver) resolveExistingLabelID(ctx context.Context, meta *teamMeta, name string) (string, bool, error) {
	if id, ok := d.cachedLabelID(name); ok && strings.TrimSpace(id) != "" {
		return id, true, nil
	}
	matches := filterNamed(meta.Labels, func(candidate string) bool {
		return strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(name))
	})
	if len(matches) > 1 {
		return "", false, fmt.Errorf("label %q ambíguo no time %s", name, d.team)
	}
	if len(matches) == 1 && strings.TrimSpace(matches[0].ID) != "" {
		d.rememberLabel(matches[0].Name, matches[0].ID)
		return matches[0].ID, true, nil
	}

	if err := d.ensureWorkspaceLabels(ctx); err != nil {
		return "", false, err
	}
	d.mu.Lock()
	workspace := append([]namedNode(nil), d.workspaceLabels...)
	d.mu.Unlock()
	matches = filterNamed(workspace, func(candidate string) bool {
		return strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(name))
	})
	if len(matches) > 1 {
		return "", false, fmt.Errorf("label %q ambíguo no workspace do Linear", name)
	}
	if len(matches) == 1 && strings.TrimSpace(matches[0].ID) != "" {
		d.rememberLabel(matches[0].Name, matches[0].ID)
		return matches[0].ID, true, nil
	}
	return "", false, nil
}

func (d *Driver) ensureWorkspaceLabels(ctx context.Context) error {
	d.mu.Lock()
	if d.workspaceLabelsLoaded {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	workspace := make([]namedNode, 0)
	seenCursors := map[string]bool{}
	after := ""
	const maxPages = 1000
	for page := 0; page < maxPages; page++ {
		variables := map[string]any{}
		if after != "" {
			variables["after"] = after
		}
		var data struct {
			IssueLabels struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					Team *struct {
						ID string `json:"id"`
					} `json:"team"`
				} `json:"nodes"`
			} `json:"issueLabels"`
		}
		if err := d.graphql(ctx, workspaceLabelsQuery, variables, &data); err != nil {
			return err
		}
		for _, node := range data.IssueLabels.Nodes {
			if node.Team != nil && strings.TrimSpace(node.Team.ID) != "" {
				continue
			}
			if strings.TrimSpace(node.ID) == "" {
				continue
			}
			workspace = append(workspace, namedNode{ID: node.ID, Name: node.Name})
		}
		if !data.IssueLabels.PageInfo.HasNextPage {
			break
		}
		next := strings.TrimSpace(data.IssueLabels.PageInfo.EndCursor)
		if next == "" || next == after || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		after = next
	}

	d.mu.Lock()
	if !d.workspaceLabelsLoaded {
		d.workspaceLabels = workspace
		d.workspaceLabelsLoaded = true
	}
	d.mu.Unlock()
	return nil
}

func (d *Driver) resolveLabelIDs(ctx context.Context, meta *teamMeta, requested []string) ([]string, error) {
	ids := make([]string, 0, len(requested))
	seenIDs := make(map[string]bool, len(requested))
	appendID := func(id string) {
		if strings.TrimSpace(id) == "" || seenIDs[id] {
			return
		}
		seenIDs[id] = true
		ids = append(ids, id)
	}
	for _, name := range normalizeNames(requested) {
		id, found, err := d.resolveExistingLabelID(ctx, meta, name)
		if err != nil {
			return nil, err
		}
		if found {
			appendID(id)
			continue
		}
		id, err = d.createLabel(ctx, meta.ID, name)
		if err != nil {
			return nil, err
		}
		d.rememberLabel(name, id)
		appendID(id)
	}
	return ids, nil
}

func (d *Driver) AddLabels(ctx context.Context, ref source.Ref, labels []string) error {
	names := normalizeNames(labels)
	if len(names) == 0 {
		return nil
	}
	meta, err := d.resolveTeamMeta(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(names))
	seenIDs := make(map[string]bool, len(names))
	for _, name := range names {
		id, found, err := d.resolveExistingLabelID(ctx, meta, name)
		if err != nil {
			return err
		}
		if !found {
			id, err = d.createLabel(ctx, meta.ID, name)
			if err != nil {
				return err
			}
			d.rememberLabel(name, id)
		}
		if strings.TrimSpace(id) == "" || seenIDs[id] {
			continue
		}
		seenIDs[id] = true
		ids = append(ids, id)
	}
	return d.updateIssueLabels(ctx, ref, "addedLabelIds", ids)
}

func (d *Driver) RemoveLabels(ctx context.Context, ref source.Ref, labels []string) error {
	names := normalizeNames(labels)
	if len(names) == 0 {
		return nil
	}
	meta, err := d.resolveTeamMeta(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(names))
	seenIDs := make(map[string]bool, len(names))
	for _, name := range names {
		id, found, err := d.resolveExistingLabelID(ctx, meta, name)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if strings.TrimSpace(id) == "" || seenIDs[id] {
			continue
		}
		seenIDs[id] = true
		ids = append(ids, id)
	}
	return d.updateIssueLabels(ctx, ref, "removedLabelIds", ids)
}

func (d *Driver) updateIssueLabels(ctx context.Context, ref source.Ref, field string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	id, err := d.issueID(ctx, ref)
	if err != nil {
		return err
	}
	mutation := addIssueLabelsMutation
	if field == "removedLabelIds" {
		mutation = removeIssueLabelsMutation
	}
	var data struct {
		IssueUpdate struct {
			Success bool `json:"success"`
		} `json:"issueUpdate"`
	}
	if err := d.graphql(ctx, mutation, map[string]any{
		"id":    id,
		"input": map[string]any{field: ids},
	}, &data); err != nil {
		return err
	}
	if !data.IssueUpdate.Success {
		return errors.New("linear: issueUpdate retornou success=false")
	}
	return nil
}

func (d *Driver) createLabel(ctx context.Context, teamID, name string) (string, error) {
	var data struct {
		IssueLabelCreate struct {
			Success    bool `json:"success"`
			IssueLabel struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"issueLabel"`
		} `json:"issueLabelCreate"`
	}
	if err := d.graphql(ctx, createLabelMutation, map[string]any{"teamId": teamID, "name": name}, &data); err != nil {
		return "", fmt.Errorf("erro ao criar label %q no time %s: %w", name, d.team, err)
	}
	if !data.IssueLabelCreate.Success || strings.TrimSpace(data.IssueLabelCreate.IssueLabel.ID) == "" {
		return "", fmt.Errorf("erro ao criar label %q no time %s", name, d.team)
	}
	return data.IssueLabelCreate.IssueLabel.ID, nil
}

func assigneeGraphQLFilter(value string) map[string]any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	if strings.EqualFold(value, "me") {
		return map[string]any{
			"isMe": map[string]any{"eq": true},
		}
	}
	if strings.Contains(value, "@") {
		return map[string]any{
			"email": map[string]any{"eq": value},
		}
	}
	return map[string]any{
		"id": map[string]any{"eq": value},
	}
}

func (d *Driver) graphqlIssueFilter(f source.Filter) map[string]any {
	gqlFilter := map[string]any{
		"team": map[string]any{
			"key": map[string]any{"eq": d.team},
		},
	}
	if d.project != "" {
		gqlFilter["project"] = map[string]any{
			"name": map[string]any{"eq": d.project},
		}
	}
	if assignee := assigneeGraphQLFilter(d.assignee); assignee != nil {
		gqlFilter["assignee"] = assignee
	}

	if states := normalizeNames(d.cfg.States); len(states) > 0 {
		conditions := make([]any, 0, len(states))
		for _, state := range states {
			conditions = append(conditions, map[string]any{
				"name": map[string]any{"eqIgnoreCase": state},
			})
		}
		gqlFilter["state"] = map[string]any{"or": conditions}
	}

	and := make([]any, 0, len(f.Labels)+len(f.ExcludeLabels)+1)
	if state := strings.TrimSpace(f.State); state != "" {
		and = append(and, map[string]any{
			"state": map[string]any{
				"name": map[string]any{"eqIgnoreCase": state},
			},
		})
	}
	for _, label := range normalizeNames(f.Labels) {
		and = append(and, map[string]any{
			"labels": map[string]any{
				"some": map[string]any{
					"name": map[string]any{"eqIgnoreCase": label},
				},
			},
		})
	}
	for _, label := range normalizeNames(f.ExcludeLabels) {
		and = append(and, map[string]any{
			"labels": map[string]any{
				"every": map[string]any{
					"name": map[string]any{"neqIgnoreCase": label},
				},
			},
		})
	}
	if len(and) > 0 {
		gqlFilter["and"] = and
	}
	return gqlFilter
}

func (d *Driver) issuePageSize() int {
	if d.pageSize <= 0 {
		return defaultIssuePageSize
	}
	return d.pageSize
}

func (d *Driver) List(ctx context.Context, filter source.Filter) ([]source.Ref, error) {
	limit := d.cfg.Limit
	if filter.Limit > 0 && filter.Limit < limit {
		limit = filter.Limit
	}
	if limit > 250 {
		limit = 250
	}
	for _, label := range d.cfg.Labels {
		if !source.HasLabel(filter.Labels, label) {
			filter.Labels = append(filter.Labels, label)
		}
	}
	for _, label := range d.cfg.ExcludeLabels {
		if !source.HasLabel(filter.ExcludeLabels, label) {
			filter.ExcludeLabels = append(filter.ExcludeLabels, label)
		}
	}

	query := fmt.Sprintf(`query Issues($first: Int!, $after: String, $filter: IssueFilter!) { issues(first: $first, after: $after, orderBy: updatedAt, filter: $filter) { pageInfo { hasNextPage endCursor } nodes { %s } } }`, issueFields)
	gqlFilter := d.graphqlIssueFilter(filter)
	pageSize := d.issuePageSize()

	refs := make([]source.Ref, 0, limit)
	seenCursors := map[string]bool{}
	after := ""

	for len(refs) < limit {
		first := pageSize
		if remaining := limit - len(refs); remaining < first {
			first = remaining
		}
		variables := map[string]any{
			"first":  first,
			"filter": gqlFilter,
		}
		if after != "" {
			variables["after"] = after
		}

		var data struct {
			Issues struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []issue `json:"nodes"`
			} `json:"issues"`
		}
		if err := d.graphql(ctx, query, variables, &data); err != nil {
			return nil, err
		}

		for _, item := range data.Issues.Nodes {
			if len(refs) >= limit {
				break
			}
			task := d.taskFromIssue(item, d.name)
			if !source.MatchFilter(task, filter) {
				continue
			}
			if len(d.cfg.States) > 0 && !matchesState(task.Status, d.cfg.States) {
				continue
			}
			refs = append(refs, source.Ref{
				Source:     d.name,
				ID:         item.Identifier,
				ProviderID: item.ID,
				URL:        item.URL,
				UpdatedAt:  item.UpdatedAt,
			})
		}

		if len(refs) >= limit || !data.Issues.PageInfo.HasNextPage {
			break
		}
		next := strings.TrimSpace(data.Issues.PageInfo.EndCursor)
		if next == "" || next == after || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		after = next
	}
	return refs, nil
}

func (d *Driver) Fetch(ctx context.Context, ref source.Ref) (*source.Task, error) {
	id := ref.ProviderID
	if id == "" {
		task, err := d.fetchByIdentifier(ctx, ref.ID)
		if err != nil {
			return nil, err
		}
		return task, nil
	}
	var data struct {
		Issue issue `json:"issue"`
	}
	query := fmt.Sprintf(`query Issue($id: String!) { issue(id: $id) { %s } }`, issueFields)
	if err := d.graphql(ctx, query, map[string]any{"id": id}, &data); err != nil {
		return nil, err
	}
	if data.Issue.ID == "" {
		return nil, fmt.Errorf("issue linear %s não encontrada", ref.ID)
	}
	task := d.taskFromIssue(data.Issue, d.name)
	raw, _ := json.Marshal(data.Issue)
	task.Raw = raw
	return task, nil
}

func (d *Driver) fetchByIdentifier(ctx context.Context, identifier string) (*source.Task, error) {
	parts := strings.SplitN(identifier, "-", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("identificador linear inválido: %q", identifier)
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("identificador linear inválido: %q", identifier)
	}
	query := fmt.Sprintf(`query IssueByNumber($team: String!, $number: Float!) { issues(first: 1, filter: {team: {key: {eq: $team}}, number: {eq: $number}}) { nodes { %s } } }`, issueFields)
	var data struct {
		Issues struct {
			Nodes []issue `json:"nodes"`
		} `json:"issues"`
	}
	if err := d.graphql(ctx, query, map[string]any{"team": parts[0], "number": number}, &data); err != nil {
		return nil, err
	}
	if len(data.Issues.Nodes) == 0 {
		return nil, fmt.Errorf("issue linear %s não encontrada", identifier)
	}
	task := d.taskFromIssue(data.Issues.Nodes[0], d.name)
	raw, _ := json.Marshal(data.Issues.Nodes[0])
	task.Raw = raw
	return task, nil
}

func (d *Driver) taskFromIssue(item issue, sourceName string) *source.Task {
	labels := make([]string, 0, len(item.Labels.Nodes))
	for _, label := range item.Labels.Nodes {
		labels = append(labels, label.Name)
	}
	assignee := ""
	if item.Assignee != nil {
		assignee = item.Assignee.Name
	}
	comments := make([]source.Comment, 0, len(item.Comments.Nodes))
	var commentText strings.Builder
	for _, entry := range item.Comments.Nodes {
		author := ""
		if entry.User != nil {
			author = entry.User.Name
		}
		comments = append(comments, source.Comment{Author: author, Body: entry.Body, CreatedAt: entry.CreatedAt})
		commentText.WriteString(entry.Body)
		commentText.WriteString("\n")
	}
	acceptance := checklistItems(item.Description)
	hash := source.HashContent(item.Title, item.Description+"\n"+commentText.String(), acceptance)
	rawDeps := make([]string, 0, len(item.InverseRelations.Nodes))
	for _, relation := range item.InverseRelations.Nodes {
		if !strings.EqualFold(strings.TrimSpace(relation.Type), "blocks") {
			continue
		}
		if id := strings.TrimSpace(relation.Issue.Identifier); id != "" {
			rawDeps = append(rawDeps, id)
		}
	}
	var dependsOn []string
	if normalized := source.NormalizeDependencies(rawDeps); len(normalized) > 0 {
		seen := make(map[string]bool, len(normalized))
		deps := make([]string, 0, len(normalized))
		for _, dep := range normalized {
			key := strings.ToUpper(dep)
			if seen[key] {
				continue
			}
			seen[key] = true
			deps = append(deps, dep)
		}
		dependsOn = deps
	}
	return &source.Task{
		SchemaVersion: 1,
		Source:        sourceName,
		ExternalID:    item.Identifier,
		Title:         item.Title,
		Description:   item.Description,
		Acceptance:    acceptance,
		DependsOn:     dependsOn,
		Labels:        labels,
		Assignee:      assignee,
		Status:        item.State.Name,
		Comments:      comments,
		URLs:          []string{item.URL},
		RepoHint:      d.repoPath,
		CreatedAt:     item.CreatedAt,
		UpdatedAt:     item.UpdatedAt,
		ContentHash:   hash,
		ProviderMeta: map[string]string{
			"id":    item.ID,
			"team":  d.team,
			"state": item.State.Name,
		},
	}
}

func normalizeDependencyID(value string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#"))
}

func (d *Driver) lookupDependencyIssue(ctx context.Context, id string) (issue, error) {
	var data struct {
		Issue issue `json:"issue"`
	}
	if err := d.graphql(ctx, dependencyIssueQuery, map[string]any{"id": id}, &data); err != nil {
		return issue{}, err
	}
	return data.Issue, nil
}

func (d *Driver) doneStateName() string {
	if name := strings.TrimSpace(d.cfg.DoneState); name != "" {
		return name
	}
	return "Done"
}

func (d *Driver) dependencyLocation(item issue) string {
	stateType := strings.ToLower(strings.TrimSpace(item.State.Type))
	switch stateType {
	case "canceled":
		return "blocked"
	case "completed":
		return "done"
	}
	if strings.EqualFold(strings.TrimSpace(item.State.Name), d.doneStateName()) {
		return "done"
	}
	return "blocked"
}

func (d *Driver) LocateDependency(ctx context.Context, id string) (source.DependencyLocation, error) {
	id = normalizeDependencyID(id)
	if id == "" {
		return source.DependencyLocation{}, nil
	}
	item, err := d.lookupDependencyIssue(ctx, id)
	if err != nil {
		return source.DependencyLocation{}, err
	}
	if strings.TrimSpace(item.ID) == "" {
		return source.DependencyLocation{}, nil
	}
	return source.DependencyLocation{Exists: true, Location: d.dependencyLocation(item)}, nil
}

type resolvedDependency struct {
	Requested  string
	ID         string
	Identifier string
}

// resolveDependencies normaliza, consulta e valida todas as dependências
// desejadas antes de qualquer mutação. O identifier canônico e o UUID
// retornados pelo Linear são a fonte de verdade para comparação e mutação.
func (d *Driver) resolveDependencies(ctx context.Context, deps []string) ([]resolvedDependency, error) {
	deps = source.NormalizeDependencies(deps)
	seen := make(map[string]bool, len(deps))
	resolved := make([]resolvedDependency, 0, len(deps))
	for _, value := range deps {
		requested := normalizeDependencyID(value)
		if requested == "" {
			continue
		}
		key := strings.ToUpper(requested)
		if seen[key] {
			continue
		}
		seen[key] = true
		item, err := d.lookupDependencyIssue(ctx, requested)
		if err != nil {
			return nil, fmt.Errorf("dependência linear %s não encontrada ou sem acesso: %w", requested, err)
		}
		if strings.TrimSpace(item.ID) == "" {
			return nil, fmt.Errorf("dependência linear %s não encontrada ou sem acesso", requested)
		}
		identifier := strings.TrimSpace(item.Identifier)
		if identifier == "" {
			identifier = requested
		}
		resolved = append(resolved, resolvedDependency{Requested: requested, ID: item.ID, Identifier: identifier})
	}
	canonical := make(map[string]bool, len(resolved))
	result := make([]resolvedDependency, 0, len(resolved))
	for _, dep := range resolved {
		key := strings.ToUpper(strings.TrimSpace(dep.Identifier))
		if canonical[key] {
			continue
		}
		canonical[key] = true
		result = append(result, dep)
	}
	return result, nil
}

func (d *Driver) createIssueRelation(ctx context.Context, blockerID, targetID string) (string, error) {
	input := map[string]any{
		"issueId":        blockerID,
		"relatedIssueId": targetID,
		"type":           "blocks",
	}
	var data struct {
		IssueRelationCreate struct {
			Success       bool `json:"success"`
			IssueRelation struct {
				ID string `json:"id"`
			} `json:"issueRelation"`
		} `json:"issueRelationCreate"`
	}
	if err := d.graphql(ctx, createIssueRelationMutation, map[string]any{"input": input}, &data); err != nil {
		return "", err
	}
	if !data.IssueRelationCreate.Success {
		return "", errors.New("linear: issueRelationCreate retornou success=false")
	}
	if strings.TrimSpace(data.IssueRelationCreate.IssueRelation.ID) == "" {
		return "", errors.New("linear: issueRelationCreate sem id da relação")
	}
	return data.IssueRelationCreate.IssueRelation.ID, nil
}

func (d *Driver) deleteIssueRelation(ctx context.Context, relationID string) error {
	var data struct {
		IssueRelationDelete struct {
			Success bool `json:"success"`
		} `json:"issueRelationDelete"`
	}
	if err := d.graphql(ctx, deleteIssueRelationMutation, map[string]any{"id": relationID}, &data); err != nil {
		return err
	}
	if !data.IssueRelationDelete.Success {
		return errors.New("linear: issueRelationDelete retornou success=false")
	}
	return nil
}

func (d *Driver) rollbackIssueRelations(ctx context.Context, relationIDs []string) {
	for _, relationID := range relationIDs {
		_ = d.deleteIssueRelation(ctx, relationID)
	}
}

func (d *Driver) SetDependencies(ctx context.Context, ref source.Ref, deps []string) error {
	displayID := normalizeDependencyID(ref.ID)
	if displayID == "" {
		displayID = normalizeDependencyID(ref.ProviderID)
	}
	targetID := normalizeDependencyID(ref.ProviderID)
	if targetID == "" {
		targetID = displayID
	}
	if targetID == "" {
		return fmt.Errorf("issue linear %s não encontrada", displayID)
	}
	target, err := d.lookupDependencyIssue(ctx, targetID)
	if err != nil {
		return fmt.Errorf("issue linear %s não encontrada: %w", displayID, err)
	}
	if strings.TrimSpace(target.ID) == "" {
		return fmt.Errorf("issue linear %s não encontrada", displayID)
	}

	deps = source.NormalizeDependencies(deps)
	selfKeys := make(map[string]bool, 4)
	for _, value := range []string{target.Identifier, target.ID, ref.ID, ref.ProviderID} {
		if key := strings.ToUpper(normalizeDependencyID(value)); key != "" {
			selfKeys[key] = true
		}
	}
	for _, value := range deps {
		if key := strings.ToUpper(normalizeDependencyID(value)); key != "" && selfKeys[key] {
			return errors.New("uma issue não pode depender de si mesma")
		}
	}

	resolved, err := d.resolveDependencies(ctx, deps)
	if err != nil {
		return err
	}

	type currentRelation struct {
		ID         string
		Identifier string
		Key        string
	}
	current := make([]currentRelation, 0, len(target.InverseRelations.Nodes))
	currentKeys := make(map[string]bool, len(target.InverseRelations.Nodes))
	for _, relation := range target.InverseRelations.Nodes {
		if !strings.EqualFold(strings.TrimSpace(relation.Type), "blocks") {
			continue
		}
		identifier := strings.TrimSpace(relation.Issue.Identifier)
		key := strings.ToUpper(identifier)
		current = append(current, currentRelation{ID: relation.ID, Identifier: identifier, Key: key})
		currentKeys[key] = true
	}

	desiredKeys := make(map[string]bool, len(resolved))
	for _, dep := range resolved {
		desiredKeys[strings.ToUpper(strings.TrimSpace(dep.Identifier))] = true
	}

	for _, dep := range resolved {
		if currentKeys[strings.ToUpper(strings.TrimSpace(dep.Identifier))] {
			continue
		}
		if _, err := d.createIssueRelation(ctx, dep.ID, target.ID); err != nil {
			return fmt.Errorf("linear: falha ao criar relação de dependência %s: %w", dep.Identifier, err)
		}
	}
	for _, relation := range current {
		if desiredKeys[relation.Key] {
			continue
		}
		if err := d.deleteIssueRelation(ctx, relation.ID); err != nil {
			return fmt.Errorf("linear: falha ao remover relação de dependência %s: %w", relation.Identifier, err)
		}
	}
	return nil
}

func checklistItems(body string) []string {
	matches := checklistPattern.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	items := make([]string, 0, len(matches))
	for _, match := range matches {
		item := strings.TrimSpace(match[1])
		if item != "" {
			items = append(items, item)
		}
	}
	return items
}

func matchesState(state string, allowed []string) bool {
	for _, item := range allowed {
		if strings.EqualFold(strings.TrimSpace(state), strings.TrimSpace(item)) {
			return true
		}
	}
	return false
}

func (d *Driver) MarkRunning(ctx context.Context, ref source.Ref, runID string) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	return d.updateState(ctx, ref, d.cfg.RunningState)
}

func (d *Driver) MarkDone(ctx context.Context, ref source.Ref, result source.RunResult) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	if err := d.updateState(ctx, ref, d.cfg.DoneState); err != nil {
		return err
	}
	if d.cfg.CommentEnabled() {
		body := fmt.Sprintf("aiw: run `%s` concluída.\n\n- branch: `%s`\n- custo: US$ %.4f", result.RunID, result.Branch, result.CostUSD)
		if result.PRURL != "" {
			body += "\n- PR: " + result.PRURL
		}
		return d.Comment(ctx, ref, body)
	}
	return nil
}

func (d *Driver) MarkFailed(ctx context.Context, ref source.Ref, runErr error) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	if !isNoneState(d.cfg.FailedState) {
		if err := d.updateState(ctx, ref, d.cfg.FailedState); err != nil {
			return err
		}
	}
	if d.cfg.CommentEnabled() {
		message := "erro desconhecido"
		if runErr != nil {
			message = runErr.Error()
		}
		return d.Comment(ctx, ref, "aiw: run falhou.\n\n```\n"+truncate(message, 2000)+"\n```")
	}
	return nil
}

func (d *Driver) MarkPending(ctx context.Context, ref source.Ref) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	return d.updateState(ctx, ref, d.cfg.PendingState)
}

// MarkCanceled move a issue para canceled_state. Sem o campo configurado,
// mantém o comportamento legado de devolver a tarefa a pending_state.
func (d *Driver) MarkCanceled(ctx context.Context, ref source.Ref) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	state := strings.TrimSpace(d.cfg.CanceledState)
	if state == "" {
		return d.MarkPending(ctx, ref)
	}
	if err := d.updateState(ctx, ref, state); err != nil {
		return err
	}
	if d.cfg.CommentEnabled() {
		return d.Comment(ctx, ref, "aiw: run cancelada.")
	}
	return nil
}

// CloseIssue implementa source.IssueCloser: exige canceled_state, move a issue
// e comenta o motivo independentemente de comment.
func (d *Driver) CloseIssue(ctx context.Context, ref source.Ref, reason string) error {
	if !d.cfg.WriteBackEnabled() {
		return errors.New("write-back desabilitado na fonte linear")
	}
	state := strings.TrimSpace(d.cfg.CanceledState)
	if state == "" {
		return errors.New("fonte linear sem canceled_state para fechar issue; configure tasks.canceled_state")
	}
	if err := d.updateState(ctx, ref, state); err != nil {
		return err
	}
	return d.Comment(ctx, ref, "aiw: issue fechada: "+strings.TrimSpace(reason))
}

func (d *Driver) Release(ctx context.Context, ref source.Ref) error {
	return d.MarkPending(ctx, ref)
}

func (d *Driver) Comment(ctx context.Context, ref source.Ref, body string) error {
	id, err := d.issueID(ctx, ref)
	if err != nil {
		return err
	}
	query := `mutation AddComment($issueId: String!, $body: String!) { commentCreate(input: {issueId: $issueId, body: $body}) { success } }`
	var data struct {
		CommentCreate struct {
			Success bool `json:"success"`
		} `json:"commentCreate"`
	}
	return d.graphql(ctx, query, map[string]any{"issueId": id, "body": body}, &data)
}

func (d *Driver) Check(ctx context.Context) error {
	query := `query Check($team: String!) { viewer { id name } teams(filter: {key: {eq: $team}}) { nodes { id key name } } }`
	var data struct {
		Viewer struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"viewer"`
		Teams struct {
			Nodes []struct {
				ID  string `json:"id"`
				Key string `json:"key"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	if err := d.graphql(ctx, query, map[string]any{"team": d.team}, &data); err != nil {
		return err
	}
	if len(data.Teams.Nodes) == 0 {
		return fmt.Errorf("time %s não encontrado no Linear", d.team)
	}
	return nil
}

func (d *Driver) updateState(ctx context.Context, ref source.Ref, stateName string) error {
	if strings.TrimSpace(stateName) == "" {
		return nil
	}
	id, err := d.issueID(ctx, ref)
	if err != nil {
		return err
	}
	stateID, err := d.stateID(ctx, stateName)
	if err != nil {
		return err
	}
	query := `mutation UpdateIssue($id: String!, $stateId: String!) { issueUpdate(id: $id, input: {stateId: $stateId}) { success } }`
	var data struct {
		IssueUpdate struct {
			Success bool `json:"success"`
		} `json:"issueUpdate"`
	}
	return d.graphql(ctx, query, map[string]any{"id": id, "stateId": stateID}, &data)
}

func (d *Driver) issueID(ctx context.Context, ref source.Ref) (string, error) {
	if ref.ProviderID != "" {
		return ref.ProviderID, nil
	}
	task, err := d.Fetch(ctx, ref)
	if err != nil {
		return "", err
	}
	id := task.ProviderMeta["id"]
	if id == "" {
		return "", fmt.Errorf("issue linear %s sem id", ref.ID)
	}
	return id, nil
}

func (d *Driver) stateID(ctx context.Context, name string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	d.mu.Lock()
	if id, ok := d.stateIDs[key]; ok {
		d.mu.Unlock()
		return id, nil
	}
	d.mu.Unlock()

	query := `query States($team: String!) { workflowStates(filter: {team: {key: {eq: $team}}}) { nodes { id name } } }`
	var data struct {
		WorkflowStates struct {
			Nodes []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"workflowStates"`
	}
	if err := d.graphql(ctx, query, map[string]any{"team": d.team}, &data); err != nil {
		return "", err
	}
	d.mu.Lock()
	for _, node := range data.WorkflowStates.Nodes {
		d.stateIDs[strings.ToLower(node.Name)] = node.ID
	}
	id, ok := d.stateIDs[key]
	d.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("estado %q não encontrado no time %s", name, d.team)
	}
	return id, nil
}

func (d *Driver) graphql(ctx context.Context, query string, variables map[string]any, target any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", d.apiKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := d.http.Do(request)
	if err != nil {
		return fmt.Errorf("linear: %w", err)
	}
	defer response.Body.Close()
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				UserPresentableMessage string `json:"userPresentableMessage"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("linear: resposta inválida: %w", err)
	}
	if len(envelope.Errors) > 0 {
		messages := make([]string, 0, len(envelope.Errors))
		for _, item := range envelope.Errors {
			message := item.Message
			presentable := strings.TrimSpace(item.Extensions.UserPresentableMessage)
			switch {
			case presentable == "":
				// Mantém o formato anterior quando não há extensão.
				messages = append(messages, message)
			case strings.TrimSpace(message) == "":
				messages = append(messages, presentable)
			case strings.Contains(message, presentable):
				// Cobre igualdade e o caso em que o texto já está embutido.
				messages = append(messages, message)
			default:
				messages = append(messages, fmt.Sprintf("%s (%s)", message, presentable))
			}
		}
		return fmt.Errorf("linear: %s", strings.Join(messages, "; "))
	}
	if response.StatusCode >= 300 {
		return fmt.Errorf("linear: status %d", response.StatusCode)
	}
	if target != nil && len(envelope.Data) > 0 {
		if err := json.Unmarshal(envelope.Data, target); err != nil {
			return fmt.Errorf("linear: parseando dados: %w", err)
		}
	}
	return nil
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "...(truncado)"
}

// isNoneState reconhece o sentinela "none" (case-insensitive) usado apenas em
// failed_state para desligar a transição de estado.
func isNoneState(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "none")
}
