# ADR 067 — Perfil de pesquisa por estágio, allowlist de MCP e evidências

- Status: aceito
- Data: 2026-12-25
- Relacionada a: ADR 012 (MCP Linear para agentes), ADR 049 (três perfis de
  agentes), ADR 066 (MCP local e remoto configurável por engine)

## Contexto

A ADR 049 definiu os perfis Plan, Build e AIW-Coordinator no OpenCode, com
boundary de permissões no próprio arquivo de agente/config. A ADR 066 estendeu
`engines.<name>.mcp.<server>` para servidores locais e remotos, com validação
estrutural, renderização em `.aiw/mcp/` (`0700`/`0600`) e redação de segredos.

Os estágios de investigação (`intake`, `requirements` e `architect`) ainda
executavam com o mesmo perfil de `implement`/`review`, com todos os MCPs ativos
do engine e sem exigir registro das fontes consultadas. Isso dava a um estágio
de leitura acesso a ferramentas de escrita/shell e a MCPs que não precisava,
além de não deixar trilha verificável das evidências usadas para decidir.

## Decisão

### 1. Configuração por estágio

`stages.<stage>` ganha dois campos opcionais além de `engine`/`model`:

- `agent` (string): nome do agente/perfil de ferramentas do engine;
- `mcp` (lista de strings): allowlist de nomes de servidores MCP autorizados.

`mcp` ausente (`nil`) e `mcp: []` (lista não-nil vazia) têm semânticas
distintas. Em estágios normais (`implement`, `review`, `test`, `deliver`,
`correct` etc.), ausente herda todos os MCPs ativos do engine e `mcp: []`
restringe a nenhum. Em estágios de pesquisa o default já é restrito a nenhum
MCP quando o campo está ausente; uma lista explícita expõe apenas os nomes
listados e habilitados.

`agent` é normalizado (trim) e validado como nome não vazio, sem espaços nem
caracteres de controle. Cada nome de `mcp` é normalizado (trim), vazio ou
duplicata falha deterministicamente, e todo nome precisa existir em
`engines.<engine-do-estágio>.mcp`; servidor com `enabled: false` continua
validado estruturalmente (ADR 066), mas não é exposto nem autorizado. Erros
citam `stages.<stage>.agent`/`stages.<stage>.mcp` e nunca imprimem
headers/environment/URL.

A precedência de engine/model não muda (`--engine` > `stages.<stage>.engine` >
`defaults.engine`; modelo do estágio > modelo do engine). Os campos novos são
editáveis pelo `configedit` com normalização/validação equivalentes e, em um
mesmo patch, um `stages.<stage>.engine` alterado é considerado ao validar
`stages.<stage>.mcp`.

### 2. Perfil research e agente `aiw-research`

`intake`, `requirements` e `architect` têm perfil `research`; os demais têm
perfil `default`. Quando o engine resolvido tem driver `opencode` e o estágio
não define `agent`, o agente efetivo é `aiw-research`. Em engines que não são
`opencode` (claude/fake/exec) nenhum `--agent` é inventado, mas agente/perfil e
allowlist continuam registrados nos metadados da run e o filtro de MCP é
aplicado quando suportado (Claude).

O instalador OpenCode versiona `.opencode/agents/aiw-research.md` (global:
`~/.config/opencode/agents/aiw-research.md`) com marcador próprio v1 e o mesmo
contrato de divergência/`--force` do coordinator. A matriz efetiva segue a
semântica de última regra que casa vence da ADR 049:

- allow de `read`/`glob`/`grep` (`**`), `webfetch`/`websearch` (`*`);
- deny amplo de `edit` `*`, seguido de allow restrito de `edit` apenas em
  `.aiw-run/**`; caminhos com `..` que escapem de `.aiw-run/**` resultam em
  deny;
- deny de `subagent`, `bash` e `shell` `*`;
- deny de `aiw_*`; nenhum curinga de MCP no `.md`.

O `.md` é descoberto pelo mesmo mecanismo do coordinator; as permissões não são
duplicadas no `opencode.jsonc` para evitar duas fontes de verdade. `Inspect`
passa a reportar também o estado do agente de pesquisa em um campo adicional
de `install.Status`, preservando os campos do coordinator. `plan`/`build` e o
coordinator permanecem inalterados.

### 3. Propagação e MCP por execução

`engine.Request` transporta `Agent`, `Profile`, `MCPAllowlist` e
`MCPRestricted`; a dupla `allowlist + restricted` distingue "todos os MCPs
ativos" (`restricted=false`) de "nenhum MCP" (`restricted=true` e allowlist
vazia). O pipeline resolve agente/perfil/allowlist por estágio como interseção
entre os nomes autorizados e os servidores ativos/habilitados do engine
efetivo. Em override de runtime (`--engine`) que não possui um nome listado, o
servidor apenas não é exposto e o fato vira `mcp_unavailable` (apenas nomes),
sem quebrar a run.

