package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func extEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	return readCIFixEvents(t, cfg.Root, runID)
}

func extEventsNamed(events []map[string]any, name string) []map[string]any {
	var out []map[string]any
	for _, event := range events {
		if event["name"] == name {
			out = append(out, event)
		}
	}
	return out
}

func extEventCount(events []map[string]any, name string) int {
	return len(extEventsNamed(events, name))
}

func extEngineCalls(events []map[string]any) int {
	n := 0
	for _, event := range events {
		if event["name"] == "engine.call" {
			n++
		}
	}
	return n
}

func extEventIndex(events []map[string]any, name string) int {
	for i, event := range events {
		if event["name"] == name {
			return i
		}
	}
	return -1
}

func extRequireNonEmptyString(t *testing.T, event map[string]any, field string) {
	t.Helper()
	value, ok := event[field]
	if !ok || strings.TrimSpace(fmt.Sprint(value)) == "" {
		t.Fatalf("evento %v sem campo não vazio %q: %+v", event["name"], field, event)
	}
}

func extRequireFields(t *testing.T, event map[string]any, want map[string]any) {
	t.Helper()
	for key, value := range want {
		got, ok := event[key]
		if !ok {
			t.Fatalf("evento %v sem campo %q: %+v", event["name"], key, event)
		}
		switch expected := value.(type) {
		case float64:
			actual, ok := got.(float64)
			if !ok || actual != expected {
				t.Fatalf("evento %v campo %q = %#v, esperado %#v", event["name"], key, got, expected)
			}
		case []string:
			actual, ok := got.([]any)
			if !ok {
				t.Fatalf("evento %v campo %q = %#v, esperado %v", event["name"], key, got, expected)
				return
			}
			if len(actual) != len(expected) {
				t.Fatalf("evento %v campo %q = %#v, esperado %v", event["name"], key, actual, expected)
			}
			for i := range expected {
				if fmt.Sprint(actual[i]) != expected[i] {
					t.Fatalf("evento %v campo %q = %#v, esperado %v", event["name"], key, actual, expected)
				}
			}
		default:
			if got != value {
				t.Fatalf("evento %v campo %q = %#v, esperado %#v", event["name"], key, got, value)
			}
		}
	}
}

func (f *externalSyncFixture) head() string {
	f.t.Helper()
	return strings.TrimSpace(runTestGit(f.t, f.wt.Path, "rev-parse", "HEAD"))
}

func (f *externalSyncFixture) remoteHead() string {
	f.t.Helper()
	out, err := worktreeRemoteSHA(f.t, f.wt.Path, "origin", f.run.Branch)
	if err != nil {
		f.t.Fatal(err)
	}
	if out == "" {
		out, err = worktreeRemoteSHA(f.t, f.bare, "origin", f.run.Branch)
		if err != nil {
			f.t.Fatal(err)
		}
	}
	return strings.TrimSpace(out)
}

func (f *externalSyncFixture) installResolver(t *testing.T, files map[string]string, output string) {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "resolve.sh")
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
		body.WriteString("mkdir -p \"$(dirname '" + name + "')\"\n")
		body.WriteString("printf '%s\\n' " + quoted + " > \"$PWD/" + name + "\"\n")
	}
	body.WriteString("cat <<'RESOLVER_OUT'\n" + output + "\nRESOLVER_OUT\n")
	if err := os.WriteFile(scriptPath, []byte(body.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{scriptPath}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
}

func (f *externalSyncFixture) writePRJSON(title string) {
	f.t.Helper()
	writeTestFile(f.t, filepath.Join(f.wt.Path, ".aiw-run", "pr.json"), fmt.Sprintf(`{"title":%q,"labels":[]}`, title))
}

func extInstallGitLogger(t *testing.T) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "git-argv.log")
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", logPath, realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return logPath
}

func extAssertNoForcePushLog(t *testing.T, logPath string) int {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("log de argv ausente: %v", err)
	}
	pushLines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "push" {
			continue
		}
		pushLines++
		if strings.Contains(line, "--force") || strings.Contains(line, "--force-with-lease") {
			t.Fatalf("push de absorção/delivery usou force: %q", line)
		}
		for _, field := range fields {
			if strings.HasPrefix(field, "+") {
				t.Fatalf("push de absorção/delivery usou refspec com '+': %q", line)
			}
		}
	}
	return pushLines
}

func TestExternalSyncGuardAllowsPublishedAbsorbedHeadAdvancedByAIW(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-guard", "auto")
	ext := f.externalCommit("external.txt", "external\n")
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	if _, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil); err != nil {
		t.Fatalf("absorb: %v", err)
	}
	loaded := f.reload()
	if loaded.ExternalSync == nil || loaded.ExternalSync.NewHead != ext || loaded.ExternalSync.RemoteHead != ext {
		t.Fatalf("external_sync após absorção = %+v", loaded.ExternalSync)
	}
	// O AIW cria e publica um commit posterior (CI fix/review/deliver).
	writeTestFile(t, filepath.Join(f.wt.Path, "fix.txt"), "fix\n")
	runTestGit(t, f.wt.Path, "add", "-A")
	runTestGit(t, f.wt.Path, "commit", "-m", "fix(ci): commit posterior")
	runTestGit(t, f.wt.Path, "push", "origin", f.run.Branch)
	localP := f.head()
	f.p.setPushedHead(context.Background(), loaded, localP)
	loaded = f.reload()
	if loaded.ExternalSync != nil && loaded.ExternalSync.Status == externalSyncStatusMerged {
		// estado histórico ainda merged seria aceito pelo guard via checagem de ancestralidade
		loaded.ExternalSync.RemoteHead = strings.TrimSpace(loaded.ExternalSync.RemoteHead)
	}
	statusP := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: localP}
	if err := f.p.ensurePublishedHeadForMerge(context.Background(), loaded, statusP); err != nil {
		t.Fatalf("guard bloqueou head posterior já publicado: %v (state=%+v)", err, loaded.ExternalSync)
	}
	// Mesmo com estado histórico merged/NewHead=N antigo (sem limpeza), um
	// commit local posterior publicado não pode ser bloqueado pelo NewHead antigo.
	loaded.ExternalSync = &ExternalSyncState{
		Status:     externalSyncStatusMerged,
		Strategy:   externalSyncStrategyMerge,
		OldHead:    "old",
		NewHead:    ext,
		RemoteHead: ext,
	}
	if err := f.p.ensurePublishedHeadForMerge(context.Background(), loaded, statusP); err != nil {
		t.Fatalf("guard bloqueou com estado merged histórico: %v", err)
	}
	// Antes da publicação pendente (RemoteHead != NewHead) ainda bloqueia.
	pending := &RunState{ID: loaded.ID, Repo: loaded.Repo, Worktree: loaded.Worktree, Branch: loaded.Branch, BaseCommit: loaded.BaseCommit, PRURL: loaded.PRURL, CodebaseRemote: loaded.CodebaseRemote, CodebaseProvider: loaded.CodebaseProvider, DeliveryMode: loaded.DeliveryMode, ExternalSync: &ExternalSyncState{
		Status:     externalSyncStatusMerged,
		Strategy:   externalSyncStrategyMerge,
		NewHead:    localP,
		RemoteHead: ext,
	}}
	if err := f.p.ensurePublishedHeadForMerge(context.Background(), pending, statusP); err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("guard deveria bloquear publicação pendente: %v", err)
	}
	// Status atrasado apontando head antigo com absorção ainda não refletida bloqueia.
	active := &RunState{ID: loaded.ID, Repo: loaded.Repo, Worktree: loaded.Worktree, Branch: loaded.Branch, BaseCommit: loaded.BaseCommit, PRURL: loaded.PRURL, CodebaseRemote: loaded.CodebaseRemote, CodebaseProvider: loaded.CodebaseProvider, DeliveryMode: loaded.DeliveryMode, ExternalSync: &ExternalSyncState{
		Status:     externalSyncStatusMerged,
		Strategy:   externalSyncStrategyMerge,
		NewHead:    localP,
		RemoteHead: localP,
	}}
	if err := f.p.ensurePublishedHeadForMerge(context.Background(), active, prStatus{State: "OPEN", HeadRefOid: ext}); err == nil || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("guard deveria bloquear status atrasado: %v", err)
	}
}

func TestExternalSyncConflictTextProtectedAndEngineFailure(t *testing.T) {
	t.Run("texto_resolvido_pelo_engine", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-conflict-text", "manual")
		f.externalCommit("conflict.txt", "external\n")
		f.localCommit("conflict.txt", "local\n")
		f.installResolver(t, map[string]string{"conflict.txt": "resolved\n"}, "DECISION: RESOLVED")
		before := f.head()
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
		if err != nil {
			t.Fatalf("absorb conflito texto: %v (outcome=%+v)", err, outcome)
		}
		if !outcome.Absorbed {
			t.Fatalf("outcome = %+v", outcome)
		}
		loaded := f.reload()
		if loaded.Conflict != nil {
			t.Fatalf("resolveMergeConflict não deveria ser usado (Conflict=%+v)", loaded.Conflict)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		if extEventCount(events, "conflict.resolved") != 0 {
			t.Fatalf("evento conflict.resolved indica resolveMergeConflict: %+v", events)
		}
		conflictCalls := 0
		for _, event := range events {
			if event["name"] == "engine.call" && event["step"] == "conflict" {
				conflictCalls++
			}
		}
		if conflictCalls != 1 {
			t.Fatalf("chamadas ao engine de conflito = %d, esperado 1", conflictCalls)
		}
		merged := extEventsNamed(events, "external.sync.merged")
		if len(merged) != 1 {
			t.Fatalf("external.sync.merged = %+v", merged)
		}
		newHead := loaded.ExternalSync.NewHead
		extRequireFields(t, merged[0], map[string]any{
			"provider": "github",
			"old_head": before,
			"new_head": newHead,
			"strategy": "merge",
		})
		if newHead == before || newHead == "" {
			t.Fatalf("surpreendente NewHead=%q old=%q", newHead, before)
		}
		// Commit de merge gerado com dois pais e arquivo resolvido.
		fields := strings.Fields(runTestGit(t, f.wt.Path, "rev-list", "--parents", "-n", "1", newHead))
		if len(fields) != 3 {
			t.Fatalf("merge de resolução deveria ter 2 pais: %v", fields)
		}
		data, err := os.ReadFile(filepath.Join(f.wt.Path, "conflict.txt"))
		if err != nil || strings.TrimSpace(string(data)) != "resolved" {
			t.Fatalf("conflict.txt = %q %v", data, err)
		}
		if f.remoteHead() != newHead {
			t.Fatalf("remote=%s, esperado N=%s publicado", f.remoteHead(), newHead)
		}
	})

	t.Run("arquivo_protegido_aborta", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-protected", "manual")
		remote := f.externalCommit("spec.md", "external\n")
		local := f.localCommit("spec.md", "local\n")
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		_, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "protected_conflict") {
			t.Fatalf("absorb protected err = %v", err)
		}
		loaded := f.reload()
		st := loaded.ExternalSync
		if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyMerge || st.ReasonCode != externalSyncReasonProtected {
			t.Fatalf("external_sync = %+v", st)
		}
		if len(st.ConflictFiles) != 1 || st.ConflictFiles[0] != "spec.md" {
			t.Fatalf("conflict_files = %v", st.ConflictFiles)
		}
		if head := f.head(); head != local {
			t.Fatalf("HEAD=%s, esperado oldHead=%s", head, local)
		}
		merging, err := f.wt.HasMergeHead(context.Background())
		if err != nil || merging {
			t.Fatalf("HasMergeHead=%v err=%v, esperado false", merging, err)
		}
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "spec.md")); err != nil || string(data) != "local\n" {
			t.Fatalf("spec.md local perdido: %q %v", data, err)
		}
		if f.remoteHead() != remote {
			t.Fatalf("push inesperado: remote=%s, esperado %s", f.remoteHead(), remote)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		if extEventCount(events, "engine.call") != 0 {
			t.Fatalf("não deveria chamar engine em conflito protegido: %+v", events)
		}
		paused := extEventsNamed(events, "external.sync.paused")
		if len(paused) != 1 {
			t.Fatalf("external.sync.paused = %+v", paused)
		}
		extRequireFields(t, paused[0], map[string]any{
			"provider":    "github",
			"old_head":    local,
			"new_head":    remote,
			"strategy":    "merge",
			"reason_code": "protected_conflict",
			"attempts":    float64(1),
		})
		extRequireNonEmptyString(t, paused[0], "reason")
	})

	t.Run("falha_do_engine_conflict_failed", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-conflict-fail", "manual")
		remote := f.externalCommit("conflict.txt", "external\n")
		local := f.localCommit("conflict.txt", "local\n")
		f.installResolver(t, map[string]string{}, "DECISION: CONFLICT\nDETAILS: engine não resolveu")
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		_, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "conflict_failed") {
			t.Fatalf("absorb conflict_failed err = %v", err)
		}
		loaded := f.reload()
		st := loaded.ExternalSync
		if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyMerge || st.ReasonCode != externalSyncReasonConflictFailed {
			t.Fatalf("external_sync = %+v", st)
		}
		if len(st.ConflictFiles) != 1 || st.ConflictFiles[0] != "conflict.txt" {
			t.Fatalf("conflict_files = %v", st.ConflictFiles)
		}
		if head := f.head(); head != local {
			t.Fatalf("HEAD=%s, esperado reset oldHead=%s", head, local)
		}
		merging, err := f.wt.HasMergeHead(context.Background())
		if err != nil || merging {
			t.Fatalf("HasMergeHead=%v err=%v, esperado false", merging, err)
		}
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "conflict.txt")); err != nil || string(data) != "local\n" {
			t.Fatalf("arquivo local perdido: %q %v", data, err)
		}
		if f.remoteHead() != remote {
			t.Fatalf("push inesperado: remote=%s, esperado %s", f.remoteHead(), remote)
		}
		paused := extEventsNamed(extEvents(t, f.cfg, f.run.ID), "external.sync.paused")
		if len(paused) != 1 {
			t.Fatalf("external.sync.paused = %+v", paused)
		}
		extRequireFields(t, paused[0], map[string]any{
			"provider":    "github",
			"old_head":    local,
			"new_head":    remote,
			"strategy":    "merge",
			"reason_code": "conflict_failed",
			"attempts":    float64(1),
		})
		extRequireNonEmptyString(t, paused[0], "reason")
	})
}

