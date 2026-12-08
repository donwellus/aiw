package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/config"
	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/source"
)

var taskItemPattern = regexp.MustCompile(`(?m)^\s*[-*]\s+\[[ xX]\]\s+(.+)$`)
var closingPattern = regexp.MustCompile(`(?i)(?:closes|fixes|resolves)\s+#?(\d+)`)

type Driver struct {
	name     string
	cfg      config.SourceConfig
	repo     string
	repoPath string
	ghBin    string

	mu         sync.Mutex
	loginCache cacheEntry
	permCache  map[string]cacheEntry
	now        func() time.Time
}

type cacheEntry struct {
	value     string
	expiresAt time.Time
}

type issue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	URL       string    `json:"url"`
	Author    person    `json:"author"`
	Labels    []label   `json:"labels"`
	Assignees []person  `json:"assignees"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Comments  []comment `json:"comments"`
}

type label struct {
	Name string `json:"name"`
}

type person struct {
	Login string `json:"login"`
}

type comment struct {
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

func New(name, root string, cfg config.SourceConfig) (*Driver, error) {
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		return nil, errors.New("fonte github sem repo configurado (owner/name)")
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fmt.Errorf("gh não encontrado no PATH: %w", err)
	}
	if cfg.State == "" {
		cfg.State = "open"
	}
	if cfg.RunningLabel == "" {
		cfg.RunningLabel = "aiw:running"
	}
	if cfg.DoneLabel == "" {
		cfg.DoneLabel = "aiw:done"
	}
	if cfg.FailedLabel == "" {
		cfg.FailedLabel = "aiw:failed"
	}
	if cfg.Limit == 0 {
		cfg.Limit = 100
	}
	repoPath := ""
	if cfg.RepoPath != "" {
		if filepath.IsAbs(cfg.RepoPath) {
			repoPath = filepath.Clean(cfg.RepoPath)
		} else {
			repoPath = filepath.Join(root, cfg.RepoPath)
		}
	}
	return &Driver{name: name, cfg: cfg, repo: repo, repoPath: repoPath, ghBin: "gh", permCache: map[string]cacheEntry{}, now: time.Now}, nil
}

func (d *Driver) Name() string { return d.name }

func (d *Driver) Caps() source.Caps {
	return source.Caps{Comments: true, Attachments: true, Pagination: true, WriteBack: true, Create: true, Dependencies: true}
}

type pullRequest struct {
	Number      int    `json:"number"`
	URL         string `json:"url"`
	HeadRefName string `json:"headRefName"`
	Body        string `json:"body"`
}

func (d *Driver) CreateTask(ctx context.Context, draft source.TaskDraft) (*source.Task, error) {
	title := strings.TrimSpace(draft.Title)
	if title == "" {
		return nil, errors.New("título da issue é obrigatório")
	}
	body := source.UpsertDependencyBlock(source.RenderTaskBody(draft), draft.DependsOn)
	if err := d.ensureLabels(ctx, draft.Labels); err != nil {
		return nil, err
	}
	args := []string{"issue", "create", "--repo", d.repo, "--title", title, "--body", body}
	for _, path := range draft.Attachments {
		args = append(args, "--attach", path)
	}
	for _, label := range draft.Labels {
		if strings.TrimSpace(label) != "" {
			args = append(args, "--label", strings.TrimSpace(label))
		}
	}
	if assignee := strings.TrimSpace(draft.Assignee); assignee != "" {
		args = append(args, "--assignee", assignee)
	}
	output, err := d.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	url := strings.TrimSpace(string(output))
	lines := strings.Split(url, "\n")
	url = strings.TrimSpace(lines[len(lines)-1])
	number := strings.TrimSpace(filepath.Base(url))
	if _, err := strconv.Atoi(number); err != nil {
		return nil, fmt.Errorf("resposta inesperada do gh issue create: %q", url)
	}
	now := time.Now().UTC()
	task := &source.Task{
		SchemaVersion: 1,
		Source:        d.name,
		ExternalID:    number,
		Title:         title,
		Description:   body,
		Acceptance:    draft.Acceptance,
		DependsOn:     source.NormalizeDependencies(draft.DependsOn),
		Labels:        draft.Labels,
		Priority:      strings.TrimSpace(draft.Priority),
		Assignee:      strings.TrimSpace(draft.Assignee),
		Status:        "open",
		URLs:          []string{url},
		RepoHint:      d.repoPath,
		CreatedAt:     now,
		UpdatedAt:     now,
		ContentHash:   source.HashContent(title, source.StripManagedDependencyBlock(body), draft.Acceptance),
		Attachments:   append([]string(nil), draft.Attachments...),
		ProviderMeta:  map[string]string{"repo": d.repo, "number": number, "state": "OPEN"},
	}
	return task, nil
}

func (d *Driver) ListPullRequests(ctx context.Context) ([]source.PullRequest, error) {
	output, err := d.run(ctx, "pr", "list", "--repo", d.repo, "--state", "open", "--limit", "200", "--json", "number,url,headRefName,body")
	if err != nil {
		return nil, err
	}
	var items []pullRequest
	if err := json.Unmarshal(output, &items); err != nil {
		return nil, fmt.Errorf("parseando PRs do GitHub: %w", err)
	}
	prs := make([]source.PullRequest, 0, len(items))
	for _, item := range items {
		taskID := ""
		if match := closingPattern.FindStringSubmatch(item.Body); len(match) == 2 {
			taskID = match[1]
		}
		prs = append(prs, source.PullRequest{
			ExternalID: strconv.Itoa(item.Number),
			URL:        item.URL,
			Branch:     item.HeadRefName,
			TaskID:     taskID,
		})
	}
	return prs, nil
}

func (d *Driver) List(ctx context.Context, filter source.Filter) ([]source.Ref, error) {
	limit := d.cfg.Limit
	if filter.Limit > 0 && filter.Limit < limit {
		limit = filter.Limit
	}
	output, err := d.run(ctx, "issue", "list",
		"--repo", d.repo,
		"--state", d.cfg.State,
		"--limit", strconv.Itoa(limit),
		"--json", "number,title,body,state,url,labels,assignees,author,createdAt,updatedAt",
	)
	if err != nil {
		return nil, err
	}
	var issues []issue
	if err := json.Unmarshal(output, &issues); err != nil {
		return nil, fmt.Errorf("parseando issues do GitHub: %w", err)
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
	refs := make([]source.Ref, 0, len(issues))
	for _, item := range issues {
		task := d.taskFromIssue(item, d.name)
		if !source.MatchFilter(task, filter) {
			continue
		}
		refs = append(refs, source.Ref{
			Source:    d.name,
			ID:        strconv.Itoa(item.Number),
			URL:       item.URL,
			UpdatedAt: item.UpdatedAt,
		})
	}
	return refs, nil
}

func (d *Driver) Fetch(ctx context.Context, ref source.Ref) (*source.Task, error) {
	number := strings.TrimPrefix(strings.TrimSpace(ref.ID), "#")
	if _, err := strconv.Atoi(number); err != nil {
		return nil, fmt.Errorf("id de issue inválido: %q", ref.ID)
	}
	output, err := d.run(ctx, "issue", "view", number,
		"--repo", d.repo,
		"--json", "number,title,body,state,url,labels,assignees,author,createdAt,updatedAt,comments",
	)
	if err != nil {
		return nil, err
	}
	var item issue
	if err := json.Unmarshal(output, &item); err != nil {
		return nil, fmt.Errorf("parseando issue #%s: %w", number, err)
	}
	task := d.taskFromIssue(item, d.name)
	raw, _ := json.Marshal(item)
	task.Raw = raw
	return task, nil
}

func (d *Driver) taskFromIssue(item issue, sourceName string) *source.Task {
	labels := make([]string, 0, len(item.Labels))
	for _, label := range item.Labels {
		labels = append(labels, label.Name)
	}
	assignee := ""
	if len(item.Assignees) > 0 {
		assignee = item.Assignees[0].Login
	}
	comments := make([]source.Comment, 0, len(item.Comments))
	var commentText strings.Builder
	for _, entry := range item.Comments {
		comments = append(comments, source.Comment{
			Author:    entry.Author.Login,
			Body:      entry.Body,
			CreatedAt: entry.CreatedAt,
		})
		if !source.IsAIGeneratedComment(entry.Body) {
			commentText.WriteString(entry.Body)
			commentText.WriteString("\n")
		}
	}
	acceptance := taskItems(item.Body)
	hashBody := source.StripManagedDependencyBlock(item.Body) + "\n" + commentText.String()
	hash := source.HashContent(item.Title, hashBody, acceptance)
	number := strconv.Itoa(item.Number)
	return &source.Task{
		SchemaVersion: 1,
		Source:        sourceName,
		ExternalID:    number,
		Title:         item.Title,
		Description:   item.Body,
		Acceptance:    acceptance,
		DependsOn:     source.ParseDependencyMarker(item.Body),
		Labels:        labels,
		Assignee:      assignee,
		Author:        item.Author.Login,
		Status:        strings.ToLower(item.State),
		Comments:      comments,
		URLs:          []string{item.URL},
		RepoHint:      d.repoPath,
		CreatedAt:     item.CreatedAt,
		UpdatedAt:     item.UpdatedAt,
		ContentHash:   hash,
		ProviderMeta:  map[string]string{"repo": d.repo, "number": number, "state": item.State, "author": item.Author.Login},
	}
}

func taskItems(body string) []string {
	matches := taskItemPattern.FindAllStringSubmatch(body, -1)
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

func (d *Driver) MarkRunning(ctx context.Context, ref source.Ref, runID string) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	return d.addLabels(ctx, ref.ID, d.cfg.RunningLabel)
}

func (d *Driver) MarkDone(ctx context.Context, ref source.Ref, result source.RunResult) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	if err := d.swapLabels(ctx, ref.ID, d.cfg.RunningLabel, d.cfg.DoneLabel); err != nil {
		return err
	}
	if d.cfg.CommentEnabled() {
		body := fmt.Sprintf("%s\naiw: run `%s` concluída.\n\n- branch: `%s`\n- custo: US$ %.4f", source.WritebackMarker, result.RunID, result.Branch, result.CostUSD)
		if result.PRURL != "" {
			body += "\n- PR: " + result.PRURL
		}
		if err := d.Comment(ctx, ref, body); err != nil {
			return err
		}
	}
	return d.closeIssueIfOpen(ctx, ref)
}

func (d *Driver) closeIssueIfOpen(ctx context.Context, ref source.Ref) error {
	task, err := d.Fetch(ctx, ref)
	if err != nil {
		return err
	}
	if strings.EqualFold(task.ProviderMeta["state"], "CLOSED") {
		return nil
	}
	number := strings.TrimPrefix(strings.TrimSpace(ref.ID), "#")
	_, err = d.run(ctx, "issue", "close", number, "--repo", d.repo)
	return err
}

func (d *Driver) MarkFailed(ctx context.Context, ref source.Ref, runErr error) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	if err := d.swapLabels(ctx, ref.ID, d.cfg.RunningLabel, d.cfg.FailedLabel); err != nil {
		return err
	}
	if d.cfg.CommentEnabled() {
		message := "erro desconhecido"
		if runErr != nil {
			message = runErr.Error()
		}
		if err := d.Comment(ctx, ref, source.WritebackMarker+"\naiw: run falhou.\n\n```\n"+truncate(message, 2000)+"\n```"); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) MarkPending(ctx context.Context, ref source.Ref) error {
	if !d.cfg.WriteBackEnabled() {
		return nil
	}
	return d.removeLabels(ctx, ref.ID, d.cfg.RunningLabel)
}

func (d *Driver) Release(ctx context.Context, ref source.Ref) error {
	return d.MarkPending(ctx, ref)
}

func (d *Driver) Comment(ctx context.Context, ref source.Ref, body string) error {
	_, err := d.run(ctx, "issue", "comment", ref.ID, "--repo", d.repo, "--body", body)
	return err
}

func (d *Driver) CloseIssue(ctx context.Context, ref source.Ref, reason string) error {
	if !d.cfg.WriteBackEnabled() {
		return errors.New("write-back desabilitado na fonte github")
	}
	task, err := d.Fetch(ctx, ref)
	if err != nil {
		return err
	}
	if strings.EqualFold(task.ProviderMeta["state"], "CLOSED") {
		return nil
	}
	number := strings.TrimPrefix(strings.TrimSpace(ref.ID), "#")
	_, err = d.run(ctx, "issue", "close", number, "--repo", d.repo, "--comment", reason)
	return err
}

func (d *Driver) LocateDependency(ctx context.Context, id string) (source.DependencyLocation, error) {
	number := strings.TrimPrefix(strings.TrimSpace(id), "#")
	if _, err := strconv.Atoi(number); err != nil {
		return source.DependencyLocation{}, nil
	}
	output, err := d.run(ctx, "issue", "view", number, "--repo", d.repo, "--json", "number,state")
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "not found") || strings.Contains(lower, "could not resolve") || strings.Contains(lower, "no issues found") {
			return source.DependencyLocation{}, nil
		}
		return source.DependencyLocation{}, err
	}
	var item struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(output, &item); err != nil {
		return source.DependencyLocation{}, fmt.Errorf("parseando issue #%s: %w", number, err)
	}
	return source.DependencyLocation{Exists: true, Location: strings.ToLower(item.State)}, nil
}

func (d *Driver) SetDependencies(ctx context.Context, ref source.Ref, deps []string) error {
	number := strings.TrimPrefix(strings.TrimSpace(ref.ID), "#")
	if _, err := strconv.Atoi(number); err != nil {
		return fmt.Errorf("id de issue inválido: %q", ref.ID)
	}
	deps = source.NormalizeDependencies(deps)
	for _, dep := range deps {
		if _, err := strconv.Atoi(dep); err != nil {
			return fmt.Errorf("dependência inválida para GitHub: %q", dep)
		}
		if dep == number {
			return errors.New("uma issue não pode depender de si mesma")
		}
	}
	task, err := d.Fetch(ctx, source.Ref{Source: d.name, ID: number})
	if err != nil {
		return err
	}
	if sameDependencies(task.DependsOn, deps) {
		return nil
	}
	body := source.UpsertDependencyBlock(task.Description, deps)
	file, err := os.CreateTemp("", "aiw-deps-*.md")
	if err != nil {
		return err
	}
	path := file.Name()
	defer os.Remove(path)
	if _, err := file.WriteString(body); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	_, err = d.run(ctx, "issue", "edit", number, "--repo", d.repo, "--body-file", path)
	return err
}

func sameDependencies(left, right []string) bool {
	left = source.NormalizeDependencies(left)
	right = source.NormalizeDependencies(right)
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func (d *Driver) AddLabels(ctx context.Context, ref source.Ref, labels []string) error {
	return d.addLabels(ctx, ref.ID, labels...)
}

func (d *Driver) RemoveLabels(ctx context.Context, ref source.Ref, labels []string) error {
	return d.removeLabels(ctx, ref.ID, labels...)
}

func (d *Driver) Check(ctx context.Context) error {
	if _, err := d.run(ctx, "auth", "status"); err != nil {
		return fmt.Errorf("gh não autenticado: %w", err)
	}
	if _, err := d.run(ctx, "repo", "view", d.repo, "--json", "nameWithOwner"); err != nil {
		return fmt.Errorf("acesso ao repo %s: %w", d.repo, err)
	}
	return nil
}

func (d *Driver) CollectionPolicyEnabled() bool {
	return d.cfg.Collection != nil
}

func (d *Driver) collectionTTL() time.Duration {
	if d.cfg.Collection != nil && d.cfg.Collection.CacheTTL.Std() > 0 {
		return d.cfg.Collection.CacheTTL.Std()
	}
	return 5 * time.Minute
}

func (d *Driver) approvalLabel() string {
	if d.cfg.Collection != nil && strings.TrimSpace(d.cfg.Collection.ApprovalLabel) != "" {
		return strings.TrimSpace(d.cfg.Collection.ApprovalLabel)
	}
	return "aiw:approved"
}

func (d *Driver) collectionSetting(level string) string {
	if d.cfg.Collection == nil {
		return "auto"
	}
	var value string
	switch level {
	case "owner":
		value = d.cfg.Collection.Owner
	case "groups":
		value = d.cfg.Collection.Groups
	default:
		value = d.cfg.Collection.Others
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "manual":
		return "manual"
	case "deny":
		return "deny"
	default:
		return "auto"
	}
}

func (d *Driver) currentTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *Driver) authenticatedLogin(ctx context.Context) (string, error) {
	ttl := d.collectionTTL()
	now := d.currentTime()
	d.mu.Lock()
	if d.loginCache.value != "" && now.Before(d.loginCache.expiresAt) {
		login := d.loginCache.value
		d.mu.Unlock()
		return login, nil
	}
	d.mu.Unlock()

	output, err := d.run(ctx, "api", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(string(output))
	if login == "" {
		return "", errors.New("gh api user retornou login vazio")
	}
	d.mu.Lock()
	d.loginCache = cacheEntry{value: login, expiresAt: now.Add(ttl)}
	d.mu.Unlock()
	return login, nil
}

func (d *Driver) authorPermission(ctx context.Context, author string) (string, error) {
	key := d.repo + "\x00" + strings.ToLower(author)
	ttl := d.collectionTTL()
	now := d.currentTime()
	d.mu.Lock()
	if entry, ok := d.permCache[key]; ok && now.Before(entry.expiresAt) {
		permission := entry.value
		d.mu.Unlock()
		return permission, nil
	}
	d.mu.Unlock()

	output, err := d.run(ctx, "api", fmt.Sprintf("repos/%s/collaborators/%s/permission", d.repo, author), "--jq", ".permission")
	if err != nil {
		if isNotFoundError(err) {
			d.storePermission(key, "none", now.Add(ttl))
			return "none", nil
		}
		return "", err
	}
	permission := strings.ToLower(strings.TrimSpace(string(output)))
	if permission == "" {
		permission = "none"
	}
	d.storePermission(key, permission, now.Add(ttl))
	return permission, nil
}

func (d *Driver) storePermission(key, permission string, expiresAt time.Time) {
	d.mu.Lock()
	if d.permCache == nil {
		d.permCache = map[string]cacheEntry{}
	}
	d.permCache[key] = cacheEntry{value: permission, expiresAt: expiresAt}
	d.mu.Unlock()
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "not found") || strings.Contains(lower, "http 404")
}

func isWritePermission(permission string) bool {
	switch strings.ToLower(strings.TrimSpace(permission)) {
	case "push", "maintain", "admin":
		return true
	default:
		return false
	}
}

// Authorize aplica a política de coleta ao autor da tarefa. Falhas de API são
// fail-closed: retornam decisão "manual" e o erro para o runner registrar aviso.
func (d *Driver) Authorize(ctx context.Context, task *source.Task) (source.CollectionDecision, error) {
	level := "others"
	permission := "none"
	if task == nil {
		decision := source.CollectionDecision{
			Level:    level,
			Decision: "manual",
			Reason:   "tarefa ausente; coleta exige aprovação manual",
		}
		return decision, errors.New("tarefa ausente na política de coleta")
	}

	author := strings.TrimSpace(task.Author)
	var checkErr error
	if author == "" {
		permission = "none"
	} else {
		login, err := d.authenticatedLogin(ctx)
		switch {
		case err != nil:
			checkErr = fmt.Errorf("obtendo login autenticado: %w", err)
		case strings.EqualFold(author, login):
			level = "owner"
			permission = "owner"
		default:
			perm, permErr := d.authorPermission(ctx, author)
			if permErr != nil {
				checkErr = fmt.Errorf("obtendo permissão de %s: %w", author, permErr)
			} else {
				permission = perm
				if isWritePermission(perm) {
					level = "groups"
				} else {
					level = "others"
				}
			}
		}
	}

	if checkErr != nil {
		decision := source.CollectionDecision{
			Level:      level,
			Decision:   "manual",
			Permission: "",
			Reason:     "falha ao consultar o GitHub; coleta exige aprovação manual: " + checkErr.Error(),
		}
		d.applyCollectionMeta(task, decision)
		return decision, checkErr
	}

	setting := d.collectionSetting(level)
	decision := source.CollectionDecision{
		Level:      level,
		Decision:   setting,
		Permission: permission,
	}
	switch setting {
	case "deny":
		decision.Reason = fmt.Sprintf("autor no nível %s negado pela política de coleta", level)
	case "manual":
		if source.HasLabel(task.Labels, d.approvalLabel()) {
			decision.Decision = "auto"
			decision.Reason = fmt.Sprintf("nível %s aprovado pelo label %s", level, d.approvalLabel())
		} else {
			decision.Reason = fmt.Sprintf("nível %s exige aprovação manual (label %s)", level, d.approvalLabel())
		}
	default:
		decision.Reason = fmt.Sprintf("nível %s liberado automaticamente", level)
	}
	d.applyCollectionMeta(task, decision)
	return decision, nil
}

func (d *Driver) applyCollectionMeta(task *source.Task, decision source.CollectionDecision) {
	if task == nil {
		return
	}
	if task.ProviderMeta == nil {
		task.ProviderMeta = map[string]string{}
	}
	task.ProviderMeta[source.MetaAuthorPermission] = decision.Permission
	task.ProviderMeta[source.MetaCollectionLevel] = decision.Level
	task.ProviderMeta[source.MetaCollectionDecision] = decision.Decision
	task.ProviderMeta[source.MetaCollectionReason] = decision.Reason
}

func (d *Driver) swapLabels(ctx context.Context, number, remove, add string) error {
	if err := d.removeLabels(ctx, number, remove); err != nil {
		return err
	}
	return d.addLabels(ctx, number, add)
}

func (d *Driver) ensureLabels(ctx context.Context, labels []string) error {
	for _, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		output, err := d.run(ctx, "label", "list", "--repo", d.repo, "--search", label, "--json", "name", "--limit", "100")
		if err == nil {
			var existing []struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(output, &existing) == nil {
				found := false
				for _, item := range existing {
					if strings.EqualFold(item.Name, label) {
						found = true
						break
					}
				}
				if found {
					continue
				}
			}
		}
		if _, err := d.run(ctx, "label", "create", label, "--repo", d.repo, "--color", "ededed"); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) addLabels(ctx context.Context, number string, labels ...string) error {
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			continue
		}
		_, err := d.run(ctx, "issue", "edit", number, "--repo", d.repo, "--add-label", label)
		if err == nil {
			continue
		}
		if _, createErr := d.run(ctx, "label", "create", label, "--repo", d.repo, "--color", "ededed", "--force"); createErr != nil {
			return err
		}
		if _, retryErr := d.run(ctx, "issue", "edit", number, "--repo", d.repo, "--add-label", label); retryErr != nil {
			return retryErr
		}
	}
	return nil
}

func (d *Driver) removeLabels(ctx context.Context, number string, labels ...string) error {
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			continue
		}
		if _, err := d.run(ctx, "issue", "edit", number, "--repo", d.repo, "--remove-label", label); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, d.ghBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		base := fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, msg)
		return stdout.Bytes(), netcheck.ClassifyOutput("gh", msg, exitCode(err), base)
	}
	return stdout.Bytes(), nil
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "...(truncado)"
}

// ReadPullRequestReview delega ao componente do host GitHub; a leitura de
// review não depende da source da tarefa.
func (d *Driver) ReadPullRequestReview(ctx context.Context, pr source.PullRequest) (*source.PullRequestReview, error) {
	return hostgithub.NewReviewer(d.repo, d.run).ReadPullRequestReview(ctx, pr)
}

// ReplyPullRequestFeedback delega ao componente do host GitHub.
func (d *Driver) ReplyPullRequestFeedback(ctx context.Context, pr source.PullRequest, feedback source.PullRequestFeedback, body string) error {
	return hostgithub.NewReviewer(d.repo, d.run).ReplyPullRequestFeedback(ctx, pr, feedback, body)
}