A renderização MCP é filtrada por chamada. Sem restrição, os nomes de arquivo
existentes são preservados (`<engine>-opencode.json`/`<engine>-claude.json`);
com restrição, cada allowlist usa um sufixo hash determinístico próprio, com
escrita atômica em temporário no mesmo diretório (`0600` em `.aiw/mcp/`
`0700`). Assim chamadas concorrentes/estágios não sobrescrevem o arquivo de
outra run. O arquivo filtrado do OpenCode contém somente os servidores
autorizados e as permissões `<servidor>_*` correspondentes; o `--mcp-config`
do Claude contém somente os autorizados e `--allowedTools` só inclui
`mcp__<servidor>` deles. O OpenCode emite `--agent <nome>` antes de
`extra_args`/prompt quando há agente; Claude não emite `--agent`. Nenhum
metadado, evento, trace, `Command`, `Raw`, log ou erro inclui headers, tokens,
environment ou URL com credenciais.

`StageState` (em `run.json`) ganha campos opcionais (`omitempty`) de agente,
perfil, MCPs autorizados, restrição e indisponíveis; o evento `engine.call`
recebe os mesmos nomes quando aplicáveis.

### 4. Evidência de pesquisa

Os prompts de `intake`/`requirements`/`architect` recebem
`prompts.Data.ResearchPath` (default `.aiw-run/research.md`) e instruem o
agente a consultar fontes externas apenas por MCPs/ferramentas autorizados,
citar URLs, consultas/pesquisas e comandos usados (ou declarar "Nenhuma fonte
externa consultada"), registrar MCPs/ferramentas e conclusões com evidência, e
gravar/atualizar uma seção do estágio preservando as anteriores. O pipeline
não fabrica nem bloqueia por ausência de `research.md` nesta entrega; quando o
agente grava o arquivo, o `mirror` existente o espelha em
`.aiw/runs/<id>/research.md` e em `run.artifacts`.

### 5. Segurança e MCP read-only

A allowlist apenas restringe servidores já configurados e habilitados; nunca
cria nem habilita MCP. Para agentes de pesquisa recomenda-se endpoint
read-only (por exemplo `https://mcp.linear.app/mcp/readonly`); credenciais com
poder de escrita não devem ser fornecidas a esses agentes. O `.mcp.json` do
projeto/coordinator e os arquivos `.aiw/mcp/*.json` por chamada continuam
separados.

## Consequências

Positivas:

- Estágios de investigação rodam por padrão com agente read-only e sem MCP,
  recebendo apenas os servidores autorizados explicitamente.
- `implement`/`review` preservam o comportamento atual (perfil normal e todos
  os MCPs ativos) quando `mcp` está ausente.
- Evidência fica auditável no worktree, na run espelhada e em `run.artifacts`,
  e os metadados da run permitem auditar agente/perfil/MCPs sem segredos.
- MCPs e arquivos por chamada isolam runs concorrentes e mantêm o contrato de
  permissões `0600`/`0700`.

Negativas e riscos:

- Mais arquivos `.aiw/mcp/*-<hash>.json` acumulam em `.aiw/mcp/` (gitignored).
- O agente de pesquisa não tem shell; comandos read-only não estão liberados
  nesta entrega (allowlist explícita de comandos fica como evolução futura).
- O casamento de `**`/`..` para `edit` depende do cliente OpenCode honrar o path
  limpo e a ordem das regras; o template mantém deny amplo antes do allow
  restrito e os testes cobrem o avaliador efetivo.
- Claude não tem arquivo de agente equivalente ao `aiw-research` nesta fatia:
  apenas filtro de MCP por chamada e registro de perfil/agente nos metadados.
- O pipeline não falha se `research.md` não for gravado; a ausência fica visível
  pela falta do artefato, sem gate automático adicional nesta entrega.

## Alternativas

- **Configurar `tool_profile` separado:** aumentaria a superfície de validação;
  o perfil derivado (`research`/`default`) mantém o formato alinhado a
  `stages.<stage>.engine|model`.
- **Mesclar ausente e `mcp: []`:** perderia a distinção entre herdar todos os
  MCPs e negar explicitamente todos; descartado.
- **Sobrescrever o arquivo MCP base por chamada:** criaria corrida entre runs e
  estágios concorrentes; arquivo determinístico por allowlist com escrita
  atômica evita contaminação.
- **Permitir shell read-only enumerado no agente de pesquisa:** mais conveniente
  para alguns fluxos, porém amplia risco/escopo; deny total nesta entrega.
- **Gerar `research.md` automaticamente no pipeline:** fabricaria evidência;
  descartado para manter o artefato como registro do que o agente realmente
  consultou.
