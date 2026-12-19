package cli

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestReviewMaxDiffBytesSummary(t *testing.T) {
	if got := reviewMaxDiffBytesSummary(nil); got != "defaults.review_max_diff_bytes: 60000 (default)" {
		t.Fatalf("nil: %q", got)
	}
	if got := reviewMaxDiffBytesSummary(&config.Config{}); got != "defaults.review_max_diff_bytes: 60000 (default)" {
		t.Fatalf("ausente: %q", got)
	}
	value := 1234
	cfg := &config.Config{Defaults: config.Defaults{ReviewMaxDiffBytes: &value}}
	if got := reviewMaxDiffBytesSummary(cfg); got != "defaults.review_max_diff_bytes: 1234 (config)" {
		t.Fatalf("config: %q", got)
	}
}

func TestDoctorPrintsReviewMaxDiffBytes(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		root := writeCLIConfig(t, doctorCodebaseConfig)
		initGitRepo(t, root)
		out, err := executeRoot(t, "--root", root, "doctor")
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		if !strings.Contains(out, "ok   defaults.review_max_diff_bytes: 60000 (default)") {
			t.Fatalf("doctor sem resumo default de review_max_diff_bytes:\n%s", out)
		}
	})

	t.Run("config", func(t *testing.T) {
		cfg := strings.Replace(doctorCodebaseConfig, "defaults:\n  engine: fake\n", "defaults:\n  engine: fake\n  review_max_diff_bytes: 12345\n", 1)
		root := writeCLIConfig(t, cfg)
		initGitRepo(t, root)
		out, err := executeRoot(t, "--root", root, "doctor")
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		if !strings.Contains(out, "ok   defaults.review_max_diff_bytes: 12345 (config)") {
			t.Fatalf("doctor sem resumo config de review_max_diff_bytes:\n%s", out)
		}
	})

	t.Run("zero falha", func(t *testing.T) {
		cfg := strings.Replace(doctorCodebaseConfig, "defaults:\n  engine: fake\n", "defaults:\n  engine: fake\n  review_max_diff_bytes: 0\n", 1)
		root := writeCLIConfig(t, cfg)
		initGitRepo(t, root)
		out, err := executeRoot(t, "--root", root, "doctor")
		if err == nil || !strings.Contains(err.Error(), "defaults.review_max_diff_bytes") {
			t.Fatalf("doctor deveria falhar com erro de review_max_diff_bytes; err=%v\n%s", err, out)
		}
	})
}
