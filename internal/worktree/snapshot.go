package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	runArtifactsDir = ".aiw-run"
	restorePasses   = 2
)

// Snapshot é o estado do worktree em um instante: HEAD, índice e conteúdo.
// Arquivos ignorados pelo git e .aiw-run ficam de fora e nunca são tocados.
type Snapshot struct {
	head      string
	branch    string
	tree      string
	index     []byte
	indexTime time.Time
	ignored   []string
	modes     map[string]os.FileMode
}

// Snapshot registra o estado atual sem alterar índice, HEAD nem arquivos.
func (w *Worktree) Snapshot(ctx context.Context) (*Snapshot, error) {
	head, err := w.Head(ctx)
	if err != nil {
		return nil, err
	}
	ignored, err := ignoredPaths(ctx, w.Path)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{head: strings.TrimSpace(head), branch: symbolicHead(ctx, w.Path), ignored: ignored}
	indexPath, err := w.indexPath(ctx)
	if err != nil {
		return nil, err
	}
	if s.index, s.indexTime, err = readIndex(indexPath); err != nil {
		return nil, err
	}
	err = w.withContentIndex(ctx, s.ignored, func(_ []string, tree string) error {
		s.tree = tree
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.modes, err = treeFileModes(ctx, w.Path, s.tree); err != nil {
		return nil, err
	}
	return s, nil
}

// ContentTree devolve a árvore git do conteúdo atual do worktree, excluindo
// .aiw-run e caminhos ignorados, sem alterar HEAD, branch, índice real ou
// arquivos.
func (w *Worktree) ContentTree(ctx context.Context) (string, error) {
	ignored, err := ignoredPaths(ctx, w.Path)
	if err != nil {
		return "", err
	}
	var tree string
	err = w.withContentIndex(ctx, ignored, func(_ []string, result string) error {
		tree = result
		return nil
	})
	if err != nil {
		return "", err
	}
	return tree, nil
}

// DiffTrees produz o diff entre duas árvores git, incluindo criação,
// modificação e remoção, sem tocar índice, HEAD, branch ou worktree.
func (w *Worktree) DiffTrees(ctx context.Context, fromTree, toTree string) (string, error) {
	fromTree = strings.TrimSpace(fromTree)
	toTree = strings.TrimSpace(toTree)
	if fromTree == "" || toTree == "" {
		return "", errors.New("diff entre árvores exige duas árvores")
	}
	return git(ctx, w.Path, "diff", "--no-color", "--no-ext-diff", "--no-renames", fromTree, toTree)
}

// HasTree informa se a árvore git existe no repositório.
func (w *Worktree) HasTree(ctx context.Context, tree string) bool {
	tree = strings.TrimSpace(tree)
	if tree == "" {
		return false
	}
	_, _, err := gitOutput(ctx, w.Path, "cat-file", "-e", tree+"^{tree}")
	return err == nil
}

// RestoreSnapshot devolve HEAD, índice e conteúdo ao estado do snapshot e
// confere o resultado. Só reescreve arquivos que mudaram desde então.
func (w *Worktree) RestoreSnapshot(ctx context.Context, s *Snapshot) error {
	if s == nil {
		return errors.New("snapshot do worktree ausente")
	}
	if branch := symbolicHead(ctx, w.Path); branch != s.branch {
		return fmt.Errorf("a branch do worktree mudou de %q para %q", s.branch, branch)
	}
	head, err := w.Head(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(head) != s.head {
		if _, err := git(ctx, w.Path, "reset", "--soft", s.head); err != nil {
			return err
		}
	}

	// A segunda passagem cobre .gitignore editado: um arquivo novo que a rodada
	// escondeu só aparece depois que o .gitignore original volta.
	links := map[string]string{}
	for pass := 0; pass < restorePasses; pass++ {
		done := false
		err := w.withContentIndex(ctx, s.ignored, func(env []string, tree string) error {
			if tree == s.tree {
				done = true
				return nil
			}
			changed, err := changedGitlinks(ctx, w.Path, tree, s.tree)
			if err != nil {
				return err
			}
			for path, sha := range changed {
				links[path] = sha
			}
			_, err = gitEnv(ctx, w.Path, env, nil, "read-tree", "--reset", "-u", s.tree)
			return err
		})
		if err != nil {
			return err
		}
		if done {
			break
		}
	}

	if err := applyFileModes(w.Path, s.modes); err != nil {
		return err
	}
	indexPath, err := w.indexPath(ctx)
	if err != nil {
		return err
	}
	if err := replaceIndex(indexPath, s.index, s.indexTime); err != nil {
		return err
	}
	for path, sha := range links {
		if err := alignSubmodule(ctx, w.Path, path, sha, path); err != nil {
			return err
		}
	}

	if head, err = w.Head(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(head) != s.head {
		return fmt.Errorf("HEAD %s diferente do início da rodada (%s)", strings.TrimSpace(head), s.head)
	}
	return w.withContentIndex(ctx, s.ignored, func(_ []string, tree string) error {
		if tree != s.tree {
			return fmt.Errorf("conteúdo do worktree (%s) diferente do início da rodada (%s)", tree, s.tree)
		}
		return nil
	})
}

// treeFileModes lê as permissões reais dos arquivos regulares da árvore antes
// da rodada, para que RestoreSnapshot as preserve independente do umask.
func treeFileModes(ctx context.Context, dir, tree string) (map[string]os.FileMode, error) {
	out, err := git(ctx, dir, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return nil, err
	}
	modes := map[string]os.FileMode{}
	for _, entry := range strings.Split(out, "\x00") {
		if entry == "" {
			continue
		}
		meta, entryPath, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 2 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(entryPath))
		info, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		if info.Mode().IsRegular() {
			modes[entryPath] = info.Mode().Perm()
		}
	}
	return modes, nil
}

// applyFileModes devolve às permissões originais os arquivos regulares
// restaurados pelo git; arquivos cujo conteúdo/estado não mudou também têm o
// modo conferido, sem alterar o conteúdo.
func applyFileModes(dir string, modes map[string]os.FileMode) error {
	for entryPath, mode := range modes {
		full := filepath.Join(dir, filepath.FromSlash(entryPath))
		info, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() == mode {
			continue
		}
		if err := os.Chmod(full, mode); err != nil {
			return err
		}
	}
	return nil
}

// ignoredPaths lista o que o git ignora agora. Uma pasta só aparece inteira se
// ela mesma casa com uma regra: "ls-files --directory" também agruparia pastas
// que só contêm ignorados e esconderia arquivos novos criados nelas.
func ignoredPaths(ctx context.Context, dir string) ([]string, error) {
	out, err := gitEnv(ctx, dir, []string{"GIT_OPTIONAL_LOCKS=0"}, nil, "status", "--porcelain", "-z",
		"--ignored=matching", "--untracked-files=all", "--no-renames", "--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range strings.Split(out, "\x00") {
		if path, ok := strings.CutPrefix(entry, "!! "); ok {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// withContentIndex monta um índice temporário com o conteúdo atual do worktree,
// sem .aiw-run nem os caminhos em ignored, e o entrega com a árvore resultante.
func (w *Worktree) withContentIndex(ctx context.Context, ignored []string, use func(env []string, tree string) error) error {
	indexPath, err := w.indexPath(ctx)
	if err != nil {
		return err
	}
	data, modTime, err := readIndex(indexPath)
	if err != nil {
		return err
	}
	temporary, err := writeTemporaryIndex(filepath.Dir(indexPath), data, modTime)
	if err != nil {
		return err
	}
	defer os.Remove(temporary)
	env := []string{"GIT_INDEX_FILE=" + temporary}
	if _, err := gitEnv(ctx, w.Path, env, nil, "add", "-A"); err != nil {
		return err
	}
	excluded := strings.Join(append([]string{runArtifactsDir}, ignored...), "\x00")
	if _, err := gitEnv(ctx, w.Path, env, strings.NewReader(excluded), "--literal-pathspecs", "rm", "-r", "-q", "-f",
		"--cached", "--ignore-unmatch", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return err
	}
	tree, err := gitEnv(ctx, w.Path, env, nil, "write-tree")
	if err != nil {
		return err
	}
	return use(env, strings.TrimSpace(tree))
}

func (w *Worktree) indexPath(ctx context.Context) (string, error) {
	out, err := git(ctx, w.Path, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(out)
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.Path, path)
	}
	return filepath.Abs(path)
}

func readIndex(path string) ([]byte, time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := os.ReadFile(path)
	return data, info.ModTime(), err
}

// writeTemporaryIndex preserva o mtime do índice de origem: o git o compara com
// o dos arquivos para detectar alterações feitas no mesmo segundo.
func writeTemporaryIndex(dir string, data []byte, modTime time.Time) (string, error) {
	file, err := os.CreateTemp(dir, "aiw-index-*")
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Close())
	if err == nil {
		err = os.Chtimes(file.Name(), modTime, modTime)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(file.Name()))
	}
	return file.Name(), nil
}

func replaceIndex(path string, data []byte, modTime time.Time) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	temporary, err := writeTemporaryIndex(filepath.Dir(path), data, modTime)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chmod(temporary, info.Mode().Perm()), os.Rename(temporary, path)); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// symbolicHead devolve a branch atual, ou "" com HEAD destacado.
func symbolicHead(ctx context.Context, dir string) string {
	out, _, err := gitOutput(ctx, dir, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// changedGitlinks devolve os submódulos de target com pin diferente em current.
func changedGitlinks(ctx context.Context, dir, current, target string) (map[string]string, error) {
	before, err := listTreeGitlinks(ctx, dir, target)
	if err != nil {
		return nil, err
	}
	now, err := listTreeGitlinks(ctx, dir, current)
	if err != nil {
		return nil, err
	}
	for path, sha := range before {
		if now[path] == sha {
			delete(before, path)
		}
	}
	return before, nil
}
