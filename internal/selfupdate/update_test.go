package selfupdate

import (
	"context"
	"encoding/json"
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

func createDiskBinary(t *testing.T, root string) string {
	t.Helper()
	return writeDiskBinaryAt(t, filepath.Join(root, "bin", "aiw"))
}

func writeDiskBinaryAt(t *testing.T, path string) string {
	t.Helper()
	writeFile(t, path, "#!/bin/sh\necho dev\n")
	return path
}

func absPath(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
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

func fakeBinary(output string, err error, log *[]string) BinaryRunner {
	return func(ctx context.Context, dir, binary string, args ...string) (string, error) {
		if log != nil {
			*log = append(*log, binary+" "+strings.Join(args, " "))
		}
		return output, err
	}
}

func fakeBinaryByPath(outputs map[string]string) BinaryRunner {
	return func(ctx context.Context, dir, binary string, args ...string) (string, error) {
		if output, ok := outputs[binary]; ok {
			return output, nil
		}
		return "", errors.New("binário não mapeado: " + binary)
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
	diskBinary := createDiskBinary(t, cfg.Root)
	binary := strings.Repeat("a", 40)
	reference := strings.Repeat("b", 40)
	var gitLog, binaryLog []string
	runner := fakeGit(
		map[string]string{"origin/main": reference, "refs/heads/main": reference},
		map[string]int{binary + ".." + reference: 1, reference + ".." + binary: 0},
		&gitLog,
	)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Version: "dev (" + binary[:7] + ")", Commit: binary, ConfigHash: diskHash},
		DaemonActive:       true,
		CoordinatorVersion: binary[:7] + "-dirty",
		CoordinatorCommit:  binary,
		DiskBinary:         diskBinary,
		BinaryRunner:       fakeBinary("dev ("+binary+")", nil, &binaryLog),
		Runner:             runner,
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
	for _, call := range gitLog {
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
	for _, call := range binaryLog {
		fields := strings.Fields(call)
		if len(fields) != 2 || fields[1] != "version" {
			t.Fatalf("BinaryRunner deveria executar apenas version: %q", call)
		}
		for _, forbidden := range []string{"build", "install", "pull", "restart", "-m"} {
			if strings.Contains(call, forbidden) {
				t.Fatalf("BinaryRunner executou ação proibida: %q", call)
			}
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
			Config:             cfg,
			Daemon:             control.DaemonInfo{Commit: binary, ConfigHash: diskHash},
			DaemonActive:       true,
			CoordinatorVersion: binary[:7],
			CoordinatorCommit:  binary,
			DiskBinary:         diskBinary,
			BinaryRunner:       fakeBinary("dev ("+binary+")", nil, nil),
			Runner:             runner,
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
	createDiskBinary(t, cfg.Root)
	runner := fakeGit(
		map[string]string{"origin/main": reference, "refs/heads/main": localMain},
		map[string]int{localMain + ".." + reference: 1, reference + ".." + localMain: 0, reference + ".." + reference: 0},
		nil,
	)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: reference, ConfigHash: diskHash},
		DaemonActive:       true,
		CoordinatorVersion: reference[:7],
		CoordinatorCommit:  reference,
		BinaryRunner:       fakeBinary("dev ("+reference+")", nil, nil),
		Runner:             runner,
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
	createDiskBinary(t, cfg.Root)
	binaryRunner := fakeBinary("dev ("+binary+")", nil, nil)

	different := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: binary, ConfigHash: strings.Repeat("0", 64)},
		DaemonActive:       true,
		CoordinatorVersion: binary[:7],
		CoordinatorCommit:  binary,
		BinaryRunner:       binaryRunner,
		Runner:             runner,
	})
	if !boolValue(t, different.ConfigChanged) || different.ConfigState != "changed" {
		t.Fatalf("config_changed esperado true: %+v", different)
	}
	if !boolValue(t, different.NeedsRestart) {
		t.Fatalf("config divergente deve exigir restart: %+v", different)
	}

	same := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: binary, ConfigHash: diskHash},
		DaemonActive:       true,
		CoordinatorVersion: binary[:7],
		CoordinatorCommit:  binary,
		BinaryRunner:       binaryRunner,
		Runner:             runner,
	})
	if same.ConfigChanged == nil || *same.ConfigChanged {
		t.Fatalf("config_changed esperado false: %+v", same)
	}

	oldDaemon := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: binary},
		DaemonActive:       true,
		CoordinatorVersion: binary[:7],
		CoordinatorCommit:  binary,
		BinaryRunner:       binaryRunner,
		Runner:             runner,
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
	createDiskBinary(t, cfg.Root)
	binary := strings.Repeat("a", 40)
	daemonCommit := strings.Repeat("d", 40)
	runner := fakeGit(nil, nil, nil)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: daemonCommit},
		DaemonActive:       true,
		CoordinatorVersion: binary[:7],
		CoordinatorCommit:  binary,
		BinaryRunner:       fakeBinary("dev ("+binary+")", nil, nil),
		Runner:             runner,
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
	createDiskBinary(t, cfg.Root)
	binary := strings.Repeat("a", 40)
	failing := func(ctx context.Context, dir string, args ...string) (string, error) {
		return "", errors.New("rede indisponível")
	}
	status := Probe(context.Background(), Input{
		Config:             cfg,
		DaemonActive:       false,
		CoordinatorVersion: "dev",
		CoordinatorCommit:  binary,
		BinaryRunner:       fakeBinary("dev ("+binary+")", nil, nil),
		Runner:             failing,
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
	createDiskBinary(t, cfg.Root)
	reference := strings.Repeat("b", 40)
	binary := strings.Repeat("a", 40)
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
		Config:             cfg,
		DaemonActive:       false,
		CoordinatorVersion: "dev",
		CoordinatorCommit:  binary,
		BinaryRunner:       fakeBinary("dev ("+binary+")", nil, nil),
		Runner:             runner,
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
	createDiskBinary(t, cfg.Root)
	binary := strings.Repeat("a", 40)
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
		Config:             cfg,
		DaemonActive:       false,
		CoordinatorVersion: "v1.2.3",
		CoordinatorCommit:  binary,
		BinaryRunner:       fakeBinary("dev ("+binary+")", nil, nil),
		Runner:             runner,
	})
	if status.AIWUpdateState != "unknown" {
		t.Fatalf("sem referência deve ser unknown, nunca current: %+v", status)
	}
}

