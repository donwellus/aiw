package diagnose

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

type engineCorrelation struct {
	Stage         string
	Step          string
	ExitCode      int
	ArtifactPaths []string
}

func buildEngineDetails(cfg *config.Config, run *pipeline.RunState, events []Event, warnings *[]string) []EngineDetails {
	records, errorsPath := readEngineErrors(cfg, run, warnings)
	enginesSet := map[string]bool{}
	for _, event := range events {
		name := eventName(event)
		if name != "engine.call" && name != "engine.error" {
			continue
		}
		if engine := strings.TrimSpace(stringValue(event["engine"])); engine != "" {
			enginesSet[engine] = true
		}
	}
	for _, stage := range run.Stages {
		if engine := strings.TrimSpace(stage.Engine); engine != "" {
			enginesSet[engine] = true
		}
	}
	for _, record := range records {
		if engine := strings.TrimSpace(stringValue(record["engine"])); engine != "" {
			enginesSet[engine] = true
		}
	}
	engines := make([]string, 0, len(enginesSet))
	for engine := range enginesSet {
		engines = append(engines, engine)
	}
	sort.Strings(engines)

	out := make([]EngineDetails, 0, len(engines))
	for _, engine := range engines {
		driver := engine
		if cfg != nil && cfg.Engines != nil {
			if ec, ok := cfg.Engines[engine]; ok && strings.TrimSpace(ec.Driver) != "" {
				driver = strings.TrimSpace(ec.Driver)
			}
		}
		detail := runEngineAdapter(cfg, run, engine, driver, events, records, errorsPath)
		finalizeEngineDetails(&detail)
		for _, warning := range detail.Warnings {
			addWarning(warnings, "%s", warning)
		}
		out = append(out, detail)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Engine < out[j].Engine })
	if out == nil {
		out = []EngineDetails{}
	}
	return out
}

func runEngineAdapter(cfg *config.Config, run *pipeline.RunState, engine, driver string, events []Event, records []map[string]any, errorsPath string) (detail EngineDetails) {
	defer func() {
		if recovered := recover(); recovered != nil {
			detail = EngineDetails{
				Engine:   engine,
				Driver:   driver,
				Source:   "",
				Warnings: []string{fmt.Sprintf("adapter %s indisponível: panic: %v", driver, recovered)},
				Items:    []EngineDetailItem{},
			}
			fallback := artifactEngineItems(cfg, run, engine, events, records)
			if len(fallback) > 0 {
				detail.Items = fallback
				detail.Source = "artifacts"
			}
		}
	}()
	switch driver {
	case "opencode":
		return collectOpenCodeDetails(cfg, run, engine, driver, events, records)
	case "claude":
		return collectClaudeDetails(cfg, run, engine, driver, events, records, errorsPath)
	default:
		return collectArtifactEngineDetails(cfg, run, engine, driver, events, records)
	}
}

func walkEngineCorrelations(engine string, events []Event, records []map[string]any) map[string]*engineCorrelation {
	corr := map[string]*engineCorrelation{}
	get := func(sessionID string) *engineCorrelation {
		item, ok := corr[sessionID]
		if !ok {
			item = &engineCorrelation{ExitCode: -1, ArtifactPaths: []string{}}
			corr[sessionID] = item
		}
		return item
	}
	update := func(sessionID string, source map[string]any) {
		sessionID = strings.TrimSpace(sessionID)
		if sessionID == "" {
			return
		}
		item := get(sessionID)
		if stage := strings.TrimSpace(stringValue(source["stage"])); stage != "" {
			item.Stage = stage
		}
		if step := strings.TrimSpace(stringValue(source["step"])); step != "" {
			item.Step = step
		}
		if value, ok := source["exit_code"]; ok {
			item.ExitCode = intValue(value)
		}
		if paths := stringSliceValue(source["artifact_paths"]); len(paths) > 0 {
			item.ArtifactPaths = paths
		}
	}
	for _, event := range events {
		name := eventName(event)
		if name != "engine.call" && name != "engine.error" {
			continue
		}
		if strings.TrimSpace(stringValue(event["engine"])) != engine {
			continue
		}
		update(stringValue(event["session_id"]), event)
	}
	for _, record := range records {
		if strings.TrimSpace(stringValue(record["engine"])) != engine {
			continue
		}
		update(stringValue(record["session_id"]), record)
	}
	return corr
}

func collectArtifactEngineDetails(cfg *config.Config, run *pipeline.RunState, engine, driver string, events []Event, records []map[string]any) EngineDetails {
	detail := EngineDetails{
		Engine:   engine,
		Driver:   driver,
		Source:   "artifacts",
		Warnings: []string{},
		Items:    artifactEngineItems(cfg, run, engine, events, records),
	}
	if len(detail.Items) == 0 {
		detail.Available = false
		detail.Source = ""
		detail.Items = []EngineDetailItem{}
		detail.Warnings = []string{fmt.Sprintf("sem detalhes de engine disponíveis para %s", engine)}
	} else {
		detail.Available = true
	}
	return detail
}

