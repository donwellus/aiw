package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/cleanup"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/webhook"
)

type daemonStats struct {
	mu             sync.Mutex
	startedAt      time.Time
	interval       time.Duration
	workers        int
	controlWorkers int
	source         string
	dataDir        string
	cycles         int
	lastCycle      time.Time
	lastTasks      int
	totals         map[string]int
	network        *control.NetworkHealthInfo
}

func newDaemonStats(interval time.Duration, workers int, sourceName, dataDir string) *daemonStats {
	return &daemonStats{
		startedAt: time.Now().UTC(),
		interval:  interval,
		workers:   workers,
		source:    sourceName,
		dataDir:   dataDir,
		totals:    map[string]int{},
	}
}

func resolveControlWorkers(changed bool, flagValue, cfgValue int) (int, error) {
	if changed {
		if flagValue < 1 {
			return 0, fmt.Errorf("--control-workers precisa ser >= 1")
		}
		return flagValue, nil
	}
	if cfgValue < 1 {
		return 1, nil
	}
	return cfgValue, nil
}

func (s *daemonStats) add(outcome runner.Outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totals[outcome.Status]++
}

func (s *daemonStats) cycle(tasks int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cycles++
	s.lastTasks = tasks
	s.lastCycle = time.Now().UTC()
}

func (s *daemonStats) setNetwork(info *control.NetworkHealthInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.network = info
}

func (s *daemonStats) networkInfo() *control.NetworkHealthInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.network
}

func (s *daemonStats) snapshot(store *state.Store) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	totals := make(map[string]int, len(s.totals))
	for key, value := range s.totals {
		totals[key] = value
	}
	var running []string
	waitingNetwork := 0
	for _, record := range store.All() {
		if record.Status == "running" {
			running = append(running, record.Source+":"+record.ID)
		}
		if record.Status == "waiting_network" {
			waitingNetwork++
		}
	}
	return map[string]any{
		"pid":              os.Getpid(),
		"started_at":       s.startedAt,
		"uptime_seconds":   int(time.Since(s.startedAt).Seconds()),
		"interval":         s.interval.String(),
		"workers":          s.workers,
		"control_workers":  s.controlWorkers,
		"source":           s.source,
		"cycles":           s.cycles,
		"last_cycle_at":    s.lastCycle,
		"last_cycle_tasks": s.lastTasks,
		"totals":           totals,
		"running":          running,
		"paused":           pause.Active(s.dataDir),
		"draining":         draining.Active(s.dataDir),
		"claims":           store.Claims(),
		"network":          s.network,
		"waiting_network":  waitingNetwork,
	}
}