func TestDaemonInactiveStaleRecord(t *testing.T) {
	cfg, _ := nonRepo(t)
	createDiskBinary(t, cfg.Root)
	binary := strings.Repeat("a", 40)
	status := Probe(context.Background(), Input{
		Config:            cfg,
		Daemon:            control.DaemonInfo{PID: 1234, Commit: strings.Repeat("d", 40), ConfigHash: strings.Repeat("0", 64)},
		DaemonActive:      false,
		CoordinatorCommit: binary,
		BinaryRunner:      fakeBinary("dev ("+binary+")", nil, nil),
		Runner:            fakeGit(nil, nil, nil),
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
	if status.DaemonState != stateInactive {
		t.Fatalf("daemon inativo deve ter state=inactive: %+v", status)
	}
}

func TestProbeNeverErrors(t *testing.T) {
	status := Probe(context.Background(), Input{})
	if status.FetchState == "" || status.AIWUpdateState == "" || status.ConfigState == "" {
		t.Fatalf("estados vazios: %+v", status)
	}
	if status.CoordinatorState == "" || status.BinaryDiskState == "" || status.DaemonState == "" {
		t.Fatalf("estados de identidade vazios: %+v", status)
	}
}

func TestStatusSerializesThreeIdentities(t *testing.T) {
	cfg, _ := aiwRepo(t)
	createDiskBinary(t, cfg.Root)
	diskCommit := strings.Repeat("a", 40)
	coordCommit := strings.Repeat("c", 40)
	daemonCommit := strings.Repeat("d", 40)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Version: "dev (" + daemonCommit[:7] + ")", Commit: daemonCommit},
		DaemonActive:       true,
		CoordinatorVersion: "dev (" + coordCommit[:7] + ")",
		CoordinatorCommit:  coordCommit,
		BinaryRunner:       fakeBinary("dev ("+diskCommit+")", nil, nil),
		Runner:             fakeGit(nil, nil, nil),
	})
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"coordinator_version", "coordinator_commit", "coordinator_state",
		"binary_disk_version", "binary_disk_commit", "binary_disk_path", "binary_disk_state",
		"daemon_version", "daemon_commit", "daemon_state",
		"coordinator_outdated", "coordinator_outdated_state",
	} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("chave %q ausente no JSON: %s", key, data)
		}
	}
	if decoded["binary_version"] != decoded["coordinator_version"] {
		t.Fatalf("binary_version != coordinator_version: %s", data)
	}
	if decoded["binary_commit"] != decoded["coordinator_commit"] {
		t.Fatalf("binary_commit != coordinator_commit: %s", data)
	}
	if status.CoordinatorState != stateResolved || status.BinaryDiskState != stateResolved || status.DaemonState != stateResolved {
		t.Fatalf("estados deveriam ser resolved: %+v", status)
	}
}

