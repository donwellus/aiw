package pipeline

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/jsonfile"
)

// recordEngineError emite o evento engine.error, persiste engine-errors.jsonl
// (redigido/truncado) e registra o artefato na run. Nunca persiste o prompt.
func (p *Pipeline) recordEngineError(run *RunState, billingStage, displayName, engineName, effectiveModel, effectiveVariant, prompt string, res engine.Result, runErr error) {
	runDir := p.runDir(run)
	artifactPath := filepath.Join(runDir, "engine-errors.jsonl")
	model := effectiveModel
	if effectiveVariant != "" && !strings.Contains(model, "#") {
		model = model + "#" + effectiveVariant
	}
	exitCode := res.ExitCode
	if exitCode == 0 {
		exitCode = -1
	}
	stderrText := res.Stderr
	if stderrText == "" {
		stderrText = runErr.Error()
	}
	stderrText = sanitizeErrorText(stderrText, prompt, engine.MaxErrorStderrBytes)
	artifactPaths := p.engineErrorArtifactPaths(run, displayName, res, artifactPath)

	meta := map[string]any{
		"stage":          billingStage,
		"step":           displayName,
		"engine":         engineName,
		"model":          model,
		"command":        sanitizeEngineCommand(res.Command, prompt),
		"exit_code":      exitCode,
		"stderr":         stderrText,
		"artifact_paths": artifactPaths,
		"duration_ms":    res.Duration.Milliseconds(),
		"error":          sanitizeErrorText(runErr.Error(), prompt, engine.MaxErrorTextBytes),
	}
	if res.SessionID != "" {
		meta["session_id"] = res.SessionID
	}
	appendEvent(runDir, "engine.error", meta)

	rawText, rawTruncated, rawOriginal := "", false, 0
	if len(res.Raw) > 0 {
		rawText, rawTruncated, rawOriginal = ci.TruncateLog(
			ci.RedactSecrets(maskPrompt(string(res.Raw), prompt)),
			engine.MaxErrorRawBytes,
		)
	}
	record := make(map[string]any, len(meta)+4)
	for key, value := range meta {
		record[key] = value
	}
	record["time"] = time.Now().UTC().Format(time.RFC3339Nano)
	record["name"] = "engine.error"
	record["raw"] = rawText
	record["raw_truncated"] = rawTruncated
	record["raw_original_bytes"] = rawOriginal
	data, err := jsonfile.Marshal(record)
	if err == nil {
		line := data
		if err := appendFile(artifactPath, line); err != nil && p.Log != nil {
			p.Log.Warn("falha ao gravar engine-errors.jsonl", "error", err)
		}
		if strings.TrimSpace(run.Worktree) != "" {
			workPath := filepath.Join(run.Worktree, ".aiw-run", "engine-errors.jsonl")
			_ = os.MkdirAll(filepath.Dir(workPath), 0o755)
			if err := appendFile(workPath, line); err != nil && p.Log != nil {
				p.Log.Warn("falha ao espelhar engine-errors.jsonl", "error", err)
			}
		}
	}
	if run.Artifacts == nil {
		run.Artifacts = map[string]string{}
	}
	run.Artifacts["engine-errors.jsonl"] = artifactPath
	p.save(run, runDir)
}

func appendFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(data)
	return err
}

func (p *Pipeline) engineErrorArtifactPaths(run *RunState, step string, res engine.Result, errorsPath string) []string {
	set := map[string]bool{}
	if strings.TrimSpace(errorsPath) != "" {
		set[errorsPath] = true
	}
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			set[path] = true
		}
	}
	for _, path := range res.ArtifactPaths {
		add(path)
	}
	outputName := step + ".output.md"
	if path, ok := run.Artifacts[outputName]; ok {
		add(path)
	}
	add(filepath.Join(run.Worktree, ".aiw-run", outputName))
	add(filepath.Join(p.runDir(run), outputName))
	for key, path := range run.Artifacts {
		base := filepath.Base(key)
		if base == outputName || base == step+".md" || strings.HasPrefix(base, step+".") {
			add(path)
		}
	}
	paths := make([]string, 0, len(set))
	for path := range set {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func sanitizeEngineCommand(command, prompt string) string {
	command = maskPrompt(command, prompt)
	command = ci.RedactSecrets(command)
	text, _, _ := ci.TruncateLog(command, engine.MaxErrorCommandBytes)
	text = strings.ReplaceAll(text, "\n", " ")
	return strings.TrimSpace(text)
}

func sanitizeErrorText(text, prompt string, limit int) string {
	text = ci.RedactSecrets(maskPrompt(text, prompt))
	out, _, _ := ci.TruncateLog(text, limit)
	return out
}

func maskPrompt(text, prompt string) string {
	if prompt == "" || text == "" {
		return text
	}
	text = strings.ReplaceAll(text, prompt, "<prompt>")
	if trimmed := strings.TrimSpace(prompt); trimmed != "" {
		text = strings.ReplaceAll(text, trimmed, "<prompt>")
	}
	return text
}