func newDaemonCommand(opts *rootOptions) *cobra.Command {
	var workers int
	var controlWorkers int
	var interval time.Duration
	var sourceName string
	var repoFlag string
	var engineName string
	var budget float64
	var auto bool
	var force bool
	var noWriteBack bool
	var maxTasks int
	var asJSON bool
	var once bool
	var statusAddr string
	var webhookAddr string
	var drainTimeout time.Duration
	var pausePoll time.Duration
	var drainPoll time.Duration

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Processa tarefas continuamente em intervalos",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.load()
			if err != nil {
				return err
			}
			sourceName, err = cfg.SourceAlias(sourceName)
			if err != nil {
				return err
			}
			printConfigWarnings(cmd, cfg)
			if err := cfg.ValidateEnvFile(); err != nil {
				return err
			}
			resolvedDrainTimeout, drainOrigin := resolveDrainTimeout(
				cmd.Flags().Changed("drain-timeout"), drainTimeout, cfg)
			set, err := loadPromptSet(cmd, cfg, repoFlag)
			if err != nil {
				return err
			}
			_ = draining.Reconcile(cfg.DataDir(), os.Getpid())
			if workers == 0 {
				workers = cfg.Defaults.Workers
			}
			if workers < 1 {
				return fmt.Errorf("--workers precisa ser >= 1")
			}
			resolvedControlWorkers, err := resolveControlWorkers(
				cmd.Flags().Changed("control-workers"), controlWorkers, cfg.Defaults.ControlWorkers)
			if err != nil {
				return err
			}
			cfg.Defaults.ControlWorkers = resolvedControlWorkers
			if interval <= 0 {
				return fmt.Errorf("--interval precisa ser > 0")
			}
			p := pipeline.NewWithPrompts(cfg, set)
			defer closeTelemetry(p)
			if engineName != "" {
				if _, err := p.Engines.Get(engineName); err != nil {
					return err
				}
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			src, filter, err := openSource(cfg, sourceName)
			if err != nil {
				return err
			}
			run := runner.New(cfg, store, p)
			run.SetPausedDependencyGuard(func(record state.TaskRecord) bool {
				return control.PreservePausedDependencyBlocked(cfg, record)
			})
			drain, ctx := newDrainState(resolvedDrainTimeout)
			defer drain.Close()

			logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelInfo}))
			cleanupRT := newCleanupRuntime(ctx, cfg, store, drain.Draining, logger, resolvedDrainTimeout, cleanup.WorkerOptions{})
			defer cleanupRT.Shutdown(ctx)
			go func() {
				select {
				case <-ctx.Done():
				case <-drain.drain:
				}
				cleanupRT.BeginDrain()
			}()

			logOut := cmd.OutOrStdout()
			if asJSON {
				logOut = cmd.ErrOrStderr()
			}
			wake := make(chan struct{}, 1)
			if webhookAddr != "" {
				sc, err := cfg.SourceConfig(sourceName)
				if err != nil {
					return err
				}
				if sc.Driver != "github" {
					return fmt.Errorf("webhook disponível apenas para source github nesta versão (driver atual: %s)", sc.Driver)
				}
				secretEnv := sc.WebhookSecretEnv
				if secretEnv == "" {
					secretEnv = "GITHUB_WEBHOOK_SECRET"
				}
				secret := os.Getenv(secretEnv)
				if secret == "" {
					return fmt.Errorf("variável %s não definida para validar webhooks", secretEnv)
				}
				handler := webhook.NewGitHub(sc.Repo, secret, func(event webhook.GitHubEvent) {
					fmt.Fprintf(logOut, "[daemon] webhook github: #%d %s\n", event.Number, event.Action)
					select {
					case wake <- struct{}{}:
					default:
					}
				})
				stopWebhook, addr, err := startWebhookServer(ctx, webhookAddr, handler)
				if err != nil {
					return err
				}
				defer stopWebhook()
				fmt.Fprintf(logOut, "[daemon] webhook em http://%s/webhooks/github\n", addr)
			}

			if pausePoll <= 0 {
				pausePoll = 10 * time.Second
			}
			if drainPoll <= 0 {
				drainPoll = time.Second
			}
			stats := newDaemonStats(interval, workers, src.Name(), cfg.DataDir())
			stats.controlWorkers = resolvedControlWorkers
			if statusAddr != "" {
				shutdown, addr, err := startDaemonStatus(ctx, statusAddr, stats, store)
				if err != nil {
					return err
				}
				defer shutdown()
				fmt.Fprintf(logOut, "[daemon] status em http://%s/status\n", addr)
			}
			fmt.Fprintf(logOut, "[daemon] iniciado source=%s workers=%d control_workers=%d interval=%s drain_timeout=%s origin=%s\n", src.Name(), workers, resolvedControlWorkers, interval, resolvedDrainTimeout, drainOrigin)

			ops, err := control.OpenOperationStore(cfg)
			if err != nil {
				return err
			}
			if res, recErr := control.RecoverOrphanState(ctx, cfg, store, ops, time.Now().UTC()); recErr != nil {
				fmt.Fprintf(logOut, "[daemon] aviso: recuperação de estado órfão: %v\n", recErr)
			} else if res.RunsRecovered+res.OperationsFailed+res.LeasesReleased+res.ClaimsReleased+res.OperationsEnqueued > 0 {
				fmt.Fprintf(logOut, "[daemon] recuperação: runs=%d operações=%d leases=%d claims=%d enfileiradas=%d\n",
					res.RunsRecovered, res.OperationsFailed, res.LeasesReleased, res.ClaimsReleased, res.OperationsEnqueued)
			}
			executor := control.NewExecutor(cfg, store, ops, run, logger, p.Telemetry, set)
			executor.SetCleanupHook(cleanupRT.HandleRunID)
			execCtx, cancelExec := context.WithCancel(ctx)
			var execWG sync.WaitGroup
			execWG.Add(1)
			go func() {
				defer execWG.Done()
				executor.Run(execCtx)
			}()
			defer func() {
				cancelExec()
				execWG.Wait()
			}()

			// Ticker dedicado da passagem periódica de delivery manual/delegated,
			// incluindo a reconciliação de PR já mergeado em runs pausadas.
			// Independente do --interval de varredura da fonte; `--once` e
			// poll_interval: 0 não iniciam.
			if pollInterval := cfg.Delivery.PollIntervalValue(); deliveryPollLoopEnabled(once, pollInterval) {
				pollCtx, cancelPoll := context.WithCancel(ctx)
				var pollWG sync.WaitGroup
				pollWG.Add(1)
				go func() {
					defer pollWG.Done()
					runDeliveryPollLoop(pollCtx, pollInterval, func() {
						if drain.Draining() || pollCtx.Err() != nil {
							return
						}
						if recovered, recoverErr := control.EnqueueDecisionResumeRecoveries(pollCtx, cfg, store, ops); recoverErr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: recuperação de decisão de review: %v\n", recoverErr)
						} else if recovered > 0 {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] %d recuperação(ões) de decisão de review enfileirada(s)\n", recovered)
						}
						n, err := deliveryPollTick(pollCtx, cfg, store, ops, drain.Draining(), time.Now().UTC())
						if err != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: passagem de delivery: %v\n", err)
							return
						}
						if n > 0 {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] %d passagem(ns) de delivery enfileirada(s)\n", n)
						}
					})
				}()
				go func() {
					select {
					case <-pollCtx.Done():
					case <-drain.drain:
						cancelPoll()
					}
				}()
				defer func() {
					cancelPoll()
					pollWG.Wait()
				}()
			}

			binaryPath, _ := os.Executable()
			workDir, _ := os.Getwd()
			daemonInfo := buildDaemonInfo(cfg, daemonInfoParams{
				PID:            os.Getpid(),
				Workers:        workers,
				ControlWorkers: resolvedControlWorkers,
				Interval:       interval.String(),
				Source:         src.Name(),
				Root:           cfg.Root,
				ConfigPath:     cfg.Path,
				StatusAddr:     statusAddr,
				CreatePR:       cfg.Delivery.PREnabled(),
				Binary:         binaryPath,
				Args:           append([]string(nil), os.Args[1:]...),
				WorkDir:        workDir,
				LogPath:        daemonLogPath(cfg),
			})
			if err := control.WriteDaemonInfo(cfg, daemonInfo); err != nil {
				return err
			}
			_ = daemonevents.Emit(ctx, cfg, p.Telemetry, daemonevents.Event{
				Name: daemonevents.EventStarted,
				PID:  os.Getpid(),
				Meta: map[string]any{
					"source":          src.Name(),
					"workers":         workers,
					"control_workers": resolvedControlWorkers,
				},
			})
			networkProbe := buildNetworkProbe(cfg, sourceName, repoFlag)
			if once {
				stats.setNetwork(checkNetworkOnce(ctx, cfg, networkProbe, store, ops))
			} else {
				networkCtx, cancelNetwork := context.WithCancel(ctx)
				var networkWG sync.WaitGroup
				networkWG.Add(1)
				go func() {
					defer networkWG.Done()
					runNetworkHealth(networkCtx, cfg, networkProbe, stats, store, ops)
				}()
				defer func() {
					cancelNetwork()
					networkWG.Wait()
				}()
			}
			heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
			var heartbeatWG sync.WaitGroup
			heartbeatWG.Add(1)
			go func() {
				defer heartbeatWG.Done()
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-heartbeatCtx.Done():
						return
					case <-ticker.C:
						current := daemonInfo
						if info := stats.networkInfo(); info != nil {
							current.Network = info
						}
						if err := control.WriteDaemonInfo(cfg, current); err != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: heartbeat: %v\n", err)
						}
					}
				}
			}()
			defer func() {
				cancelHeartbeat()
				heartbeatWG.Wait()
				control.RemoveDaemonInfo(cfg, os.Getpid())
			}()

			out := cmd.OutOrStdout()
			warned := map[string]bool{}
			cycleFailures := 0
			idleLogged := false
			var scheduledMu sync.Mutex
			scheduled := map[string]bool{}
			pool := run.StartPool(ctx, workers, 0, drain.drain, func(outcome runner.Outcome) {
				scheduledMu.Lock()
				delete(scheduled, outcome.TaskID)
				scheduledMu.Unlock()
				stats.add(outcome)
				if outcome.Status == "failed" {
					cycleFailures++
				}
				printWorkOutcome(out, asJSON, outcome)
				select {
				case wake <- struct{}{}:
				default:
				}
				cleanupRT.HandleOutcome(outcome)
			})
			// O cleanup é encerrado pelo defer registrado antes do executor:
			// ele roda depois de pool.Wait e execWG.Wait, sem chamada duplicada.
			defer func() {
				pool.Stop()
				pool.Wait()
			}()

			drained := false
			drainTicker := time.NewTicker(drainPoll)
			defer drainTicker.Stop()

			if cleanupRT.SweepEnabled() && !once {
				cleanupTicker := time.NewTicker(cfg.Cleanup.IntervalValue())
				defer cleanupTicker.Stop()
				go cleanupRT.SweepLoop(ctx, cleanupTicker.C)
			}

		loop:
			for !drain.Draining() {
				if draining.Active(cfg.DataDir()) {
					drainState, _ := draining.Read(cfg.DataDir())
					_ = daemonevents.Emit(ctx, cfg, p.Telemetry, daemonevents.Event{
						Name:      daemonevents.EventDraining,
						PID:       os.Getpid(),
						RequestID: drainState.RequestID,
						Meta:      drainEventMeta(drainState),
					})
					fmt.Fprintf(logOut, "[daemon] draining iniciado reason=%s\n", drainState.Reason)
					pool.SetPaused(true)
					cleanupRT.BeginDrain()
					switch waitDrain(ctx, cfg.DataDir(), pool, cleanupRT.worker, executor, drainPoll) {
					case drainAborted:
						pool.SetPaused(false)
						fmt.Fprintln(logOut, "[daemon] draining cancelado; retomando")
						if drainState.RequestID != "" {
							if restartState, ok := daemonrestart.LoadState(cfg, drainState.RequestID); ok && restartState.Status == daemonrestart.StatusCanceled {
								if resumed, resumeErr := control.ResumeDrainPaused(context.Background(), cfg, drainState.RequestID); resumeErr != nil {
									fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: retomada seletiva de runs: %v\n", resumeErr)
								} else if len(resumed.Runs) > 0 {
									fmt.Fprintf(logOut, "[daemon] retomada seletiva: %d run(s) processada(s)\n", len(resumed.Runs))
								}
							}
						}
						continue
					case drainCompleted:
						drained = true
					}
					break loop
				}
				if pause.Active(cfg.DataDir()) {
					pool.SetPaused(true)
					if once {
						fmt.Fprintln(logOut, "[daemon] pausa global ativa; --once sem ciclo")
						break
					}
					if !idleLogged {
						fmt.Fprintf(logOut, "[daemon] pausa global ativa; idle (checando a cada %s)\n", pausePoll)
						idleLogged = true
					}
					select {
					case <-ctx.Done():
					case <-drain.drain:
					case <-time.After(pausePoll):
					}
					continue
				}
				idleLogged = false
				pool.SetPaused(false)
				if res, recErr := control.RecoverOrphanState(ctx, cfg, store, ops, time.Now().UTC()); recErr != nil {
					fmt.Fprintf(logOut, "[daemon] aviso: recuperação de estado órfão: %v\n", recErr)
				} else if res.RunsRecovered+res.OperationsFailed+res.LeasesReleased+res.ClaimsReleased+res.OperationsEnqueued > 0 {
					fmt.Fprintf(logOut, "[daemon] recuperação: runs=%d operações=%d leases=%d claims=%d enfileiradas=%d\n",
						res.RunsRecovered, res.OperationsFailed, res.LeasesReleased, res.ClaimsReleased, res.OperationsEnqueued)
				}
				if recovered, recoverErr := control.EnqueueDecisionResumeRecoveries(ctx, cfg, store, ops); recoverErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: recuperação de decisão de review: %v\n", recoverErr)
				} else if recovered > 0 {
					fmt.Fprintf(logOut, "[daemon] %d recuperação(ões) de decisão de review enfileirada(s)\n", recovered)
				}
				if recovered, recoverErr := control.EnqueueBaseRecoveries(ctx, cfg, store, ops); recoverErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: recuperação de base: %v\n", recoverErr)
				} else if recovered > 0 {
					fmt.Fprintf(logOut, "[daemon] %d recuperação(ões) de base enfileirada(s)\n", recovered)
				}
				if resumed, resumeErr := control.EnqueueDependencyResumeRecoveries(ctx, cfg, store, ops); resumeErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: auto-retomada por dependências: %v\n", resumeErr)
				} else if resumed > 0 {
					fmt.Fprintf(logOut, "[daemon] %d auto-retomada(s) por dependências enfileirada(s)\n", resumed)
				}
				if propagated, stackErr := control.EnqueueStackPropagations(ctx, cfg, store, ops); stackErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: propagação de pilha: %v\n", stackErr)
				} else if propagated > 0 {
					fmt.Fprintf(logOut, "[daemon] %d propagação(ões) de pilha enfileirada(s)\n", propagated)
				}
				candidates, skips, collectErr := run.Collect(ctx, src, filter, repoFlag, force, maxTasks)
				if collectErr != nil {
					if ctx.Err() != nil {
						break
					}
					if collectNetworkWait(cfg, collectErr) {
						fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: coleta aguardando rede: %v\n", collectErr)
						if once {
							stats.setNetwork(checkNetworkOnce(ctx, cfg, networkProbe, store, ops))
						}
					} else if once {
						return collectErr
					} else {
						fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: %v\n", collectErr)
					}
				}
				for _, skip := range skips {
					key := skip.TaskID + ":" + skip.Status + ":" + skip.Reason
					if warned[key] {
						continue
					}
					warned[key] = true
					if skip.Status == "failed" {
						cycleFailures++
					}
					printWorkOutcome(out, asJSON, skip)
				}
				accepted := 0
				if draining.Active(cfg.DataDir()) {
					continue
				}
				for _, candidate := range candidates {
					if candidate.Task == nil || candidate.Task.ExternalID == "" {
						continue
					}
					key := candidate.Task.ExternalID
					scheduledMu.Lock()
					already := scheduled[key]
					scheduledMu.Unlock()
					if already {
						continue
					}
					job := runner.Job{
						Task:  candidate.Task,
						Ref:   candidate.Ref,
						Repo:  candidate.Repo,
						Force: force,
						Options: pipeline.Options{
							AutoApprove:      auto,
							EngineOverride:   engineName,
							BudgetUSD:        budget,
							DisableWriteBack: noWriteBack,
							Drain:            drain.drain,
							DrainFile:        true,
						},
					}
					if candidate.Stack != nil {
						job.Options.Stack = runner.PipelineStack(candidate.Stack)
					}
					scheduledMu.Lock()
					scheduled[key] = true
					scheduledMu.Unlock()
					var markErr error
					submitted := pool.Submit(job, func() error {
						markErr = run.MarkQueued([]runner.Candidate{candidate})
						return markErr
					})
					if !submitted {
						scheduledMu.Lock()
						delete(scheduled, key)
						scheduledMu.Unlock()
						if markErr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "[daemon] aviso: falha ao registrar fila em %s: %v\n", key, markErr)
						}
						if drain.Draining() || pause.Active(cfg.DataDir()) {
							break
						}
						continue
					}
					accepted++
				}
				if accepted > 0 {
					fmt.Fprintf(logOut, "[daemon] ciclo: %d tarefa(s)\n", accepted)
				}
				stats.cycle(accepted)

				if once {
					pool.WaitAll()
					break
				}
				if drain.Draining() {
					break
				}
				// Aguarda o intervalo entre ciclos. O drainTicker só serve para
				// reavaliar drain/pausa: não deve disparar uma nova coleta na
				// fonte, preservando o contrato de polling a cada --interval.
				waitTimer := time.NewTimer(interval)
			wait:
				for {
					select {
					case <-ctx.Done():
						waitTimer.Stop()
						break loop
					case <-drain.drain:
						waitTimer.Stop()
						break loop
					case <-wake:
						waitTimer.Stop()
						break wait
					case <-drainTicker.C:
						if draining.Active(cfg.DataDir()) {
							waitTimer.Stop()
							break wait
						}
						continue
					case <-waitTimer.C:
						break wait
					}
				}
			}
			cleanupRT.BeginDrain()
			stopReason := "stopped"
			if ctx.Err() != nil {
				stopReason = "forced"
			} else if drained || drain.Draining() {
				stopReason = "drained"
			}
			_ = daemonevents.Emit(context.Background(), cfg, p.Telemetry, daemonevents.Event{
				Name: daemonevents.EventStopped,
				PID:  os.Getpid(),
				Meta: map[string]any{"reason": stopReason, "drained": drained},
			})
			if ctx.Err() != nil {
				fmt.Fprintln(logOut, "[daemon] drenagem forçada; encerrado")
				return fmt.Errorf("drenagem forçada")
			}
			if drained || drain.Draining() {
				fmt.Fprintln(logOut, "[daemon] drenado; encerrado")
			}
			if once && cycleFailures > 0 {
				return fmt.Errorf("%d tarefa(s) falharam", cycleFailures)
			}
			return nil
		},
	}

	cmd.Flags().IntVar(&workers, "workers", 0, "número de tarefas em paralelo (default do config)")
	cmd.Flags().IntVar(&controlWorkers, "control-workers", 0, "número de operações de controle em paralelo (default do config)")
	cmd.Flags().DurationVar(&interval, "interval", time.Minute, "intervalo entre varreduras da fonte")
	cmd.Flags().StringVar(&sourceName, "source", "", "fonte de tarefas")
	cmd.Flags().StringVar(&repoFlag, "repo", "", "repositório alvo (sobrepõe a tarefa)")
	cmd.Flags().StringVar(&engineName, "engine", "", "engine para todos os estágios")
	cmd.Flags().Float64Var(&budget, "budget", 0, "orçamento por tarefa em USD")
	cmd.Flags().BoolVar(&auto, "auto", false, "aprova gates automaticamente")
	cmd.Flags().BoolVar(&force, "force", false, "ignora deduplicação de tarefas concluídas/pausadas")
	cmd.Flags().BoolVar(&noWriteBack, "no-write-back", false, "não atualiza o estado na fonte")
	cmd.Flags().IntVar(&maxTasks, "max-tasks", 0, "máximo de tarefas enfileiradas por ciclo")
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSONL por tarefa")
	cmd.Flags().BoolVar(&once, "once", false, "executa um único ciclo e encerra")
	cmd.Flags().StringVar(&statusAddr, "status-addr", "", "endereço HTTP para /healthz e /status (ex.: 127.0.0.1:8787)")
	cmd.Flags().StringVar(&webhookAddr, "webhook-addr", "", "endereço HTTP para webhooks (github) - ex.: 127.0.0.1:8788")
	cmd.Flags().DurationVar(&drainTimeout, "drain-timeout", 0, "tempo máximo para drenar runs após SIGINT (default: defaults.drain_timeout; 5m sem o campo)")
	cmd.Flags().DurationVar(&pausePoll, "pause-poll", 10*time.Second, "intervalo de checagem da pausa global no modo idle")
	cmd.Flags().DurationVar(&drainPoll, "drain-poll", time.Second, "intervalo de checagem do estado de draining")
	cmd.AddCommand(newDaemonStartCommand(opts))
	cmd.AddCommand(newDaemonRestartCommand(opts))
	cmd.AddCommand(newDaemonStopCommand(opts))
	cmd.AddCommand(newDaemonPauseCommand(opts))
	cmd.AddCommand(newDaemonUnpauseCommand(opts))
	return cmd
}

