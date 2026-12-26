package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/donwellus/aiw/internal/envfile"
	"gopkg.in/yaml.v3"
)

type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		var n int64
		if err2 := value.Decode(&n); err2 == nil {
			*d = Duration(time.Duration(n))
			return nil
		}
		return err
	}
	if strings.TrimSpace(s) == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("duração inválida %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

type MCPServerConfig struct {
	Type        string            `yaml:"type"`
	URL         string            `yaml:"url"`
	Headers     map[string]string `yaml:"headers"`
	Command     []string          `yaml:"command"`
	Cwd         string            `yaml:"cwd"`
	Environment map[string]string `yaml:"environment"`
	Enabled     *bool             `yaml:"enabled"`
}

// ResolveType determina o tipo efetivo do servidor MCP ("remote" ou "local"),
// inferindo quando type é omitido. Erros nunca incluem valores de configuração.
func (s MCPServerConfig) ResolveType() (string, error) {
	resolved, _, err := s.resolveType()
	return resolved, err
}

func (s MCPServerConfig) resolveType() (string, string, error) {
	explicit := strings.ToLower(strings.TrimSpace(s.Type))
	if explicit != "" {
		switch explicit {
		case "remote", "local":
			return explicit, "type", nil
		default:
			return "", "type", fmt.Errorf("type inválido (use remote ou local)")
		}
	}
	hasURL := strings.TrimSpace(s.URL) != ""
	hasCommand := len(s.Command) > 0
	switch {
	case hasURL && hasCommand:
		return "", "type", fmt.Errorf("config ambígua: url e command definidos; use type remote ou local")
	case hasURL:
		return "remote", "type", nil
	case hasCommand:
		return "local", "type", nil
	default:
		return "", "type", fmt.Errorf("informe url (remote) ou command (local)")
	}
}

// ValidateMCPServer valida estruturalmente um servidor MCP. As mensagens citam
// apenas engine, servidor, campo e motivo estrutural, nunca valores sensíveis.
func ValidateMCPServer(engineName, serverName string, s MCPServerConfig) error {
	prefix := fmt.Sprintf("engines.%s.mcp.%s", engineName, serverName)
	typ, field, err := s.resolveType()
	if err != nil {
		return fmt.Errorf("%s.%s: %w", prefix, field, err)
	}
	switch typ {
	case "remote":
		if strings.TrimSpace(s.URL) == "" {
			return fmt.Errorf("%s.url: servidor remoto exige url não vazia", prefix)
		}
		if len(s.Command) > 0 {
			return fmt.Errorf("%s.command: não permitido em servidor remoto", prefix)
		}
		if strings.TrimSpace(s.Cwd) != "" {
			return fmt.Errorf("%s.cwd: não permitido em servidor remoto", prefix)
		}
		if len(s.Environment) > 0 {
			return fmt.Errorf("%s.environment: não permitido em servidor remoto", prefix)
		}
	case "local":
		if len(s.Command) == 0 {
			return fmt.Errorf("%s.command: servidor local exige command não vazio", prefix)
		}
		if strings.TrimSpace(s.Command[0]) == "" {
			return fmt.Errorf("%s.command: command[0] não pode ser vazio", prefix)
		}
		if strings.TrimSpace(s.URL) != "" {
			return fmt.Errorf("%s.url: não permitido em servidor local", prefix)
		}
		if len(s.Headers) > 0 {
			return fmt.Errorf("%s.headers: não permitido em servidor local", prefix)
		}
	}
	return nil
}

type ModelPricing struct {
	InputPerMTok  float64 `yaml:"input_per_mtok"`
	OutputPerMTok float64 `yaml:"output_per_mtok"`
}

type EngineConfig struct {
	Driver         string                     `yaml:"driver"`
	Bin            string                     `yaml:"bin"`
	Model          string                     `yaml:"model"`
	PermissionMode string                     `yaml:"permission_mode"`
	AllowedTools   []string                   `yaml:"allowed_tools"`
	ExtraArgs      []string                   `yaml:"extra_args"`
	Command        []string                   `yaml:"command"`
	PromptVia      string                     `yaml:"prompt_via"`
	Output         string                     `yaml:"output"`
	AutoApprove    bool                       `yaml:"auto_approve"`
	MaxConcurrency int                        `yaml:"max_concurrency"`
	MCP            map[string]MCPServerConfig `yaml:"mcp"`
	Pricing        map[string]ModelPricing    `yaml:"pricing"`
}

type Defaults struct {
	Engine          string   `yaml:"engine"`
	Timeout         Duration `yaml:"timeout"`
	BudgetUSD       float64  `yaml:"budget_usd"`
	MaxTestRetries  int      `yaml:"max_test_retries"`
	MaxReviewRounds int      `yaml:"max_review_rounds"`
	MaxGateRounds   int      `yaml:"max_gate_rounds"`
	Workers         int      `yaml:"workers"`
	Interval        Duration `yaml:"interval"`
	ControlWorkers  int      `yaml:"control_workers"`
	ClaimTTL        Duration `yaml:"claim_ttl"`
	// DrainTimeout é o prazo do drain do daemon. nil preserva os defaults
	// distintos por caminho (stop/SIGINT 5m, restart 15m).
	DrainTimeout *Duration `yaml:"drain_timeout"`
	// ReviewMaxDiffBytes é o limite em bytes do diff inline na revisão.
	// nil usa DefaultReviewMaxDiffBytes; valor explícito <= 0 falha em Validate.
	ReviewMaxDiffBytes *int `yaml:"review_max_diff_bytes"`
}

const DefaultReviewMaxDiffBytes = 60000

type GateMode string

const (
	GateAuto   GateMode = "auto"
	GateHuman  GateMode = "human"
	GatePolicy GateMode = "policy"
	GateOff    GateMode = "off"
)

func (g *GateMode) UnmarshalYAML(node *yaml.Node) error {
	switch strings.ToLower(strings.TrimSpace(node.Value)) {
	case "off":
		*g = GateOff
		return nil
	case "on":
		*g = GateHuman
		return nil
	}
	var enabled bool
	if err := node.Decode(&enabled); err == nil {
		if enabled {
			*g = GateHuman
		} else {
			*g = GateAuto
		}
		return nil
	}
	var text string
	if err := node.Decode(&text); err == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "auto":
			*g = GateAuto
		case "human":
			*g = GateHuman
		case "policy":
			*g = GatePolicy
		case "off":
			*g = GateOff
		default:
			return fmt.Errorf("gate inválido %q (use auto, human, policy ou off)", text)
		}
		return nil
	}
	return fmt.Errorf("valor de gate inválido")
}

type DependenciesConfig struct {
	StartAfter string `yaml:"start_after"`
}

// StartAfterValue devolve o modo efetivo de liberação de dependências.
// Vazio usa o default seguro "done".
func (d DependenciesConfig) StartAfterValue() string {
	value := strings.ToLower(strings.TrimSpace(d.StartAfter))
	if value == "" {
		return "done"
	}
	return value
}

// NormalizeStartAfter normaliza trim/minúsculas e valida os valores aceitos.
func NormalizeStartAfter(value string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return "done", nil
	}
	switch normalized {
	case "done", "pr_open", "pr_approved":
		return normalized, nil
	default:
		return "", fmt.Errorf("dependencies.start_after inválido %q (use done, pr_open ou pr_approved)", value)
	}
}

// BaseUpdateConfig configura quando atualizar a branch do PR após a base
// avançar. Ponteiros preservam a presença por chave: nil é ausência (legado) e
// string vazia é valor presente inválido.
type BaseUpdateConfig struct {
	DefaultBranch *string `yaml:"default_branch"`
	Stacked       *string `yaml:"stacked"`
}

const (
	BaseUpdateKindDefaultBranch = "default_branch"
	BaseUpdateKindStacked       = "stacked"

	BaseUpdatePolicyWait         = "wait"
	BaseUpdatePolicyOnAdvance    = "on_advance"
	BaseUpdatePolicyWhenApproved = "when_approved"
)

// BaseUpdatePath devolve o caminho completo da chave do tipo de base.
func BaseUpdatePath(baseKind string) string {
	switch baseKind {
	case BaseUpdateKindStacked:
		return "delivery.base_update.stacked"
	default:
		return "delivery.base_update.default_branch"
	}
}

// NormalizeBaseUpdatePolicy normaliza trim/minúsculas e valida os valores
// aceitos, citando o caminho completo da chave no erro.
func NormalizeBaseUpdatePolicy(path, value string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	switch normalized {
	case BaseUpdatePolicyWait, BaseUpdatePolicyOnAdvance, BaseUpdatePolicyWhenApproved:
		return normalized, nil
	default:
		if strings.TrimSpace(path) == "" {
			path = "delivery.base_update"
		}
		return "", fmt.Errorf("%s inválido %q (use wait, on_advance ou when_approved)", path, value)
	}
}

// BaseUpdatePolicy devolve a política configurada para o tipo de base e se a
// chave correspondente está definida.
func (d DeliveryConfig) BaseUpdatePolicy(baseKind string) (string, bool) {
	var value *string
	switch baseKind {
	case BaseUpdateKindDefaultBranch:
		value = d.BaseUpdate.DefaultBranch
	case BaseUpdateKindStacked:
		value = d.BaseUpdate.Stacked
	default:
		return "", false
	}
	if value == nil {
		return "", false
	}
	policy := strings.ToLower(strings.TrimSpace(*value))
	return policy, true
}