func TestExternalSyncHeadChangedLimitAndSingleChange(t *testing.T) {
	prepare := func(t *testing.T, count int) (*externalSyncFixture, []string) {
		t.Helper()
		f := newExternalSyncFixture(t, fmt.Sprintf("run-ext-heads-%d", count), "manual")
		heads := make([]string, 0, count)
		for i := 1; i <= count; i++ {
			name := fmt.Sprintf("external-%d.txt", i)
			writeTestFile(t, filepath.Join(f.extDir, name), fmt.Sprintf("external %d\n", i))
			runTestGit(t, f.extDir, "add", "-A")
			runTestGit(t, f.extDir, "commit", "-m", "external "+name)
			heads = append(heads, strings.TrimSpace(runTestGit(t, f.extDir, "rev-parse", "HEAD")))
		}
		// A branch remota começa no head local; cada fetch empurra o próximo
		// commit externo antes de delegar ao git real.
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		counter := filepath.Join(dir, "count")
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		var cases strings.Builder
		for i, sha := range heads {
			fmt.Fprintf(&cases, "  %d) sha=%s ;;\n", i+1, sha)
		}
		refspecPattern := "refs/heads/" + f.run.Branch + ":"
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "fetch" ]; then
  case "$*" in
    *%s*)
      n=$(cat %q 2>/dev/null || echo 0)
      n=$((n+1))
      echo "$n" > %q
      sha=""
      case "$n" in
%s      esac
      if [ -n "$sha" ]; then
        %q -C %q push %q "$sha:refs/heads/%s" >/dev/null 2>&1 || exit 1
      fi
      ;;
  esac
