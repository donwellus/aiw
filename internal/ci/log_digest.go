package ci

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// LogDigestStrategy identifica a estratégia determinística usada para montar o
// extrato de log embutido em prompts.
type LogDigestStrategy string

const (
	LogDigestFailureWindow LogDigestStrategy = "failure_window"
	LogDigestIndex         LogDigestStrategy = "index"
	LogDigestHeadTail      LogDigestStrategy = "head_tail"
	LogDigestFull          LogDigestStrategy = "full"
)

// LogDigest é o resultado estruturado de DigestLogForPrompt.
type LogDigest struct {
	Text          string
	Strategy      LogDigestStrategy
	OriginalBytes int
	ShownBytes    int
	LinesTotal    int
	LinesShown    int
	Truncated     bool
	FailureIndex  []string
	OmittedRanges []string
}

const (
	logDigestContextBefore       = 5
	logDigestContextAfter        = 15
	logDigestMaxFailureIndex     = 200
	logDigestFailureSummaryBytes = 240
	logDigestStackWindow         = 5
)

var (
	ansiOSCRe    = regexp.MustCompile(`\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)`)
	ansiCSIRe    = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiSimpleRe = regexp.MustCompile(`\x1b[@-_]`)

	failureLineRe  = regexp.MustCompile(`(?:^|\s)(?:---\s+FAIL\b|FAIL\b)|panic:|Traceback|(?i:\berror:)|(?i:\bfatal\b)|(?:^|[\s(])[^\s:()]+:\d+:\d+(?::|\b)`)
	stackFrameRe   = regexp.MustCompile(`(?i)(?:^|\s)[^\s:()]+\.(?:go|rs|py|js|ts|tsx|jsx|java|kt|c|cc|cpp|h|hpp):\d+(?::\d+)?(?:\s|$)`)
	jsStackRe      = regexp.MustCompile(`^\s+at\s+\S`)
	goFuncFrameRe  = regexp.MustCompile(`^\s*[A-Za-z0-9_./-]+\.[A-Za-z0-9_./-]+\([^)]*\)\s*$`)
	stackTriggerRe = regexp.MustCompile(`panic:|^\s*goroutine\s+\d+|Traceback|Error Trace|AssertionError|(?i:\bassert\b)|(?i:\berror:)|(?:^|\s)FAIL\b|---\s+FAIL`)
	stackContRe    = regexp.MustCompile(`(?i)^\s*(?:expected|got|actual|want|assert|error|panic|traceback|goroutine)\b`)

	golangciTextIssueRe = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?:\s*(.+)$`)
	golangciLocRe       = regexp.MustCompile(`^(.+):(\d+)(?::(\d+))?$`)
	golangciLinterRe    = regexp.MustCompile(`\s*\(([A-Za-z0-9_-]+)\)\s*$`)
)

type digestEntry struct {
	num        int
	text       string
	spanStart  int
	spanEnd    int
	collapsed  bool
	repeatText string
}

func (e digestEntry) cited() string {
	if e.collapsed {
		return e.text
	}
	return fmt.Sprintf("[L%d] %s", e.num, e.text)
}

// DigestLogForPrompt redige segredos e produz um extrato determinístico do log
// limitado a maxBytes, referenciando linhas brutas no formato [L<linha>].
func DigestLogForPrompt(raw string, maxBytes int) LogDigest {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxLogBytes
	}
	originalBytes := len(raw)
	redacted := RedactSecrets(raw)
	return digestRedactedLog(redacted, maxBytes, originalBytes)
}

// TruncateCaptureLog aplica RedactSecrets e limita o log capturado ao teto de
// captura, preservando janelas de falha/cauda e informando o tamanho bruto.
func TruncateCaptureLog(raw string, maxBytes int) (log string, truncated bool, originalBytes int) {
	if maxBytes <= 0 {
		maxBytes = CaptureMaxLogBytes
	}
	originalBytes = len(raw)
	redacted := RedactSecrets(raw)
	if len(redacted) <= maxBytes {
		return redacted, false, originalBytes
	}
	d := digestRedactedLog(redacted, maxBytes, originalBytes)
	return d.Text, true, originalBytes
}

func digestRedactedLog(redacted string, maxBytes, originalBytes int) LogDigest {
	clean, lines, trailingNewline := cleanLogText(redacted)
	d := LogDigest{
		OriginalBytes: originalBytes,
		LinesTotal:    len(lines),
	}
	if entries, ok := parseGoTestJSON(lines); ok {
		d = digestAdapterEntries(d, entries, trailingNewline, maxBytes)
		finalizeDigest(&d, maxBytes)
		return d
	}
	if issues, ok := parseGolangciIssues(lines); ok {
		d = digestGolangci(d, issues, trailingNewline, maxBytes)
		finalizeDigest(&d, maxBytes)
		return d
	}
	d = digestGeneric(d, clean, lines, trailingNewline, maxBytes)
	finalizeDigest(&d, maxBytes)
	return d
}

func finalizeDigest(d *LogDigest, maxBytes int) {
	if len(d.Text) > maxBytes {
		d.Text = truncateUTF8Prefix(d.Text, maxBytes)
		d.Truncated = true
	}
	d.ShownBytes = len(d.Text)
	if d.FailureIndex == nil {
		d.FailureIndex = []string{}
	}
	if d.OmittedRanges == nil {
		d.OmittedRanges = []string{}
	}
}

func cleanLogText(raw string) (clean string, lines []string, trailingNewline bool) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	s = ansiSimpleRe.ReplaceAllString(s, "")
	rawLines := strings.Split(s, "\n")
	for i, line := range rawLines {
		if strings.ContainsRune(line, '\r') {
			segments := strings.Split(line, "\r")
			last := ""
			for _, segment := range segments {
				if segment != "" {
					last = segment
				}
			}
			line = last
		}
		rawLines[i] = removeControlRunes(line)
	}
	s = strings.Join(rawLines, "\n")
	trailingNewline = strings.HasSuffix(s, "\n")
	if s == "" {
		return s, nil, false
	}
	body := s
	if trailingNewline {
		body = s[:len(s)-1]
	}
	return s, strings.Split(body, "\n"), trailingNewline
}

func removeControlRunes(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	for _, r := range value {
		switch {
		case r == '\t':
			builder.WriteRune(r)
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			continue
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func truncateUTF8Prefix(value string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(value) <= max {
		return value
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func isFailureLine(text string) bool {
	return failureLineRe.MatchString(text)
}

func protectedLines(lines []string) []bool {
	n := len(lines)
	protected := make([]bool, n)
	triggerUntil := -1
	for i, line := range lines {
		if isFailureLine(line) {
			protected[i] = true
		}
		if stackTriggerRe.MatchString(line) {
			protected[i] = true
			if i+logDigestStackWindow > triggerUntil {
				triggerUntil = i + logDigestStackWindow
			}
		}
		if stackFrameRe.MatchString(line) || jsStackRe.MatchString(line) || goFuncFrameRe.MatchString(line) || stackContRe.MatchString(line) {
			protected[i] = true
		}
		if i <= triggerUntil && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			protected[i] = true
		}
	}
	return protected
}

func collapseEntries(lines []string, protected []bool) ([]digestEntry, bool) {
	entries := make([]digestEntry, 0, len(lines))
	collapsedAny := false
	for i := 0; i < len(lines); {
		j := i + 1
		for j < len(lines) && lines[j] == lines[i] {
			j++
		}
		run := j - i
		if run >= 3 && !anyProtected(protected, i, j) {
			start := i + 1
			end := j
			entries = append(entries, digestEntry{
				num:        start,
				text:       repeatedMarker(start, end, lines[i]),
				spanStart:  start,
				spanEnd:    end,
				collapsed:  true,
				repeatText: lines[i],
			})
			collapsedAny = true
			i = j
			continue
		}
		for k := i; k < j; k++ {
			entries = append(entries, digestEntry{
				num:       k + 1,
				text:      lines[k],
				spanStart: k + 1,
				spanEnd:   k + 1,
			})
		}
		i = j
	}
	return entries, collapsedAny
}

func repeatedMarker(start, end int, text string) string {
	marker := fmt.Sprintf("[L%d-L%d] (%d linhas repetidas)", start, end, end-start+1)
	if text != "" {
		marker += " " + text
	}
	return marker
}

// clipEntriesToWindow recorta entradas (inclusive colapsadas) aos limites de
// uma janela, evitando sobrepor linhas exibidas e faixas omitidas.
func clipEntriesToWindow(entries []digestEntry, startNum, endNum int) []digestEntry {
	out := make([]digestEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.spanEnd < startNum || entry.spanStart > endNum {
			continue
		}
		lo := entry.spanStart
		if lo < startNum {
			lo = startNum
		}
		hi := entry.spanEnd
		if hi > endNum {
			hi = endNum
		}
		if lo == entry.spanStart && hi == entry.spanEnd {
			out = append(out, entry)
			continue
		}
		if entry.collapsed {
			if hi-lo+1 >= 3 {
				out = append(out, digestEntry{
					num:        lo,
					text:       repeatedMarker(lo, hi, entry.repeatText),
					spanStart:  lo,
					spanEnd:    hi,
					collapsed:  true,
					repeatText: entry.repeatText,
				})
				continue
			}
			for n := lo; n <= hi; n++ {
				out = append(out, digestEntry{num: n, text: entry.repeatText, spanStart: n, spanEnd: n})
			}
			continue
		}
		out = append(out, entry)
	}
	return out
}

func anyProtected(protected []bool, start, end int) bool {
	for i := start; i < end && i < len(protected); i++ {
		if protected[i] {
			return true
		}
	}
	return false
}

func withCapMarker(items []string, omitted int) []string {
	out := append([]string{}, items...)
	if omitted > 0 {
		out = append(out, fmt.Sprintf("... (%d entradas omitidas)", omitted))
	}
	return out
}

func failureIndexForLines(lines []string, failureIdx []int) ([]string, []int) {
	if len(failureIdx) == 0 {
		return nil, nil
	}
	limit := len(failureIdx)
	if limit > logDigestMaxFailureIndex {
		limit = logDigestMaxFailureIndex
	}
	items := make([]string, 0, limit)
	nums := make([]int, 0, limit)
	for _, idx := range failureIdx[:limit] {
		summary := summarizeLine(lines[idx])
		items = append(items, fmt.Sprintf("[L%d] %s", idx+1, summary))
		nums = append(nums, idx+1)
	}
	return items, nums
}

func summarizeLine(line string) string {
	summary := strings.Join(strings.Fields(line), " ")
	if len(summary) > logDigestFailureSummaryBytes {
		summary = truncateUTF8Prefix(summary, logDigestFailureSummaryBytes-len("...")) + "..."
	}
	return summary
}

func mergeWindows(failureIdx []int, lineCount int) [][2]int {
	if len(failureIdx) == 0 {
		return nil
	}
	windows := make([][2]int, 0, len(failureIdx))
	for _, idx := range failureIdx {
		start := idx - logDigestContextBefore
		if start < 0 {
			start = 0
		}
		end := idx + logDigestContextAfter
		if end >= lineCount {
			end = lineCount - 1
		}
		if len(windows) > 0 && start <= windows[len(windows)-1][1]+1 {
			if end > windows[len(windows)-1][1] {
				windows[len(windows)-1][1] = end
			}
			continue
		}
		windows = append(windows, [2]int{start, end})
	}
	return windows
}

func rangeLabel(start, end int) string {
	if start == end {
		return fmt.Sprintf("L%d", start)
	}
	return fmt.Sprintf("L%d-L%d", start, end)
}

func omittedMarker(start, end int) string {
	if start == end {
		return fmt.Sprintf("[L%d] (1 linha omitida)", start)
	}
	return fmt.Sprintf("[L%d-L%d] (%d linhas omitidas)", start, end, end-start+1)
}

func joinLines(lines []string, trailingNewline bool) string {
	if len(lines) == 0 {
		return ""
	}
	out := strings.Join(lines, "\n")
	if trailingNewline {
		out += "\n"
	}
	return out
}

func digestGeneric(d LogDigest, clean string, lines []string, trailingNewline bool, maxBytes int) LogDigest {
	protected := protectedLines(lines)
	entries, collapsed := collapseEntries(lines, protected)

	var failureIdx []int
	for i, line := range lines {
		if isFailureLine(line) {
			failureIdx = append(failureIdx, i)
		}
	}

	if len(failureIdx) > 0 {
		failItems, _ := failureIndexForLines(lines, failureIdx)
		d.FailureIndex = withCapMarker(failItems, len(failureIdx)-len(failItems))
		windows := mergeWindows(failureIdx, len(lines))

		segments := make([]string, 0, len(entries))
		shownNums := map[int]bool{}
		var omittedRanges []string
		represented := func(entry digestEntry) {
			for n := entry.spanStart; n <= entry.spanEnd; n++ {
				shownNums[n] = true
			}
		}
		appendGap := func(start, end int) {
			if start > end {
				return
			}
			segments = append(segments, omittedMarker(start, end))
			omittedRanges = append(omittedRanges, rangeLabel(start, end))
		}

		cursorLine := 1
		entryIdx := 0
		for _, window := range windows {
			startNum := window[0] + 1
			endNum := window[1] + 1
			if cursorLine < startNum {
				appendGap(cursorLine, startNum-1)
			}
			for entryIdx < len(entries) && entries[entryIdx].spanEnd < startNum {
				entryIdx++
			}
			for i := entryIdx; i < len(entries) && entries[i].spanStart <= endNum; i++ {
				for _, clipped := range clipEntriesToWindow([]digestEntry{entries[i]}, startNum, endNum) {
					segments = append(segments, clipped.cited())
					represented(clipped)
				}
			}
			if endNum+1 > cursorLine {
				cursorLine = endNum + 1
			}
		}
		if cursorLine <= len(lines) {
			appendGap(cursorLine, len(lines))
		}

		text := joinLines(segments, trailingNewline)
		if len(text) <= maxBytes {
			d.Text = text
			d.Strategy = LogDigestFailureWindow
			d.Truncated = len(omittedRanges) > 0 || collapsed
			d.OmittedRanges = omittedRanges
			d.LinesShown = minInt(len(shownNums), d.LinesTotal)
			if d.OmittedRanges == nil {
				d.OmittedRanges = []string{}
			}
			return d
		}
		return digestGenericIndex(d, lines, entries, failureIdx, failItems, trailingNewline, maxBytes)
	}

	collapsedText := renderCollapsedText(entries, trailingNewline)
	if len(collapsedText) <= maxBytes {
		d.Text = collapsedText
		d.Strategy = LogDigestFull
		d.Truncated = collapsed
		d.LinesShown = len(lines)
		return d
	}

	text, omittedRanges, shownNums, _ := renderHeadTailEntries(entries, maxBytes, trailingNewline)
	d.Text = text
	d.Strategy = LogDigestHeadTail
	d.Truncated = true
	d.OmittedRanges = omittedRanges
	d.LinesShown = minInt(len(shownNums), d.LinesTotal)
	_ = clean
	return d
}

func renderCollapsedText(entries []digestEntry, trailingNewline bool) string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, entry.text)
	}
	return joinLines(lines, trailingNewline)
}

func digestGenericIndex(d LogDigest, lines []string, entries []digestEntry, failureIdx []int, failItems []string, trailingNewline bool, maxBytes int) LogDigest {
	d.Strategy = LogDigestIndex
	d.Truncated = true

	header := "Índice de falhas:\n"
	mid := "\nCabeça/cauda do log:\n"
	overhead := len(header) + len(mid)
	if overhead >= maxBytes {
		text, omittedRanges, shownNums, _ := renderHeadTailEntries(entries, maxBytes, trailingNewline)
		d.Text = text
		d.OmittedRanges = omittedRanges
		d.LinesShown = minInt(len(shownNums), d.LinesTotal)
		return d
	}

	baseOmitted := 0
	if len(failureIdx) > logDigestMaxFailureIndex {
		baseOmitted = len(failureIdx) - logDigestMaxFailureIndex
	}
	usable := maxBytes - overhead
	indexBudget := usable / 2
	indexBlock, selectedFailureLines := fitIndexLines(failItems, baseOmitted, indexBudget)
	remaining := usable - len(indexBlock)
	if remaining < 0 {
		remaining = 0
	}
	logText, omittedRanges, shownNums, _ := renderHeadTailEntries(entries, remaining, trailingNewline)

	for _, failNum := range selectedFailureLines {
		shownNums[failNum] = true
	}
	d.Text = header + indexBlock + mid + logText
	d.OmittedRanges = omittedRanges
	d.LinesShown = minInt(len(shownNums), d.LinesTotal)
	return d
}

func fitIndexLines(items []string, baseOmitted, budget int) (string, []int) {
	if len(items) == 0 {
		return "", nil
	}
	if budget <= 0 {
		return "", nil
	}
	for k := len(items); k >= 0; k-- {
		parts := append([]string{}, items[:k]...)
		omitted := baseOmitted + (len(items) - k)
		if omitted > 0 {
			parts = append(parts, fmt.Sprintf("... (%d entradas omitidas)", omitted))
		}
		block := strings.Join(parts, "\n")
		if len(block) <= budget {
			selected := make([]int, 0, k)
			for _, item := range items[:k] {
				if n, ok := parseCitedLineNum(item); ok {
					selected = append(selected, n)
				}
			}
			return block, selected
		}
	}
	return "", nil
}

func parseCitedLineNum(item string) (int, bool) {
	if !strings.HasPrefix(item, "[L") {
		return 0, false
	}
	end := strings.Index(item, "]")
	if end < 0 {
		return 0, false
	}
	numStr := item[2:end]
	if idx := strings.Index(numStr, "-"); idx >= 0 {
		numStr = numStr[:idx]
	}
	n := 0
	for _, r := range numStr {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, n > 0
}

func renderHeadTailEntries(entries []digestEntry, budget int, trailingNewline bool) (string, []string, map[int]bool, int) {
	shownNums := map[int]bool{}
	if len(entries) == 0 || budget <= 0 {
		return "", []string{}, shownNums, 0
	}
	if len(entries) == 1 {
		full := renderCitedWithTrailing(entries, trailingNewline)
		if len(full) <= budget {
			for n := entries[0].spanStart; n <= entries[0].spanEnd; n++ {
				shownNums[n] = true
			}
			return full, []string{}, shownNums, 1
		}
		text := truncateSingleEntry(entries[0], budget, trailingNewline)
		for n := entries[0].spanStart; n <= entries[0].spanEnd; n++ {
			shownNums[n] = true
		}
		return text, []string{}, shownNums, 1
	}

	full := renderCitedWithTrailing(entries, trailingNewline)
	if len(full) <= budget {
		for _, entry := range entries {
			for n := entry.spanStart; n <= entry.spanEnd; n++ {
				shownNums[n] = true
			}
		}
		return full, []string{}, shownNums, len(entries)
	}

	cited := make([]string, len(entries))
	for i, entry := range entries {
		cited[i] = entry.cited()
	}
	avail := budget
	if trailingNewline {
		avail--
	}
	if avail <= 0 {
		return "", []string{}, shownNums, 0
	}
	headBudget := avail * 40 / 100
	markerReserve := 48
	if markerReserve > avail/4 {
		markerReserve = avail / 4
	}
	tailBudget := avail - headBudget - markerReserve
	if tailBudget < 0 {
		tailBudget = 0
	}

	h := 0
	usedHead := 0
	for h < len(entries) {
		add := len(cited[h]) + 1
		if usedHead+add > headBudget {
			break
		}
		usedHead += add
		h++
	}
	t := len(entries)
	usedTail := 0
	for t > h {
		add := len(cited[t-1]) + 1
		if usedTail+add > tailBudget {
			break
		}
		usedTail += add
		t--
	}

	build := func(headCount, tailStart int) (string, []string, map[int]bool) {
		nums := map[int]bool{}
		parts := make([]string, 0, len(entries))
		for _, entry := range entries[:headCount] {
			parts = append(parts, entry.cited())
			for n := entry.spanStart; n <= entry.spanEnd; n++ {
				nums[n] = true
			}
		}
		var omittedRanges []string
		if headCount < tailStart {
			start := entries[headCount].spanStart
			end := entries[tailStart-1].spanEnd
			parts = append(parts, omittedMarker(start, end))
			omittedRanges = append(omittedRanges, rangeLabel(start, end))
		}
		for _, entry := range entries[tailStart:] {
			parts = append(parts, entry.cited())
			for n := entry.spanStart; n <= entry.spanEnd; n++ {
				nums[n] = true
			}
		}
		return joinLines(parts, trailingNewline), omittedRanges, nums
	}

	if h == t && h < len(entries) {
		h = len(entries)
		t = len(entries)
	}
	for {
		text, omittedRanges, nums := build(h, t)
		if len(text) <= budget {
			return text, omittedRanges, nums, len(entries)
		}
		if h > 0 {
			h--
			continue
		}
		if t < len(entries) {
			t++
			continue
		}
		// Nem o marcador de omissão cabe no orçamento.
		if h < len(entries) {
			text, omittedRanges, nums = build(0, len(entries))
			if len(text) <= budget {
				return text, omittedRanges, nums, len(entries)
			}
			return truncateUTF8Prefix(text, budget), omittedRanges, map[int]bool{}, 0
		}
		return truncateUTF8Prefix(text, budget), omittedRanges, map[int]bool{}, 0
	}
}

func renderCitedWithTrailing(entries []digestEntry, trailingNewline bool) string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, entry.cited())
	}
	return joinLines(lines, trailingNewline)
}

func truncateSingleEntry(entry digestEntry, budget int, trailingNewline bool) string {
	full := entry.cited()
	trail := ""
	if trailingNewline {
		trail = "\n"
	}
	avail := budget - len(trail)
	if avail <= 0 {
		return truncateUTF8Prefix(full, budget)
	}
	prefix := fmt.Sprintf("[L%d] ", entry.num)
	content := entry.text
	if entry.collapsed {
		prefix = ""
		content = entry.cited()
	}
	markerLen := len(fmt.Sprintf("\n[L%d] (%d bytes omitidos)", entry.num, len(content)))
	if avail <= len(prefix)+markerLen+1 {
		return truncateUTF8Prefix(full, budget)
	}
	shownBudget := avail - len(prefix) - markerLen
	if shownBudget < 0 {
		return truncateUTF8Prefix(full, budget)
	}
	shown := truncateUTF8Prefix(content, shownBudget)
	omitted := len(content) - len(shown)
	out := prefix + shown + fmt.Sprintf("\n[L%d] (%d bytes omitidos)", entry.num, omitted)
	if trailingNewline {
		out += "\n"
	}
	if len(out) > budget {
		return truncateUTF8Prefix(full, budget)
	}
	return out
}

// --- adaptador go test -json ---

type adapterEntry struct {
	num  int
	text string
}

func parseGoTestJSON(lines []string) ([]adapterEntry, bool) {
	nonEmpty := 0
	entries := make([]adapterEntry, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		nonEmpty++
		var event struct {
			Action  string `json:"Action"`
			Test    string `json:"Test"`
			Package string `json:"Package"`
			Output  string `json:"Output"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, false
		}
		if event.Action == "" || (event.Package == "" && event.Test == "" && !knownGoTestAction(event.Action)) {
			return nil, false
		}
		num := i + 1
		if event.Output != "" {
			_, outputLines, _ := cleanLogText(event.Output)
			for _, part := range outputLines {
				entries = append(entries, adapterEntry{num: num, text: part})
			}
		}
		switch event.Action {
		case "fail":
			if event.Test != "" {
				entries = append(entries, adapterEntry{num: num, text: "--- FAIL: " + event.Test})
			} else if event.Package != "" {
				entries = append(entries, adapterEntry{num: num, text: "FAIL " + event.Package})
			}
		}
	}
	if nonEmpty == 0 {
		return nil, false
	}
	return entries, true
}

