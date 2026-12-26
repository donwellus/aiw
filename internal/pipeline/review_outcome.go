package pipeline

import (
	"regexp"
	"strconv"
	"strings"
)

type CorrectionOutcomeKind string

const (
	OutcomeFixed              CorrectionOutcomeKind = "FIXED"
	OutcomeDisputed           CorrectionOutcomeKind = "DISPUTED"
	OutcomeNeedsClarification CorrectionOutcomeKind = "NEEDS_CLARIFICATION"
)

type CorrectionOutcome struct {
	Kind             CorrectionOutcomeKind
	Response         string
	SuggestedCommand string
}

type parsedCorrectionOutcome struct {
	outcome CorrectionOutcome
	ref     int // 1-based explícito; 0 quando ausente
}

var (
	correctionRefPattern     = regexp.MustCompile(`(?i)^\[B([0-9]+)\]`)
	correctionCommandPattern = regexp.MustCompile(`(?i)^([*_` + "`" + `]*)\s*(COMANDO\s+SUGERIDO|COMANDO|SUGGESTED_COMMAND)\s*([*_` + "`" + `]*)\s*:\s*(.*)$`)
	correctionCommandInline  = regexp.MustCompile(`(?i)(?:^|\s)(COMANDO\s+SUGERIDO|COMANDO|SUGGESTED_COMMAND)\s*:\s*`)
)

func stripCorrectionBullet(line string) string {
	value := strings.TrimSpace(line)
	if strings.HasPrefix(value, "- ") || strings.HasPrefix(value, "* ") {
		value = strings.TrimSpace(value[2:])
	}
	return value
}

func trimWrappingMarkers(value string) string {
	value = strings.TrimSpace(value)
	for _, pair := range [][2]string{{"**", "**"}, {"__", "__"}, {"`", "`"}, {"*", "*"}, {"_", "_"}} {
		if len(value) >= len(pair[0])+len(pair[1]) && strings.HasPrefix(value, pair[0]) && strings.HasSuffix(value, pair[1]) {
			value = strings.TrimSpace(value[len(pair[0]) : len(value)-len(pair[1])])
		}
	}
	return value
}

func parseCorrectionOutcomeLine(line string) (parsedCorrectionOutcome, bool) {
	value := stripCorrectionBullet(line)
	if value == "" {
		return parsedCorrectionOutcome{}, false
	}
	// Marcadores de ênfase/código abrindo o desfecho.
	for len(value) > 0 && strings.ContainsRune("*_`", rune(value[0])) {
		value = value[1:]
	}
	value = strings.TrimLeft(value, " \t")
	if value == "" {
		return parsedCorrectionOutcome{}, false
	}
	upper := strings.ToUpper(value)
	var kind CorrectionOutcomeKind
	var keywordLen int
	for _, candidate := range []CorrectionOutcomeKind{OutcomeNeedsClarification, OutcomeDisputed, OutcomeFixed} {
		word := string(candidate)
		if strings.HasPrefix(upper, word) {
			kind = candidate
			keywordLen = len(word)
			break
		}
	}
	if kind == "" {
		return parsedCorrectionOutcome{}, false
	}
	rest := value[keywordLen:]
	// Remove marcadores de ênfase/código fechando a palavra-chave.
	for len(rest) > 0 && strings.ContainsRune("*_`", rune(rest[0])) {
		rest = rest[1:]
	}
	if rest != "" {
		switch rest[0] {
		case ':', '[', ' ', '\t', '\r':
		default:
			return parsedCorrectionOutcome{}, false
		}
	}
	rest = strings.TrimLeft(rest, " \t")
	ref := 0
	if match := correctionRefPattern.FindStringSubmatch(rest); match != nil {
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 1 {
			return parsedCorrectionOutcome{}, false
		}
		ref = n
		rest = strings.TrimSpace(rest[len(match[0]):])
	}
	if strings.HasPrefix(rest, ":") {
		rest = rest[1:]
		if len(rest) > 0 && strings.ContainsRune("*_`", rune(rest[0])) {
			for len(rest) > 0 && strings.ContainsRune("*_`", rune(rest[0])) {
				rest = rest[1:]
			}
		}
		rest = strings.TrimSpace(rest)
	}
	response := rest
	command := ""
	if loc := correctionCommandInline.FindStringSubmatchIndex(response); loc != nil {
		command = cleanCorrectionCommand(response[loc[1]:])
		response = strings.TrimSpace(response[:loc[0]])
	}
	response = strings.TrimSpace(response)
	return parsedCorrectionOutcome{
		outcome: CorrectionOutcome{
			Kind:             kind,
			Response:         response,
			SuggestedCommand: command,
		},
		ref: ref,
	}, true
}

func parseCorrectionCommandLine(line string) (string, bool) {
	value := stripCorrectionBullet(line)
	if value == "" {
		return "", false
	}
	match := correctionCommandPattern.FindStringSubmatch(value)
	if match == nil {
		return "", false
	}
	return cleanCorrectionCommand(match[4]), true
}

func cleanCorrectionCommand(value string) string {
	value = strings.TrimSpace(value)
	return trimWrappingMarkers(value)
}

