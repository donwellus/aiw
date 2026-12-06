package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

const aiwModule = "github.com/donwellus/aiw"

const (
	stateResolved = "resolved"
	stateUnknown  = "unknown"
	stateInactive = "inactive"
)

// Input reúne as dependências já resolvidas pelo chamador. O Probe é puro e
// read-only: nenhuma ação de build, reinício ou atualização é executada.
type Input struct {
	Config       *config.Config
	Daemon       control.DaemonInfo
	DaemonActive bool

	// Identidade do processo MCP coordinator (canônica).
	CoordinatorVersion string
	CoordinatorCommit  string

	// Caminho explícito opcional do binário em disco. Vazio => precedência
	// centralizada em resolveDiskBinaryPath.
	DiskBinary string
	// Executor do binário em disco. nil => realBinaryRunner.
	BinaryRunner BinaryRunner

	Runner  Runner // git, inalterado
	AIWRepo string

	// Deprecated: aliases de entrada de CoordinatorVersion/CoordinatorCommit.
	// Usados somente quando os campos canônicos acima estão vazios.
	BinaryVersion string
	BinaryCommit  string
}

// Status é o diagnóstico serializável da instalação do AIW. Os booleanos usam
// ponteiro sem omitempty: null significa desconhecido e não pode ser confundido
// com false.
type Status struct {
	// Aliases depreciados do coordinator (processo MCP).
	BinaryVersion string `json:"binary_version,omitempty"`
	BinaryCommit  string `json:"binary_commit,omitempty"`

	CoordinatorVersion string `json:"coordinator_version,omitempty"`
	CoordinatorCommit  string `json:"coordinator_commit,omitempty"`
	CoordinatorState   string `json:"coordinator_state"`
	CoordinatorReason  string `json:"coordinator_reason,omitempty"`

	BinaryDiskVersion string `json:"binary_disk_version,omitempty"`
	BinaryDiskCommit  string `json:"binary_disk_commit,omitempty"`
	BinaryDiskPath    string `json:"binary_disk_path,omitempty"`
	BinaryDiskState   string `json:"binary_disk_state"`
	BinaryDiskReason  string `json:"binary_disk_reason,omitempty"`

	DaemonVersion string `json:"daemon_version,omitempty"`
	DaemonCommit  string `json:"daemon_commit,omitempty"`
	DaemonActive  bool   `json:"daemon_active"`
	DaemonState   string `json:"daemon_state"`
	DaemonReason  string `json:"daemon_reason,omitempty"`

	AIWCheckout     string `json:"aiw_checkout,omitempty"`
	ConfiguredRepo  string `json:"configured_repo,omitempty"`
	ReferenceSource string `json:"reference_source,omitempty"`
	ReferenceCommit string `json:"reference_commit,omitempty"`
	FetchState      string `json:"fetch_state"`

	AIWUpdateAvailable *bool  `json:"aiw_update_available"`
	AIWUpdateState     string `json:"aiw_update_state"`
	AIWUpdateReason    string `json:"aiw_update_reason,omitempty"`

	OriginMainAdvanced *bool  `json:"origin_main_advanced"`
	OriginMainState    string `json:"origin_main_state"`
	OriginMainReason   string `json:"origin_main_reason,omitempty"`

	ConfigChanged    *bool  `json:"config_changed"`
	ConfigState      string `json:"config_state"`
	ConfigReason     string `json:"config_reason,omitempty"`
	ConfigDiskHash   string `json:"config_disk_hash,omitempty"`
	ConfigDaemonHash string `json:"config_daemon_hash,omitempty"`

	DaemonOutdated       *bool  `json:"daemon_outdated"`
	DaemonOutdatedState  string `json:"daemon_outdated_state"`
	DaemonOutdatedReason string `json:"daemon_outdated_reason,omitempty"`

	CoordinatorOutdated       *bool  `json:"coordinator_outdated"`
	CoordinatorOutdatedState  string `json:"coordinator_outdated_state"`
	CoordinatorOutdatedReason string `json:"coordinator_outdated_reason,omitempty"`

	NeedsBuild       *bool  `json:"needs_build"`
	NeedsBuildState  string `json:"needs_build_state"`
	NeedsBuildReason string `json:"needs_build_reason,omitempty"`

	NeedsRestart       *bool  `json:"needs_restart"`
	NeedsRestartState  string `json:"needs_restart_state"`
	NeedsRestartReason string `json:"needs_restart_reason,omitempty"`
}

