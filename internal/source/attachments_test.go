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

func TestMentionsVisualRequirementStrongPhrases(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "falso positivo da issue 192",
			text: "bloqueio por referência visual sem anexo acessível",
			want: false,
		},
		{name: "sem referência visual", text: "sem referência visual", want: false},
		{name: "não há referência visual", text: "não há referência visual", want: false},
		{name: "não existe referência visual", text: "não existe referência visual", want: false},
		{name: "não é referência visual", text: "não é referência visual", want: false},
		{name: "nenhum wireframe", text: "nenhum wireframe foi anexado", want: false},
		{name: "negação após a expressão", text: "referência visual sem anexo acessível", want: false},
		{name: "wireframe sem imagem", text: "wireframe sem imagem anexada", want: false},
		{name: "quando falta imagem de referência", text: "quando falta a imagem de referência", want: false},
		{name: "bloqueia wireframe", text: "bloqueia o wireframe sem anexo", want: false},
		{name: "bloqueio referência visual", text: "bloqueio por referência visual", want: false},
		{name: "mencionada", text: "referência visual mencionada na issue", want: false},
		{name: "mencionado", text: "wireframe mencionado no texto", want: false},
		{name: "detectar", text: "detectar wireframe em anexos", want: false},
		{name: "detecção", text: "detecção de imagem de referência", want: false},
		{name: "critério", text: "critério para imagem de referência", want: false},
		{name: "critérios", text: "critérios de mockup", want: false},
		{name: "regra", text: "regra de referência visual", want: false},
		{name: "teste", text: "o teste valida o wireframe", want: false},
		{name: "testes", text: "testes cobrem o mockup", want: false},
		{name: "suporte", text: "suporte a mockup", want: false},
		{name: "marcador", text: "marcador de captura de tela", want: false},
		{name: "waiver", text: "waiver para wireframe", want: false},
		{name: "referência visual afirmativa", text: "conforme a referência visual", want: true},
		{name: "referência visual anexada", text: "conforme a referência visual anexada", want: true},
		{name: "imagem de referência", text: "usar imagem de referência", want: true},
		{name: "seguir wireframe", text: "seguir o wireframe", want: true},
		{name: "siga wireframe anexado", text: "siga o wireframe anexado", want: true},
		{name: "conforme desenho", text: "conforme desenho", want: true},
		{name: "captura de tela real", text: "captura de tela do layout esperado", want: true},
		{
			name: "termo de supressão em frase separada",
			text: "Veja o wireframe.\nO teste cobre o layout.",
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MentionsVisualRequirement(&Task{Description: tt.text}); got != tt.want {
				t.Fatalf("MentionsVisualRequirement(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestMediaReferencesInComments(t *testing.T) {
	task := &Task{
		Description: "Sem imagens na descrição.",
		Comments: []Comment{{
			Body: "Imagem: https://example.com/print.png\n<img src=\"https://example.com/detalhe.jpg\">",
		}},
	}
	refs := MediaReferences(task)
	if len(refs) != 2 {
		t.Fatalf("refs = %+v", refs)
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
	if !VisualReferenceWaived(&Task{Description: "Siga o wireframe.\n" + VisualReferenceWaiverMarker}) {
		t.Fatal("marcador na descrição não detectado")
	}
	if VisualReferenceWaived(&Task{Description: "sem marcador"}) {
		t.Fatal("waiver falso positivo")
	}
}
