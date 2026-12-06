package daemonevents

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestAppendWritesJSONL(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	if err := Append(cfg, Event{Name: EventStarted, PID: 123}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{EventStarted, `"pid":123`, `"time"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("arquivo sem %q: %s", want, text)
		}
	}
}

func TestEmitRecordsTelemetry(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	recorder := telemetry.NewRecorder()
	if err := Emit(context.Background(), cfg, recorder, Event{Name: EventDraining, PID: 5}); err != nil {
		t.Fatal(err)
	}
	traces := recorder.Traces()
	if len(traces) != 1 || traces[0].Info.Name != EventDraining {
		t.Fatalf("traces = %+v", traces)
	}
	if len(traces[0].Events) != 1 || traces[0].Events[0].Name != EventDraining {
		t.Fatalf("events = %+v", traces[0].Events)
	}
}

func TestRecordWithConfig(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	if err := RecordWithConfig(context.Background(), cfg, Event{Name: EventStopped, PID: 9}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(Path(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), EventStopped) {
		t.Fatalf("arquivo = %s", data)
	}
}
