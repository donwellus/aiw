package worktree

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// safeBranchType é o formato aceito para o prefixo tipado de uma branch de run
// (Conventional Commits): minúsculas, dígitos e hífen, começando por letra.
var safeBranchType = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// conventionalTitle reconhece "tipo", "tipo(escopo)", "tipo!" e
// "tipo(escopo)!" seguidos de ":" e uma descrição não vazia. O tipo é
// capturado sem normalização de caixa.
var conventionalTitle = regexp.MustCompile(`^([a-z][a-z0-9-]*)(\([^()\r\n]+\))?!?:\s*\S`)

// ErrDetachedHead indica que o worktree está em HEAD destacado.
var ErrDetachedHead = errors.New("worktree em HEAD destacado")

// SplitRunBranch reconhece o formato <prefixo>/<run-id> de uma branch de run.
// É puramente sintático: SplitRunBranch("feature/foo") devolve ("foo", true) e
// não prova que a branch pertence a um run do AIW.
func SplitRunBranch(branch string) (string, bool) {
	prefix, suffix, ok := strings.Cut(branch, "/")
	if !ok || strings.Contains(suffix, "/") {
		return "", false
	}
	if prefix != "aiw" && !safeBranchType.MatchString(prefix) {
		return "", false
	}
	if suffix == "" || suffix == "." || suffix == ".." {
		return "", false
	}
	if strings.ContainsAny(suffix, " \t\r\n\v\f") {
		return "", false
	}
	return suffix, true
}

// IsRunBranchForID é verdadeiro somente quando SplitRunBranch reconhece a
// branch e o ID extraído é exatamente runID.
func IsRunBranchForID(branch, runID string) bool {
	id, ok := SplitRunBranch(branch)
	return ok && id == runID
}

// BranchForRun devolve <tipo>/<run-id> quando prefixMode é "type" e o título
// segue Conventional Commits com tipo seguro; caso contrário aiw/<run-id>.
func BranchForRun(prefixMode, runID, title string) string {
	if !strings.EqualFold(strings.TrimSpace(prefixMode), "type") {
		return "aiw/" + runID
	}
	match := conventionalTitle.FindStringSubmatch(strings.TrimSpace(title))
	if len(match) < 2 {
		return "aiw/" + runID
	}
	branchType := match[1]
	if !safeBranchType.MatchString(branchType) {
		return "aiw/" + runID
	}
	return branchType + "/" + runID
}

// HeadBranch devolve a branch atual do worktree. Retorna ErrDetachedHead
// quando o HEAD está destacado.
func (w *Worktree) HeadBranch(ctx context.Context) (string, error) {
	out, err := git(ctx, w.Path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "" || branch == "HEAD" {
		return "", ErrDetachedHead
	}
	return branch, nil
}

// RenameBranch renomeia a branch atual para newBranch e atualiza w.Branch. Em
// erro devolve o erro sem mutar o campo.
func (w *Worktree) RenameBranch(ctx context.Context, newBranch string) error {
	newBranch = strings.TrimSpace(newBranch)
	if newBranch == "" {
		return fmt.Errorf("branch de destino vazia")
	}
	if _, err := git(ctx, w.Path, "branch", "-m", newBranch); err != nil {
		return err
	}
	w.Branch = newBranch
	return nil
}
