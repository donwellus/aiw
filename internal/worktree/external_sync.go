package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// CommitInfo descreve um commit externo coletado para análise da absorção.
type CommitInfo struct {
	SHA     string
	Author  string
	Email   string
	Subject string
	Body    string
	Parents []string
	Files   []string
	Base    bool
	Merge   bool
}

const externalPromptDataToken = "DADOS_NAO_CONFIAVEIS_COMMITS_EXTERNOS"

var (
	baseMergeSHARe            = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	baseMergeLine             = regexp.MustCompile(`^AIW-Base-Merge: base=([0-9a-f]{40,64})$`)
	externalPromptDataTokenRe = regexp.MustCompile(`(?i)` + externalPromptDataToken)
)

// NeutralizeExternalPromptMarkers impede que conteúdo externo não confiável
// contenha os delimitadores fixos do bloco de dados do prompt, fechando o
// bloco e injetando instruções fora da área declarada como dados.
func NeutralizeExternalPromptMarkers(s string) string {
	if !strings.Contains(strings.ToUpper(s), externalPromptDataToken) {
		return s
	}
	return externalPromptDataTokenRe.ReplaceAllString(s, externalPromptDataToken+"_NEUTRALIZADO")
}

// FastForwardTo avança o worktree por fast-forward até ref. Não cria commit de
// merge e falha sem alterar HEAD quando o fast-forward não é possível.
func (w *Worktree) FastForwardTo(ctx context.Context, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return errors.New("fast-forward: ref vazia")
	}
	changed, err := w.Changed(ctx)
	if err != nil {
		return err
	}
	if changed {
		return errors.New("fast-forward: worktree com alterações não commitadas")
	}
	if _, err := git(ctx, w.Path, "merge", "--ff-only", ref); err != nil {
		return err
	}
	return nil
}

// DiscardTo avança/descarta o worktree para ref por reset --hard, exigindo
// worktree limpo e ausência de merge em andamento. Usado apenas para descartar
// o merge automático da base marcado pelo aiw.
func (w *Worktree) DiscardTo(ctx context.Context, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return errors.New("discard: ref vazia")
	}
	changed, err := w.Changed(ctx)
	if err != nil {
		return err
	}
	if changed {
		return errors.New("discard: worktree com alterações não commitadas")
	}
	merging, err := w.HasMergeHead(ctx)
	if err != nil {
		return err
	}
	if merging {
		return errors.New("discard: merge em andamento (MERGE_HEAD presente)")
	}
	_, err = git(ctx, w.Path, "reset", "--hard", ref)
	return err
}

// DiffNames lista os caminhos alterados entre dois commits, normalizados e
// ordenados. Usa --no-renames para reportar origem e destino de renomes/e
// remoções, evitando omitir caminhos protegidos como .github/workflows/.
func (w *Worktree) DiffNames(ctx context.Context, from, to string) ([]string, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "" || to == "" {
		return nil, errors.New("diff names: from e to obrigatórios")
	}
	out, err := git(ctx, w.Path, "diff", "--no-renames", "--name-only", from+".."+to)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	files := make([]string, 0)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		normalized := path.Clean(filepath.ToSlash(line))
		if normalized == "." || normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		files = append(files, normalized)
	}
	sort.Strings(files)
	return files, nil
}

// ResolveBase expõe resolveBase para o pipeline resolver o tip atual da base
// sem duplicar fetch/fallback.
func (w *Worktree) ResolveBase(ctx context.Context, baseRef string) (string, error) {
	return w.resolveBase(ctx, baseRef)
}

// CommitBaseMerge cria o commit de merge em andamento gravando o trailer
// AIW-Base-Merge: base=<baseSHA>. Reutiliza as validações de CommitMerge.
func (w *Worktree) CommitBaseMerge(ctx context.Context, baseSHA string) error {
	baseSHA = strings.TrimSpace(baseSHA)
	if !baseMergeSHARe.MatchString(baseSHA) {
		return fmt.Errorf("CommitBaseMerge: baseSHA inválido %q", baseSHA)
	}
	trailer := "AIW-Base-Merge: base=" + baseSHA
	if err := w.commitMerge(ctx, nil, []string{trailer}); err != nil {
		return err
	}
	return validateBaseMergeTrailer(ctx, w.Path, baseSHA)
}