fi
exec %q "$@"
`, refspecPattern, counter, counter, cases.String(), realGit, f.extDir, f.bare, f.run.Branch, realGit)
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		return f, heads
	}

	t.Run("sexto_head_distinto_pausa", func(t *testing.T) {
		f, heads := prepare(t, 6)
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "head_changed_limit") {
			t.Fatalf("err = %v outcome=%+v head=%s heads=%v events=%+v", err, outcome, f.head(), heads, extEvents(t, f.cfg, f.run.ID))
		}
		if outcome.ReasonCode != externalSyncReasonHeadChanged {
			t.Fatalf("outcome = %+v", outcome)
		}
		loaded := f.reload()
		st := loaded.ExternalSync
		if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyNone || st.ReasonCode != externalSyncReasonHeadChanged || st.Attempts != 6 {
			t.Fatalf("external_sync = %+v", st)
		}
		if st.OldHead != heads[4] || st.NewHead != heads[5] || st.RemoteHead != heads[5] {
			t.Fatalf("heads = old:%s new:%s remote:%s; esperado old=%s new/remote=%s", st.OldHead, st.NewHead, st.RemoteHead, heads[4], heads[5])
		}
		if head := f.head(); head != heads[4] {
			t.Fatalf("HEAD=%s, esperado %s (6º head não aplicado)", head, heads[4])
		}
		events := extEvents(t, f.cfg, f.run.ID)
		if got := extEventCount(events, "external.sync.fast_forward"); got != 5 {
			t.Fatalf("fast_forward events = %d, esperado 5", got)
		}
		if got := extEventCount(events, "external.sync.detected"); got != 5 {
			t.Fatalf("detected events = %d, esperado 5 (um por head absorvido)", got)
		}
		paused := extEventsNamed(events, "external.sync.paused")
		if len(paused) != 1 {
			t.Fatalf("external.sync.paused = %+v", paused)
		}
		extRequireFields(t, paused[0], map[string]any{
			"provider":    "github",
			"old_head":    heads[4],
			"new_head":    heads[5],
			"strategy":    "none",
			"reason_code": "head_changed_limit",
			"attempts":    float64(6),
		})
		extRequireNonEmptyString(t, paused[0], "reason")
		raw := extRawRunJSON(t, f.cfg, f.run.ID)
		syncRaw, ok := raw["external_sync"].(map[string]any)
		if !ok || syncRaw["status"] != "paused" || syncRaw["strategy"] != "none" ||
			syncRaw["reason_code"] != "head_changed_limit" ||
			syncRaw["old_head"] != heads[4] || syncRaw["new_head"] != heads[5] || syncRaw["remote_head"] != heads[5] ||
			syncRaw["attempts"] != float64(6) {
			t.Fatalf("external_sync head_changed_limit no run.json = %+v", syncRaw)
		}
		if strings.TrimSpace(fmt.Sprint(syncRaw["reason"])) == "" {
			t.Fatalf("head_changed_limit sem reason no run.json: %+v", syncRaw)
		}
		if v, ok := syncRaw["conflict_files"]; ok {
			list, ok := v.([]any)
			if !ok || len(list) != 0 {
				t.Fatalf("head_changed_limit não deveria ter conflict_files: %+v", syncRaw)
			}
		}
	})

	t.Run("uma_mudanca_absorve_as_duas", func(t *testing.T) {
		f, heads := prepare(t, 2)
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
		if err != nil {
			t.Fatalf("absorb: %v (outcome=%+v)", err, outcome)
		}
		if !outcome.Absorbed || !outcome.Changed {
			t.Fatalf("outcome = %+v", outcome)
		}
		if head := f.head(); head != heads[1] {
			t.Fatalf("HEAD=%s, esperado %s", head, heads[1])
		}
		for _, head := range heads {
			if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
				t.Fatalf("commit %s deveria estar em HEAD: %v", head, err)
			}
		}
		loaded := f.reload()
		if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusFastForward || loaded.ExternalSync.NewHead != heads[1] || loaded.ExternalSync.RemoteHead != heads[1] {
			t.Fatalf("external_sync = %+v", loaded.ExternalSync)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		if got := extEventCount(events, "external.sync.fast_forward"); got != 2 {
			t.Fatalf("fast_forward events = %d, esperado 2", got)
		}
		if extEventCount(events, "external.sync.paused") != 0 {
			t.Fatalf("não deveria pausar: %+v", events)
		}
	})
}

func (f *externalSyncFixture) installReadyProvider() *stubCIProvider {
	f.t.Helper()
	stub := &stubCIProvider{StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
		head := ""
		if out, err := runGitTestErr(run.Worktree, "rev-parse", "HEAD"); err == nil {
			head = strings.TrimSpace(out)
		}
		return prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			ReviewDecision: "APPROVED",
			HeadRefOid:     head,
			BaseRefOid:     run.BaseCommit,
		}, nil
	}}
	f.p.CheckProvider = stub
	return stub
}

func (f *externalSyncFixture) seedOldTestArtifacts(rounds int) string {
	f.t.Helper()
	mirror := filepath.Join(f.cfg.RunsDir(), f.run.ID, "test.log")
	writeTestFile(f.t, filepath.Join(f.wt.Path, ".aiw-run", "test.log"), "old-log\n")
	writeTestFile(f.t, mirror, "old-log\n")
	if f.run.Artifacts == nil {
		f.run.Artifacts = map[string]string{}
	}
	f.run.Artifacts["test.log"] = mirror
	for i := range f.run.Stages {
		if f.run.Stages[i].Name == "test" {
			f.run.Stages[i].Status = "done"
			f.run.Stages[i].Rounds = rounds
		}
	}
	if err := SaveRun(f.cfg, f.run); err != nil {
		f.t.Fatal(err)
	}
	return mirror
}

func (f *externalSyncFixture) installTestMarker() (string, string) {
	f.t.Helper()
	marker := filepath.Join(f.t.TempDir(), "test-runs")
	command := fmt.Sprintf("printf 'x\\n' >> '%s'; echo new-test-log", marker)
	f.cfg.Codebase.TestCommands = []string{command}
	return marker, command
}

func extCountLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			count++
		}
	}
	return count
}

func TestExternalSyncDeliverCleanDirtyAndPostCommitDeferral(t *testing.T) {
	t.Run("limpo_absorve_antes_do_fluxo", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-deliver-clean", "manual")
		ext := f.externalCommit("external.txt", "external\n")
		f.installReadyProvider()
		seam := installMergeSeam(f.p)
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		err := f.p.deliver(context.Background(), f.run, trace, Options{}, 0)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || strings.Contains(err.Error(), "dirty_worktree") {
			t.Fatalf("deliver limpo err = %v", err)
		}
		if head := f.head(); head != ext {
			t.Fatalf("HEAD=%s, esperado %s", head, ext)
		}
		loaded := f.reload()
		if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusFastForward {
			t.Fatalf("external_sync = %+v", loaded.ExternalSync)
		}
		if len(seam.mergeCalls()) != 0 {
			t.Fatalf("não deveria mergear: %+v", seam.mergeCalls())
		}
	})

	t.Run("sujo_commita_e_absorve_depois", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-deliver-dirty", "manual")
		ext := f.externalCommit("external.txt", "external\n")
		writeTestFile(t, filepath.Join(f.wt.Path, "local-dirty.txt"), "local dirty\n")
		f.writePRJSON("feat(test): commit local")
		marker, _ := f.installTestMarker()
		f.installReadyProvider()
		seam := installMergeSeam(f.p)
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		err := f.p.deliver(context.Background(), f.run, trace, Options{}, 0)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || strings.Contains(err.Error(), "dirty_worktree") {
			t.Fatalf("deliver sujo err = %v", err)
		}
		loaded := f.reload()
		st := loaded.ExternalSync
		if st == nil || st.Status != externalSyncStatusMerged || st.ReasonCode == externalSyncReasonDirtyWorktree {
			t.Fatalf("external_sync = %+v", st)
		}
		if _, err := os.Stat(filepath.Join(f.wt.Path, "local-dirty.txt")); err != nil {
			t.Fatalf("arquivo local perdido: %v", err)
		}
		head := f.head()
		for _, sha := range []string{ext, loaded.ExternalSync.OldHead} {
			if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", sha, head); err != nil {
				t.Fatalf("commit %s deveria estar em HEAD=%s: %v", sha, head, err)
			}
		}
		if got := extCountLines(t, marker); got != 1 {
			t.Fatalf("rerun de testes = %d, esperado 1", got)
		}
		if len(seam.mergeCalls()) != 0 {
			t.Fatalf("não deveria mergear PR: %+v", seam.mergeCalls())
		}
		if err := SaveRun(f.cfg, loaded); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("deferral_pos_commit_com_reason_code_real", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-deliver-defer", "manual")
		remote := f.externalCommit("spec.md", "external\n")
		writeTestFile(t, filepath.Join(f.wt.Path, "spec.md"), "local\n")
		f.writePRJSON("feat(test): conflito protegido")
		f.installReadyProvider()
		seam := installMergeSeam(f.p)
		trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		err := f.p.deliver(context.Background(), f.run, trace, Options{}, 0)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "protected_conflict") {
			t.Fatalf("deliver defer err = %v", err)
		}
		loaded := f.reload()
		st := loaded.ExternalSync
		if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyMerge || st.ReasonCode != externalSyncReasonProtected {
			t.Fatalf("external_sync = %+v", st)
		}
		if len(st.ConflictFiles) != 1 || st.ConflictFiles[0] != "spec.md" {
			t.Fatalf("conflict_files = %v", st.ConflictFiles)
		}
		head := f.head()
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "spec.md")); err != nil || string(data) != "local\n" {
			t.Fatalf("spec.md local perdido após abort: %q %v", data, err)
		}
		merging, err := f.wt.HasMergeHead(context.Background())
		if err != nil || merging {
			t.Fatalf("HasMergeHead=%v err=%v", merging, err)
		}
		if f.remoteHead() != remote {
			t.Fatalf("push inesperado: remote=%s, esperado %s", f.remoteHead(), remote)
		}
		if len(seam.mergeCalls()) != 0 {
			t.Fatalf("não deveria mergear: %+v", seam.mergeCalls())
		}
		events := extEvents(t, f.cfg, f.run.ID)
		if extEventCount(events, "external.sync.deferred") != 1 {
			t.Fatalf("deveria haver deferred inicial: %+v", events)
		}
		if extEventCount(events, "external.sync.paused") != 1 {
			t.Fatalf("deveria pausar pós-commit: %+v", events)
		}
		if extEventCount(events, "external.sync.merged") != 0 {
			t.Fatalf("não deveria absorver/mergear: %+v", events)
		}
		_ = head
	})
}

func TestExternalSyncDirtyPollDelegatedAndAutoIneligible(t *testing.T) {
	t.Run("poll_delegated_dirty", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-poll-dirty-deleg", "delegated")
		f.run.Delivery.Status = DeliveryStatusPRReview
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		ext := f.externalCommit("external.txt", "external\n")
		writeTestFile(t, filepath.Join(f.wt.Path, "dirty.txt"), "dirty\n")
		before := f.head()
		result, err := f.p.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery delegated: %v", err)
		}
		if result.Result != DeliveryPollChecksPending || !strings.Contains(result.Reason, "dirty_worktree") {
			t.Fatalf("result = %+v", result)
		}
		loaded := f.reload()
		if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusPRReview {
			t.Fatalf("delivery status deveria seguir elegível: %+v", loaded.Delivery)
		}
		if head := f.head(); head != before {
			t.Fatalf("HEAD mudou: %s != %s", head, before)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		detected := extEventsNamed(events, "external.sync.detected")
		deferred := extEventsNamed(events, "external.sync.deferred")
		if len(detected) != 1 || len(deferred) != 1 {
			t.Fatalf("eventos detected=%+v deferred=%+v", detected, deferred)
		}
		extRequireFields(t, detected[0], map[string]any{
			"provider":    "github",
			"old_head":    before,
			"new_head":    ext,
			"strategy":    "none",
			"reason_code": "dirty_worktree",
		})
		extRequireNonEmptyString(t, detected[0], "reason")
		extRequireFields(t, deferred[0], map[string]any{
			"provider":    "github",
			"old_head":    before,
			"new_head":    ext,
			"strategy":    "none",
			"reason_code": "dirty_worktree",
		})
		extRequireNonEmptyString(t, deferred[0], "reason")
	})

	t.Run("poll_auto_inelegivel", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-poll-auto", "auto")
		f.run.Delivery.Status = DeliveryStatusPRReview
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.externalCommit("external.txt", "external\n")
		writeTestFile(t, filepath.Join(f.wt.Path, "dirty.txt"), "dirty\n")
		before := f.head()
		result, err := f.p.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery auto: %v", err)
		}
		if !result.Skipped || result.Result != DeliveryPollSkipped {
			t.Fatalf("PollDelivery auto deveria ser skipped: %+v", result)
		}
		if head := f.head(); head != before {
			t.Fatalf("HEAD mudou: %s != %s", head, before)
		}
		if loaded := f.reload(); loaded.ExternalSync != nil {
			t.Fatalf("auto inelegível não deveria absorver: %+v", loaded.ExternalSync)
		}
	})
}

type externalSyncEntryCase struct {
	name      string
	mergeMode string
}

var externalSyncEntryCases = []externalSyncEntryCase{
	{name: "resume_manual", mergeMode: MergeModeManual},
	{name: "resume_delegated", mergeMode: MergeModeDelegated},
	{name: "resume_auto", mergeMode: MergeModeAuto},
	{name: "deliver_clean", mergeMode: MergeModeManual},
	{name: "deliver_dirty", mergeMode: MergeModeManual},
	{name: "pr_review_pass", mergeMode: MergeModeManual},
	{name: "await_and_merge", mergeMode: MergeModeAuto},
	{name: "poll_manual", mergeMode: MergeModeManual},
	{name: "poll_delegated", mergeMode: MergeModeDelegated},
	{name: "merge_manual", mergeMode: MergeModeManual},
	{name: "merge_delegated", mergeMode: MergeModeDelegated},
	{name: "merge_auto", mergeMode: MergeModeAuto},
}

func prepareExternalSyncEntryFixture(t *testing.T, entry externalSyncEntryCase, runID string) (*externalSyncFixture, string, *mergeSeamCapture) {
	t.Helper()
	f := newExternalSyncFixture(t, runID, entry.mergeMode)
	f.cfg.Delivery.ExternalReview = "ignore"
	f.cfg.Delivery.ResumePolicy = "off"
	f.cfg.Delivery.ResolveConflicts = "off"
	ext := f.externalCommit("external.txt", "external\n")
	switch entry.name {
	case "deliver_dirty":
		writeTestFile(t, filepath.Join(f.wt.Path, "local-dirty.txt"), "local dirty\n")
		f.writePRJSON("feat(test): commit local")
	case "poll_manual", "merge_manual":
		f.run.Delivery.Status = DeliveryStatusManualReview
	case "poll_delegated", "merge_delegated":
		f.run.Delivery.Status = DeliveryStatusPRReview
	}
	if entry.name == "deliver_dirty" || entry.name == "poll_manual" || entry.name == "poll_delegated" || entry.name == "merge_manual" || entry.name == "merge_delegated" {
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
	}
	f.installReadyProvider()
	seam := installMergeSeam(f.p)
	return f, ext, seam
}

func callExternalSyncEntry(t *testing.T, f *externalSyncFixture, entryName string) (*DeliveryPollResult, error) {
	t.Helper()
	ctx := context.Background()
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.entry"})
	defer trace.End(nil, nil)
	switch entryName {
	case "resume", "resume_manual", "resume_delegated", "resume_auto":
		_, err := f.p.Resume(ctx, f.run.ID, Options{AutoApprove: true, DisableWriteBack: true})
		return nil, err
	case "deliver_clean", "deliver_dirty":
		return nil, f.p.deliver(ctx, f.run, trace, Options{}, 0)
	case "pr_review_pass":
		_, err := f.p.prReviewPass(ctx, f.run, trace, 0, true, passRequested)
		return nil, err
	case "await_and_merge":
		return nil, f.p.awaitAndMergePR(ctx, f.run, trace, 0, true)
	case "poll_manual", "poll_delegated":
		return f.p.PollDelivery(ctx, f.run.ID)
	case "merge_manual", "merge_delegated", "merge_auto":
		return nil, f.p.MergePR(ctx, f.run.ID)
	default:
		t.Fatalf("entrada desconhecida %q", entryName)
		return nil, nil
	}
}

func extStageTest(t *testing.T, run *RunState) *StageState {
	t.Helper()
	for i := range run.Stages {
		if run.Stages[i].Name == "test" {
			return &run.Stages[i]
		}
	}
	t.Fatal("estágio test ausente")
	return nil
}

func TestExternalSyncTestsInvalidationRerunAllEntries(t *testing.T) {
	for _, entry := range externalSyncEntryCases {
		t.Run(entry.name, func(t *testing.T) {
			f, ext, seam := prepareExternalSyncEntryFixture(t, entry, "run-ext-rerun-"+entry.name)
			marker, _ := f.installTestMarker()
			mirror := f.seedOldTestArtifacts(7)
			_, err := callExternalSyncEntry(t, f, entry.name)
			if err != nil {
				if !errors.Is(err, ErrDeliveryPending) && !errors.Is(err, ErrPaused) {
					t.Fatalf("entry %s err = %v", entry.name, err)
				}
				if strings.Contains(err.Error(), "tests_failed") ||
					strings.Contains(err.Error(), "dirty_worktree") ||
					strings.Contains(err.Error(), "protected_conflict") ||
					strings.Contains(err.Error(), "conflict_failed") {
					t.Fatalf("entry %s retornou erro inesperado de absorção: %v", entry.name, err)
				}
			}
			if got := extCountLines(t, marker); got != 1 {
				t.Fatalf("rerun de testes = %d, esperado 1", got)
			}
			loaded := f.reload()
			stage := extStageTest(t, loaded)
			if stage.Status != "done" || stage.Error != "" || stage.Rounds != 7 || stage.EndedAt.IsZero() {
				t.Fatalf("estágio test = %+v", stage)
			}
			workLog, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "test.log"))
			if err != nil {
				t.Fatalf("test.log do worktree ausente: %v", err)
			}
			if !strings.Contains(string(workLog), "new-test-log") || strings.Contains(string(workLog), "old-log") {
				t.Fatalf("test.log worktree = %q", workLog)
			}
			mirrorLog, err := os.ReadFile(mirror)
			if err != nil {
				t.Fatalf("test.log espelhado ausente: %v", err)
			}
			if string(mirrorLog) != string(workLog) {
				t.Fatalf("test.log espelhado difere do worktree: %q != %q", mirrorLog, workLog)
			}
			if loaded.Artifacts["test.log"] != mirror {
				t.Fatalf("Artifacts[test.log] = %q, esperado %q", loaded.Artifacts["test.log"], mirror)
			}
			if loaded.ExternalSync == nil || loaded.ExternalSync.TestsInvalidated ||
				loaded.ExternalSync.Status == externalSyncStatusFailed ||
				loaded.ExternalSync.Status == externalSyncStatusDeferred {
				t.Fatalf("external_sync final = %+v", loaded.ExternalSync)
			}
			events := extEvents(t, f.cfg, f.run.ID)
			if extEventCount(events, "tests.invalidated") != 1 {
				t.Fatalf("tests.invalidated count = %d: %+v", extEventCount(events, "tests.invalidated"), extEventsNamed(events, "tests.invalidated"))
			}
			inv := extEventsNamed(events, "tests.invalidated")[0]
			extRequireFields(t, inv, map[string]any{
				"reason": "external_sync",
				"files":  []string{"external.txt"},
			})
			if strings.TrimSpace(fmt.Sprint(inv["head"])) == "" {
				t.Fatalf("tests.invalidated sem head: %+v", inv)
			}
			if extEventIndex(events, "tests.result") < 0 {
				t.Fatalf("tests.result ausente: %+v", events)
			}
			if idxInv, idxRes := extEventIndex(events, "tests.invalidated"), extEventIndex(events, "tests.result"); idxInv < 0 || idxRes < 0 || idxInv > idxRes {
				t.Fatalf("ordem inválida tests.invalidated=%d tests.result=%d", idxInv, idxRes)
			}
			if extEventCount(events, "external.sync.tests_failed") != 0 {
				t.Fatalf("não deveria emitir tests_failed: %+v", events)
			}
			if len(seam.mergeCalls()) > 0 && entry.name == "merge_manual" {
				t.Fatalf("manual não deveria chamar gh pr merge: %+v", seam.mergeCalls())
			}
			_ = ext
		})
	}
}

func TestExternalSyncTestsFailedAcrossEntriesPreservesStateAndBlocksMerge(t *testing.T) {
	for _, entry := range externalSyncEntryCases {
		t.Run(entry.name, func(t *testing.T) {
			f, ext, seam := prepareExternalSyncEntryFixture(t, entry, "run-ext-fail-"+entry.name)
			f.cfg.Codebase.TestCommands = []string{"false"}
			mirror := f.seedOldTestArtifacts(5)
			result, err := callExternalSyncEntry(t, f, entry.name)
			if entry.name == "poll_manual" || entry.name == "poll_delegated" {
				if err != nil {
					t.Fatalf("PollDelivery deveria retornar resultado checks_pending sem erro de infra: %v", err)
				}
				if result == nil || result.Result != DeliveryPollChecksPending || !strings.Contains(result.Reason, "tests_failed") {
					t.Fatalf("poll result = %+v", result)
				}
			} else {
				if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "tests_failed") {
					t.Fatalf("entry %s err = %v", entry.name, err)
				}
			}
			loaded := f.reload()
			st := loaded.ExternalSync
			if st == nil || st.Status != externalSyncStatusFailed || st.ReasonCode != externalSyncReasonTestsFailed || !st.TestsInvalidated {
				t.Fatalf("external_sync = %+v", st)
			}
			if strings.TrimSpace(st.Reason) == "" || len(st.Files) == 0 || st.Files[0] != "external.txt" {
				t.Fatalf("reason/files = %+v", st)
			}
			stage := extStageTest(t, loaded)
			if stage.Status != "pending" || strings.TrimSpace(stage.Error) == "" || !stage.EndedAt.IsZero() || stage.Rounds != 5 {
				t.Fatalf("estágio test = %+v", stage)
			}
			failLog, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "test.log"))
			if err != nil {
				t.Fatalf("test.log da falha deveria permanecer no worktree: %v", err)
			}
			if strings.Contains(string(failLog), "old-log") || strings.TrimSpace(string(failLog)) == "" {
				t.Fatalf("test.log da falha deveria conter o log novo: %q", failLog)
			}
			mirrorLog, err := os.ReadFile(mirror)
			if err != nil {
				t.Fatalf("test.log da falha deveria permanecer espelhado: %v", err)
			}
			if string(mirrorLog) != string(failLog) {
				t.Fatalf("test.log falho espelhado difere: %q != %q", mirrorLog, failLog)
			}
			// Nenhum push de publicação nem merge/auto-merge após tests_failed.
			if f.remoteHead() != ext {
				head := f.head()
				if head != ext {
					t.Fatalf("push inesperado: remote=%s, esperado R=%s (HEAD=%s)", f.remoteHead(), ext, head)
				}
			}
			if len(seam.mergeCalls()) != 0 {
				t.Fatalf("não deveria mergear/armar auto-merge após tests_failed: %+v", seam.mergeCalls())
			}
			events := extEvents(t, f.cfg, f.run.ID)
			if extEventCount(events, "ci.head.pushed") != 0 {
				t.Fatalf("não deveria emitir ci.head.pushed antes do rerun passar: %+v", extEventsNamed(events, "ci.head.pushed"))
			}
			failedEvents := extEventsNamed(events, "external.sync.tests_failed")
			if len(failedEvents) != 1 {
				t.Fatalf("external.sync.tests_failed = %+v", failedEvents)
			}
			wantStrategy := externalSyncStrategyFastForward
			if entry.name == "deliver_dirty" {
				wantStrategy = externalSyncStrategyMerge
			}
			extRequireFields(t, failedEvents[0], map[string]any{
				"provider":    "github",
				"strategy":    wantStrategy,
				"reason_code": "tests_failed",
				"files":       []string{"external.txt"},
			})
			if strings.TrimSpace(fmt.Sprint(failedEvents[0]["reason"])) == "" || strings.TrimSpace(fmt.Sprint(failedEvents[0]["old_head"])) == "" || strings.TrimSpace(fmt.Sprint(failedEvents[0]["new_head"])) == "" {
				t.Fatalf("tests_failed sem campos obrigatórios: %+v", failedEvents[0])
			}
			// Próxima entrada (igual ou local à frente) não sobrescreve failed por up_to_date.
			trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.retry"})
			_, retryErr := f.p.absorbExternalHead(context.Background(), loaded, trace, externalSyncResume, nil)
			if retryErr == nil || !strings.Contains(retryErr.Error(), "tests_failed") {
				t.Fatalf("retry com testes quebrados err = %v", retryErr)
			}
			reloaded := f.reload()
			if reloaded.ExternalSync == nil ||
				reloaded.ExternalSync.Status != externalSyncStatusFailed ||
				reloaded.ExternalSync.ReasonCode != externalSyncReasonTestsFailed ||
				!reloaded.ExternalSync.TestsInvalidated {
				t.Fatalf("estado failed sobrescrito na entrada seguinte: %+v", reloaded.ExternalSync)
			}
			if got := extStageTest(t, reloaded); got.Status != "pending" {
				t.Fatalf("estágio test após retry = %+v", got)
			}
		})
	}
}

func seedDivergentFailedExternalSync(t *testing.T, runID, mergeMode string) (*externalSyncFixture, string, string) {
	t.Helper()
	f := newExternalSyncFixture(t, runID, mergeMode)
	f.cfg.Delivery.ExternalReview = "ignore"
	f.cfg.Delivery.ResumePolicy = "off"
	f.cfg.Delivery.ResolveConflicts = "off"
	remote := f.externalCommit("external.txt", "external\n")
	f.localCommit("local.txt", "local\n")
	f.cfg.Codebase.TestCommands = []string{"false"}
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.seed"})
	_, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "tests_failed") {
		t.Fatalf("seed divergente falhou errado: %v", err)
	}
	loaded := f.reload()
	st := loaded.ExternalSync
	if st == nil || st.Status != externalSyncStatusFailed || st.ReasonCode != externalSyncReasonTestsFailed || !st.TestsInvalidated {
		t.Fatalf("estado inicial = %+v", st)
	}
	if st.NewHead == "" || st.NewHead == remote || st.RemoteHead != remote {
		t.Fatalf("heads iniciais = %+v (esperado NewHead=N != R=%s, RemoteHead=R)", st, remote)
	}
	return f, remote, st.NewHead
}

func wrapMergeSeamRecordingRemote(t *testing.T, f *externalSyncFixture, seam *mergeSeamCapture) *[]string {
	t.Helper()
	remoteHeads := &[]string{}
	orig := f.p.mergePRFn
	f.p.mergePRFn = func(ctx context.Context, dir string, args []string) (string, string, error) {
		*remoteHeads = append(*remoteHeads, f.remoteHead())
		return orig(ctx, dir, args)
	}
	return remoteHeads
}

func TestExternalSyncResumeAbsorbsPublishesAndStateAllModes(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{MergeModeManual, MergeModeDelegated, MergeModeAuto} {
		t.Run(mode, func(t *testing.T) {
			f := newExternalSyncFixture(t, "run-ext-resume-modes-"+mode, mode)
			f.cfg.Delivery.ExternalReview = "ignore"
			f.cfg.Delivery.ResumePolicy = "off"
			f.cfg.Delivery.ResolveConflicts = "off"
			f.cfg.Codebase.TestCommands = []string{"true"}
			f.run.Delivery.Status = deliveryStatusForMode(mode)
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			remote := f.externalCommit("external.txt", "external\n")
			local := f.localCommit("local.txt", "local\n")
			f.installReadyProvider()
			seam := installMergeSeam(f.p)
			_, err := f.p.Resume(ctx, f.run.ID, Options{AutoApprove: true, DisableWriteBack: true})
			switch mode {
			case MergeModeManual:
				if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "faça review/merge no host") {
					t.Fatalf("Resume manual err = %v", err)
				}
			case MergeModeDelegated:
				if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "auto-merge habilitado") {
					t.Fatalf("Resume delegated err = %v", err)
				}
			default:
				if err != nil {
					t.Fatalf("Resume %s err = %v", mode, err)
				}
			}
			head := f.head()
			if head == "" || head == remote || head == local {
				t.Fatalf("HEAD=%s, esperado merge N distinto de R=%s e L=%s", head, remote, local)
			}
			if got := f.remoteHead(); got != head {
				t.Fatalf("remote=%s, esperado N=%s publicado por push normal", got, head)
			}
			for _, sha := range []string{remote, local} {
				if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", sha, head); err != nil {
					t.Fatalf("commit %s perdido no merge %s: %v", sha, head, err)
				}
			}
			loaded := f.reload()
			st := loaded.ExternalSync
			if st == nil || st.Status != externalSyncStatusUpToDate || st.Strategy != externalSyncStrategyNone ||
				st.NewHead != head || st.RemoteHead != head ||
				st.TestsInvalidated || st.ReasonCode != "" || st.Reason != "" {
				t.Fatalf("external_sync final = %+v", st)
			}
			if loaded.CIFix == nil || loaded.CIFix.LastHead != head || loaded.CIFix.LastHeadSource != "pushed" {
				t.Fatalf("CIFix = %+v, esperado N=%s/pushed", loaded.CIFix, head)
			}
			events := extEvents(t, f.cfg, f.run.ID)
			if extEventCount(events, "external.sync.merged") != 1 ||
				extEventCount(events, "external.sync.detected") != 1 ||
				extEventCount(events, "ci.head.pushed") != 1 ||
				extEventCount(events, "ci.head.external") != 0 ||
				extEventCount(events, "tests.invalidated") != 1 {
				t.Fatalf("eventos inesperados: %+v", events)
			}
			calls := seam.mergeCalls()
			switch mode {
			case MergeModeManual:
				if len(calls) != 0 {
					t.Fatalf("manual não deveria chamar gh pr merge: %+v", calls)
				}
			case MergeModeDelegated:
				if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "--auto") {
					t.Fatalf("delegated deveria armar auto-merge após publicar N: %+v", calls)
				}
			case MergeModeAuto:
				if len(calls) != 1 || strings.Contains(strings.Join(calls[0], " "), "--auto") {
					t.Fatalf("auto deveria mergear após publicar N: %+v", calls)
				}
			}
		})
	}
}

func TestExternalSyncPendingPublicationAfterTestsFailedAllEntries(t *testing.T) {
	type entry struct {
		name string
		mode string
	}
	entries := []entry{
		{name: "resume_manual", mode: MergeModeManual},
		{name: "resume_delegated", mode: MergeModeDelegated},
		{name: "resume_auto", mode: MergeModeAuto},
		{name: "poll_manual", mode: MergeModeManual},
		{name: "poll_delegated", mode: MergeModeDelegated},
		{name: "merge_manual", mode: MergeModeManual},
		{name: "merge_delegated", mode: MergeModeDelegated},
		{name: "merge_auto", mode: MergeModeAuto},
	}
	for _, tc := range entries {
		t.Run(tc.name, func(t *testing.T) {
			// Testes ainda quebrados: preserva failed, não publica N nem mergeia.
			f, remote, expectedN := seedDivergentFailedExternalSync(t, "run-ext-pending-fail-"+tc.name, tc.mode)
			if err := SaveRun(f.cfg, f.reload()); err != nil {
				t.Fatal(err)
			}
			loaded := f.reload()
			loaded.Delivery.Status = deliveryStatusForMode(tc.mode)
			if err := SaveRun(f.cfg, loaded); err != nil {
				t.Fatal(err)
			}
			seam := installMergeSeam(f.p)
			remoteHeads := wrapMergeSeamRecordingRemote(t, f, seam)
			f.installReadyProvider()
			result, err := callExternalSyncEntry(t, f, tc.name)
			if tc.name == "poll_manual" || tc.name == "poll_delegated" {
				if err != nil {
					t.Fatalf("PollDelivery falhando testes deveria retornar result: %v", err)
				}
				if result == nil || result.Result != DeliveryPollChecksPending || !strings.Contains(result.Reason, "tests_failed") {
					t.Fatalf("poll result = %+v", result)
				}
			} else if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "tests_failed") {
				t.Fatalf("entry %s err = %v", tc.name, err)
			}
			afterFail := f.reload()
			if st := afterFail.ExternalSync; st == nil || st.Status != externalSyncStatusFailed || st.ReasonCode != externalSyncReasonTestsFailed || !st.TestsInvalidated {
				t.Fatalf("estado failed não preservado: %+v", st)
			}
			if f.head() != expectedN {
				t.Fatalf("HEAD deveria permanecer N=%s, obtive %s", expectedN, f.head())
			}
			if f.remoteHead() != remote {
				t.Fatalf("push inesperado com testes quebrados: remote=%s, esperado R=%s", f.remoteHead(), remote)
			}
			if len(seam.mergeCalls()) != 0 || len(*remoteHeads) != 0 {
				t.Fatalf("merge/auto-merge não podem ocorrer com testes quebrados: calls=%+v heads=%v", seam.mergeCalls(), *remoteHeads)
			}
			eventsFail := extEvents(t, f.cfg, f.run.ID)
			if extEventCount(eventsFail, "ci.head.pushed") != 0 {
				t.Fatalf("ci.head.pushed não pode ocorrer com testes quebrados: %+v", extEventsNamed(eventsFail, "ci.head.pushed"))
			}

			// Testes agora passando: rerun antes do push, publica N antes de
			// Ready/auto-merge/merge e só então avalia prontidão.
			marker := filepath.Join(t.TempDir(), "rerun-marker")
			f.cfg.Codebase.TestCommands = []string{fmt.Sprintf("printf 'x\\n' >> '%s'; echo new-test-log", marker)}
			// provider reflete o head remoto real (publicado) a cada Checks.
			publishedHeads := []string{}
			syncRemoteAtStatus := []string{}
			stub := f.p.CheckProvider.(*stubCIProvider)
			stub.StatusFn = func(ctx context.Context, run *RunState) (prStatus, error) {
				head := f.remoteHead()
				publishedHeads = append(publishedHeads, head)
				remoteSync := ""
				if run.ExternalSync != nil {
					remoteSync = strings.TrimSpace(run.ExternalSync.RemoteHead)
				}
				syncRemoteAtStatus = append(syncRemoteAtStatus, remoteSync)
				return prStatus{
					State:          "OPEN",
					Mergeable:      "MERGEABLE",
					ReviewDecision: "APPROVED",
					HeadRefOid:     head,
					BaseRefOid:     run.BaseCommit,
				}, nil
			}
			result, err = callExternalSyncEntry(t, f, tc.name)
			switch tc.name {
			case "merge_manual", "resume_manual":
				if err == nil || !errors.Is(err, ErrDeliveryPending) || strings.Contains(err.Error(), "tests_failed") {
					t.Fatalf("%s deveria retornar pendência de PR aberto, não tests_failed: %v", tc.name, err)
				}
			case "resume_delegated":
				if err == nil || !errors.Is(err, ErrDeliveryPending) || strings.Contains(err.Error(), "tests_failed") {
					t.Fatalf("Resume delegated deveria armar auto-merge e retornar pendência: %v", err)
				}
			default:
				if err != nil {
					t.Fatalf("entry %s após testes passarem: %v", tc.name, err)
				}
			}
			if tc.name == "poll_manual" {
				if result == nil || result.Result != DeliveryPollReadyToMerge {
					t.Fatalf("poll manual result = %+v", result)
				}
			}
			if got := extCountLines(t, marker); got != 1 {
				t.Fatalf("rerun de testes = %d, esperado 1", got)
			}
			if f.remoteHead() != expectedN {
				t.Fatalf("remote=%s, esperado N=%s publicado", f.remoteHead(), expectedN)
			}
			afterPass := f.reload()
			if afterPass.ExternalSync == nil {
				t.Fatalf("sem external_sync final")
			}
			if st := afterPass.ExternalSync; st.TestsInvalidated || st.ReasonCode != "" || st.Reason != "" {
				t.Fatalf("external_sync final deveria limpar estado de falha: %+v", st)
			}
			if st := afterPass.ExternalSync; st.NewHead != expectedN || st.RemoteHead != expectedN {
				t.Fatalf("external_sync final deveria refletir N=%s em new_head/remote_head: %+v", expectedN, st)
			}
			if tc.name == "merge_manual" {
				st := afterPass.ExternalSync
				if st.Status != externalSyncStatusMerged || st.NewHead != expectedN || st.RemoteHead != expectedN || st.ReasonCode != "" || st.Reason != "" || st.TestsInvalidated {
					t.Fatalf("external_sync manual final = %+v", st)
				}
			}
			if tc.name == "resume_manual" || tc.name == "resume_delegated" || tc.name == "resume_auto" {
				st := afterPass.ExternalSync
				if st.Status != externalSyncStatusUpToDate || st.Strategy != externalSyncStrategyNone {
					t.Fatalf("external_sync Resume %s final = %+v, esperado up_to_date/none", tc.name, st)
				}
			}
			if afterPass.CIFix == nil || afterPass.CIFix.LastHead != expectedN || afterPass.CIFix.LastHeadSource != "pushed" {
				t.Fatalf("CIFix = %+v, esperado LastHead=N/pushed", afterPass.CIFix)
			}
			events := extEvents(t, f.cfg, f.run.ID)
			pushed := extEventsNamed(events, "ci.head.pushed")
			if len(pushed) != 1 {
				t.Fatalf("ci.head.pushed = %+v", pushed)
			}
			extRequireFields(t, pushed[0], map[string]any{"head": expectedN, "provider": "github"})
			if extEventCount(events, "ci.head.external") != 0 {
				t.Fatalf("não deveria reemitir ci.head.external: %+v", extEventsNamed(events, "ci.head.external"))
			}
			// Ordem: tests.result (ok=true) antes de ci.head.pushed.
			idxResult := -1
			for i, event := range events {
				if event["name"] == "tests.result" && event["ok"] == true {
					idxResult = i
					break
				}
			}
			idxPush := extEventIndex(events, "ci.head.pushed")
			if idxResult < 0 || idxPush < 0 || idxResult > idxPush {
				t.Fatalf("rerun deveria preceder push: tests.result=%d ci.head.pushed=%d", idxResult, idxPush)
			}
			switch tc.name {
			case "poll_delegated", "merge_delegated", "resume_delegated":
				calls := seam.mergeCalls()
				if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "--auto") {
					t.Fatalf("auto-merge delegated calls = %+v", calls)
				}
				if len(*remoteHeads) != 1 || (*remoteHeads)[0] != expectedN {
					t.Fatalf("auto-merge deveria ocorrer após publicar N=%s: remoteHeads=%v", expectedN, *remoteHeads)
				}
			case "merge_auto", "resume_auto":
				calls := seam.mergeCalls()
				if len(calls) != 1 || strings.Contains(strings.Join(calls[0], " "), "--auto") {
					t.Fatalf("merge auto calls = %+v", calls)
				}
				if len(*remoteHeads) != 1 || (*remoteHeads)[0] != expectedN {
					t.Fatalf("merge deveria ocorrer após publicar N=%s: remoteHeads=%v", expectedN, *remoteHeads)
				}
			case "merge_manual", "resume_manual":
				if len(seam.mergeCalls()) != 0 {
					t.Fatalf("manual não pode chamar gh pr merge: %+v", seam.mergeCalls())
				}
			}
			// O provider só foi consultado vendo o head N já publicado e
			// external_sync.remote_head=N.
			for _, head := range publishedHeads {
				if head != expectedN {
					t.Fatalf("provider consultado com head não publicado: %v (esperado %s)", publishedHeads, expectedN)
				}
			}
			if len(syncRemoteAtStatus) == 0 {
				t.Fatalf("%s deveria consultar o provider após publicar N", tc.name)
			}
			for _, remote := range syncRemoteAtStatus {
				if remote != expectedN {
					t.Fatalf("%s consultou provider sem external_sync.remote_head=N=%s: %v", tc.name, expectedN, syncRemoteAtStatus)
				}
			}
		})
	}
}

func deliveryStatusForMode(mode string) string {
	if mode == MergeModeManual {
		return DeliveryStatusManualReview
	}
	return DeliveryStatusPRReview
}

func TestExternalSyncReconcileHeadAbsorbedAndPushed(t *testing.T) {
	ctx := context.Background()
	t.Run("absorbed", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-reconcile-absorbed", "manual")
		base := f.head()
		parent := f.localCommit("parent.txt", "parent\n")
		localHead := f.localCommit("local2.txt", "local2\n")
		f.run.CIFix = &CIFixState{LastHead: base, LastHeadSource: "absorbed"}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		// newHead == LastHead -> no-op.
		external, err := f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: base}, map[string]bool{})
		if err != nil || external {
			t.Fatalf("equal absorbed = %v, %v", external, err)
		}
		// newHead ancestral do HEAD local -> já absorvido, sem evento.
		external, err = f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: parent}, map[string]bool{})
		if err != nil || external {
			t.Fatalf("ancestor absorbed = %v, %v", external, err)
		}
		// newHead realmente novo (não contido no HEAD local) volta a classificar externo.
		remote := f.externalCommit("external.txt", "external\n")
		if remote == parent || remote == localHead {
			t.Fatal("head externo deveria ser novo")
		}
		external, err = f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: remote}, map[string]bool{})
		if err != nil || !external {
			t.Fatalf("novo externo = %v, %v", external, err)
		}
		if f.run.CIFix.LastHead != remote || f.run.CIFix.LastHeadSource != "external" {
			t.Fatalf("CIFix = %+v", f.run.CIFix)
		}
	})

	t.Run("pushed", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-reconcile-pushed", "manual")
		base := f.head()
		parent := f.localCommit("parent.txt", "parent\n")
		head := f.localCommit("local2.txt", "local2\n")
		f.run.CIFix = &CIFixState{LastHead: head, LastHeadSource: "pushed"}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		for _, newHead := range []string{base, parent, head} {
			external, err := f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: newHead}, map[string]bool{})
			if err != nil || external {
				t.Fatalf("pushed %s = %v, %v", newHead, external, err)
			}
		}
		remote := f.externalCommit("external.txt", "external\n")
		external, err := f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: remote}, map[string]bool{})
		if err != nil || !external {
			t.Fatalf("novo externo após pushed = %v, %v", external, err)
		}
	})

	t.Run("sem_ci_head_external_em_absorvido", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-reconcile-events", "manual")
		base := f.head()
		parent := f.localCommit("parent.txt", "parent\n")
		f.run.CIFix = &CIFixState{LastHead: base, LastHeadSource: "absorbed"}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		if external, err := f.p.reconcileHead(ctx, f.run, prStatus{State: "OPEN", HeadRefOid: parent}, map[string]bool{}); err != nil || external {
			t.Fatalf("reconcile = %v, %v", external, err)
		}
		if got := extEventCount(extEvents(t, f.cfg, f.run.ID), "ci.head.external"); got != 0 {
			t.Fatalf("ci.head.external emitido indevidamente: %d", got)
		}
	})
}

func TestExternalSyncReviewCheckpointsReuseAndFullRemoval(t *testing.T) {
	ctx := context.Background()
	t.Run("parte_inalterada_reutilizada_e_afetada_chama_engine", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-review-reuse", "manual")
		limit := 200
		f.cfg.Defaults.ReviewMaxDiffBytes = &limit
		f.cfg.Delivery.ExternalReview = "ignore"
		largeA := strings.Repeat("a", 400) + "\n"
		largeB := strings.Repeat("b", 400) + "\n"
		runTestGit(t, f.wt.Path, "reset", "--hard", "origin/main")
		writeTestFile(t, filepath.Join(f.wt.Path, "a", "one.txt"), largeA)
		writeTestFile(t, filepath.Join(f.wt.Path, "b", "two.txt"), largeB)
		runTestGit(t, f.wt.Path, "add", "-A")
		runTestGit(t, f.wt.Path, "commit", "-m", "feat(test): arquivos grandes")
		runTestGit(t, f.wt.Path, "push", "--force", "origin", f.run.Branch)
		// extDir sincroniza com o novo head publicado.
		runTestGit(t, f.extDir, "fetch", "origin", f.run.Branch)
		runTestGit(t, f.extDir, "reset", "--hard", "FETCH_HEAD")
		f.writePRJSON("feat(test): commit local")

		if _, err := f.p.snapshotDiff(f.run); err != nil {
			t.Fatal(err)
		}
		diffBefore, err := os.ReadFile(f.p.workArtifact(f.run, "diff.patch"))
		if err != nil {
			t.Fatal(err)
		}
		if len(diffBefore) <= limit {
			t.Fatalf("diff antes = %d bytes, precisa exceder limite %d", len(diffBefore), limit)
		}
		rawB := diffRawSectionsByPath(string(diffBefore))["b/two.txt"]
		if rawB == "" {
			t.Fatalf("seção crua de b/two.txt ausente em diff:\n%s", diffBefore)
		}
		hashB := reviewPartDigest(diffRawSectionsByPath(string(diffBefore)), []string{"b/two.txt"}, ReviewModeComplete, "")
		f.run.ReviewProgress = &ReviewProgressState{Round: 1, Step: ReviewStepReview, Part: 1, Total: 2}
		f.run.Delivery.ReviewMain = "main-old"
		f.run.Delivery.ReviewDiffHash = "diff-old"
		store := reviewCheckpointStore{Version: reviewCheckpointVersion}
		putReviewCheckpoint(&store, 0, []string{"a/one.txt"}, "hash-afetado", "conteúdo afetado")
		putReviewCheckpoint(&store, 0, []string{"b/two.txt"}, hashB, "APROVADO conteúdo B")
		if err := f.p.saveReviewCheckpoints(f.run, store); err != nil {
			t.Fatal(err)
		}
		f.p.mirror(f.run)
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(f.cfg.RunsDir(), f.run.ID, ReviewCheckpointsFile)); err != nil {
			t.Fatalf("checkpoint espelhado deveria existir antes: %v", err)
		}

		// Commit externo afeta apenas a/one.txt.
		f.externalCommit("a/one.txt", strings.Repeat("c", 400)+"\n")
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		if _, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil); err != nil {
			t.Fatalf("absorb: %v", err)
		}
		loaded := f.reload()
		if loaded.ReviewProgress == nil || loaded.ReviewProgress.Round != 1 || loaded.ReviewProgress.Part != 1 || loaded.ReviewProgress.Total != 2 {
			t.Fatalf("ReviewProgress alterado: %+v", loaded.ReviewProgress)
		}
		if loaded.Delivery.ReviewMain != "" || loaded.Delivery.ReviewDiffHash != "" {
			t.Fatalf("ReviewMain/ReviewDiffHash não limpos: %+v", loaded.Delivery)
		}
		after := f.p.loadReviewCheckpoints(loaded)
		if len(after.Entries) != 1 || after.Entries[0].Hash != hashB || len(after.Entries[0].Files) != 1 || after.Entries[0].Files[0] != "b/two.txt" {
			t.Fatalf("checkpoints após invalidação = %+v", after.Entries)
		}
		if content, ok := findReviewCheckpoint(after, 0, []string{"b/two.txt"}, hashB); !ok || content != "APROVADO conteúdo B" {
			t.Fatalf("checkpoint inalterado deveria permanecer: ok=%v content=%q", ok, content)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		inv := extEventsNamed(events, "review.checkpoints.invalidated")
		if len(inv) != 1 {
			t.Fatalf("review.checkpoints.invalidated = %+v", inv)
		}
		extRequireFields(t, inv[0], map[string]any{
			"files":   []string{"a/one.txt"},
			"removed": float64(1),
			"kept":    float64(1),
		})
		diffAfter, err := os.ReadFile(f.p.workArtifact(loaded, "diff.patch"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(diffAfter), strings.Repeat("c", 100)) {
			t.Fatalf("diff.patch não reflete o novo head:\n%s", diffAfter)
		}
		// runReview posterior: parte b/two.txt é reaproveitada; a/one.txt chama o engine.
		reviewTrace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test.review"})
		if _, err := f.p.runReview(ctx, loaded, reviewTrace, "", 0, 0); err != nil {
			t.Fatalf("runReview: %v", err)
		}
		eventsAfter := extEvents(t, f.cfg, loaded.ID)
		reused := extEventsNamed(eventsAfter, "review.part.reused")
		if len(reused) != 1 {
			t.Fatalf("review.part.reused = %+v", reused)
		}
		extRequireFields(t, reused[0], map[string]any{
			"round": float64(0),
			"part":  float64(2),
			"total": float64(2),
			"files": []string{"b/two.txt"},
			"hash":  hashB,
		})
		reviewCalls := 0
		for _, event := range eventsAfter {
			if event["name"] == "engine.call" && event["step"] == "review" {
				reviewCalls++
			}
		}
		if reviewCalls != 1 {
			t.Fatalf("chamadas ao engine de review = %d, esperado 1 (só parte afetada)", reviewCalls)
		}
	})

	t.Run("todas_entradas_removidas_remove_arquivo_worktree_e_espelho", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-review-remove", "manual")
		store := reviewCheckpointStore{Version: reviewCheckpointVersion}
		putReviewCheckpoint(&store, 0, []string{"external.txt"}, "hash-x", "conteúdo X")
		if err := f.p.saveReviewCheckpoints(f.run, store); err != nil {
			t.Fatal(err)
		}
		f.p.mirror(f.run)
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		mirrorPath := filepath.Join(f.cfg.RunsDir(), f.run.ID, ReviewCheckpointsFile)
		if _, err := os.Stat(reviewCheckpointsPath(f.run)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(mirrorPath); err != nil {
			t.Fatal(err)
		}
		f.externalCommit("external.txt", "external\n")
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		if _, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil); err != nil {
			t.Fatalf("absorb: %v", err)
		}
		if _, err := os.Stat(reviewCheckpointsPath(f.run)); !os.IsNotExist(err) {
			t.Fatalf("review-checkpoints.json do worktree deveria ter sido removido: %v", err)
		}
		if _, err := os.Stat(mirrorPath); !os.IsNotExist(err) {
			t.Fatalf("review-checkpoints.json espelhado deveria ter sido removido: %v", err)
		}
		loaded := f.reload()
		if _, ok := loaded.Artifacts[ReviewCheckpointsFile]; ok {
			t.Fatalf("Artifacts deveria remover %s: %+v", ReviewCheckpointsFile, loaded.Artifacts)
		}
		event := extEventsNamed(extEvents(t, f.cfg, f.run.ID), "review.checkpoints.invalidated")
		if len(event) != 1 {
			t.Fatalf("review.checkpoints.invalidated = %+v", event)
		}
		extRequireFields(t, event[0], map[string]any{
			"files":   []string{"external.txt"},
			"removed": float64(1),
			"kept":    float64(0),
		})
	})
}

func TestExternalSyncSuppressionBaseContained(t *testing.T) {
	ctx := context.Background()
	t.Run("refresh_skip_base_already_in_branch", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-refresh-skip", "manual")
		marker := installFailingGH(t)
		head := f.head()
		base := f.run.BaseCommit
		status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: head, BaseRefOid: base}
		if !f.p.prContainsBase(ctx, f.run, status, base) {
			t.Fatalf("prContainsBase deveria ser true (base=%s head=%s)", base, head)
		}
		provider := &githubCIProvider{p: f.p}
		action, err := provider.Refresh(ctx, f.run, status, head)
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if action.Kind != "skip" || action.Reason != "base_already_in_branch" || action.SHA != head || action.Provider != "github" {
			t.Fatalf("action = %+v", action)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("Refresh não deveria chamar gh pr update-branch")
		}
		events := extEvents(t, f.cfg, f.run.ID)
		skipped := extEventsNamed(events, "ci.refresh.skipped")
		if len(skipped) != 1 {
			t.Fatalf("ci.refresh.skipped = %+v", skipped)
		}
		extRequireFields(t, skipped[0], map[string]any{
			"sha":      head,
			"reason":   "base_already_in_branch",
			"provider": "github",
		})
		if extEventCount(events, "ci.refresh") != 0 {
			t.Fatalf("não deveria emitir ci.refresh: %+v", extEventsNamed(events, "ci.refresh"))
		}
	})

	t.Run("applyResumePolicy_stale_com_base_contida_nao_refresha", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-resume-policy", "manual")
		head := f.head()
		base := f.run.BaseCommit
		stub := &stubCIProvider{FreshnessFn: func(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error) {
			return FreshnessResult{State: FreshnessStale, Reason: "base antiga", CurrentHead: head, CurrentBase: head, BranchBase: base}, nil
		}}
		f.p.CheckProvider = stub
		f.cfg.Delivery.RequireCI = boolPtr(true)
		status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: head, BaseRefOid: base}
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		recheck, err := f.p.applyResumePolicy(ctx, f.run, status, trace)
		if err != nil || recheck {
			t.Fatalf("applyResumePolicy = %v, %v; esperado false,nil", recheck, err)
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 {
			t.Fatalf("refresh/rerun inesperados: %+v", stub)
		}
		if extEventCount(extEvents(t, f.cfg, f.run.ID), "ci.refresh") != 0 {
			t.Fatalf("não deveria emitir ci.refresh")
		}
	})

	t.Run("ensureBaseInBranch_skip_sem_espera", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-ensure-base-skip", "manual")
		head := f.head()
		base := f.run.BaseCommit
		stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: head, BaseRefOid: base}}
		f.p.CheckProvider = stub
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		start := time.Now()
		if err := f.p.ensureBaseInBranch(ctx, f.run, f.wt, trace, Options{}, 0.0); err != nil {
			t.Fatalf("ensureBaseInBranch: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("ensureBaseInBranch aguardou novo head indevidamente: %s", elapsed)
		}
		if stub.ChecksCalls != 1 {
			t.Fatalf("ChecksCalls = %d, esperado 1", stub.ChecksCalls)
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 {
			t.Fatalf("refresh/rerun inesperados: %+v", stub)
		}
		skipped := extEventsNamed(extEvents(t, f.cfg, f.run.ID), "ci.refresh.skipped")
		if len(skipped) != 1 || skipped[0]["reason"] != "base_already_in_branch" {
			t.Fatalf("ci.refresh.skipped = %+v", skipped)
		}
	})

	t.Run("check_in_progress_mantem_espera_normal", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-inprogress", "auto")
		head := f.head()
		base := f.run.BaseCommit
		f.cfg.Delivery.RequireCI = boolPtr(true)
		f.cfg.Delivery.RequiredChecks = []string{"verify"}
		f.cfg.Delivery.CITimeout = config.Duration(400 * time.Millisecond)
		f.cfg.Delivery.CIPollInterval = config.Duration(5 * time.Millisecond)
		stub := &stubCIProvider{
			StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
				return prStatus{
					State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
					HeadRefOid: head, BaseRefOid: base,
					StatusChecks: []prCheck{{Name: "verify", Status: "IN_PROGRESS", HeadSHA: head}},
				}, nil
			},
			FreshnessFn: func(ctx context.Context, run *RunState, status prStatus) (FreshnessResult, error) {
				return FreshnessResult{State: FreshnessInProgress, CurrentHead: head, CurrentBase: head, BranchBase: base}, nil
			},
		}
		f.p.CheckProvider = stub
		seam := installMergeSeam(f.p)
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		out, err := f.p.prReviewPass(ctx, f.run, trace, 0, true, passRequested)
		if err != nil {
			t.Fatalf("prReviewPass: %v", err)
		}
		if out.Ready || out.Result != DeliveryPollChecksPending {
			t.Fatalf("out = %+v, esperado checks_pending não pronto", out)
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 || len(seam.mergeCalls()) != 0 {
			t.Fatalf("in_progress não deveria refresh/rerun/merge: stub=%+v merge=%+v", stub, seam.mergeCalls())
		}
		// Em awaitAndMergePR, check in_progress mantém a espera normal (poll)
		// até o timeout, sem update-branch/merge.
		stub.ChecksCalls = 0
		err = f.p.awaitAndMergePR(ctx, f.run, trace, 0, true)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || (!strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "head")) {
			t.Fatalf("awaitAndMergePR in_progress err = %v", err)
		}
		if stub.ChecksCalls < 2 {
			t.Fatalf("deveria manter espera normal com múltiplos Checks, obtive %d", stub.ChecksCalls)
		}
		if stub.RefreshCalls != 0 || len(seam.mergeCalls()) != 0 {
			t.Fatalf("update-branch/merge indevidos: stub=%+v merge=%+v", stub, seam.mergeCalls())
		}
	})

	t.Run("head_local_nao_publicado_nao_e_head_do_pr", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-local-not-pr", "manual")
		ctx := context.Background()
		repo := f.cfg.ResolvePath(f.cfg.Codebase.Path)
		runTestGit(t, repo, "checkout", "main")
		writeTestFile(t, filepath.Join(repo, "main-new.txt"), "main new\n")
		runTestGit(t, repo, "add", "-A")
		runTestGit(t, repo, "commit", "-m", "main avança")
		runTestGit(t, repo, "push", "origin", "main")
		mainNew := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
		if _, err := f.wt.SyncBase(ctx, "main"); err != nil {
			t.Fatalf("SyncBase local: %v", err)
		}
		localHead := f.head()
		oldRemote := f.remoteHead()
		if localHead == oldRemote {
			t.Fatalf("head local deveria estar à frente do remoto local %s", oldRemote)
		}
		statusOld := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: oldRemote, BaseRefOid: mainNew}
		if f.p.prContainsBase(ctx, f.run, statusOld, mainNew) {
			t.Fatal("head local não publicado não pode ser usado como status.HeadRefOid na contenção")
		}
		if ok, err := f.wt.IsAncestor(ctx, mainNew, localHead); err != nil || !ok {
			t.Fatalf("HEAD local deveria conter a base nova: %v %v", ok, err)
		}
		// ensureBaseInBranch publica por push normal (não update-branch) e,
		// depois do push, o status real reflete o head novo.
		stub := &stubCIProvider{}
		stub.StatusFn = func(ctx context.Context, run *RunState) (prStatus, error) {
			out, err := runGitTestErr(f.wt.Path, "ls-remote", "origin", "refs/heads/"+f.run.Branch)
			if err != nil {
				return prStatus{}, err
			}
			remote := ""
			fields := strings.Fields(out)
			if len(fields) > 0 {
				remote = fields[0]
			}
			status := prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: remote, BaseRefOid: mainNew}
			if remote == localHead {
				status.StatusChecks = []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: remote}}
			}
			return status, nil
		}
		f.p.CheckProvider = stub
		f.cfg.Delivery.RequireCI = boolPtr(false)
		marker := installFailingGH(t)
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		if err := f.p.ensureBaseInBranch(ctx, f.run, f.wt, trace, Options{}, 0.0); err != nil {
			t.Fatalf("ensureBaseInBranch push normal: %v", err)
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 {
			t.Fatalf("não deveria usar Refresh/update-branch: %+v", stub)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("não deveria chamar gh pr update-branch")
		}
		if f.remoteHead() != localHead {
			t.Fatalf("remote=%s, esperado push normal de %s", f.remoteHead(), localHead)
		}
		if extEventCount(extEvents(t, f.cfg, f.run.ID), "ci.refresh") != 0 {
			t.Fatalf("não deveria emitir ci.refresh")
		}
	})
}

func TestExternalSyncNoForcePublishAndPreservesBothCommits(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-no-force", "manual")
	f.externalCommit("external.txt", "external\n")
	localHead := f.localCommit("local.txt", "local\n")
	external, err := worktreeRemoteSHA(t, f.wt.Path, "origin", f.run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	logPath := extInstallGitLogger(t)
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatalf("absorb divergente: %v", err)
	}
	if !outcome.Absorbed || !outcome.Published {
		t.Fatalf("outcome = %+v", outcome)
	}
	pushLines := extAssertNoForcePushLog(t, logPath)
	if pushLines == 0 {
		t.Fatal("publicação do head absorvido deveria ter feito push normal")
	}
	finalHead := f.head()
	if finalHead == localHead || finalHead == external {
		t.Fatalf("HEAD final deveria ser merge commit novo, obtive %s (local=%s external=%s)", finalHead, localHead, external)
	}
	fields := strings.Fields(runTestGit(t, f.wt.Path, "rev-list", "--parents", "-n", "1", finalHead))
	if len(fields) != 3 {
		t.Fatalf("merge divergente deveria ter 2 pais: %v", fields)
	}
	for _, sha := range []string{localHead, external} {
		if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", sha, finalHead); err != nil {
			t.Fatalf("commit %s perdido no merge %s: %v", sha, finalHead, err)
		}
	}
	if f.remoteHead() != finalHead {
		t.Fatalf("remote=%s, esperado HEAD publicado %s", f.remoteHead(), finalHead)
	}
	loaded := f.reload()
	if st := loaded.ExternalSync; st == nil || st.NewHead != finalHead || st.RemoteHead != finalHead || st.Status != externalSyncStatusMerged {
		t.Fatalf("external_sync = %+v", st)
	}
	if loaded.CIFix == nil || loaded.CIFix.LastHead != finalHead || loaded.CIFix.LastHeadSource != "pushed" {
		t.Fatalf("CIFix = %+v", loaded.CIFix)
	}
	events := extEvents(t, f.cfg, f.run.ID)
	if extEventCount(events, "external.sync.merged") != 1 || extEventCount(events, "ci.head.external") != 0 || extEventCount(events, "ci.head.pushed") != 1 {
		t.Fatalf("eventos inesperados: %+v", events)
	}
}

func TestExternalSyncStaleProviderHeadNotReusedForN(t *testing.T) {
	ctx := context.Background()
	t.Run("prReviewPass_pendente_com_ci_de_R", func(t *testing.T) {
		f, remote, expectedN := seedDivergentFailedExternalSync(t, "run-ext-stale-prpass", MergeModeManual)
		f.cfg.Codebase.TestCommands = []string{"true"}
		f.cfg.Delivery.RequireCI = boolPtr(true)
		f.cfg.Delivery.RequiredChecks = []string{"verify"}
		stub := &stubCIProvider{StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
			return prStatus{
				State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
				HeadRefOid: remote, BaseRefOid: run.BaseCommit,
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: remote}},
			}, nil
		}}
		f.p.CheckProvider = stub
		seam := installMergeSeam(f.p)
		loaded := f.reload()
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
		out, err := f.p.prReviewPass(ctx, loaded, trace, 0, true, passRequested)
		if err != nil {
			t.Fatalf("prReviewPass: %v", err)
		}
		if out.Ready || out.Result != DeliveryPollChecksPending {
			t.Fatalf("não pode ficar pronto com status no head antigo R: %+v", out)
		}
		if !strings.Contains(out.Reason, "aguardando") && !strings.Contains(out.Reason, "head") {
			t.Fatalf("reason = %q", out.Reason)
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 || len(seam.mergeCalls()) != 0 {
			t.Fatalf("não deveria refresh/rerun/merge: stub=%+v merge=%+v", stub, seam.mergeCalls())
		}
		if f.remoteHead() != expectedN {
			t.Fatalf("remote=%s, esperado N=%s publicado", f.remoteHead(), expectedN)
		}
		events := extEvents(t, f.cfg, loaded.ID)
		if extEventCount(events, "ci.head.external") != 0 {
			t.Fatalf("ci.head.external emitido para head antigo R: %+v", extEventsNamed(events, "ci.head.external"))
		}
		if extEventCount(events, "ci.head.pushed") != 1 {
			t.Fatalf("deveria emitir ci.head.pushed ao publicar N: %+v", extEventsNamed(events, "ci.head.pushed"))
		}
		// Guard também bloqueia pela API direta enquanto status.HeadRefOid==R.
		after := f.reload()
		if err := f.p.ensurePublishedHeadForMerge(ctx, after, prStatus{State: "OPEN", HeadRefOid: remote, BaseRefOid: after.BaseCommit}); err == nil {
			t.Fatal("ensurePublishedHeadForMerge deveria bloquear status no head antigo R")
		}
	})

	t.Run("awaitAndMergePR_nao_mergeia_com_R", func(t *testing.T) {
		f, remote, expectedN := seedDivergentFailedExternalSync(t, "run-ext-stale-await", MergeModeAuto)
		f.cfg.Codebase.TestCommands = []string{"true"}
		f.cfg.Delivery.RequireCI = boolPtr(true)
		f.cfg.Delivery.RequiredChecks = []string{"verify"}
		f.cfg.Delivery.CITimeout = config.Duration(400 * time.Millisecond)
		f.cfg.Delivery.CIPollInterval = config.Duration(5 * time.Millisecond)
		stub := &stubCIProvider{StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
			return prStatus{
				State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
				HeadRefOid: remote, BaseRefOid: run.BaseCommit,
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: remote}},
			}, nil
		}}
		f.p.CheckProvider = stub
		seam := installMergeSeam(f.p)
		loaded := f.reload()
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
		err := f.p.awaitAndMergePR(ctx, loaded, trace, 0, true)
		if err == nil || !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("awaitAndMergePR deveria permanecer pendente com status em R: %v", err)
		}
		if !strings.Contains(err.Error(), "head") && !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("erro de pendência inesperado: %v", err)
		}
		if len(seam.mergeCalls()) != 0 {
			t.Fatalf("não pode chamar gh pr merge com status em R: %+v", seam.mergeCalls())
		}
		if stub.RefreshCalls != 0 || stub.RerunCalls != 0 {
			t.Fatalf("não deveria refresh/rerun/update-branch: %+v", stub)
		}
		if stub.ChecksCalls < 2 {
			t.Fatalf("deveria aguardar com Checks repetidos, obtive %d", stub.ChecksCalls)
		}
		if f.remoteHead() != expectedN {
			t.Fatalf("remote=%s, esperado N=%s publicado", f.remoteHead(), expectedN)
		}
		features := extEvents(t, f.cfg, loaded.ID)
		if extEventCount(features, "ci.head.external") != 0 {
			t.Fatalf("ci.head.external emitido para R: %+v", extEventsNamed(features, "ci.head.external"))
		}
	})

	t.Run("prReviewPass_absorve_antes_de_Checks", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-before-checks", "manual")
		ext := f.externalCommit("external.txt", "external\n")
		sawAbsorbed := false
		sawPublished := false
		stub := &stubCIProvider{StatusFn: func(ctx context.Context, run *RunState) (prStatus, error) {
			if head, err := runGitTestErr(run.Worktree, "rev-parse", "HEAD"); err == nil && strings.TrimSpace(head) == ext {
				sawAbsorbed = true
			}
			out, err := runGitTestErr(run.Worktree, "ls-remote", "origin", "refs/heads/"+run.Branch)
			if err == nil && strings.Contains(out, ext) {
				sawPublished = true
			}
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: ext, BaseRefOid: run.BaseCommit}, nil
		}}
		f.p.CheckProvider = stub
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		out, err := f.p.prReviewPass(ctx, f.run, trace, 0, true, passRequested)
		if err != nil {
			t.Fatalf("prReviewPass: %v", err)
		}
		if !out.Ready {
			t.Fatalf("out = %+v, esperado Ready após absorver e verificar status", out)
		}
		if !sawAbsorbed || !sawPublished {
			t.Fatalf("Checks deveria ser chamado após absorção/publicação: absorbed=%v published=%v", sawAbsorbed, sawPublished)
		}
	})
}

func TestExternalSyncPushRejectedCountsIterationUntilLimit(t *testing.T) {
	ctx := context.Background()
	f, initialRemote, _ := seedDivergentFailedExternalSync(t, "run-ext-push-reject-limit", MergeModeAuto)
	f.cfg.Codebase.TestCommands = []string{"true"}
	// Prepara 6 novos heads externos em sequência a partir de R.
	queueHeads := make([]string, 0, 6)
	for i := 1; i <= 6; i++ {
		name := fmt.Sprintf("push-reject-%d.txt", i)
		writeTestFile(t, filepath.Join(f.extDir, name), fmt.Sprintf("push reject %d\n", i))
		runTestGit(t, f.extDir, "add", "-A")
		runTestGit(t, f.extDir, "commit", "-m", "external "+name)
		queueHeads = append(queueHeads, strings.TrimSpace(runTestGit(t, f.extDir, "rev-parse", "HEAD")))
	}
	if f.remoteHead() != initialRemote {
		t.Fatalf("remote inicial=%s, esperado R=%s", f.remoteHead(), initialRemote)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	queueFile := filepath.Join(dir, "queue")
	idxFile := filepath.Join(dir, "idx")
	logPath := filepath.Join(dir, "git-argv.log")
	if err := os.WriteFile(queueFile, []byte(strings.Join(queueHeads, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1" = "push" ]; then
  idx=$(cat %q 2>/dev/null || echo 0)
  idx=$((idx+1))
  echo "$idx" > %q
  sha=$(sed -n "${idx}p" %q)
  if [ -n "$sha" ]; then
    %q -C %q push %q "$sha:refs/heads/%s" >/dev/null 2>&1 || exit 1
  fi
fi
exec %q "$@"
`, logPath, idxFile, idxFile, queueFile, realGit, f.extDir, f.bare, f.run.Branch, realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	loaded := f.reload()
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
	outcome, absorbErr := f.p.absorbExternalHead(ctx, loaded, trace, externalSyncResume, nil)
	if absorbErr == nil || !errors.Is(absorbErr, ErrDeliveryPending) || !strings.Contains(absorbErr.Error(), "head_changed_limit") {
		t.Fatalf("err = %v outcome=%+v", absorbErr, outcome)
	}
	after := f.reload()
	st := after.ExternalSync
	if st == nil || st.Status != externalSyncStatusPaused || st.Strategy != externalSyncStrategyNone || st.ReasonCode != externalSyncReasonHeadChanged || st.Attempts != 6 {
		t.Fatalf("external_sync = %+v", st)
	}
	if st.NewHead != queueHeads[5] || st.RemoteHead != queueHeads[5] {
		t.Fatalf("heads = %+v, esperado new/remote=%s", st, queueHeads[5])
	}
	if st.OldHead != f.head() || st.OldHead == queueHeads[5] {
		t.Fatalf("old_head=%s, esperado HEAD atual %s (sem aplicar o 6º)", st.OldHead, f.head())
	}
	if f.remoteHead() != queueHeads[5] {
		t.Fatalf("remote=%s, esperado %s", f.remoteHead(), queueHeads[5])
	}
	events := extEvents(t, f.cfg, after.ID)
	// 1 merge do estado inicial failed + 5 merges absorvidos neste ciclo (R1..R5).
	if got := extEventCount(events, "external.sync.merged"); got != 6 {
		t.Fatalf("merges absorvidos = %d, esperado 6 (1 inicial + R1..R5)", got)
	}
	if extEventCount(events, "ci.head.pushed") != 0 {
		t.Fatalf("nenhuma publicação deveria ter sucesso antes do limite: %+v", extEventsNamed(events, "ci.head.pushed"))
	}
	paused := extEventsNamed(events, "external.sync.paused")
	if len(paused) != 1 {
		t.Fatalf("external.sync.paused = %+v", paused)
	}
	extRequireFields(t, paused[0], map[string]any{
		"provider":    "github",
		"old_head":    st.OldHead,
		"new_head":    queueHeads[5],
		"strategy":    "none",
		"reason_code": "head_changed_limit",
		"attempts":    float64(6),
	})
	extRequireNonEmptyString(t, paused[0], "reason")
	// O push de publicação rejeitado pelo remoto à frente nunca usou force.
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	pushLines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "push" {
			continue
		}
		pushLines++
		if strings.Contains(line, "--force") || strings.Contains(line, "--force-with-lease") {
			t.Fatalf("push rejeitado usou force: %q", line)
		}
		for _, field := range fields {
			if strings.HasPrefix(field, "+") {
				t.Fatalf("push rejeitado usou refspec '+': %q", line)
			}
		}
	}
	if pushLines < 5 {
		t.Fatalf("esperava tentativas normais de push rejeitadas, log=%q", data)
	}
}

