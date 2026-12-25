package diagnose

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

type claudeRawResult struct {
	Type         string  `json:"type"`
	Subtype      string  `json:"subtype"`
	IsError      bool    `json:"is_error"`
	Result       string  `json:"result"`
	SessionID    string  `json:"session_id"`
	TotalCostUSD float64 `json:"total_cost_usd"`
}

func collectClaudeDetails(cfg *config.Config, run *pipeline.RunState, engine, driver string, events []Event, records []map[string]any, errorsPath string) EngineDetails {
	detail := EngineDetails{
		Engine:   engine,
		Driver:   driver,
		Source:   "",
		Warnings: []string{},
		Items:    []EngineDetailItem{},
	}
	corr := walkEngineCorrelations(engine, events, records)
	items := make([]EngineDetailItem, 0)
	resultRawCount := 0
	sessionItemCount := 0

	ensureCorr := func(sessionID string, record map[string]any) *engineCorrelation {
		existing, ok := corr[sessionID]
		if !ok || existing == nil {
			existing = &engineCorrelation{ExitCode: -1, ArtifactPaths: []string{}}
			corr[sessionID] = existing
		}
		if existing.Stage == "" {
			existing.Stage = strings.TrimSpace(stringValue(record["stage"]))
		}
		if existing.Step == "" {
			existing.Step = strings.TrimSpace(stringValue(record["step"]))
		}
		if value, ok := record["exit_code"]; ok {
			existing.ExitCode = intValue(value)
		}
		if paths := stringSliceValue(record["artifact_paths"]); len(paths) > 0 {
			existing.ArtifactPaths = paths
		}
		return existing
	}

	for _, record := range records {
		if strings.TrimSpace(stringValue(record["engine"])) != engine {
			continue
		}
		rawText := stringValue(record["raw"])
		if rawText == "" {
			continue
		}
		rawSessionID := strings.TrimSpace(stringValue(record["session_id"]))
		parsed, parseErr := parseClaudeRaw(rawText)
		sessionID := rawSessionID
		if parseErr == nil && strings.TrimSpace(parsed.SessionID) != "" {
			sessionID = strings.TrimSpace(parsed.SessionID)
			if rawSessionID != "" && rawSessionID != sessionID {
				ensureCorr(rawSessionID, record)
			}
		}
		correlation := ensureCorr(sessionID, record)
		stage := strings.TrimSpace(stringValue(record["stage"]))
		step := strings.TrimSpace(stringValue(record["step"]))
		exitCode := -1
		if value, ok := record["exit_code"]; ok {
			exitCode = intValue(value)
		}
		kind := "error"
		summary := ""
		excerpt := rawText
		if parseErr != nil {
			summary = "Result.Raw inválido/truncado"
			kind = "error"
		} else {
			if strings.TrimSpace(parsed.Result) != "" {
				excerpt = parsed.Result
			}
			kind = "info"
			if parsed.IsError || isErrorSubtypeOrType(parsed.Type, parsed.Subtype) {
				kind = "error"
			}
			header := strings.TrimSpace(parsed.Type)
			if parsed.Subtype != "" {
				if header != "" {
					header += "/"
				}
				header += parsed.Subtype
			}
			summary = firstLineOr(excerpt, header)
		}
		if correlation != nil {
			if stage == "" {
				stage = correlation.Stage
			}
			if step == "" {
				step = correlation.Step
			}
		}
		item := EngineDetailItem{
			Stage:         stage,
			Step:          step,
			SessionID:     sessionID,
			Source:        "result_raw",
			Kind:          kind,
			Summary:       summary,
			Excerpt:       excerpt,
			ExitCode:      exitCode,
			ArtifactPaths: append([]string{}, stringSliceValue(record["artifact_paths"])...),
		}
		if item.ArtifactPaths == nil {
			item.ArtifactPaths = []string{}
		}
		items = append(items, item)
		resultRawCount++
	}

	baseDir, searched := resolveClaudeProjectsDir()
	sessionIDs := make([]string, 0, len(corr))
	for sessionID := range corr {
		if strings.TrimSpace(sessionID) != "" {
			sessionIDs = append(sessionIDs, sessionID)
		}
	}
	sort.Strings(sessionIDs)

	location := baseDir
	if location == "" {
		location = strings.Join(searched, ", ")
	}
	if location == "" {
		location = "-"
	}

	for _, sessionID := range sessionIDs {
		if !isSafeClaudeSessionID(sessionID) {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("sessão Claude %s inválida: session_id inseguro", sessionID))
			continue
		}
		path := ""
		if baseDir != "" {
			path = findClaudeSessionFile(baseDir, run.Worktree, sessionID)
		}
		if path == "" {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("sessão Claude %s não encontrada em %s", sessionID, location))
			continue
		}
		lines, err := readTailLines(path, 256*1024, 200)
		if err != nil {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("sessão Claude %s ilegível: %v", sessionID, err))
			continue
		}
		invalidLines := 0
		sessionEntries := make([]EngineDetailItem, 0)
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			var object map[string]any
			if err := json.Unmarshal([]byte(trimmed), &object); err != nil {
				invalidLines++
				continue
			}
			item, ok := claudeSessionItem(object, corr[sessionID], sessionID)
			if !ok {
				continue
			}
			sessionEntries = append(sessionEntries, item)
			if len(sessionEntries) > MaxEngineDetailItems {
				sessionEntries = sessionEntries[len(sessionEntries)-MaxEngineDetailItems:]
			}
		}
		if invalidLines > 0 {
			detail.Warnings = append(detail.Warnings, fmt.Sprintf("sessão Claude %s: %d linha(s) JSON inválida(s)", sessionID, invalidLines))
		}
		if len(sessionEntries) > 0 {
			items = append(items, sessionEntries...)
			sessionItemCount += len(sessionEntries)
		}
	}

	detail.Items = items
	if len(items) == 0 {
		detail.Available = false
		if len(detail.Warnings) == 0 {
			detail.Warnings = append(detail.Warnings, "sem sessão Claude identificada; sessões procuradas em: "+location)
		}
		fallback := artifactEngineItems(cfg, run, engine, events, records)
		if len(fallback) > 0 {
			detail.Items = fallback
			detail.Source = "artifacts"
		} else {
			detail.Items = []EngineDetailItem{}
			detail.Source = ""
		}
		return detail
	}
	detail.Available = true
	switch {
	case sessionItemCount > 0 && baseDir != "":
		detail.Source = baseDir
	case resultRawCount > 0 && errorsPath != "":
		detail.Source = errorsPath
	case resultRawCount > 0:
		detail.Source = "engine-errors.jsonl"
	default:
		detail.Source = baseDir
	}
	return detail
}