func validateBaseMergeTrailer(ctx context.Context, dir, baseSHA string) error {
	out, err := git(ctx, dir, "log", "-1", "--format=%B")
	if err != nil {
		return err
	}
	count := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := baseMergeLine.FindStringSubmatch(line); m != nil {
			count++
			if baseSHA != "" && m[1] != baseSHA {
				return fmt.Errorf("trailer AIW-Base-Merge inesperado: base=%s (esperado %s)", m[1], baseSHA)
			}
		}
	}
	if count != 1 {
		return fmt.Errorf("commit de merge da base sem trailer único AIW-Base-Merge (encontrados %d)", count)
	}
	return nil
}

// IsDiscardableBaseMerge verifica o predicado exato que autoriza descartar um
// merge automático da base criado pelo aiw. Retorna o head descartado (M) em
// caso positivo. Sem o trailer exato nunca retorna true.
func (w *Worktree) IsDiscardableBaseMerge(ctx context.Context, localHead, remoteHead string) (bool, string, error) {
	localHead = strings.TrimSpace(localHead)
	remoteHead = strings.TrimSpace(remoteHead)
	if localHead == "" || remoteHead == "" {
		return false, "", nil
	}
	parentsOut, err := git(ctx, w.Path, "rev-list", "--parents", "-n", "1", localHead)
	if err != nil {
		return false, "", err
	}
	fields := strings.Fields(parentsOut)
	if len(fields) != 3 || fields[0] != localHead {
		return false, "", nil
	}
	p1, p2 := fields[1], fields[2]

	msgOut, err := git(ctx, w.Path, "log", "-1", "--format=%B", localHead)
	if err != nil {
		return false, "", err
	}
	baseSHA := ""
	trailerCount := 0
	for _, line := range strings.Split(msgOut, "\n") {
		line = strings.TrimRight(line, "\r")
		m := baseMergeLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		trailerCount++
		baseSHA = m[1]
	}
	if trailerCount != 1 || baseSHA == "" {
		return false, "", nil
	}
	var pLocal string
	switch baseSHA {
	case p1:
		pLocal = p2
	case p2:
		pLocal = p1
	default:
		return false, "", nil
	}
	ancestor, err := w.isAncestor(ctx, pLocal, remoteHead)
	if err != nil {
		return false, "", err
	}
	if !ancestor {
		return false, "", nil
	}
	revOut, err := git(ctx, w.Path, "rev-list", localHead, "^"+remoteHead, "^"+baseSHA)
	if err != nil {
		return false, "", err
	}
	commits := strings.Fields(revOut)
	if len(commits) != 1 || commits[0] != localHead {
		return false, "", nil
	}
	return true, localHead, nil
}

func (w *Worktree) CommitMerge(ctx context.Context, conflictPaths ...string) error {
	return w.commitMerge(ctx, conflictPaths, nil)
}

func (w *Worktree) commitMerge(ctx context.Context, conflictPaths []string, trailers []string) error {
	gitlinks, err := listIndexGitlinks(ctx, w.Path)
	if err != nil {
		return err
	}
	conflicts := normalizeConflictPaths(conflictPaths)
	if _, err := git(ctx, w.Path, "add", "-A"); err != nil {
		return err
	}
	if err := rejectDependencyPaths(ctx, w.Path); err != nil {
		return err
	}
	for _, gl := range gitlinks {
		if conflicts[normalizeGitPath(gl.Path)] {
			continue
		}
		if _, err := git(ctx, w.Path, "update-index", "--add", "--cacheinfo", "160000", gl.SHA, gl.Path); err != nil {
			return err
		}
	}
	if len(trailers) == 0 {
		_, err = git(ctx, w.Path, "commit", "--no-gpg-sign", "--no-edit")
		return err
	}
	args := []string{"commit", "--no-gpg-sign", "--no-edit"}
	for _, trailer := range trailers {
		args = append(args, "--trailer", trailer)
	}
	_, stderr, err := gitOutput(ctx, w.Path, args...)
	if err == nil {
		return nil
	}
	if !trailerUnsupported(stderr) {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr))
	}
	return w.commitMergeWithMessageFile(ctx, trailers)
}