func artifactEngineItems(cfg *config.Config, run *pipeline.RunState, engine string, events []Event, records []map[string]any) []EngineDetailItem {
	items := make([]EngineDetailItem, 0)
	seenErrorKeys := map[string]bool{}
	seenCallSteps := map[string]bool{}
	add := func(item EngineDetailItem) {
		if item.ArtifactPaths == nil {
			item.ArtifactPaths = []string{}
		}
		items = append(items, item)
	}

	for _, record := range records {
		if strings.TrimSpace(stringValue(record["engine"])) != engine {
			continue
		}
		stage := strings.TrimSpace(stringValue(record["stage"]))
		step := strings.TrimSpace(stringValue(record["step"]))
		sessionID := strings.TrimSpace(stringValue(record["session_id"]))
		key := stage + "|" + step
		seenErrorKeys[key] = true
		excerpt := firstString(record["raw"], record["stderr"], record["error"], record["command"])
		summary := firstLineOr(excerpt, "erro no estágio "+nonEmptyOr(step, stage))
		exitCode := -1
		if value, ok := record["exit_code"]; ok {
			exitCode = intValue(value)
		}
		add(EngineDetailItem{
			Stage:         stage,
			Step:          step,
			SessionID:     sessionID,
			Source:        "artifacts",
			Kind:          "error",
			Summary:       summary,
			Excerpt:       excerpt,
			ExitCode:      exitCode,
			ArtifactPaths: stringSliceValue(record["artifact_paths"]),
		})
	}

	for _, event := range events {
		name := eventName(event)
		if strings.TrimSpace(stringValue(event["engine"])) != engine {
			continue
		}
		stage := strings.TrimSpace(stringValue(event["stage"]))
		step := strings.TrimSpace(stringValue(event["step"]))
		sessionID := strings.TrimSpace(stringValue(event["session_id"]))
		if name == "engine.error" {
			key := stage + "|" + step
			if seenErrorKeys[key] {
				continue
			}
			excerpt := firstString(event["stderr"], event["error"], event["command"])
			summary := firstLineOr(excerpt, "erro no estágio "+nonEmptyOr(step, stage))
			exitCode := -1
			if value, ok := event["exit_code"]; ok {
				exitCode = intValue(value)
			}
			seenErrorKeys[key] = true
			add(EngineDetailItem{
				Stage:         stage,
				Step:          step,
				SessionID:     sessionID,
				Source:        "artifacts",
				Kind:          "error",
				Summary:       summary,
				Excerpt:       excerpt,
				ExitCode:      exitCode,
				ArtifactPaths: stringSliceValue(event["artifact_paths"]),
			})
			continue
		}
		if name != "engine.call" {
			continue
		}
		if stage != "" && seenErrorKeys[stage+"|"+step] {
			continue
		}
		key := stage + "|" + step
		if seenCallSteps[key] {
			continue
		}
		seenCallSteps[key] = true
		outputPath, outputText := readOutputArtifact(cfg, run, step)
		excerpt := outputText
		summary := "chamada " + nonEmptyOr(step, "engine")
		artifactPaths := []string{}
		if outputPath != "" {
			artifactPaths = append(artifactPaths, outputPath)
		}
		if excerpt == "" {
			excerpt = fmt.Sprintf("engine=%s model=%s", engine, stringValue(event["model"]))
		}
		add(EngineDetailItem{
			Stage:         stage,
			Step:          step,
			SessionID:     sessionID,
			Source:        "artifacts",
			Kind:          "info",
			Summary:       summary,
			Excerpt:       excerpt,
			ExitCode:      -1,
			ArtifactPaths: artifactPaths,
		})
	}

	for _, stage := range run.Stages {
		if strings.TrimSpace(stage.Engine) != engine {
			continue
		}
		key := stage.Name + "|" + stage.Name
		if seenErrorKeys[key] || seenCallSteps[key] {
			continue
		}
		outputPath, outputText := readOutputArtifact(cfg, run, stage.Name)
		if outputPath == "" {
			continue
		}
		seenCallSteps[key] = true
		add(EngineDetailItem{
			Stage:         stage.Name,
			Step:          stage.Name,
			Source:        "artifacts",
			Kind:          "info",
			Summary:       "output de " + stage.Name,
			Excerpt:       outputText,
			ExitCode:      -1,
			ArtifactPaths: []string{outputPath},
		})
	}

	if items == nil {
		return []EngineDetailItem{}
	}
	return items
}

func readOutputArtifact(cfg *config.Config, run *pipeline.RunState, step string) (string, string) {
	if strings.TrimSpace(step) == "" {
		return "", ""
	}
	path, ok := resolveArtifactPath(cfg, run, step+".output.md", nil)
	if !ok {
		return "", ""
	}
	data, _, _, err := readLimitedFile(path, MaxEngineDetailTextBytes)
	if err != nil {
		return path, ""
	}
	return path, sanitizeText(string(data), MaxEngineDetailTextBytes)
}

