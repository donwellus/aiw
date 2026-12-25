package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var repoLocks sync.Map

type Worktree struct {
	Repo       string
	Path       string
	Branch     string
	BaseCommit string
	Remote     string // nome efetivo; "" = local
}

// NormalizeRemote devolve "" para vazio/`none` (case-insensitive, com trim);
// preserva o nome nos demais casos (nomes de remote são case-sensitive).
func NormalizeRemote(remote string) string {
	trimmed := strings.TrimSpace(remote)
	if trimmed == "" || strings.EqualFold(trimmed, "none") {
		return ""
	}
	return trimmed
}

// fetchBranchRef executa fetch da branch remota gravando explicitamente em
// refs/remotes/<remote>/<branch>, sem alterar remote.<remote>.fetch.
func fetchBranchRef(ctx context.Context, dir, remote, branch string) error {
	remote = NormalizeRemote(remote)
	branch = strings.TrimSpace(branch)
	if remote == "" || branch == "" {
		return errors.New("fetch de branch: remote e branch obrigatórios")
	}
	refspec := "+refs/heads/" + branch + ":refs/remotes/" + remote + "/" + branch
	_, err := git(ctx, dir, "fetch", remote, refspec)
	return err
}

// TopLevel resolve o top-level do repositório git que contém dir.
func TopLevel(ctx context.Context, repo string) (string, error) {
	out, err := git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top := strings.TrimSpace(out)
	if top == "" {
		return "", fmt.Errorf("git rev-parse --show-toplevel vazio em %s", repo)
	}
	return top, nil
}

// RemoteURL lê a URL configurada do remote sem rede. `ok` indica a existência
// da chave mesmo quando a URL está vazia. Remote vazio/`none` → ok=false.
func RemoteURL(ctx context.Context, repo, remote string) (string, bool, error) {
	remote = NormalizeRemote(remote)
	if remote == "" {
		return "", false, nil
	}
	out, err := git(ctx, repo, "config", "--get", "remote."+remote+".url")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(out), true, nil
}

// RefExists informa se a ref existe localmente.
func RefExists(ctx context.Context, repo, ref string) (bool, error) {
	if strings.TrimSpace(ref) == "" {
		return false, nil
	}
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", ref)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// ResolveCommit resolve ref para o SHA completo de um commit.
func ResolveCommit(ctx context.Context, repo, ref string) (string, error) {
	out, err := git(ctx, repo, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// CanonicalProjectRoot retorna a raiz física/canônica do repositório principal
// (resolvida pelo Git) quando dir é um worktree AIW sob <main>/.aiw/worktrees.
// Retorna "" quando dir já é o repositório principal ou não é um worktree AIW
// sob .aiw/worktrees. O caminho retornado é o físico, sem symlinks.
func CanonicalProjectRoot(ctx context.Context, dir string) (string, error) {
	topOut, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top := strings.TrimSpace(topOut)
	if top == "" {
		return "", nil
	}
	out, err := git(ctx, top, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	main := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			main = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			break
		}
	}
	if main == "" || main == top {
		return "", nil
	}
	rel, err := filepath.Rel(filepath.Join(main, ".aiw", "worktrees"), top)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", nil
	}
	return main, nil
}

func Create(ctx context.Context, repo, dataDir, runID, baseRef string) (*Worktree, error) {
	return CreateWithBranch(ctx, repo, dataDir, runID, baseRef, "aiw/"+runID)
}

// CreateWithBranch cria a worktree <dataDir>/worktrees/<runID> na branch
// informada. Diferente de Create, o nome da branch é explícito (por exemplo
// fix/<run-id> quando delivery.branch_prefix é type).
func CreateWithBranch(ctx context.Context, repo, dataDir, runID, baseRef, branch string) (*Worktree, error) {
	repoTop, err := TopLevel(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("repositório %s não é um repo git válido: %w", repo, err)
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil, fmt.Errorf("branch da worktree vazia")
	}
	baseSHA := ""
	if strings.TrimSpace(baseRef) != "" {
		resolved, err := ResolveCommit(ctx, repoTop, strings.TrimSpace(baseRef))
		if err != nil {
			return nil, fmt.Errorf("base %q inválida para a worktree: %w", baseRef, err)
		}
		baseSHA = resolved
	} else {
		base, err := git(ctx, repoTop, "rev-parse", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("lendo HEAD de %s: %w", repoTop, err)
		}
		baseSHA = strings.TrimSpace(base)
	}
	path := filepath.Join(dataDir, "worktrees", runID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("worktree já existe em %s", path)
	}
	unlock := lockRepo(repoTop)
	fsUnlock, err := lockWorktreeFS(ctx, repoTop)
	if err != nil {
		unlock()
		return nil, err
	}
	err = addWithRetry(ctx, repoTop, branch, path, baseSHA)
	fsUnlock()
	unlock()
	if err != nil {
		return nil, err
	}
	wt := &Worktree{
		Repo:       repoTop,
		Path:       path,
		Branch:     branch,
		BaseCommit: baseSHA,
	}
	if err := ensureExcluded(ctx, wt.Path, ".aiw-run/"); err != nil {
		return nil, err
	}
	return wt, nil
}

func (w *Worktree) Diff(ctx context.Context) (string, error) {
	if _, err := git(ctx, w.Path, "add", "-A", "-N"); err != nil {
		return "", err
	}
	return git(ctx, w.Path, "diff", w.BaseCommit)
}

// DiffFrom devolve o diff unificado de ref até o worktree corrente, incluindo
// alterações commitadas, não commitadas e untracked. O add -N apenas registra
// intenção de adicionar para viabilizar o diff; não altera conteúdo.
func (w *Worktree) DiffFrom(ctx context.Context, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", fmt.Errorf("ref vazia para DiffFrom")
	}
	if _, err := git(ctx, w.Path, "add", "-A", "-N"); err != nil {
		return "", err
	}
	return git(ctx, w.Path, "diff", ref)
}

