package pipeline

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	hostgithub "github.com/donwellus/aiw/internal/host/github"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

const (
	externalSyncDecisionAbsorb   = "ABSORB"
	externalSyncDecisionConflict = "CONFLICT"

	externalSyncAnalysisModeModel    = "model"
	externalSyncAnalysisModeBaseOnly = "base_only"

	externalSyncReasonBaseOnly          = "base_only"
	externalSyncReasonConflict          = "conflict"
	externalSyncReasonAnalysisInvalid   = "analysis_invalid"
	externalSyncReasonAuthorPermission  = "author_permission"
	externalSyncReasonAuthorUnresolved  = "author_unresolved"
	externalSyncReasonWorkflowChanged   = "workflow_changed"
	externalSyncBaseOnlyReasonText      = "apenas incorporação da base"
	externalSyncMaxMessageBytes         = 2000
	externalSyncMaxDiffBytes            = 48000
	externalSyncWorkflowProtectedPrefix = ".github/workflows"
)

type externalSyncAnalysis struct {
	Decision     string
	AnalysisMode string
	ReasonCode   string
	Reason       string
	ModelReason  string
	Summary      string
	Commits      []ExternalSyncCommit
	Files        []string
	ArtifactPath string
	OldHead      string
	NewHead      string
	RemoteHead   string
	Strategy     string
}

func isExternalSyncAnalysisPaused(st *ExternalSyncState) bool {
	if st == nil {
		return false
	}
	if strings.TrimSpace(st.Status) != externalSyncStatusPaused {
		return false
	}
	switch strings.TrimSpace(st.ReasonCode) {
	case externalSyncReasonConflict,
		externalSyncReasonAnalysisInvalid,
		externalSyncReasonAuthorPermission,
		externalSyncReasonAuthorUnresolved,
		externalSyncReasonWorkflowChanged:
		return true
	}
	return st.Decision == externalSyncDecisionConflict && st.AnalysisMode == externalSyncAnalysisModeModel
}

