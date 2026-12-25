package diagnose

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/pipeline"
)

var relevantEventAllowlist = map[string]bool{
	"stage.failed":             true,
	"stage.needs_input":        true,
	"stage.network_wait":       true,
	"validation.rejected":      true,
	"gate.escalated":           true,
	"gate.rejected":            true,
	"ci.fix.blocked":           true,
	"ci.fix.decision":          true,
	"ci.fix.commit_invalid":    true,
	"run.failed":               true,
	"run.paused":               true,
	"run.needs_input":          true,
	"run.canceled":             true,
	"run.resume":               true,
	"engine.error":             true,
	"delivery_size.blocked":    true,
	"external_review.conflict": true,
	"external_review.limit":    true,
	"branch.sync.failed":       true,
	"base.conflict":            true,
	"network.paused":           true,
	"network.unavailable":      true,
}

var relevantEventSuffixes = []string{
	".failed",
	".blocked",
	".rejected",
	".escalated",
	".needs_input",
	".conflict",
	".paused",
}

func readEvents(cfg *config.Config, run *pipeline.RunState, warnings *[]string) []Event {
	path := filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")
	file, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			addWarning(warnings, "falha ao ler events.jsonl: %v", err)
		}
		return []Event{}
	}
	defer file.Close()

	events := make([]Event, 0)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			addWarning(warnings, "events.jsonl linha %d inválida: %v", lineNum, err)
			continue
		}
		if event == nil {
			continue
		}
		events = append(events, Event(event))
	}
	if err := scanner.Err(); err != nil {
		addWarning(warnings, "falha ao ler events.jsonl: %v", err)
	}
	return events
}

func eventName(event Event) string {
	return stringValue(event["name"])
}

func isRelevantEventName(name string) bool {
	if name == "" {
		return false
	}
	if relevantEventAllowlist[name] {
		return true
	}
	if strings.HasPrefix(name, "conflict.") {
		return true
	}
	for _, suffix := range relevantEventSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func buildRelevantEvents(all []Event, run *pipeline.RunState, opts Options) []Event {
	filtered := make([]Event, 0, len(all))
	known := validStageSet(run)
	for _, event := range all {
		if !isRelevantEventName(eventName(event)) {
			continue
		}
		if opts.Stage != "" && !eventMatchesStage(event, opts.Stage, run, known) {
			continue
		}
		filtered = append(filtered, sanitizeEvent(event))
	}
	if opts.Tail > 0 && len(filtered) > opts.Tail {
		filtered = filtered[len(filtered)-opts.Tail:]
	}
	if filtered == nil {
		filtered = []Event{}
	}
	return filtered
}

func eventMatchesStage(event Event, stage string, run *pipeline.RunState, known map[string]bool) bool {
	if rawStage := strings.TrimSpace(stringValue(event["stage"])); rawStage != "" && known[rawStage] {
		return rawStage == stage
	}
	gate := firstString(event["gate"], event["gateName"])
	switch gate {
	case "intake":
		return stage == "intake"
	case "spec":
		return stage == "requirements"
	case "plan", "size":
		return stage == "architect"
	}
	name := eventName(event)
	for _, prefix := range []string{
		"ci.fix.", "delivery_size.", "delivery.", "external_review.",
		"conflict.", "base.", "branch.sync.", "pr.",
	} {
		if strings.HasPrefix(name, prefix) {
			return stage == "deliver"
		}
	}
	return stage == run.Stage
}

func sanitizeEvent(event Event) Event {
	out := make(map[string]any, len(event))
	for key, value := range event {
		out[key] = sanitizeValue(value)
	}
	return Event(out)
}

func sanitizeValue(value any) any {
	switch typed := value.(type) {
	case string:
		return sanitizeText(typed, engine.MaxErrorStderrBytes)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = sanitizeValue(item)
		}
		return out
	case Event:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = sanitizeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeValue(item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = sanitizeText(item, engine.MaxErrorStderrBytes)
		}
		return out
	default:
		return value
	}
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	case fmt.Stringer:
		return typed.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

func firstString(values ...any) string {
	for _, value := range values {
		if s := strings.TrimSpace(stringValue(value)); s != "" {
			return s
		}
	}
	return ""
}

func intValue(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case float32:
		return int(typed)
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n)
		}
		if f, err := typed.Float64(); err == nil {
			return int(f)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return n
		}
	}
	return 0
}

func boolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(typed))
		return b
	default:
		return false
	}
}

func stringSliceValue(value any) []string {
	switch typed := value.(type) {
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if item != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s := stringValue(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if typed == "" {
			return []string{}
		}
		return []string{typed}
	default:
		return []string{}
	}
}

func sanitizeWithLimit(text string, limit int) string {
	return sanitizeText(text, limit)
}