func parseClaudeRaw(raw string) (*claudeRawResult, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("raw vazio")
	}
	var parsed claudeRawResult
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, err
	}
	if parsed.Type == "" && parsed.Subtype == "" && parsed.Result == "" && parsed.SessionID == "" && !parsed.IsError {
		return nil, fmt.Errorf("json sem campos esperados")
	}
	return &parsed, nil
}

func isErrorSubtypeOrType(valueType, subtype string) bool {
	combined := strings.ToLower(strings.TrimSpace(valueType + " " + subtype))
	return strings.Contains(combined, "error") || strings.Contains(combined, "fail")
}

func claudeSessionItem(object map[string]any, correlation *engineCorrelation, sessionID string) (EngineDetailItem, bool) {
	valueType := strings.ToLower(strings.TrimSpace(stringValue(object["type"])))
	subtype := strings.ToLower(strings.TrimSpace(stringValue(object["subtype"])))
	isError := boolValue(object["is_error"])
	hasErrorField := false
	if value, ok := object["error"]; ok && strings.TrimSpace(stringValue(value)) != "" {
		hasErrorField = true
	}
	role := ""
	if message, ok := object["message"].(map[string]any); ok {
		role = strings.ToLower(strings.TrimSpace(stringValue(message["role"])))
	}
	relevant := valueType == "assistant" || valueType == "result" || valueType == "error" ||
		isError || hasErrorField || strings.Contains(subtype, "error") || role == "assistant"
	if !relevant {
		return EngineDetailItem{}, false
	}
	texts := make([]string, 0)
	hasError := isError || hasErrorField || valueType == "error" || strings.Contains(subtype, "error")
	collectRelevantTexts(object, relevantJSONTextKeys, &texts, &hasError, 0)
	excerpt := strings.Join(texts, "\n")
	header := strings.TrimSpace(valueType)
	if subtype != "" {
		if header != "" {
			header += "/"
		}
		header += subtype
	}
	if strings.TrimSpace(excerpt) == "" {
		excerpt = header
	}
	if strings.TrimSpace(excerpt) == "" {
		return EngineDetailItem{}, false
	}
	kind := "info"
	if hasError {
		kind = "error"
	}
	item := EngineDetailItem{
		Stage:         "",
		Step:          "",
		SessionID:     sessionID,
		Source:        "claude_session",
		Kind:          kind,
		Summary:       firstLineOr(excerpt, header),
		Excerpt:       excerpt,
		ExitCode:      -1,
		ArtifactPaths: []string{},
	}
	if correlation != nil {
		item.Stage = correlation.Stage
		item.Step = correlation.Step
		item.ExitCode = correlation.ExitCode
		if len(correlation.ArtifactPaths) > 0 {
			item.ArtifactPaths = append([]string{}, correlation.ArtifactPaths...)
		}
	}
	return item, true
}