func startDaemonStatus(ctx context.Context, addr string, stats *daemonStats, store *state.Store) (func(), string, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(stats.snapshot(store))
	})
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = server.Serve(listener)
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}
	return shutdown, listener.Addr().String(), nil
}

func startWebhookServer(ctx context.Context, addr string, handler http.Handler) (func(), string, error) {
	mux := http.NewServeMux()
	mux.Handle("/webhooks/github", handler)
	mux.Handle("/webhooks", handler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = server.Serve(listener)
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}
	return shutdown, listener.Addr().String(), nil
}

func daemonLogPath(cfg *config.Config) string {
	target, err := os.Readlink("/proc/self/fd/1")
	if err == nil && filepath.IsAbs(target) && !strings.HasPrefix(target, "/dev/") && !strings.HasPrefix(target, "pipe:") {
		return target
	}
	return filepath.Join(cfg.DataDir(), "daemon.log")
}

type drainOutcome int

const (
	drainCompleted drainOutcome = iota
	drainAborted
	drainForced
)

// deliveryPollLoopEnabled define se o loop de delivery é iniciado: `--once` e
// delivery.poll_interval <= 0 desligam também a reconciliação de PR mergeado.
func deliveryPollLoopEnabled(once bool, interval time.Duration) bool {
	return !once && interval > 0
}