func TestNeedsBuildUsesDiskBinary(t *testing.T) {
	old := strings.Repeat("a", 40)
	newCommit := strings.Repeat("b", 40)

	t.Run("disk-current", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		runner := fakeGit(
			map[string]string{"origin/main": newCommit},
			map[string]int{newCommit + ".." + newCommit: 0},
			nil,
		)
		status := Probe(context.Background(), Input{
			Config:             cfg,
			DaemonActive:       false,
			CoordinatorVersion: old[:7],
			CoordinatorCommit:  old,
			BinaryRunner:       fakeBinary("dev ("+newCommit+")", nil, nil),
			Runner:             runner,
		})
		if status.NeedsBuild == nil || *status.NeedsBuild {
			t.Fatalf("needs_build deveria ser false com disco == origin/main: %+v", status)
		}
	})

	t.Run("disk-behind", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		runner := fakeGit(
			map[string]string{"origin/main": newCommit},
			map[string]int{old + ".." + newCommit: 1, newCommit + ".." + old: 0},
			nil,
		)
		status := Probe(context.Background(), Input{
			Config:             cfg,
			DaemonActive:       false,
			CoordinatorVersion: newCommit[:7],
			CoordinatorCommit:  newCommit,
			BinaryRunner:       fakeBinary("dev ("+old+")", nil, nil),
			Runner:             runner,
		})
		if !boolValue(t, status.NeedsBuild) {
			t.Fatalf("needs_build deveria ser true com disco atrás de origin/main: %+v", status)
		}
	})
}

func TestDaemonOutdatedUsesDiskBinary(t *testing.T) {
	cfg, _ := nonRepo(t)
	createDiskBinary(t, cfg.Root)
	disk := strings.Repeat("a", 40)
	coordinator := strings.Repeat("b", 40)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: disk},
		DaemonActive:       true,
		CoordinatorVersion: coordinator[:7],
		CoordinatorCommit:  coordinator,
		BinaryRunner:       fakeBinary("dev ("+disk+")", nil, nil),
		Runner:             fakeGit(nil, nil, nil),
	})
	if status.DaemonOutdated == nil || *status.DaemonOutdated {
		t.Fatalf("daemon_outdated deveria comparar daemon com disco (iguais): %+v", status)
	}
	if !boolValue(t, status.CoordinatorOutdated) {
		t.Fatalf("coordinator_outdated deveria ser true (coordinator != disco): %+v", status)
	}
}

func TestCoordinatorOutdatedUsesDiskBinary(t *testing.T) {
	cfg, _ := nonRepo(t)
	createDiskBinary(t, cfg.Root)
	disk := strings.Repeat("a", 40)
	coordinator := strings.Repeat("b", 40)
	status := Probe(context.Background(), Input{
		Config:             cfg,
		Daemon:             control.DaemonInfo{Commit: coordinator},
		DaemonActive:       true,
		CoordinatorVersion: coordinator[:7],
		CoordinatorCommit:  coordinator,
		BinaryRunner:       fakeBinary("dev ("+disk+")", nil, nil),
		Runner:             fakeGit(nil, nil, nil),
	})
	if !boolValue(t, status.CoordinatorOutdated) {
		t.Fatalf("coordinator_outdated deveria ser true (coordinator != disco): %+v", status)
	}
}

