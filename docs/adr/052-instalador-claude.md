# ADR 052 — Instalador do Claude Code (`aiw install claude`)

- Status: aceito
- Data: 2026-12-06
- Issue: 61 — Instalador Claude Code: `aiw install claude` (skill do coordinator + MCP + merge de settings; sem subagentes custom)

## Contexto

O ADR 051 entregou o instalador genérico `aiw install <client>` com o target
OpenCode. O contrato em `internal/install` (`Target`, `Options{Global, Force,
Binary}`, `Result`/`FileResult`, `Registry`) e o dispatch em
`internal/cli/install.go` foram desenhados para que um novo client exigisse
apenas uma implementação de `Target` e sua inclusão no registro.

O Claude Code usa um layout próprio: skill de projeto em
`.claude/skills/<nome>/SKILL.md`, permissões em `.claude/settings.json`,
servidores MCP de projeto em `.mcp.json` e instruções em `CLAUDE.md` (que pode
importar `AGENTS.md` com a linha `@AGENTS.md`). O coordinator do OpenCode não
pode ser copiado literalmente: o Claude não tem o mesmo formato de frontmatter,
os nomes das tools MCP são qualificados como `mcp__aiw__<tool>` e o gate de
writes vem de `permissions.ask`, não de um agente com `effect: allow/ask`.

A instalação continua **client-only**: grava apenas artefatos do Claude Code,
não carrega `.aiw/config.yaml`, não inicia daemon e não altera engine, sources,
telemetria ou o target OpenCode.

O diretório `docs/adr/` não tem índice; 051 é o instalador genérico e 050 já tem
dois arquivos. Por isso esta entrega usa o número 052.

## Decisão

### 1. Comando, flags e registro

- `aiw install claude` usa as flags persistentes existentes: `--root`,
  `--global` e `--force`. Nenhuma flag nova é adicionada.
- O target é registrado em `installTargets()` junto do OpenCode. A lista de
  clients passa a ser `claude, opencode` (ordem alfabética do `Registry`) nas
  mensagens de erro.
- `--root` é usado como recebido, com apenas `filepath.Abs` para compor
  caminhos. O target não chama `git` nem resolve worktree.
- `--global` ignora `--root`, grava skill e settings em `~/.claude` e **não**
  lê, cria ou altera `.mcp.json`.
- `Options.Binary` não é usado: o comando do `.mcp.json` é literalmente `aiw`.

### 2. Layout de arquivos

| Artefato | Projeto | `--global` |
|---|---|---|
| Skill | `<root>/.claude/skills/aiw-coordinator/SKILL.md` | `~/.claude/skills/aiw-coordinator/SKILL.md` |
| Settings | `<root>/.claude/settings.json` | `~/.claude/settings.json` |
| MCP | `<root>/.mcp.json` | não é lido, criado nem alterado |

No resultado, a skill usa `FileInstructions` com label `skill`; settings e
`.mcp.json` usam `FileConfig` com labels `config` e `mcp`. Como há dois
`FileConfig`, consumidores não devem distinguir os arquivos por
`Result.File(install.FileConfig)`, e sim por `Label`/`Path`.

### 3. Merge do `.mcp.json` e `${CLAUDE_PROJECT_DIR:-.}`

O único valor gerenciado é `mcpServers.aiw`:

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

- Chaves de topo desconhecidas e servidores de terceiros são preservados.
- A entrada `mcpServers.aiw` é substituída por inteiro quando divergente,
  inclusive removendo `env`/chaves extras que o usuário tenha colocado nela.
  `--force` não é exigido para corrigir uma chave gerenciada.
- `mcpServers` ausente é criado; tipo diferente de objeto (inclusive `null`) é
  erro explícito, sem alterar o arquivo.
- JSON inválido é erro explícito com o caminho e a informação de que o conteúdo
  não foi alterado. `--force` não “conserta” nem apaga JSON inválido.