func (p *Pipeline) analyzeExternalCommits(ctx context.Context, run *RunState, wt *worktree.Worktree, trace telemetry.Trace, oldHead, newHead, remoteHead, strategy string) (*externalSyncAnalysis, error) {
	analysis := &externalSyncAnalysis{
		OldHead:    oldHead,
		NewHead:    newHead,
		RemoteHead: remoteHead,
		Strategy:   strategy,
	}
	baseTip := ""
	if baseRef := baseBranch(ctx, run); strings.TrimSpace(baseRef) != "" {
		if resolved, err := wt.ResolveBase(ctx, baseRef); err == nil {
			baseTip = strings.TrimSpace(resolved)
		} else if p.Log != nil {
			p.Log.Warn("falha ao resolver base para análise de commits externos", "error", err)
		}
	}
	rawCommits, err := wt.CommitsInRange(ctx, oldHead, remoteHead, baseTip)
	if err != nil {
		return nil, err
	}
	files, err := wt.DiffNames(ctx, oldHead, newHead)
	if err != nil {
		return nil, err
	}
	commitFiles := make([]string, 0, len(rawCommits))
	for _, commit := range rawCommits {
		commitFiles = append(commitFiles, commit.Files...)
	}
	files = mergeExternalSyncFiles(files, commitFiles)
	analysis.Files = files
	analysis.Commits = externalSyncCommitsFromWorktree(rawCommits, nil)

	if baseTip != "" {
		baseOnly, berr := wt.IsBaseOnlyExternalUpdate(ctx, oldHead, newHead, baseTip)
		if berr != nil {
			if p.Log != nil {
				p.Log.Warn("falha ao detectar atualização base-only", "error", berr)
			}
			baseOnly = false
		}
		if baseOnly {
			analysis.Decision = externalSyncDecisionAbsorb
			analysis.AnalysisMode = externalSyncAnalysisModeBaseOnly
			analysis.ReasonCode = externalSyncReasonBaseOnly
			analysis.Reason = externalSyncBaseOnlyReasonText
			analysis.ModelReason = externalSyncBaseOnlyReasonText
			analysis.Summary = externalSyncBaseOnlyReasonText
			analysis.ArtifactPath = p.writeExternalSyncArtifact(run, analysis)
			p.emitExternalSyncEvent(run, "external.sync.analysis.skipped", analysisEventMeta(analysis))
			return analysis, nil
		}
	}

	if offending := firstWorkflowPath(files); offending != "" {
		analysis.Decision = externalSyncDecisionConflict
		analysis.ReasonCode = externalSyncReasonWorkflowChanged
		analysis.Reason = "commit externo altera workflow protegido: " + offending
		analysis.ModelReason = analysis.Reason
		analysis.Summary = "análise pausada por alteração em " + externalSyncWorkflowProtectedPrefix
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}

	slug, err := codebaseGitHubSlug(ctx, run)
	if err != nil || slug == "" {
		analysis.Decision = externalSyncDecisionConflict
		analysis.ReasonCode = externalSyncReasonAuthorPermission
		analysis.Reason = "não foi possível resolver owner/repo GitHub do codebase para verificar permissão de autor"
		if err != nil {
			analysis.Reason += ": " + err.Error()
		}
		analysis.ModelReason = analysis.Reason
		analysis.Summary = "análise pausada por verificação de permissão do autor"
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}

	runner := p.ghRunner()
	authOut, authErr := runner(ctx, "api", "user", "--jq", ".login")
	authLogin := strings.TrimSpace(string(authOut))
	if authErr != nil || authLogin == "" || strings.EqualFold(authLogin, "null") {
		reason := "não foi possível resolver o login autenticado do GitHub para verificar permissão de autor"
		if authErr != nil {
			reason += ": " + authErr.Error()
		}
		analysis.Decision = externalSyncDecisionConflict
		analysis.ReasonCode = externalSyncReasonAuthorPermission
		analysis.Reason = reason
		analysis.ModelReason = reason
		analysis.Summary = "análise pausada por verificação de permissão do autor"
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}

	permissionCache := map[string]string{}
	logins := map[string]string{}
	for i := range rawCommits {
		c := rawCommits[i]
		if c.Base {
			continue
		}
		loginOut, lerr := runner(ctx, "api", "repos/"+slug+"/commits/"+c.SHA, "--jq", ".author.login")
		login := strings.TrimSpace(string(loginOut))
		if lerr != nil || login == "" || strings.EqualFold(login, "null") {
			reason := fmt.Sprintf("não foi possível resolver o autor GitHub do commit externo %s", c.SHA)
			if lerr != nil {
				reason += ": " + lerr.Error()
			}
			analysis.Decision = externalSyncDecisionConflict
			analysis.ReasonCode = externalSyncReasonAuthorUnresolved
			analysis.Reason = reason
			analysis.ModelReason = reason
			analysis.Summary = "análise pausada por autor externo não resolvido"
			return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
		}
		logins[c.SHA] = login
		if strings.EqualFold(login, authLogin) {
			continue
		}
		perm, cached := permissionCache[login]
		if !cached {
			permOut, perr := runner(ctx, "api", "repos/"+slug+"/collaborators/"+login+"/permission", "--jq", ".permission")
			if perr != nil {
				reason := fmt.Sprintf("falha ao verificar permissão de escrita do autor externo %s (%s): %v", login, c.SHA, perr)
				analysis.Commits = externalSyncCommitsFromWorktree(rawCommits, logins)
				analysis.Decision = externalSyncDecisionConflict
				analysis.ReasonCode = externalSyncReasonAuthorPermission
				analysis.Reason = reason
				analysis.ModelReason = reason
				analysis.Summary = "análise pausada por permissão de autor externo"
				return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
			}
			perm = strings.TrimSpace(string(permOut))
			permissionCache[login] = perm
		}
		if !isExternalSyncWritePermission(perm) {
			reason := fmt.Sprintf("autor externo %s (%s) sem permissão de escrita no codebase (permission=%q)", login, c.SHA, perm)
			analysis.Commits = externalSyncCommitsFromWorktree(rawCommits, logins)
			analysis.Decision = externalSyncDecisionConflict
			analysis.ReasonCode = externalSyncReasonAuthorPermission
			analysis.Reason = reason
			analysis.ModelReason = reason
			analysis.Summary = "análise pausada por permissão de autor externo"
			return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
		}
	}
	analysis.Commits = externalSyncCommitsFromWorktree(rawCommits, logins)

	data := p.promptData(run)
	data.SpecPath = p.workArtifact(run, "spec.md")
	data.PlanPath = p.workArtifact(run, "plan.md")
	data.ExternalCommits = renderExternalCommits(rawCommits, logins)
	diff, derr := wt.RangeDiff(ctx, oldHead, newHead, externalSyncMaxDiffBytes)
	if derr != nil {
		return nil, derr
	}
	data.ExternalDiff = diff
	prompt, perr := p.renderPrompt(run, "external-sync", data)
	if perr != nil {
		reason := "falha ao montar prompt de análise de commits externos: " + perr.Error()
		analysis.Decision = externalSyncDecisionConflict
		analysis.AnalysisMode = externalSyncAnalysisModeModel
		analysis.ReasonCode = externalSyncReasonAnalysisInvalid
		analysis.Reason = reason
		analysis.ModelReason = reason
		analysis.Summary = "análise inválida"
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}
	engineName, model := p.engineFor(run, "external-sync")
	result, eerr := p.callEngineNamed(ctx, run, trace, "external-sync", "external-sync", engineName, model, prompt, 0)
	if eerr != nil {
		reason := "erro ao chamar engine para análise de commits externos: " + eerr.Error()
		analysis.Decision = externalSyncDecisionConflict
		analysis.AnalysisMode = externalSyncAnalysisModeModel
		analysis.ReasonCode = externalSyncReasonAnalysisInvalid
		analysis.Reason = reason
		analysis.ModelReason = reason
		analysis.Summary = "análise inválida"
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}
	decision, reason, summary, parseErr := parseExternalSyncDecision(result.Output)
	if parseErr != nil {
		reasonText := "saída inválida da análise de commits externos: " + parseErr.Error()
		analysis.Decision = externalSyncDecisionConflict
		analysis.AnalysisMode = externalSyncAnalysisModeModel
		analysis.ReasonCode = externalSyncReasonAnalysisInvalid
		analysis.Reason = reasonText
		analysis.ModelReason = reasonText
		analysis.Summary = summary
		if strings.TrimSpace(analysis.Summary) == "" {
			analysis.Summary = "análise inválida"
		}
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}
	analysis.Decision = decision
	analysis.AnalysisMode = externalSyncAnalysisModeModel
	analysis.Summary = summary
	analysis.ModelReason = reason
	switch decision {
	case externalSyncDecisionAbsorb:
		analysis.ReasonCode = ""
		analysis.Reason = ""
		analysis.ArtifactPath = p.writeExternalSyncArtifact(run, analysis)
		p.emitExternalSyncEvent(run, "external.sync.analysis.absorbed", analysisEventMeta(analysis))
		return analysis, nil
	default:
		analysis.ReasonCode = externalSyncReasonConflict
		analysis.Reason = reason
		return analysis, p.pauseExternalSyncAnalysis(ctx, run, wt, analysis, oldHead)
	}
}

