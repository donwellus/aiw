package config

import (
	"strings"
	"testing"
)

func TestDeliveryGuidedRoundsDefaultsAndValidation(t *testing.T) {
	base := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: folder
`
	cfg, err := ParseBytes(t.TempDir(), []byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delivery.GuidedRoundsValue() != 1 {
		t.Fatalf("guided_rounds default = %d, esperado 1", cfg.Delivery.GuidedRoundsValue())
	}
	if cfg.Delivery.MaxFixRounds != 3 || cfg.Delivery.ConflictMaxRounds != 2 {
		t.Fatalf("defaults alterados: max_fix=%d conflict=%d", cfg.Delivery.MaxFixRounds, cfg.Delivery.ConflictMaxRounds)
	}
	if _, err := ParseBytes(t.TempDir(), []byte(base+"delivery:\n  guided_rounds: 0\n")); err != nil {
		t.Fatal(err)
	}
	cfg, err = ParseBytes(t.TempDir(), []byte(base+"delivery:\n  guided_rounds: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delivery.GuidedRoundsValue() != 2 {
		t.Fatalf("guided_rounds = %d", cfg.Delivery.GuidedRoundsValue())
	}
	if _, err := ParseBytes(t.TempDir(), []byte(base+"delivery:\n  guided_rounds: -1\n")); err == nil || !strings.Contains(err.Error(), "delivery.guided_rounds") {
		t.Fatalf("negativo deveria falhar citando delivery.guided_rounds: %v", err)
	}
}
