package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func aiwRepo(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module github.com/donwellus/aiw\n\ngo 1.23\n")
	path := filepath.Join(root, ".aiw", "config.yaml")
	writeFile(t, path, "defaults:\n  engine: fake\n")
	return &config.Config{Root: root, Path: path}, path
}

func nonRepo(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	writeFile(t, path, "defaults:\n  engine: fake\n")
	return &config.Config{Root: root, Path: path}, path
}

func fakeGit(refs map[string]string, counts map[string]int, log *[]string) Runner {
	return func(ctx context.Context, dir string, args ...string) (string, error) {
		if log != nil {
			*log = append(*log, strings.Join(args, " "))
		}
		if len(args) == 0 {
			return "", errors.New("sem argumentos")
		}
		switch args[0] {
		case "fetch":
			return "", nil
		case "rev-parse":
			if len(args) >= 3 {
				if value, ok := refs[args[2]]; ok {
					return value, nil
				}
			}
			return "", errors.New("ref ausente")
		case "rev-list":
			if len(args) >= 3 {
				if value, ok := counts[args[2]]; ok {
					return strconv.Itoa(value), nil
				}
			}
			return "", errors.New("range ausente")
		default:
			return "", errors.New("comando não suportado")
		}
	}
}

func boolValue(t *testing.T, value *bool) bool {
	t.Helper()
	if value == nil {
		t.Fatalf("valor booleano nil")
	}
	return *value
}

func TestUpdateAvailable(t *testing.T) {
	cfg, path := aiwRepo(t)
	diskHash, err := config.FileHash(path)
	if err != nil {
		t.Fatal(err)
	}
	binary := strings.Repeat("a", 40)
	reference := strings.Repeat("b", 40)
	var log []string
	runner := fakeGit(
		map[string]string{"origin/main": reference, "refs/heads/main": reference},
		map[string]int{binary + ".." + reference: 1, reference + ".." + binary: 0},
		&log,
	)
	status := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Version: "dev (" + binary[:7] + ")", Commit: binary, ConfigHash: diskHash},
		DaemonActive:  true,
		BinaryVersion: binary[:7] + "-dirty",
		BinaryCommit:  binary,
		Runner:        runner,
	})
	if !boolValue(t, status.AIWUpdateAvailable) || status.AIWUpdateState != "available" {
		t.Fatalf("update esperado available: %+v", status)
	}
	if !boolValue(t, status.NeedsBuild) || status.NeedsBuildState != "needed" {
		t.Fatalf("needs_build esperado needed: %+v", status)
	}
	if boolValue(t, status.NeedsRestart) {
		t.Fatalf("needs_restart não deveria ser true: %+v", status)
	}
	for _, call := range log {
		command := strings.Fields(call)[0]
		switch command {
		case "fetch", "rev-parse", "rev-list":
		default:
			t.Fatalf("comando inesperado no runner: %q", call)
		}
		if strings.Contains(call, "build") || strings.Contains(call, "install") || strings.Contains(call, "pull") {
			t.Fatalf("runner executou ação proibida: %q", call)
		}
	}

	t.Run("current", func(t *testing.T) {
		var currentLog []string
		runner := fakeGit(
			map[string]string{"origin/main": binary, "refs/heads/main": binary},
			map[string]int{binary + ".." + binary: 0},
			&currentLog,
		)
		status := Probe(context.Background(), Input{
			Config:        cfg,
			Daemon:        control.DaemonInfo{Commit: binary, ConfigHash: diskHash},
			DaemonActive:  true,
			BinaryVersion: binary[:7],
			BinaryCommit:  binary,
			Runner:        runner,
		})
		if status.AIWUpdateAvailable == nil || *status.AIWUpdateAvailable {
			t.Fatalf("update esperado current: %+v", status)
		}
		if status.NeedsBuild == nil || *status.NeedsBuild {
			t.Fatalf("needs_build esperado false: %+v", status)
		}
	})
}

