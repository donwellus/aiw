package diagnose

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

var fixedArtifactNames = map[string]bool{
	"questions.md":   true,
	"spec-review.md": true,
	"plan-review.md": true,
	"ci-blockers.md": true,
	"test.log":       true,
}

var stageArtifactPatterns = map[string][]string{
	"intake":       {"intake.md", "intake.output.md", "questions.md", "assumptions.md"},
	"requirements": {"spec.md", "spec-review.md", "requirements.output.md", "spec-validator.output.md", "questions.md", "assumptions.md"},
	"architect":    {"plan.md", "plan.md.adr.md", "plan-review.md", "architect.output.md", "plan-validator.output.md", "assumptions.md"},
	"implement":    {"implement.md", "implement.output.md", "diff.patch"},
	"test":         {"test.log", "test.output.md", "correction*.md", "correction*.output.md"},
	"review":       {"review*.md", "review.output.md", "review-part-*.output.md", "diff.patch"},
	"deliver":      {"deliver.md", "pr.md", "pr.json", "ci-blockers.md", "ci-failure-*.log", "delivery-size-blocked.md", "conflict*.md", "conflict*.output.md"},
}

func buildArtifacts(cfg *config.Config, run *pipeline.RunState, opts Options, warnings *[]string) []Artifact {
	names := selectArtifactNames(cfg, run, opts.Stage)
	out := make([]Artifact, 0, len(names))
	for _, name := range names {
		path, ok := resolveArtifactPath(cfg, run, name, warnings)
		if !ok {
			continue
		}
		artifact, ok := readArtifact(path, name, warnings)
		if !ok {
			continue
		}
		out = append(out, artifact)
		if len(out) >= MaxArtifacts {
			break
		}
	}
	if out == nil {
		out = []Artifact{}
	}
	return out
}

func availableArtifactNames(cfg *config.Config, run *pipeline.RunState) map[string]bool {
	names := map[string]bool{}
	for key := range run.Artifacts {
		names[filepath.Base(key)] = true
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	dirs := []string{runDir}
	if strings.TrimSpace(run.Worktree) != "" {
		dirs = append([]string{
			filepath.Join(run.Worktree, ".aiw-run"),
			filepath.Join(runDir, pipeline.ParkedArtifactsDirName),
		}, dirs...)
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			names[entry.Name()] = true
		}
	}
	return names
}

func selectArtifactNames(cfg *config.Config, run *pipeline.RunState, stage string) []string {
	available := availableArtifactNames(cfg, run)
	selected := make([]string, 0)
	if stage == "" {
		for name := range available {
			base := filepath.Base(name)
			if fixedArtifactNames[base] || strings.HasSuffix(base, ".output.md") {
				selected = append(selected, name)
			}
		}
	} else {
		patterns := stageArtifactPatterns[stage]
		for name := range available {
			base := filepath.Base(name)
			for _, pattern := range patterns {
				if matched, err := filepath.Match(pattern, base); err == nil && matched {
					selected = append(selected, name)
					break
				}
			}
		}
	}
	sort.Strings(selected)
	if len(selected) > MaxArtifacts {
		selected = selected[:MaxArtifacts]
	}
	return selected
}