type DeliveryConfig struct {
	Mode                      string            `yaml:"mode"` // auto|pr|local|none
	PR                        *bool             `yaml:"pr"`
	Merge                     string            `yaml:"merge"`
	Method                    string            `yaml:"method"`
	PRMeta                    string            `yaml:"pr_meta"`       // fixed|agent
	BranchPrefix              string            `yaml:"branch_prefix"` // aiw|type
	RequireCI                 *bool             `yaml:"require_ci"`
	RequiredChecks            []string          `yaml:"required_checks"`
	CITimeout                 Duration          `yaml:"ci_timeout"`
	CIPollInterval            Duration          `yaml:"ci_poll_interval"`
	MaxFixRounds              int               `yaml:"max_fix_rounds"`
	GuidedRounds              int               `yaml:"guided_rounds"`
	CIFix                     *bool             `yaml:"ci_fix"`
	CIFixChecks               []string          `yaml:"ci_fix_checks"`
	CIFixTestFiles            []string          `yaml:"ci_fix_test_files"`
	MaxCIFixRounds            int               `yaml:"max_ci_fix_rounds"`
	MergeConcurrency          int               `yaml:"merge_concurrency"`
	ExternalReview            string            `yaml:"external_review"`
	ExternalReply             string            `yaml:"external_reply"`
	ExternalReviewBots        []string          `yaml:"external_review_bots"`
	ExternalReviewBotCommands map[string]string `yaml:"external_review_bot_commands"`
	ResolveConflicts          string            `yaml:"resolve_conflicts"`
	ConflictMaxRounds         int               `yaml:"conflict_max_rounds"`
	ResumePolicy              string            `yaml:"resume_policy"`
	BaseUpdate                BaseUpdateConfig  `yaml:"base_update"`
	Reviewers                 ReviewersConfig   `yaml:"reviewers"`
	ReviewersCount            int               `yaml:"reviewers_count"`
	// PollInterval controla a passagem periódica das runs delivery manual e
	// delegated. nil usa o default de 5m; 0 explícito desliga os dois.
	PollInterval *Duration `yaml:"poll_interval"`
	// MaxAddedLines limita as linhas adicionadas (sem testes/binários) de uma
	// entrega. nil usa o default de 1000; 0 explícito desativa o enforcement.
	MaxAddedLines *int `yaml:"max_added_lines"`
}

const defaultDeliveryMaxAddedLines = 1000

const (
	// ReviewersModeList identifica a lista fixa de logins em delivery.reviewers.
	ReviewersModeList = "list"
	// ReviewersModeAuto identifica a seleção automática de revisores.
	ReviewersModeAuto = "auto"
)

// ReviewersConfig aceita delivery.reviewers como escalar `auto` ou sequência
// de logins de usuários. O modo e a lista nunca coexistem: Auto tem precedência.
type ReviewersConfig struct {
	Auto   bool
	Logins []string
}

// Enabled informa se o pedido de review está configurado.
func (r ReviewersConfig) Enabled() bool {
	return r.Auto || len(r.Logins) > 0
}

// Mode devolve o source do pedido para auditoria: list ou auto.
func (r ReviewersConfig) Mode() string {
	if r.Auto {
		return ReviewersModeAuto
	}
	return ReviewersModeList
}

// Validate aplica a normalização da lista. Em auto, logins residuais são
// ignorados.
func (r ReviewersConfig) Validate() error {
	if r.Auto {
		return nil
	}
	if _, err := NormalizeReviewersList(r.Logins); err != nil {
		return fmt.Errorf("delivery.reviewers: %w", err)
	}
	return nil
}

// UnmarshalYAML aceita escalar (null/vazio/auto) ou sequência de logins.
func (r *ReviewersConfig) UnmarshalYAML(node *yaml.Node) error {
	if r == nil {
		return nil
	}
	if node == nil {
		*r = ReviewersConfig{}
		return nil
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			*r = ReviewersConfig{}
			return nil
		}
		parsed, err := ParseReviewersScalar(node.Value)
		if err != nil {
			return err
		}
		*r = parsed
		return nil
	case yaml.SequenceNode:
		var raw []string
		if err := node.Decode(&raw); err != nil {
			return fmt.Errorf("delivery.reviewers: esperado lista de logins: %w", err)
		}
		logins, err := NormalizeReviewersList(raw)
		if err != nil {
			return fmt.Errorf("delivery.reviewers: %w", err)
		}
		*r = ReviewersConfig{Logins: logins}
		return nil
	default:
		return fmt.Errorf("delivery.reviewers: formato inválido (use auto ou lista de logins)")
	}
}

// NormalizeReviewersList aplica trim, rejeita entradas vazias e times (`/`) e
// deduplica case-insensitive preservando a grafia da primeira ocorrência. O
// erro não inclui o path; os chamadores prefixam com "delivery.reviewers".
func NormalizeReviewersList(logins []string) ([]string, error) {
	out := make([]string, 0, len(logins))
	seen := make(map[string]bool, len(logins))
	for _, login := range logins {
		trimmed := strings.TrimSpace(login)
		if trimmed == "" {
			return nil, fmt.Errorf("login vazio não é permitido")
		}
		if strings.Contains(trimmed, "/") {
			return nil, fmt.Errorf("time %q não é suportado (use apenas logins de usuários)", trimmed)
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out, nil
}

// NormalizeExternalReviewBotCommands valida e normaliza o mapa login -> comando
// de re-review. O erro não inclui o path; o chamador prefixa com
// "delivery.external_review_bot_commands".
//
// Mapas Go não preservam ordem. Para que o dedupe case-insensitive seja
// determinístico, as chaves aparadas são ordenadas byte a byte antes do dedupe;
// a grafia escolhida é a da chave que ordena primeiro, não necessariamente a
// primeira ocorrência textual do YAML.
func NormalizeExternalReviewBotCommands(commands map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(commands))
	if len(commands) == 0 {
		return out, nil
	}
	type entry struct {
		login   string
		command string
	}
	entries := make([]entry, 0, len(commands))
	for login, command := range commands {
		entries = append(entries, entry{
			login:   strings.TrimSpace(login),
			command: strings.TrimSpace(command),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].login != entries[j].login {
			return entries[i].login < entries[j].login
		}
		return entries[i].command < entries[j].command
	})
	seen := make(map[string]bool, len(entries))
	for _, item := range entries {
		if item.login == "" {
			return nil, fmt.Errorf("login vazio não é permitido")
		}
		if item.command == "" {
			return nil, fmt.Errorf("comando vazio não é permitido para %q", item.login)
		}
		if strings.Contains(item.login, "/") {
			return nil, fmt.Errorf("time %q não é suportado (use apenas logins de usuários)", item.login)
		}
		key := strings.ToLower(item.login)
		if seen[key] {
			continue
		}
		seen[key] = true
		out[item.login] = item.command
	}
	return out, nil
}

// ExternalReviewBotCommand resolve o comando por login de forma
// case-insensitive e com trim. Retorna false para login sem comando configurado
// ou comando vazio. Funciona também para mapas montados programaticamente sem
// passar por Normalize.
func ExternalReviewBotCommand(commands map[string]string, login string) (string, bool) {
	login = strings.TrimSpace(login)
	if len(commands) == 0 || login == "" {
		return "", false
	}
	if command, ok := commands[login]; ok {
		command = strings.TrimSpace(command)
		return command, command != ""
	}
	for key, command := range commands {
		if !strings.EqualFold(strings.TrimSpace(key), login) {
			continue
		}
		command = strings.TrimSpace(command)
		return command, command != ""
	}
	return "", false
}

// ParseReviewersScalar interpreta a forma escalar de delivery.reviewers.
// Vazio desativa; `auto` (case-insensitive, com trim) liga a seleção
// automática; qualquer outro escalar é inválido.
func ParseReviewersScalar(text string) (ReviewersConfig, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ReviewersConfig{}, nil
	}
	if strings.EqualFold(trimmed, ReviewersModeAuto) {
		return ReviewersConfig{Auto: true}, nil
	}
	return ReviewersConfig{}, fmt.Errorf("delivery.reviewers inválido %q (use auto ou lista de logins de usuários)", text)
}

// ReviewersCountValue devolve a contagem efetiva do modo auto: 0/ausente usa 2.
func (d DeliveryConfig) ReviewersCountValue() int {
	if d.ReviewersCount <= 0 {
		return 2
	}
	return d.ReviewersCount
}

// PollIntervalValue devolve o intervalo efetivo da passagem periódica.
// Ausência usa 5m; 0 explícito desabilita.
func (d DeliveryConfig) PollIntervalValue() time.Duration {
	if d.PollInterval == nil {
		return 5 * time.Minute
	}
	return d.PollInterval.Std()
}

// MaxAddedLinesValue devolve o limite efetivo de linhas adicionadas por
// entrega. Ausência usa 1000; 0 explícito desativa o enforcement.
func (d DeliveryConfig) MaxAddedLinesValue() int {
	if d.MaxAddedLines == nil {
		return defaultDeliveryMaxAddedLines
	}
	return *d.MaxAddedLines
}

