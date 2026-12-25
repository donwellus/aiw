# Coordinator no Claude Code

`aiw install claude` instala o AIW-Coordinator como skill do Claude Code,
registra o servidor MCP `aiw` no projeto e faz o merge das permissões.

A instalação é **client-only**: grava apenas artefatos do Claude Code, não lê
`.aiw/config.yaml`, não inicia daemon e não altera engine, sources, telemetria
ou a instalação do OpenCode.

## Pré-requisitos

- `aiw` no `PATH` (`make install` ou `go install github.com/donwellus/aiw/cmd/aiw@latest`).
- Claude Code instalado. Requisitos: `2.1.277+`; em provedores como Bedrock,
  Vertex, Foundry ou com telemetria desabilitada, `2.1.281+`.
- Workspace confiado na primeira sessão interativa, para o Claude Code aceitar
  `.mcp.json` e `permissions.allow` do projeto.

## Instalação

```bash
aiw install claude              # projeto atual
aiw install claude --root ../x  # outro projeto
aiw install claude --global     # ~/.claude
aiw install claude --force      # substitui skill divergente
```

O comando é idempotente e funciona sem Claude Code instalado. O target OpenCode
continua disponível com `aiw install opencode`.

## Layout

| Artefato | Projeto | `--global` |
|---|---|---|
| Skill | `<root>/.claude/skills/aiw-coordinator/SKILL.md` | `~/.claude/skills/aiw-coordinator/SKILL.md` |
| Settings | `<root>/.claude/settings.json` | `~/.claude/settings.json` |
| MCP | `<root>/.mcp.json` | não é criado |

O `.mcp.json` do projeto é o servidor MCP `aiw` do **coordenador**, instalado por
`aiw install claude`. Ele é distinto dos arquivos `.aiw/mcp/<engine>-claude.json`
gerados por engine a partir de `engines.<engine>.mcp.*` (ver “MCP para agentes”
no README e ADR 066), usados apenas nas runs do pipeline via `--mcp-config`.

## MCP por estágio nas runs

Nas runs do pipeline, o Claude também aplica o filtro MCP por estágio: cada
chamada recebe `--mcp-config` apontando para o arquivo da allowlist efetiva
(`<engine>-claude.json` sem restrição ou `<engine>-claude-<hash>.json` quando
restrito) e `--allowedTools` inclui `mcp__<server>` somente para os servidores
autorizados e habilitados. Estágios de pesquisa sem `mcp` explícito não expõem
nenhum MCP.

Claude **não** recebe `--agent`: o perfil/agente efetivo resolvido do estágio
continua registrado em `run.json` (`StageState`) e no evento `engine.call` sem
segredos. O agente read-only `aiw-research` é específico do OpenCode nesta
entrega; para Claude, o boundary de ferramentas continua vindo de
`engines.claude.allowed_tools`/`permission_mode` e do filtro de MCP por
chamada.

No modo projeto, o instalador sugere commitar `.mcp.json`,
`.claude/settings.json` e `.claude/skills/aiw-coordinator/SKILL.md`. O
`--global` não emite hint de commit e ignora `--root`.

## Permissões `allow` x `ask`

`permissions.allow` recebe `Read`, `Grep`, `Glob` e as 20 tools read-only do
AIW. `permissions.ask` recebe todas as 25 tools de write/flow. A skill também
lista as mesmas leituras em `allowed-tools`.

**Nenhuma write é pré-aprovada.** `allowed-tools` é pré-aprovação, não
restrição: ela evita prompts das leituras durante a skill. O gate real dos
writes é `permissions.ask` do Claude Code (`deny` → `ask` → `allow`). Além do
`ask`, a skill exige confirmação humana explícita na conversa, inclusive para
`mcp__aiw__guide` (orientação humana que libera rodadas em run pausada por
limite de review externo/conflito; nunca por comentário no PR/issue).

Regras existentes do usuário em `allow`/`ask` são preservadas e mantêm a ordem;
apenas o que falta é acrescentado. Se uma write já existir em `allow` por
escolha do usuário, ela é preservada e também entra em `ask`. `deny` e outras
chaves de `permissions` não são tocadas. `permissions.defaultMode` só recebe
`acceptEdits` quando a chave não existe; `"plan"`, `"default"` ou `null` são
preservados.

