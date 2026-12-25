package diagnose

import (
	"os"
	"sort"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

type ciEventMeta struct {
	Check         string
	Provider      string
	ProviderRunID string
	ProviderJobID string
	Conclusion    string
	URL           string
	LogPath       string
	Reason        string
}

func buildCI(cfg *config.Config, run *pipeline.RunState, events []Event, warnings *[]string) []CIEntry {
	entries := map[string]*CIEntry{}
	order := make([]string, 0)
	getEntry := func(check string) *CIEntry {
		trimmed := strings.TrimSpace(check)
		key := strings.ToLower(trimmed)
		if entry, ok := entries[key]; ok {
			return entry
		}
		entry := &CIEntry{Check: trimmed}
		entries[key] = entry
		order = append(order, key)
		return entry
	}

	if run.CIFix != nil {
		keys := make([]string, 0, len(run.CIFix.CILogs))
		for key := range run.CIFix.CILogs {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, mapKey := range keys {
			logState := run.CIFix.CILogs[mapKey]
			check := strings.TrimSpace(logState.Check)
			if check == "" {
				check = strings.TrimSpace(mapKey)
			}
			if check == "" {
				continue
			}
			entry := getEntry(check)
			entry.Check = check
			entry.Provider = firstString(entry.Provider, logState.Provider)
			entry.ProviderRunID = firstString(entry.ProviderRunID, logState.ProviderRunID)
			entry.ProviderJobID = firstString(entry.ProviderJobID, logState.ProviderJobID)
			entry.Conclusion = firstString(entry.Conclusion, logState.Conclusion)
			entry.URL = firstString(entry.URL, logState.URL)
			entry.LogPath = firstString(entry.LogPath, logState.Path)
			entry.Truncated = entry.Truncated || logState.Truncated
			if logState.OriginalBytes > 0 {
				entry.OriginalBytes = logState.OriginalBytes
			}
			entry.LastError = firstString(entry.LastError, sanitizeText(logState.LastError, 4096))
			if !logState.CapturedAt.IsZero() && entry.CapturedAt == "" {
				entry.CapturedAt = logState.CapturedAt.UTC().Format(time.RFC3339)
			}
		}
		if check := strings.TrimSpace(run.CIFix.LastCheck); check != "" {
			key := strings.ToLower(check)
			if _, exists := entries[key]; !exists {
				entry := getEntry(check)
				entry.Check = check
				entry.Provider = firstString(entry.Provider, run.CIFix.Provider)
				entry.ProviderRunID = firstString(entry.ProviderRunID, run.CIFix.LastRunID)
				entry.ProviderJobID = firstString(entry.ProviderJobID, run.CIFix.LastJobID)
				entry.LastError = firstString(entry.LastError, sanitizeText(run.CIFix.LastError, 4096))
			}
		}
	}

	eventMeta := map[string]*ciEventMeta{}
	eventOrder := make([]string, 0)
	for _, event := range events {
		if eventName(event) != "ci.fix.blocked" {
			continue
		}
		check := strings.TrimSpace(stringValue(event["check"]))
		if check == "" {
			continue
		}
		key := strings.ToLower(check)
		meta, ok := eventMeta[key]
		if !ok {
			meta = &ciEventMeta{Check: check}
			eventMeta[key] = meta
			eventOrder = append(eventOrder, key)
		}
		meta.Provider = firstString(event["provider"], meta.Provider)
		meta.ProviderRunID = firstString(event["provider_run_id"], event["gh_run_id"], meta.ProviderRunID)
		meta.ProviderJobID = firstString(event["provider_job_id"], event["gh_job_id"], meta.ProviderJobID)
		meta.Conclusion = firstString(event["conclusion"], meta.Conclusion)
		meta.URL = firstString(event["check_url"], event["url"], meta.URL)
		meta.LogPath = firstString(event["log_path"], meta.LogPath)
		meta.Reason = firstString(event["reason"], meta.Reason)
	}
	for _, key := range eventOrder {
		meta := eventMeta[key]
		entry := getEntry(meta.Check)
		entry.Provider = firstString(entry.Provider, meta.Provider)
		entry.ProviderRunID = firstString(entry.ProviderRunID, meta.ProviderRunID)
		entry.ProviderJobID = firstString(entry.ProviderJobID, meta.ProviderJobID)
		entry.Conclusion = firstString(entry.Conclusion, meta.Conclusion)
		entry.URL = firstString(entry.URL, meta.URL)
		entry.LogPath = firstString(entry.LogPath, meta.LogPath)
		entry.LastError = firstString(entry.LastError, sanitizeText(meta.Reason, 4096))
	}

	blockers := parseCIBlockersMetadata(cfg, run, warnings)
	if blockers.Check != "" {
		entry := getEntry(blockers.Check)
		entry.Provider = firstString(entry.Provider, blockers.Provider)
		entry.ProviderRunID = firstString(entry.ProviderRunID, blockers.Run)
		entry.ProviderJobID = firstString(entry.ProviderJobID, blockers.Job)
		entry.Conclusion = firstString(entry.Conclusion, blockers.Conclusion)
		entry.URL = firstString(entry.URL, blockers.CheckURL)
		entry.LogPath = firstString(entry.LogPath, blockers.LogPath)
	}

	result := make([]CIEntry, 0, len(entries))
	for _, key := range order {
		entry := entries[key]
		configured := entry.LogPath
		found := false
		candidates := pipeline.PersistedCILogCandidates(cfg, run, entry.Check, pipeline.CILogState{Path: configured})
		for _, candidate := range candidates {
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			file, err := os.Open(candidate)
			if err != nil {
				continue
			}
			_ = file.Close()
			entry.LogPath = candidate
			entry.LogAvailable = true
			found = true
			break
		}
		if !found {
			entry.LogPath = configured
			entry.LogAvailable = false
		}
		entry.Check = sanitizeText(entry.Check, 4096)
		entry.Provider = sanitizeText(entry.Provider, 4096)
		entry.ProviderRunID = sanitizeText(entry.ProviderRunID, 4096)
		entry.ProviderJobID = sanitizeText(entry.ProviderJobID, 4096)
		entry.Conclusion = sanitizeText(entry.Conclusion, 4096)
		entry.URL = sanitizeText(entry.URL, 4096)
		entry.LogPath = sanitizeText(entry.LogPath, 4096)
		entry.LastError = sanitizeText(entry.LastError, 4096)
		result = append(result, *entry)
	}
	sort.Slice(result, func(i, j int) bool {
		left := strings.ToLower(result[i].Check)
		right := strings.ToLower(result[j].Check)
		if left == right {
			return result[i].Check < result[j].Check
		}
		return left < right
	})
	if result == nil {
		result = []CIEntry{}
	}
	return result
}