func TestUpdateScenarios(t *testing.T) {
	old := strings.Repeat("a", 40)
	newCommit := strings.Repeat("b", 40)

	cases := []struct {
		name               string
		disk               string
		coordinator        string
		daemon             string
		origin             string
		counts             map[string]int
		wantNeedsBuild     bool
		wantUpdate         bool
		wantCoordinatorOut bool
		wantDaemonOut      bool
		wantNeedsRestart   bool
	}{
		{
			name:           "all-old",
			disk:           old,
			coordinator:    old,
			daemon:         old,
			origin:         newCommit,
			counts:         map[string]int{old + ".." + newCommit: 1, newCommit + ".." + old: 0},
			wantNeedsBuild: true,
			wantUpdate:     true,
		},
		{
			name:               "disk-daemon-new-coordinator-old",
			disk:               newCommit,
			coordinator:        old,
			daemon:             newCommit,
			origin:             newCommit,
			counts:             map[string]int{newCommit + ".." + newCommit: 0},
			wantCoordinatorOut: true,
		},
		{
			name:             "disk-coordinator-new-daemon-old",
			disk:             newCommit,
			coordinator:      newCommit,
			daemon:           old,
			origin:           newCommit,
			counts:           map[string]int{newCommit + ".." + newCommit: 0},
			wantDaemonOut:    true,
			wantNeedsRestart: true,
		},
		{
			name:        "origin-ahead-disk-current",
			disk:        newCommit,
			coordinator: newCommit,
			daemon:      newCommit,
			origin:      newCommit,
			counts:      map[string]int{newCommit + ".." + newCommit: 0},
		},
		{
			name:           "origin-ahead-disk-behind",
			disk:           old,
			coordinator:    old,
			daemon:         old,
			origin:         newCommit,
			counts:         map[string]int{old + ".." + newCommit: 1, newCommit + ".." + old: 0},
			wantNeedsBuild: true,
			wantUpdate:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path := aiwRepo(t)
			diskHash, _ := config.FileHash(path)
			createDiskBinary(t, cfg.Root)
			runner := fakeGit(
				map[string]string{"origin/main": tc.origin, "refs/heads/main": tc.origin},
				tc.counts,
				nil,
			)
			status := Probe(context.Background(), Input{
				Config:             cfg,
				Daemon:             control.DaemonInfo{Version: "dev (" + tc.daemon[:7] + ")", Commit: tc.daemon, ConfigHash: diskHash},
				DaemonActive:       true,
				CoordinatorVersion: "dev (" + tc.coordinator[:7] + ")",
				CoordinatorCommit:  tc.coordinator,
				BinaryRunner:       fakeBinary("dev ("+tc.disk+")", nil, nil),
				Runner:             runner,
			})
			if got := boolValue(t, status.NeedsBuild); got != tc.wantNeedsBuild {
				t.Fatalf("needs_build = %v, esperado %v: %+v", got, tc.wantNeedsBuild, status)
			}
			if got := boolValue(t, status.AIWUpdateAvailable); got != tc.wantUpdate {
				t.Fatalf("aiw_update_available = %v, esperado %v: %+v", got, tc.wantUpdate, status)
			}
			if got := boolValue(t, status.CoordinatorOutdated); got != tc.wantCoordinatorOut {
				t.Fatalf("coordinator_outdated = %v, esperado %v: %+v", got, tc.wantCoordinatorOut, status)
			}
			if got := boolValue(t, status.DaemonOutdated); got != tc.wantDaemonOut {
				t.Fatalf("daemon_outdated = %v, esperado %v: %+v", got, tc.wantDaemonOut, status)
			}
			if got := boolValue(t, status.NeedsRestart); got != tc.wantNeedsRestart {
				t.Fatalf("needs_restart = %v, esperado %v: %+v", got, tc.wantNeedsRestart, status)
			}
		})
	}
}

