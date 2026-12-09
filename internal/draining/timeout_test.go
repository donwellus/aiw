package draining

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResolveTimeout(t *testing.T) {
	cases := []struct {
		name          string
		explicit      time.Duration
		explicitSet   bool
		configured    time.Duration
		configuredSet bool
		fallback      time.Duration
		want          time.Duration
		wantOrigin    string
	}{
		{
			name:          "flag vence config",
			explicit:      2 * time.Minute,
			explicitSet:   true,
			configured:    10 * time.Minute,
			configuredSet: true,
			fallback:      5 * time.Minute,
			want:          2 * time.Minute,
			wantOrigin:    OriginFlag,
		},
		{
			name:        "flag zero explícita",
			explicit:    0,
			explicitSet: true,
			configured:  10 * time.Minute,
			fallback:    5 * time.Minute,
			want:        0,
			wantOrigin:  OriginFlag,
		},
		{
			name:          "config vence fallback",
			configured:    10 * time.Minute,
			configuredSet: true,
			fallback:      5 * time.Minute,
			want:          10 * time.Minute,
			wantOrigin:    OriginConfig,
		},
		{
			name:       "fallback",
			fallback:   5 * time.Minute,
			want:       5 * time.Minute,
			wantOrigin: OriginDefault,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, origin := ResolveTimeout(tc.explicit, tc.explicitSet, tc.configured, tc.configuredSet, tc.fallback)
			if got != tc.want || origin != tc.wantOrigin {
				t.Fatalf("(%s, %s), quer (%s, %s)", got, origin, tc.want, tc.wantOrigin)
			}
		})
	}
}

func TestStateTimeoutFieldsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	state := State{
		PID:           42,
		RequestedAt:   time.Now().UTC(),
		Reason:        "stop",
		Timeout:       "10m0s",
		TimeoutOrigin: OriginConfig,
	}
	if err := Write(dir, state); err != nil {
		t.Fatal(err)
	}
	got, ok := Read(dir)
	if !ok {
		t.Fatal("estado deveria existir")
	}
	if got.Timeout != "10m0s" || got.TimeoutOrigin != OriginConfig {
		t.Fatalf("timeout = %q origin = %q", got.Timeout, got.TimeoutOrigin)
	}
}

func TestReadLegacyStateWithoutTimeoutFields(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Path(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"pid":42,"requested_at":"2026-01-01T00:00:00Z","deadline_at":"2026-01-01T00:05:00Z","reason":"stop"}`
	if err := os.WriteFile(Path(dir), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := Read(dir)
	if !ok {
		t.Fatal("estado antigo deveria ser lido")
	}
	if got.Timeout != "" || got.TimeoutOrigin != "" {
		t.Fatalf("campos novos = %q/%q, quer vazios", got.Timeout, got.TimeoutOrigin)
	}
	if !Active(dir) {
		t.Fatal("estado antigo deveria continuar ativo")
	}
}