func parseCorrectionOutcomes(content string) []parsedCorrectionOutcome {
	var outcomes []parsedCorrectionOutcome
	current := -1
	for _, line := range strings.Split(content, "\n") {
		if parsed, ok := parseCorrectionOutcomeLine(line); ok {
			outcomes = append(outcomes, parsed)
			current = len(outcomes) - 1
			continue
		}
		if current < 0 {
			continue
		}
		if command, ok := parseCorrectionCommandLine(line); ok {
			outcomes[current].outcome.SuggestedCommand = command
		}
	}
	return outcomes
}

func correctionResponsePath(response string) string {
	value := strings.TrimSpace(response)
	if value == "" {
		return ""
	}
	// Remove crases/bullets iniciais e pega o primeiro token antes de espaço,
	// dois-pontos ou pontuação final simples.
	value = strings.TrimLeft(value, "`*_ ")
	if idx := strings.IndexAny(value, " \t\r\n"); idx >= 0 {
		value = value[:idx]
	}
	value = strings.Trim(value, "`*_.,;:()[]{}\"'")
	return value
}

func resolveCorrectionOutcomes(blocking []string, correction string) []*CorrectionOutcome {
	parsed := parseCorrectionOutcomes(correction)
	if len(parsed) == 0 || len(blocking) == 0 {
		return nil
	}
	normalizedBlocking := make([]string, len(blocking))
	blockingLocations := make([]reviewBlockerLocation, len(blocking))
	blockingLocated := make([]bool, len(blocking))
	for i, item := range blocking {
		normalizedBlocking[i] = normalizeBlockerText(item)
		blockingLocations[i], blockingLocated[i] = blockerLocationOf(item)
	}

	result := make([]*CorrectionOutcome, len(blocking))
	any := false
	for _, entry := range parsed {
		idx := -1
		switch {
		case entry.ref > 0:
			if entry.ref <= len(blocking) {
				idx = entry.ref - 1
			} else {
				// Referência explícita fora de faixa: descarta sem fallback.
				continue
			}
		default:
			responseNorm := normalizeBlockerText(entry.outcome.Response)
			if responseNorm != "" {
				var matches []int
				for i, normalized := range normalizedBlocking {
					if normalized == responseNorm {
						matches = append(matches, i)
					}
				}
				if len(matches) == 1 {
					idx = matches[0]
				} else if len(matches) > 1 {
					continue
				}
			}
			if idx < 0 {
				response := strings.TrimSpace(entry.outcome.Response)
				if location, ok := parseReviewBlockerLocation(response); ok {
					var matches []int
					for i := range blocking {
						if blockingLocated[i] && locationsOverlap(location, blockingLocations[i]) {
							matches = append(matches, i)
						}
					}
					if len(matches) == 1 {
						idx = matches[0]
					} else {
						continue
					}
				} else if pathValue := correctionResponsePath(response); pathValue != "" && validReviewBlockerPath(pathValue) {
					var matches []int
					for i := range blocking {
						if blockingLocated[i] && blockingLocations[i].Path == pathValue {
							matches = append(matches, i)
						}
					}
					if len(matches) == 1 {
						idx = matches[0]
					} else {
						continue
					}
				} else {
					continue
				}
			}
		}
		if idx < 0 || idx >= len(blocking) {
			continue
		}
		outcome := entry.outcome
		result[idx] = &outcome
		any = true
	}
	if !any {
		return nil
	}
	return result
}

// mapCorrectionOutcomes transfere os desfechos calculados sobre os bloqueios
// que geraram a correção para a lista de bloqueios da revisão corrente,
// associando por identidade (texto normalizado ou localização única).
func mapCorrectionOutcomes(inputs []string, outcomes []*CorrectionOutcome, current []string) []*CorrectionOutcome {
	if len(current) == 0 || len(inputs) == 0 || len(outcomes) == 0 {
		return nil
	}
	result := make([]*CorrectionOutcome, len(current))
	for i, outcome := range outcomes {
		if outcome == nil || i >= len(inputs) {
			continue
		}
		inputText := inputs[i]
		var matches []int
		inputNorm := normalizeBlockerText(inputText)
		inputLoc, inputLocated := blockerLocationOf(inputText)
		// Prioriza igualdade de texto normalizado; localização só é fallback
		// quando nenhum bloqueio atual casa por texto (evita que dois bloqueios
		// na mesma localização com textos diferentes invalidem o match exato).
		if inputNorm != "" {
			for j, candidate := range current {
				if normalizeBlockerText(candidate) == inputNorm {
					matches = append(matches, j)
				}
			}
		}
		if len(matches) == 0 && inputLocated {
			for j, candidate := range current {
				if loc, ok := blockerLocationOf(candidate); ok && locationsOverlap(inputLoc, loc) {
					matches = append(matches, j)
				}
			}
		}
		if len(matches) == 1 {
			copyOutcome := *outcome
			result[matches[0]] = &copyOutcome
		}
	}
	for _, outcome := range result {
		if outcome != nil {
			return result
		}
	}
	return nil
}
