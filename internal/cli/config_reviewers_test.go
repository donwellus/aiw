package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/configedit"
)

func TestConfigPreviewReviewers(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)

	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "delivery.reviewers=auto", "--json")
	if err != nil {
		t.Fatalf("preview auto: %v\n%s", err, out)
	}
	var preview configedit.Preview
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Patch.Set["delivery.reviewers"] != "auto" {
		t.Fatalf("patch = %#v", preview.Patch.Set)
	}
	if !strings.Contains(preview.Diff, "+  reviewers: auto") {
		t.Fatalf("diff sem escalar auto:\n%s", preview.Diff)
	}

	out, _, err = runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "delivery.reviewers=[alice,bob]", "--json")
	if err != nil {
		t.Fatalf("preview lista: %v\n%s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "+  reviewers:") || !strings.Contains(preview.Diff, "+    - alice") {
		t.Fatalf("diff sem lista:\n%s", preview.Diff)
	}

	if _, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "delivery.reviewers=[org/team]", "--json"); err == nil {
		t.Fatal("time deveria ser rejeitado no preview")
	}
}
