package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestResolveCallExecutionDeliverSubsteps(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Root: t.TempDir(),
		Engines: map[string]config.EngineConfig{
			"opencode": {
				Driver: "opencode",
				MCP: map[string]config.MCPServerConfig{
					"allowed": {Command: []string{"helper"}},
					"local":   {Command: []string{"helper"}},
				},
			},
			"fake": {Driver: "fake"},
		},
		Defaults: config.Defaults{Engine: "opencode"},
		Stages: map[string]config.StageConfig{
			"deliver": {
				Engine: "opencode",
				Agent:  "deliver-agent",
				MCP:    []string{"allowed"},
				Substeps: map[string]config.DeliverSubstepConfig{
					"pr":                  {Agent: "pr-agent", MCP: []string{"local"}},
					"ci-correct":          {MCP: []string{}},
					"conflict":            {MCP: []string{"missing"}},
					"external-review":     {},
					"proportional-review": {Agent: "prop-agent"},
				},
			},
			"implement": {Engine: "opencode"},
		},
	}
	p := New(cfg)

	cases := []struct {
		name        string
		engine      string
		wantAgent   string
		wantMCP     []string
		unavailable []string
	}{
		{name: "pr", engine: "opencode", wantAgent: "pr-agent", wantMCP: []string{"local"}},
		{name: "ci-correct", engine: "opencode", wantAgent: "deliver-agent", wantMCP: []string{}},
		{name: "conflict", engine: "opencode", wantAgent: "deliver-agent", wantMCP: []string{}, unavailable: []string{"missing"}},
		{name: "external-review", engine: "opencode", wantAgent: "deliver-agent", wantMCP: []string{"allowed"}},
		{name: "proportional-review", engine: "opencode", wantAgent: "prop-agent", wantMCP: []string{"allowed"}},
		{name: "pr", engine: "fake", wantAgent: "pr-agent", wantMCP: []string{}, unavailable: []string{"local"}},
	}
	for _, tc := range cases {
		tmp := tc
		t.Run(tmp.name+"@"+tmp.engine, func(t *testing.T) {
			exec, err := p.resolveCallExecution("deliver", tmp.name, tmp.engine)
			if err != nil {
				t.Fatal(err)
			}
			if exec.Profile != "default" {
				t.Fatalf("profile = %q; esperado default", exec.Profile)
			}
			if exec.Agent != tmp.wantAgent {
				t.Fatalf("agent = %q; esperado %q", exec.Agent, tmp.wantAgent)
			}
			if !exec.Restricted {
				t.Fatalf("restricted = false; esperado true")
			}
			if !reflect.DeepEqual(exec.MCP, tmp.wantMCP) {
				t.Fatalf("mcp = %#v; esperado %#v", exec.MCP, tmp.wantMCP)
			}
			if !reflect.DeepEqual(exec.Unavailable, tmp.unavailable) {
				t.Fatalf("unavailable = %#v; esperado %#v", exec.Unavailable, tmp.unavailable)
			}
		})
	}

	// Chamada deliver sem displayName de substep usa a allowlist/agent do estágio.
	stageExec, err := p.resolveStageExecution("deliver", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if stageExec.Agent != "deliver-agent" || stageExec.Profile != "default" || !stageExec.Restricted || !reflect.DeepEqual(stageExec.MCP, []string{"allowed"}) {
		t.Fatalf("deliver stage = %+v", stageExec)
	}
	// Estágio normal sem mcp agora é restrito por default.
	impl, err := p.resolveStageExecution("implement", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if impl.Agent != "" || impl.Profile != "default" || !impl.Restricted || len(impl.MCP) != 0 {
		t.Fatalf("implement = %+v", impl)
	}
}

func assertDeliverCallMetadata(t *testing.T, event map[string]any, step, model, agent string, mcp []string, unavailable []string) {
	t.Helper()
	if event["stage"] != "deliver" {
		t.Fatalf("stage = %v; esperado deliver", event["stage"])
	}
	if event["step"] != step {
		t.Fatalf("step = %v; esperado %s", event["step"], step)
	}
	if event["profile"] != "default" {
		t.Fatalf("profile = %v; esperado default", event["profile"])
	}
	if event["model"] != model {
		t.Fatalf("model = %v; esperado %s", event["model"], model)
	}
	if agent == "" {
		if _, ok := event["agent"]; ok {
			t.Fatalf("agent deveria estar ausente: %v", event["agent"])
		}
	} else if event["agent"] != agent {
		t.Fatalf("agent = %v; esperado %s", event["agent"], agent)
	}
	if event["mcp_restricted"] != true {
		t.Fatalf("mcp_restricted = %v; esperado true", event["mcp_restricted"])
	}
	gotMCP, ok := event["mcp"].([]any)
	if !ok {
		t.Fatalf("mcp ausente/inválido: %#v", event["mcp"])
	}
	if len(gotMCP) != len(mcp) {
		t.Fatalf("mcp = %#v; esperado %#v", gotMCP, mcp)
	}
	for i, want := range mcp {
		if gotMCP[i] != want {
			t.Fatalf("mcp[%d] = %v; esperado %s", i, gotMCP[i], want)
		}
	}
	if len(unavailable) > 0 {
		gotUnavailable, ok := event["mcp_unavailable"].([]any)
		if !ok || len(gotUnavailable) != len(unavailable) {
			t.Fatalf("mcp_unavailable = %#v; esperado %#v", event["mcp_unavailable"], unavailable)
		}
		for i, want := range unavailable {
			if gotUnavailable[i] != want {
				t.Fatalf("mcp_unavailable[%d] = %v; esperado %s", i, gotUnavailable[i], want)
			}
		}
	} else if _, ok := event["mcp_unavailable"]; ok {
		t.Fatalf("mcp_unavailable inesperado: %v", event["mcp_unavailable"])
	}
}

func TestCallEngineNamedDeliverSubstepsModelAndMetadata(t *testing.T) {
	cases := []struct {
		name        string
		step        string
		semantic    string
		wantModel   string
		wantAgent   string
		wantMCP     []string
		unavailable []string
	}{
		{name: "pr override model/agent/mcp", step: "pr", semantic: "deliver", wantModel: "sub-model", wantAgent: "pr-agent", wantMCP: []string{"local"}},
		{name: "ci-correct herda deliver e model do estágio", step: "ci-correct", semantic: "correct", wantModel: "correct-model", wantAgent: "deliver-agent", wantMCP: []string{"allowed"}},
		{name: "conflict mcp vazio", step: "conflict", semantic: "correct", wantModel: "correct-model", wantAgent: "deliver-agent", wantMCP: []string{}},
		{name: "external-review override agent", step: "external-review", semantic: "correct", wantModel: "correct-model", wantAgent: "ext-agent", wantMCP: []string{"allowed"}},
		{name: "proportional-review override model", step: "proportional-review", semantic: "review", wantModel: "prop-model", wantAgent: "deliver-agent", wantMCP: []string{"allowed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			worktree := t.TempDir()
			bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0,"tokens":{"input":1,"output":1}}}`)
			cfg := &config.Config{
				Root: root,
				Engines: map[string]config.EngineConfig{
					"opencode": {
						Driver: "opencode",
						Bin:    bin,
						MCP: map[string]config.MCPServerConfig{
							"allowed": {Command: []string{"helper"}},
							"local":   {Command: []string{"helper"}},
						},
					},
				},
				Defaults: config.Defaults{Engine: "opencode", Timeout: config.Duration(time.Minute)},
				Stages: map[string]config.StageConfig{
					"deliver": {
						Engine: "opencode",
						Agent:  "deliver-agent",
						MCP:    []string{"allowed"},
						Substeps: map[string]config.DeliverSubstepConfig{
							"pr":                  {Model: "sub-model", Agent: "pr-agent", MCP: []string{"local"}},
							"ci-correct":          {},
							"conflict":            {MCP: []string{}},
							"external-review":     {Agent: "ext-agent"},
							"proportional-review": {Model: "prop-model"},
						},
					},
					"correct": {Engine: "opencode", Model: "correct-model"},
					"review":  {Engine: "opencode", Model: "review-model"},
				},
			}
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			run := newCallEngineRun(t, root, worktree)
			trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.deliver-substep"})
			engineName, baseModel := p.engineFor(run, tc.semantic)
			_, err := p.callEngineNamed(context.Background(), run, trace, "deliver", tc.step, engineName, baseModel, "prompt", 0)
			if err != nil {
				t.Fatal(err)
			}
			events := readEvents(t, cfg, run.ID)
			var found bool
			for _, event := range events {
				if event["name"] != "engine.call" || event["step"] != tc.step {
					continue
				}
				found = true
				assertDeliverCallMetadata(t, event, tc.step, tc.wantModel, tc.wantAgent, tc.wantMCP, tc.unavailable)
			}
			if !found {
				t.Fatalf("evento engine.call de %s ausente", tc.step)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			st := loaded.stage("deliver")
			if st == nil {
				t.Fatal("StageState deliver ausente")
			}
			if st.Model != tc.wantModel || st.Agent != tc.wantAgent || st.Profile != "default" || !st.MCPRestricted {
				t.Fatalf("StageState = %+v", st)
			}
			if len(st.MCP) != len(tc.wantMCP) {
				t.Fatalf("StageState.MCP = %#v; esperado %#v", st.MCP, tc.wantMCP)
			}
			traces := p.Telemetry.(*telemetry.Recorder).Traces()
			if len(traces) == 0 || len(traces[0].Spans) == 0 || len(traces[0].Spans[0].Generations) == 0 {
				t.Fatalf("telemetria sem geração: %+v", traces)
			}
			if got := traces[0].Spans[0].Generations[0].Model; got != tc.wantModel {
				t.Fatalf("telemetry model = %q; esperado %q", got, tc.wantModel)
			}
		})
	}
}

func TestCallEngineNamedDeliverSubstepEngineOverride(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	bin := writeFakeOpencode(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0,"tokens":{"input":1,"output":1}}}`)
	cfg := &config.Config{
		Root: root,
		Engines: map[string]config.EngineConfig{
			"opencode": {
				Driver: "opencode",
				Bin:    bin,
				Model:  "opencode-model",
				MCP: map[string]config.MCPServerConfig{
					"allowed": {Command: []string{"helper"}},
					"local":   {Command: []string{"helper"}},
				},
			},
			"alt": {
				Driver: "opencode",
				Bin:    bin,
				Model:  "alt-model",
				MCP: map[string]config.MCPServerConfig{
					"allowed": {Command: []string{"helper"}},
				},
			},
		},
		Defaults: config.Defaults{Engine: "opencode", Timeout: config.Duration(time.Minute)},
		Stages: map[string]config.StageConfig{
			"deliver": {
				Engine: "opencode",
				MCP:    []string{"allowed"},
				Substeps: map[string]config.DeliverSubstepConfig{
					"pr":         {Model: "sub-model", Agent: "pr-agent", MCP: []string{"local"}},
					"ci-correct": {MCP: []string{"local"}},
				},
			},
		},
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	run := newCallEngineRun(t, root, worktree)
	run.EngineOverride = "alt"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.deliver-substep-override"})

	// pr: substep define model, vence o modelo do engine override; engine continua alt.
	engineName, baseModel := p.engineFor(run, "deliver")
	if engineName != "alt" || baseModel != "alt-model" {
		t.Fatalf("engineFor deliver override = (%q, %q)", engineName, baseModel)
	}
	if _, err := p.callEngineNamed(context.Background(), run, trace, "deliver", "pr", engineName, baseModel, "prompt", 0); err != nil {
		t.Fatal(err)
	}
	// ci-correct: sem model no substep, usa o modelo do engine override.
	engineName, baseModel = p.engineFor(run, "correct")
	if engineName != "alt" || baseModel != "alt-model" {
		t.Fatalf("engineFor correct override = (%q, %q)", engineName, baseModel)
	}
	if _, err := p.callEngineNamed(context.Background(), run, trace, "deliver", "ci-correct", engineName, baseModel, "prompt", 0); err != nil {
		t.Fatal(err)
	}
	// conflict: sem substep, herda deliver.mcp ["allowed"], presente no alt.
	engineName, baseModel = p.engineFor(run, "correct")
	if _, err := p.callEngineNamed(context.Background(), run, trace, "deliver", "conflict", engineName, baseModel, "prompt", 0); err != nil {
		t.Fatal(err)
	}

	events := readEvents(t, cfg, run.ID)
	checked := map[string]bool{}
	for _, event := range events {
		if event["name"] != "engine.call" {
			continue
		}
		step, _ := event["step"].(string)
		switch step {
		case "pr":
			checked[step] = true
			if event["engine"] != "alt" || event["model"] != "sub-model" {
				t.Fatalf("pr override event = %+v", event)
			}
			assertDeliverCallMetadata(t, event, "pr", "sub-model", "pr-agent", []string{}, []string{"local"})
		case "ci-correct":
			checked[step] = true
			if event["engine"] != "alt" || event["model"] != "alt-model" {
				t.Fatalf("ci-correct override event = %+v", event)
			}
			assertDeliverCallMetadata(t, event, "ci-correct", "alt-model", "", []string{}, []string{"local"})
		case "conflict":
			checked[step] = true
			if event["engine"] != "alt" || event["model"] != "alt-model" {
				t.Fatalf("conflict override event = %+v", event)
			}
			assertDeliverCallMetadata(t, event, "conflict", "alt-model", "", []string{"allowed"}, nil)
		}
	}
	for _, step := range []string{"pr", "ci-correct", "conflict"} {
		if !checked[step] {
			t.Fatalf("evento engine.call de %s ausente", step)
		}
	}
}

func TestDeliverSubstepAppliedToPRAndRetry(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_BLOCK_ARTIFACT_DIR", "1")
	t.Setenv("AIW_FAKE_PR_META", "stdout:title: feat: via stdout\n\nCorpo via stdout.\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	cfg.Stages = map[string]config.StageConfig{
		"deliver": {
			Substeps: map[string]config.DeliverSubstepConfig{
				"pr": {Model: "sub-pr-model", Agent: "pr-agent", MCP: []string{}},
			},
		},
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/301")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if calls := countStepEngineCalls(t, cfg, res.RunID, "pr"); calls != 2 {
		t.Fatalf("engine pr chamado %d vez(es); esperado 2", calls)
	}
	assertDeliverEvents(t, cfg, res.RunID, "pr", 2, "sub-pr-model", "pr-agent", []string{}, nil)
	loaded, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	assertDeliverStageState(t, loaded, "sub-pr-model", "pr-agent", 0)
	_ = seam
}

func assertDeliverEvents(t *testing.T, cfg *config.Config, runID, step string, wantCount int, model, agent string, mcp, unavailable []string) {
	t.Helper()
	count := 0
	for _, event := range readEvents(t, cfg, runID) {
		if event["name"] != "engine.call" || event["step"] != step {
			continue
		}
		count++
		assertDeliverCallMetadata(t, event, step, model, agent, mcp, unavailable)
	}
	if count != wantCount {
		t.Fatalf("eventos engine.call de %s = %d; esperado %d", step, count, wantCount)
	}
}

func assertDeliverStageState(t *testing.T, loaded *RunState, model, agent string, mcpLen int) {
	t.Helper()
	st := loaded.stage("deliver")
	if st == nil {
		t.Fatal("StageState deliver ausente")
	}
	if st.Model != model || st.Agent != agent || st.Profile != "default" || !st.MCPRestricted || len(st.MCP) != mcpLen {
		t.Fatalf("StageState deliver = %+v; esperado model=%q agent=%q mcp=%d", st, model, agent, mcpLen)
	}
}

func TestDeliverSubstepAppliedToCIFixAndRetry(t *testing.T) {
	p, cfg, run, wt, check, trace := newCIFixCommitScenario(t, "run-deliver-substep-ci", "FIX_CODE", false)
	cfg.Stages["deliver"] = config.StageConfig{
		Substeps: map[string]config.DeliverSubstepConfig{
			"ci-correct": {Model: "sub-ci-model", Agent: "ci-agent", MCP: []string{}},
		},
	}
	ok, err := p.remediateCIFailure(context.Background(), run, trace, wt, check, 0)
	if err != nil || !ok {
		t.Fatalf("remediateCIFailure = %v, %v", ok, err)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "ci-correct"); calls != 2 {
		t.Fatalf("engine ci-correct chamado %d vez(es); esperado 2", calls)
	}
	assertDeliverEvents(t, cfg, run.ID, "ci-correct", 2, "sub-ci-model", "ci-agent", []string{}, nil)
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDeliverStageState(t, loaded, "sub-ci-model", "ci-agent", 0)
}

func TestDeliverSubstepAppliedToConflict(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved")
	f.cfg.Stages["deliver"] = config.StageConfig{
		Substeps: map[string]config.DeliverSubstepConfig{
			"conflict": {Model: "sub-conflict-model", Agent: "conflict-agent", MCP: []string{}},
		},
	}
	f.causeConflict(t, "feature\n", "main\n")
	f.run.Stages = append(f.run.Stages, StageState{Name: "deliver", Status: "pending"})
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.pipeline.Telemetry = telemetry.NewRecorder()
	trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.deliver-substep-conflict"})
	handled, err := f.pipeline.resolveMergeConflict(ctx, f.run, trace, f.wt,
		prStatus{BaseRefName: "main", Mergeable: "CONFLICTING"}, 0)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !handled {
		t.Fatal("handled = false")
	}
	assertDeliverEvents(t, f.cfg, f.run.ID, "conflict", 1, "sub-conflict-model", "conflict-agent", []string{}, nil)
	loaded := f.reload(t)
	assertDeliverStageState(t, loaded, "sub-conflict-model", "conflict-agent", 0)
}

func TestDeliverSubstepAppliedToExternalReviewAndRetry(t *testing.T) {
	p, cfg, run, _, _, _ := externalReviewFixture(t, "run-deliver-substep-ext-review", "linear", externalReviewFeedbackFixture)
	script, _ := externalReviewRetryScript(t, false)
	cfg.Engines["retry-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "retry-fixer"}}
	cfg.Stages["deliver"] = config.StageConfig{
		Substeps: map[string]config.DeliverSubstepConfig{
			"external-review": {Model: "sub-ext-model", Agent: "ext-agent", MCP: []string{}},
		},
	}
	res, err := p.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Resume = %+v, %v; esperado ErrDeliveryPending", res, err)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "external-review"); calls != 2 {
		t.Fatalf("engine external-review chamado %d vez(es); esperado 2", calls)
	}
	assertDeliverEvents(t, cfg, run.ID, "external-review", 2, "sub-ext-model", "ext-agent", []string{}, nil)
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDeliverStageState(t, loaded, "sub-ext-model", "ext-agent", 0)
}

func TestDeliverSubstepAppliedToProportionalReview(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-deliver-substep-proportional")
	f.cfg.Stages["deliver"] = config.StageConfig{
		Substeps: map[string]config.DeliverSubstepConfig{
			"proportional-review": {Model: "sub-prop-model", Agent: "prop-agent", MCP: []string{}},
		},
	}
	f.setReviewVerdict(t, "DECISION: APPROVED")
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), "run-deliver-substep-proportional", f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), "run-deliver-substep-proportional", preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	_, _ = f.pipeline.Resume(context.Background(), "run-deliver-substep-proportional", Options{AutoApprove: true, DisableWriteBack: true})
	assertDeliverEvents(t, f.cfg, "run-deliver-substep-proportional", "proportional-review", 1, "sub-prop-model", "prop-agent", []string{}, nil)
	loaded, err := LoadRun(f.cfg, "run-deliver-substep-proportional")
	if err != nil {
		t.Fatal(err)
	}
	assertDeliverStageState(t, loaded, "sub-prop-model", "prop-agent", 0)
}