func TestDiskIdentityUnknown(t *testing.T) {
	sha := strings.Repeat("a", 40)

	assertUnknown := func(t *testing.T, status Status) {
		t.Helper()
		if status.BinaryDiskState != stateUnknown || status.BinaryDiskReason == "" {
			t.Fatalf("binary_disk deveria ser unknown com motivo: %+v", status)
		}
		if status.NeedsBuild != nil || status.AIWUpdateAvailable != nil {
			t.Fatalf("needs_build/aiw_update_available deveriam ser nil: %+v", status)
		}
		if status.DaemonOutdated != nil || status.CoordinatorOutdated != nil {
			t.Fatalf("daemon_outdated/coordinator_outdated deveriam ser nil: %+v", status)
		}
		if status.NeedsRestart != nil && *status.NeedsRestart {
			t.Fatalf("needs_restart não pode ser true por disco unknown: %+v", status)
		}
	}

	t.Run("missing", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		status := Probe(context.Background(), Input{
			Config:            cfg,
			CoordinatorCommit: sha,
			Runner:            fakeGit(nil, nil, nil),
		})
		assertUnknown(t, status)
		if !strings.Contains(status.BinaryDiskReason, "ausente") {
			t.Fatalf("motivo deveria citar ausência: %q", status.BinaryDiskReason)
		}
	})

	t.Run("exec-error", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		status := Probe(context.Background(), Input{
			Config:            cfg,
			CoordinatorCommit: sha,
			BinaryRunner:      fakeBinary("", errors.New("boom"), nil),
			Runner:            fakeGit(nil, nil, nil),
		})
		assertUnknown(t, status)
	})

	t.Run("exec-timeout", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		status := Probe(context.Background(), Input{
			Config:            cfg,
			CoordinatorCommit: sha,
			BinaryRunner:      fakeBinary("", context.DeadlineExceeded, nil),
			Runner:            fakeGit(nil, nil, nil),
		})
		assertUnknown(t, status)
		if !strings.Contains(status.BinaryDiskReason, "timeout") {
			t.Fatalf("motivo deveria citar timeout: %q", status.BinaryDiskReason)
		}
	})

	t.Run("no-commit-token", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		status := Probe(context.Background(), Input{
			Config:            cfg,
			CoordinatorCommit: sha,
			BinaryRunner:      fakeBinary("dev", nil, nil),
			Runner:            fakeGit(nil, nil, nil),
		})
		assertUnknown(t, status)
		if status.BinaryDiskVersion != "dev" {
			t.Fatalf("versão parcial deveria ser preservada: %q", status.BinaryDiskVersion)
		}
	})

	t.Run("abbrev-not-expandable", func(t *testing.T) {
		cfg, _ := aiwRepo(t)
		createDiskBinary(t, cfg.Root)
		status := Probe(context.Background(), Input{
			Config:            cfg,
			CoordinatorCommit: sha,
			BinaryRunner:      fakeBinary("dev (abc1234)", nil, nil),
			Runner:            fakeGit(nil, nil, nil),
		})
		assertUnknown(t, status)
		if status.BinaryDiskVersion != "dev (abc1234)" {
			t.Fatalf("versão parcial deveria ser preservada: %q", status.BinaryDiskVersion)
		}
	})
}

func TestDiskIdentityExpandsAbbreviatedCommit(t *testing.T) {
	sha := strings.Repeat("b", 40)
	cfg, _ := aiwRepo(t)
	createDiskBinary(t, cfg.Root)

	status := Probe(context.Background(), Input{
		Config:            cfg,
		CoordinatorCommit: sha,
		BinaryRunner:      fakeBinary("dev (abc1234)", nil, nil),
		Runner:            fakeGit(map[string]string{"abc1234": sha, "origin/main": sha}, nil, nil),
	})

	if status.BinaryDiskState != stateResolved {
		t.Fatalf("abreviação expansível deveria resolver o disco: %+v", status)
	}
	if status.BinaryDiskCommit != sha {
		t.Fatalf("commit abreviado deveria expandir para %q, veio %q", sha, status.BinaryDiskCommit)
	}
	if status.BinaryDiskVersion != "dev (abc1234)" {
		t.Fatalf("versão do disco deveria ser preservada: %q", status.BinaryDiskVersion)
	}
}