func trailerUnsupported(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "unknown option") ||
		strings.Contains(lower, "unrecognized option") ||
		strings.Contains(lower, "usage: git commit")
}

func (w *Worktree) commitMergeWithMessageFile(ctx context.Context, trailers []string) error {
	msgPathOut, err := git(ctx, w.Path, "rev-parse", "--git-path", "MERGE_MSG")
	if err != nil {
		return err
	}
	msgPath := strings.TrimSpace(msgPathOut)
	if !filepath.IsAbs(msgPath) {
		msgPath = filepath.Join(w.Path, msgPath)
	}
	data, err := os.ReadFile(msgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		data = []byte("Merge commit\n")
	}
	msg := string(data)
	if !strings.HasSuffix(msg, "\n") {
		msg += "\n"
	}
	msg += "\n"
	for _, trailer := range trailers {
		msg += trailer + "\n"
	}
	tmp, err := os.CreateTemp("", "aiw-merge-msg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(msg); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_, stderr, err := gitOutput(ctx, w.Path, "commit", "--no-gpg-sign", "--cleanup=verbatim", "-F", tmpName)
	if err != nil {
		return fmt.Errorf("git commit -F %s: %w: %s", tmpName, err, strings.TrimSpace(stderr))
	}
	return nil
}

// CommitsInRange coleta os commits externos em from..to com metadados de
// autor, mensagem e arquivos alterados. Commits alcançáveis por baseTip são
// marcados como Base (incorporados da base, não alteração própria).
func (w *Worktree) CommitsInRange(ctx context.Context, from, to, baseTip string) ([]CommitInfo, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	baseTip = strings.TrimSpace(baseTip)
	if from == "" || to == "" {
		return nil, errors.New("commits in range: from e to obrigatórios")
	}
	out, err := git(ctx, w.Path, "rev-list", "--reverse", from+".."+to)
	if err != nil {
		return nil, err
	}
	var shas []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			shas = append(shas, line)
		}
	}
	commits := make([]CommitInfo, 0, len(shas))
	for _, sha := range shas {
		raw, err := git(ctx, w.Path, "show", "-s", "--format=%an%x00%ae%x00%P%x00%B", sha)
		if err != nil {
			return nil, err
		}
		parts := strings.SplitN(raw, "\x00", 4)
		if len(parts) < 4 {
			return nil, fmt.Errorf("metadados inesperados para commit %s", sha)
		}
		body := strings.TrimRight(parts[3], "\n")
		subject := ""
		if idx := strings.Index(body, "\n"); idx >= 0 {
			subject = strings.TrimSpace(body[:idx])
		} else {
			subject = strings.TrimSpace(body)
		}
		parents := strings.Fields(parts[2])
		files, err := w.commitFiles(ctx, sha)
		if err != nil {
			return nil, err
		}
		baseFlag := false
		if baseTip != "" {
			baseFlag, err = w.isAncestor(ctx, sha, baseTip)
			if err != nil {
				return nil, err
			}
		}
		commits = append(commits, CommitInfo{
			SHA:     sha,
			Author:  strings.TrimSpace(parts[0]),
			Email:   strings.TrimSpace(parts[1]),
			Subject: subject,
			Body:    body,
			Parents: parents,
			Files:   files,
			Base:    baseFlag,
			Merge:   len(parents) > 1,
		})
	}
	return commits, nil
}