// GuidedRoundsValue devolve o número efetivo de rodadas liberadas quando a
// orientação humana não informa rounds explicitamente. Ausência ou 0 usa 1;
// valores negativos são inválidos em Validate.
func (d DeliveryConfig) GuidedRoundsValue() int {
	if d.GuidedRounds == 0 {
		return 1
	}
	return d.GuidedRounds
}

// DrainTimeoutValue devolve o prazo de drain configurado e se o campo existe.
// Ausente preserva o default de cada caminho (stop/SIGINT 5m, restart 15m).
func (d Defaults) DrainTimeoutValue() (time.Duration, bool) {
	if d.DrainTimeout == nil {
		return 0, false
	}
	return d.DrainTimeout.Std(), true
}

// ReviewMaxDiffBytesValue devolve o limite efetivo de bytes do diff na revisão.
// Ausente usa DefaultReviewMaxDiffBytes.
func (d Defaults) ReviewMaxDiffBytesValue() int {
	if d.ReviewMaxDiffBytes == nil {
		return DefaultReviewMaxDiffBytes
	}
	return *d.ReviewMaxDiffBytes
}

// PRMetaValue normaliza delivery.pr_meta. Somente "agent" (case-insensitive,
// com trim) habilita o metadado gerado pelo agente; qualquer outro valor cai no
// default seguro "fixed".
func (d DeliveryConfig) PRMetaValue() string {
	if strings.EqualFold(strings.TrimSpace(d.PRMeta), "agent") {
		return "agent"
	}
	return "fixed"
}

// BranchPrefixValue normaliza delivery.branch_prefix. Somente "type"
// (case-insensitive, com trim) deriva o prefixo do tipo do título; qualquer
// outro valor cai no default seguro "aiw".
func (d DeliveryConfig) BranchPrefixValue() string {
	if strings.EqualFold(strings.TrimSpace(d.BranchPrefix), "type") {
		return "type"
	}
	return "aiw"
}

// ResumePolicyValue normaliza delivery.resume_policy. Valores desconhecidos
// caem no default conservador "refresh".
func (d DeliveryConfig) ResumePolicyValue() string {
	switch strings.ToLower(strings.TrimSpace(d.ResumePolicy)) {
	case "off", "wait", "rerun", "refresh":
		return strings.ToLower(strings.TrimSpace(d.ResumePolicy))
	default:
		return "refresh"
	}
}

func (d DeliveryConfig) PREnabled() bool {
	if d.PR == nil {
		return false
	}
	return *d.PR
}

func (d DeliveryConfig) RequireCIEnabled() bool {
	if d.RequireCI == nil {
		return true
	}
	return *d.RequireCI
}

func (d DeliveryConfig) CIFixEnabled() bool {
	if d.CIFix == nil {
		return false
	}
	return *d.CIFix
}

type SelfUpdateConfig struct {
	Repo string `yaml:"repo"`
}

type NetworkConfig struct {
	Enabled             *bool    `yaml:"enabled"`
	Timeout             Duration `yaml:"timeout"`
	MaxRetries          int      `yaml:"max_retries"`
	InitialBackoff      Duration `yaml:"initial_backoff"`
	MaxBackoff          Duration `yaml:"max_backoff"`
	Jitter              *float64 `yaml:"jitter"`
	HealthcheckInterval Duration `yaml:"healthcheck_interval"`
	HealthcheckTarget   string   `yaml:"healthcheck_target"`
}

func (n NetworkConfig) EnabledValue() bool {
	if n.Enabled == nil {
		return true
	}
	return *n.Enabled
}

func (n NetworkConfig) JitterValue() float64 {
	if n.Jitter == nil {
		return 0.2
	}
	return *n.Jitter
}

type IntakeConfig struct {
	RiskLabels          []string `yaml:"risk_labels"`
	MinDescriptionChars int      `yaml:"min_description_chars"`
	ScopeMode           string   `yaml:"scope_mode"`
}

const (
	ScopeModeOff      = "off"
	ScopeModeClassify = "classify"
	ScopeModeShortcut = "shortcut"
)

// ScopeModeValue devolve o modo efetivo de classificação de escopo.
// Configs construídas à mão (sem Normalize) tratam vazio/desconhecido como off.
func (i IntakeConfig) ScopeModeValue() string {
	switch strings.ToLower(strings.TrimSpace(i.ScopeMode)) {
	case ScopeModeClassify:
		return ScopeModeClassify
	case ScopeModeShortcut:
		return ScopeModeShortcut
	default:
		return ScopeModeOff
	}
}

// Nomes válidos de substep de entrega em stages.deliver.substeps.<name>,
// na ordem documentada.
const (
	DeliverSubstepPR                 = "pr"
	DeliverSubstepCICorrect          = "ci-correct"
	DeliverSubstepConflict           = "conflict"
	DeliverSubstepExternalReview     = "external-review"
	DeliverSubstepProportionalReview = "proportional-review"
)

var deliverSubstepOrder = []string{
	DeliverSubstepPR,
	DeliverSubstepCICorrect,
	DeliverSubstepConflict,
	DeliverSubstepExternalReview,
	DeliverSubstepProportionalReview,
}

// DeliverSubstepNames devolve uma cópia ordenada dos nomes válidos de substep
// de entrega.
func DeliverSubstepNames() []string {
	return append([]string{}, deliverSubstepOrder...)
}

// IsDeliverSubstep informa se name é um substep válido de stages.deliver.substeps.
func IsDeliverSubstep(name string) bool {
	for _, candidate := range deliverSubstepOrder {
		if name == candidate {
			return true
		}
	}
	return false
}

// DeliverSubstepConfig é o override opcional de uma chamada de entrega em
// stages.deliver.substeps.<name>. engine/profile não são aceitos.
type DeliverSubstepConfig struct {
	Model string   `yaml:"model,omitempty"`
	Agent string   `yaml:"agent,omitempty"`
	MCP   []string `yaml:"mcp,omitempty"`

	// agentSet distingue agent ausente de agent explicitamente vazio/inválido.
	// Não é serializado e não participa do walker de chaves desconhecidas.
	agentSet bool
}

// UnmarshalYAML preserva a distinção entre agent ausente e agent presente
// (inclusive vazio) e entre mcp ausente (nil) e mcp: [] (slice não-nil vazia).
func (s *DeliverSubstepConfig) UnmarshalYAML(node *yaml.Node) error {
	type rawSubstep struct {
		Model string   `yaml:"model"`
		Agent string   `yaml:"agent"`
		MCP   []string `yaml:"mcp"`
	}
	var raw rawSubstep
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*s = DeliverSubstepConfig{Model: raw.Model, Agent: raw.Agent, MCP: raw.MCP}
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value != "agent" {
				continue
			}
			if node.Content[i+1].Tag != "!!null" {
				s.agentSet = true
			}
		}
	}
	return nil
}

// IsAgentSet informa se o campo agent foi declarado explicitamente no YAML do
// substep, mesmo que vazio.
func (s DeliverSubstepConfig) IsAgentSet() bool { return s.agentSet }

type StageConfig struct {
	Engine string   `yaml:"engine"`
	Model  string   `yaml:"model"`
	Agent  string   `yaml:"agent"`
	MCP    []string `yaml:"mcp"`

	// Substeps é o bloco opcional de overrides das chamadas de entrega.
	// Somente stages.deliver.substeps tem efeito em runtime.
	Substeps map[string]DeliverSubstepConfig `yaml:"substeps,omitempty"`

	// agentSet distingue agent ausente de agent explicitamente vazio/inválido.
	// Não é serializado e não participa do walker de chaves desconhecidas.
	agentSet bool
}

// UnmarshalYAML preserva a distinção entre agent ausente e agent presente
// (inclusive vazio) e entre mcp ausente (nil) e mcp: [] (slice não-nil vazia).
func (s *StageConfig) UnmarshalYAML(node *yaml.Node) error {
	type rawStage struct {
		Engine   string                          `yaml:"engine"`
		Model    string                          `yaml:"model"`
		Agent    string                          `yaml:"agent"`
		MCP      []string                        `yaml:"mcp"`
		Substeps map[string]DeliverSubstepConfig `yaml:"substeps"`
	}
	var raw rawStage
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*s = StageConfig{Engine: raw.Engine, Model: raw.Model, Agent: raw.Agent, MCP: raw.MCP, Substeps: raw.Substeps}
	if node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value != "agent" {
				continue
			}
			if node.Content[i+1].Tag != "!!null" {
				s.agentSet = true
			}
		}
	}
	return nil
}

// IsStageAgentSet informa se o campo agent foi declarado explicitamente no
// YAML, mesmo que vazio.
func (s StageConfig) IsStageAgentSet() bool { return s.agentSet }

type TelemetryConfig struct {
	Provider      string `yaml:"provider"`
	Host          string `yaml:"host"`
	PublicKey     string `yaml:"public_key"`
	SecretKey     string `yaml:"secret_key"`
	Capture       string `yaml:"capture"`
	FailOpen      *bool  `yaml:"fail_open"`
	RedactSecrets *bool  `yaml:"redact_secrets"`
}

func (t TelemetryConfig) FailOpenEnabled() bool {
	if t.FailOpen == nil {
		return true
	}
	return *t.FailOpen
}

