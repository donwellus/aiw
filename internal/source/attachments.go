package source

import (
	"regexp"
	"strings"
)

var (
	markdownImagePattern = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)`)
	htmlImagePattern     = regexp.MustCompile(`(?i)<img[^>]+src=["']([^"']+)`)
	rawImageURLPattern   = regexp.MustCompile(`https?://[^\s)>"']+`)
	codeBlockPattern     = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~")
	inlineCodePattern    = regexp.MustCompile("`[^`\n]*`")
	strongVisualPhrases  = []string{
		"wireframe",
		"mockup",
		"mock-up",
		"protótipo",
		"prototipo",
		"figma",
		"conforme desenho",
		"conforme o desenho",
		"imagem de referência",
		"imagem de referencia",
		"referência visual",
		"referencia visual",
		"captura de tela",
	}
	testContextTerms = []string{
		"teste", "testes", "tests", "playwright",
		"baseline", "baselines", "snapshot", "snapshots",
		"regressão visual", "regressao visual", "regression",
		"tohavescreenshot", "tohave",
	}
	visualContextTerms = []string{
		"conforme", "veja", "vide", "anexo", "anexado", "anexar",
		"referência", "referencia", "imagem", "tela", "print",
	}
	suppressionTerms = []string{
		// contexto meta/condicional/requisito/teste
		"sem anexo",
		"sem imagem",
		"quando falta",
		"bloqueia",
		"bloqueio",
		"mencionada",
		"mencionado",
		"detectar",
		"detecção",
		"critério",
		"critérios",
		"regra",
		"teste",
		"testes",
		"suporte",
		"marcador",
		"waiver",
		// negações existentes
		"não há",
		"nao ha",
		"não existe",
		"nao existe",
		"não é",
		"nao e",
		"nenhum",
		"nenhuma",
		"sem ",
	}
)

func MediaReferences(task *Task) []string {
	if task == nil {
		return nil
	}
	var text strings.Builder
	text.WriteString(task.Description)
	text.WriteString("\n")
	for _, comment := range task.Comments {
		text.WriteString(comment.Body)
		text.WriteString("\n")
	}
	value := text.String()
	seen := map[string]bool{}
	var refs []string
	add := func(ref string) {
		ref = strings.TrimSpace(strings.Trim(ref, "<>"))
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	for _, match := range markdownImagePattern.FindAllStringSubmatch(value, -1) {
		if len(match) == 2 {
			add(match[1])
		}
	}
	for _, match := range htmlImagePattern.FindAllStringSubmatch(value, -1) {
		if len(match) == 2 {
			add(match[1])
		}
	}
	for _, match := range rawImageURLPattern.FindAllString(value, -1) {
		lower := strings.ToLower(match)
		if strings.Contains(lower, "user-attachments") || strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".webp") || strings.HasSuffix(lower, ".gif") {
			add(match)
		}
	}
	return refs
}

func MentionsVisualRequirement(task *Task) bool {
	if task == nil {
		return false
	}
	var builder strings.Builder
	builder.WriteString(task.Description)
	for _, comment := range task.Comments {
		builder.WriteString("\n")
		builder.WriteString(comment.Body)
	}
	text := strings.ToLower(stripCode(builder.String()))
	for _, phrase := range strongVisualPhrases {
		if hasUnnegatedPhrase(text, phrase) {
			return true
		}
	}
	for _, index := range phraseIndexes(text, "screenshot") {
		window := sentenceWindow(text, index, len("screenshot"))
		if containsAny(window, testContextTerms) {
			continue
		}
		if containsAny(window, visualContextTerms) {
			return true
		}
	}
	return false
}

func stripCode(value string) string {
	value = codeBlockPattern.ReplaceAllString(value, " ")
	return inlineCodePattern.ReplaceAllString(value, " ")
}

func hasUnnegatedPhrase(text, phrase string) bool {
	for _, index := range phraseIndexes(text, phrase) {
		window := sentenceWindow(text, index, len(phrase))
		if containsAny(window, suppressionTerms) {
			continue
		}
		return true
	}
	return false
}

func phraseIndexes(text, phrase string) []int {
	var indexes []int
	offset := 0
	for {
		index := strings.Index(text[offset:], phrase)
		if index < 0 {
			return indexes
		}
		index += offset
		indexes = append(indexes, index)
		offset = index + len(phrase)
	}
}

func sentenceWindow(text string, index, length int) string {
	start := 0
	if boundary := strings.LastIndexAny(text[:index], "\n.;!?"); boundary >= 0 {
		start = boundary + 1
	}
	end := len(text)
	if boundary := strings.IndexAny(text[index+length:], "\n.;!?"); boundary >= 0 {
		end = index + length + boundary
	}
	return strings.TrimSpace(text[start:end])
}

func containsAny(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

const VisualReferenceWaiverMarker = "<!-- aiw:visual-reference:none -->"

func VisualReferenceWaived(task *Task) bool {
	if task == nil {
		return false
	}
	if strings.Contains(task.Description, VisualReferenceWaiverMarker) {
		return true
	}
	for _, comment := range task.Comments {
		if strings.Contains(comment.Body, VisualReferenceWaiverMarker) {
			return true
		}
	}
	return false
}
