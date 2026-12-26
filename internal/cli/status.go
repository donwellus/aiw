package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

func newStatusCommand(opts *rootOptions) *cobra.Command {
	var width int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status [run-id]",
		Short: "Mostra execuções em andamento ou o estado de uma execução",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				return err
			}
			if len(args) == 0 {
				if asJSON {
					return showActiveJSON(cmd, cfg, store)
				}
				return showActive(cmd, cfg, store, width)
			}
			run, err := pipeline.LoadRun(cfg, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				encoder := json.NewEncoder(out)
				encoder.SetIndent("", "  ")
				return encoder.Encode(map[string]any{
					"run":            run,
					"delivery_state": pipeline.DeriveDeliveryStateView(run),
				})
			}
			fmt.Fprintf(out, "run:      %s\n", run.ID)
			fmt.Fprintf(out, "status:   %s\n", run.Status)
			fmt.Fprintf(out, "estágio:  %s\n", run.Stage)
			if view := pipeline.DeriveDeliveryStateView(run); view != nil {
				fmt.Fprintf(out, "delivery: %s (%s)", view.Status, view.Owner)
				if view.WorktreeInUse {
					fmt.Fprintf(out, " [worktree em uso: %s]", view.WorktreeReason)
				}
				if view.Reason != "" && view.Reason != view.WorktreeReason {
					fmt.Fprintf(out, " — %s", view.Reason)
				}
				fmt.Fprintln(out)
			}
			fmt.Fprintf(out, "tarefa:   %s (%s)\n", run.Task.Title, run.Task.ExternalID)
			fmt.Fprintf(out, "repo:     %s\n", run.Repo)
			fmt.Fprintf(out, "branch:   %s\n", run.Branch)
			base := strings.TrimSpace(run.BaseBranch)
			if base == "" {
				base = "-"
			}
			fmt.Fprintf(out, "base:     %s\n", base)
			if run.StackParent != nil {
				fmt.Fprintf(out, "pai:      %s (run %s)\n", run.StackParent.TaskID, run.StackParent.RunID)
			}
			if strings.TrimSpace(run.StackRetargetBase) != "" {
				fmt.Fprintf(out, "stack_retarget_base: %s\n", run.StackRetargetBase)
			}
			if run.StackSyncPending {
				fmt.Fprintln(out, "stack_sync_pending: true")
			}
			if run.StackResumePending {
				fmt.Fprintln(out, "stack_resume_pending: true")
			}
			if run.StackMismerged {
				fmt.Fprintln(out, "stack_mismerged: true")
			}
			fmt.Fprintf(out, "worktree: %s\n", run.Worktree)
			fmt.Fprintf(out, "custo:    US$ %.4f (%d in / %d out tokens)\n", run.Usage.CostUSD, run.Usage.InputTokens, run.Usage.OutputTokens)
			if run.PRURL != "" {
				fmt.Fprintf(out, "PR:       %s\n", run.PRURL)
			}
			if run.Delivery != nil && !run.Delivery.NextPollAt.IsZero() {
				fmt.Fprintf(out, "próxima passagem: %s\n", run.Delivery.NextPollAt.UTC().Format(time.RFC3339))
			}
			if run.Error != "" {
				fmt.Fprintf(out, "erro:     %s\n", run.Error)
			}
			fmt.Fprintf(out, "artefatos: %s\n", filepath.Join(cfg.RunsDir(), run.ID))
			gatesLine := fmt.Sprintf("intake=%s spec=%s plan=%s", run.Gates["intake"], run.Gates["spec"], run.Gates["plan"])
			if sizeGate := run.Gates["size"]; sizeGate != "" {
				gatesLine += " size=" + sizeGate
			}
			fmt.Fprintf(out, "gates:    %s\n", gatesLine)

			fmt.Fprintln(out)
			writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(writer, "ESTÁGIO\tSTATUS\tENGINE\tRODADAS\tCUSTO")
			for _, stage := range run.Stages {
				fmt.Fprintf(writer, "%s\t%s\t%s\t%d\tUS$ %.4f\n", stage.Name, stage.Status, stage.Engine, stage.Rounds, stage.CostUSD)
			}
			writer.Flush()

			eventsPath := filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")
			if data, err := os.ReadFile(eventsPath); err == nil {
				lines := strings.Split(strings.TrimSpace(string(data)), "\n")
				start := 0
				if len(lines) > 12 {
					start = len(lines) - 12
				}
				fmt.Fprintln(out, "\núltimos eventos:")
				for _, line := range lines[start:] {
					fmt.Fprintf(out, "  %s\n", line)
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&width, "width", 0, "largura da tabela (0 = terminal)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "saída JSON com delivery_state")
	return cmd
}

func activeTaskRecords(store *state.Store) []state.TaskRecord {
	records := state.LatestByID(store.All())
	active := make([]state.TaskRecord, 0)
	for _, record := range records {
		switch record.Status {
		case "running", "queued", "blocked", "pr_open", "paused", "needs_approval", "needs_input", "waiting_network", "failed":
			active = append(active, record)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].UpdatedAt.After(active[j].UpdatedAt) })
	return active
}

