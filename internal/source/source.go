package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Task struct {
	SchemaVersion int               `json:"schema_version"`
	Source        string            `json:"source"`
	ExternalID    string            `json:"external_id"`
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Acceptance    []string          `json:"acceptance,omitempty"`
	DependsOn     []string          `json:"depends_on,omitempty"`
	Labels        []string          `json:"labels,omitempty"`
	Priority      string            `json:"priority,omitempty"`
	Assignee      string            `json:"assignee,omitempty"`
	Author        string            `json:"author,omitempty"`
	Status        string            `json:"status,omitempty"`
	Comments      []Comment         `json:"comments,omitempty"`
	URLs          []string          `json:"urls,omitempty"`
	Attachments   []string          `json:"attachments,omitempty"`
	RepoHint      string            `json:"repo,omitempty"`
	CreatedAt     time.Time         `json:"created_at,omitempty"`
	UpdatedAt     time.Time         `json:"updated_at,omitempty"`
	ContentHash   string            `json:"content_hash"`
	ClaimKey      string            `json:"claim_key,omitempty"`
	ProviderMeta  map[string]string `json:"provider_meta,omitempty"`
	Raw           json.RawMessage   `json:"raw,omitempty"`
}

type Comment struct {
	Author    string    `json:"author,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

type Ref struct {
	Source     string            `json:"source"`
	ID         string            `json:"id"`
	ProviderID string            `json:"provider_id,omitempty"`
	URL        string            `json:"url,omitempty"`
	UpdatedAt  time.Time         `json:"updated_at,omitempty"`
	ETag       string            `json:"etag,omitempty"`
	ClaimKey   string            `json:"claim_key,omitempty"`
	Meta       map[string]string `json:"meta,omitempty"`
}

type Filter struct {
	Labels        []string
	ExcludeLabels []string
	State         string
	Limit         int
}

type Caps struct {
	Comments     bool `json:"comments"`
	Attachments  bool `json:"attachments"`
	Pagination   bool `json:"pagination"`
	WriteBack    bool `json:"write_back"`
	Create       bool `json:"create"`
	Dependencies bool `json:"dependencies"`
}

type TaskDraft struct {
	Title                 string   `json:"title"`
	Description           string   `json:"description,omitempty"`
	Acceptance            []string `json:"acceptance,omitempty"`
	DependsOn             []string `json:"depends_on,omitempty"`
	Labels                []string `json:"labels,omitempty"`
	Priority              string   `json:"priority,omitempty"`
	Assignee              string   `json:"assignee,omitempty"`
	Repo                  string   `json:"repo,omitempty"`
	Pending               []string `json:"pending,omitempty"`
	Attachments           []string `json:"attachments,omitempty"`
	AttachmentsAuthorized bool     `json:"attachments_authorized,omitempty"`
}

type TaskCreator interface {
	CreateTask(ctx context.Context, draft TaskDraft) (*Task, error)
}

type DependencyEditor interface {
	SetDependencies(ctx context.Context, ref Ref, deps []string) error
}

type DependencyLocation struct {
	Exists   bool   `json:"exists"`
	Location string `json:"location,omitempty"`
}

type DependencyLocator interface {
	LocateDependency(ctx context.Context, id string) (DependencyLocation, error)
}

const (
	dependencyStartMarker = "<!-- aiw:depends-on:start -->"
	dependencyEndMarker   = "<!-- aiw:depends-on:end -->"
)

var dependencyMarkerPattern = regexp.MustCompile(`<!--\s*aiw:depends-on[ \t]+([^>]*?)\s*-->`)

func NormalizeDependencies(values []string) []string {
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		for _, id := range ParseDependencyText(value) {
			if seen[id] {
				continue
			}
			seen[id] = true
			result = append(result, id)
		}
	}
	return result
}

func ParseDependencyText(value string) []string {
	value = strings.NewReplacer(",", " ", ";", " ", "\n", " ", "\t", " ").Replace(value)
	fields := strings.Fields(value)
	result := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(field), "#"))
		if field != "" {
			result = append(result, field)
		}
	}
	return result
}

func ParseDependencyMarker(body string) []string {
	match := dependencyMarkerPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return nil
	}
	return NormalizeDependencies([]string{match[1]})
}

func RenderDependencyBlock(deps []string) string {
	deps = NormalizeDependencies(deps)
	if len(deps) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(dependencyStartMarker)
	builder.WriteString("\n## Dependências\n\n")
	for _, id := range deps {
		fmt.Fprintf(&builder, "- #%s\n", id)
	}
	builder.WriteString("\n<!-- aiw:depends-on ")
	builder.WriteString(strings.Join(deps, ", "))
	builder.WriteString(" -->\n")
	builder.WriteString(dependencyEndMarker)
	builder.WriteString("\n")
	return builder.String()
}

func UpsertDependencyBlock(body string, deps []string) string {
	base := StripManagedDependencyBlock(body)
	deps = NormalizeDependencies(deps)
	if len(deps) == 0 {
		return base
	}
	block := RenderDependencyBlock(deps)
	if base == "" {
		return block
	}
	return base + "\n" + block
}

func StripManagedDependencyBlock(body string) string {
	if start := strings.LastIndex(body, dependencyStartMarker); start >= 0 {
		if relative := strings.Index(body[start:], dependencyEndMarker); relative >= 0 {
			end := start + relative + len(dependencyEndMarker)
			if end < len(body) && body[end] == '\n' {
				end++
			}
			if start > 0 && body[start-1] == '\n' {
				start--
			}
			return body[:start] + body[end:]
		}
	}
	if !strings.Contains(body, "aiw:depends-on") {
		return body
	}
	return stripLegacyDependencyBlock(body)
}

func stripLegacyDependencyBlock(body string) string {
	lines := strings.Split(body, "\n")
	kept := make([]string, 0, len(lines))
	for index := 0; index < len(lines); index++ {
		if isDependencyHeading(lines[index]) {
			end := index + 1
			managed := false
			for end < len(lines) {
				if isMarkdownHeading(lines[end]) {
					break
				}
				if dependencyMarkerPattern.MatchString(lines[end]) {
					managed = true
				}
				end++
			}
			if managed {
				index = end - 1
				continue
			}
		}
		if dependencyMarkerPattern.MatchString(lines[index]) {
			continue
		}
		kept = append(kept, lines[index])
	}
	return strings.Join(kept, "\n")
}

func isDependencyHeading(line string) bool {
	line = strings.TrimSpace(line)
	return line == "## Dependências" || line == "## Dependencias"
}

func isMarkdownHeading(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "## ")
}

func RenderTaskBody(draft TaskDraft) string {
	var builder strings.Builder
	if strings.TrimSpace(draft.Description) != "" {
		builder.WriteString(strings.TrimSpace(draft.Description))
		builder.WriteString("\n")
	}
	if len(draft.Acceptance) > 0 {
		builder.WriteString("\n## Critérios de aceite\n\n")
		for _, criterion := range draft.Acceptance {
			fmt.Fprintf(&builder, "- [ ] %s\n", strings.TrimSpace(criterion))
		}
	}
	if len(draft.Pending) > 0 {
		builder.WriteString("\n## Campos pendentes\n\n")
		for _, field := range draft.Pending {
			fmt.Fprintf(&builder, "- %s\n", strings.TrimSpace(field))
		}
	}
	return strings.TrimSpace(builder.String()) + "\n"
}

type Source interface {
	Name() string
	Caps() Caps
	List(ctx context.Context, f Filter) ([]Ref, error)
	Fetch(ctx context.Context, ref Ref) (*Task, error)
}

// CollectionDecision descreve o resultado da política de coleta por autor.
type CollectionDecision struct {
	Level      string // owner | groups | others
	Decision   string // auto | manual | deny
	Permission string // permissão efetiva do GitHub ou vazio quando indefinida
	Reason     string // motivo legível para estado/relatório
}

const (
	MetaAuthorPermission   = "author_permission"
	MetaCollectionLevel    = "collection_level"
	MetaCollectionDecision = "collection_decision"
	MetaCollectionReason   = "collection_reason"
)

// Authorizer é uma capacidade opcional das fontes: fontes que não a
// implementam mantêm o comportamento legado de coleta.
type Authorizer interface {
	CollectionPolicyEnabled() bool
	Authorize(ctx context.Context, task *Task) (CollectionDecision, error)
}

type AllLister interface {
	ListAll(ctx context.Context, f Filter) ([]Ref, error)
}

type PullRequest struct {
	ExternalID string
	URL        string
	Branch     string
	TaskID     string
}

type PullRequestLister interface {
	ListPullRequests(ctx context.Context) ([]PullRequest, error)
}

// ExternalReplyMarker identifica respostas escritas pelo aiw e evita que a
// própria resposta seja ingerida como novo feedback externo.
const ExternalReplyMarker = "<!-- aiw:external-reply -->"

// WritebackMarker identifica comentários automáticos de conclusão/falha para
// que o write-back não altere o hash de conteúdo e reimporte a tarefa.
const WritebackMarker = "<!-- aiw:writeback -->"
const HoldLabel = "aiw:hold"

func IsAIGeneratedComment(body string) bool {
	trimmed := strings.TrimSpace(body)
	if strings.Contains(trimmed, WritebackMarker) || strings.Contains(trimmed, ExternalReplyMarker) {
		return true
	}
	upper := strings.ToUpper(trimmed)
	return strings.HasPrefix(upper, "AIW: RUN ") &&
		(strings.Contains(upper, "CONCLUÍDA.") || strings.Contains(upper, "FALHOU."))
}

type PullRequestFeedback struct {
	ID        string    `json:"id"`
	ThreadID  string    `json:"thread_id,omitempty"`
	Kind      string    `json:"kind"`
	Author    string    `json:"author,omitempty"`
	IsBot     bool      `json:"is_bot,omitempty"`
	Body      string    `json:"body"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	State     string    `json:"state,omitempty"`
	URL       string    `json:"url,omitempty"`
	CommitID  string    `json:"commit_id,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

type PullRequestReview struct {
	Decision string                `json:"decision,omitempty"`
	Feedback []PullRequestFeedback `json:"feedback,omitempty"`
	// Threads lista todas as threads abertas e não desatualizadas, inclusive as
	// que não geram item em Feedback por terem resposta do aiw por último.
	Threads []PullRequestThread `json:"threads,omitempty"`
}

// PullRequestThread é o retrato de uma thread aberta do PR.
type PullRequestThread struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Path         string `json:"path,omitempty"`
	Line         int    `json:"line,omitempty"`
	// Comments tem só comentários externos, em ordem cronológica. O ID usa o
	// mesmo formato de PullRequestFeedback.ID.
	Comments []PullRequestThreadComment `json:"comments,omitempty"`
}

// PullRequestThreadComment identifica um comentário externo de uma thread.
type PullRequestThreadComment struct {
	ID     string `json:"id"`
	Author string `json:"author,omitempty"`
	IsBot  bool   `json:"is_bot,omitempty"`
}

type PullRequestReviewer interface {
	ReadPullRequestReview(ctx context.Context, pr PullRequest) (*PullRequestReview, error)
	ReplyPullRequestFeedback(ctx context.Context, pr PullRequest, feedback PullRequestFeedback, body string) error
}

type RunResult struct {
	RunID   string
	PRURL   string
	Summary string
	Branch  string
	CostUSD float64
}

type StatusWriter interface {
	MarkRunning(ctx context.Context, ref Ref, runID string) error
	MarkDone(ctx context.Context, ref Ref, result RunResult) error
	MarkFailed(ctx context.Context, ref Ref, runErr error) error
}

type PendingWriter interface {
	MarkPending(ctx context.Context, ref Ref) error
}

// CanceledWriter é capacidade opcional; fontes que distinguem cancelamento
// de needs_input podem devolver a tarefa a um estado próprio.
type CanceledWriter interface {
	MarkCanceled(ctx context.Context, ref Ref) error
}

// StateMapping descreve o mapeamento efetivo de estados operacionais de uma
// fonte que escreve status.
type StateMapping struct {
	Running  string
	Done     string
	Failed   string
	Pending  string
	Canceled string
}

// StateMapper é capacidade opcional das fontes: expõe o mapeamento efetivo
// (já com defaults aplicados) sem chamadas de rede.
type StateMapper interface {
	StateMapping() StateMapping
}

type Releaser interface {
	Release(ctx context.Context, ref Ref) error
}

type Checker interface {
	Check(ctx context.Context) error
}

type Commenter interface {
	Comment(ctx context.Context, ref Ref, body string) error
}

type IssueCloser interface {
	CloseIssue(ctx context.Context, ref Ref, reason string) error
}

type Labeler interface {
	AddLabels(ctx context.Context, ref Ref, labels []string) error
	RemoveLabels(ctx context.Context, ref Ref, labels []string) error
}

type AttachmentFetcher interface {
	FetchAttachments(ctx context.Context, task *Task, destDir string) ([]Attachment, error)
}

type Attachment struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Path string `json:"path,omitempty"`
	Size int64  `json:"size,omitempty"`
}

func HashContent(title, description string, acceptance []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "title:%s\n", strings.TrimSpace(title))
	fmt.Fprintf(h, "description:%s\n", strings.TrimSpace(description))
	for _, a := range acceptance {
		fmt.Fprintf(h, "acceptance:%s\n", strings.TrimSpace(a))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func HasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func MatchFilter(task *Task, f Filter) bool {
	for _, l := range f.Labels {
		if !HasLabel(task.Labels, l) {
			return false
		}
	}
	for _, l := range f.ExcludeLabels {
		if HasLabel(task.Labels, l) {
			return false
		}
	}
	if f.State != "" && !strings.EqualFold(task.Status, f.State) {
		return false
	}
	return true
}

func IdentityKey(ref Ref, task *Task) string {
	if ref.ClaimKey != "" {
		return ref.ClaimKey
	}
	if task != nil && task.ClaimKey != "" {
		return task.ClaimKey
	}
	sourceName := ref.Source
	if task != nil && task.Source != "" {
		sourceName = task.Source
	}
	id := ref.ID
	if task != nil && task.ExternalID != "" {
		id = task.ExternalID
	}
	return sourceName + ":" + id
}