**Divergência registrada:** o intake original citava
`${CLAUDE_PROJECT_DIR}` sem valor default. Esta entrega adota
`${CLAUDE_PROJECT_DIR:-.}`. Sem o default, quando a variável não está definida
o Claude Code pode manter o token literal e o servidor MCP sobe com um `--root`
inválido. Com `:-.`, o root é o diretório do projeto quando a variável existe e
o diretório corrente (`.`) quando ela não existe ou está vazia.

O `.mcp.json` de projeto aparece como `⏸ Pending approval` até o humano
confiar no workspace e aprovar o servidor `aiw` na primeira sessão interativa.
O instalador não automatiza esse aceite.

### 4. Skill, `allowed-tools` e nomes `mcp__aiw__<tool>`

A skill fica em `.claude/skills/aiw-coordinator/SKILL.md`, com frontmatter YAML
(`name`, `description`, `allowed-tools`), marcador
`<!-- aiw-coordinator: v1 -->` e corpo adaptado do coordinator OpenCode.

- `allowed-tools` contém somente `Read`, `Grep`, `Glob` e as 20 tools read-only
  do AIW, qualificadas como `mcp__aiw__<tool>`. Nenhuma das 24 tools de
  write/flow aparece em `allowed-tools`.
- `allowed-tools` é **pré-aprovação, não restrição**: evita prompts das leituras
  durante a skill. A restrição dos writes vem de `permissions.ask`.
- `description` tem no máximo 1024 caracteres e contém os gatilhos de fluxo
  (criar/fechar issue, pausar/retomar/cancelar/aprovar, refinar
  intake/spec/plan, merge, daemon/config, hold/dependências, answer/needs_input,
  CI/`ci_decision` e `sync_branch`).
- As listas canônicas vivem em `internal/claude/tools.go` (`fileReadTools`,
  `readOnlyTools`, `writeTools`). `allowed-tools` e as listas de `permissions`
  são derivadas delas, e os testes cruzam o arquivo gerado com as listas.
- O corpo explica que `prepare_issue`, `config_preview`, `clean_preview` e
  `refine_preview` são previews read-only, e que todo write exige confirmação
  humana explícita além do `ask` do cliente.

**Correção registrada:** o intake e a descrição inicial usavam nomes prefixados
com `aiw_`. O catálogo real do MCP retorna nomes sem prefixo (`situation`,
`status`, ...). Com o servidor chamado `aiw`, o Claude Code qualifica como
`mcp__aiw__situation`, `mcp__aiw__status`, etc. Esta entrega usa os nomes reais
do catálogo, sem `aiw_` duplicado. No corpo, a correspondência com o OpenCode
(`aiw_<tool>`) é explicada.

A skill é arquivo integralmente gerenciado: conteúdo divergente sem `--force`
falha antes de qualquer escrita, mencionando o caminho e `--force`. Com
`--force`, o template renderizado substitui o arquivo. Conteúdo idêntico não é
reescrito.

`disable-model-invocation` é omitido, portanto o default é `false`: a skill pode
ser invocada por `/aiw-coordinator` e automaticamente pela `description`. Se o
usuário definir `true`, a invocação passa a ser manual; os writes continuam em
`permissions.ask`.

### 5. Matriz `allow`/`ask` do `settings.json`

`permissions.allow` recebe `Read`, `Grep`, `Glob` e as 20 tools read-only do
AIW. `permissions.ask` recebe todas as 24 tools de write/flow. A ordem canônica
está em `internal/claude/tools.go`.

Regras do merge:

- Todas as chaves de topo (`model`, `env`, `hooks`, ...) e todas as chaves de
  `permissions` (`deny`, `additionalDirectories`, ...) são preservadas.
- Regras existentes em `allow`/`ask` mantêm a ordem; apenas as ausentes são
  acrescentadas. Entradas não-string são preservadas e ignoradas pelo merge.
- `permissions.defaultMode: "acceptEdits"` só é adicionado se a chave não
  existir. Valores existentes (`"plan"`, `"default"`, `null`) são preservados.