// identity é a identidade resolvida de um dos três papéis (coordinator, binário
// em disco ou daemon).
type identity struct {
	version string
	commit  string
	state   string // resolved | unknown | inactive
	reason  string
}

// Probe nunca retorna erro de domínio: falhas de git, rede ou arquivo viram
// estado "unknown" com motivo.
func Probe(ctx context.Context, in Input) (status Status) {
	defer func() {
		if recover() != nil {
			status = Status{
				FetchState:               "skipped",
				AIWUpdateState:           "unknown",
				AIWUpdateReason:          "falha inesperada no diagnóstico",
				OriginMainState:          "unknown",
				OriginMainReason:         "falha inesperada no diagnóstico",
				ConfigState:              "unknown",
				ConfigReason:             "falha inesperada no diagnóstico",
				CoordinatorState:         "unknown",
				CoordinatorReason:        "falha inesperada no diagnóstico",
				BinaryDiskState:          "unknown",
				BinaryDiskReason:         "falha inesperada no diagnóstico",
				DaemonState:              "unknown",
				DaemonReason:             "falha inesperada no diagnóstico",
				DaemonOutdatedState:      "unknown",
				CoordinatorOutdatedState: "unknown",
				NeedsBuildState:          "unknown",
				NeedsRestartState:        "unknown",
			}
		}
	}()

	p := &prober{in: in, runner: in.Runner, binaryRunner: in.BinaryRunner}
	if p.runner == nil {
		p.runner = realRunner
	}
	if p.binaryRunner == nil {
		p.binaryRunner = realBinaryRunner
	}
	if in.Config == nil {
		p.cfg = &config.Config{}
	} else {
		p.cfg = in.Config
	}
	return p.run(ctx)
}

type prober struct {
	in           Input
	cfg          *config.Config
	runner       Runner
	binaryRunner BinaryRunner
	status       Status
}

func (p *prober) run(ctx context.Context) Status {
	p.status.ReferenceSource = "origin/main"
	p.status.DaemonActive = p.in.DaemonActive

	checkout, configured, resolveReason := p.resolveCheckout()
	p.status.AIWCheckout = checkout
	p.status.ConfiguredRepo = configured

	coordinator := p.resolveCoordinatorIdentity()
	daemon := p.resolveDaemonIdentity()
	diskPath, tried := p.resolveDiskBinaryPath(checkout)
	disk := p.readDiskIdentity(ctx, checkout, diskPath, tried)

	p.status.CoordinatorVersion = coordinator.version
	p.status.CoordinatorCommit = coordinator.commit
	p.status.CoordinatorState = coordinator.state
	p.status.CoordinatorReason = coordinator.reason

	p.status.BinaryDiskVersion = disk.version
	p.status.BinaryDiskCommit = disk.commit
	p.status.BinaryDiskPath = diskPath
	p.status.BinaryDiskState = disk.state
	p.status.BinaryDiskReason = disk.reason

	p.status.DaemonVersion = daemon.version
	p.status.DaemonCommit = daemon.commit
	p.status.DaemonState = daemon.state
	p.status.DaemonReason = daemon.reason

	// Aliases depreciados iguais ao coordinator (processo MCP).
	p.status.BinaryVersion = coordinator.version
	p.status.BinaryCommit = coordinator.commit

	aiwFetchErr := p.fetchAIW(ctx, checkout)
	if checkout == "" {
		p.status.FetchState = "skipped"
		p.setUpdateUnknown(resolveReason)
	} else if aiwFetchErr != nil {
		p.status.FetchState = "failed"
		if ref, err := revParse(ctx, p.runner, checkout, "origin/main"); err == nil && ref != "" {
			p.status.ReferenceCommit = ref
		}
		p.setUpdateUnknown("fetch falhou; usando origin/main local (pode estar desatualizado)")
	} else {
		p.status.FetchState = "ok"
		ref, err := revParse(ctx, p.runner, checkout, "origin/main")
		switch {
		case err != nil || ref == "":
			p.setUpdateUnknown("origin/main indisponível no checkout do AIW")
		case disk.state != stateResolved || disk.commit == "":
			p.status.ReferenceCommit = ref
			reason := disk.reason
			if reason == "" {
				reason = "identidade do binário em disco indisponível"
			}
			p.setUpdateUnknown(reason)
		default:
			p.status.ReferenceCommit = ref
			p.evaluateUpdate(ctx, checkout, disk.commit, ref)
		}
	}

	p.evaluateOriginMain(ctx, checkout, aiwFetchErr)
	p.evaluateConfig()
	p.evaluateDaemonOutdated(disk, daemon)
	p.evaluateCoordinatorOutdated(disk, coordinator)
	p.evaluateNeedsRestart()
	return p.status
}