func externalSyncCommitsFromWorktree(commits []worktree.CommitInfo, logins map[string]string) []ExternalSyncCommit {
	result := make([]ExternalSyncCommit, 0, len(commits))
	for _, c := range commits {
		login := ""
		if logins != nil {
			login = logins[c.SHA]
		}
		result = append(result, ExternalSyncCommit{
			SHA:     c.SHA,
			Author:  c.Author,
			Email:   c.Email,
			Login:   login,
			Subject: c.Subject,
			Files:   append([]string(nil), c.Files...),
			Base:    c.Base,
		})
	}
	return result
}

func cloneExternalSyncCommits(commits []ExternalSyncCommit) []ExternalSyncCommit {
	if len(commits) == 0 {
		return nil
	}
	out := make([]ExternalSyncCommit, len(commits))
	for i, c := range commits {
		c.Files = append([]string(nil), c.Files...)
		out[i] = c
	}
	return out
}

func externalSyncCommitSHAs(commits []ExternalSyncCommit) []string {
	shas := make([]string, 0, len(commits))
	for _, c := range commits {
		if strings.TrimSpace(c.SHA) != "" {
			shas = append(shas, c.SHA)
		}
	}
	return shas
}

func analysisEventMeta(a *externalSyncAnalysis) map[string]any {
	meta := map[string]any{
		"provider":    "github",
		"strategy":    a.Strategy,
		"old_head":    a.OldHead,
		"new_head":    a.NewHead,
		"remote_head": a.RemoteHead,
		"decision":    a.Decision,
		"reason_code": a.ReasonCode,
		"reason":      a.ModelReason,
		"commits":     externalSyncCommitSHAs(a.Commits),
	}
	if strings.TrimSpace(a.AnalysisMode) != "" {
		meta["analysis_mode"] = a.AnalysisMode
	}
	if strings.TrimSpace(a.Summary) != "" {
		meta["summary"] = a.Summary
	}
	return meta
}