func resolveClaudeProjectsDir() (string, []string) {
	if value, ok := os.LookupEnv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR"); ok {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed, []string{trimmed}
		}
	}
	searched := make([]string, 0, 2)
	if configDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); configDir != "" {
		path := filepath.Join(configDir, "projects")
		searched = append(searched, path)
		if isDirectory(path) {
			return path, searched
		}
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		path := filepath.Join(home, ".claude", "projects")
		searched = append(searched, path)
		if isDirectory(path) {
			return path, searched
		}
	}
	return "", searched
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isSafeClaudeSessionID(sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID == "." || sessionID == ".." {
		return false
	}
	if filepath.IsAbs(sessionID) || filepath.VolumeName(sessionID) != "" {
		return false
	}
	if strings.HasPrefix(sessionID, "/") || strings.HasPrefix(sessionID, "\\") {
		return false
	}
	if strings.ContainsAny(sessionID, `/\`) {
		return false
	}
	if strings.Contains(sessionID, "..") {
		return false
	}
	return filepath.Base(sessionID) == sessionID
}

func findClaudeSessionFile(base, worktree, sessionID string) string {
	base = strings.TrimSpace(base)
	sessionID = strings.TrimSpace(sessionID)
	if base == "" || sessionID == "" || !isSafeClaudeSessionID(sessionID) {
		return ""
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return ""
	}
	realBase := baseAbs
	if resolved, err := filepath.EvalSymlinks(baseAbs); err == nil {
		realBase = resolved
	}
	withinBase := func(path string) bool {
		absPath, err := filepath.Abs(path)
		if err != nil {
			return false
		}
		candidate := absPath
		if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
			candidate = resolved
		}
		rel, err := filepath.Rel(realBase, candidate)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return false
		}
		return true
	}
	for _, slug := range claudeSlugCandidates(worktree) {
		if !isSafeClaudeSessionID(slug) {
			continue
		}
		path := filepath.Join(baseAbs, slug, sessionID+".jsonl")
		if withinBase(path) && isRegularReadableFile(path) {
			return path
		}
	}
	entries, err := os.ReadDir(baseAbs)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(baseAbs, entry.Name(), sessionID+".jsonl")
		if withinBase(path) && isRegularReadableFile(path) {
			return path
		}
	}
	return ""
}

func claudeSlugCandidates(worktree string) []string {
	worktree = strings.TrimSpace(worktree)
	if worktree == "" {
		return nil
	}
	inputs := make([]string, 0, 3)
	if abs, err := filepath.Abs(worktree); err == nil {
		inputs = append(inputs, filepath.ToSlash(abs))
	}
	inputs = append(inputs, filepath.ToSlash(worktree), filepath.Base(worktree))
	seen := map[string]bool{}
	out := make([]string, 0)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		out = append(out, value)
	}
	for _, input := range inputs {
		raw := make([]rune, 0, len(input))
		for _, r := range input {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				raw = append(raw, r)
			} else {
				raw = append(raw, '-')
			}
		}
		slug := string(raw)
		add(slug)
		add(collapseDashes(slug))
		add(strings.TrimLeft(slug, "-"))
		add(strings.Trim(collapseDashes(slug), "-"))
	}
	return out
}

func collapseDashes(value string) string {
	var builder strings.Builder
	lastDash := false
	for _, r := range value {
		if r == '-' {
			if lastDash {
				continue
			}
			lastDash = true
		} else {
			lastDash = false
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

func readTailLines(path string, maxBytes int64, maxLines int) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var start int64
	if info, err := file.Stat(); err == nil && info.Size() > maxBytes {
		start = info.Size() - maxBytes
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, nil
}
