package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func findToolDefinition(name string) map[string]any {
	for _, tool := range toolDefinitions(true) {
		if tool["name"] == name {
			return tool
		}
	}
	return nil
}

func TestDaemonStopSchemaWithoutDefaultTimeout(t *testing.T) {
	tool := findToolDefinition("daemon_stop")
	if tool == nil {
		t.Fatal("daemon_stop ausente")
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	timeout, _ := properties["timeout_seconds"].(map[string]any)
	if timeout == nil {
		t.Fatal("timeout_seconds ausente")
	}
	if _, ok := timeout["default"]; ok {
		t.Fatalf("timeout_seconds não deveria anunciar default: %v", timeout)
	}
	if timeout["minimum"] != 10 || timeout["maximum"] != 3600 {
		t.Fatalf("limites = %v/%v", timeout["minimum"], timeout["maximum"])
	}
	description, _ := tool["description"].(string)
	if !strings.Contains(description, "defaults.drain_timeout") {
		t.Fatalf("descrição sem config: %q", description)
	}
}

func TestDaemonStopOptions(t *testing.T) {
	cases := []struct {
		name        string
		args        daemonStopArgs
		wantTimeout time.Duration
		wantForce   bool
	}{
		{name: "ausente", args: daemonStopArgs{}, wantTimeout: 0},
		{name: "zero", args: daemonStopArgs{TimeoutSeconds: 0}, wantTimeout: 0},
		{name: "negativo", args: daemonStopArgs{TimeoutSeconds: -1}, wantTimeout: 0},
		{name: "explícito", args: daemonStopArgs{TimeoutSeconds: 60}, wantTimeout: time.Minute},
		{name: "force", args: daemonStopArgs{Force: true}, wantTimeout: 0, wantForce: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := daemonStopOptions(tc.args)
			if options.Timeout != tc.wantTimeout || options.Force != tc.wantForce {
				t.Fatalf("options = %+v", options)
			}
		})
	}
}

func TestBuildDaemonRestartArgv(t *testing.T) {
	cfg := &config.Config{Root: "/tmp/project", Path: "/tmp/project/.aiw/config.yaml"}

	argv := buildDaemonRestartArgv(cfg, "rs-1", daemonRestartArgs{})
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "--timeout") {
		t.Fatalf("argv sem timeout_seconds não deveria ter --timeout: %v", argv)
	}
	for _, want := range []string{"--root /tmp/project", "--config /tmp/project/.aiw/config.yaml", "daemon restart --request rs-1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv sem %q: %v", want, argv)
		}
	}

	argv = buildDaemonRestartArgv(cfg, "rs-2", daemonRestartArgs{
		Workers:         3,
		IntervalSeconds: 30,
		Engine:          "claude",
		BudgetUSD:       2.5,
		MaxTasks:        4,
		Source:          "folder",
		Force:           true,
		TimeoutSeconds:  90,
	})
	joined = strings.Join(argv, " ")
	for _, want := range []string{
		"--timeout 1m30s", "--workers 3", "--interval 30s",
		"--source folder", "--engine claude", "--budget 2.5", "--max-tasks 4", "--force",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv sem %q: %v", want, argv)
		}
	}
}