func TestExternalSyncAwaitAndMergePublishesNBeforeMerge(t *testing.T) {
	ctx := context.Background()
	f, remote, expectedN := seedDivergentFailedExternalSync(t, "run-ext-await-publish", MergeModeAuto)
	if err := SaveRun(f.cfg, f.reload()); err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.TestCommands = []string{"true"}
	stub := &stubCIProvider{}
	stub.StatusFn = func(ctx context.Context, run *RunState) (prStatus, error) {
		head := f.remoteHead()
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: head, BaseRefOid: run.BaseCommit}, nil
	}
	f.p.CheckProvider = stub
	seam := installMergeSeam(f.p)
	remoteAtMerge := wrapMergeSeamRecordingRemote(t, f, seam)
	loaded := f.reload()
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
	if err := f.p.awaitAndMergePR(ctx, loaded, trace, 0, true); err != nil {
		t.Fatalf("awaitAndMergePR: %v", err)
	}
	if f.remoteHead() != expectedN {
		t.Fatalf("remote=%s, esperado N=%s (era R=%s)", f.remoteHead(), expectedN, remote)
	}
	calls := seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("merge calls = %+v", calls)
	}
	if strings.Contains(strings.Join(calls[0], " "), "--auto") {
		t.Fatalf("awaitAndMergePR auto não deveria usar --auto: %+v", calls[0])
	}
	if len(*remoteAtMerge) != 1 || (*remoteAtMerge)[0] != expectedN {
		t.Fatalf("gh pr merge deveria ocorrer após publicar N=%s: remoteHeads=%v", expectedN, *remoteAtMerge)
	}
	after := f.reload()
	if after.CIFix == nil || after.CIFix.LastHead != expectedN || after.CIFix.LastHeadSource != "pushed" {
		t.Fatalf("CIFix = %+v, esperado N/pushed", after.CIFix)
	}
	events := extEvents(t, f.cfg, after.ID)
	if extEventCount(events, "ci.head.pushed") != 1 || extEventCount(events, "ci.head.external") != 0 {
		t.Fatalf("eventos de head inesperados: %+v", events)
	}
}

