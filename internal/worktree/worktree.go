package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	_, err := git(ctx, w.Path, "fetch", remote, ref)
	return err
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
	conflicts, err := w.Merge(ctx, target)
	if err != nil && len(conflicts) == 0 {
		return result, err
	}
	result.Merged = true
	result.Conflicts = conflicts
	if len(conflicts) == 0 {
		w.BaseCommit = target
	}
	return result, nil
}

func (w *Worktree) resolveBase(ctx context.Context, baseRef string) (string, error) {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = DefaultBranch(ctx, w.Repo, w.Remote)
	}
	if remote := NormalizeRemote(w.Remote); remote != "" {
		if _, err := git(ctx, w.Path, "fetch", remote, baseRef); err == nil {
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

func (w *Worktree) CommitMerge(ctx context.Context) error {
	if _, err := git(ctx, w.Path, "add", "-A"); err != nil {
		return err
	}
	if err := rejectDependencyPaths(ctx, w.Path); err != nil {
		return err
	}
	_, err := git(ctx, w.Path, "commit", "--no-gpg-sign", "--no-edit")
	return err
}

func (w *Worktree) AbortMerge(ctx context.Context) error {
	_, err := git(ctx, w.Path, "merge", "--abort")
	return err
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
	unlock := lockRepo(repo)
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
	if _, err := git(ctx, top, "fetch", remote, branch); err != nil {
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
	}
	return err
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

func lockRepo(repo string) func() {
	value, _ := repoLocks.LoadOrStore(repo, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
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
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