func TestDiskBinaryPathFallback(t *testing.T) {
	sha := strings.Repeat("a", 40)

	newCase := func(t *testing.T) (cfg *config.Config, checkout string) {
		t.Helper()
		root := t.TempDir()
		cfg = &config.Config{Root: root}
		checkout = t.TempDir()
		return cfg, checkout
	}

	run := func(t *testing.T, cfg *config.Config, checkout string, daemonBinary string, diskBinary string, outputs map[string]string) Status {
		t.Helper()
		return Probe(context.Background(), Input{
			Config:            cfg,
			Daemon:            control.DaemonInfo{Binary: daemonBinary, Version: "dev", Commit: sha},
			DaemonActive:      false,
			CoordinatorCommit: sha,
			DiskBinary:        diskBinary,
			AIWRepo:           checkout,
			BinaryRunner:      fakeBinaryByPath(outputs),
			Runner:            fakeGit(nil, nil, nil),
		})
	}

	t.Run("disk-binary-wins", func(t *testing.T) {
		cfg, checkout := newCase(t)
		disk := writeDiskBinaryAt(t, filepath.Join(t.TempDir(), "custom-aiw"))
		daemon := writeDiskBinaryAt(t, filepath.Join(t.TempDir(), "daemon-aiw"))
		checkoutBin := writeDiskBinaryAt(t, filepath.Join(checkout, "bin", "aiw"))
		rootBin := writeDiskBinaryAt(t, filepath.Join(cfg.Root, "bin", "aiw"))
		outputs := map[string]string{
			absPath(t, disk):        sha,
			absPath(t, daemon):      sha,
			absPath(t, checkoutBin): sha,
			absPath(t, rootBin):     sha,
		}
		status := run(t, cfg, checkout, daemon, disk, outputs)
		if status.BinaryDiskPath != absPath(t, disk) || status.BinaryDiskState != stateResolved {
			t.Fatalf("DiskBinary deveria vencer: %+v", status)
		}
	})

	t.Run("daemon-binary-wins-over-checkout", func(t *testing.T) {
		cfg, checkout := newCase(t)
		daemon := writeDiskBinaryAt(t, filepath.Join(t.TempDir(), "daemon-aiw"))
		checkoutBin := writeDiskBinaryAt(t, filepath.Join(checkout, "bin", "aiw"))
		rootBin := writeDiskBinaryAt(t, filepath.Join(cfg.Root, "bin", "aiw"))
		outputs := map[string]string{
			absPath(t, daemon):      sha,
			absPath(t, checkoutBin): sha,
			absPath(t, rootBin):     sha,
		}
		status := run(t, cfg, checkout, daemon, "", outputs)
		if status.BinaryDiskPath != absPath(t, daemon) || status.BinaryDiskState != stateResolved {
			t.Fatalf("Daemon.Binary deveria vencer checkout/root: %+v", status)
		}
	})

	t.Run("checkout-wins-over-root", func(t *testing.T) {
		cfg, checkout := newCase(t)
		checkoutBin := writeDiskBinaryAt(t, filepath.Join(checkout, "bin", "aiw"))
		rootBin := writeDiskBinaryAt(t, filepath.Join(cfg.Root, "bin", "aiw"))
		outputs := map[string]string{
			absPath(t, checkoutBin): sha,
			absPath(t, rootBin):     sha,
		}
		status := run(t, cfg, checkout, "", "", outputs)
		if status.BinaryDiskPath != absPath(t, checkoutBin) || status.BinaryDiskState != stateResolved {
			t.Fatalf("checkout/bin/aiw deveria vencer root/bin/aiw: %+v", status)
		}
	})

	t.Run("root-fallback", func(t *testing.T) {
		cfg, checkout := newCase(t)
		rootBin := writeDiskBinaryAt(t, filepath.Join(cfg.Root, "bin", "aiw"))
		outputs := map[string]string{absPath(t, rootBin): sha}
		status := run(t, cfg, checkout, "", "", outputs)
		if status.BinaryDiskPath != absPath(t, rootBin) || status.BinaryDiskState != stateResolved {
			t.Fatalf("root/bin/aiw deveria ser o fallback: %+v", status)
		}
	})

	t.Run("none", func(t *testing.T) {
		cfg, checkout := newCase(t)
		status := run(t, cfg, checkout, "", "", nil)
		if status.BinaryDiskPath != "" || status.BinaryDiskState != stateUnknown {
			t.Fatalf("sem candidatos deveria ser unknown sem path: %+v", status)
		}
		if !strings.Contains(status.BinaryDiskReason, "caminhos tentados") {
			t.Fatalf("motivo deveria listar caminhos tentados: %q", status.BinaryDiskReason)
		}
	})
}