func (p *Pipeline) pauseExternalSyncAnalysis(ctx context.Context, run *RunState, wt *worktree.Worktree, a *externalSyncAnalysis, oldHead string) error {
	if err := wt.AbortMergeAndReset(context.WithoutCancel(ctx), oldHead); err != nil {
		if p.Log != nil {
			p.Log.Warn("falha ao restaurar old_head após recusa da análise de commits externos", "error", err)
		}
		a.Reason = withExternalMergeResetError(a.Reason, err)
		a.ModelReason = a.Reason
	}
	if strings.TrimSpace(a.Reason) == "" {
		a.Reason = "absorção de commits externos recusada pela análise"
	}
	if strings.TrimSpace(a.ModelReason) == "" {
		a.ModelReason = a.Reason
	}
	a.ArtifactPath = p.writeExternalSyncArtifact(run, a)
	st := p.externalSyncState(run)
	st.Status = externalSyncStatusPaused
	st.Strategy = a.Strategy
	st.OldHead = oldHead
	st.NewHead = a.NewHead
	st.RemoteHead = a.RemoteHead
	st.Decision = a.Decision
	st.AnalysisMode = a.AnalysisMode
	st.ReasonCode = a.ReasonCode
	st.Reason = a.Reason
	st.Summary = a.Summary
	st.Commits = cloneExternalSyncCommits(a.Commits)
	st.Artifact = a.ArtifactPath
	st.ConflictFiles = nil
	st.Files = append([]string(nil), a.Files...)
	st.TestsInvalidated = false
	st.Attempts = 0
	p.persistExternalSync(run)
	eventName := "external.sync.analysis.conflict"
	switch a.ReasonCode {
	case externalSyncReasonWorkflowChanged, externalSyncReasonAuthorPermission, externalSyncReasonAuthorUnresolved:
		eventName = "external.sync.security.paused"
	}
	meta := analysisEventMeta(a)
	meta["reason"] = a.Reason
	meta["decision"] = externalSyncDecisionConflict
	p.emitExternalSyncEvent(run, eventName, meta)
	return fmt.Errorf("%w: %s (%s)", ErrDeliveryPending, a.Reason, a.ReasonCode)
}

func (p *Pipeline) writeExternalSyncArtifact(run *RunState, a *externalSyncAnalysis) string {
	artifactPath := p.workArtifact(run, "external-sync.md")
	p.writeWork(run, "external-sync.md", renderExternalSyncArtifact(a))
	p.mirror(run)
	a.ArtifactPath = artifactPath
	return artifactPath
}

func renderExternalSyncArtifact(a *externalSyncAnalysis) string {
	reason := strings.TrimSpace(a.ModelReason)
	if reason == "" {
		reason = strings.TrimSpace(a.Reason)
	}
	var b strings.Builder
	b.WriteString("# Análise de commits externos\n\n")
	fmt.Fprintf(&b, "- decision: %s\n", a.Decision)
	fmt.Fprintf(&b, "- analysis_mode: %s\n", a.AnalysisMode)
	fmt.Fprintf(&b, "- reason_code: %s\n", a.ReasonCode)
	fmt.Fprintf(&b, "- reason: %s\n", reason)
	fmt.Fprintf(&b, "- old_head: %s\n", a.OldHead)
	fmt.Fprintf(&b, "- new_head: %s\n", a.NewHead)
	fmt.Fprintf(&b, "- remote_head: %s\n", a.RemoteHead)
	fmt.Fprintf(&b, "- summary: %s\n", a.Summary)
	b.WriteString("\n## Commits\n\n")
	for _, c := range a.Commits {
		b.WriteString("- " + c.SHA)
		if c.Author != "" {
			b.WriteString(" — " + c.Author)
		}
		if c.Email != "" {
			b.WriteString(" <" + c.Email + ">")
		}
		if c.Login != "" {
			b.WriteString(" (@" + c.Login + ")")
		}
		if c.Base {
			b.WriteString(" [base]")
		}
		if c.Subject != "" {
			b.WriteString(": " + c.Subject)
		}
		b.WriteString("\n")
		if len(c.Files) > 0 {
			b.WriteString("  arquivos: " + strings.Join(c.Files, ", ") + "\n")
		} else {
			b.WriteString("  arquivos: nenhum\n")
		}
	}
	return b.String()
}

