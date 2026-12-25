package diagnose

import (
	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

func buildRaw(cfg *config.Config, run *pipeline.RunState, events []Event, opts Options, warnings *[]string) []RawRecord {
	records, _ := readEngineErrors(cfg, run, warnings)
	if len(records) == 0 {
		for _, event := range events {
			if eventName(event) != "engine.error" {
				continue
			}
			record := map[string]any{}
			for _, key := range []string{
				"stage", "step", "engine", "command", "exit_code", "stderr", "artifact_paths",
			} {
				if value, ok := event[key]; ok {
					record[key] = value
				}
			}
			record["raw"] = ""
			records = append(records, record)
		}
	}
	filtered := make([]map[string]any, 0, len(records))
	for _, record := range records {
		if opts.Stage != "" && stringValue(record["stage"]) != opts.Stage {
			continue
		}
		filtered = append(filtered, record)
	}
	if len(filtered) > MaxRawRecords {
		filtered = filtered[len(filtered)-MaxRawRecords:]
	}
	out := make([]RawRecord, 0, len(filtered))
	for _, record := range filtered {
		exitCode := -1
		if value, ok := record["exit_code"]; ok {
			exitCode = intValue(value)
		}
		rawText, rawTruncated, rawOriginal := ci.TruncateLog(
			ci.RedactSecrets(stringValue(record["raw"])),
			MaxRawOutputBytes,
		)
		if boolValue(record["raw_truncated"]) {
			rawTruncated = true
		}
		if original := intValue(record["raw_original_bytes"]); original > 0 {
			rawOriginal = original
		}
		artifactPaths := stringSliceValue(record["artifact_paths"])
		if artifactPaths == nil {
			artifactPaths = []string{}
		}
		out = append(out, RawRecord{
			Stage:            stringValue(record["stage"]),
			Step:             stringValue(record["step"]),
			Engine:           stringValue(record["engine"]),
			Command:          sanitizeText(stringValue(record["command"]), MaxRawOutputBytes),
			ExitCode:         exitCode,
			Stderr:           sanitizeText(stringValue(record["stderr"]), MaxRawOutputBytes),
			Raw:              rawText,
			RawTruncated:     rawTruncated,
			RawOriginalBytes: rawOriginal,
			ArtifactPaths:    artifactPaths,
		})
	}
	if out == nil {
		out = []RawRecord{}
	}
	return out
}
