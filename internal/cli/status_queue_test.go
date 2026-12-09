package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/state"
)

func writeControlOperation(t *testing.T, cfg *config.Config, id, action, runID, status string, requestedAt time.Time) {
	t.Helper()
	dir := filepath.Join(cfg.DataDir(), "control", "operations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(control.Operation{
		ID: id, Action: action, RunID: runID, Status: status, RequestedAt: requestedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func runShowActive(t *testing.T, cfg *config.Config, records ...state.TaskRecord) string {
	t.Helper()
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if err := store.Put(record); err != nil {
			t.Fatal(err)
		}
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := showActive(cmd, cfg, store, 300); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestShowActiveNoQueuedControl(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
		state.TaskRecord{Source: "folder", ID: "task-network", Status: "waiting_network", RunID: "run-network"},
	)
	if strings.ContainsRune(text, '¹') || strings.Contains(text, statusQueueLegend) {
		t.Fatalf("saída sem operações não deveria ter sufixo/legenda:\n%s", text)
	}
	if !strings.Contains(text, "failed") || !strings.Contains(text, "waiting_network") {
		t.Fatalf("status base ausente:\n%s", text)
	}
}

func TestShowActiveOneQueuedControl(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	writeControlOperation(t, cfg, "op-a", control.ActionResume, "run-failed", control.StatusQueued, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
	)
	if !strings.Contains(text, "failed¹") {
		t.Fatalf("status sem sufixo ¹:\n%s", text)
	}
	if !strings.Contains(text, statusQueueLegend) {
		t.Fatalf("legenda ausente:\n%s", text)
	}
}

func TestShowActiveTwoQueuedControls(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperation(t, cfg, "op-a", control.ActionResume, "run-failed", control.StatusQueued, t1)
	writeControlOperation(t, cfg, "op-b", control.ActionResume, "run-network", control.StatusQueued, t1.Add(time.Minute))
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
		state.TaskRecord{Source: "folder", ID: "task-network", Status: "waiting_network", RunID: "run-network"},
	)
	if !strings.Contains(text, "failed¹") || !strings.Contains(text, "waiting_network²") {
		t.Fatalf("sufixos esperados ausentes:\n%s", text)
	}
	if !strings.Contains(text, statusQueueLegend) {
		t.Fatalf("legenda ausente:\n%s", text)
	}
}

func TestShowActiveNinthQueuedControl(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 8; i++ {
		writeControlOperation(t, cfg, fmt.Sprintf("op-other-%d", i), control.ActionResume, fmt.Sprintf("run-other-%d", i), control.StatusQueued, base.Add(time.Duration(i)*time.Minute))
	}
	writeControlOperation(t, cfg, "op-target", control.ActionResume, "run-failed", control.StatusQueued, base.Add(9*time.Minute))
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
	)
	if !strings.Contains(text, "failed⁹") {
		t.Fatalf("status sem sufixo ⁹:\n%s", text)
	}
}

func TestShowActiveTenthQueuedControlUsesStar(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 9; i++ {
		writeControlOperation(t, cfg, fmt.Sprintf("op-other-%d", i), control.ActionResume, fmt.Sprintf("run-other-%d", i), control.StatusQueued, base.Add(time.Duration(i)*time.Minute))
	}
	writeControlOperation(t, cfg, "op-target", control.ActionResume, "run-failed", control.StatusQueued, base.Add(10*time.Minute))
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
	)
	if !strings.Contains(text, "failed*") {
		t.Fatalf("posição 10 deveria usar *:\n%s", text)
	}
	if strings.Contains(text, "failed¹⁰") {
		t.Fatalf("posição 10 não deveria usar dígitos:\n%s", text)
	}
}

func TestShowActiveSkipsRunningControl(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	writeControlOperation(t, cfg, "op-running", control.ActionResume, "run-failed", control.StatusRunning, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	text := runShowActive(t, cfg,
		state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed"},
	)
	if strings.ContainsRune(text, '¹') || strings.ContainsRune(text, '*') || strings.Contains(text, statusQueueLegend) {
		t.Fatalf("operação running não deveria sufixar:\n%s", text)
	}
	if !strings.Contains(text, "failed") {
		t.Fatalf("status base ausente:\n%s", text)
	}
}

func TestStatusCellValueUnknownPosition(t *testing.T) {
	got := statusCellValue(statusRow{Status: "failed", ControlQueued: true, ControlQueuedPosition: 0})
	if got != "failed*" {
		t.Fatalf("statusCellValue = %q, esperado failed*", got)
	}
	if got := statusCellValue(statusRow{Status: "failed"}); got != "failed" {
		t.Fatalf("statusCellValue sem fila = %q", got)
	}
}

func TestRenderStatusTableQueueSuffixWidths(t *testing.T) {
	rows := []statusRow{
		{ID: "1", Status: "waiting_network", Stage: "test", Title: "Rede", ControlQueued: true, ControlQueuedPosition: 2},
		{ID: "2", Status: "failed", Stage: "implement", Title: "Falhou", ControlQueued: true, ControlQueuedPosition: 10},
	}
	for _, width := range []int{80, 120, 200} {
		var out strings.Builder
		renderStatusTable(&out, rows, width)
		text := out.String()
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		if len(lines) != 3 {
			t.Fatalf("largura %d: esperava header + 2 linhas, obtive %d:\n%s", width, len(lines), text)
		}
		if !strings.Contains(text, "waiting_network²") || !strings.Contains(text, "failed*") {
			t.Fatalf("largura %d: sufixos ausentes:\n%s", width, text)
		}
		if strings.Contains(text, "FILA") {
			t.Fatalf("largura %d: coluna FILA não deveria existir:\n%s", width, text)
		}
		for _, line := range lines {
			if utf8.RuneCountInString(line) > width {
				t.Fatalf("largura %d: linha excede (%d): %q", width, utf8.RuneCountInString(line), line)
			}
		}
	}
}