func TestExternalSyncDiscardsSupersededBaseMergeAdvanced(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-base-adv", "manual")
	repo := f.cfg.ResolvePath(f.cfg.Codebase.Path)
	runTestGit(t, repo, "checkout", "main")
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("main-adv-%d.txt", i)
		writeTestFile(t, filepath.Join(repo, name), fmt.Sprintf("main %d\n", i))
		runTestGit(t, repo, "add", "-A")
		runTestGit(t, repo, "commit", "-m", "main "+name)
	}
	runTestGit(t, repo, "push", "origin", "main")
	mainHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	pLocal := f.head()
	remote := f.externalCommit("external-after-base-adv.txt", "external\n")
	if err := f.wt.Fetch(ctx, "origin", f.run.Branch); err != nil {
		t.Fatalf("fetch branch remota: %v", err)
	}
	res, err := f.wt.SyncBase(ctx, "main")
	if err != nil {
		t.Fatalf("SyncBase: %v", err)
	}
	if !res.Merged || res.NewBase != mainHead {
		t.Fatalf("SyncBase = %+v", res)
	}
	mergeHead := f.head()
	count := strings.TrimSpace(runTestGit(t, f.wt.Path, "rev-list", "--count", remote+".."+mergeHead))
	if count == "0" || count == "1" {
		t.Fatalf("base avançada deveria dar rev-list --count R..L > 1, obtive %s", count)
	}
	chain := strings.Fields(runTestGit(t, f.wt.Path, "rev-list", mergeHead, "^"+remote, "^"+mainHead))
	if len(chain) != 1 || chain[0] != mergeHead {
		t.Fatalf("rev-list L ^R ^P_base = %v, esperado apenas %s", chain, mergeHead)
	}
	msg := runTestGit(t, f.wt.Path, "log", "-1", "--format=%B", mergeHead)
	if !strings.Contains(msg, "AIW-Base-Merge: base="+mainHead) {
		t.Fatalf("merge de base sem trailer esperado: %q", msg)
	}
	if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", pLocal, remote); err != nil {
		t.Fatalf("R deveria descender do pai local %s: %v", pLocal, err)
	}
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	outcome, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil)
	if err != nil {
		t.Fatalf("absorb: %v (outcome=%+v)", err, outcome)
	}
	if !outcome.Absorbed {
		t.Fatalf("outcome = %+v", outcome)
	}
	loaded := f.reload()
	st := loaded.ExternalSync
	if st == nil || st.Status != externalSyncStatusBaseMergeDiscarded || st.Strategy != externalSyncStrategyDiscardBaseMerge {
		t.Fatalf("external_sync = %+v", st)
	}
	if st.OldHead != mergeHead || st.NewHead != remote || st.RemoteHead != remote {
		t.Fatalf("heads = %+v", st)
	}
	if f.head() != remote {
		t.Fatalf("HEAD=%s, esperado R=%s", f.head(), remote)
	}
	if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", mergeHead, "HEAD"); err == nil {
		t.Fatalf("merge de base descartado %s não pode permanecer em HEAD", mergeHead)
	}
	if _, err := runGitTestErr(f.wt.Path, "merge-base", "--is-ancestor", remote, "HEAD"); err != nil {
		t.Fatalf("R deveria estar em HEAD: %v", err)
	}
	events := extEvents(t, f.cfg, f.run.ID)
	discarded := extEventsNamed(events, "external.sync.base_merge_discarded")
	if len(discarded) != 1 {
		t.Fatalf("external.sync.base_merge_discarded = %+v", discarded)
	}
	extRequireFields(t, discarded[0], map[string]any{
		"provider":       "github",
		"old_head":       mergeHead,
		"new_head":       remote,
		"discarded_head": mergeHead,
		"strategy":       "discard_base_merge",
	})
	if extEventCount(events, "external.sync.merged") != 0 || extEventCount(events, "external.sync.fast_forward") != 0 {
		t.Fatalf("não deveria emitir merged/fast_forward: %+v", events)
	}
}

