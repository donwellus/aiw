package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/daemonstop"
)

func TestDaemonStopRenderTable(t *testing.T) {
	started := time.Now().Add(-2 * time.Minute)
	var out bytes.Buffer
	renderer := &daemonStopRenderer{out: &out}
	renderer.onEvent(daemonstop.Event{
		Kind:    daemonstop.EventSnapshot,
		PID:     123,
		Timeout: 5 * time.Minute,
		ActiveRuns: []daemonstop.ActiveRun{
			{
				RunID: "run-a", TaskID: "task-a", Stage: "implement", Status: "running",
				StageStartedAt: &started, Elapsed: 2*time.Minute + 14*time.Second, Delivery: "pr_open",
			},
			{RunID: "run-b", TaskID: "task-b", Status: "queued"},
		},
	})
	got := out.String()
	for _, want := range []string{
		"drenando daemon pid=123", "timeout=5m0s",
		"TAREFA", "RUN", "ESTÁGIO", "STATUS", "ELAPSED", "DELIVERY",
		"task-a", "run-a", "implement", "running", "02:14", "pr_open",
		"task-b", "run-b", "queued",
		"aguardando a chamada de engine ou os testes em andamento; 2 run(s)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("saída sem %q:\n%s", want, got)
		}
	}
	var rowB string
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "task-b") {
			rowB = line
			break
		}
	}
	if rowB == "" {
		t.Fatalf("linha de task-b ausente:\n%s", got)
	}
	if strings.Count(rowB, "-") < 3 {
		t.Fatalf("valores desconhecidos deveriam ser '-': %q", rowB)
	}
}

func TestDaemonStopRenderNoRuns(t *testing.T) {
	var out bytes.Buffer
	renderer := &daemonStopRenderer{out: &out}
	renderer.onEvent(daemonstop.Event{Kind: daemonstop.EventSnapshot, PID: 123, Timeout: time.Minute})
	got := out.String()
	if !strings.Contains(got, "nenhuma run ativa") {
		t.Fatalf("saída sem 'nenhuma run ativa':\n%s", got)
	}
	if strings.Contains(got, "TAREFA") {
		t.Fatalf("não deveria haver tabela:\n%s", got)
	}
}

func TestDaemonStopRenderForce(t *testing.T) {
	var out bytes.Buffer
	renderer := &daemonStopRenderer{out: &out}
	renderer.onEvent(daemonstop.Event{
		Kind:       daemonstop.EventSnapshot,
		PID:        42,
		Forced:     true,
		ActiveRuns: []daemonstop.ActiveRun{{RunID: "run-a", TaskID: "task-a", Stage: "implement", Status: "running"}},
	})
	got := out.String()
	if !strings.Contains(got, "parando daemon pid=42 (--force)") {
		t.Fatalf("cabeçalho de force ausente:\n%s", got)
	}
	if !strings.Contains(got, "TAREFA") {
		t.Fatalf("tabela ausente:\n%s", got)
	}
	if strings.Contains(got, "aguardando a chamada") {
		t.Fatalf("force não deveria imprimir linha de espera:\n%s", got)
	}
}

func TestDaemonStopRenderTransition(t *testing.T) {
	var out bytes.Buffer
	renderer := &daemonStopRenderer{out: &out}
	transition := &daemonstop.StageTransition{RunID: "run-a", TaskID: "task-a", From: "intake", To: "requirements"}
	renderer.onEvent(daemonstop.Event{Kind: daemonstop.EventTransition, Transition: transition})
	if got := out.String(); got != "run run-a: intake -> requirements\n" {
		t.Fatalf("saída = %q", got)
	}
}

func TestDaemonStopRenderHeartbeatTTY(t *testing.T) {
	t.Run("tty", func(t *testing.T) {
		var out bytes.Buffer
		renderer := &daemonStopRenderer{out: &out, tty: true}
		renderer.onEvent(daemonstop.Event{Kind: daemonstop.EventHeartbeat, Elapsed: 15 * time.Second})
		got := out.String()
		if !strings.Contains(got, "decorrido=00:15") {
			t.Fatalf("heartbeat ausente:\n%s", got)
		}
		if strings.Contains(got, "\r") || strings.Contains(got, "\x1b[") {
			t.Fatalf("heartbeat não pode ter CR/ANSI: %q", got)
		}
	})

	t.Run("sem tty", func(t *testing.T) {
		var out bytes.Buffer
		renderer := &daemonStopRenderer{out: &out, tty: false}
		renderer.onEvent(daemonstop.Event{Kind: daemonstop.EventHeartbeat, Elapsed: 15 * time.Second})
		if out.Len() != 0 {
			t.Fatalf("sem TTY não deveria emitir heartbeat: %q", out.String())
		}
	})
}

func TestFormatDaemonStopElapsed(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{2*time.Minute + 14*time.Second, "02:14"},
		{time.Hour + 2*time.Minute + 3*time.Second, "1:02:03"},
		{0, "00:00"},
		{-time.Second, "00:00"},
	}
	for _, tc := range cases {
		if got := formatDaemonStopElapsed(tc.in); got != tc.want {
			t.Fatalf("formatDaemonStopElapsed(%s) = %q, quer %q", tc.in, got, tc.want)
		}
	}
}