- **O instalador não adiciona nenhuma das 24 tools de write a
  `permissions.allow`.** Se uma write já existir em `allow` por escolha do
  usuário, ela é preservada e também garantida em `ask`. A ordem de avaliação do
  Claude Code é `deny` → `ask` → `allow`, então a write preexistente continua
  exigindo confirmação. O teste de aceite verifica o **delta** do instalador,
  não o histórico do arquivo.
- `permissions`, `permissions.allow` e `permissions.ask` com tipo incompatível
  (incluindo `null`) são erro explícito, sem alterar o arquivo.
- JSON inválido é erro explícito; `--force` não apaga nem “conserta”.
- O arquivo é reescrito apenas quando o mapa resultante difere semanticamente
  do carregado (`reflect.DeepEqual`). A segunda execução não altera bytes nem
  mtime.
- Escrita com `json.MarshalIndent` de 2 espaços e newline final. Arquivo novo
  com modo `0644`; existente preserva o modo atual. Diretórios novos com `0755`.
- `--force` não substitui settings por inteiro; o merge continua preservando
  conteúdo não gerenciado.

### 6. Backup `settings.json.bak`

Antes de reescrever um `settings.json` **existente e alterado**, o conteúdo
original é copiado para `<settings>.bak`, preservando o modo do original.

- Não há backup quando o arquivo não existe, quando não há mudança ou quando o
  JSON é inválido.
- Se o `.bak` já existir e houver nova mudança, ele é sobrescrito com o
  conteúdo original atual.
- O `.bak` não entra em `Result.Files`, não aparece no hint de commit e não deve ser commitado: é um artefato local de recuperação.

### 7. `CLAUDE.md`/`AGENTS.md` e versões

O instalador nunca cria, sobrescreve ou edita `CLAUDE.md`/`AGENTS.md`, com ou
sem flag. No modo projeto ele apenas detecta cinco cenários e orienta em linhas
`instruções:`:

1. Ambos existem e `CLAUDE.md` não contém `@AGENTS.md`: sugere adicionar a
   linha `@AGENTS.md` ao `CLAUDE.md`.
2. Só `AGENTS.md` existe: informa que o Claude Code lê `AGENTS.md` diretamente a
   partir da `2.1.277` (e da `2.1.281` em provedores como Bedrock, Vertex,
   Foundry ou com telemetria desabilitada); em versões anteriores, criar
   `CLAUDE.md` com `@AGENTS.md` ou atualizar o Claude Code.
3. Ambos existem e `CLAUDE.md` contém `@AGENTS.md`: nenhuma ação.
4. Só `CLAUDE.md` existe: nenhuma ação de import.
5. Nenhum existe: nenhuma ação e nenhum arquivo é criado.

A detecção do import é textual e case-sensitive (`strings.Contains` por
`@AGENTS.md`). Falha de leitura diferente de “não existe” vira aviso e não
bloqueia o install. O coordinator vive na skill; as instruções do AIW não são
duplicadas em `AGENTS.md`.

### 8. Version check

O probe `claude --version` é best-effort, com timeout de 2s, executado por
`exec.CommandContext`. Ele nunca falha a instalação. O parser extrai o primeiro
`X.Y.Z` da saída e compara como três inteiros. Avisos vão em linhas `aviso:`:

- binário ausente: aviso de que o Claude Code precisa estar instalado para usar
  a skill e o MCP;
- versão `< 2.1.277`: aviso genérico de que leitura direta de `AGENTS.md`,
  skills, MCP e `permissions.ask` podem não estar disponíveis; recomenda
  `2.1.277+` e `2.1.281+` em provedores restritos;
- `>= 2.1.277` e `< 2.1.281`: aviso de que, em provedores restritos ou com
  telemetria desabilitada, `AGENTS.md` só é lido a partir da `2.1.281`;
- `>= 2.1.281`: nenhum aviso de versão;
- saída não parseável, erro ou timeout: aviso de que não foi possível
  determinar a versão, listando os requisitos.

Não há um terceiro threshold: `< 2.1.277` é o piso do aviso genérico de
skills/MCP/`permissions.ask`, e `2.1.277`/`2.1.281` são os marcos de leitura de
`AGENTS.md`. O comando de versão é injetável (`versionCommand`) para
determinismo nos testes.