func (w *Worktree) Status(ctx context.Context) (string, error) {
	return git(ctx, w.Path, "status", "--porcelain")
}

// RequireClean falha quando a worktree tem alterações não commitadas
// (inclui untracked). Arquivos em .aiw-run/ e ignorados pelo git não contam.
func (w *Worktree) RequireClean(ctx context.Context) error {
	status, err := w.Status(ctx)
	if err != nil {
		return err
	}
	pending := strings.TrimRight(status, "\n")
	if strings.TrimSpace(pending) == "" {
		return nil
	}
	return fmt.Errorf("worktree com alterações não commitadas:\n%s", pending)
}

func (w *Worktree) Changed(ctx context.Context) (bool, error) {
	status, err := w.Status(ctx)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(status) != "", nil
}

func (w *Worktree) ChangedFiles(ctx context.Context) ([]string, error) {
	if _, err := git(ctx, w.Path, "add", "-A", "-N"); err != nil {
		return nil, err
	}
	out, err := git(ctx, w.Path, "diff", "--name-only", w.BaseCommit)
	if err != nil {
		return nil, err
	}
	return splitFiles(out), nil
}

func (w *Worktree) WorkingFiles(ctx context.Context) ([]string, error) {
	if _, err := git(ctx, w.Path, "add", "-A", "-N"); err != nil {
		return nil, err
	}
	out, err := git(ctx, w.Path, "diff", "--name-only")
	if err != nil {
		return nil, err
	}
	return splitFiles(out), nil
}

func splitFiles(out string) []string {
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	return files
}

func (w *Worktree) CommitsAhead(ctx context.Context) (int, error) {
	out, err := git(ctx, w.Path, "rev-list", "--count", w.BaseCommit+"..HEAD")
	if err != nil {
		return 0, err
	}
	var count int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &count); err != nil {
		return 0, err
	}
	return count, nil
}

func (w *Worktree) Commit(ctx context.Context, message string) (bool, error) {
	if _, err := git(ctx, w.Path, "add", "-A"); err != nil {
		return false, err
	}
	if err := rejectDependencyPaths(ctx, w.Path); err != nil {
		return false, err
	}
	changed, err := w.Changed(ctx)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if _, err := git(ctx, w.Path, "commit", "--no-gpg-sign", "-m", message); err != nil {
		return false, err
	}
	return true, nil
}

func rejectDependencyPaths(ctx context.Context, path string) error {
	out, err := git(ctx, path, "diff", "--cached", "--name-only")
	if err != nil {
		return err
	}
	for _, file := range splitFiles(out) {
		if dependencyPath(file) {
			return fmt.Errorf("commit contém caminho de dependência proibido: %s; remova node_modules/.pnpm-store do diff", file)
		}
	}
	return nil
}

func dependencyPath(file string) bool {
	for _, part := range strings.Split(filepath.ToSlash(file), "/") {
		switch part {
		case "node_modules", ".pnpm-store":
			return true
		}
	}
	return false
}

func (w *Worktree) Push(ctx context.Context) error {
	remote := NormalizeRemote(w.Remote)
	if remote == "" {
		// compatibilidade legada: pipeline novo não chama push em codebase local
		remote = "origin"
	}
	_, err := git(ctx, w.Path, "push", "-u", remote, w.Branch)
	return err
}

func (w *Worktree) Fetch(ctx context.Context, remote, ref string) error {
	return fetchBranchRef(ctx, w.Path, remote, ref)
}

func (w *Worktree) RevParse(ctx context.Context, ref string) (string, error) {
	out, err := git(ctx, w.Path, "rev-parse", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

type BaseSyncResult struct {
	BaseRef   string
	OldBase   string
	NewBase   string
	Merged    bool
	Conflicts []string
}

func (w *Worktree) BaseBehind(ctx context.Context, baseRef string) (bool, string, error) {
	target, err := w.resolveBase(ctx, baseRef)
	if err != nil {
		return false, "", err
	}
	head, err := w.Head(ctx)
	if err != nil {
		return false, "", err
	}
	behind, err := w.isAncestor(ctx, target, head)
	if err != nil {
		return false, "", err
	}
	return !behind, target, nil
}

func (w *Worktree) SyncBase(ctx context.Context, baseRef string) (BaseSyncResult, error) {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = DefaultBranch(ctx, w.Repo, w.Remote)
	}
	result := BaseSyncResult{BaseRef: baseRef, OldBase: w.BaseCommit}
	target, err := w.resolveBase(ctx, baseRef)
	if err != nil {
		return result, err
	}
	result.NewBase = target
	head, err := w.Head(ctx)
	if err != nil {
		return result, err
	}
	behind, err := w.isAncestor(ctx, target, head)
	if err != nil {
		return result, err
	}
	if behind {
		return result, nil
	}
	oldHead := head
	conflicts, err := w.MergeNoCommit(ctx, target)
	if err != nil && len(conflicts) == 0 {
		return result, err
	}
	result.Merged = true
	result.Conflicts = conflicts
	if len(conflicts) > 0 {
		return result, nil
	}
	if err := w.AlignSubmodules(ctx); err != nil {
		rollbackErr := w.AbortMergeAndReset(ctx, oldHead)
		alignErr := fmt.Errorf("alinhando submódulos após sincronizar base %s: %w", baseRef, err)
		if rollbackErr != nil {
			return result, errors.Join(alignErr, fmt.Errorf("rollback do merge: %w", rollbackErr))
		}
		return result, alignErr
	}
	if err := w.CommitMerge(ctx); err != nil {
		rollbackErr := w.AbortMergeAndReset(ctx, oldHead)
		commitErr := fmt.Errorf("commitando merge da base %s: %w", baseRef, err)
		if rollbackErr != nil {
			return result, errors.Join(commitErr, fmt.Errorf("rollback do merge: %w", rollbackErr))
		}
		return result, commitErr
	}
	w.BaseCommit = target
	return result, nil
}

func (w *Worktree) resolveBase(ctx context.Context, baseRef string) (string, error) {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = DefaultBranch(ctx, w.Repo, w.Remote)
	}
	if remote := NormalizeRemote(w.Remote); remote != "" {
		if err := fetchBranchRef(ctx, w.Path, remote, baseRef); err == nil {
			if target, revErr := w.RevParse(ctx, remote+"/"+baseRef); revErr == nil {
				return target, nil
			}
		}
	}
	target, err := w.RevParse(ctx, baseRef)
	if err != nil {
		return "", fmt.Errorf("base %s indisponível: %w", baseRef, err)
	}
	return target, nil
}

