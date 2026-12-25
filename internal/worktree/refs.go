package worktree

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// SetRef aponta ref para commit no repositório que contém dir.
func SetRef(ctx context.Context, dir, ref, commit string) error {
	ref = strings.TrimSpace(ref)
	commit = strings.TrimSpace(commit)
	if !strings.HasPrefix(ref, "refs/aiw/") || strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("ref inválida para preservação: %q", ref)
	}
	if commit == "" {
		return errors.New("commit vazio ao gravar ref de preservação")
	}
	resolved, err := ResolveCommit(ctx, dir, commit)
	if err != nil {
		return fmt.Errorf("commit %s indisponível para preservação: %w", commit, err)
	}
	if _, err := git(ctx, dir, "update-ref", ref, resolved); err != nil {
		return err
	}
	return nil
}

// DeleteRef remove ref do repositório, tolerando ref inexistente.
func DeleteRef(ctx context.Context, dir, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.TrimSpace(dir) == "" {
		return nil
	}
	exists, err := RefExists(ctx, dir, ref)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	_, err = git(ctx, dir, "update-ref", "-d", ref)
	return err
}

// RefCommit devolve o SHA do commit apontado por ref.
func RefCommit(ctx context.Context, dir, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("ref vazia")
	}
	return ResolveCommit(ctx, dir, ref)
}

// ValidateResolutionCommit confirma que commit existe, tem fromHead como
// primeiro pai, contém toCommit e não tem a mesma árvore de fromHead.
func ValidateResolutionCommit(ctx context.Context, dir, commit, fromHead, toCommit string) error {
	commit = strings.TrimSpace(commit)
	fromHead = strings.TrimSpace(fromHead)
	toCommit = strings.TrimSpace(toCommit)
	if commit == "" || fromHead == "" || toCommit == "" {
		return errors.New("resolução preservada sem commit/from_head/to_commit")
	}
	resolved, err := ResolveCommit(ctx, dir, commit)
	if err != nil {
		return fmt.Errorf("commit de resolução %s ausente ou inválido: %w", commit, err)
	}
	parent, err := git(ctx, dir, "rev-parse", "--verify", resolved+"^1")
	if err != nil {
		return fmt.Errorf("commit de resolução %s sem pai: %w", resolved, err)
	}
	if got := strings.TrimSpace(parent); got != fromHead {
		return fmt.Errorf("commit de resolução %s tem pai %s, esperado from_head %s", resolved, got, fromHead)
	}
	_, stderr, err := gitOutput(ctx, dir, "merge-base", "--is-ancestor", toCommit, resolved)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return fmt.Errorf("commit de resolução %s não contém to_commit %s", resolved, toCommit)
		}
		return fmt.Errorf("verificando ancestralidade de %s em %s: %w: %s", toCommit, resolved, err, strings.TrimSpace(stderr))
	}
	tree, err := git(ctx, dir, "rev-parse", "--verify", resolved+"^{tree}")
	if err != nil {
		return fmt.Errorf("árvore do commit de resolução %s: %w", resolved, err)
	}
	oldTree, err := git(ctx, dir, "rev-parse", "--verify", fromHead+"^{tree}")
	if err != nil {
		return fmt.Errorf("árvore de from_head %s: %w", fromHead, err)
	}
	if strings.TrimSpace(tree) == strings.TrimSpace(oldTree) {
		return fmt.Errorf("commit de resolução %s tem árvore idêntica a from_head %s", resolved, fromHead)
	}
	return nil
}

// ResetHardChecked valida worktree limpo e HEAD==oldHead, executa reset --hard
// para target e confirma o resultado, tentando restaurar oldHead em erro.
func ResetHardChecked(ctx context.Context, dir, oldHead, target string) error {
	oldHead = strings.TrimSpace(oldHead)
	target = strings.TrimSpace(target)
	if oldHead == "" || target == "" {
		return errors.New("ResetHardChecked exige oldHead e target")
	}
	w := &Worktree{Path: dir}
	status, err := w.Status(ctx)
	if err != nil {
		return fmt.Errorf("verificando worktree limpo: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("worktree com alterações não commitadas antes de reaplicar resolução:\n%s", strings.TrimRight(status, "\n"))
	}
	head, err := w.Head(ctx)
	if err != nil {
		return fmt.Errorf("lendo HEAD antes de reaplicar resolução: %w", err)
	}
	if head != oldHead {
		return fmt.Errorf("HEAD %s diferente de oldHead %s antes de reaplicar resolução", head, oldHead)
	}
	if _, err := git(ctx, dir, "reset", "--hard", target); err != nil {
		restore := w.ResetHard(context.WithoutCancel(ctx), oldHead)
		if restore != nil {
			return errors.Join(fmt.Errorf("reset --hard %s: %w", target, err), fmt.Errorf("restaurando %s: %w", oldHead, restore))
		}
		return fmt.Errorf("reset --hard %s: %w", target, err)
	}
	head, err = w.Head(ctx)
	if err == nil && head != target {
		err = fmt.Errorf("HEAD %s diferente de target %s", head, target)
	}
	if err != nil {
		restore := w.ResetHard(context.WithoutCancel(ctx), oldHead)
		if restore != nil {
			return errors.Join(err, fmt.Errorf("restaurando %s: %w", oldHead, restore))
		}
		return err
	}
	return nil
}
