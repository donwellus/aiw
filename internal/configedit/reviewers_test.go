package configedit

import (
	"os"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func reviewersTestConfig(t *testing.T) *config.Config {
	t.Helper()
	return writeConfigContent(t, t.TempDir(), baseConfig+`delivery:
  merge: manual
`)
}

func applyReviewersPatch(t *testing.T, cfg *config.Config, patch Patch) string {
	t.Helper()
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "teste de reviewers",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAllowlistAcceptsReviewersList(t *testing.T) {
	cfg := reviewersTestConfig(t)
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{
		"delivery.reviewers":       []string{"alice", "bob"},
		"delivery.reviewers_count": int64(3),
	}}); err != nil {
		t.Fatalf("allowlist deveria aceitar lista: %v", err)
	}
}

func TestPreviewAndApplyReviewersAuto(t *testing.T) {
	cfg := reviewersTestConfig(t)
	content := applyReviewersPatch(t, cfg, Patch{Set: map[string]any{"delivery.reviewers": "auto"}})
	if !strings.Contains(content, "reviewers: auto") {
		t.Fatalf("escalar auto ausente:\n%s", content)
	}
	if strings.Contains(content, "- auto") {
		t.Fatalf("auto virou lista:\n%s", content)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Delivery.Reviewers.Auto {
		t.Fatalf("reviewers = %+v; esperado auto", reloaded.Delivery.Reviewers)
	}
}

func TestPreviewAndApplyReviewersList(t *testing.T) {
	cfg := reviewersTestConfig(t)
	content := applyReviewersPatch(t, cfg, Patch{Set: map[string]any{
		"delivery.reviewers": []string{"alice", "bob"},
	}})
	for _, fragment := range []string{"reviewers:", "- alice", "- bob"} {
		if !strings.Contains(content, fragment) {
			t.Fatalf("%q ausente:\n%s", fragment, content)
		}
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(reloaded.Delivery.Reviewers.Logins, ",") != "alice,bob" {
		t.Fatalf("logins = %v", reloaded.Delivery.Reviewers.Logins)
	}
}

func TestPreviewAndApplyReviewersPatchJSONList(t *testing.T) {
	cfg := reviewersTestConfig(t)
	patch, err := ParsePatchJSON([]byte(`{"set":{"delivery.reviewers":["alice","bob"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	content := applyReviewersPatch(t, cfg, patch)
	if !strings.Contains(content, "- alice") || !strings.Contains(content, "- bob") {
		t.Fatalf("lista ausente:\n%s", content)
	}
}

func TestPreviewRejectsReviewers(t *testing.T) {
	cases := []struct {
		name    string
		patch   Patch
		wantErr string
	}{
		{name: "time", patch: Patch{Set: map[string]any{"delivery.reviewers": []string{"org/team"}}}, wantErr: "delivery.reviewers"},
		{name: "escalar desconhecido", patch: Patch{Set: map[string]any{"delivery.reviewers": "all"}}, wantErr: "delivery.reviewers"},
		{name: "entrada vazia", patch: Patch{Set: map[string]any{"delivery.reviewers": []string{""}}}, wantErr: "delivery.reviewers"},
		{name: "contagem negativa", patch: Patch{Set: map[string]any{"delivery.reviewers_count": int64(-1)}}, wantErr: "delivery.reviewers_count"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := reviewersTestConfig(t)
			before, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := BuildPreview(cfg, nil, tc.patch); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v; esperado conter %q", err, tc.wantErr)
			}
			after, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("preview inválido alterou o config")
			}
		})
	}
}

func TestPreviewPreservesReviewersComments(t *testing.T) {
	content := baseConfig + `delivery:
  merge: manual
  # revisores do projeto
  reviewers: [alice] # inline
`
	cfg := writeConfigContent(t, t.TempDir(), content)
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.reviewers": "auto"}}); err != nil {
		t.Fatal(err)
	}
	got := applyReviewersPatch(t, cfg, Patch{Set: map[string]any{"delivery.reviewers": "auto"}})
	for _, fragment := range []string{"# revisores do projeto", "# inline", "reviewers: auto"} {
		if !strings.Contains(got, fragment) {
			t.Fatalf("%q ausente:\n%s", fragment, got)
		}
	}
}

func TestParseSetArgReviewers(t *testing.T) {
	cfg := reviewersTestConfig(t)
	cases := []struct {
		raw   string
		check func(any) bool
		ok    bool
	}{
		{raw: "delivery.reviewers=auto", ok: true, check: func(v any) bool { return v == "auto" }},
		{raw: "delivery.reviewers=Auto", ok: true, check: func(v any) bool { return v == "auto" }},
		{raw: "delivery.reviewers=[alice, bob]", ok: true, check: func(v any) bool {
			list, isList := v.([]string)
			return isList && len(list) == 2 && list[0] == "alice" && list[1] == "bob"
		}},
		{raw: `delivery.reviewers=["alice","bob"]`, ok: true, check: func(v any) bool {
			list, isList := v.([]string)
			return isList && len(list) == 2 && list[0] == "alice" && list[1] == "bob"
		}},
		{raw: "delivery.reviewers=[auto]", ok: true, check: func(v any) bool {
			list, isList := v.([]string)
			return isList && len(list) == 1 && list[0] == "auto"
		}},
		{raw: "delivery.reviewers=alice", ok: false},
		{raw: "delivery.reviewers=all", ok: false},
		{raw: "delivery.reviewers_count=-1", ok: true, check: func(v any) bool { return v == int64(-1) }},
	}
	for _, tc := range cases {
		_, value, err := ParseSetArg(cfg, tc.raw)
		if !tc.ok {
			if err == nil {
				t.Fatalf("%q deveria falhar", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		if tc.check != nil && !tc.check(value) {
			t.Fatalf("%q = %#v", tc.raw, value)
		}
	}
}