func (w *Worktree) isAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := git(ctx, w.Path, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (w *Worktree) Merge(ctx context.Context, ref string) ([]string, error) {
	_, err := git(ctx, w.Path, "merge", "--no-ff", "--no-edit", ref)
	conflicts, conflictErr := w.ConflictFiles(ctx)
	if conflictErr != nil {
		return nil, conflictErr
	}
	if len(conflicts) > 0 {
		return conflicts, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// MergeNoCommit executa o merge sem criar o commit automaticamente. Em caso de
// conflitos retorna a lista de arquivos conflitantes (o merge permanece em
// andamento com MERGE_HEAD presente). Sem conflitos, retorna (nil, nil) e o
// merge fica pronto para ser finalizado explicitamente por CommitMerge.
func (w *Worktree) MergeNoCommit(ctx context.Context, ref string) ([]string, error) {
	_, err := git(ctx, w.Path, "merge", "--no-ff", "--no-commit", ref)
	conflicts, conflictErr := w.ConflictFiles(ctx)
	if conflictErr != nil {
		return nil, conflictErr
	}
	if len(conflicts) > 0 {
		return conflicts, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func (w *Worktree) ConflictFiles(ctx context.Context) ([]string, error) {
	out, err := git(ctx, w.Path, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	files := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

func (w *Worktree) Add(ctx context.Context, paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"add", "--"}, paths...)
	_, err := git(ctx, w.Path, args...)
	return err
}

func (w *Worktree) CommitMerge(ctx context.Context, conflictPaths ...string) error {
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
	_, err = git(ctx, w.Path, "commit", "--no-gpg-sign", "--no-edit")
	return err
}

func (w *Worktree) AbortMerge(ctx context.Context) error {
	_, err := git(ctx, w.Path, "merge", "--abort")
	return err
}

// AbortMergeAndReset desfaz um merge em andamento e garante HEAD == oldHead,
// sem MERGE_HEAD remanescente, mesmo que git merge --abort falhe.
func (w *Worktree) AbortMergeAndReset(ctx context.Context, oldHead string) error {
	oldHead = strings.TrimSpace(oldHead)
	if oldHead == "" {
		return errors.New("AbortMergeAndReset: oldHead vazio")
	}
	var errs []error
	_, _ = git(ctx, w.Path, "merge", "--abort")
	if _, err := git(ctx, w.Path, "reset", "--hard", oldHead); err != nil {
		errs = append(errs, fmt.Errorf("reset --hard %s: %w", oldHead, err))
	}
	if existing, err := git(ctx, w.Path, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); err == nil {
		_ = existing
		out, pathErr := git(ctx, w.Path, "rev-parse", "--git-path", "MERGE_HEAD")
		if pathErr != nil {
			errs = append(errs, fmt.Errorf("resolvendo caminho de MERGE_HEAD: %w", pathErr))
		} else {
			mergeHeadPath := strings.TrimSpace(out)
			if !filepath.IsAbs(mergeHeadPath) {
				mergeHeadPath = filepath.Join(w.Path, mergeHeadPath)
			}
			if rmErr := os.Remove(mergeHeadPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("removendo MERGE_HEAD: %w", rmErr))
			}
		}
		if _, verifyErr := git(ctx, w.Path, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); verifyErr == nil {
			errs = append(errs, errors.New("MERGE_HEAD ainda existe após reset"))
		}
	}
	headOut, err := git(ctx, w.Path, "rev-parse", "HEAD")
	if err != nil {
		errs = append(errs, err)
	} else if got := strings.TrimSpace(headOut); got != oldHead {
		errs = append(errs, fmt.Errorf("HEAD %s diferente de oldHead %s", got, oldHead))
	}
	return errors.Join(errs...)
}

// HasMergeHead informa se há um merge em andamento (MERGE_HEAD presente).
func (w *Worktree) HasMergeHead(ctx context.Context) (bool, error) {
	_, err := git(ctx, w.Path, "rev-parse", "--verify", "--quiet", "MERGE_HEAD")
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (w *Worktree) Rebase(ctx context.Context, ref string) ([]string, error) {
	_, err := git(ctx, w.Path, "rebase", ref)
	conflicts, conflictErr := w.ConflictFiles(ctx)
	if conflictErr != nil {
		return nil, conflictErr
	}
	if len(conflicts) > 0 {
		return conflicts, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func (w *Worktree) AbortRebase(ctx context.Context) error {
	_, err := git(ctx, w.Path, "rebase", "--abort")
	return err
}

func (w *Worktree) PushForceWithLease(ctx context.Context) error {
	remote := NormalizeRemote(w.Remote)
	if remote == "" {
		// compatibilidade legada: pipeline novo não chama push em codebase local
		remote = "origin"
	}
	_, err := git(ctx, w.Path, "push", "--force-with-lease", "-u", remote, w.Branch)
	return err
}

func (w *Worktree) ResetHard(ctx context.Context, ref string) error {
	_, err := git(ctx, w.Path, "reset", "--hard", ref)
	return err
}

func (w *Worktree) LogOneline(ctx context.Context, from, to string, limit int) ([]string, error) {
	args := []string{"log", "--oneline"}
	if limit > 0 {
		args = append(args, "-n", strconv.Itoa(limit))
	}
	args = append(args, from+".."+to)
	out, err := git(ctx, w.Path, args...)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			commits = append(commits, line)
		}
	}
	return commits, nil
}

func (w *Worktree) Contains(ctx context.Context, ancestor string) (bool, error) {
	head, err := w.Head(ctx)
	if err != nil {
		return false, err
	}
	return w.isAncestor(ctx, ancestor, head)
}

func LockRepo(ctx context.Context, repo string) (func(), error) {
	unlock, err := acquireRepoLock(ctx, repo, 0)
	if err != nil {
		return nil, err
	}
	fsUnlock, err := lockWorktreeFS(ctx, repo)
	if err != nil {
		unlock()
		return nil, err
	}
	return func() {
		fsUnlock()
		unlock()
	}, nil
}

// LockRepoWait adquire o lock do repositório respeitando o contexto e
// desistindo após wait (<= 0 usa o comportamento de LockRepo sem timeout
// próprio). É usado pelo caminho de base_update para converter contenção em
// adiamento lock_busy em vez de esperar 60s.
func LockRepoWait(ctx context.Context, repo string, wait time.Duration) (func(), error) {
	acquireCtx := ctx
	if acquireCtx == nil {
		acquireCtx = context.Background()
	}
	var cancel context.CancelFunc
	if wait > 0 {
		if deadline, ok := acquireCtx.Deadline(); !ok || time.Until(deadline) > wait {
			acquireCtx, cancel = context.WithTimeout(acquireCtx, wait)
			defer cancel()
		}
	}
	unlock, err := acquireRepoLock(acquireCtx, repo, wait)
	if err != nil {
		return nil, err
	}
	fsUnlock, err := lockWorktreeFS(acquireCtx, repo)
	if err != nil {
		unlock()
		return nil, err
	}
	return func() {
		fsUnlock()
		unlock()
	}, nil
}

// FetchBranch executa git fetch <remote> <branch> no top-level do repositório
// que contém repo. O fetch roda sob os mesmos locks da criação de worktree
// (lockRepo + lockWorktreeFS), na mesma ordem, e não cria lock novo.
func FetchBranch(ctx context.Context, repo, remote, branch string) error {
	remote = NormalizeRemote(remote)
	branch = strings.TrimSpace(branch)
	if remote == "" || branch == "" {
		return errors.New("fetch da base: remote e branch obrigatórios")
	}
	top, err := TopLevel(ctx, repo)
	if err != nil {
		return fmt.Errorf("repositório %s não é um repo git válido: %w", repo, err)
	}
	unlock, err := LockRepo(ctx, top)
	if err != nil {
		return err
	}
	defer unlock()
	if err := fetchBranchRef(ctx, top, remote, branch); err != nil {
		return fmt.Errorf("fetch da base %s/%s: %w", remote, branch, err)
	}
	return nil
}

func FastForward(ctx context.Context, repo, branch, target string) error {
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(target) == "" {
		return errors.New("branch ou target vazio")
	}
	path, currentBranch, err := findBranchWorktree(ctx, repo, branch)
	if err != nil {
		return err
	}
	if path == "" {
		_, err := git(ctx, repo, "branch", "-f", branch, target)
		return err
	}
	if currentBranch != branch {
		return fmt.Errorf("worktree %s não está na branch %s", path, branch)
	}
	status, err := git(ctx, path, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("worktree da branch %s tem alterações não commitadas", branch)
	}
	_, err = git(ctx, path, "merge", "--ff-only", target)
	return err
}

func findBranchWorktree(ctx context.Context, repo, branch string) (string, string, error) {
	out, err := git(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", "", err
	}
	path := ""
	current := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch "):
			current = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "branch ")), "refs/heads/")
			if current == branch {
				return path, current, nil
			}
		}
	}
	return "", "", nil
}