func knownGoTestAction(action string) bool {
	switch action {
	case "run", "output", "pass", "bench", "fail", "skip", "start", "pause", "cont", "build-output", "build-fail":
		return true
	}
	return false
}

func digestAdapterEntries(d LogDigest, entries []adapterEntry, trailingNewline bool, maxBytes int) LogDigest {
	display := make([]digestEntry, len(entries))
	for i, entry := range entries {
		display[i] = digestEntry{num: entry.num, text: entry.text, spanStart: entry.num, spanEnd: entry.num}
	}
	var failureIdx []int
	for i, entry := range entries {
		if isFailureLine(entry.text) {
			failureIdx = append(failureIdx, i)
		}
	}
	if len(failureIdx) > 0 {
		failItems, omitted := adapterFailureItems(entries, failureIdx)
		d.FailureIndex = withCapMarker(failItems, omitted)
		return digestAdapterWithFailures(d, display, failureIdx, trailingNewline, maxBytes)
	}
	full := renderCitedWithTrailing(display, trailingNewline)
	if len(full) <= maxBytes {
		d.Text = full
		d.Strategy = LogDigestFailureWindow
		d.Truncated = false
		d.LinesShown = uniqueRawLines(display, d.LinesTotal)
		return d
	}
	text, omittedRanges, shownNums, _ := renderHeadTailEntries(display, maxBytes, trailingNewline)
	d.Text = text
	d.Strategy = LogDigestHeadTail
	d.Truncated = true
	d.OmittedRanges = omittedRanges
	d.LinesShown = minInt(len(shownNums), d.LinesTotal)
	return d
}

