package daemonevents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func writeRawEvents(t *testing.T, cfg *config.Config, content string) {
	t.Helper()
	path := Path(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStoppedSince(t *testing.T) {
	since := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	t.Run("config nil", func(t *testing.T) {
		if StoppedSince(nil, 10, since) {
			t.Fatal("cfg nil deveria retornar false")
		}
	})

	t.Run("arquivo ausente", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if StoppedSince(cfg, 10, since) {
			t.Fatal("arquivo ausente deveria retornar false")
		}
	})

	t.Run("pid invalido", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if StoppedSince(cfg, 0, since) {
			t.Fatal("pid <= 0 deveria retornar false")
		}
	})

	t.Run("evento posterior", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if err := Append(cfg, Event{Name: EventStopped, PID: 10, Time: since.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if !StoppedSince(cfg, 10, since) {
			t.Fatal("evento posterior deveria retornar true")
		}
	})

	t.Run("evento no instante do pedido", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if err := Append(cfg, Event{Name: EventStopped, PID: 10, Time: since}); err != nil {
			t.Fatal(err)
		}
		if !StoppedSince(cfg, 10, since) {
			t.Fatal("evento igual a since deveria retornar true")
		}
	})

	t.Run("evento anterior", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if err := Append(cfg, Event{Name: EventStopped, PID: 10, Time: since.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if StoppedSince(cfg, 10, since) {
			t.Fatal("evento anterior deveria retornar false")
		}
	})

	t.Run("pid diferente", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if err := Append(cfg, Event{Name: EventStopped, PID: 11, Time: since.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if StoppedSince(cfg, 10, since) {
			t.Fatal("evento de outro PID deveria retornar false")
		}
	})

	t.Run("nome diferente", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		if err := Append(cfg, Event{Name: EventStarted, PID: 10, Time: since.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if StoppedSince(cfg, 10, since) {
			t.Fatal("evento de outro nome deveria retornar false")
		}
	})

	t.Run("timestamp zero", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		writeRawEvents(t, cfg, `{"name":"daemon.stopped","pid":10}`+"\n")
		if StoppedSince(cfg, 10, since) {
			t.Fatal("evento sem timestamp deveria retornar false")
		}
	})

	t.Run("linhas invalidas intercaladas", func(t *testing.T) {
		cfg := &config.Config{Root: t.TempDir()}
		valid := fmt.Sprintf(`{"time":%q,"name":"daemon.stopped","pid":10}`, since.Add(time.Minute).Format(time.RFC3339))
		content := "\nnot-json\n{\"name\":\n" + valid + "\nlinha parcial"
		writeRawEvents(t, cfg, content)
		if !StoppedSince(cfg, 10, since) {
			t.Fatal("linhas inválidas não deveriam impedir o evento válido")
		}
	})
}
