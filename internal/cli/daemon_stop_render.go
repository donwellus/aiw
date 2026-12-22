package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/donwellus/aiw/internal/daemonstop"
)

var (
	daemonStopObserveInterval   = 500 * time.Millisecond
	daemonStopHeartbeatInterval = 15 * time.Second
	// daemonStopOutputIsTerminal é variável para permitir injeção de TTY em testes.
	daemonStopOutputIsTerminal = func(out io.Writer) bool {
		file, ok := out.(*os.File)
		return ok && term.IsTerminal(int(file.Fd()))
	}
)

type daemonStopRenderer struct {
	out io.Writer
	tty bool
}

func (r *daemonStopRenderer) onEvent(event daemonstop.Event) {
	switch event.Kind {
	case daemonstop.EventSnapshot:
		r.renderSnapshot(event)
	case daemonstop.EventTransition:
		if event.Transition == nil {
			return
		}
		fmt.Fprintf(r.out, "run %s: %s -> %s\n", event.Transition.RunID, event.Transition.From, event.Transition.To)
	case daemonstop.EventHeartbeat:
		if !r.tty {
			return
		}
		fmt.Fprintf(r.out, "drain em andamento decorrido=%s\n", formatDaemonStopElapsed(event.Elapsed))
	}
}

func (r *daemonStopRenderer) renderSnapshot(event daemonstop.Event) {
	if event.Forced {
		fmt.Fprintf(r.out, "parando daemon pid=%d (--force)\n", event.PID)
	} else {
		fmt.Fprintf(r.out, "drenando daemon pid=%d timeout=%s\n", event.PID, event.Timeout)
	}
	if len(event.ActiveRuns) == 0 {
		fmt.Fprintln(r.out, "nenhuma run ativa")
		return
	}
	fmt.Fprintln(r.out)
	renderDaemonStopTable(r.out, event.ActiveRuns)
	if event.Forced {
		return
	}
	fmt.Fprintln(r.out)
	fmt.Fprintf(r.out, "aguardando a chamada de engine ou os testes em andamento; %d run(s)\n", len(event.ActiveRuns))
}

func renderDaemonStopTable(out io.Writer, runs []daemonstop.ActiveRun) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TAREFA\tRUN\tESTÁGIO\tSTATUS\tELAPSED\tDELIVERY")
	for _, run := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			daemonStopCell(run.TaskID),
			daemonStopCell(run.RunID),
			daemonStopCell(run.Stage),
			daemonStopCell(run.Status),
			daemonStopElapsedCell(run),
			daemonStopCell(run.Delivery),
		)
	}
	_ = tw.Flush()
}

func daemonStopCell(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

func daemonStopElapsedCell(run daemonstop.ActiveRun) string {
	if run.StageStartedAt == nil {
		return "-"
	}
	return formatDaemonStopElapsed(run.Elapsed)
}

// formatDaemonStopElapsed formata a duração como mm:ss ou h:mm:ss.
func formatDaemonStopElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int64(d / time.Second)
	hours := total / 3600
	minutes := (total % 3600) / 60
	seconds := total % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, seconds)
	}
	return fmt.Sprintf("%02d:%02d", minutes, seconds)
}

func printDaemonStopResult(out io.Writer, result *daemonstop.Result) {
	fmt.Fprintf(out, "daemon parado pid=%d drained=%t forced=%t timed_out=%t elapsed=%s removed_state=%t\n",
		result.PID, result.Drained, result.Forced, result.TimedOut, result.Elapsed, result.RemovedState)
}