func adapterFailureItems(entries []adapterEntry, failureIdx []int) ([]string, int) {
	total := len(failureIdx)
	limit := total
	if limit > logDigestMaxFailureIndex {
		limit = logDigestMaxFailureIndex
	}
	items := make([]string, 0, limit)
	for _, idx := range failureIdx[:limit] {
		entriesAt := entries[idx]
		items = append(items, fmt.Sprintf("[L%d] %s", entriesAt.num, summarizeLine(entriesAt.text)))
	}
	return items, total - limit
}

func digestAdapterWithFailures(d LogDigest, display []digestEntry, failureIdx []int, trailingNewline bool, maxBytes int) LogDigest {
	windows := mergeWindows(failureIdx, len(display))
	segments := make([]string, 0, len(display))
	shownNums := map[int]bool{}
	var omittedRanges []string
	cursor := 0
	for _, window := range windows {
		if cursor < window[0] {
			start := display[cursor].num
			end := display[window[0]-1].num
			segments = append(segments, omittedMarker(start, end))
			omittedRanges = append(omittedRanges, rangeLabel(start, end))
		}
		for i := window[0]; i <= window[1] && i < len(display); i++ {
			segments = append(segments, display[i].cited())
			shownNums[display[i].num] = true
		}
		cursor = window[1] + 1
	}
	if cursor < len(display) {
		start := display[cursor].num
		end := display[len(display)-1].num
		segments = append(segments, omittedMarker(start, end))
		omittedRanges = append(omittedRanges, rangeLabel(start, end))
	}
	text := joinLines(segments, trailingNewline)
	if len(text) <= maxBytes {
		d.Text = text
		d.Strategy = LogDigestFailureWindow
		d.Truncated = len(omittedRanges) > 0
		d.OmittedRanges = omittedRanges
		d.LinesShown = minInt(len(shownNums), d.LinesTotal)
		return d
	}
	entriesForFailures := make([]adapterEntry, len(display))
	for i, entry := range display {
		entriesForFailures[i] = adapterEntry{num: entry.num, text: entry.text}
	}
	failItems, baseOmitted := adapterFailureItems(entriesForFailures, failureIdx)

	d.Strategy = LogDigestIndex
	d.Truncated = true
	header := "Índice de falhas:\n"
	mid := "\nCabeça/cauda do log:\n"
	overhead := len(header) + len(mid)
	if overhead >= maxBytes {
		t, ranges, nums, _ := renderHeadTailEntries(display, maxBytes, trailingNewline)
		d.Text = t
		d.OmittedRanges = ranges
		d.LinesShown = minInt(len(nums), d.LinesTotal)
		return d
	}
	usable := maxBytes - overhead
	indexBlock, selectedNums := fitIndexLines(failItems, baseOmitted, usable/2)
	remaining := usable - len(indexBlock)
	if remaining < 0 {
		remaining = 0
	}
	logText, ranges, nums, _ := renderHeadTailEntries(display, remaining, trailingNewline)
	for _, n := range selectedNums {
		nums[n] = true
	}
	d.Text = header + indexBlock + mid + logText
	d.OmittedRanges = ranges
	d.LinesShown = minInt(len(nums), d.LinesTotal)
	return d
}