func resolveArtifactPath(cfg *config.Config, run *pipeline.RunState, name string, warnings *[]string) (string, bool) {
	candidates := make([]string, 0, 4)
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	if run.Artifacts != nil {
		if path := strings.TrimSpace(run.Artifacts[name]); path != "" {
			candidates = append(candidates, path)
		}
		for key, path := range run.Artifacts {
			if key == name || filepath.Base(key) != name || strings.TrimSpace(path) == "" {
				continue
			}
			candidates = append(candidates, path)
		}
	}
	if strings.TrimSpace(run.Worktree) != "" {
		candidates = append(candidates,
			filepath.Join(run.Worktree, ".aiw-run", name),
			filepath.Join(runDir, pipeline.ParkedArtifactsDirName, name),
		)
	}
	candidates = append(candidates, filepath.Join(runDir, name))

	seen := map[string]bool{}
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		info, err := os.Stat(candidate)
		if err != nil {
			if !os.IsNotExist(err) {
				addWarning(warnings, "artefato %s: %v", name, err)
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		file, err := os.Open(candidate)
		if err != nil {
			addWarning(warnings, "artefato %s: %v", name, err)
			continue
		}
		_ = file.Close()
		return candidate, true
	}
	return "", false
}

func readLimitedFile(path string, limit int64) ([]byte, int64, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer file.Close()
	var original int64
	if info, err := file.Stat(); err == nil {
		original = info.Size()
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, 0, false, err
	}
	truncated := int64(len(data)) > limit
	if truncated {
		data = data[:limit]
	}
	if original == 0 && len(data) > 0 {
		original = int64(len(data))
	}
	return data, original, truncated, nil
}

func readArtifact(path, name string, warnings *[]string) (Artifact, bool) {
	data, originalBytes, fileTruncated, err := readLimitedFile(path, MaxArtifactReadBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			addWarning(warnings, "artefato %s: %v", name, err)
		}
		return Artifact{}, false
	}
	base := filepath.Base(name)
	isBlockingFile := base == "questions.md" || base == "spec-review.md" || base == "plan-review.md" || base == "ci-blockers.md"
	isTestLog := base == "test.log"

	lines := make([]string, 0)
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}

	var previewCandidates, blockingCandidates []string
	switch {
	case isBlockingFile:
		seenBlocking := map[string]bool{}
		for _, line := range lines {
			if strings.Contains(strings.ToUpper(line), "BLOCKING") {
				if len(blockingCandidates) < MaxPreviewLines && !seenBlocking[line] {
					seenBlocking[line] = true
					blockingCandidates = append(blockingCandidates, line)
				}
				continue
			}
			if len(previewCandidates) < MaxPreviewLines {
				previewCandidates = append(previewCandidates, line)
			}
		}
	case isTestLog:
		if len(lines) <= MaxPreviewLines*2 {
			previewCandidates = append(previewCandidates, lines...)
		} else {
			indexes := map[int]bool{}
			for i := 0; i < MaxPreviewLines; i++ {
				indexes[i] = true
				indexes[len(lines)-1-i] = true
			}
			for i, line := range lines {
				if indexes[i] {
					previewCandidates = append(previewCandidates, line)
				}
			}
		}
	default:
		for _, line := range lines {
			if len(previewCandidates) >= MaxPreviewLines {
				break
			}
			previewCandidates = append(previewCandidates, line)
		}
	}

	artifact := Artifact{
		Name:          name,
		Path:          path,
		Preview:       make([]string, 0),
		Blocking:      make([]string, 0),
		Truncated:     fileTruncated,
		OriginalBytes: originalBytes,
	}
	budget := MaxArtifactPreviewBytes
	appendCandidates := func(candidates []string) []string {
		out := make([]string, 0, len(candidates))
		for _, raw := range candidates {
			line, lineTruncated := truncatePreviewLine(raw)
			if lineTruncated {
				artifact.Truncated = true
			}
			if len(line)+1 > budget {
				artifact.Truncated = true
				break
			}
			budget -= len(line) + 1
			out = append(out, line)
		}
		return out
	}
	artifact.Preview = appendCandidates(previewCandidates)
	artifact.Blocking = appendCandidates(blockingCandidates)
	return artifact, true
}

func truncatePreviewLine(line string) (string, bool) {
	line = strings.ReplaceAll(line, "\r", "")
	line = strings.ReplaceAll(line, "\n", " ")
	line = ci.RedactSecrets(strings.TrimSpace(line))
	if len(line) <= MaxPreviewLineBytes {
		return line, false
	}
	suffix := "...(truncado)"
	cut := MaxPreviewLineBytes - len(suffix)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + suffix, true
}

// parseCIGitHubBlockersMetadata lê metadados textuais de ci-blockers.md.
type ciBlockersMetadata struct {
	Check      string
	Provider   string
	Run        string
	Job        string
	CheckURL   string
	Conclusion string
	LogPath    string
}

func parseCIBlockersMetadata(cfg *config.Config, run *pipeline.RunState, warnings *[]string) ciBlockersMetadata {
	path, ok := resolveArtifactPath(cfg, run, "ci-blockers.md", warnings)
	if !ok {
		return ciBlockersMetadata{}
	}
	data, _, _, err := readLimitedFile(path, MaxArtifactReadBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			addWarning(warnings, "artefato ci-blockers.md: %v", err)
		}
		return ciBlockersMetadata{}
	}
	var meta ciBlockersMetadata
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			continue
		}
		key, value := splitMetadataLine(line)
		if key == "" || value == "" {
			continue
		}
		value = sanitizeText(value, 4096)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "check":
			if meta.Check == "" {
				meta.Check = value
			}
		case "provider":
			if meta.Provider == "" {
				meta.Provider = value
			}
		case "run":
			if meta.Run == "" {
				meta.Run = value
			}
		case "job":
			if meta.Job == "" {
				meta.Job = value
			}
		case "check url":
			if meta.CheckURL == "" {
				meta.CheckURL = value
			}
		case "conclusão", "conclusao":
			if meta.Conclusion == "" {
				meta.Conclusion = value
			}
		case "arquivo do log":
			if meta.LogPath == "" {
				meta.LogPath = value
			}
		}
	}
	return meta
}

func splitMetadataLine(line string) (string, string) {
	line = strings.TrimLeft(strings.TrimSpace(line), "-*")
	idx := strings.Index(line, ":")
	if idx < 0 {
		return "", ""
	}
	return strings.TrimSpace(line[:idx]), strings.TrimSpace(line[idx+1:])
}
