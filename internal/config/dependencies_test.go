package config

import (
	"strings"
	"testing"
)

func TestDependenciesStartAfterDefaultsAndValues(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Dependencies.StartAfter != "done" || cfg.Dependencies.StartAfterValue() != "done" {
		t.Fatalf("default = %q/%q", cfg.Dependencies.StartAfter, cfg.Dependencies.StartAfterValue())
	}
	if got := (DependenciesConfig{}).StartAfterValue(); got != "done" {
		t.Fatalf("StartAfterValue vazio = %q", got)
	}

	cases := []struct {
		input string
		want  string
	}{
		{"done", "done"},
		{" PR_OPEN ", "pr_open"},
		{"Pr_Approved", "pr_approved"},
		{"", "done"},
	}
	for _, tc := range cases {
		root := writeConfig(t, "dependencies:\n  start_after: \""+tc.input+"\"\n")
		loaded, err := Load(root, "")
		if err != nil {
			t.Fatalf("Load(%q): %v", tc.input, err)
		}
		if loaded.Dependencies.StartAfter != tc.want || loaded.Dependencies.StartAfterValue() != tc.want {
			t.Fatalf("start_after(%q) = %q/%q, esperado %q", tc.input, loaded.Dependencies.StartAfter, loaded.Dependencies.StartAfterValue(), tc.want)
		}
	}
}

func TestDependenciesStartAfterInvalidFailsLoadAndParse(t *testing.T) {
	for _, body := range []string{
		"dependencies:\n  start_after: banana\n",
		"dependencies:\n  start_after: \" MERGED \"\n",
	} {
		root := writeConfig(t, body)
		if _, err := Load(root, ""); err == nil || !strings.Contains(err.Error(), "dependencies.start_after") {
			t.Fatalf("Load(%q) err = %v", body, err)
		}
		if _, err := ParseBytes(t.TempDir(), []byte(body)); err == nil || !strings.Contains(err.Error(), "dependencies.start_after") {
			t.Fatalf("ParseBytes(%q) err = %v", body, err)
		}
	}
	if _, err := NormalizeStartAfter("banana"); err == nil || !strings.Contains(err.Error(), "dependencies.start_after") {
		t.Fatalf("NormalizeStartAfter inválido = %v", err)
	}
}
