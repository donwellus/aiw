package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func newExtWorktreeTestRepo(t *testing.T) (string, *Worktree) {
	t.Helper()
	dir := t.TempDir()
	mustGit := func(args ...string) string {
		t.Helper()
		out, err := git(context.Background(), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	mustGit("init", "-b", "main")
	mustGit("config", "user.email", "test@example.com")
	mustGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "initial")
	mustGit("checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "feature")
	base := mustGit("rev-parse", "HEAD")
	wt := &Worktree{Repo: dir, Path: dir, Branch: "feature", BaseCommit: base}
	return dir, wt
}

func TestExternalSyncFastForwardAndDiscardPrimitives(t *testing.T) {
	ctx := context.Background()
	dir, wt := newExtWorktreeTestRepo(t)
	orig, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mustGit := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	mustGit("checkout", "main")
	if err := os.WriteFile(filepath.Join(dir, "main2.txt"), []byte("main2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "main2")
	main2 := mustGit("rev-parse", "HEAD")
	mustGit("checkout", "feature")

	// FastForwardTo para um commit que não é descendente falha sem alterar HEAD.
	if err := wt.FastForwardTo(ctx, main2); err == nil {
		t.Fatal("fast-forward impossível deveria falhar")
	}
	if head, _ := wt.Head(ctx); head != orig {
		t.Fatalf("HEAD alterado após falha: %s != %s", head, orig)
	}

	// Merge da base com trailer, depois um commit externo descendente de local.
	conflicts, err := wt.MergeNoCommit(ctx, main2)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("MergeNoCommit: conflicts=%v err=%v", conflicts, err)
	}
	if err := wt.CommitBaseMerge(ctx, main2); err != nil {
		t.Fatalf("CommitBaseMerge: %v", err)
	}
	mergeHEAD, _ := wt.Head(ctx)
	parentsOut := mustGit("rev-list", "--parents", "-n", "1", mergeHEAD)
	fields := strings.Fields(parentsOut)
	if len(fields) != 3 || fields[0] != mergeHEAD {
		t.Fatalf("parents = %v", fields)
	}
	// Commit externo descendente do pai local (commit feature).
	localParent := fields[1]
	if localParent == main2 {
		localParent = fields[2]
	}
	mustGit("checkout", localParent)
	if err := os.WriteFile(filepath.Join(dir, "external.txt"), []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "external")
	external := mustGit("rev-parse", "HEAD")
	mustGit("checkout", "feature")

	discardable, discarded, err := wt.IsDiscardableBaseMerge(ctx, mergeHEAD, external)
	if err != nil {
		t.Fatalf("IsDiscardableBaseMerge: %v", err)
	}
	if !discardable || discarded != mergeHEAD {
		t.Fatalf("discardable=%v discarded=%q merge=%q", discardable, discarded, mergeHEAD)
	}
	if err := wt.DiscardTo(ctx, external); err != nil {
		t.Fatalf("DiscardTo: %v", err)
	}
	if head, _ := wt.Head(ctx); head != external {
		t.Fatalf("HEAD = %s, esperado %s", head, external)
	}
	if _, err := os.Stat(filepath.Join(dir, "external.txt")); err != nil {
		t.Fatal(err)
	}
	if files, err := wt.DiffNames(ctx, mergeHEAD, external); err != nil || len(files) == 0 {
		t.Fatalf("DiffNames = %v, %v", files, err)
	}
}

func TestExternalSyncDiscardPredicateRejectsLegitimateMerge(t *testing.T) {
	ctx := context.Background()
	dir, wt := newExtWorktreeTestRepo(t)
	mustGit := func(args ...string) string {
		t.Helper()
		out, err := git(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	// Merge legítimo sem trailer: nunca descartável.
	mustGit("checkout", "main")
	if err := os.WriteFile(filepath.Join(dir, "m.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "m")
	mainHEAD := mustGit("rev-parse", "HEAD")
	mustGit("checkout", "feature")
	conflicts, err := wt.MergeNoCommit(ctx, mainHEAD)
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("MergeNoCommit: %v %v", conflicts, err)
	}
	if err := wt.CommitMerge(ctx); err != nil {
		t.Fatal(err)
	}
	mergeHEAD, _ := wt.Head(ctx)
	// Simula remoto contendo o pai local e outro commit.
	mustGit("checkout", "-b", "remote", "HEAD^1")
	if err := os.WriteFile(filepath.Join(dir, "r.txt"), []byte("r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "-A")
	mustGit("commit", "-m", "r")
	remote := mustGit("rev-parse", "HEAD")
	discardable, _, err := wt.IsDiscardableBaseMerge(ctx, mergeHEAD, remote)
	if err != nil {
		t.Fatalf("predicado: %v", err)
	}
	if discardable {
		t.Fatal("merge sem trailer não pode ser descartado")
	}
}

func extRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v em %s: %v (out=%q)", args, dir, err, out)
	}
	return strings.TrimSpace(out)
}

func newExtWorktreeRemoteRepo(t *testing.T) (string, string, *Worktree) {
	t.Helper()
	base := t.TempDir()
	bare := filepath.Join(base, "origin.git")
	extRunGit(t, base, "init", "--bare", bare)
	dir := filepath.Join(base, "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	extRunGit(t, dir, "init", "-b", "main")
	extRunGit(t, dir, "config", "user.email", "test@example.com")
	extRunGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extRunGit(t, dir, "add", "-A")
	extRunGit(t, dir, "commit", "-m", "initial")
	initial := extRunGit(t, dir, "rev-parse", "HEAD")
	extRunGit(t, dir, "remote", "add", "origin", bare)
	extRunGit(t, dir, "push", "-u", "origin", "main")
	extRunGit(t, dir, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extRunGit(t, dir, "add", "-A")
	extRunGit(t, dir, "commit", "-m", "feature")
	extRunGit(t, dir, "push", "-u", "origin", "feature")
	wt := &Worktree{Repo: dir, Path: dir, Branch: "feature", BaseCommit: initial, Remote: "origin"}
	return dir, bare, wt
}

func extAdvanceMain(t *testing.T, bare string, commits int) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "mainclone")
	extRunGit(t, filepath.Dir(work), "clone", "--branch", "main", bare, work)
	extRunGit(t, work, "config", "user.email", "test@example.com")
	extRunGit(t, work, "config", "user.name", "Test")
	head := ""
	for i := 1; i <= commits; i++ {
		name := fmt.Sprintf("main-%d.txt", i)
		if err := os.WriteFile(filepath.Join(work, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, work, "add", "-A")
		extRunGit(t, work, "commit", "-m", "main "+name)
		head = extRunGit(t, work, "rev-parse", "HEAD")
	}
	extRunGit(t, work, "push", "origin", "main")
	return head
}

func extPushFeatureCommit(t *testing.T, bare, file, content string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "featclone")
	extRunGit(t, filepath.Dir(work), "clone", "--branch", "feature", bare, work)
	extRunGit(t, work, "config", "user.email", "test@example.com")
	extRunGit(t, work, "config", "user.name", "Test")
	path := filepath.Join(work, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	extRunGit(t, work, "add", "-A")
	extRunGit(t, work, "commit", "-m", "external "+file)
	extRunGit(t, work, "push", "origin", "feature")
	return extRunGit(t, work, "rev-parse", "HEAD")
}

// extBuildBaseMergeScenario cria um merge de base real via SyncBase com commits
// novos na base e devolve o merge M, o head externo R, o tip da base e o pai
// local P_local.
func extBuildBaseMergeScenario(t *testing.T, mainCommits int) (string, *Worktree, string, string, string, string) {
	t.Helper()
	ctx := context.Background()
	dir, bare, wt := newExtWorktreeRemoteRepo(t)
	pLocal := extRunGit(t, dir, "rev-parse", "HEAD")
	mainHead := extAdvanceMain(t, bare, mainCommits)
	remote := extPushFeatureCommit(t, bare, "external.txt", "external\n")
	if err := wt.Fetch(ctx, "origin", "feature"); err != nil {
		t.Fatalf("fetch feature: %v", err)
	}
	res, err := wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatalf("SyncBase: %v", err)
	}
	if !res.Merged || res.NewBase != mainHead || len(res.Conflicts) != 0 {
		t.Fatalf("SyncBase = %+v, esperado merge de %s", res, mainHead)
	}
	mergeHead := extRunGit(t, dir, "rev-parse", "HEAD")
	return dir, wt, mergeHead, remote, mainHead, pLocal
}

var extBaseTrailerRe = regexp.MustCompile(`^AIW-Base-Merge: base=([0-9a-f]{40,64})$`)

func TestExternalSyncDiscardPredicateSyncBaseReal(t *testing.T) {
	ctx := context.Background()
	for _, commits := range []int{1, 3} {
		t.Run(fmt.Sprintf("base_%d_commits", commits), func(t *testing.T) {
			dir, wt, mergeHead, remote, mainHead, pLocal := extBuildBaseMergeScenario(t, commits)
			msg := extRunGit(t, dir, "log", "-1", "--format=%B", mergeHead)
			trailers := 0
			for _, line := range strings.Split(msg, "\n") {
				line = strings.TrimRight(line, "\r")
				if m := extBaseTrailerRe.FindStringSubmatch(line); m != nil {
					trailers++
					if m[1] != mainHead {
						t.Fatalf("trailer base=%s, esperado %s", m[1], mainHead)
					}
				}
			}
			if trailers != 1 {
				t.Fatalf("esperado exatamente um trailer AIW-Base-Merge, obtive %d na mensagem %q", trailers, msg)
			}
			fields := strings.Fields(extRunGit(t, dir, "rev-list", "--parents", "-n", "1", mergeHead))
			if len(fields) != 3 || fields[0] != mergeHead {
				t.Fatalf("parents = %v", fields)
			}
			parents := map[string]bool{fields[1]: true, fields[2]: true}
			if !parents[pLocal] || !parents[mainHead] {
				t.Fatalf("parents = %v, esperado p_local=%s e base=%s", fields, pLocal, mainHead)
			}
			count, err := git(ctx, dir, "rev-list", "--count", remote+".."+mergeHead)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.TrimSpace(count); n == "0" || n == "1" && commits > 1 {
				t.Fatalf("rev-list --count R..L = %s, esperado > 1 para base avançada (%d commits)", n, commits)
			}
			if commits > 1 {
				if strings.TrimSpace(count) == "1" {
					t.Fatalf("cenário com base avançada deveria ter rev-list --count R..L > 1: %s", count)
				}
			}
			chain := strings.Fields(extRunGit(t, dir, "rev-list", mergeHead, "^"+remote, "^"+mainHead))
			if len(chain) != 1 || chain[0] != mergeHead {
				t.Fatalf("rev-list L ^R ^P_base = %v, esperado apenas %s", chain, mergeHead)
			}
			discardable, discarded, err := wt.IsDiscardableBaseMerge(ctx, mergeHead, remote)
			if err != nil {
				t.Fatalf("IsDiscardableBaseMerge: %v", err)
			}
			if !discardable || discarded != mergeHead {
				t.Fatalf("discardable=%v discarded=%q, esperado true/%s", discardable, discarded, mergeHead)
			}
			if err := wt.DiscardTo(ctx, remote); err != nil {
				t.Fatalf("DiscardTo: %v", err)
			}
			if head, _ := wt.Head(ctx); head != remote {
				t.Fatalf("HEAD=%s, esperado %s", head, remote)
			}
			if merging, err := wt.HasMergeHead(ctx); err != nil || merging {
				t.Fatalf("HasMergeHead=%v err=%v, esperado false", merging, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "external.txt")); err != nil {
				t.Fatalf("arquivo externo perdido: %v", err)
			}
		})
	}
}

func TestExternalSyncDiscardPredicateNegatives(t *testing.T) {
	ctx := context.Background()
	t.Run("commit_local_nao_merge", func(t *testing.T) {
		dir, bare, wt := newExtWorktreeRemoteRepo(t)
		_ = dir
		remote := extPushFeatureCommit(t, bare, "external.txt", "external\n")
		if err := os.WriteFile(filepath.Join(wt.Path, "local.txt"), []byte("local\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, wt.Path, "add", "-A")
		extRunGit(t, wt.Path, "commit", "-m", "local normal")
		local := extRunGit(t, wt.Path, "rev-parse", "HEAD")
		discardable, _, err := wt.IsDiscardableBaseMerge(ctx, local, remote)
		if err != nil {
			t.Fatal(err)
		}
		if discardable {
			t.Fatal("commit local normal não pode ser descartado")
		}
	})

	t.Run("trailer_base_nao_e_pai", func(t *testing.T) {
		dir, wt, _, remote, mainHead, _ := extBuildBaseMergeScenario(t, 2)
		// Cria outro merge commit com trailer válido apontando para um SHA que
		// não é um dos pais (inicial).
		initial := strings.Fields(extRunGit(t, dir, "rev-list", "--parents", "-n", "1", mainHead))[1]
		// Volta ao pai local e refaz o merge com mensagem/trailer errado.
		pLocal := extRunGit(t, dir, "rev-parse", "HEAD^1")
		extRunGit(t, dir, "reset", "--hard", pLocal)
		if _, err := wt.MergeNoCommit(ctx, mainHead); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "commit", "--no-gpg-sign", "-m", "Merge", "-m", "AIW-Base-Merge: base="+initial)
		badMerge := extRunGit(t, dir, "rev-parse", "HEAD")
		discardable, _, err := wt.IsDiscardableBaseMerge(ctx, badMerge, remote)
		if err != nil {
			t.Fatal(err)
		}
		if discardable {
			t.Fatal("trailer com base que não é pai não pode ser descartado")
		}
	})

	t.Run("p_local_nao_ancestral_de_R", func(t *testing.T) {
		dir, wt, mergeHead, _, mainHead, _ := extBuildBaseMergeScenario(t, 2)
		// Cria commit remoto a partir da base (não contém o pai local).
		side := filepath.Join(t.TempDir(), "sideclone")
		bare := extRunGit(t, dir, "remote", "get-url", "origin")
		extRunGit(t, filepath.Dir(side), "clone", "--branch", "main", bare, side)
		extRunGit(t, side, "config", "user.email", "test@example.com")
		extRunGit(t, side, "config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(side, "side.txt"), []byte("side\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, side, "add", "-A")
		extRunGit(t, side, "commit", "-m", "side")
		extRunGit(t, side, "push", "origin", "main:refs/heads/side")
		if err := wt.Fetch(ctx, "origin", "side"); err != nil {
			t.Fatal(err)
		}
		notDescendant := extRunGit(t, dir, "rev-parse", "refs/remotes/origin/side")
		if notDescendant == mainHead {
			t.Fatal("commit lateral deveria diferir da base")
		}
		discardable, _, err := wt.IsDiscardableBaseMerge(ctx, mergeHead, notDescendant)
		if err != nil {
			t.Fatal(err)
		}
		if discardable {
			t.Fatal("merge com P_local não ancestral de R não pode ser descartado")
		}
	})

	t.Run("trailer_valido_mas_rev_list_maior_que_um", func(t *testing.T) {
		dir, wt, _, remote, mainHead, _ := extBuildBaseMergeScenario(t, 2)
		mergeHead := extRunGit(t, dir, "rev-parse", "HEAD")
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "rev-list" ] && [ "$2" = %q ] && [ "$3" = %q ] && [ "$4" = %q ]; then
  printf '%%s\n%%s\n' %q %q
  exit 0
fi
exec %q "$@"
`, mergeHead, "^"+remote, "^"+mainHead, mergeHead, remote, realGit)
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		discardable, _, err := wt.IsDiscardableBaseMerge(ctx, mergeHead, remote)
		if err != nil {
			t.Fatal(err)
		}
		if discardable {
			t.Fatal("rev-list L ^R ^P_base com mais de um commit não pode ser descartado")
		}
	})
}

func TestExternalSyncPrimitivesAndTrailers(t *testing.T) {
	ctx := context.Background()
	t.Run("fast_forward_sucesso", func(t *testing.T) {
		dir, _, wt := newExtWorktreeRemoteRepo(t)
		base := extRunGit(t, dir, "rev-parse", "HEAD")
		extRunGit(t, dir, "checkout", "-b", "later", base)
		if err := os.WriteFile(filepath.Join(dir, "later.txt"), []byte("later\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "add", "-A")
		extRunGit(t, dir, "commit", "-m", "later")
		later := extRunGit(t, dir, "rev-parse", "HEAD")
		extRunGit(t, dir, "checkout", "feature")
		if err := wt.FastForwardTo(ctx, later); err != nil {
			t.Fatalf("FastForwardTo: %v", err)
		}
		if head, _ := wt.Head(ctx); head != later {
			t.Fatalf("HEAD=%s, esperado %s", head, later)
		}
		if merging, err := wt.HasMergeHead(ctx); err != nil || merging {
			t.Fatalf("HasMergeHead=%v err=%v", merging, err)
		}
		parents := strings.Fields(extRunGit(t, dir, "rev-list", "--parents", "-n", "1", later))
		if len(parents) != 2 {
			t.Fatalf("fast-forward não pode criar merge commit: parents=%v", parents)
		}
		extRunGit(t, dir, "checkout", "-b", "sibling", base)
		if err := os.WriteFile(filepath.Join(dir, "sibling.txt"), []byte("sibling\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "add", "-A")
		extRunGit(t, dir, "commit", "-m", "sibling")
		sibling := extRunGit(t, dir, "rev-parse", "HEAD")
		extRunGit(t, dir, "checkout", "feature")
		if err := wt.FastForwardTo(ctx, sibling); err == nil {
			t.Fatal("fast-forward divergente deveria falhar")
		}
		if head, _ := wt.Head(ctx); head != later {
			t.Fatalf("HEAD alterado após falha de fast-forward: %s", head)
		}
	})

	t.Run("discard_to_recusa_sujo_e_merge_head", func(t *testing.T) {
		dir, _, wt := newExtWorktreeRemoteRepo(t)
		orig := extRunGit(t, dir, "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("dirty\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := wt.DiscardTo(ctx, orig); err == nil {
			t.Fatal("DiscardTo deveria recusar worktree sujo")
		}
		if head, _ := wt.Head(ctx); head != orig {
			t.Fatalf("HEAD alterado com worktree sujo: %s", head)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "feature.txt")); err != nil || string(data) != "dirty\n" {
			t.Fatalf("arquivo sujo perdido: %q %v", data, err)
		}
		extRunGit(t, dir, "checkout", "--", "feature.txt")

		// Cria conflito para deixar MERGE_HEAD presente.
		extRunGit(t, dir, "checkout", "-b", "side", orig)
		if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("side\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "add", "-A")
		extRunGit(t, dir, "commit", "-m", "side")
		side := extRunGit(t, dir, "rev-parse", "HEAD")
		extRunGit(t, dir, "checkout", "feature")
		if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature-2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "add", "-A")
		extRunGit(t, dir, "commit", "-m", "feature-2")
		headBefore := extRunGit(t, dir, "rev-parse", "HEAD")
		conflicts, err := wt.MergeNoCommit(ctx, side)
		if err != nil {
			t.Fatal(err)
		}
		if len(conflicts) == 0 {
			t.Fatal("esperava conflito para MERGE_HEAD")
		}
		if merging, err := wt.HasMergeHead(ctx); err != nil || !merging {
			t.Fatalf("HasMergeHead=%v err=%v, esperado true", merging, err)
		}
		if err := wt.DiscardTo(ctx, side); err == nil {
			t.Fatal("DiscardTo deveria recusar MERGE_HEAD presente")
		}
		if err := wt.AbortMergeAndReset(ctx, headBefore); err != nil {
			t.Fatalf("AbortMergeAndReset: %v", err)
		}
		if merging, err := wt.HasMergeHead(ctx); err != nil || merging {
			t.Fatalf("HasMergeHead após abort=%v err=%v", merging, err)
		}
		if err := wt.DiscardTo(ctx, side); err != nil {
			t.Fatalf("DiscardTo limpo: %v", err)
		}
		if head, _ := wt.Head(ctx); head != side {
			t.Fatalf("HEAD=%s, esperado %s", head, side)
		}
		if merging, err := wt.HasMergeHead(ctx); err != nil || merging {
			t.Fatalf("HasMergeHead após discard=%v err=%v", merging, err)
		}
	})

	t.Run("commit_base_merge_trailer_unico_e_commit_merge_sem_trailer", func(t *testing.T) {
		dir, _, wt := newExtWorktreeRemoteRepo(t)
		localParent := extRunGit(t, dir, "rev-parse", "HEAD")
		baseWork := filepath.Join(t.TempDir(), "baseclone")
		bare := extRunGit(t, dir, "remote", "get-url", "origin")
		extRunGit(t, filepath.Dir(baseWork), "clone", "--branch", "main", bare, baseWork)
		extRunGit(t, baseWork, "config", "user.email", "test@example.com")
		extRunGit(t, baseWork, "config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(baseWork, "base2.txt"), []byte("base2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, baseWork, "add", "-A")
		extRunGit(t, baseWork, "commit", "-m", "base2")
		extRunGit(t, baseWork, "push", "origin", "main")
		extRunGit(t, dir, "fetch", "origin", "main")
		baseTarget := extRunGit(t, dir, "rev-parse", "refs/remotes/origin/main")

		if _, err := wt.MergeNoCommit(ctx, baseTarget); err != nil {
			t.Fatal(err)
		}
		if err := wt.CommitBaseMerge(ctx, baseTarget); err != nil {
			t.Fatalf("CommitBaseMerge: %v", err)
		}
		mergeHead := extRunGit(t, dir, "rev-parse", "HEAD")
		msg := extRunGit(t, dir, "log", "-1", "--format=%B", mergeHead)
		count := 0
		for _, line := range strings.Split(msg, "\n") {
			if extBaseTrailerRe.MatchString(strings.TrimRight(line, "\r")) {
				count++
			}
			if strings.HasPrefix(line, "AIW-Base-Merge:") && !extBaseTrailerRe.MatchString(strings.TrimRight(line, "\r")) {
				t.Fatalf("linha trailer malformada: %q", line)
			}
		}
		if count != 1 {
			t.Fatalf("CommitBaseMerge deveria gravar exatamente um trailer, obtive %d: %q", count, msg)
		}
		if !strings.Contains(msg, "AIW-Base-Merge: base="+baseTarget) {
			t.Fatalf("trailer sem base=%s: %q", baseTarget, msg)
		}
		fields := strings.Fields(extRunGit(t, dir, "rev-list", "--parents", "-n", "1", mergeHead))
		if len(fields) != 3 || fields[0] != mergeHead {
			t.Fatalf("parents = %v", fields)
		}
		parents := map[string]bool{fields[1]: true, fields[2]: true}
		if !parents[localParent] || !parents[baseTarget] {
			t.Fatalf("parents = %v, esperado %s e %s", fields, localParent, baseTarget)
		}

		// Merge normal (CommitMerge) não grava trailer AIW-Base-Merge.
		extRunGit(t, dir, "checkout", "-b", "other", localParent)
		if err := os.WriteFile(filepath.Join(dir, "other.txt"), []byte("other\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		extRunGit(t, dir, "add", "-A")
		extRunGit(t, dir, "commit", "-m", "other")
		other := extRunGit(t, dir, "rev-parse", "HEAD")
		extRunGit(t, dir, "checkout", "feature")
		extRunGit(t, dir, "reset", "--hard", mergeHead)
		if _, err := wt.MergeNoCommit(ctx, other); err != nil {
			t.Fatal(err)
		}
		if err := wt.CommitMerge(ctx); err != nil {
			t.Fatal(err)
		}
		normalMerge := extRunGit(t, dir, "rev-parse", "HEAD")
		normalMsg := extRunGit(t, dir, "log", "-1", "--format=%B", normalMerge)
		if strings.Contains(normalMsg, "AIW-Base-Merge") {
			t.Fatalf("CommitMerge normal não pode gravar trailer: %q", normalMsg)
		}
		if err := wt.CommitBaseMerge(ctx, "abc123"); err == nil {
			t.Fatal("CommitBaseMerge deveria validar baseSHA hex 40-64")
		}
	})
}

func TestExternalSyncPushUsesNoForce(t *testing.T) {
	ctx := context.Background()
	dir, _, wt := newExtWorktreeRemoteRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "pushed.txt"), []byte("pushed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extRunGit(t, dir, "add", "-A")
	extRunGit(t, dir, "commit", "-m", "push ordinary")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "git-argv.log")
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", logPath, realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := wt.Push(ctx); err != nil {
		t.Fatalf("Push: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("log de argv ausente: %v", err)
	}
	pushLines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "push" {
			continue
		}
		if !strings.Contains(line, "push ") {
			continue
		}
		pushLines++
		if strings.Contains(line, "--force") || strings.Contains(line, "--force-with-lease") {
			t.Fatalf("push usou force: %q", line)
		}
		for _, field := range fields {
			if strings.HasPrefix(field, "+") {
				t.Fatalf("push usou refspec com '+': %q", line)
			}
		}
	}
	if pushLines == 0 {
		t.Fatalf("nenhum push registrado no wrapper: %q", data)
	}
}

func TestExternalSyncIsBaseOnlyExternalUpdateMatrix(t *testing.T) {
	ctx := context.Background()
	t.Run("fast_forward_apenas_commits_da_base", func(t *testing.T) {
		dir, bare, wt := newExtWorktreeRemoteRepo(t)
		oldHead := extRunGit(t, dir, "rev-parse", "HEAD^")
		mainHead := extAdvanceMain(t, bare, 2)
		if err := wt.Fetch(ctx, "origin", "main"); err != nil {
			t.Fatalf("fetch main: %v", err)
		}
		baseOnly, err := wt.IsBaseOnlyExternalUpdate(ctx, oldHead, mainHead, mainHead)
		if err != nil {
			t.Fatalf("IsBaseOnlyExternalUpdate: %v", err)
		}
		if !baseOnly {
			t.Fatalf("fast-forward para base (%s..%s) deveria ser base-only", oldHead, mainHead)
		}
	})
	t.Run("merge_com_resolucao_manual", func(t *testing.T) {
		dir, wt, _, _, mainHead, pLocal := extBuildBaseMergeScenario(t, 2)
		extRunGit(t, dir, "reset", "--hard", pLocal)
		conflicts, err := wt.MergeNoCommit(ctx, mainHead)
		if err != nil || len(conflicts) != 0 {
			t.Fatalf("MergeNoCommit: conflicts=%v err=%v", conflicts, err)
		}
		// Altera a árvore do merge além do resultado automático da base.
		if err := os.WriteFile(filepath.Join(dir, "resolucao-manual.txt"), []byte("manual\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := wt.CommitMerge(ctx); err != nil {
			t.Fatalf("CommitMerge: %v", err)
		}
		manualMerge := extRunGit(t, dir, "rev-parse", "HEAD")
		baseOnly, err := wt.IsBaseOnlyExternalUpdate(ctx, pLocal, manualMerge, mainHead)
		if err != nil {
			t.Fatalf("IsBaseOnlyExternalUpdate: %v", err)
		}
		if baseOnly {
			t.Fatalf("merge com resolução manual (%s) não pode ser base-only", manualMerge)
		}
	})
}

func TestExternalSyncAnalysisGitHelpers(t *testing.T) {
	ctx := context.Background()
	t.Run("commits_e_diff", func(t *testing.T) {
		dir, bare, wt := newExtWorktreeRemoteRepo(t)
		oldHead := extRunGit(t, dir, "rev-parse", "HEAD")
		mainHead := extAdvanceMain(t, bare, 1)
		remote := extPushFeatureCommit(t, bare, "external.txt", "external\n")
		if err := wt.Fetch(ctx, "origin", "feature"); err != nil {
			t.Fatalf("fetch: %v", err)
		}
		extRunGit(t, dir, "fetch", "origin")
		commits, err := wt.CommitsInRange(ctx, oldHead, remote, mainHead)
		if err != nil {
			t.Fatalf("CommitsInRange: %v", err)
		}
		if len(commits) != 1 || commits[0].SHA != remote || commits[0].Base || commits[0].Author != "Test" || commits[0].Email != "test@example.com" || len(commits[0].Files) != 1 || commits[0].Files[0] != "external.txt" {
			t.Fatalf("commits = %+v", commits)
		}
		diff, err := wt.RangeDiff(ctx, oldHead, remote, 0)
		if err != nil || !strings.Contains(diff, "external.txt") {
			t.Fatalf("RangeDiff = %q err=%v", diff, err)
		}
		truncated, err := wt.RangeDiff(ctx, oldHead, remote, 10)
		if err != nil || !strings.HasSuffix(truncated, "\n...(diff truncado)\n") || len(truncated) > 10+len("\n...(diff truncado)\n") {
			t.Fatalf("RangeDiff truncado = %q err=%v", truncated, err)
		}
		if baseOnly, err := wt.IsBaseOnlyExternalUpdate(ctx, oldHead, remote, mainHead); err != nil || baseOnly {
			t.Fatalf("commit próprio não deveria ser base-only: baseOnly=%v err=%v", baseOnly, err)
		}
	})
	t.Run("merge_limpo_da_base", func(t *testing.T) {
		dir, wt, mergeHead, remote, mainHead, pLocal := extBuildBaseMergeScenario(t, 2)
		_ = dir
		baseOnly, err := wt.IsBaseOnlyExternalUpdate(ctx, pLocal, mergeHead, mainHead)
		if err != nil || !baseOnly {
			t.Fatalf("merge limpo da base deveria ser base-only: baseOnly=%v err=%v", baseOnly, err)
		}
		// O head externo remoto tem commit próprio; não é base-only.
		if bo, err := wt.IsBaseOnlyExternalUpdate(ctx, pLocal, remote, mainHead); err != nil || bo {
			t.Fatalf("commit externo próprio não deveria ser base-only: bo=%v err=%v", bo, err)
		}
		if tree, ok, err := wt.MergeTree(ctx, pLocal, mainHead); err != nil || !ok || !baseMergeSHARe.MatchString(tree) {
			t.Fatalf("MergeTree = %q ok=%v err=%v", tree, ok, err)
		}
	})
}