func (p *prober) resolveCheckout() (checkout, configured, reason string) {
	if p.cfg.Root != "" && moduleName(filepath.Join(p.cfg.Root, "go.mod")) == aiwModule {
		return p.cfg.Root, "", ""
	}
	if strings.TrimSpace(p.in.AIWRepo) != "" {
		return p.in.AIWRepo, p.in.AIWRepo, ""
	}
	override := strings.TrimSpace(os.Getenv("AIW_SELF_REPO"))
	if override == "" {
		override = strings.TrimSpace(p.cfg.SelfUpdate.Repo)
	}
	if override != "" {
		resolved := p.cfg.ResolvePath(override)
		return resolved, resolved, ""
	}
	return "", "", "checkout do AIW não configurado (defina self_update.repo ou AIW_SELF_REPO)"
}

func (p *prober) resolveCoordinatorIdentity() identity {
	version := strings.TrimSpace(p.in.CoordinatorVersion)
	if version == "" {
		version = strings.TrimSpace(p.in.BinaryVersion)
	}
	commit := strings.ToLower(strings.TrimSpace(p.in.CoordinatorCommit))
	if commit == "" {
		commit = strings.ToLower(strings.TrimSpace(p.in.BinaryCommit))
	}
	if commit == "" {
		commit = CurrentCommit()
	}
	if commit == "" {
		commit, _ = BinaryIdentity(version)
	}
	commit = strings.ToLower(strings.TrimSpace(commit))
	if commit == "" && version == "" {
		return identity{state: stateUnknown, reason: "identidade do coordinator indisponível"}
	}
	return identity{version: version, commit: commit, state: stateResolved}
}

func (p *prober) resolveDaemonIdentity() identity {
	if !p.in.DaemonActive {
		return identity{state: stateInactive, reason: "daemon inativo/ausente (registro stale ignorado)"}
	}
	version := strings.TrimSpace(p.in.Daemon.Version)
	commit := strings.ToLower(strings.TrimSpace(p.in.Daemon.Commit))
	if commit == "" {
		commit, _ = BinaryIdentity(version)
	}
	commit = strings.ToLower(strings.TrimSpace(commit))
	if commit == "" && version == "" {
		return identity{state: stateUnknown, reason: "identidade do daemon indisponível"}
	}
	return identity{version: version, commit: commit, state: stateResolved}
}

// resolveDiskBinaryPath escolhe o binário em disco pela precedência
// DiskBinary > Daemon.Binary > checkout/bin/aiw > root/bin/aiw, deduplicando
// por caminho absoluto. Devolve o primeiro arquivo regular existente e a lista
// de caminhos tentados.
func (p *prober) resolveDiskBinaryPath(checkout string) (string, []string) {
	var candidates []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			abs = path
		}
		for _, existing := range candidates {
			if existing == abs {
				return
			}
		}
		candidates = append(candidates, abs)
	}
	add(p.in.DiskBinary)
	add(p.in.Daemon.Binary)
	if checkout != "" {
		add(filepath.Join(checkout, "bin", "aiw"))
	}
	if p.cfg.Root != "" {
		add(filepath.Join(p.cfg.Root, "bin", "aiw"))
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, candidates
		}
	}
	return "", candidates
}

