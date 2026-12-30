package claude

import (
	_ "embed"
	"strings"
)

// CoordinatorVersion é a versão do coordinator distribuído como skill do Claude
// Code. Não reutiliza a versão do coordinator do OpenCode.
const CoordinatorVersion = "10"

//go:embed templates/skills/aiw-coordinator/SKILL.md
var skillTemplate string

// renderSkill devolve o template da skill com as listas canônicas de tools e a
// versão do coordinator.
func renderSkill() string {
	rendered := strings.ReplaceAll(skillTemplate, "{{ALLOWED_TOOLS}}", allowedTools())
	rendered = strings.ReplaceAll(rendered, "{{VERSION}}", CoordinatorVersion)
	return rendered
}

// commentVersion extrai a versão do marcador <!-- aiw-coordinator: vN -->.
func commentVersion(content string) string {
	marker := "<!-- aiw-coordinator: v"
	index := strings.Index(content, marker)
	if index < 0 {
		return ""
	}
	rest := content[index+len(marker):]
	end := strings.Index(rest, " -->")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}
