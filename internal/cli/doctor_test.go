package cli

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/install"
)

func TestCoordinatorWarning(t *testing.T) {
	tests := []struct {
		name      string
		status    install.Status
		want      []string
		wantEmpty bool
	}{
		{
			name:   "ausente",
			status: install.Status{},
			want:   []string{"ausente", "aiw install opencode"},
		},
		{
			name:   "sem versão",
			status: install.Status{Installed: true, Current: false},
			want:   []string{"sem versão", "aiw install opencode --force"},
		},
		{
			name:   "desatualizado",
			status: install.Status{Installed: true, Version: "9", ExpectedVersion: "10", Current: false},
			want:   []string{"v9", "v10", "aiw install opencode --force"},
		},
		{
			name:      "atualizado",
			status:    install.Status{Installed: true, Version: "10", ExpectedVersion: "10", Current: true},
			wantEmpty: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message := coordinatorWarning(tt.status)
			if tt.wantEmpty {
				if message != "" {
					t.Fatalf("message = %q, esperado vazio", message)
				}
				return
			}
			for _, fragment := range tt.want {
				if !strings.Contains(message, fragment) {
					t.Fatalf("mensagem %q não contém %q", message, fragment)
				}
			}
		})
	}
}