func TestOriginMainAdvanced(t *testing.T) {
	cfg, path := aiwRepo(t)
	diskHash, _ := config.FileHash(path)
	reference := strings.Repeat("b", 40)
	localMain := strings.Repeat("c", 40)
	runner := fakeGit(
		map[string]string{"origin/main": reference, "refs/heads/main": localMain},
		map[string]int{localMain + ".." + reference: 1, reference + ".." + localMain: 0, reference + ".." + reference: 0},
		nil,
	)
	status := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Commit: reference, ConfigHash: diskHash},
		DaemonActive:  true,
		BinaryVersion: reference[:7],
		BinaryCommit:  reference,
		Runner:        runner,
	})
	if !boolValue(t, status.OriginMainAdvanced) || status.OriginMainState != "advanced" {
		t.Fatalf("origin_main_advanced esperado true: %+v", status)
	}
	if boolValue(t, status.NeedsBuild) {
		t.Fatalf("avanço da main do projeto não pode ativar needs_build: %+v", status)
	}
	if boolValue(t, status.NeedsRestart) {
		t.Fatalf("avanço da main do projeto não pode ativar needs_restart: %+v", status)
	}
	if strings.Contains(strings.ToLower(status.OriginMainReason), "pull") {
		t.Fatalf("reason não pode recomendar pull: %q", status.OriginMainReason)
	}
}

func TestConfigChanged(t *testing.T) {
	cfg, path := nonRepo(t)
	diskHash, _ := config.FileHash(path)
	runner := fakeGit(nil, nil, nil)
	binary := strings.Repeat("a", 40)

	different := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Commit: binary, ConfigHash: strings.Repeat("0", 64)},
		DaemonActive:  true,
		BinaryVersion: binary[:7],
		BinaryCommit:  binary,
		Runner:        runner,
	})
	if !boolValue(t, different.ConfigChanged) || different.ConfigState != "changed" {
		t.Fatalf("config_changed esperado true: %+v", different)
	}
	if !boolValue(t, different.NeedsRestart) {
		t.Fatalf("config divergente deve exigir restart: %+v", different)
	}

	same := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Commit: binary, ConfigHash: diskHash},
		DaemonActive:  true,
		BinaryVersion: binary[:7],
		BinaryCommit:  binary,
		Runner:        runner,
	})
	if same.ConfigChanged == nil || *same.ConfigChanged {
		t.Fatalf("config_changed esperado false: %+v", same)
	}

	oldDaemon := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Commit: binary},
		DaemonActive:  true,
		BinaryVersion: binary[:7],
		BinaryCommit:  binary,
		Runner:        runner,
	})
	if oldDaemon.ConfigChanged != nil || oldDaemon.ConfigState != "unknown" {
		t.Fatalf("daemon sem config_hash deve ser unknown: %+v", oldDaemon)
	}
	if oldDaemon.NeedsRestart != nil && *oldDaemon.NeedsRestart {
		t.Fatalf("daemon antigo sem hash não deve marcar restart true: %+v", oldDaemon)
	}
}

func TestDaemonOutdated(t *testing.T) {
	cfg, _ := nonRepo(t)
	binary := strings.Repeat("a", 40)
	daemonCommit := strings.Repeat("d", 40)
	runner := fakeGit(nil, nil, nil)
	status := Probe(context.Background(), Input{
		Config:        cfg,
		Daemon:        control.DaemonInfo{Commit: daemonCommit},
		DaemonActive:  true,
		BinaryVersion: binary[:7],
		BinaryCommit:  binary,
		Runner:        runner,
	})
	if !boolValue(t, status.DaemonOutdated) || status.DaemonOutdatedState != "outdated" {
		t.Fatalf("daemon_outdated esperado true: %+v", status)
	}
	if !boolValue(t, status.NeedsRestart) {
		t.Fatalf("daemon velho deve exigir restart: %+v", status)
	}
	if status.NeedsBuild != nil && *status.NeedsBuild {
		t.Fatalf("daemon velho não pode ativar needs_build: %+v", status)
	}
}

func TestFetchUnavailable(t *testing.T) {
	cfg, _ := aiwRepo(t)
	failing := func(ctx context.Context, dir string, args ...string) (string, error) {
		return "", errors.New("rede indisponível")
	}
	status := Probe(context.Background(), Input{
		Config:        cfg,
		DaemonActive:  false,
		BinaryVersion: "dev",
		BinaryCommit:  strings.Repeat("a", 40),
		Runner:        failing,
	})
	if status.AIWUpdateState != "unknown" || status.AIWUpdateReason == "" {
		t.Fatalf("update desconhecido esperado: %+v", status)
	}
	if status.OriginMainState != "unknown" || status.OriginMainReason == "" {
		t.Fatalf("origin_main desconhecido esperado: %+v", status)
	}
	if status.FetchState != "failed" {
		t.Fatalf("fetch_state = %q", status.FetchState)
	}
}