func (t TelemetryConfig) RedactEnabled() bool {
	if t.RedactSecrets == nil {
		return true
	}
	return *t.RedactSecrets
}

type CollectionConfig struct {
	Owner         string   `yaml:"owner"`
	Groups        string   `yaml:"groups"`
	Others        string   `yaml:"others"`
	ApprovalLabel string   `yaml:"approval_label"`
	CacheTTL      Duration `yaml:"cache_ttl"`
}

type SourceConfig struct {
	Driver        string   `yaml:"driver"`
	Path          string   `yaml:"path"`
	DoingDir      string   `yaml:"doing_dir"`
	DoneDir       string   `yaml:"done_dir"`
	FailedDir     string   `yaml:"failed_dir"`
	Labels        []string `yaml:"labels"`
	ExcludeLabels []string `yaml:"exclude_labels"`
	Limit         int      `yaml:"limit"`
	WriteBack     *bool    `yaml:"write_back"`

	Collection *CollectionConfig `yaml:"collection"`

	Repo             string `yaml:"repo"`
	RepoPath         string `yaml:"repo_path"`
	State            string `yaml:"state"`
	RunningLabel     string `yaml:"running_label"`
	DoneLabel        string `yaml:"done_label"`
	FailedLabel      string `yaml:"failed_label"`
	Comment          *bool  `yaml:"comment"`
	WebhookSecretEnv string `yaml:"webhook_secret_env"`

	Team     string `yaml:"team"`
	Project  string `yaml:"project"`
	Assignee string `yaml:"assignee"`

	BaseURL           string   `yaml:"base_url"`
	JQL               string   `yaml:"jql"`
	EmailEnv          string   `yaml:"email_env"`
	TokenEnv          string   `yaml:"token_env"`
	RunningTransition string   `yaml:"running_transition"`
	DoneTransition    string   `yaml:"done_transition"`
	FailedTransition  string   `yaml:"failed_transition"`
	PendingTransition string   `yaml:"pending_transition"`
	APIKeyEnv         string   `yaml:"api_key_env"`
	Endpoint          string   `yaml:"endpoint"`
	States            []string `yaml:"states"`
	RunningState      string   `yaml:"running_state"`
	DoneState         string   `yaml:"done_state"`
	FailedState       string   `yaml:"failed_state"`
	PendingState      string   `yaml:"pending_state"`
	CanceledState     string   `yaml:"canceled_state"`

	Board       string `yaml:"board"`
	List        string `yaml:"list"`
	RunningList string `yaml:"running_list"`
	DoneList    string `yaml:"done_list"`
	FailedList  string `yaml:"failed_list"`
	PendingList string `yaml:"pending_list"`
	KeyEnv      string `yaml:"key_env"`
}

func (s SourceConfig) WriteBackEnabled() bool {
	if s.WriteBack == nil {
		return true
	}
	return *s.WriteBack
}

func (s SourceConfig) CommentEnabled() bool {
	if s.Comment == nil {
		return true
	}
	return *s.Comment
}

func (c *CollectionConfig) applyDefaults() {
	if c == nil {
		return
	}
	c.Owner = strings.TrimSpace(c.Owner)
	if c.Owner == "" {
		c.Owner = "auto"
	}
	c.Groups = strings.TrimSpace(c.Groups)
	if c.Groups == "" {
		c.Groups = "auto"
	}
	c.Others = strings.TrimSpace(c.Others)
	if c.Others == "" {
		c.Others = "auto"
	}
	c.ApprovalLabel = strings.TrimSpace(c.ApprovalLabel)
	if c.ApprovalLabel == "" {
		c.ApprovalLabel = "aiw:approved"
	}
	if c.CacheTTL == 0 {
		c.CacheTTL = Duration(5 * time.Minute)
	}
}

type WorkspaceConfig struct {
	DefaultRepo        string              `yaml:"default_repo"`
	RepoMap            map[string]string   `yaml:"repo_map"`
	TestCommands       []string            `yaml:"test_commands"`
	Gates              map[string]GateMode `yaml:"gates"`
	MaxTestConcurrency int                 `yaml:"max_test_concurrency"`
}

func (w WorkspaceConfig) GateModeFor(name string) GateMode {
	if w.Gates != nil {
		if mode, ok := w.Gates[name]; ok {
			return mode
		}
	}
	switch name {
	case "intake":
		return GatePolicy
	case "spec", "plan":
		return GateAuto
	default:
		return GateAuto
	}
}

type CodebaseConfig struct {
	Path         string   `yaml:"path"`
	Remote       string   `yaml:"remote"`
	Branch       string   `yaml:"branch"`
	TestCommands []string `yaml:"test_commands"`
	LintCommands []string `yaml:"lint_commands"`
}

// CleanupConfig controla a limpeza automática de worktrees/branches locais
// após uma run succeeded com entrega confirmada como merged. Defaults são
// seguros: nada roda sem enabled=true.
type CleanupConfig struct {
	Enabled      bool      `yaml:"enabled"`
	OnSuccess    *bool     `yaml:"on_success"`
	Interval     *Duration `yaml:"interval"`
	KeepBranches bool      `yaml:"keep_branches"`
	Force        bool      `yaml:"force"`
}

// OnSuccessEnabled distingue ausência (default true) de false explícito.
func (c CleanupConfig) OnSuccessEnabled() bool {
	if c.OnSuccess == nil {
		return true
	}
	return *c.OnSuccess
}

// IntervalValue devolve o intervalo efetivo da varredura. Ausência usa 10m;
// 0 explícito desabilita.
func (c CleanupConfig) IntervalValue() time.Duration {
	if c.Interval == nil {
		return 10 * time.Minute
	}
	return c.Interval.Std()
}

type Config struct {
	Engines       map[string]EngineConfig `yaml:"engines"`
	Defaults      Defaults                `yaml:"defaults"`
	Stages        map[string]StageConfig  `yaml:"stages"`
	Telemetry     TelemetryConfig         `yaml:"telemetry"`
	Tasks         *SourceConfig           `yaml:"tasks,omitempty"`
	Codebase      CodebaseConfig          `yaml:"codebase"`
	Sources       map[string]SourceConfig `yaml:"sources"`
	DefaultSource string                  `yaml:"default_source"`
	Workspace     WorkspaceConfig         `yaml:"workspace"`
	Intake        IntakeConfig            `yaml:"intake"`
	Delivery      DeliveryConfig          `yaml:"delivery"`
	Dependencies  DependenciesConfig      `yaml:"dependencies"`
	Cleanup       CleanupConfig           `yaml:"cleanup"`
	SelfUpdate    SelfUpdateConfig        `yaml:"self_update"`
	Network       NetworkConfig           `yaml:"network"`
	// EnvFile é o caminho relativo à raiz do arquivo de variáveis de ambiente
	// repassadas a testes e engines. Vazio desliga o recurso.
	EnvFile string `yaml:"env_file,omitempty"`

	// Warnings acumula avisos de chaves desconhecidas do YAML e de
	// migração/normalização. Não é serializado e não é editável pelo
	// internal/configedit.
	Warnings []string `yaml:"-"`

	Path string `yaml:"-"`
	Root string `yaml:"-"`
}

const DefaultConfigPath = ".aiw/config.yaml"

func Load(root, explicitPath string) (*Config, error) {
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		root = wd
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	path := explicitPath
	if path == "" {
		path = filepath.Join(absRoot, DefaultConfigPath)
	}
	cfg := &Config{Path: path, Root: absRoot}

	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("lendo config %s: %w", path, err)
		}
		if err := cfg.Normalize(); err != nil {
			return nil, fmt.Errorf("config inválida em %s: %w", path, err)
		}
		if err := cfg.Validate(); err != nil {
			return nil, fmt.Errorf("config inválida em %s: %w", path, err)
		}
		return cfg, nil
	}

	parsed, err := ParseBytes(absRoot, data)
	if err != nil {
		return nil, fmt.Errorf("config inválida em %s: %w", path, err)
	}
	parsed.Path = path
	return parsed, nil
}

// ParseBytes interpreta um config YAML bruto aplicando expansão de ambiente,
// defaults e validação. Não grava nada em disco.
func ParseBytes(root string, data []byte) (*Config, error) {
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		root = wd
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cfg := &Config{Root: absRoot}
	expanded := os.ExpandEnv(string(data))
	if err := validateLintCommandsYAML(expanded); err != nil {
		return nil, fmt.Errorf("config inválida: %w", err)
	}
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("config inválida: %w", err)
	}
	cfg.detectUnknownKeys(expanded)
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validateLintCommandsYAML garante que codebase.lint_commands, quando
// presente, seja uma sequência de textos sem coerção de números/booleanos.
func validateLintCommandsYAML(data string) error {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(data), &root); err != nil {
		return err
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return nil
	}
	doc := root.Content[0]
	codebase := yamlMappingValue(doc, "codebase")
	if codebase == nil || codebase.Kind != yaml.MappingNode {
		return nil
	}
	lint := yamlMappingValue(codebase, "lint_commands")
	if lint == nil {
		return nil
	}
	if lint.Kind != yaml.SequenceNode {
		return fmt.Errorf("codebase.lint_commands: esperado lista de textos")
	}
	for i, item := range lint.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return fmt.Errorf("codebase.lint_commands[%d]: esperado texto", i)
		}
	}
	return nil
}