O merge é semântico: a segunda execução não reescreve `.claude/settings.json`
nem `.mcp.json`.

### Backup

Quando `.claude/settings.json` já existe e muda, o original é copiado para
`.claude/settings.json.bak` antes da reescrita. O arquivo `settings.json.bak` é
local, não entra na saída de commit e **não deve ser commitado**.

## Skill e invocação

Use `/aiw-coordinator` ou deixe o Claude Code acionar a skill automaticamente
pela `description`. A skill não cria subagentes: usa os built-ins do Claude
Code — `Explore` para busca read-only, `Plan` para pesquisa/planejamento e
`general-purpose` para tarefas multi-step com edição. Nenhum arquivo em
`.claude/agents/` é criado.

`disable-model-invocation` é omitido (default `false`). Definir `true` torna a
invocação manual (`/aiw-coordinator`), mas não muda os writes em
`permissions.ask`.

## `.mcp.json` e trust

O servidor é gravado assim:

```json
{
  "mcpServers": {
    "aiw": {
      "command": "aiw",
      "args": ["--root", "${CLAUDE_PROJECT_DIR:-.}", "mcp", "--allow-write"]
    }
  }
}
```

`${CLAUDE_PROJECT_DIR:-.}` usa o diretório do projeto quando a variável está
definida e o diretório corrente (`.`) quando ela não existe ou está vazia. A
forma sem `:-.` poderia passar o texto literal ao servidor.

Servidores de terceiros e chaves de topo desconhecidas são preservados. A
entrada `mcpServers.aiw` é integralmente gerenciada: se estiver divergente, é
substituída, inclusive descartando `env`/chaves extras dessa entrada. JSON
inválido nunca é apagado nem “consertado”, mesmo com `--force`.

Na primeira sessão interativa, um `.mcp.json` de projeto aparece como
`⏸ Pending approval` até o workspace ser confiado e o servidor `aiw` aprovado.
O instalador não automatiza esse aceite.

## `CLAUDE.md` e `AGENTS.md`

O instalador nunca cria nem edita esses arquivos. Ele apenas detecta o cenário
no projeto e orienta em linhas `instruções:`:

1. `AGENTS.md` e `CLAUDE.md` existem, sem `@AGENTS.md` no `CLAUDE.md`: adicione
   a linha `@AGENTS.md` ao `CLAUDE.md` manualmente.
2. Só `AGENTS.md` existe: o Claude Code lê `AGENTS.md` diretamente a partir da
   `2.1.277` (e da `2.1.281` em provedores restritos ou com telemetria
   desabilitada). Em versões anteriores, crie `CLAUDE.md` com `@AGENTS.md` ou
   atualize o Claude Code.
3. Ambos existem e `CLAUDE.md` contém `@AGENTS.md`: nada a fazer.
4. Só `CLAUDE.md` existe: nada a fazer.
5. Nenhum existe: nada é criado.

O coordinator vive na skill; não duplique as instruções do AIW no `AGENTS.md`.
O OpenCode continua lendo `AGENTS.md` normalmente.

## Versões e avisos

O install executa `claude --version` com timeout curto e apenas avisa:

- binário ausente: o Claude Code precisa estar instalado para usar a skill e o
  MCP;
- `< 2.1.277`: leitura direta de `AGENTS.md`, skills, MCP e `permissions.ask`
  podem não estar disponíveis;
- `>= 2.1.277` e `< 2.1.281`: em provedores restritos ou com telemetria
  desabilitada, `AGENTS.md` só é lido a partir da `2.1.281`;
- `>= 2.1.281`: sem aviso;
- saída não parseável ou timeout: aviso de que não foi possível determinar a
  versão.

Nenhum aviso de versão falha a instalação.

## `--force` e escopo

- `--force` substitui apenas a skill (arquivo integralmente gerenciado). O
  settings e o `.mcp.json` continuam com merge e preservam conteúdo não
  gerenciado; JSON inválido não é reparado.
- Skill divergente sem `--force` falha antes de qualquer escrita.
- O comando não altera `.aiw/`, engine, sources, telemetria, `CLAUDE.md`,
  `AGENTS.md` nem o target OpenCode.

Veja também o [ADR 052](adr/052-instalador-claude.md) e o
[guia do coordinator](coordinator.md).