### 9. Ordem de validação e escrita

O install lê skill, settings e `.mcp.json`; valida JSON/tipos; calcula os
merges e a divergência da skill; e só então escreve. Se a skill divergir e
`--force` não foi passado, retorna erro **antes de qualquer escrita, backup ou
`MkdirAll`**. Falha de I/O durante a gravação pode deixar arquivos já gravados;
isso é retornado como erro e não há rollback.

A ordem das escritas é: backup do settings (quando aplicável), skill, settings,
`.mcp.json`. `Result.Message` sempre começa com `coordinator instalado`,
seguido dos avisos de versão e das linhas de detecção, separados por `\n`. O
`Hint` de commit existe apenas no modo projeto.

### 10. Sem subagentes customizados

O target não cria `.claude/agents/` nem agentes `aiw-plan`/`aiw-build`. O
mapeamento usa os built-ins do Claude Code:

- `Explore` para busca read-only no código;
- `Plan` para pesquisa e planejamento;
- `general-purpose` para tarefas multi-step que exigem edição.

## Alternativas consideradas

1. **Reaproveitar `internal/opencode` parametrizando o client.** Rejeitado: o
   domínio (skill/settings/`.mcp.json`, merge de JSON, detecção de
   `CLAUDE.md`/`AGENTS.md`) é diferente o suficiente e misturaria dois clients
   no mesmo pacote.
2. **Gravar `.mcp.json` com `${CLAUDE_PROJECT_DIR}` sem default.** Rejeitado
   pela possibilidade de o token literal chegar ao servidor; adotado `:-.`.
3. **Pré-aprovar writes em `allowed-tools`/`allow`.** Rejeitado: a skill não
   deve executar write sem confirmação; todas as writes ficam em `ask`.
4. **Substituir o settings inteiro com `--force`.** Rejeitado: destruiria
   `model`, `env`, `hooks`, `deny` e regras do usuário.
5. **Criar `CLAUDE.md` automaticamente.** Rejeitado: instruções do usuário não
   são gerenciadas pelo instalador; a mensagem apenas orienta.
6. **Usar a versão 10 do coordinator OpenCode.** Rejeitado: o conteúdo é
   adaptado; a skill tem versionamento próprio (`v1`).

## Consequências

Positivas:

- O contrato da #60 permanece intacto; o novo client só implementa `Target`.
- O merge preserva conteúdo não gerenciado e é idempotente por comparação
  semântica, sem reescrever arquivos à toa.
- Nenhuma write é pré-aprovada; o gate efetivo é `permissions.ask`, com teste
  por delta mesmo quando o usuário tem writes preexistentes em `allow`.
- A validação antes da escrita evita instalação parcial em caso de JSON
  inválido ou skill divergente sem `--force`.
- O install funciona sem Claude Code instalado e avisa sobre versões antigas,
  sem falhar.
- O backup local permite recuperar o settings sem poluir o repositório (não é
  adicionado ao git nem ao hint de commit).

Negativas e riscos:

- O trust/aprovação do `.mcp.json` depende de ação humana na primeira sessão e
  não é automatizável.
- O merge reescreve JSON estrito: a ordem das chaves de objeto pode mudar na
  primeira reescrita (o conteúdo é preservado; JSON não tem comentários).
- As listas de tools são estáticas em Go; se o catálogo do MCP mudar, uma issue
  futura precisa atualizá-las (os testes detectam divergência interna, não em
  relação ao catálogo real).
- Regras de write preexistentes em `allow` não são removidas nem avisadas; a
  limpeza fica para issue futura, mas `ask` garante a confirmação.
- O Claude Code pode mudar built-ins e pisos de versão; a documentação e as
  mensagens podem precisar de atualização.

## Referências

- ADR 051 — Instalador genérico de coordinator por client.
- [docs/claude.md](../claude.md) — guia do usuário do target Claude.
- `internal/claude` — implementação do target.