func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Kind == yaml.ScalarNode && node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func (c *Config) applyDefaults() {
	if c.Engines == nil {
		c.Engines = map[string]EngineConfig{}
	}
	if _, ok := c.Engines["claude"]; !ok {
		c.Engines["claude"] = EngineConfig{Driver: "claude", Bin: "claude"}
	}
	if _, ok := c.Engines["opencode"]; !ok {
		c.Engines["opencode"] = EngineConfig{Driver: "opencode", Bin: "opencode"}
	}
	if _, ok := c.Engines["fake"]; !ok {
		c.Engines["fake"] = EngineConfig{Driver: "fake"}
	}
	for name, ec := range c.Engines {
		if ec.Driver == "" {
			ec.Driver = name
		}
		if ec.Bin == "" {
			switch ec.Driver {
			case "claude":
				ec.Bin = "claude"
			case "opencode":
				ec.Bin = "opencode"
			}
		}
		c.Engines[name] = ec
	}

	if c.Defaults.Engine == "" {
		c.Defaults.Engine = "opencode"
	}
	if c.Defaults.Timeout == 0 {
		c.Defaults.Timeout = Duration(30 * time.Minute)
	}
	if c.Defaults.BudgetUSD == 0 {
		c.Defaults.BudgetUSD = 5
	}
	if c.Defaults.MaxTestRetries == 0 {
		c.Defaults.MaxTestRetries = 1
	}
	if c.Defaults.MaxReviewRounds == 0 {
		c.Defaults.MaxReviewRounds = 2
	}

	if c.Defaults.MaxGateRounds == 0 {
		c.Defaults.MaxGateRounds = 2
	}
	if c.Defaults.Workers == 0 {
		c.Defaults.Workers = 2
	}
	if c.Defaults.Interval == 0 {
		c.Defaults.Interval = Duration(time.Minute)
	}
	if c.Defaults.ControlWorkers <= 0 {
		c.Defaults.ControlWorkers = 1
	}
	if c.Defaults.ClaimTTL == 0 {
		c.Defaults.ClaimTTL = Duration(2 * time.Hour)
	}

	if c.Telemetry.Provider == "" {
		c.Telemetry.Provider = "noop"
	}
	if c.Telemetry.Host == "" {
		c.Telemetry.Host = "http://localhost:3000"
	}
	if c.Telemetry.Capture == "" {
		c.Telemetry.Capture = "full"
	}

	if c.Sources == nil {
		c.Sources = map[string]SourceConfig{}
	}
	if len(c.Sources) == 0 {
		if c.Tasks != nil {
			name := strings.TrimSpace(c.Tasks.Driver)
			if name == "" {
				name = "folder"
			}
			c.Sources[name] = *c.Tasks
		} else {
			c.Sources["folder"] = SourceConfig{Driver: "folder", Path: "./tasks", DoneDir: "./tasks/done", FailedDir: "./tasks/failed"}
		}
	}
	for name, sc := range c.Sources {
		if sc.Driver == "" {
			sc.Driver = name
		}
		if sc.Driver == "folder" {
			if sc.Path == "" {
				sc.Path = "./tasks"
			}
			if sc.DoneDir == "" {
				sc.DoneDir = "./tasks/done"
			}
			if sc.FailedDir == "" {
				sc.FailedDir = "./tasks/failed"
			}
		}
		if sc.Collection != nil {
			sc.Collection.applyDefaults()
		}
		c.Sources[name] = sc
	}
	if c.DefaultSource == "" {
		if len(c.Sources) == 1 {
			for name := range c.Sources {
				c.DefaultSource = name
			}
		} else if _, ok := c.Sources["folder"]; ok {
			c.DefaultSource = "folder"
		}
	}

	if strings.TrimSpace(c.Delivery.Mode) == "" {
		switch {
		case c.Delivery.PR == nil:
			c.Delivery.Mode = "auto"
		case *c.Delivery.PR:
			c.Delivery.Mode = "pr"
		default:
			c.Delivery.Mode = "local"
		}
	}

	if c.Stages == nil {
		c.Stages = map[string]StageConfig{}
	}
	if c.Workspace.MaxTestConcurrency == 0 {
		c.Workspace.MaxTestConcurrency = 1
	}
	if c.Intake.RiskLabels == nil {
		c.Intake.RiskLabels = []string{"risk:high", "security", "db-migration"}
	}
	if c.Intake.MinDescriptionChars == 0 {
		c.Intake.MinDescriptionChars = 10
	}
	rawScopeMode := strings.TrimSpace(c.Intake.ScopeMode)
	switch strings.ToLower(rawScopeMode) {
	case "":
		c.Intake.ScopeMode = ScopeModeOff
	case ScopeModeOff, ScopeModeClassify, ScopeModeShortcut:
		c.Intake.ScopeMode = strings.ToLower(rawScopeMode)
	default:
		c.Intake.ScopeMode = ScopeModeOff
		c.addWarning(fmt.Sprintf("intake.scope_mode inválido %q (use off, classify ou shortcut); usando off", rawScopeMode))
	}
	if c.Delivery.Merge == "" {
		c.Delivery.Merge = "manual"
	}
	if c.Delivery.Method == "" {
		c.Delivery.Method = "squash"
	}
	if c.Delivery.CITimeout == 0 {
		c.Delivery.CITimeout = Duration(30 * time.Minute)
	}
	if c.Delivery.CIPollInterval == 0 {
		c.Delivery.CIPollInterval = Duration(10 * time.Second)
	}
	if c.Delivery.MaxFixRounds == 0 {
		c.Delivery.MaxFixRounds = 3
	}
	if c.Delivery.GuidedRounds == 0 {
		c.Delivery.GuidedRounds = 1
	}
	if len(c.Delivery.CIFixChecks) == 0 {
		c.Delivery.CIFixChecks = []string{"verify"}
	}
	if c.Delivery.MaxCIFixRounds == 0 {
		c.Delivery.MaxCIFixRounds = 3
	}
	if c.Delivery.MergeConcurrency == 0 {
		c.Delivery.MergeConcurrency = 1
	}
	if c.Delivery.ExternalReview == "" {
		c.Delivery.ExternalReview = "ignore"
	}
	if c.Delivery.ExternalReply == "" {
		c.Delivery.ExternalReply = "auto_unless_conflict"
	}
	if c.Delivery.ResolveConflicts == "" {
		c.Delivery.ResolveConflicts = "auto"
	}
	if c.Delivery.ConflictMaxRounds == 0 {
		c.Delivery.ConflictMaxRounds = 2
	}
	if strings.TrimSpace(c.Delivery.ResumePolicy) == "" {
		c.Delivery.ResumePolicy = "refresh"
	}
	c.Dependencies.StartAfter = strings.ToLower(strings.TrimSpace(c.Dependencies.StartAfter))
	if c.Dependencies.StartAfter == "" {
		c.Dependencies.StartAfter = "done"
	}
	c.Delivery.PRMeta = strings.TrimSpace(c.Delivery.PRMeta)
	if c.Delivery.PRMeta == "" {
		c.Delivery.PRMeta = "fixed"
	}
	c.Delivery.BranchPrefix = strings.TrimSpace(c.Delivery.BranchPrefix)
	if c.Delivery.BranchPrefix == "" {
		c.Delivery.BranchPrefix = "aiw"
	}
	if c.Delivery.ReviewersCount == 0 {
		c.Delivery.ReviewersCount = 2
	}

	// cleanup: preencher somente ponteiros nil para preservar on_success=false
	// e interval=0 explícitos.
	if c.Cleanup.OnSuccess == nil {
		onSuccess := true
		c.Cleanup.OnSuccess = &onSuccess
	}
	if c.Cleanup.Interval == nil {
		interval := Duration(10 * time.Minute)
		c.Cleanup.Interval = &interval
	}

	if c.Network.Enabled == nil {
		enabled := true
		c.Network.Enabled = &enabled
	}
	if c.Network.Timeout == 0 {
		c.Network.Timeout = Duration(30 * time.Second)
	}
	if c.Network.MaxRetries == 0 {
		c.Network.MaxRetries = 5
	}
	if c.Network.InitialBackoff == 0 {
		c.Network.InitialBackoff = Duration(5 * time.Second)
	}
	if c.Network.MaxBackoff == 0 {
		c.Network.MaxBackoff = Duration(5 * time.Minute)
	}
	if c.Network.Jitter == nil {
		jitter := 0.2
		c.Network.Jitter = &jitter
	}
	if c.Network.HealthcheckInterval == 0 {
		c.Network.HealthcheckInterval = Duration(30 * time.Second)
	}
	c.Network.HealthcheckTarget = strings.TrimSpace(c.Network.HealthcheckTarget)
}