func renderExternalCommits(commits []worktree.CommitInfo, logins map[string]string) string {
	var b strings.Builder
	for _, c := range commits {
		b.WriteString("- ")
		b.WriteString(c.SHA)
		if c.Author != "" {
			b.WriteString(" — " + c.Author)
		}
		if c.Email != "" {
			b.WriteString(" <" + c.Email + ">")
		}
		if login := logins[c.SHA]; login != "" {
			b.WriteString(" (@" + login + ")")
		}
		if c.Base {
			b.WriteString(" [base]")
		}
		b.WriteString("\n")
		if c.Subject != "" {
			b.WriteString("  assunto: " + c.Subject + "\n")
		}
		if body := strings.TrimSpace(c.Body); body != "" && body != strings.TrimSpace(c.Subject) {
			b.WriteString("  mensagem: " + truncateForPrompt(body, externalSyncMaxMessageBytes) + "\n")
		}
		if len(c.Files) > 0 {
			b.WriteString("  arquivos: " + strings.Join(c.Files, ", ") + "\n")
		} else {
			b.WriteString("  arquivos: nenhum\n")
		}
	}
	return worktree.NeutralizeExternalPromptMarkers(b.String())
}

// mergeExternalSyncFiles une e normaliza listas de caminhos para checagens de
// segurança, preservando origem e destino de renomes/remoções.
func mergeExternalSyncFiles(groups ...[]string) []string {
	seen := map[string]bool{}
	files := make([]string, 0)
	for _, group := range groups {
		for _, file := range group {
			normalized := path.Clean(strings.ReplaceAll(strings.TrimSpace(file), "\\", "/"))
			if normalized == "." || normalized == "" || seen[normalized] {
				continue
			}
			seen[normalized] = true
			files = append(files, normalized)
		}
	}
	sort.Strings(files)
	return files
}

func firstWorkflowPath(files []string) string {
	for _, file := range files {
		normalized := path.Clean(strings.ToLower(strings.TrimSpace(strings.ReplaceAll(file, "\\", "/"))))
		if normalized == externalSyncWorkflowProtectedPrefix || strings.HasPrefix(normalized, externalSyncWorkflowProtectedPrefix+"/") {
			return normalized
		}
	}
	return ""
}

func isExternalSyncWritePermission(permission string) bool {
	switch strings.ToLower(strings.TrimSpace(permission)) {
	case "push", "maintain", "admin":
		return true
	default:
		return false
	}
}

func codebaseGitHubSlug(ctx context.Context, run *RunState) (string, error) {
	if run == nil {
		return "", errors.New("run vazia")
	}
	remote := remoteEfetivo(run)
	if remote != "" {
		url, ok, err := worktree.RemoteURL(ctx, run.Repo, remote)
		if err != nil {
			return "", err
		}
		if ok {
			if slug, parsed := hostgithub.SlugFromRemote(url); parsed {
				return slug, nil
			}
		}
	}
	if slug, ok := hostgithub.SlugFromPullRequestURL(run.PRURL); ok {
		return slug, nil
	}
	return "", nil
}

func parseExternalSyncDecision(output string) (string, string, string, error) {
	var decision, reason, summary string
	decisions := 0
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "DECISION:"):
			value := strings.ToUpper(strings.TrimSpace(line[len("DECISION:"):]))
			decisions++
			if decisions > 1 {
				return "", "", "", errors.New("múltiplas linhas DECISION")
			}
			if value != externalSyncDecisionAbsorb && value != externalSyncDecisionConflict {
				return "", "", "", fmt.Errorf("valor DECISION inválido: %q", value)
			}
			decision = value
		case strings.HasPrefix(upper, "REASON:"):
			if reason == "" {
				reason = strings.TrimSpace(line[len("REASON:"):])
			}
		case strings.HasPrefix(upper, "SUMMARY:"):
			if summary == "" {
				summary = strings.TrimSpace(line[len("SUMMARY:"):])
			}
		}
	}
	if decisions == 0 || decision == "" {
		return "", "", "", errors.New("saída sem linha DECISION válida")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "análise do modelo"
	}
	if strings.TrimSpace(summary) == "" {
		summary = "commits externos classificados como " + decision
	}
	return decision, reason, summary, nil
}