func finalizeEngineDetails(detail *EngineDetails) {
	if detail.Warnings == nil {
		detail.Warnings = []string{}
	}
	if detail.Items == nil {
		detail.Items = []EngineDetailItem{}
	}
	for i := range detail.Warnings {
		detail.Warnings[i] = sanitizeText(detail.Warnings[i], MaxEngineDetailTextBytes)
	}
	for i := range detail.Items {
		item := &detail.Items[i]
		item.Summary = sanitizeText(item.Summary, MaxEngineDetailTextBytes)
		item.Excerpt = sanitizeText(item.Excerpt, MaxEngineDetailTextBytes)
		if item.ArtifactPaths == nil {
			item.ArtifactPaths = []string{}
		}
	}
	sort.SliceStable(detail.Items, func(i, j int) bool {
		left, right := detail.Items[i], detail.Items[j]
		if left.Stage != right.Stage {
			return left.Stage < right.Stage
		}
		if left.Step != right.Step {
			return left.Step < right.Step
		}
		if left.SessionID != right.SessionID {
			return left.SessionID < right.SessionID
		}
		if left.Source != right.Source {
			return left.Source < right.Source
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Summary < right.Summary
	})
	if len(detail.Items) > MaxEngineDetailItems {
		detail.Items = detail.Items[:MaxEngineDetailItems]
		detail.Warnings = append(detail.Warnings, fmt.Sprintf("limite de %d itens do engine %s atingido", MaxEngineDetailItems, detail.Engine))
	}
	used := 0
	kept := make([]EngineDetailItem, 0, len(detail.Items))
	for _, item := range detail.Items {
		size := len(item.Summary) + len(item.Excerpt)
		if used+size > MaxEngineDetailsTotalBytes {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("limite total de texto do engine %s atingido", detail.Engine))
			break
		}
		used += size
		kept = append(kept, item)
	}
	detail.Items = kept
	if detail.Items == nil {
		detail.Items = []EngineDetailItem{}
	}
}

func resolveEngineErrorsPath(cfg *config.Config, run *pipeline.RunState) (string, bool) {
	candidates := make([]string, 0, 4)
	if run.Artifacts != nil {
		if path := strings.TrimSpace(run.Artifacts["engine-errors.jsonl"]); path != "" {
			candidates = append(candidates, path)
		}
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	if strings.TrimSpace(run.Worktree) != "" {
		candidates = append(candidates,
			filepath.Join(run.Worktree, ".aiw-run", "engine-errors.jsonl"),
			filepath.Join(runDir, pipeline.ParkedArtifactsDirName, "engine-errors.jsonl"),
		)
	}
	candidates = append(candidates, filepath.Join(runDir, "engine-errors.jsonl"))
	seen := map[string]bool{}
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

func readEngineErrors(cfg *config.Config, run *pipeline.RunState, warnings *[]string) ([]map[string]any, string) {
	path, ok := resolveEngineErrorsPath(cfg, run)
	if !ok {
		return []map[string]any{}, ""
	}
	file, err := os.Open(path)
	if err != nil {
		addWarning(warnings, "falha ao ler engine-errors.jsonl: %v", err)
		return []map[string]any{}, path
	}
	defer file.Close()
	records := make([]map[string]any, 0)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			addWarning(warnings, "engine-errors.jsonl linha %d inválida: %v", lineNum, err)
			continue
		}
		if record != nil {
			records = append(records, record)
		}
	}
	if err := scanner.Err(); err != nil {
		addWarning(warnings, "falha ao ler engine-errors.jsonl: %v", err)
	}
	return records, path
}

var relevantJSONTextKeys = map[string]bool{
	"text": true, "content": true, "error": true, "message": true,
	"reason": true, "state": true, "status": true, "output": true,
	"stderr": true, "result": true, "details": true, "summary": true,
}

func collectRelevantTexts(value any, relevant map[string]bool, out *[]string, hasError *bool, depth int) {
	if depth > 12 {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := typed[key]
			lower := strings.ToLower(key)
			if lower == "error" {
				if child != nil && stringValue(child) != "" && stringValue(child) != "<nil>" {
					*hasError = true
				}
			}
			if lower == "is_error" && boolValue(child) {
				*hasError = true
			}
			if (lower == "state" || lower == "status") && isErrorLikeString(stringValue(child)) {
				*hasError = true
			}
			if relevant[lower] {
				collectAllStrings(child, out, 0)
				continue
			}
			collectRelevantTexts(child, relevant, out, hasError, depth+1)
		}
	case []any:
		for _, item := range typed {
			collectRelevantTexts(item, relevant, out, hasError, depth+1)
		}
	}
}

func collectAllStrings(value any, out *[]string, depth int) {
	if depth > 12 {
		return
	}
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return
		}
		for _, existing := range *out {
			if existing == trimmed {
				return
			}
		}
		*out = append(*out, trimmed)
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			collectAllStrings(typed[key], out, depth+1)
		}
	case []any:
		for _, item := range typed {
			collectAllStrings(item, out, depth+1)
		}
	}
}

func isErrorLikeString(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	return strings.Contains(lower, "error") || strings.Contains(lower, "fail")
}

func firstLineOr(text, fallback string) string {
	summary := firstLine(text)
	if summary == "" {
		return fallback
	}
	return summary
}

func firstLine(text string) string {
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line != "" {
			return line
		}
	}
	return ""
}

func nonEmptyOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}
