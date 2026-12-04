package daemonstart

import (
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func testConfig() *config.Config {
	return &config.Config{
		Root:          "/tmp/bt-dualboot",
		Path:          "/tmp/bt-dualboot/.aiw/config.yaml",
		DefaultSource: "github",
		Defaults:      config.Defaults{Workers: 2},
		Sources: map[string]config.SourceConfig{
			"github": {Driver: "github", Repo: "owner/repo"},
			"folder": {Driver: "folder", Path: "./tasks"},
		},
	}
}

func TestBuildSpecDefault(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--root /tmp/bt-dualboot",
		"--config /tmp/bt-dualboot/.aiw/config.yaml",
		"daemon --workers 2 --interval 1m0s --source github",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecOptions(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{
		Workers:     3,
		Interval:    90 * time.Second,
		Source:      "github",
		Repo:        "/tmp/bt-dualboot",
		Engine:      "opencode",
		BudgetUSD:   3.5,
		MaxTasks:    5,
		CreatePR:    true,
		AutoApprove: true,
		NoWriteBack: true,
		Force:       true,
		StatusAddr:  "127.0.0.1:8788",
		WebhookAddr: "127.0.0.1:8789",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--workers 3",
		"--interval 1m30s",
		"--source github",
		"--repo /tmp/bt-dualboot",
		"--engine opencode",
		"--budget 3.5",
		"--max-tasks 5",
		"--pr",
		"--auto",
		"--no-write-back",
		"--force",
		"--status-addr 127.0.0.1:8788",
		"--webhook-addr 127.0.0.1:8789",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecRejectsWebhookForFolder(t *testing.T) {
	cfg := testConfig()
	if _, err := buildSpec(cfg, Options{Source: "folder", WebhookAddr: "127.0.0.1:8789"}); err == nil {
		t.Fatal("webhook em folder deveria falhar")
	}
}
