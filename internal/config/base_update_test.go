package config

import (
	"strings"
	"testing"
)

func TestBaseUpdateConfigPresenceAndValues(t *testing.T) {
	for _, value := range []string{"wait", "on_advance", "when_approved", " ON_ADVANCE ", "When_Approved"} {
		raw := "tasks:\n  driver: folder\ndelivery:\n  base_update:\n    default_branch: \"" + value + "\"\n    stacked: \"" + value + "\"\n"
		cfg, err := ParseBytes(t.TempDir(), []byte(raw))
		if err != nil {
			t.Fatalf("ParseBytes(%q): %v", value, err)
		}
		for _, kind := range []string{BaseUpdateKindDefaultBranch, BaseUpdateKindStacked} {
			policy, defined := cfg.Delivery.BaseUpdatePolicy(kind)
			if !defined || policy != strings.ToLower(strings.TrimSpace(value)) {
				t.Fatalf("%s policy=%q defined=%v", kind, policy, defined)
			}
		}
	}
	for _, kind := range []string{"default_branch", "stacked"} {
		for _, rawValue := range []string{"banana", `""`, "null"} {
			raw := "tasks:\n  driver: folder\ndelivery:\n  base_update:\n    " + kind + ": " + rawValue + "\n"
			cfg, err := ParseBytes(t.TempDir(), []byte(raw))
			if rawValue == "null" {
				if err != nil {
					t.Fatalf("%s null não deveria falhar: %v", kind, err)
				}
				_, defined := cfg.Delivery.BaseUpdatePolicy(kind)
				if defined {
					t.Fatalf("%s null deveria ser ausente", kind)
				}
				continue
			}
			if err == nil {
				t.Fatalf("%s=%s deveria falhar", kind, rawValue)
			}
			if !strings.Contains(err.Error(), "delivery.base_update."+kind) {
				t.Fatalf("erro sem path completo: %v", err)
			}
		}
	}
	for _, raw := range []string{
		"tasks:\n  driver: folder\ndelivery:\n  base_update: {}\n",
		"tasks:\n  driver: folder\ndelivery:\n  base_update: null\n",
		"tasks:\n  driver: folder\n",
	} {
		cfg, err := ParseBytes(t.TempDir(), []byte(raw))
		if err != nil {
			t.Fatalf("ParseBytes: %v", err)
		}
		for _, kind := range []string{BaseUpdateKindDefaultBranch, BaseUpdateKindStacked} {
			if _, defined := cfg.Delivery.BaseUpdatePolicy(kind); defined {
				t.Fatalf("%s deveria ser ausente em %q", kind, raw)
			}
		}
	}
}
