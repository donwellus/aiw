# ADR 049 — Três perfis de agentes: Plan, Build e AIW-Coordinator

- Status: aceito
- Data: 2026-12-06

## Contexto

O AIW expõe um control plane MCP com 44 tools (`internal/mcpserver/tools.go` é a
fonte de verdade). O MCP sobe com `--allow-write` porque o AIW-Coordinator
precisa das operações de write/flow. Antes deste ADR apenas o coordinator era
configurado; Plan e Build (built-ins do OpenCode, usados como "mãos" para
investigar, editar e validar) não tinham boundary explícito e podiam chamar
qualquer tool `aiw_*`.

Também não havia instruções ambientais compartilhadas: um pedido de fluxo feito
em Plan/Build podia ser executado por MCP em vez de encaminhado ao coordinator.

## Decisão

### 1. Boundary na camada de permissão do agente

O `opencode.jsonc` gerado por `aiw install opencode` declara
`agents.plan.permissions` e `agents.build.permissions` no formato V2
(`Permission.Ruleset`: lista ordenada de `{action, resource, effect}`, última
regra que casa vence):

- deny amplo `aiw_*`;
- allow explícito das 16 tools read-only;
- allow explícito de `edit`, `bash` e `webfetch` (o built-in `plan` nega `edit`
  por padrão, então o allow é obrigatório).

As 28 tools de write/flow permanecem negadas pelo deny amplo. Não removemos
`--allow-write` do MCP compartilhado: a proteção é por perfil, não por servidor.

### 2. Instruções ambientais compartilhadas

Novo ativo gerenciado `.opencode/aiw-agents.md` (global:
`~/.config/opencode/aiw-agents.md`) é referenciado por `instructions` e
aplicado a Plan e Build. Ele contém:

- a regra de redirect: pedidos de fluxo respondem **"use o AIW-Coordinator"**;
- o handoff `investigation.md` + `issue-draft.json` + `evidence/` →
  `aiw_prepare_issue` (preview) → confirmação → `aiw_create_issue`, com
  `attachments`;
- a orientação de confirmação humana para ações sensíveis;
- a afirmação de que workers não são perfil de Tab.

O arquivo fica **fora** de `.opencode/agents/` para não ser descoberto como um
agente extra.

### 3. Coordinator v10

O frontmatter do coordinator passa a lista explícita (20 allow read-only +
8 allow writes + 16 ask) e corrige `action: shell` para `action: bash`. `edit`,
`bash` e `subagent` ficam em `deny`. Manter a lista explícita evita que tools
futuras virem `allow` silenciosamente.

### 4. Workers fora do Tab

Workers continuam rodando no daemon via `opencode run` sem `--agent`; não são
perfil de troca (Tab) e não recebem um agente dedicado.

## Consequências

- O deny amplo `aiw_*` protege tools novas em Plan/Build sem editar o config a
  cada tool adicionada.
- O custo é manter a matriz e os testes de permissão efetiva sincronizados com
  `internal/mcpserver/tools.go`.
- A proteção é por perfil: um agente sem regra teria acesso, pois o MCP é único
  e sobe com `--allow-write`. Os perfis suportados (Plan, Build, Coordinator)
  estão cobertos.
- `aiw-agents.md` é um novo ativo gerenciado; divergência sem `--force` falha a
  instalação, como o coordinator.
- A matriz do coordinator muda o comportamento percebido: `hold`/`unhold`/
  `set_dependencies`/`ignore_visual_reference` passam a ser diretos e `approve`
  passa a exigir confirmação. Prompt, docs e testes são atualizados juntos.