func PushBranch(ctx context.Context, repo, remote, branch string) error {
	if strings.TrimSpace(remote) == "" {
		remote = "origin"
	}
	_, err := git(ctx, repo, "push", remote, branch)
	return err
}

func RemoteBranchSHA(ctx context.Context, repo, remote, branch string) (string, error) {
	if strings.TrimSpace(remote) == "" {
		remote = "origin"
	}
	out, err := git(ctx, repo, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func (w *Worktree) Head(ctx context.Context) (string, error) {
	out, err := git(ctx, w.Path, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// IsAncestor informa se ancestor está contido em descendant.
func (w *Worktree) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	return w.isAncestor(ctx, ancestor, descendant)
}

// RemoteHead resolve o SHA atual da branch no remoto via ls-remote.
func (w *Worktree) RemoteHead(ctx context.Context, remote, branch string) (string, error) {
	if strings.TrimSpace(remote) == "" {
		remote = "origin"
	}
	out, err := git(ctx, w.Path, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

// BranchAheadOfRemote indica se a branch local tem commits que ainda não estão
// no remoto (ou ainda não foi publicada).
func (w *Worktree) BranchAheadOfRemote(ctx context.Context, remote, branch string) (bool, error) {
	if strings.TrimSpace(branch) == "" {
		return false, nil
	}
	remoteSHA, err := w.RemoteHead(ctx, remote, branch)
	if err != nil {
		return false, err
	}
	head, err := w.Head(ctx)
	if err != nil {
		return false, err
	}
	if remoteSHA == "" {
		return true, nil
	}
	if remoteSHA == head {
		return false, nil
	}
	return w.isAncestor(ctx, remoteSHA, head)
}

func (w *Worktree) Remove(ctx context.Context, force bool) error {
	unlock := lockRepo(w.Repo)
	fsUnlock, lockErr := lockWorktreeFS(ctx, w.Repo)
	if lockErr != nil {
		unlock()
		return lockErr
	}
	args := []string{"worktree", "remove"}
	if force {
		makeTreeWritable(w.Path)
		args = append(args, "--force")
	}
	args = append(args, w.Path)
	_, err := git(ctx, w.Repo, args...)
	fsUnlock()
	unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Stat(w.Path); os.IsNotExist(statErr) {
			return nil
		}
		if _, statErr := os.Stat(w.Path); statErr == nil {
			if orphan, listErr := w.isOrphanedDir(ctx); listErr == nil && orphan {
				abs := w.Path
				if resolved, absErr := filepath.Abs(w.Path); absErr == nil {
					abs = resolved
				}
				return fmt.Errorf("worktree removida do git, mas diretório ficou órfão em %s: %w", abs, err)
			}
		}
	}
	return err
}

// makeTreeWritable adiciona o bit de escrita do usuário (u+w) a diretórios e
// arquivos regulares sob root, preservando os demais bits e sem seguir
// symlinks. Erros individuais são ignorados (best-effort).
func makeTreeWritable(root string) {
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil
		}
		mode := info.Mode().Perm()
		if mode&0o200 != 0 {
			return nil
		}
		_ = os.Chmod(path, mode|0o200)
		return nil
	})
}

// isOrphanedDir informa se w.Path existe mas não está mais registrado em
// git worktree list --porcelain do repositório.
func (w *Worktree) isOrphanedDir(ctx context.Context) (bool, error) {
	out, err := git(ctx, w.Repo, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	target := w.Path
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "worktree ") {
			continue
		}
		listed := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		if sameWorktreePath(listed, target) {
			return false, nil
		}
	}
	return true, nil
}

func sameWorktreePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil && errB == nil && filepath.Clean(absA) == filepath.Clean(absB) {
		return true
	}
	canonA := canonicalWorktreePath(a, absA, errA)
	canonB := canonicalWorktreePath(b, absB, errB)
	return canonA != "" && canonA == canonB
}

func canonicalWorktreePath(original, abs string, absErr error) string {
	candidates := []string{}
	if absErr == nil {
		candidates = append(candidates, abs)
	}
	candidates = append(candidates, original)
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			return filepath.Clean(resolved)
		}
		return filepath.Clean(candidate)
	}
	return ""
}

func BranchExists(ctx context.Context, repo, branch string) (bool, error) {
	if strings.TrimSpace(branch) == "" {
		return false, nil
	}
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func BranchMerged(ctx context.Context, repo, branch, base string) (bool, error) {
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(base) == "" {
		return false, nil
	}
	_, err := git(ctx, repo, "merge-base", "--is-ancestor", branch, base)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// refExists verifica localmente se uma ref existe no repositório (sem fetch).
func refExists(ctx context.Context, repo, ref string) (bool, error) {
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", ref)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// ResolveBaseRef resolve a ref da base disponível no clone, priorizando a
// branch local e caindo para refs/remotes/<remote>/<base> na ausência dela.
func ResolveBaseRef(ctx context.Context, repo, base, remote string) (string, bool, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return "", false, nil
	}
	local := "refs/heads/" + base
	exists, err := refExists(ctx, repo, local)
	if err != nil {
		return "", false, err
	}
	if exists {
		return local, true, nil
	}
	remote = NormalizeRemote(remote)
	if remote == "" {
		return "", false, nil
	}
	remoteRef := "refs/remotes/" + remote + "/" + base
	exists, err = refExists(ctx, repo, remoteRef)
	if err != nil {
		return "", false, err
	}
	if exists {
		return remoteRef, true, nil
	}
	return "", false, nil
}

// BranchMergedInBase checa se branch é ancestral da base resolvida no clone.
// Retorna merged, baseFound e erro; base ausente não é erro.
func BranchMergedInBase(ctx context.Context, repo, branch, base, remote string) (bool, bool, error) {
	baseRef, baseFound, err := ResolveBaseRef(ctx, repo, base, remote)
	if err != nil {
		return false, false, err
	}
	if !baseFound {
		return false, false, nil
	}
	if strings.TrimSpace(branch) == "" {
		return false, true, nil
	}
	_, err = git(ctx, repo, "merge-base", "--is-ancestor", branch, baseRef)
	if err == nil {
		return true, true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, true, nil
	}
	return false, true, err
}

func DeleteBranch(ctx context.Context, repo, branch string, force bool) error {
	if strings.TrimSpace(branch) == "" {
		return errors.New("branch vazia")
	}
	unlock := lockRepo(repo)
	fsUnlock, lockErr := lockWorktreeFS(ctx, repo)
	if lockErr != nil {
		unlock()
		return lockErr
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := git(ctx, repo, "branch", flag, branch)
	fsUnlock()
	unlock()
	return err
}

func Prune(ctx context.Context, repo string) error {
	unlock := lockRepo(repo)
	fsUnlock, lockErr := lockWorktreeFS(ctx, repo)
	if lockErr != nil {
		unlock()
		return lockErr
	}
	_, err := git(ctx, repo, "worktree", "prune", "--expire", "now")
	fsUnlock()
	unlock()
	return err
}

func DefaultBranch(ctx context.Context, repo, remote string) string {
	remote = NormalizeRemote(remote)
	if remote != "" {
		out, err := git(ctx, repo, "symbolic-ref", "refs/remotes/"+remote+"/HEAD", "--short")
		if err == nil {
			name := strings.TrimSpace(out)
			if name != "" {
				return strings.TrimPrefix(name, remote+"/")
			}
		}
	}
	for _, candidate := range []string{"main", "master"} {
		if _, err := git(ctx, repo, "rev-parse", "--verify", candidate); err == nil {
			return candidate
		}
	}
	out, err := git(ctx, repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err == nil {
		name := strings.TrimSpace(out)
		if name != "" && name != "HEAD" {
			return name
		}
	}
	return "main"
}

func ensureExcluded(ctx context.Context, wtPath, pattern string) error {
	out, err := git(ctx, wtPath, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	excludePath := strings.TrimSpace(out)
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(wtPath, excludePath)
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	file, err := os.OpenFile(excludePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		if _, err := file.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = file.WriteString(pattern + "\n")
	return err
}

func lockWorktreeFS(ctx context.Context, repo string) (func(), error) {
	out, err := git(ctx, repo, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	commonDir := strings.TrimSpace(out)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(repo, commonDir)
	}
	lockPath := filepath.Join(commonDir, "aiw-worktree.lock")
	if err := os.MkdirAll(commonDir, 0o755); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
			_ = file.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > 2*time.Minute {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout aguardando lock de worktree em %s", lockPath)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20*time.Millisecond + time.Duration(time.Now().UnixNano()%20)*time.Millisecond):
		}
	}
}

func acquireRepoLock(ctx context.Context, repo string, wait time.Duration) (func(), error) {
	value, _ := repoLocks.LoadOrStore(repo, newRepoChannelLock())
	lock := value.(*repoChannelLock)
	if ctx == nil {
		ctx = context.Background()
	}
	var timer *time.Timer
	var timerC <-chan time.Time
	if wait > 0 {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > wait {
			timer = time.NewTimer(wait)
			timerC = timer.C
		}
	}
	if timer != nil {
		defer timer.Stop()
	}
	select {
	case <-lock.token:
		return func() { lock.token <- struct{}{} }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timerC:
		return nil, fmt.Errorf("timeout aguardando lock de repositório em %s", repo)
	}
}

type repoChannelLock struct {
	token chan struct{}
}

func newRepoChannelLock() *repoChannelLock {
	lock := &repoChannelLock{token: make(chan struct{}, 1)}
	lock.token <- struct{}{}
	return lock
}

func lockRepo(repo string) func() {
	unlock, err := acquireRepoLock(context.Background(), repo, 0)
	if err != nil {
		return func() {}
	}
	return unlock
}

func addWithRetry(ctx context.Context, repo, branch, path, base string) error {
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt)*150*time.Millisecond + time.Duration(time.Now().UnixNano()%100)*time.Millisecond
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		if _, err := git(ctx, repo, "worktree", "add", "-b", branch, path, base); err != nil {
			lastErr = err
			if _, statErr := os.Stat(path); statErr == nil {
				_ = os.RemoveAll(path)
			}
			continue
		}
		return nil
	}
	return lastErr
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitEnv(ctx, dir, nil, nil, args...)
}

func gitEnv(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// Gitlink representa uma entrada de submódulo (modo 160000) com caminho
// relativo ao repositório pai e o SHA de commit apontado.
type Gitlink struct {
	Path string
	SHA  string
}

func normalizeGitPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return path.Clean(filepath.ToSlash(p))
}

func normalizeConflictPaths(paths []string) map[string]bool {
	out := make(map[string]bool, len(paths))
	for _, p := range paths {
		if normalized := normalizeGitPath(p); normalized != "" {
			out[normalized] = true
		}
	}
	return out
}

func parseGitlinkEntries(out string, index bool) []Gitlink {
	var links []Gitlink
	for _, record := range strings.Split(out, "\x00") {
		record = strings.TrimLeft(record, "\n")
		if strings.TrimSpace(record) == "" {
			continue
		}
		tab := strings.IndexByte(record, '\t')
		if tab < 0 {
			continue
		}
		meta := strings.Fields(record[:tab])
		entryPath := record[tab+1:]
		if len(meta) < 3 || entryPath == "" {
			continue
		}
		if meta[0] != "160000" {
			continue
		}
		if index {
			// ls-files -s: <mode> <sha> <stage>
			if meta[2] != "0" {
				continue
			}
			links = append(links, Gitlink{Path: entryPath, SHA: meta[1]})
			continue
		}
		// ls-tree: <mode> <type> <sha>
		links = append(links, Gitlink{Path: entryPath, SHA: meta[2]})
	}
	sort.Slice(links, func(i, j int) bool { return links[i].Path < links[j].Path })
	return links
}

func listIndexGitlinks(ctx context.Context, dir string) ([]Gitlink, error) {
	out, err := git(ctx, dir, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	return parseGitlinkEntries(out, true), nil
}

func listTreeGitlinks(ctx context.Context, dir, ref string) (map[string]string, error) {
	out, err := git(ctx, dir, "ls-tree", "-r", "-z", ref)
	if err != nil {
		return nil, err
	}
	links := parseGitlinkEntries(out, false)
	result := make(map[string]string, len(links))
	for _, gl := range links {
		result[gl.Path] = gl.SHA
	}
	return result, nil
}

func gitlinkInTree(ctx context.Context, dir, ref, p string) (string, bool, error) {
	out, _, err := gitOutput(ctx, dir, "ls-tree", "-z", ref, "--", p)
	if err != nil {
		return "", false, err
	}
	for _, gl := range parseGitlinkEntries(out, false) {
		if normalizeGitPath(gl.Path) == normalizeGitPath(p) {
			return gl.SHA, true, nil
		}
	}
	return "", false, nil
}

// GitlinksInIndex lista as entradas de submódulo (stage 0) no índice.
func (w *Worktree) GitlinksInIndex(ctx context.Context) ([]Gitlink, error) {
	return listIndexGitlinks(ctx, w.Path)
}

// GitlinksInTree lista os gitlinks da árvore de ref (caminho -> SHA).
func (w *Worktree) GitlinksInTree(ctx context.Context, ref string) (map[string]string, error) {
	return listTreeGitlinks(ctx, w.Path, ref)
}

var ErrSubmoduleAlignment = errors.New("falha no alinhamento de submódulos")

type SubmoduleAlignmentError struct {
	Path     string
	Expected string
	Actual   string
	Reason   string
	Err      error
}

func (e *SubmoduleAlignmentError) Error() string {
	msg := fmt.Sprintf("submódulo %s: esperado %s, obtido %s", e.Path, e.Expected, e.Actual)
	if reason := strings.TrimSpace(e.Reason); reason != "" {
		msg += ": " + reason
	}
	return msg
}

func (e *SubmoduleAlignmentError) Unwrap() error { return e.Err }

func (e *SubmoduleAlignmentError) Is(target error) bool { return target == ErrSubmoduleAlignment }

// AlignSubmodules alinha o checkout de todos os submódulos ao gitlink do
// índice do worktree, recursivamente. Caminhos em conflictPaths são ignorados
// (a resolução do conflito decide o gitlink).
func (w *Worktree) AlignSubmodules(ctx context.Context, conflictPaths ...string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	links, err := listIndexGitlinks(ctx, w.Path)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	conflicts := normalizeConflictPaths(conflictPaths)
	for _, gl := range links {
		if conflicts[normalizeGitPath(gl.Path)] {
			continue
		}
		if err := alignSubmodule(ctx, w.Path, gl.Path, gl.SHA, gl.Path); err != nil {
			return err
		}
	}
	return nil
}

func alignSubmodule(ctx context.Context, parentDir, subPath, expectedSHA, displayPath string) error {
	expectedSHA = strings.TrimSpace(expectedSHA)
	childDir := filepath.Join(parentDir, filepath.FromSlash(subPath))
	var reasons []string
	appendReason := func(value string) {
		if value = strings.TrimSpace(value); value != "" {
			reasons = append(reasons, value)
		}
	}
	reasonText := func() string {
		return strings.Join(reasons, "; ")
	}
	fail := func(actual string) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return &SubmoduleAlignmentError{
			Path:     displayPath,
			Expected: expectedSHA,
			Actual:   actual,
			Reason:   reasonText(),
		}
	}
	headOfChild := func() (string, error) {
		if info, statErr := os.Stat(childDir); statErr != nil || !info.IsDir() {
			if statErr == nil {
				statErr = fmt.Errorf("caminho não é diretório: %s", childDir)
			}
			return "", fmt.Errorf("checkout do submódulo ausente em %s: %w", childDir, statErr)
		}
		out, stderr, err := gitOutput(ctx, childDir, "rev-parse", "HEAD")
		if err != nil {
			appendReason(stderr)
			return "", fmt.Errorf("rev-parse HEAD em %s: %w", childDir, err)
		}
		return strings.TrimSpace(out), nil
	}

	// 1. Caminho padrão: inicializa/atualiza o submódulo pelo remoto configurado.
	_, stderr, err := gitOutput(ctx, parentDir, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive", "--", subPath)
	if err != nil {
		appendReason(stderr)
		if strings.TrimSpace(stderr) == "" {
			appendReason(err.Error())
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	actual, headErr := headOfChild()
	if headErr != nil {
		appendReason(headErr.Error())
	}

	if headErr != nil || actual != expectedSHA {
		// 2. Fallback: buscar o commit pela URL declarada no .gitmodules.
		rawURL, urlErr := submoduleURL(ctx, parentDir, subPath)
		if urlErr != nil {
			appendReason(urlErr.Error())
		}
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			appendReason(".gitmodules sem URL para " + subPath)
			return fail(actual)
		}
		resolvedURL, resolveErr := resolveSubmoduleURL(ctx, parentDir, rawURL)
		if resolveErr != nil {
			appendReason(resolveErr.Error())
			resolvedURL = rawURL
		}
		if info, statErr := os.Stat(childDir); statErr != nil || !info.IsDir() {
			if statErr == nil {
				statErr = fmt.Errorf("caminho não é diretório: %s", childDir)
			}
			appendReason(fmt.Sprintf("checkout do submódulo ausente em %s: %v", childDir, statErr))
			return fail(actual)
		}
		_, fetchStderr, fetchErr := gitOutput(ctx, childDir, "-c", "protocol.file.allow=always", "fetch", resolvedURL, expectedSHA)
		if fetchErr != nil {
			appendReason(fetchStderr)
			_, refsStderr, refsErr := gitOutput(ctx, childDir, "-c", "protocol.file.allow=always", "fetch", resolvedURL,
				"+refs/heads/*:refs/remotes/aiw-fallback/*",
				"+refs/tags/*:refs/remotes/aiw-fallback/tags/*")
			if refsErr != nil {
				appendReason(refsStderr)
			}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		_, stderr2, err2 := gitOutput(ctx, parentDir, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "--recursive", "--", subPath)
		if err2 != nil {
			appendReason(stderr2)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if actual, headErr = headOfChild(); headErr != nil {
			appendReason(headErr.Error())
		}
		if headErr != nil || actual != expectedSHA {
			if _, _, catErr := gitOutput(ctx, childDir, "cat-file", "-e", expectedSHA+"^{commit}"); catErr == nil {
				_, coStderr, coErr := gitOutput(ctx, childDir, "checkout", "--detach", expectedSHA)
				if coErr != nil {
					appendReason(coStderr)
				}
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				if actual, headErr = headOfChild(); headErr != nil {
					appendReason(headErr.Error())
				}
			}
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if headErr != nil || actual != expectedSHA {
		return fail(actual)
	}

	// 3. Alinhar submódulos aninhados conforme a árvore do HEAD do filho.
	out, stderr, err := gitOutput(ctx, childDir, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		appendReason(stderr)
		return fail(actual)
	}
	for _, nested := range parseGitlinkEntries(out, false) {
		if err := alignSubmodule(ctx, childDir, nested.Path, nested.SHA, displayPath+"/"+nested.Path); err != nil {
			return err
		}
	}
	return nil
}

func submoduleURL(ctx context.Context, parentDir, subPath string) (string, error) {
	out, stderr, err := gitOutput(ctx, parentDir, "config", "--file", ".gitmodules", "--get-regexp", `^submodule\..*\.(path|url)$`)
	if err != nil {
		if strings.TrimSpace(stderr) != "" {
			return "", fmt.Errorf("lendo .gitmodules: %s", strings.TrimSpace(stderr))
		}
		return "", fmt.Errorf("lendo .gitmodules: %w", err)
	}
	target := normalizeGitPath(subPath)
	paths := map[string]string{}
	urls := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, " ", 2)
		if len(fields) != 2 {
			continue
		}
		rest := strings.TrimPrefix(fields[0], "submodule.")
		value := strings.TrimSpace(fields[1])
		switch {
		case strings.HasSuffix(rest, ".path"):
			paths[strings.TrimSuffix(rest, ".path")] = value
		case strings.HasSuffix(rest, ".url"):
			urls[strings.TrimSuffix(rest, ".url")] = value
		}
	}
	for name, p := range paths {
		if normalizeGitPath(p) == target {
			return strings.TrimSpace(urls[name]), nil
		}
	}
	return "", nil
}

func resolveSubmoduleURL(ctx context.Context, parentDir, rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if !strings.HasPrefix(rawURL, "./") && !strings.HasPrefix(rawURL, "../") {
		return rawURL, nil
	}
	base := ""
	if out, _, err := gitOutput(ctx, parentDir, "config", "--get", "remote.origin.url"); err == nil {
		base = strings.TrimSpace(out)
	}
	if base == "" {
		if out, _, err := gitOutput(ctx, parentDir, "remote"); err == nil {
			for _, name := range strings.Fields(out) {
				if u, _, uErr := gitOutput(ctx, parentDir, "config", "--get", "remote."+name+".url"); uErr == nil {
					if trimmed := strings.TrimSpace(u); trimmed != "" {
						base = trimmed
						break
					}
				}
			}
		}
	}
	if base == "" {
		base = parentDir
	}
	if strings.Contains(base, "://") {
		if strings.HasPrefix(base, "file://") {
			parsed, err := url.Parse(base)
			if err != nil {
				return "", fmt.Errorf("resolvendo URL relativa do submódulo: %w", err)
			}
			dir := path.Dir(parsed.Path)
			joined := path.Clean(path.Join(dir, filepath.ToSlash(rawURL)))
			parsed.Path = joined
			return parsed.String(), nil
		}
		parsed, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("resolvendo URL relativa do submódulo: %w", err)
		}
		dir := path.Dir(parsed.Path)
		ref, err := url.Parse(rawURL)
		if err != nil {
			return "", fmt.Errorf("resolvendo URL relativa do submódulo: %w", err)
		}
		baseRef := *parsed
		baseRef.Path = strings.TrimSuffix(dir, "/") + "/"
		return baseRef.ResolveReference(ref).String(), nil
	}
	basePath := strings.TrimPrefix(base, "file://")
	dir := filepath.Dir(basePath)
	joined := filepath.Clean(filepath.Join(dir, filepath.FromSlash(rawURL)))
	return joined, nil
}

// CheckPushGitlinks bloqueia o push quando o HEAD do worktree em dir regride um
// pin de submódulo já superado pela base. Usa apenas árvores e histórico do
// repositório pai, sem exigir objetos dos submódulos.
func CheckPushGitlinks(ctx context.Context, dir, remote, baseRef string) error {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return errors.New("push bloqueado: base vazia para verificar submódulos")
	}
	remote = NormalizeRemote(remote)
	var baseSHA string
	if remote != "" {
		_ = fetchBranchRef(ctx, dir, remote, baseRef)
		var remoteErr error
		baseSHA, remoteErr = ResolveCommit(ctx, dir, remote+"/"+baseRef)
		if remoteErr != nil {
			var localErr error
			baseSHA, localErr = ResolveCommit(ctx, dir, baseRef)
			if localErr != nil {
				return fmt.Errorf("push bloqueado: base %s indisponível para verificar submódulos: %v; %w", baseRef, remoteErr, localErr)
			}
		}
	} else {
		var err error
		baseSHA, err = ResolveCommit(ctx, dir, baseRef)
		if err != nil {
			return fmt.Errorf("push bloqueado: base %s indisponível para verificar submódulos: %w", baseRef, err)
		}
	}
	headSHA, err := ResolveCommit(ctx, dir, "HEAD")
	if err != nil {
		return fmt.Errorf("push bloqueado: HEAD indisponível: %w", err)
	}
	mbOut, mbStderr, err := gitOutput(ctx, dir, "merge-base", "HEAD", baseSHA)
	mbSHA := strings.TrimSpace(mbOut)
	if err != nil || mbSHA == "" {
		reason := strings.TrimSpace(mbStderr)
		if err != nil {
			return fmt.Errorf("push bloqueado: sem merge-base entre HEAD e %s: %v: %s", baseRef, err, reason)
		}
		return fmt.Errorf("push bloqueado: sem merge-base entre HEAD e %s", baseRef)
	}
	headLinks, err := listTreeGitlinks(ctx, dir, headSHA)
	if err != nil {
		return err
	}
	baseLinks, err := listTreeGitlinks(ctx, dir, baseSHA)
	if err != nil {
		return err
	}
	mbLinks, err := listTreeGitlinks(ctx, dir, mbSHA)
	if err != nil {
		return err
	}
	var blocked []string
	for p, headPin := range headLinks {
		basePin, ok := baseLinks[p]
		if !ok || headPin == basePin {
			continue
		}
		if mbPin, ok := mbLinks[p]; ok && mbPin == headPin {
			continue
		}
		history, err := baseGitlinkHistory(ctx, dir, baseSHA, p)
		if err != nil {
			return err
		}
		if history[headPin] {
			blocked = append(blocked, fmt.Sprintf("push bloqueado: submódulo %s em %s regrediria o pin da base %s (%s)", p, headPin, basePin, baseRef))
		}
	}
	if len(blocked) > 0 {
		sort.Strings(blocked)
		return errors.New(strings.Join(blocked, "; "))
	}
	return nil
}

func (w *Worktree) CheckPushGitlinks(ctx context.Context, baseRef string) error {
	return CheckPushGitlinks(ctx, w.Path, NormalizeRemote(w.Remote), baseRef)
}

func baseGitlinkHistory(ctx context.Context, dir, baseSHA, p string) (map[string]bool, error) {
	history := map[string]bool{}
	if sha, ok, err := gitlinkInTree(ctx, dir, baseSHA, p); err == nil && ok {
		history[sha] = true
	}
	out, _, err := gitOutput(ctx, dir, "log", "--full-history", "--format=%H", baseSHA, "--", p)
	if err != nil {
		return nil, err
	}
	for _, commit := range strings.Fields(out) {
		sha, ok, err := gitlinkInTree(ctx, dir, commit, p)
		if err != nil {
			return nil, err
		}
		if ok {
			history[sha] = true
		}
	}
	return history, nil
}