// readDiskIdentity executa <binary> version (read-only) e extrai o commit do
// binário instalado em disco. Commits abreviados são expandidos via git no
// checkout; sem checkout, a identidade fica unknown.
func (p *prober) readDiskIdentity(ctx context.Context, checkout, binary string, tried []string) identity {
	if binary == "" {
		return identity{
			state:  stateUnknown,
			reason: "binário em disco ausente; caminhos tentados: " + triedList(tried),
		}
	}
	execCtx, cancel := context.WithTimeout(ctx, VersionTimeout)
	defer cancel()
	output, err := p.binaryRunner(execCtx, checkout, binary, "version")
	if err != nil {
		reason := "execução do binário em disco falhou"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			reason = "execução do binário em disco excedeu o timeout"
		}
		return identity{state: stateUnknown, reason: reason}
	}
	version := strings.TrimSpace(output)
	token, _ := BinaryIdentity(version)
	if token == "" {
		return identity{version: version, state: stateUnknown, reason: "versão do binário em disco não contém commit"}
	}
	token = strings.ToLower(strings.TrimSpace(token))
	if isFullCommit(token) {
		return identity{version: version, commit: token, state: stateResolved}
	}
	if checkout == "" {
		return identity{version: version, state: stateUnknown, reason: "commit abreviado sem checkout para expandir"}
	}
	expanded, err := revParse(ctx, p.runner, checkout, token)
	if err != nil {
		return identity{version: version, state: stateUnknown, reason: "não foi possível expandir o commit abreviado"}
	}
	expanded = strings.ToLower(strings.TrimSpace(expanded))
	if !isFullCommit(expanded) {
		return identity{version: version, state: stateUnknown, reason: "não foi possível expandir o commit abreviado"}
	}
	return identity{version: version, commit: expanded, state: stateResolved}
}

func triedList(tried []string) string {
	if len(tried) == 0 {
		return "nenhum"
	}
	return strings.Join(tried, ", ")
}

