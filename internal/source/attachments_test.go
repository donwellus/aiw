package source

import "testing"

func TestMediaReferences(t *testing.T) {
	task := &Task{
		Description: "![Wireframe](https://github.com/user-attachments/assets/abc)\n<img src=\"docs/design/result.png\">\nVeja https://example.com/image.webp e https://example.com/page.",
		Comments:    []Comment{{Body: "![Detalhe](attachments/detalhe.jpg)"}},
	}
	refs := MediaReferences(task)
	if len(refs) != 4 {
		t.Fatalf("refs = %+v", refs)
	}
	if !MentionsVisualRequirement(task) {
		t.Fatal("wireframe não detectado")
	}
	if MentionsVisualRequirement(&Task{Description: "Apenas texto."}) {
		t.Fatal("falso positivo de requisito visual")
	}
}

func TestMentionsVisualRequirementIgnoresScreenshotTests(t *testing.T) {
	task := &Task{
		Description: "Consolidar tokens e adicionar **regressão visual** Playwright (`expect(page).toHaveScreenshot()`): baselines em 320px e 390px.",
		Comments: []Comment{{
			Body: "Não há imagem de referência. “Regressão visual” refere-se aos testes de screenshot Playwright (baselines em 320px e 390px).",
		}},
	}
	if MentionsVisualRequirement(task) {
		t.Fatal("terminologia de teste de screenshot não deveria exigir anexo")
	}
	if MentionsVisualRequirement(&Task{Description: "Veja o screenshot abaixo para o layout esperado."}) != true {
		t.Fatal("screenshot com contexto visual deveria ser detectado")
	}
	if !MentionsVisualRequirement(&Task{Description: "Siga o wireframe anexado."}) {
		t.Fatal("wireframe deveria continuar bloqueando")
	}
}

func TestVisualReferenceWaiverMarker(t *testing.T) {
	task := &Task{
		Description: "Task sobre regressão visual.",
		Comments: []Comment{{
			Body: "Sem referência visual.\n\n" + VisualReferenceWaiverMarker,
		}},
	}
	if !VisualReferenceWaived(task) {
		t.Fatal("marcador não detectado")
	}
	if VisualReferenceWaived(&Task{Description: "sem marcador"}) {
		t.Fatal("waiver falso positivo")
	}
}
