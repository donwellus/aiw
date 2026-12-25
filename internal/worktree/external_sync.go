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
)

var (
	baseMergeSHARe = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	baseMergeLine  = regexp.MustCompile(`^AIW-Base-Merge: base=([0-9a-f]{40,64})$`)
)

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
// ordenados.
func (w *Worktree) DiffNames(ctx context.Context, from, to string) ([]string, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "" || to == "" {
		return nil, errors.New("diff names: from e to obrigatórios")
	}
	out, err := git(ctx, w.Path, "diff", "--name-only", from+".."+to)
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