func uniqueRawLines(display []digestEntry, total int) int {
	seen := map[int]bool{}
	for _, entry := range display {
		for n := entry.spanStart; n <= entry.spanEnd; n++ {
			seen[n] = true
		}
	}
	return minInt(len(seen), total)
}

// --- adaptador golangci-lint ---

type golangciIssue struct {
	file    string
	line    int
	linter  string
	message string
	num     int
	idx     int
}

func parseGolangciIssues(lines []string) ([]golangciIssue, bool) {
	issues := make([]golangciIssue, 0, len(lines))
	nonEmpty := 0
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		nonEmpty++
		issue, ok := parseGolangciLine(line, i+1)
		if !ok {
			return nil, false
		}
		issue.idx = len(issues)
		issues = append(issues, issue)
	}
	if nonEmpty == 0 || len(issues) == 0 {
		return nil, false
	}
	return issues, true
}

func parseGolangciLine(line string, num int) (golangciIssue, bool) {
	if strings.Contains(line, "\t") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) == 3 {
			if match := golangciLocRe.FindStringSubmatch(strings.TrimSpace(parts[0])); match != nil {
				lineNo := atoiOrZero(match[2])
				if lineNo > 0 {
					return golangciIssue{
						file:    match[1],
						line:    lineNo,
						linter:  strings.TrimSpace(parts[1]),
						message: strings.TrimSpace(parts[2]),
						num:     num,
					}, true
				}
			}
		}
		return golangciIssue{}, false
	}
	match := golangciTextIssueRe.FindStringSubmatch(strings.TrimSpace(line))
	if match == nil {
		return golangciIssue{}, false
	}
	lineNo := atoiOrZero(match[2])
	if lineNo <= 0 || strings.TrimSpace(match[1]) == "" || strings.TrimSpace(match[4]) == "" {
		return golangciIssue{}, false
	}
	message := strings.TrimSpace(match[4])
	linter := "geral"
	if m := golangciLinterRe.FindStringSubmatchIndex(message); m != nil {
		linter = message[m[2]:m[3]]
		message = strings.TrimSpace(message[:m[0]])
	}
	if message == "" {
		return golangciIssue{}, false
	}
	return golangciIssue{file: match[1], line: lineNo, linter: linter, message: message, num: num}, true
}