func (c *Config) Validate() error {
	if _, err := envfile.NormalizePath(c.EnvFile); err != nil {
		return fmt.Errorf("env_file inválido: %w", err)
	}
	if _, ok := c.Engines[c.Defaults.Engine]; !ok {
		return fmt.Errorf("engine padrão %q não está configurado", c.Defaults.Engine)
	}
	stageNames := make([]string, 0, len(c.Stages))
	for stage := range c.Stages {
		stageNames = append(stageNames, stage)
	}
	sort.Strings(stageNames)
	for _, stage := range stageNames {
		sc := c.Stages[stage]
		if sc.Engine != "" {
			if _, ok := c.Engines[sc.Engine]; !ok {
				return fmt.Errorf("engine %q do estágio %q não está configurado", sc.Engine, stage)
			}
		}
		if sc.Agent != "" || sc.agentSet {
			agent, err := NormalizeStageAgent(sc.Agent)
			if err != nil {
				return fmt.Errorf("stages.%s.agent: %w", stage, err)
			}
			if agent != sc.Agent {
				sc.Agent = agent
			}
		}
		if sc.MCP != nil {
			normalized, err := NormalizeStageMCP(sc.MCP)
			if err != nil {
				return fmt.Errorf("stages.%s.mcp: %w", stage, err)
			}
			sc.MCP = normalized
			engineName := c.StageEngine(stage)
			ec, err := c.EngineConfig(engineName)
			if err != nil {
				return fmt.Errorf("stages.%s.mcp: %w", stage, err)
			}
			if err := ValidateStageMCPList(stage, engineName, ec, normalized); err != nil {
				return err
			}
		}
		if len(sc.Substeps) > 0 {
			if stage != "deliver" {
				c.addWarning(fmt.Sprintf("stages.%s.substeps ignorado (substeps só se aplicam a stages.deliver)", stage))
			} else {
				substepNames := make([]string, 0, len(sc.Substeps))
				for name := range sc.Substeps {
					substepNames = append(substepNames, name)
				}
				sort.Strings(substepNames)
				for _, name := range substepNames {
					sub := sc.Substeps[name]
					if !IsDeliverSubstep(name) {
						c.addWarning(fmt.Sprintf(
							"stages.deliver.substeps.%s desconhecido (nomes válidos: %s)",
							name, strings.Join(DeliverSubstepNames(), ", "),
						))
						continue
					}
					if sub.Agent != "" || sub.agentSet {
						agent, err := NormalizeStageAgent(sub.Agent)
						if err != nil {
							return fmt.Errorf("stages.deliver.substeps.%s.agent: %w", name, err)
						}
						sub.Agent = agent
					}
					if sub.MCP != nil {
						normalized, err := NormalizeStageMCP(sub.MCP)
						if err != nil {
							return fmt.Errorf("stages.deliver.substeps.%s.mcp: %w", name, err)
						}
						sub.MCP = normalized
						engineName := c.StageEngine("deliver")
						ec, err := c.EngineConfig(engineName)
						if err != nil {
							return fmt.Errorf("stages.deliver.substeps.%s.mcp: %w", name, err)
						}
						if err := ValidateMCPListAtPath(fmt.Sprintf("stages.deliver.substeps.%s.mcp", name), engineName, ec, normalized); err != nil {
							return err
						}
					}
					sc.Substeps[name] = sub
				}
			}
		}
		c.Stages[stage] = sc
	}
	for engineName, ec := range c.Engines {
		for model, pricing := range ec.Pricing {
			if pricing.InputPerMTok < 0 || pricing.OutputPerMTok < 0 {
				return fmt.Errorf(
					"engines.%s.pricing.%s: valores de pricing não podem ser negativos",
					engineName, model,
				)
			}
		}
	}
	engineNames := make([]string, 0, len(c.Engines))
	for engineName := range c.Engines {
		engineNames = append(engineNames, engineName)
	}
	sort.Strings(engineNames)
	for _, engineName := range engineNames {
		ec := c.Engines[engineName]
		serverNames := make([]string, 0, len(ec.MCP))
		for serverName := range ec.MCP {
			serverNames = append(serverNames, serverName)
		}
		sort.Strings(serverNames)
		for _, serverName := range serverNames {
			if err := ValidateMCPServer(engineName, serverName, ec.MCP[serverName]); err != nil {
				return err
			}
		}
	}
	if c.Defaults.DrainTimeout != nil {
		value := c.Defaults.DrainTimeout.Std()
		if value <= 0 {
			return fmt.Errorf("defaults.drain_timeout precisa ser > 0 (recebido %s)", value)
		}
		if value > time.Hour {
			return fmt.Errorf("defaults.drain_timeout não pode exceder 1h (recebido %s)", value)
		}
	}
	if c.Defaults.ReviewMaxDiffBytes != nil && *c.Defaults.ReviewMaxDiffBytes <= 0 {
		return fmt.Errorf("defaults.review_max_diff_bytes precisa ser > 0 (recebido %d)", *c.Defaults.ReviewMaxDiffBytes)
	}
	if len(c.Sources) != 1 {
		return fmt.Errorf("config inválida: esperava exatamente 1 source, encontrados %d", len(c.Sources))
	}
	if _, ok := c.Sources[c.DefaultSource]; !ok {
		return fmt.Errorf("fonte padrão %q não está configurada", c.DefaultSource)
	}
	for name, sc := range c.Sources {
		if sc.Collection == nil {
			continue
		}
		if sc.Driver != "github" {
			return fmt.Errorf("sources.%s.collection só é suportado com driver github (driver atual %q)", name, sc.Driver)
		}
		for field, value := range map[string]string{
			"owner":  sc.Collection.Owner,
			"groups": sc.Collection.Groups,
			"others": sc.Collection.Others,
		} {
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "auto", "manual", "deny":
			default:
				return fmt.Errorf("sources.%s.collection.%s inválido %q (use auto, manual ou deny)", name, field, value)
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.Mode)) {
	case "auto", "pr", "local", "none":
	default:
		return fmt.Errorf("delivery.mode inválido %q (use auto, pr, local ou none)", c.Delivery.Mode)
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.Merge)) {
	case "manual", "auto", "delegated":
	default:
		return fmt.Errorf("delivery.merge inválido %q (use manual, auto ou delegated)", c.Delivery.Merge)
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.ExternalReview)) {
	case "ignore", "consume", "require":
	default:
		return fmt.Errorf("delivery.external_review inválido %q (use ignore, consume ou require)", c.Delivery.ExternalReview)
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.ExternalReply)) {
	case "auto", "auto_unless_conflict", "never":
	default:
		return fmt.Errorf("delivery.external_reply inválido %q (use auto, auto_unless_conflict ou never)", c.Delivery.ExternalReply)
	}
	if len(c.Delivery.ExternalReviewBots) > 0 {
		bots, err := NormalizeReviewersList(c.Delivery.ExternalReviewBots)
		if err != nil {
			return fmt.Errorf("delivery.external_review_bots: %w", err)
		}
		c.Delivery.ExternalReviewBots = bots
	}
	if len(c.Delivery.ExternalReviewBotCommands) > 0 {
		commands, err := NormalizeExternalReviewBotCommands(c.Delivery.ExternalReviewBotCommands)
		if err != nil {
			return fmt.Errorf("delivery.external_review_bot_commands: %w", err)
		}
		c.Delivery.ExternalReviewBotCommands = commands
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.ResolveConflicts)) {
	case "auto", "off":
	default:
		return fmt.Errorf("delivery.resolve_conflicts inválido %q (use auto ou off)", c.Delivery.ResolveConflicts)
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.ResumePolicy)) {
	case "off", "wait", "rerun", "refresh":
	default:
		return fmt.Errorf("delivery.resume_policy inválido %q (use off, wait, rerun ou refresh)", c.Delivery.ResumePolicy)
	}
	if c.Delivery.BaseUpdate.DefaultBranch != nil {
		if _, err := NormalizeBaseUpdatePolicy(BaseUpdatePath(BaseUpdateKindDefaultBranch), *c.Delivery.BaseUpdate.DefaultBranch); err != nil {
			return err
		}
	}
	if c.Delivery.BaseUpdate.Stacked != nil {
		if _, err := NormalizeBaseUpdatePolicy(BaseUpdatePath(BaseUpdateKindStacked), *c.Delivery.BaseUpdate.Stacked); err != nil {
			return err
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.PRMeta)) {
	case "", "fixed", "agent":
	default:
		return fmt.Errorf("delivery.pr_meta inválido %q (use fixed ou agent)", c.Delivery.PRMeta)
	}
	switch strings.ToLower(strings.TrimSpace(c.Delivery.BranchPrefix)) {
	case "", "aiw", "type":
	default:
		return fmt.Errorf("delivery.branch_prefix inválido %q (use aiw ou type)", c.Delivery.BranchPrefix)
	}
	switch strings.ToLower(strings.TrimSpace(c.Dependencies.StartAfter)) {
	case "", "done", "pr_open", "pr_approved":
	default:
		return fmt.Errorf("dependencies.start_after inválido %q (use done, pr_open ou pr_approved)", c.Dependencies.StartAfter)
	}
	if c.Delivery.PollInterval != nil && c.Delivery.PollInterval.Std() < 0 {
		return fmt.Errorf("delivery.poll_interval não pode ser negativo")
	}
	if c.Delivery.MaxAddedLines != nil && *c.Delivery.MaxAddedLines < 0 {
		return fmt.Errorf("delivery.max_added_lines não pode ser negativo")
	}
	if c.Delivery.GuidedRounds < 0 {
		return fmt.Errorf("delivery.guided_rounds não pode ser negativo")
	}
	if err := c.Delivery.Reviewers.Validate(); err != nil {
		return err
	}
	if c.Delivery.ReviewersCount < 0 {
		return fmt.Errorf("delivery.reviewers_count inválido %d (use >= 0; 0 normaliza para 2)", c.Delivery.ReviewersCount)
	}
	if err := validateCheckPatterns(c.Delivery.CIFixChecks); err != nil {
		return err
	}
	if err := validateCIFixTestPatterns(c.Delivery.CIFixTestFiles); err != nil {
		return err
	}
	if c.Cleanup.IntervalValue() < 0 {
		return fmt.Errorf("cleanup.interval não pode ser negativo")
	}
	if c.Network.EnabledValue() {
		if c.Network.MaxRetries < 1 {
			return fmt.Errorf("network.max_retries inválido %d (use >= 1)", c.Network.MaxRetries)
		}
		if c.Network.Timeout <= 0 {
			return fmt.Errorf("network.timeout precisa ser > 0")
		}
		if c.Network.InitialBackoff <= 0 {
			return fmt.Errorf("network.initial_backoff precisa ser > 0")
		}
		if c.Network.MaxBackoff < c.Network.InitialBackoff {
			return fmt.Errorf("network.max_backoff (%s) não pode ser menor que initial_backoff (%s)", c.Network.MaxBackoff.Std(), c.Network.InitialBackoff.Std())
		}
		jitter := c.Network.JitterValue()
		if jitter < 0 || jitter > 1 {
			return fmt.Errorf("network.jitter inválido %v (use entre 0 e 1)", jitter)
		}
		if c.Network.HealthcheckInterval <= 0 {
			return fmt.Errorf("network.healthcheck_interval precisa ser > 0")
		}
	}
	return nil
}