func (w *Worktree) commitFiles(ctx context.Context, sha string) ([]string, error) {
	out, err := git(ctx, w.Path, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", "-m", "-z", sha)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	files := make([]string, 0)
	for _, raw := range strings.Split(out, "\x00") {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		normalized := path.Clean(filepath.ToSlash(value))
		if normalized == "." || normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		files = append(files, normalized)
	}
	sort.Strings(files)
	return files, nil
}

// RangeDiff devolve o diff de from..to truncado deterministicamente em
// maxBytes (maxBytes <= 0 desliga a truncagem).
func (w *Worktree) RangeDiff(ctx context.Context, from, to string, maxBytes int) (string, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "" || to == "" {
		return "", errors.New("range diff: from e to obrigatórios")
	}
	out, err := git(ctx, w.Path, "diff", "--no-color", "--no-ext-diff", "--no-renames", from+".."+to)
	if err != nil {
		return "", err
	}
	out = NeutralizeExternalPromptMarkers(out)
	if maxBytes <= 0 || len(out) <= maxBytes {
		return out, nil
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut] + "\n...(diff truncado)\n", nil
}

// IsBaseOnlyExternalUpdate informa de forma determinística se os commits
// externos em oldHead..newHead apenas incorporam a base (sem alteração
// própria). Merge com resolução manual ou conflito não é base-only.
func (w *Worktree) IsBaseOnlyExternalUpdate(ctx context.Context, oldHead, newHead, baseTip string) (bool, error) {
	oldHead = strings.TrimSpace(oldHead)
	newHead = strings.TrimSpace(newHead)
	baseTip = strings.TrimSpace(baseTip)
	if oldHead == "" || newHead == "" || baseTip == "" {
		return false, nil
	}
	noMergeOut, err := git(ctx, w.Path, "rev-list", "--no-merges", oldHead+".."+newHead, "^"+baseTip)
	if err != nil {
		return false, err
	}
	if len(strings.Fields(noMergeOut)) > 0 {
		return false, nil
	}
	allOut, err := git(ctx, w.Path, "rev-list", oldHead+".."+newHead)
	if err != nil {
		return false, err
	}
	all := strings.Fields(allOut)
	if len(all) == 0 {
		return false, nil
	}
	for _, sha := range all {
		baseCommit, err := w.isAncestor(ctx, sha, baseTip)
		if err != nil {
			return false, err
		}
		if baseCommit {
			continue
		}
		parentsOut, err := git(ctx, w.Path, "rev-list", "--parents", "-n", "1", sha)
		if err != nil {
			return false, err
		}
		fields := strings.Fields(parentsOut)
		if len(fields) != 3 {
			return false, nil
		}
		var baseParent, otherParent string
		baseCount := 0
		for _, parent := range fields[1:] {
			isBase, err := w.isAncestor(ctx, parent, baseTip)
			if err != nil {
				return false, err
			}
			if isBase {
				baseCount++
				baseParent = parent
			} else {
				otherParent = parent
			}
		}
		if baseCount != 1 || baseParent == "" || otherParent == "" {
			return false, nil
		}
		mergedTree, ok, err := w.MergeTree(ctx, otherParent, baseParent)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		treeOut, err := git(ctx, w.Path, "rev-parse", sha+"^{tree}")
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(treeOut) != mergedTree {
			return false, nil
		}
	}
	return true, nil
}

// MergeTree executa o merge limpo de dois commits via git merge-tree
// --write-tree e devolve a árvore resultante. conflito/indisponibilidade
// retorna (","", "", false, nil).
func (w *Worktree) MergeTree(ctx context.Context, a, b string) (string, bool, error) {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return "", false, nil
	}
	out, _, err := gitOutput(ctx, w.Path, "merge-tree", "--write-tree", "--no-messages", a, b)
	if err != nil {
		return "", false, nil
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 {
		return "", false, nil
	}
	tree := strings.TrimSpace(lines[0])
	if !baseMergeSHARe.MatchString(tree) {
		return "", false, nil
	}
	return tree, true, nil
}