// deliveryPollTick executa um tick do loop de delivery respeitando drain/ctx e
// delega o enfileiramento (passagem periódica + reconciliação de PR mergeado) a
// EnqueueDeliveryPolls.
func deliveryPollTick(ctx context.Context, cfg *config.Config, store *state.Store, ops *control.OperationStore, drainActive bool, now time.Time) (int, error) {
	if drainActive || ctx.Err() != nil {
		return 0, nil
	}
	return control.EnqueueDeliveryPolls(ctx, cfg, store, ops, now)
}

// runDeliveryPollLoop executa tick imediatamente e depois a cada interval até
// o contexto ser cancelado. interval <= 0, tick nil ou contexto já encerrado
// não iniciam o loop.
func runDeliveryPollLoop(ctx context.Context, interval time.Duration, tick func()) {
	if interval <= 0 || tick == nil || ctx.Err() != nil {
		return
	}
	tick()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

// waitDrain aguarda as runs, os jobs de cleanup e operações de controle em voo
// terminarem no próximo ponto de parada. Se o arquivo de drain for removido, aborta
// (reversível). Se o contexto for cancelado, retorna o caminho forçado.
func waitDrain(ctx context.Context, dataDir string, pool *runner.Pool, cleanupWorker *cleanup.Worker, executor *control.Executor, poll time.Duration) drainOutcome {
	if poll <= 0 {
		poll = time.Second
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if !draining.Active(dataDir) {
			cleanupWorker.AbortDrain()
			executor.AbortDrain()
			return drainAborted
		}
		// BeginDrain sincroniza com o claim do executor: só retorna true quando
		// não há operação em voo e nenhuma nova pode ser claimada.
		poolIdle := pool.Active() == 0
		cleanupIdle := cleanupWorker.BeginDrain()
		if poolIdle && cleanupIdle && executor.BeginDrain() {
			if err := draining.CommitActive(dataDir); err != nil {
				cleanupWorker.AbortDrain()
				executor.AbortDrain()
				return drainAborted
			}
			cleanupWorker.DiscardPending()
			return drainCompleted
		}
		select {
		case <-ctx.Done():
			return drainForced
		case <-ticker.C:
		}
	}
}