func showActiveJSON(cmd *cobra.Command, cfg *config.Config, store *state.Store) error {
	active := activeTaskRecords(store)
	runs := make(map[string]*pipeline.RunState, len(active))
	for _, record := range active {
		if record.RunID == "" {
			continue
		}
		if run, err := pipeline.LoadRun(cfg, record.RunID); err == nil {
			runs[record.RunID] = run
		}
	}
	rows := statusRowsFromTasks(active, runs)
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item := map[string]any{
			"task_id":        row.ID,
			"status":         row.Status,
			"stage":          row.Stage,
			"delivery":       row.Delivery,
			"delivery_state": row.DeliveryState,
			"reason":         statusReasonText(row),
			"run_id":         row.RunID,
			"source":         row.Source,
			"pr":             row.PR,
			"title":          row.Title,
		}
		if row.DeliveryState != nil {
			item["delivery_owner"] = row.DeliveryState.Owner
			item["worktree_in_use"] = row.DeliveryState.WorktreeInUse
		}
		items = append(items, item)
	}
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	return encoder.Encode(map[string]any{"tasks": items})
}

func showActive(cmd *cobra.Command, cfg *config.Config, store *state.Store, width int) error {
	active := activeTaskRecords(store)
	out := cmd.OutOrStdout()
	if len(active) == 0 {
		fmt.Fprintln(out, "nenhuma tarefa em andamento (running/queued/blocked/pr_open/paused/needs_approval/needs_input/waiting_network/failed)")
		printCleanupStatus(out, cfg)
		return nil
	}
	runs := make(map[string]*pipeline.RunState, len(active))
	for _, record := range active {
		if record.RunID == "" {
			continue
		}
		if run, err := pipeline.LoadRun(cfg, record.RunID); err == nil {
			runs[record.RunID] = run
		}
	}
	rows := statusRowsFromTasks(active, runs)
	queuedControl := map[string]control.QueuedControl{}
	if operationStore, err := control.OpenOperationStore(cfg); err == nil {
		queuedControl = control.QueuedByRun(operationStore)
	}
	hasQueuedControl := false
	for i := range rows {
		info, ok := queuedControl[rows[i].RunID]
		if !ok {
			continue
		}
		rows[i].ControlQueued = true
		rows[i].ControlQueuedPosition = info.Position
		rows[i].ControlQueuedAction = info.Action
		rows[i].ControlQueuedOperationID = info.OperationID
		hasQueuedControl = true
	}
	if width <= 0 {
		width = terminalWidth(out)
	}
	renderStatusTable(out, rows, width)
	if hasQueuedControl {
		fmt.Fprintln(out, statusQueueLegend)
	}
	fmt.Fprintf(out, "\n%d tarefa(s) em andamento\n", len(active))
	waitingNetwork := 0
	for _, record := range active {
		if record.Status == "waiting_network" {
			waitingNetwork++
		}
	}
	if waitingNetwork > 0 {
		if info, ok := control.ReadDaemonInfo(cfg); ok && info.Network != nil {
			situation := "indisponível"
			if info.Network.Available {
				situation = "disponível"
			}
			fmt.Fprintf(out, "rede: %s", situation)
			if info.Network.LastError != "" && !info.Network.Available {
				fmt.Fprintf(out, " (%s)", info.Network.LastError)
			}
			if !info.Network.NextCheckAt.IsZero() && !info.Network.Available {
				fmt.Fprintf(out, "; próxima checagem em %s", time.Until(info.Network.NextCheckAt).Round(time.Second))
			}
			fmt.Fprintln(out)
		}
	}
	printCleanupStatus(out, cfg)
	return nil
}