func TestFetchFailedUsesLocalRef(t *testing.T) {
	cfg, _ := aiwRepo(t)
	reference := strings.Repeat("b", 40)
	runner := func(ctx context.Context, dir string, args ...string) (string, error) {
		switch args[0] {
		case "fetch":
			return "", errors.New("rede indisponível")
		case "rev-parse":
			if args[len(args)-1] == "origin/main" {
				return reference, nil
			}
			return "", errors.New("ref ausente")
		default:
			return "", errors.New("comando inesperado")
		}
	}
	status := Probe(context.Background(), Input{
		Config:        cfg,
		DaemonActive:  false,
		BinaryVersion: "dev",
		BinaryCommit:  strings.Repeat("a", 40),
		Runner:        runner,
	})
	if status.ReferenceCommit != reference {
		t.Fatalf("reference_commit = %q", status.ReferenceCommit)
	}
	if status.AIWUpdateState != "unknown" {
		t.Fatalf("fetch falho deve forçar unknown: %+v", status)
	}
	if !strings.Contains(status.AIWUpdateReason, "fetch falhou") {
		t.Fatalf("reason = %q", status.AIWUpdateReason)
	}
}

func TestNormalization(t *testing.T) {
	if !sameCommit("4af647d", "4af647d") {
		t.Fatal("mesma abreviação deveria bater")
	}
	left, _ := BinaryIdentity("4af647d-dirty")
	right, _ := BinaryIdentity("dev (4af647d)")
	if left != right || left != "4af647d" {
		t.Fatalf("identidades abreviadas = %q, %q", left, right)
	}
	if different, known, _ := identitiesDiffer(left, right, "4af647d-dirty", "dev (4af647d)"); !known || different {
		t.Fatal("abreviações iguais deveriam ser current")
	}
	full := strings.Repeat("a", 40)
	if different, known, _ := identitiesDiffer(full, "aaaaaaa", "", ""); !known || different {
		t.Fatal("prefixo abreviado compatível deveria ser igual")
	}
	if different, known, _ := identitiesDiffer("", "", "foo", "bar"); !known || !different {
		t.Fatal("versões sem hex diferentes deveriam ser known/outdated")
	}
	if different, known, _ := identitiesDiffer("", "", "v1.0.0", "1.0.0"); !known || different {
		t.Fatal("versões normalizadas iguais deveriam ser current")
	}
}

func TestAiwUpdateNeverFallsBackToVersion(t *testing.T) {
	cfg, _ := aiwRepo(t)
	runner := func(ctx context.Context, dir string, args ...string) (string, error) {
		switch args[0] {
		case "fetch":
			return "", nil
		case "rev-parse":
			return "", errors.New("origin/main ausente")
		default:
			return "", errors.New("comando inesperado")
		}
	}
	status := Probe(context.Background(), Input{
		Config:        cfg,
		DaemonActive:  false,
		BinaryVersion: "v1.2.3",
		BinaryCommit:  strings.Repeat("a", 40),
		Runner:        runner,
	})
	if status.AIWUpdateState != "unknown" {
		t.Fatalf("sem referência deve ser unknown, nunca current: %+v", status)
	}
}

func TestDaemonInactiveStaleRecord(t *testing.T) {
	cfg, _ := nonRepo(t)
	status := Probe(context.Background(), Input{
		Config:       cfg,
		Daemon:       control.DaemonInfo{PID: 1234, Commit: strings.Repeat("d", 40), ConfigHash: strings.Repeat("0", 64)},
		DaemonActive: false,
		Runner:       fakeGit(nil, nil, nil),
	})
	if status.ConfigChanged != nil || status.ConfigState != "unknown" {
		t.Fatalf("registro stale não pode gerar config_changed: %+v", status)
	}
	if status.DaemonOutdated != nil || status.DaemonOutdatedState != "unknown" {
		t.Fatalf("registro stale não pode gerar daemon_outdated: %+v", status)
	}
	if status.NeedsRestart != nil && *status.NeedsRestart {
		t.Fatalf("registro stale não pode exigir restart: %+v", status)
	}
}

func TestProbeNeverErrors(t *testing.T) {
	status := Probe(context.Background(), Input{})
	if status.FetchState == "" || status.AIWUpdateState == "" || status.ConfigState == "" {
		t.Fatalf("estados vazios: %+v", status)
	}
}