func TestExternalSyncSyncBaseConflictResolverWritesTrailer(t *testing.T) {
	ctx := context.Background()
	f := newExternalSyncFixture(t, "run-ext-base-conflict", "manual")
	repo := f.cfg.ResolvePath(f.cfg.Codebase.Path)
	runTestGit(t, repo, "checkout", "main")
	writeTestFile(t, filepath.Join(repo, "shared.txt"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main shared")
	runTestGit(t, repo, "push", "origin", "main")
	mainHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	oldHead := f.head()
	writeTestFile(t, filepath.Join(f.wt.Path, "shared.txt"), "feature\n")
	runTestGit(t, f.wt.Path, "add", "-A")
	runTestGit(t, f.wt.Path, "commit", "-m", "feature shared")
	oldHead = f.head()
	f.installResolver(t, map[string]string{"shared.txt": "resolved\n"}, "DECISION: RESOLVED")
	trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
	if err := f.p.syncBaseWorktree(ctx, f.run, trace, Options{}, 0, false); err != nil {
		t.Fatalf("syncBaseWorktree com conflito: %v", err)
	}
	mergeHead := f.head()
	fields := strings.Fields(runTestGit(t, f.wt.Path, "rev-list", "--parents", "-n", "1", mergeHead))
	if len(fields) != 3 {
		t.Fatalf("merge de base resolvido deveria ter 2 pais: %v", fields)
	}
	parents := map[string]bool{fields[1]: true, fields[2]: true}
	if !parents[oldHead] || !parents[mainHead] {
		t.Fatalf("parents = %v, esperado %s e %s", fields, oldHead, mainHead)
	}
	msg := runTestGit(t, f.wt.Path, "log", "-1", "--format=%B", mergeHead)
	trailerRe := regexp.MustCompile(`^AIW-Base-Merge: base=([0-9a-f]{40,64})$`)
	trailers := 0
	for _, line := range strings.Split(msg, "\n") {
		line = strings.TrimRight(line, "\r")
		if trailerRe.MatchString(line) {
			trailers++
			if !strings.Contains(line, "base="+mainHead) {
				t.Fatalf("trailer base incorreto: %q, esperado %s", line, mainHead)
			}
		}
	}
	if trailers != 1 {
		t.Fatalf("esperado exatamente um trailer AIW-Base-Merge, obtive %d: %q", trailers, msg)
	}
	if data, err := os.ReadFile(filepath.Join(f.wt.Path, "shared.txt")); err != nil || strings.TrimSpace(string(data)) != "resolved" {
		t.Fatalf("shared.txt = %q %v", data, err)
	}
	loaded := f.reload()
	if loaded.BaseCommit != mainHead {
		t.Fatalf("BaseCommit=%s, esperado %s", loaded.BaseCommit, mainHead)
	}
	events := extEvents(t, f.cfg, f.run.ID)
	if extEventCount(events, "conflict.engine_resolved") != 1 {
		t.Fatalf("conflict.engine_resolved = %+v", events)
	}
}

func extRawRunJSON(t *testing.T, cfg *config.Config, runID string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestExternalSyncSchemaAndEventsContract(t *testing.T) {
	ctx := context.Background()
	t.Run("fast_forward_run_json_e_eventos", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-schema-ff", "manual")
		before := f.head()
		ext := f.externalCommit("external.txt", "external\n")
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		if _, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil); err != nil {
			t.Fatalf("absorb: %v", err)
		}
		raw := extRawRunJSON(t, f.cfg, f.run.ID)
		syncRaw, ok := raw["external_sync"].(map[string]any)
		if !ok {
			t.Fatalf("run.json sem external_sync: %+v", raw)
		}
		if syncRaw["status"] != "fast_forward" || syncRaw["strategy"] != "fast_forward" ||
			syncRaw["old_head"] != before || syncRaw["new_head"] != ext || syncRaw["remote_head"] != ext {
			t.Fatalf("external_sync no run.json = %+v", syncRaw)
		}
		if _, has := syncRaw["updated_at"]; !has {
			t.Fatalf("external_sync sem updated_at: %+v", syncRaw)
		}
		if v, ok := syncRaw["reason_code"]; ok && v != "" {
			t.Fatalf("reason_code deveria estar vazio/ausente: %+v", syncRaw)
		}
		if v, ok := syncRaw["reason"]; ok && v != "" {
			t.Fatalf("reason deveria estar vazio/ausente: %+v", syncRaw)
		}
		if v, ok := syncRaw["tests_invalidated"]; ok && v != false {
			t.Fatalf("tests_invalidated deveria ser false/ausente: %+v", syncRaw)
		}
		if v, ok := syncRaw["attempts"]; ok && v != float64(0) {
			t.Fatalf("attempts deveria ser 0/ausente em fast_forward: %+v", syncRaw)
		}
		if v, ok := syncRaw["conflict_files"]; ok {
			list, ok := v.([]any)
			if !ok || len(list) != 0 {
				t.Fatalf("conflict_files deveria ser vazio/ausente: %+v", syncRaw)
			}
		}
		files, ok := syncRaw["files"].([]any)
		if !ok || len(files) != 1 || files[0] != "external.txt" {
			t.Fatalf("files = %+v", syncRaw["files"])
		}
		events := extEvents(t, f.cfg, f.run.ID)
		for _, name := range []string{"external.sync.detected", "external.sync.fast_forward"} {
			list := extEventsNamed(events, name)
			if len(list) != 1 {
				t.Fatalf("%s = %+v", name, list)
			}
			extRequireFields(t, list[0], map[string]any{
				"provider": "github",
				"old_head": before,
				"new_head": ext,
				"strategy": "fast_forward",
			})
		}
		// Eventos não external.sync.* têm campos exatos.
		inv := extEventsNamed(events, "tests.invalidated")
		if len(inv) != 1 {
			t.Fatalf("tests.invalidated = %+v", inv)
		}
		extRequireFields(t, inv[0], map[string]any{
			"reason": "external_sync",
			"head":   ext,
			"files":  []string{"external.txt"},
		})
		cp := extEventsNamed(events, "review.checkpoints.invalidated")
		if len(cp) != 1 {
			t.Fatalf("review.checkpoints.invalidated = %+v", cp)
		}
		extRequireFields(t, cp[0], map[string]any{
			"files":   []string{"external.txt"},
			"removed": float64(0),
			"kept":    float64(0),
		})
	})

	t.Run("merged_transicao_remote_head_e_up_to_date", func(t *testing.T) {
		f, remote, expectedN := seedDivergentFailedExternalSync(t, "run-ext-schema-merged", MergeModeManual)
		rawFailed := extRawRunJSON(t, f.cfg, f.run.ID)
		syncFailed := rawFailed["external_sync"].(map[string]any)
		if syncFailed["status"] != "failed" || syncFailed["reason_code"] != "tests_failed" ||
			syncFailed["strategy"] != "merge" || syncFailed["new_head"] != expectedN ||
			syncFailed["remote_head"] != remote || syncFailed["tests_invalidated"] != true {
			t.Fatalf("external_sync failed no run.json = %+v", syncFailed)
		}
		if strings.TrimSpace(fmt.Sprint(syncFailed["reason"])) == "" {
			t.Fatalf("failed sem reason legível: %+v", syncFailed)
		}
		if v, ok := syncFailed["attempts"]; ok && v != float64(0) {
			t.Fatalf("failed não deveria ter attempts: %+v", syncFailed)
		}
		if v, ok := syncFailed["conflict_files"]; ok {
			list, ok := v.([]any)
			if !ok || len(list) != 0 {
				t.Fatalf("failed não deveria ter conflict_files: %+v", syncFailed)
			}
		}
		filesFailed, ok := syncFailed["files"].([]any)
		if !ok || len(filesFailed) != 1 || filesFailed[0] != "external.txt" {
			t.Fatalf("files failed = %+v", syncFailed["files"])
		}
		eventsFailed := extEvents(t, f.cfg, f.run.ID)
		testsFailed := extEventsNamed(eventsFailed, "external.sync.tests_failed")
		if len(testsFailed) != 1 {
			t.Fatalf("external.sync.tests_failed = %+v", testsFailed)
		}
		extRequireFields(t, testsFailed[0], map[string]any{
			"provider":    "github",
			"strategy":    "merge",
			"reason_code": "tests_failed",
			"files":       []string{"external.txt"},
		})
		if strings.TrimSpace(fmt.Sprint(testsFailed[0]["old_head"])) == "" ||
			testsFailed[0]["new_head"] != expectedN ||
			strings.TrimSpace(fmt.Sprint(testsFailed[0]["reason"])) == "" {
			t.Fatalf("tests_failed campos = %+v", testsFailed[0])
		}
		detected := extEventsNamed(eventsFailed, "external.sync.detected")
		if len(detected) == 0 {
			t.Fatal("detected ausente")
		}
		extRequireFields(t, detected[0], map[string]any{
			"provider": "github",
			"old_head": syncFailed["old_head"],
			"new_head": remote,
			"strategy": "merge",
		})
		merged := extEventsNamed(eventsFailed, "external.sync.merged")
		if len(merged) != 1 {
			t.Fatalf("external.sync.merged = %+v", merged)
		}
		extRequireFields(t, merged[0], map[string]any{
			"provider": "github",
			"old_head": syncFailed["old_head"],
			"new_head": expectedN,
			"strategy": "merge",
		})

		// Testes passam: publica N e transita RemoteHead R -> N; estado merged.
		f.cfg.Codebase.TestCommands = []string{"true"}
		loaded := f.reload()
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
		if _, err := f.p.absorbExternalHead(ctx, loaded, trace, externalSyncResume, nil); err != nil {
			t.Fatalf("absorb publicação: %v", err)
		}
		rawMerged := extRawRunJSON(t, f.cfg, f.run.ID)
		syncMerged := rawMerged["external_sync"].(map[string]any)
		if syncMerged["status"] != "merged" || syncMerged["strategy"] != "merge" ||
			syncMerged["new_head"] != expectedN || syncMerged["remote_head"] != expectedN ||
			syncMerged["old_head"] != syncFailed["old_head"] {
			t.Fatalf("external_sync merged no run.json = %+v", syncMerged)
		}
		if v, ok := syncMerged["reason_code"]; ok && v != "" {
			t.Fatalf("reason_code deveria limpar: %+v", syncMerged)
		}
		if v, ok := syncMerged["reason"]; ok && v != "" {
			t.Fatalf("reason deveria limpar: %+v", syncMerged)
		}
		if v, ok := syncMerged["tests_invalidated"]; ok && v != false {
			t.Fatalf("tests_invalidated deveria ser false/ausente: %+v", syncMerged)
		}
		if v, ok := syncMerged["attempts"]; ok && v != float64(0) {
			t.Fatalf("attempts deveria ser 0/ausente em merged: %+v", syncMerged)
		}
		if v, ok := syncMerged["conflict_files"]; ok {
			list, ok := v.([]any)
			if !ok || len(list) != 0 {
				t.Fatalf("conflict_files deveria ser vazio/ausente em merged: %+v", syncMerged)
			}
		}
		eventsMerged := extEvents(t, f.cfg, f.run.ID)
		pushed := extEventsNamed(eventsMerged, "ci.head.pushed")
		if len(pushed) != 1 {
			t.Fatalf("ci.head.pushed = %+v", pushed)
		}
		extRequireFields(t, pushed[0], map[string]any{"head": expectedN, "provider": "github"})
		if extEventCount(eventsMerged, "ci.head.external") != 0 {
			t.Fatalf("não deveria emitir ci.head.external: %+v", extEventsNamed(eventsMerged, "ci.head.external"))
		}
		// Nova passagem com classificação estável grava up_to_date sem reason.
		beforeEvents := len(eventsMerged)
		loaded = f.reload()
		trace = f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: loaded.ID, Name: "test"})
		if _, err := f.p.absorbExternalHead(ctx, loaded, trace, externalSyncResume, nil); err != nil {
			t.Fatalf("absorb up_to_date: %v", err)
		}
		rawUp := extRawRunJSON(t, f.cfg, f.run.ID)
		syncUp := rawUp["external_sync"].(map[string]any)
		if syncUp["status"] != "up_to_date" {
			t.Fatalf("external_sync up_to_date = %+v", syncUp)
		}
		if v, ok := syncUp["reason_code"]; ok && v != "" {
			t.Fatalf("up_to_date com reason_code: %+v", syncUp)
		}
		if v, ok := syncUp["reason"]; ok && v != "" {
			t.Fatalf("up_to_date com reason: %+v", syncUp)
		}
		if v, ok := syncUp["attempts"]; ok && v != float64(0) {
			t.Fatalf("attempts deveria ser 0/ausente em up_to_date: %+v", syncUp)
		}
		if v, ok := syncUp["conflict_files"]; ok {
			list, ok := v.([]any)
			if !ok || len(list) != 0 {
				t.Fatalf("conflict_files deveria ser vazio/ausente em up_to_date: %+v", syncUp)
			}
		}
		if syncUp["new_head"] != expectedN || syncUp["remote_head"] != expectedN {
			t.Fatalf("up_to_date deveria preservar heads absorvidos/publicados N=%s: %+v", expectedN, syncUp)
		}
		eventsUp := extEvents(t, f.cfg, loaded.ID)
		for _, event := range eventsUp[beforeEvents:] {
			if name, _ := event["name"].(string); strings.HasPrefix(name, "external.sync.") {
				t.Fatalf("up_to_date não pode emitir evento de absorção: %+v", event)
			}
		}
	})

	t.Run("paused_conflito_schema_e_evento", func(t *testing.T) {
		f := newExternalSyncFixture(t, "run-ext-schema-paused-conflict", "manual")
		remote := f.externalCommit("spec.md", "external\n")
		local := f.localCommit("spec.md", "local\n")
		trace := f.p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test"})
		_, err := f.p.absorbExternalHead(ctx, f.run, trace, externalSyncResume, nil)
		if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "protected_conflict") {
			t.Fatalf("absorb conflito protegido err = %v", err)
		}
		raw := extRawRunJSON(t, f.cfg, f.run.ID)
		syncRaw, ok := raw["external_sync"].(map[string]any)
		if !ok {
			t.Fatalf("run.json sem external_sync: %+v", raw)
		}
		if syncRaw["status"] != "paused" || syncRaw["strategy"] != "merge" ||
			syncRaw["reason_code"] != "protected_conflict" ||
			syncRaw["old_head"] != local || syncRaw["new_head"] != remote || syncRaw["remote_head"] != remote {
			t.Fatalf("external_sync paused conflito no run.json = %+v", syncRaw)
		}
		if strings.TrimSpace(fmt.Sprint(syncRaw["reason"])) == "" {
			t.Fatalf("paused conflito sem reason legível: %+v", syncRaw)
		}
		if syncRaw["attempts"] != float64(1) {
			t.Fatalf("attempts no run.json = %#v, esperado 1: %+v", syncRaw["attempts"], syncRaw)
		}
		conflictFiles, ok := syncRaw["conflict_files"].([]any)
		if !ok || len(conflictFiles) != 1 || conflictFiles[0] != "spec.md" {
			t.Fatalf("conflict_files no run.json = %+v, esperado [spec.md]", syncRaw["conflict_files"])
		}
		if v, ok := syncRaw["tests_invalidated"]; ok && v != false {
			t.Fatalf("tests_invalidated deveria ser false/ausente em paused: %+v", syncRaw)
		}
		events := extEvents(t, f.cfg, f.run.ID)
		paused := extEventsNamed(events, "external.sync.paused")
		if len(paused) != 1 {
			t.Fatalf("external.sync.paused = %+v", paused)
		}
		extRequireFields(t, paused[0], map[string]any{
			"provider":    "github",
			"old_head":    local,
			"new_head":    remote,
			"strategy":    "merge",
			"reason_code": "protected_conflict",
			"attempts":    float64(1),
		})
		extRequireNonEmptyString(t, paused[0], "reason")
	})
}
