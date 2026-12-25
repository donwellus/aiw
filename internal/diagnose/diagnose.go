package diagnose

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

var canonicalStages = []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"}

func Build(cfg *config.Config, runID string, opts Options) (*Report, error) {
	if opts.Tail < 0 {
		return nil, fmt.Errorf("--tail deve ser >= 0")
	}
	if opts.Tail == 0 {
		opts.Tail = DefaultTail
	}
	if strings.TrimSpace(runID) == "" {
		return nil, fmt.Errorf("informe o run-id: aiw diagnose <run-id>")
	}
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("run %q não encontrada", runID)
		}
		return nil, fmt.Errorf("carregando run %q: %w", runID, err)
	}

	opts.Stage = strings.TrimSpace(opts.Stage)
	validStages := validStageSet(run)
	if opts.Stage != "" && !validStages[opts.Stage] {
		return nil, fmt.Errorf("estágio %q inválido; estágios válidos: %s", opts.Stage, strings.Join(validStageList(run), ", "))
	}

	warnings := make([]string, 0)
	rawEvents := readEvents(cfg, run, &warnings)

	report := &Report{
		Summary:   buildSummary(run, rawEvents, opts),
		Stages:    buildStages(run, rawEvents, opts),
		Events:    buildRelevantEvents(rawEvents, run, opts),
		Tail:      opts.Tail,
		Artifacts: buildArtifacts(cfg, run, opts, &warnings),
		CI:        buildCI(cfg, run, rawEvents, &warnings),
		Warnings:  warnings,
	}
	if opts.EngineDetails {
		details := buildEngineDetails(cfg, run, rawEvents, &report.Warnings)
		report.EngineDetails = &details
	}
	if opts.Raw {
		raw := buildRaw(cfg, run, rawEvents, opts, &report.Warnings)
		report.Raw = &raw
	}
	for i, warning := range report.Warnings {
		report.Warnings[i] = sanitizeText(warning, 4096)
	}
	return report, nil
}

func validStageSet(run *pipeline.RunState) map[string]bool {
	set := make(map[string]bool, len(canonicalStages)+len(run.Stages))
	for _, name := range canonicalStages {
		set[name] = true
	}
	for _, stage := range run.Stages {
		if strings.TrimSpace(stage.Name) != "" {
			set[stage.Name] = true
		}
	}
	return set
}

func validStageList(run *pipeline.RunState) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(canonicalStages))
	for _, name := range canonicalStages {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	extras := make([]string, 0)
	for _, stage := range run.Stages {
		name := strings.TrimSpace(stage.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		extras = append(extras, name)
	}
	sort.Strings(extras)
	return append(out, extras...)
}

func addWarning(warnings *[]string, format string, args ...any) {
	if warnings == nil {
		return
	}
	msg := sanitizeText(fmt.Sprintf(format, args...), 4096)
	*warnings = append(*warnings, msg)
}
