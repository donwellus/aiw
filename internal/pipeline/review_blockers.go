package pipeline

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// reviewBlockerRange reconhece a faixa logo após "caminho:". O caractere
// seguinte não pode continuar a faixa, como em "10a", "10_" ou "10-".
var reviewBlockerRange = regexp.MustCompile(`^([0-9]+)(?:-([0-9]+))?(?:$|[^\p{L}\p{Nd}_-])`)

// reviewPartBlockers reúne os itens de parseBlocking de uma parte.
type reviewPartBlockers struct {
	Part  int
	Items []string
}

type reviewBlockerLocation struct {
	Path  string
	Start int
	End   int
}

func (l reviewBlockerLocation) String() string {
	if l.Start == l.End {
		return fmt.Sprintf("%s:%d", l.Path, l.Start)
	}
	return fmt.Sprintf("%s:%d-%d", l.Path, l.Start, l.End)
}

type reviewBlocker struct {
	part     int
	item     string
	text     string
	location reviewBlockerLocation
	located  bool
}

type reviewBlockerGroup struct {
	firstItem    string
	location     reviewBlockerLocation
	parts        []int
	descriptions []string
}

// parseReviewBlockerLocation reconhece "caminho:N" ou "caminho:N-M" no começo
// do texto. Na dúvida (marcação, severidade, faixa inválida), não há local.
func parseReviewBlockerLocation(text string) (reviewBlockerLocation, bool) {
	path, rest, found := strings.Cut(text, ":")
	if !found || !validReviewBlockerPath(path) {
		return reviewBlockerLocation{}, false
	}
	match := reviewBlockerRange.FindStringSubmatch(rest)
	if match == nil {
		return reviewBlockerLocation{}, false
	}
	start, err := strconv.Atoi(match[1])
	if err != nil {
		return reviewBlockerLocation{}, false
	}
	end := start
	if match[2] != "" {
		if end, err = strconv.Atoi(match[2]); err != nil {
			return reviewBlockerLocation{}, false
		}
	}
	if start < 1 || end < start {
		return reviewBlockerLocation{}, false
	}
	return reviewBlockerLocation{Path: path, Start: start, End: end}, true
}

func validReviewBlockerPath(path string) bool {
	if path == "" || strings.ContainsFunc(path, unicode.IsSpace) || strings.ContainsAny(path, "`*\"'<>") {
		return false
	}
	return strings.Count(path, "[") == strings.Count(path, "]") &&
		strings.Count(path, "(") == strings.Count(path, ")")
}

// groupReviewBlockers junta os bloqueios das partes por local e devolve uma
// linha BLOCKING por grupo, na ordem da primeira ocorrência.
func groupReviewBlockers(parts []reviewPartBlockers) []string {
	lines, _ := groupReviewBlockersWithParts(parts)
	return lines
}

// groupReviewBlockersWithParts devolve também as partes que reportaram cada
// linha BLOCKING agrupada.
func groupReviewBlockersWithParts(parts []reviewPartBlockers) ([]string, map[string][]int) {
	var blockers []reviewBlocker
	for _, part := range parts {
		for _, item := range part.Items {
			_, text, _ := strings.Cut(item, ":")
			text = strings.TrimSpace(text)
			location, located := parseReviewBlockerLocation(text)
			blockers = append(blockers, reviewBlocker{
				part: part.Part, item: item, text: text, location: location, located: located,
			})
		}
	}

	ids := reviewBlockerGroupIDs(blockers)
	byID := map[int]*reviewBlockerGroup{}
	var groups []*reviewBlockerGroup
	for i, blocker := range blockers {
		group, ok := byID[ids[i]]
		if !ok {
			group = &reviewBlockerGroup{firstItem: blocker.item, location: blocker.location}
			byID[ids[i]] = group
			groups = append(groups, group)
		}
		group.add(blocker)
	}

	lines := make([]string, 0, len(groups))
	partsByBlocker := map[string][]int{}
	for _, group := range groups {
		line := group.render()
		lines = append(lines, line)
		if len(group.parts) > 0 {
			merged := append(partsByBlocker[line], group.parts...)
			partsByBlocker[line] = sortedUniqueInts(merged)
		}
	}
	return lines, partsByBlocker
}

// reviewBlockerGroupIDs atribui a cada bloqueio o índice de um representante
// do grupo. Varrer as faixas ordenadas pelo início torna a sobreposição
// transitiva e independente da ordem de chegada.
func reviewBlockerGroupIDs(blockers []reviewBlocker) []int {
	ids := make([]int, len(blockers))
	byText := map[string]int{}
	var located []int
	for i, blocker := range blockers {
		if blocker.located {
			located = append(located, i)
			continue
		}
		id, ok := byText[blocker.text]
		if !ok {
			id = i
			byText[blocker.text] = id
		}
		ids[i] = id
	}

	slices.SortStableFunc(located, func(a, b int) int {
		left, right := blockers[a].location, blockers[b].location
		return cmp.Or(cmp.Compare(left.Path, right.Path), cmp.Compare(left.Start, right.Start))
	})
	var id, end int
	var path string
	for pos, i := range located {
		location := blockers[i].location
		if pos == 0 || location.Path != path || location.Start > end {
			id, path, end = i, location.Path, location.End
		}
		end = max(end, location.End)
		ids[i] = id
	}
	return ids
}

func (g *reviewBlockerGroup) add(blocker reviewBlocker) {
	g.location.Start = min(g.location.Start, blocker.location.Start)
	g.location.End = max(g.location.End, blocker.location.End)
	if !slices.Contains(g.parts, blocker.part) {
		g.parts = append(g.parts, blocker.part)
	}
	if !slices.Contains(g.descriptions, blocker.text) {
		g.descriptions = append(g.descriptions, blocker.text)
	}
}

func (g *reviewBlockerGroup) render() string {
	if len(g.descriptions) == 1 && len(g.parts) == 1 {
		return g.firstItem
	}
	label := reviewPartsLabel(g.parts)
	if len(g.descriptions) == 1 {
		return fmt.Sprintf("BLOCKING: %s %s", g.descriptions[0], label)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "BLOCKING: %s: %s %d descrições, responda a todas:", g.location, label, len(g.descriptions))
	for i, description := range g.descriptions {
		fmt.Fprintf(&b, " (%d) %s", i+1, description)
	}
	return b.String()
}

func reviewPartsLabel(parts []int) string {
	sorted := slices.Sorted(slices.Values(parts))
	numbers := make([]string, 0, len(sorted))
	for _, part := range sorted {
		numbers = append(numbers, strconv.Itoa(part))
	}
	if len(numbers) == 1 {
		return "[parte " + numbers[0] + "]"
	}
	return "[partes " + strings.Join(numbers, ", ") + "]"
}