func atoiOrZero(value string) int {
	n := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

type golangciFileGroup struct {
	file        string
	linterOrder []string
	byLinter    map[string][]golangciIssue
	total       int
}

func groupGolangciIssues(issues []golangciIssue) []golangciFileGroup {
	files := make([]golangciFileGroup, 0)
	fileIndex := map[string]int{}
	for _, issue := range issues {
		idx, ok := fileIndex[issue.file]
		if !ok {
			idx = len(files)
			fileIndex[issue.file] = idx
			files = append(files, golangciFileGroup{file: issue.file, byLinter: map[string][]golangciIssue{}})
		}
		group := &files[idx]
		group.total++
		if _, ok := group.byLinter[issue.linter]; !ok {
			group.linterOrder = append(group.linterOrder, issue.linter)
		}
		group.byLinter[issue.linter] = append(group.byLinter[issue.linter], issue)
	}
	return files
}

func digestGolangci(d LogDigest, issues []golangciIssue, trailingNewline bool, maxBytes int) LogDigest {
	files := groupGolangciIssues(issues)
	total := len(issues)
	d.FailureIndex = buildGolangciFailureIndex(issues)

	var fullLines []string
	fullLines = append(fullLines, fmt.Sprintf("golangci-lint: %d issues em %d arquivos", total, len(files)))
	for _, file := range files {
		fullLines = append(fullLines, fmt.Sprintf("%s (%d issues)", file.file, file.total))
		for _, linter := range file.linterOrder {
			forIssues := file.byLinter[linter]
			fullLines = append(fullLines, fmt.Sprintf("  %s (%d)", linter, len(forIssues)))
			for _, issue := range forIssues {
				fullLines = append(fullLines, fmt.Sprintf("    [L%d] %s", issue.num, issue.message))
			}
		}
	}
	fullText := joinLines(fullLines, trailingNewline)
	if len(fullText) <= maxBytes {
		d.Text = fullText
		d.Strategy = LogDigestFailureWindow
		d.Truncated = false
		d.LinesShown = minInt(len(uniqueIssueLines(issues)), d.LinesTotal)
		return d
	}

	d.Strategy = LogDigestIndex
	d.Truncated = true
	header := fmt.Sprintf("golangci-lint: %d issues em %d arquivos", total, len(files))
	out := []string{header}
	includedIssues := map[int]bool{}
	stopped := false
	for _, file := range files {
		fileAdded := false
		for _, linter := range file.linterOrder {
			linterAdded := false
			for _, issue := range file.byLinter[linter] {
				base := append([]string{}, out...)
				if !fileAdded {
					base = append(base, fmt.Sprintf("%s (%d issues)", file.file, file.total))
				}
				if !linterAdded {
					base = append(base, fmt.Sprintf("  %s (%d)", linter, len(file.byLinter[linter])))
				}
				base = append(base, fmt.Sprintf("    [L%d] %s", issue.num, issue.message))
				check := append([]string{}, base...)
				remaining := total - (len(includedIssues) + 1)
				if remaining > 0 {
					check = append(check, fmt.Sprintf("... (%d issues omitidas)", remaining))
				}
				text := joinLines(check, trailingNewline)
				if len(text) > maxBytes {
					stopped = true
					break
				}
				out = base
				includedIssues[issue.idx] = true
				fileAdded = true
				linterAdded = true
			}
			if stopped {
				break
			}
		}
		if stopped {
			break
		}
	}
	if len(includedIssues) < total {
		marker := fmt.Sprintf("... (%d issues omitidas)", total-len(includedIssues))
		candidate := append(append([]string{}, out...), marker)
		text := joinLines(candidate, trailingNewline)
		if len(text) <= maxBytes {
			out = candidate
		}
		d.OmittedRanges = omittedIssueRanges(issues, includedIssues)
	}
	d.Text = joinLines(out, trailingNewline)
	shown := map[int]bool{}
	for _, issue := range issues {
		if includedIssues[issue.idx] {
			shown[issue.num] = true
		}
	}
	d.LinesShown = minInt(len(shown), d.LinesTotal)
	return d
}

func omittedIssueRanges(issues []golangciIssue, included map[int]bool) []string {
	omittedNums := make([]int, 0, len(issues))
	seen := map[int]bool{}
	for _, issue := range issues {
		if included[issue.idx] || seen[issue.num] {
			continue
		}
		seen[issue.num] = true
		omittedNums = append(omittedNums, issue.num)
	}
	sort.Ints(omittedNums)
	ranges := make([]string, 0)
	if len(omittedNums) == 0 {
		return ranges
	}
	start := omittedNums[0]
	end := start
	for _, n := range omittedNums[1:] {
		if n == end+1 {
			end = n
			continue
		}
		ranges = append(ranges, rangeLabel(start, end))
		start = n
		end = n
	}
	ranges = append(ranges, rangeLabel(start, end))
	return ranges
}

func uniqueIssueLines(issues []golangciIssue) map[int]bool {
	lines := map[int]bool{}
	for _, issue := range issues {
		lines[issue.num] = true
	}
	return lines
}

func buildGolangciFailureIndex(issues []golangciIssue) []string {
	total := len(issues)
	limit := total
	if limit > logDigestMaxFailureIndex {
		limit = logDigestMaxFailureIndex
	}
	items := make([]string, 0, limit+1)
	for _, issue := range issues[:limit] {
		items = append(items, fmt.Sprintf("[L%d] %s", issue.num, summarizeLine(issue.message)))
	}
	if total > limit {
		items = append(items, fmt.Sprintf("... (%d entradas omitidas)", total-limit))
	}
	return items
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
