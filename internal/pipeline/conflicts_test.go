package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func installConflictResolverFiles(t *testing.T, f *branchSyncFixture, files map[string]string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "resolve.sh")
	var body strings.Builder
	body.WriteString("#!/bin/sh\n")
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		content := files[name]
		quoted := "'" + strings.ReplaceAll(content, "'", `'\''`) + "'"
		body.WriteString("printf '%s\\n' " + quoted + " > \"$PWD/" + name + "\"\n")
	}
	body.WriteString("printf 'DECISION: RESOLVED\\n'\n")
	if err := os.WriteFile(script, []byte(body.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
}

func (f *branchSyncFixture) resolveDeliveryConflict(t *testing.T) (bool, error) {
	t.Helper()
	ctx := context.Background()
	f.pipeline.Telemetry = telemetry.NewRecorder()
	trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.resolve-conflict"})
	return f.pipeline.resolveMergeConflict(ctx, f.run, trace, f.wt,
		prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
}

func TestResolveMergeConflictSimpleConflictPushes(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved")
	f.causeConflict(t, "feature\n", "main\n")

	handled, err := f.resolveDeliveryConflict(t)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !handled {
		t.Fatal("handled = false")
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if remote := f.remoteHead(t); remote != head {
		t.Fatalf("remote = %s, esperado HEAD %s", remote, head)
	}
	got := runGitTest(t, f.cfg.Root, "--git-dir", f.origin, "show", "refs/heads/"+f.wt.Branch+":conflict.txt")
	if got != "resolved\n" {
		t.Fatalf("conflict.txt no remoto = %q", got)
	}
	if status := f.reload(t).Conflict; status == nil || status.Status != "resolved" {
		t.Fatalf("Conflict = %+v", status)
	}
}

func TestResolveMergeConflictCommitsResolverChangesInNonConflictFile(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolverFiles(t, f, map[string]string{
		"conflict.txt":       "resolved",
		"resolver-extra.txt": "extra-from-resolver",
	})
	f.causeConflict(t, "feature\n", "main\n")

	handled, err := f.resolveDeliveryConflict(t)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !handled {
		t.Fatal("handled = false")
	}
	head, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if remote := f.remoteHead(t); remote != head {
		t.Fatalf("remote = %s, esperado HEAD %s", remote, head)
	}
	for path, want := range map[string]string{
		"conflict.txt":       "resolved\n",
		"resolver-extra.txt": "extra-from-resolver\n",
	} {
		got := runGitTest(t, f.cfg.Root, "--git-dir", f.origin, "show", "refs/heads/"+f.wt.Branch+":"+path)
		if got != want {
			t.Fatalf("%s no remoto = %q, esperado %q", path, got, want)
		}
	}
	status, err := f.wt.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(status) != "" {
		t.Fatalf("status = %q, esperado limpo", status)
	}
	if conflict := f.reload(t).Conflict; conflict == nil || conflict.Status != "resolved" {
		t.Fatalf("Conflict = %+v", conflict)
	}
}

func TestResolveMergeConflictDirtyTreeBlocksPush(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved")
	f.causeConflict(t, "feature\n", "main\n")
	if err := f.wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	remoteBefore := f.remoteHead(t)
	f.cfg.Workspace.TestCommands = []string{"printf 'dirty' > dirty.txt"}

	handled, err := f.resolveDeliveryConflict(t)
	if err == nil {
		t.Fatal("árvore suja deveria bloquear a entrega")
	}
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v, esperado ErrDeliveryPending", err)
	}
	if !handled {
		t.Fatal("handled = false")
	}
	if !strings.Contains(err.Error(), "dirty.txt") {
		t.Fatalf("erro = %v, esperado conter dirty.txt", err)
	}
	if remote := f.remoteHead(t); remote != remoteBefore {
		t.Fatalf("push não deveria ocorrer: %s -> %s", remoteBefore, remote)
	}
	reloaded := f.reload(t)
	if reloaded.Conflict == nil || reloaded.Conflict.Status != "paused" {
		t.Fatalf("Conflict = %+v", reloaded.Conflict)
	}
	if reloaded.Delivery == nil || reloaded.Delivery.Status != "conflict" {
		t.Fatalf("Delivery = %+v", reloaded.Delivery)
	}
	if reloaded.Conflict.LastError == "" || !strings.Contains(reloaded.Conflict.LastError, "dirty.txt") {
		t.Fatalf("LastError = %q", reloaded.Conflict.LastError)
	}
	status, err := f.wt.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "dirty.txt") {
		t.Fatalf("status = %q, esperado conter dirty.txt", status)
	}
	artifact, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "conflict-dirty.md"))
	if err != nil {
		t.Fatalf("artefato conflict-dirty.md: %v", err)
	}
	if !strings.Contains(string(artifact), "dirty.txt") {
		t.Fatalf("artefato = %q, esperado conter dirty.txt", string(artifact))
	}
}
