package config

import (
	"strings"
	"testing"
)

func TestDefaultConfigYAMLContainsDeliveryMeta(t *testing.T) {
	for _, fragment := range []string{"pr_meta: fixed", "branch_prefix: aiw"} {
		if !strings.Contains(DefaultConfigYAML, fragment) {
			t.Fatalf("DefaultConfigYAML sem %q", fragment)
		}
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.Delivery.PRMeta != "fixed" || cfg.Delivery.PRMetaValue() != "fixed" {
		t.Fatalf("pr_meta = %q/%q", cfg.Delivery.PRMeta, cfg.Delivery.PRMetaValue())
	}
	if cfg.Delivery.BranchPrefix != "aiw" || cfg.Delivery.BranchPrefixValue() != "aiw" {
		t.Fatalf("branch_prefix = %q/%q", cfg.Delivery.BranchPrefix, cfg.Delivery.BranchPrefixValue())
	}
}

func TestDeliveryMetaAccessors(t *testing.T) {
	cases := []struct {
		meta   string
		prefix string
		wantM  string
		wantP  string
	}{
		{"", "", "fixed", "aiw"},
		{"fixed", "aiw", "fixed", "aiw"},
		{"AGENT", "TYPE", "agent", "type"},
		{" agent ", " type ", "agent", "type"},
		{"desconhecido", "desconhecido", "fixed", "aiw"},
	}
	for _, tc := range cases {
		d := DeliveryConfig{PRMeta: tc.meta, BranchPrefix: tc.prefix}
		if got := d.PRMetaValue(); got != tc.wantM {
			t.Fatalf("PRMetaValue(%q) = %q", tc.meta, got)
		}
		if got := d.BranchPrefixValue(); got != tc.wantP {
			t.Fatalf("BranchPrefixValue(%q) = %q", tc.prefix, got)
		}
	}
}

func TestValidateDeliveryMeta(t *testing.T) {
	valid := []DeliveryConfig{
		{},
		{PRMeta: "fixed", BranchPrefix: "aiw"},
		{PRMeta: "agent", BranchPrefix: "type"},
		{PRMeta: " AGENT ", BranchPrefix: " TYPE "},
	}
	for _, delivery := range valid {
		cfg := baseValidConfig()
		cfg.Delivery.PRMeta = delivery.PRMeta
		cfg.Delivery.BranchPrefix = delivery.BranchPrefix
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate(%+v) = %v", delivery, err)
		}
	}

	cfg := baseValidConfig()
	cfg.Delivery.PRMeta = "outro"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), `delivery.pr_meta inválido "outro" (use fixed ou agent)`) {
		t.Fatalf("validate pr_meta = %v", err)
	}

	cfg = baseValidConfig()
	cfg.Delivery.BranchPrefix = "outro"
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), `delivery.branch_prefix inválido "outro" (use aiw ou type)`) {
		t.Fatalf("validate branch_prefix = %v", err)
	}
}

func TestBaseValidConfigIncludesDeliveryDefaults(t *testing.T) {
	cfg := baseValidConfig()
	if cfg.Delivery.PRMeta != "fixed" || cfg.Delivery.BranchPrefix != "aiw" {
		t.Fatalf("defaults = %q/%q", cfg.Delivery.PRMeta, cfg.Delivery.BranchPrefix)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLegacyConfigWithoutDeliveryMetaKeysLoads(t *testing.T) {
	document := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
delivery:
  mode: local
`
	cfg, err := ParseBytes(t.TempDir(), []byte(document))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.Delivery.PRMeta != "fixed" || cfg.Delivery.BranchPrefix != "aiw" {
		t.Fatalf("defaults = %q/%q", cfg.Delivery.PRMeta, cfg.Delivery.BranchPrefix)
	}
	for _, warning := range unknownKeyWarnings(cfg) {
		if strings.Contains(warning, "pr_meta") || strings.Contains(warning, "branch_prefix") {
			t.Fatalf("warning inesperado: %s", warning)
		}
	}
}
