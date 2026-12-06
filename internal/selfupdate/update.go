package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

const aiwModule = "github.com/donwellus/aiw"

// Input reúne as dependências já resolvidas pelo chamador. O Probe é puro e
// read-only: nenhuma ação de build, reinício ou atualização é executada.
type Input struct {
	Config        *config.Config
	Daemon        control.DaemonInfo
	DaemonActive  bool
	BinaryVersion string
	BinaryCommit  string
	Runner        Runner
	AIWRepo       string
}

// Status é o diagnóstico serializável da instalação do AIW. Os booleanos usam
// ponteiro sem omitempty: null significa desconhecido e não pode ser confundido
// com false.
type Status struct {
	BinaryVersion string `json:"binary_version,omitempty"`
	BinaryCommit  string `json:"binary_commit,omitempty"`
	DaemonVersion string `json:"daemon_version,omitempty"`
	DaemonCommit  string `json:"daemon_commit,omitempty"`
	DaemonActive  bool   `json:"daemon_active"`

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

	NeedsBuild       *bool  `json:"needs_build"`
	NeedsBuildState  string `json:"needs_build_state"`
	NeedsBuildReason string `json:"needs_build_reason,omitempty"`

	NeedsRestart       *bool  `json:"needs_restart"`
	NeedsRestartState  string `json:"needs_restart_state"`
	NeedsRestartReason string `json:"needs_restart_reason,omitempty"`
}

// Probe nunca retorna erro de domínio: falhas de git, rede ou arquivo viram
// estado "unknown" com motivo.
func Probe(ctx context.Context, in Input) (status Status) {
	defer func() {
		if recover() != nil {
			status = Status{
				FetchState:          "skipped",
				AIWUpdateState:      "unknown",
				AIWUpdateReason:     "falha inesperada no diagnóstico",
				OriginMainState:     "unknown",
				OriginMainReason:    "falha inesperada no diagnóstico",
				ConfigState:         "unknown",
				ConfigReason:        "falha inesperada no diagnóstico",
				DaemonOutdatedState: "unknown",
				NeedsBuildState:     "unknown",
				NeedsRestartState:   "unknown",
			}
		}
	}()

	p := &prober{in: in, runner: in.Runner}
	if p.runner == nil {
		p.runner = realRunner
	}
	if in.Config == nil {
		p.cfg = &config.Config{}
	} else {
		p.cfg = in.Config
	}
	return p.run(ctx)
}

type prober struct {
	in     Input
	cfg    *config.Config
	runner Runner
	status Status
}

func (p *prober) run(ctx context.Context) Status {
	p.status.ReferenceSource = "origin/main"
	p.status.DaemonActive = p.in.DaemonActive
	p.status.BinaryVersion = p.in.BinaryVersion
	p.status.DaemonVersion = p.in.Daemon.Version

	binaryCommit := strings.ToLower(strings.TrimSpace(p.in.BinaryCommit))
	if binaryCommit == "" {
		binaryCommit = CurrentCommit()
	}
	if binaryCommit == "" {
		binaryCommit, _ = BinaryIdentity(p.in.BinaryVersion)
	}
	p.status.BinaryCommit = binaryCommit

	daemonCommit := strings.ToLower(strings.TrimSpace(p.in.Daemon.Commit))
	if daemonCommit == "" {
		daemonCommit, _ = BinaryIdentity(p.in.Daemon.Version)
	}
	p.status.DaemonCommit = daemonCommit

	checkout, configured, resolveReason := p.resolveCheckout()
	p.status.AIWCheckout = checkout
	p.status.ConfiguredRepo = configured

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
		case binaryCommit == "":
			p.status.ReferenceCommit = ref
			p.setUpdateUnknown("commit do binário atual indisponível")
		default:
			p.status.ReferenceCommit = ref
			p.evaluateUpdate(ctx, checkout, binaryCommit, ref)
		}
	}

	p.evaluateOriginMain(ctx, checkout, aiwFetchErr)
	p.evaluateConfig()
	p.evaluateDaemonOutdated(binaryCommit, daemonCommit)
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

func (p *prober) evaluateUpdate(ctx context.Context, dir, binaryCommit, referenceCommit string) {
	binaryCommit = strings.ToLower(strings.TrimSpace(binaryCommit))
	referenceCommit = strings.ToLower(strings.TrimSpace(referenceCommit))
	if sameCommit(binaryCommit, referenceCommit) {
		p.setUpdateCurrent("")
		return
	}
	if isFullCommit(binaryCommit) && isFullCommit(referenceCommit) {
		refAhead, err := revListCount(ctx, p.runner, dir, binaryCommit, referenceCommit)
		if err != nil {
			p.setUpdateUnknown("não foi possível comparar os commits")
			return
		}
		binaryAhead, err := revListCount(ctx, p.runner, dir, referenceCommit, binaryCommit)
		if err != nil {
			p.setUpdateUnknown("não foi possível comparar os commits")
			return
		}
		switch {
		case refAhead > 0 && binaryAhead == 0:
			available := true
			p.status.AIWUpdateAvailable = &available
			p.status.AIWUpdateState = "available"
			p.status.AIWUpdateReason = "binário atual é ancestral de origin/main do AIW"
			needs := true
			p.status.NeedsBuild = &needs
			p.status.NeedsBuildState = "needed"
			p.status.NeedsBuildReason = "existe atualização do AIW em origin/main"
		case refAhead == 0 && binaryAhead >= 0:
			p.setUpdateCurrent("")
		default:
			p.setUpdateUnknown("histórico divergente entre binário e origin/main")
		}
		return
	}
	if commitPrefixMatch(binaryCommit, referenceCommit) {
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

func (p *prober) evaluateDaemonOutdated(binaryCommit, daemonCommit string) {
	if !p.in.DaemonActive {
		p.setDaemonOutdatedUnknown("daemon inativo/ausente (registro stale ignorado)")
		return
	}
	different, known, reason := identitiesDiffer(binaryCommit, daemonCommit, p.in.BinaryVersion, p.in.Daemon.Version)
	if !known {
		p.setDaemonOutdatedUnknown(reason)
		return
	}
	value := different
	p.status.DaemonOutdated = &value
	if different {
		p.status.DaemonOutdatedState = "outdated"
		p.status.DaemonOutdatedReason = "daemon usa identidade diferente do binário atual"
		return
	}
	p.status.DaemonOutdatedState = "current"
}

func (p *prober) setDaemonOutdatedUnknown(reason string) {
	p.status.DaemonOutdated = nil
	p.status.DaemonOutdatedState = "unknown"
	p.status.DaemonOutdatedReason = reason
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
			reasons = append(reasons, "daemon usa identidade diferente do binário atual")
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
		return false, false, "identidade do binário/daemon indisponível"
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