func (c *Config) DataDir() string {
	return filepath.Join(c.Root, ".aiw")
}

func (c *Config) RunsDir() string {
	return filepath.Join(c.DataDir(), "runs")
}

func (c *Config) QueueDir() string {
	return filepath.Join(c.DataDir(), "queue")
}

func (c *Config) StateDir() string {
	return filepath.Join(c.DataDir(), "state")
}

func (c *Config) WorktreesDir() string {
	return filepath.Join(c.DataDir(), "worktrees")
}

func (c *Config) SourceConfig(name string) (SourceConfig, error) {
	if name == "" {
		name = c.DefaultSource
	}
	sc, ok := c.Sources[name]
	if !ok {
		return SourceConfig{}, fmt.Errorf("fonte %q não configurada", name)
	}
	return sc, nil
}

// SourceAlias resolve --source para o único tasks deste root. Diferente de
// SourceConfig, ele carrega a invariante "exatamente 1 source" e é o helper
// estrito usado pelo CLI.
func (c *Config) SourceAlias(name string) (string, error) {
	if len(c.Sources) != 1 {
		return "", fmt.Errorf("config inválida: esperava exatamente 1 source, encontrados %d", len(c.Sources))
	}
	var only string
	for key := range c.Sources {
		only = key
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return only, nil
	}
	if name != only {
		return "", fmt.Errorf("fonte %q não existe; o tasks deste root é %q", name, only)
	}
	return only, nil
}

// TestCommands retorna os comandos de teste do codebase. Workspace.TestCommands
// é legado e só é lido pela migração em Normalize.
func (c *Config) TestCommands() []string {
	if c == nil {
		return nil
	}
	return c.Codebase.TestCommands
}

// LintCommands retorna os comandos de lint/pré-PR locais do codebase.
func (c *Config) LintCommands() []string {
	if c == nil {
		return nil
	}
	return c.Codebase.LintCommands
}

func (c *Config) EngineConfig(name string) (EngineConfig, error) {
	if name == "" {
		name = c.Defaults.Engine
	}
	ec, ok := c.Engines[name]
	if !ok {
		return EngineConfig{}, fmt.Errorf("engine %q não configurado", name)
	}
	return ec, nil
}

// NormalizeStageAgent normaliza e valida o nome do agente de um estágio. O
// erro nunca ecoa o valor bruto recebido.
func NormalizeStageAgent(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("agente não pode ser vazio")
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", fmt.Errorf("nome de agente inválido (não use espaços nem caracteres de controle)")
		}
	}
	return trimmed, nil
}

// NormalizeStageMCP normaliza a allowlist de MCPs de um estágio. nil permanece
// nil (campo ausente); slice não-nil vazio permanece não-nil (restrição
// explícita a nenhum MCP). Itens recebem trim; vazios e duplicatas falham.
func NormalizeStageMCP(names []string) ([]string, error) {
	if names == nil {
		return nil, nil
	}
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("nome de servidor MCP vazio não é permitido")
		}
		if seen[trimmed] {
			return nil, fmt.Errorf("servidor MCP %q duplicado", trimmed)
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out, nil
}

// IsResearchStage identifica os estágios de investigação que usam o perfil
// research.
func IsResearchStage(stage string) bool {
	switch stage {
	case "intake", "requirements", "architect":
		return true
	default:
		return false
	}
}

// StageProfile devolve o perfil efetivo do estágio.
func StageProfile(stage string) string {
	if IsResearchStage(stage) {
		return "research"
	}
	return "default"
}

// EngineDriver devolve o driver efetivo do engine, com fallback para o nome.
func (c *Config) EngineDriver(engineName string) string {
	if ec, ok := c.Engines[engineName]; ok && strings.TrimSpace(ec.Driver) != "" {
		return strings.TrimSpace(ec.Driver)
	}
	return engineName
}

// StageAgentForEngine devolve o agente efetivo do estágio para o engine
// resolvido. Configuração explícita tem precedência; nos estágios de pesquisa
// com driver opencode o default é aiw-research.
func (c *Config) StageAgentForEngine(stage, engineName string) string {
	if sc, ok := c.Stages[stage]; ok {
		if agent := strings.TrimSpace(sc.Agent); agent != "" {
			return agent
		}
	}
	if IsResearchStage(stage) && c.EngineDriver(engineName) == "opencode" {
		return "aiw-research"
	}
	return ""
}

func sortedMCPNames(values []string) []string {
	names := make([]string, 0, len(values))
	for _, name := range values {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			names = append(names, trimmed)
		}
	}
	sort.Strings(names)
	return names
}

// StageMCPAllowlist devolve a allowlist efetiva de MCP do estágio e se há
// restrição. Todos os estágios são restritos por padrão: mcp ausente devolve
// lista vazia restrita (nenhum MCP); mcp explícito restringe aos nomes listados,
// inclusive mcp: [] (nenhum MCP). Pesquisa (intake/requirements/architect) e
// external-sync mantêm o mesmo comportamento restrito.
func (c *Config) StageMCPAllowlist(stage string) ([]string, bool) {
	if sc, ok := c.Stages[stage]; ok && sc.MCP != nil {
		return sortedMCPNames(sc.MCP), true
	}
	return []string{}, true
}

// DeliverSubstep devolve o substep configurado em stages.deliver.substeps.<name>.
// Nomes fora dos 5 válidos nunca são aplicados.
func (c *Config) DeliverSubstep(name string) (DeliverSubstepConfig, bool) {
	if !IsDeliverSubstep(name) {
		return DeliverSubstepConfig{}, false
	}
	sc, ok := c.Stages["deliver"]
	if !ok || sc.Substeps == nil {
		return DeliverSubstepConfig{}, false
	}
	sub, ok := sc.Substeps[name]
	return sub, ok
}

// DeliverMCPAllowlist devolve a allowlist efetiva de uma chamada de entrega:
// substep.mcp explícito (inclusive []) > stages.deliver.mcp explícito > default
// restrito []. Sempre retorna restricted=true.
func (c *Config) DeliverMCPAllowlist(name string) ([]string, bool) {
	if sub, ok := c.DeliverSubstep(name); ok && sub.MCP != nil {
		return sortedMCPNames(sub.MCP), true
	}
	return c.StageMCPAllowlist("deliver")
}

// DeliverAgentForEngine devolve o agente efetivo de uma chamada de entrega:
// substep.agent não vazio > stages.deliver.agent > default do estágio de billing
// deliver (vazio fora de pesquisa).
func (c *Config) DeliverAgentForEngine(name, engineName string) string {
	if sub, ok := c.DeliverSubstep(name); ok {
		if agent := strings.TrimSpace(sub.Agent); agent != "" {
			return agent
		}
	}
	return c.StageAgentForEngine("deliver", engineName)
}

// DeliverModelOverride devolve o override de model do substep de entrega. Vazio
// ou ausente significa "sem override" (ok=false).
func (c *Config) DeliverModelOverride(name string) (string, bool) {
	sub, ok := c.DeliverSubstep(name)
	if !ok || sub.Model == "" {
		return "", false
	}
	return sub.Model, true
}

// ValidateMCPListAtPath valida a allowlist normalizada contra os servidores
// configurados no engine informado usando path como prefixo do erro (ex.:
// "stages.deliver.substeps.pr.mcp"). Erros citam apenas path e nome do servidor,
// nunca headers/environment/URL.
func ValidateMCPListAtPath(path, engineName string, ec EngineConfig, names []string) error {
	for _, name := range names {
		if _, ok := ec.MCP[name]; !ok {
			return fmt.Errorf("%s: servidor %q não configurado em engines.%s.mcp", path, name, engineName)
		}
	}
	return nil
}