func moduleName(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

func (p *prober) fetchAIW(ctx context.Context, checkout string) error {
	if checkout == "" {
		return nil
	}
	return fetchRef(ctx, p.runner, checkout)
}

func (p *prober) setUpdateUnknown(reason string) {
	p.status.AIWUpdateAvailable = nil
	p.status.AIWUpdateState = "unknown"
	p.status.AIWUpdateReason = reason
	p.setNeedsBuild("")
}

func (p *prober) setNeedsBuild(reason string) {
	p.status.NeedsBuild = nil
	p.status.NeedsBuildState = "unknown"
	p.status.NeedsBuildReason = reason
}

func (p *prober) evaluateUpdate(ctx context.Context, dir, diskCommit, referenceCommit string) {
	diskCommit = strings.ToLower(strings.TrimSpace(diskCommit))
	referenceCommit = strings.ToLower(strings.TrimSpace(referenceCommit))
	if sameCommit(diskCommit, referenceCommit) {
		p.setUpdateCurrent("")
		return
	}
	if isFullCommit(diskCommit) && isFullCommit(referenceCommit) {
		refAhead, err := revListCount(ctx, p.runner, dir, diskCommit, referenceCommit)
		if err != nil {
			p.setUpdateUnknown("não foi possível comparar os commits")
			return
		}
		diskAhead, err := revListCount(ctx, p.runner, dir, referenceCommit, diskCommit)
		if err != nil {
			p.setUpdateUnknown("não foi possível comparar os commits")
			return
		}
		switch {
		case refAhead > 0 && diskAhead == 0:
			available := true
			p.status.AIWUpdateAvailable = &available
			p.status.AIWUpdateState = "available"
			p.status.AIWUpdateReason = "binário em disco é ancestral de origin/main do AIW"
			needs := true
			p.status.NeedsBuild = &needs
			p.status.NeedsBuildState = "needed"
			p.status.NeedsBuildReason = "existe atualização do AIW em origin/main"
		case refAhead == 0 && diskAhead >= 0:
			p.setUpdateCurrent("")
		default:
			p.setUpdateUnknown("histórico divergente entre binário em disco e origin/main")
		}
		return
	}
	if commitPrefixMatch(diskCommit, referenceCommit) {
		p.setUpdateCurrent("")
		return
	}
	p.setUpdateUnknown("commit abreviado divergente; não é possível inferir a direção")
}

func (p *prober) setUpdateCurrent(reason string) {
	current := false
	p.status.AIWUpdateAvailable = &current
	p.status.AIWUpdateState = "current"
	p.status.AIWUpdateReason = reason
	needs := false
	p.status.NeedsBuild = &needs
	p.status.NeedsBuildState = "current"
	p.status.NeedsBuildReason = ""
}

func (p *prober) evaluateOriginMain(ctx context.Context, checkout string, aiwFetchErr error) {
	root := p.cfg.Root
	if root == "" {
		p.setOriginMainUnknown("raiz do projeto ausente")
		return
	}
	var projectFetchErr error
	if checkout != "" && samePath(checkout, root) {
		projectFetchErr = aiwFetchErr
	} else {
		projectFetchErr = fetchRef(ctx, p.runner, root)
	}
	if projectFetchErr != nil {
		p.setOriginMainUnknown("fetch falhou; origin/main local pode estar desatualizado")
		return
	}
	localMain, err := revParse(ctx, p.runner, root, "refs/heads/main")
	if err != nil || localMain == "" {
		p.setOriginMainUnknown("main local ausente")
		return
	}
	originMain, err := revParse(ctx, p.runner, root, "origin/main")
	if err != nil || originMain == "" {
		p.setOriginMainUnknown("origin/main ausente")
		return
	}
	originAhead, err := revListCount(ctx, p.runner, root, localMain, originMain)
	if err != nil {
		p.setOriginMainUnknown("não foi possível comparar origin/main com main")
		return
	}
	localAhead, err := revListCount(ctx, p.runner, root, originMain, localMain)
	if err != nil {
		p.setOriginMainUnknown("não foi possível comparar origin/main com main")
		return
	}
	switch {
	case originAhead > 0 && localAhead == 0:
		advanced := true
		p.status.OriginMainAdvanced = &advanced
		p.status.OriginMainState = "advanced"
		p.status.OriginMainReason = "main local está atrás de origin/main; worktrees já usam origin/main"
	case localAhead > 0 && originAhead == 0:
		current := false
		p.status.OriginMainAdvanced = &current
		p.status.OriginMainState = "current"
		p.status.OriginMainReason = "main local está à frente de origin/main"
	case originAhead == 0 && localAhead == 0:
		current := false
		p.status.OriginMainAdvanced = &current
		p.status.OriginMainState = "current"
	default:
		p.setOriginMainUnknown("histórico divergente entre main e origin/main")
	}
}

func (p *prober) setOriginMainUnknown(reason string) {
	p.status.OriginMainAdvanced = nil
	p.status.OriginMainState = "unknown"
	p.status.OriginMainReason = reason
}

func (p *prober) evaluateConfig() {
	if !p.in.DaemonActive {
		p.setConfigUnknown("daemon inativo/ausente")
		return
	}
	p.status.ConfigDaemonHash = p.in.Daemon.ConfigHash
	if p.in.Daemon.ConfigHash == "" {
		p.setConfigUnknown("daemon não registrou config_hash (daemon antigo); reinicie para habilitar a detecção")
		return
	}
	diskHash, err := config.FileHash(p.cfg.Path)
	if err != nil {
		p.setConfigUnknown("não foi possível ler o config em disco")
		return
	}
	p.status.ConfigDiskHash = diskHash
	if diskHash == p.in.Daemon.ConfigHash {
		current := false
		p.status.ConfigChanged = &current
		p.status.ConfigState = "current"
		return
	}
	changed := true
	p.status.ConfigChanged = &changed
	p.status.ConfigState = "changed"
	p.status.ConfigReason = "config em disco difere do hash carregado no start do daemon"
}

func (p *prober) setConfigUnknown(reason string) {
	p.status.ConfigChanged = nil
	p.status.ConfigState = "unknown"
	p.status.ConfigReason = reason
}

func (p *prober) evaluateDaemonOutdated(disk, daemon identity) {
	if !p.in.DaemonActive {
		p.setDaemonOutdatedUnknown("daemon inativo/ausente (registro stale ignorado)")
		return
	}
	if disk.state != stateResolved {
		p.setDaemonOutdatedUnknown("binário em disco indisponível: " + disk.reason)
		return
	}
	if daemon.state != stateResolved {
		p.setDaemonOutdatedUnknown(daemon.reason)
		return
	}
	different, known, reason := identitiesDiffer(disk.commit, daemon.commit, disk.version, daemon.version)
	if !known {
		p.setDaemonOutdatedUnknown(reason)
		return
	}
	value := different
	p.status.DaemonOutdated = &value
	if different {
		p.status.DaemonOutdatedState = "outdated"
		p.status.DaemonOutdatedReason = "daemon usa identidade diferente do binário em disco"
		return
	}
	p.status.DaemonOutdatedState = "current"
}

func (p *prober) setDaemonOutdatedUnknown(reason string) {
	p.status.DaemonOutdated = nil
	p.status.DaemonOutdatedState = "unknown"
	p.status.DaemonOutdatedReason = reason
}

func (p *prober) evaluateCoordinatorOutdated(disk, coordinator identity) {
	if disk.state != stateResolved {
		p.setCoordinatorOutdatedUnknown("binário em disco indisponível: " + disk.reason)
		return
	}
	if coordinator.state != stateResolved {
		p.setCoordinatorOutdatedUnknown(coordinator.reason)
		return
	}
	different, known, reason := identitiesDiffer(disk.commit, coordinator.commit, disk.version, coordinator.version)
	if !known {
		p.setCoordinatorOutdatedUnknown(reason)
		return
	}
	value := different
	p.status.CoordinatorOutdated = &value
	if different {
		p.status.CoordinatorOutdatedState = "outdated"
		p.status.CoordinatorOutdatedReason = "coordinator usa identidade diferente do binário em disco"
		return
	}
	p.status.CoordinatorOutdatedState = "current"
}

func (p *prober) setCoordinatorOutdatedUnknown(reason string) {
	p.status.CoordinatorOutdated = nil
	p.status.CoordinatorOutdatedState = "unknown"
	p.status.CoordinatorOutdatedReason = reason
}

func (p *prober) evaluateNeedsRestart() {
	outdated := p.status.DaemonOutdated
	changed := p.status.ConfigChanged
	if (outdated != nil && *outdated) || (changed != nil && *changed) {
		needed := true
		p.status.NeedsRestart = &needed
		p.status.NeedsRestartState = "needed"
		var reasons []string
		if outdated != nil && *outdated {
			reasons = append(reasons, "daemon usa identidade diferente do binário em disco")
		}
		if changed != nil && *changed {
			reasons = append(reasons, "config mudou desde o start do daemon")
		}
		p.status.NeedsRestartReason = strings.Join(reasons, "; ")
		return
	}
	if outdated != nil && changed != nil {
		current := false
		p.status.NeedsRestart = &current
		p.status.NeedsRestartState = "current"
		return
	}
	p.status.NeedsRestart = nil
	p.status.NeedsRestartState = "unknown"
	var reasons []string
	if outdated == nil && p.status.DaemonOutdatedReason != "" {
		reasons = append(reasons, p.status.DaemonOutdatedReason)
	}
	if changed == nil && p.status.ConfigReason != "" {
		reasons = append(reasons, p.status.ConfigReason)
	}
	p.status.NeedsRestartReason = strings.Join(reasons, "; ")
}

func identitiesDiffer(binaryCommit, daemonCommit, binaryVersion, daemonVersion string) (different bool, known bool, reason string) {
	binaryCommit = strings.ToLower(strings.TrimSpace(binaryCommit))
	daemonCommit = strings.ToLower(strings.TrimSpace(daemonCommit))
	if binaryCommit != "" && daemonCommit != "" {
		if sameCommit(binaryCommit, daemonCommit) {
			return false, true, ""
		}
		if commitPrefixMatch(binaryCommit, daemonCommit) {
			return false, true, ""
		}
		return true, true, ""
	}
	binaryNorm := normalizeVersion(binaryVersion)
	daemonNorm := normalizeVersion(daemonVersion)
	if binaryNorm == "" || daemonNorm == "" {
		return false, false, "identidade indisponível para comparação"
	}
	if binaryNorm == daemonNorm {
		return false, true, ""
	}
	return true, true, ""
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	absA, err := filepath.Abs(a)
	if err != nil {
		absA = a
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		absB = b
	}
	if absA == absB {
		return true
	}
	realA, errA := filepath.EvalSymlinks(absA)
	realB, errB := filepath.EvalSymlinks(absB)
	if errA == nil && errB == nil {
		return realA == realB
	}
	return false
}
