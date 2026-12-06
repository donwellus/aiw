package cli

import (
	"strings"
	"testing"
)

func TestResolveControlWorkers(t *testing.T) {
	tests := []struct {
		name      string
		changed   bool
		flagValue int
		cfgValue  int
		want      int
		wantErr   string
	}{
		{name: "flag ausente usa config padrão", changed: false, flagValue: 0, cfgValue: 1, want: 1},
		{name: "flag ausente usa config", changed: false, flagValue: 0, cfgValue: 5, want: 5},
		{name: "flag ausente com config inválido usa 1", changed: false, flagValue: 0, cfgValue: 0, want: 1},
		{name: "flag zero é erro", changed: true, flagValue: 0, cfgValue: 5, wantErr: "--control-workers precisa ser >= 1"},
		{name: "flag negativa é erro", changed: true, flagValue: -1, cfgValue: 5, wantErr: "--control-workers precisa ser >= 1"},
		{name: "flag sobrepõe config", changed: true, flagValue: 3, cfgValue: 5, want: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveControlWorkers(test.changed, test.flagValue, test.cfgValue)
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("err = %v, esperado %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err inesperado: %v", err)
			}
			if got != test.want {
				t.Fatalf("resolveControlWorkers = %d, esperado %d", got, test.want)
			}
		})
	}
}

func TestResolveControlWorkersMessage(t *testing.T) {
	_, err := resolveControlWorkers(true, 0, 1)
	if err == nil || !strings.Contains(err.Error(), "--control-workers precisa ser >= 1") {
		t.Fatalf("mensagem inesperada: %v", err)
	}
}
