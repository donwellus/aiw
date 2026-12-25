package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestRenderScopeVisibility(t *testing.T) {
	base := sampleReport()
	base.Tasks[0].Scope = &pipeline.ScopeState{
		Class:  pipeline.ScopeBounded,
		Reason: "ajuste no fluxo existente",
		Origin: pipeline.ScopeOriginIntake,
		Mode:   pipeline.ScopeModeShortcut,
	}

	formats := []Format{FormatJSON, FormatYAML, FormatMD, FormatHTML, FormatTable}
	for _, format := range formats {
		var out bytes.Buffer
		if err := RenderWithOptions(&out, format, base, RenderOptions{Width: 200}); err != nil {
			t.Fatalf("Render(%s): %v", format, err)
		}
		got := out.String()
		if !strings.Contains(got, pipeline.ScopeBounded) {
			t.Fatalf("formato %s sem classe de escopo:\n%s", format, got)
		}
		if format != FormatTable && !strings.Contains(got, "ajuste no fluxo existente") {
			t.Fatalf("formato %s sem motivo:\n%s", format, got)
		}
	}

	var jsonOut bytes.Buffer
	if err := Render(&jsonOut, FormatJSON, base); err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Tasks[0].Scope == nil || decoded.Tasks[0].Scope.Class != pipeline.ScopeBounded || decoded.Tasks[0].Scope.Origin != pipeline.ScopeOriginIntake {
		t.Fatalf("json scope = %+v", decoded.Tasks[0].Scope)
	}
	var yamlOut bytes.Buffer
	if err := Render(&yamlOut, FormatYAML, base); err != nil {
		t.Fatal(err)
	}
	var yamlDecoded Report
	if err := yaml.Unmarshal(yamlOut.Bytes(), &yamlDecoded); err != nil {
		t.Fatal(err)
	}
	if yamlDecoded.Tasks[0].Scope == nil || yamlDecoded.Tasks[0].Scope.Class != pipeline.ScopeBounded {
		t.Fatalf("yaml scope = %+v", yamlDecoded.Tasks[0].Scope)
	}

	noScope := sampleReport()
	for _, format := range []Format{FormatTable, FormatMD, FormatHTML} {
		var out bytes.Buffer
		if err := RenderWithOptions(&out, format, noScope, RenderOptions{Width: 200}); err != nil {
			t.Fatal(err)
		}
		for _, unwanted := range []string{"ESCOPO", "<th>Escopo</th>", "| Escopo |"} {
			if strings.Contains(out.String(), unwanted) {
				t.Fatalf("formato %s sem escopo não deveria conter %q:\n%s", format, unwanted, out.String())
			}
		}
	}
}

func TestBuildAppliesRunScope(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-scope",
		Task:   source.Task{Source: "folder", ExternalID: "t1", Title: "Tarefa"},
		Source: "folder",
		Status: "running",
		Stage:  "requirements",
		Scope: &pipeline.ScopeState{
			Class:  pipeline.ScopeArchitectural,
			Reason: "risco alto",
			Origin: pipeline.ScopeOriginFallback,
			Mode:   pipeline.ScopeModeShortcut,
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "t1", Status: "running", RunID: run.ID, Title: "Tarefa"}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Tasks) != 1 || built.Tasks[0].Scope == nil {
		t.Fatalf("tasks = %+v", built.Tasks)
	}
	if built.Tasks[0].Scope.Class != pipeline.ScopeArchitectural || built.Tasks[0].Scope.Reason != "risco alto" {
		t.Fatalf("scope = %+v", built.Tasks[0].Scope)
	}
}