// ValidateStageMCPList valida a allowlist normalizada contra os servidores
// configurados no engine informado. Erros citam apenas path e nome do servidor,
// nunca headers/environment/URL.
func ValidateStageMCPList(stage, engineName string, ec EngineConfig, names []string) error {
	return ValidateMCPListAtPath(fmt.Sprintf("stages.%s.mcp", stage), engineName, ec, names)
}

func (c *Config) StageEngine(stage string) string {
	if sc, ok := c.Stages[stage]; ok && sc.Engine != "" {
		return sc.Engine
	}
	return c.Defaults.Engine
}

func (c *Config) StageModel(stage string) string {
	if sc, ok := c.Stages[stage]; ok && sc.Model != "" {
		return sc.Model
	}
	ec, err := c.EngineConfig(c.StageEngine(stage))
	if err != nil {
		return ""
	}
	return ec.Model
}

// EnvFileEnabled informa se env_file está configurado.
func (c *Config) EnvFileEnabled() bool {
	return c != nil && strings.TrimSpace(c.EnvFile) != ""
}

// LoadEnvFile lê e valida o env_file uma única vez, devolvendo um snapshot
// imutável. Sem env_file devolve nil, nil.
func (c *Config) LoadEnvFile() (*envfile.Snapshot, error) {
	if c == nil || !c.EnvFileEnabled() {
		return nil, nil
	}
	return envfile.Load(c.Root, c.EnvFile)
}

// ResolveEnvFilePath devolve o caminho absoluto do env_file configurado.
func (c *Config) ResolveEnvFilePath() string {
	if c == nil || !c.EnvFileEnabled() {
		return ""
	}
	return filepath.Join(c.Root, c.EnvFile)
}

// ValidateEnvFile valida existência, leitura e sintaxe do env_file, se
// configurado. Permissões e git ficam a cargo do aiw doctor.
func (c *Config) ValidateEnvFile() error {
	if c == nil || !c.EnvFileEnabled() {
		return nil
	}
	if _, err := c.LoadEnvFile(); err != nil {
		return fmt.Errorf("env_file inválido: %w", err)
	}
	return nil
}

func (c *Config) ResolvePath(p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.Root, p)
}

// PromptDirectory retorna o diretório absoluto <codebase>/.aiw/prompts.
//
// Precedência: repoOverride explícito > codebase.path > Root (fallback
// apenas quando codebase.path está vazio em config montada à mão). Um root
// tem um único codebase; a configuração de source não influencia prompts.
// Esta função nunca retorna erro.
func (c *Config) PromptDirectory(repoOverride string) string {
	repo := ""
	if strings.TrimSpace(repoOverride) != "" {
		repo = c.ResolvePath(repoOverride)
	} else if strings.TrimSpace(c.Codebase.Path) != "" {
		repo = c.ResolvePath(c.Codebase.Path)
	}
	if repo == "" {
		repo = c.Root
	}
	if abs, err := filepath.Abs(repo); err == nil {
		repo = abs
	}
	return filepath.Join(filepath.Clean(repo), ".aiw", "prompts")
}

const DefaultConfigYAML = `engines:
  claude:
    driver: claude
    bin: claude
    max_concurrency: 1
    # mcp:
    #   linear:
    #     url: https://mcp.linear.app/mcp/readonly
    #     headers:
    #       Authorization: Bearer ${LINEAR_API_KEY}
    #   fs:
    #     type: local
    #     command: ["npx", "-y", "@modelcontextprotocol/server-filesystem", "."]
    #     cwd: .
    #     environment:
    #       API_KEY: ${API_KEY}
    permission_mode: acceptEdits
    allowed_tools:
      - Read
      - Grep
      - Glob
      - Edit
      - Write
      - "Bash(git *)"
      - "Bash(go test *)"
  opencode:
    driver: opencode
    bin: opencode
    max_concurrency: 2
    # mcp:
    #   linear:
    #     url: https://mcp.linear.app/mcp/readonly
    #     headers:
    #       Authorization: Bearer ${LINEAR_API_KEY}
    #   fs:
    #     type: local
    #     command: ["npx", "-y", "@modelcontextprotocol/server-filesystem", "."]
    #     cwd: .
    #     environment:
    #       API_KEY: ${API_KEY}
    # auto_approve: true   # apenas em worktree isolado
    # pricing:             # opt-in; usado só quando o custo reportado é 0
    #   opencode-go/deepseek-v4.1-flash:
    #     input_per_mtok: 0.14
    #     output_per_mtok: 0.28
  fake:
    driver: fake

defaults:
  engine: opencode
  timeout: 30m
  budget_usd: 5.00
  max_test_retries: 1
  max_review_rounds: 2
  max_gate_rounds: 2
  workers: 2
  interval: 1m
  claim_ttl: 2h
  # drain_timeout: 10m   # >0 e <=1h; stop/SIGINT 5m, restart 15m sem o campo
  # review_max_diff_bytes: 60000   # >0; bytes do diff inline na revisão

stages:
  intake:
    engine: claude
  requirements:
    engine: claude
  architect:
    engine: claude
  implement:
    engine: opencode
  review:
    engine: opencode

telemetry:
  provider: langfuse
  host: ${LANGFUSE_HOST}
  public_key: ${LANGFUSE_PUBLIC_KEY}
  secret_key: ${LANGFUSE_SECRET_KEY}
  capture: full
  fail_open: true
  redact_secrets: true

tasks:
  driver: folder
  path: ./tasks
  # doing_dir: ./tasks/doing   # opcional: visibilidade/claim por rename
  done_dir: ./tasks/done
  failed_dir: ./tasks/failed
  # Um root tem um único tasks. Para usar outra fonte, troque o driver e os
  # campos abaixo (mantenha apenas um bloco ativo).
  #
  # github:
  #   driver: github
  #   repo: owner/name
  #   repo_path: ../app          # checkout local correspondente
  #   state: open
  #   labels: [aiw]
  #   exclude_labels: [aiw:running, aiw:done, aiw:failed]
  #   comment: true
  #   webhook_secret_env: GITHUB_WEBHOOK_SECRET
  #   # Política de coleta por autor (opcional; sem o bloco coleta tudo o que
  #   # casa com labels/estado). Níveis: auto | manual | deny.
  #   collection:
  #     owner: auto          # autor == login autenticado
  #     groups: auto         # colaborador com push/maintain/admin
  #     others: manual       # demais autores (recomendado manual)
  #     approval_label: aiw:approved
  #     cache_ttl: 5m        # cache de login/permissão (default 5m)
  #
  # linear:
  #   driver: linear
  #   team: ENG
  #   # Opcional: restringe a coleta por responsável no servidor.
  #   # Aceita "me", e-mail ou ID de usuário (nome/display name não).
  #   assignee: me
  #   repo_path: ../app
  #   states: [Todo, "In Progress"]
  #   running_state: In Progress
  #   done_state: Done
  #   failed_state: none      # opcional: preserva o estado atual na falha
  #   pending_state: Todo
  #   canceled_state: Canceled # obrigatório para close_issue no Linear
  #   comment: true
  #
  # jira:
  #   driver: jira
  #   base_url: https://empresa.atlassian.net
  #   jql: 'project = APP AND status = "To Do" ORDER BY updated DESC'
  #   repo_path: ../app
  #   running_transition: In Progress
  #   done_transition: Done
  #   failed_transition: To Do
  #   pending_transition: To Do
  #   comment: true
  #
  # trello:
  #   driver: trello
  #   board: boardId
  #   list: "To Do"
  #   running_list: "Doing"
  #   done_list: "Done"
  #   failed_list: "Blocked"
  #   pending_list: "To Do"
  #   repo_path: ../app
  #   comment: true
  #   # key_env: TRELLO_KEY
  #   # token_env: TRELLO_TOKEN

# env_file: .aiw/env   # arquivo opcional CHAVE=valor (relativo à raiz)
codebase:
  path: .
  # remote: origin
  # branch: main
  test_commands: []
  lint_commands: []

workspace:
  default_repo: .
  max_test_concurrency: 1
  gates:
    intake: policy
    spec: auto
    plan: auto

dependencies:
  start_after: done    # done|pr_open|pr_approved

delivery:
  mode: local
  merge: manual
  method: squash
  pr_meta: fixed       # fixed|agent
  branch_prefix: aiw   # aiw|type
  require_ci: true
  required_checks: []

cleanup:
  enabled: false        # automação desligada por default
  on_success: true      # limpa após run succeeded + entrega merged
  interval: 10m         # varredura periódica do daemon; 0 desabilita
  keep_branches: false  # true = remove só o worktree
  force: false          # nunca remover worktree sujo por default

network:
  enabled: true
  timeout: 30s
  max_retries: 5
  initial_backoff: 5s
  max_backoff: 5m
  jitter: 0.2
  healthcheck_interval: 30s
  healthcheck_target: ""

intake:
  risk_labels: ["risk:high", "security", "db-migration"]
  min_description_chars: 10
  scope_mode: off      # off|classify|shortcut
`

func WriteDefault(root string, force bool) (string, error) {
	path := filepath.Join(root, DefaultConfigPath)
	if !force {
		if _, err := os.Stat(path); err == nil {
			return path, fmt.Errorf("config já existe em %s (use --force para sobrescrever)", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, err
	}
	if err := os.WriteFile(path, []byte(DefaultConfigYAML), 0o644); err != nil {
		return path, err
	}
	return path, nil
}
