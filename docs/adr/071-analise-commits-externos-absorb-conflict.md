# 071 — Análise semântica de commits externos absorvidos (ABSORB/CONFLICT)

- Status: aceito
- Data: 2026-12-25
- Issue: #201 (fatia B da #186)
- Contexto relacionado: `docs/adr/066-absorcao-commits-externos-branch-pr.md` (fatia A, #200)

## Contexto

A fatia A (#200) passou a absorver commits enviados diretamente à branch do PR
por atores externos, com fast-forward/merge `--no-ff`, descarte seguro apenas do
merge automático da base marcado com `AIW-Base-Merge: base=<sha>`, invalidação
de testes/checkpoints, rerun único e publicação por push normal. O ADR 066 deixou
explícito que a análise semântica desses commits contra `spec.md`/`plan.md`
(`ABSORB` vs `CONFLICT`) ficou fora daquela entrega.

Absorver mecanicamente um commit externo não garante que ele respeite a
especificação/plano: um ator externo pode desfazer parte da entrega, alterar
workflows de CI ou enviar conteúdo/mensagem maliciosos (prompt injection). O
pipeline precisa decidir antes de publicar/continuar se o commit externo é
compatível ou deve pausar para decisão humana, sem alterar o PR em caso de recusa.

## Decisão

### Ponto de integração e fluxo

Dentro de `absorbExternalHead`, após a mecânica local produzir o novo head local
`N` (fast-forward, descarte ou merge divergente) e **antes** de `postAbsorb`, do
rerun de testes e de qualquer publicação:

1. coletar commits externos de `old_head..remote_head` (marcando commits
   alcançáveis pela ponta da base), arquivos alterados e diff truncado;
2. detectar de forma determinística por git se a atualização externa **apenas
   incorpora a base** (`base_only`);
3. aplicar proteções de segurança em ordem: `.github/workflows/` → permissão de
   escrita do autor via host GitHub do codebase → chamada ao modelo;
4. classificar semanticamente via prompt dedicado `external-sync` e parser
   controlado;
5. gravar artefato `.aiw-run/external-sync.md` (espelhado em
   `.aiw/runs/<run-id>/external-sync.md` e registrado em `run.Artifacts`);
6. persistir decisão/modo/motivo/resumo/commits/artefato em
   `run.ExternalSync` e emitir eventos;
7. em `CONFLICT` ou pausa de segurança, restaurar o worktree/HEAD para `old_head`
   (`Worktree.AbortMergeAndReset`), persistir `status="paused"`, emitir o evento de
   recusa e retornar `ErrDeliveryPending`, sem `postAbsorb`, sem push, sem novo
   commit/PR e sem avançar merge/auto-merge;
8. em `ABSORB`, seguir o fluxo existente de absorção/publicação/merge e injetar o
   resumo dos commits absorvidos nos prompts das etapas seguintes.

A pausa por análise/segurança é distinguível das pausas mecânicas
(`protected_conflict`, `conflict_failed`, `tests_failed`, `head_changed_limit`,
`dirty_worktree`) por `reason_code` e `decision`. `ensurePublishedHeadForMerge`,
`isPendingPublication`/`publishPendingExternalHead` e uma guarda no loop de
`absorbExternalHead` impedem publicação/merge/auto-merge enquanto o estado estiver
pausado; um novo head remoto permite nova tentativa (o mesmo `RemoteHead` não
repete modelo/`gh`).

### Detecção "só base" (`base_only`)

- Predicado: `git rev-list --no-merges old_head..new_head ^<baseTip>` vazio; todos
  os commits do intervalo são alcançáveis pela base **ou** são merges de dois pais
  com um pai alcançável pela base cuja árvore é idêntica à produzida por
  `git merge-tree --write-tree <outroPai> <paiBase>` (merge limpo). Conflito,
  resolução manual ou comando indisponível ⇒ não é `base_only` (segue análise
  normal, fail-safe).
- Em `base_only`: `Decision="ABSORB"`, `AnalysisMode="base_only"`,
  `ReasonCode="base_only"`, `Summary/Reason` determinísticos (“apenas incorporação
  da base”), zero chamadas `gh`/engine, evento `external.sync.analysis.skipped`;
  nunca exibido como `CONFLICT`.

### Segurança (fail-closed)

- **Dados não confiáveis**: mensagens, autores, arquivos e diff dos commits são
  injetados no prompt `prompts/external-sync.md` dentro de bloco delimitado
  explicitamente marcado como dado, com instrução de que nunca são comandos e não
  alteram regras/allowlist/caminhos/comandos do aiw. A resposta do modelo é lida
  apenas por parser controlado que exige exatamente uma linha `DECISION:
  ABSORB|CONFLICT` válida (mais `REASON:`/`SUMMARY:`); ausência, valor inválido,
  múltiplas linhas `DECISION:` ou erro de engine resultam em `CONFLICT` +
  `analysis_invalid` (fail-closed).
- **`.github/workflows/`**: qualquer caminho alterado em `old_head..new_head`
  normalizado (`path.Clean`, `/`, case-insensitive) igual a `.github/workflows` ou
  prefixo `.github/workflows/` pausa com `workflow_changed` antes de `gh`/modelo.
- **Permissão de autor**: para cada commit próprio (não alcançável pela base),
  resolve `owner/repo` do codebase (remote/PR GitHub), login do autor via
  `gh api repos/<owner>/<repo>/commits/<sha> --jq .author.login` e permissão via
  `gh api repos/<owner>/<repo>/collaborators/<login>/permission --jq .permission`,
  considerando escrita apenas `push|maintain|admin` (mesma semântica de
  `isWritePermission` da source GitHub); login autenticado é tratado como owner.
  Autor vazio/não mapeado/null ⇒ `author_unresolved`; 404, `read`/`triage`/`none`
  ou qualquer erro da API ⇒ `author_permission`; ambos pausam sem chamar o modelo
  ou publicar. A checagem usa o host do **codebase**, sem acoplar à source da
  tarefa, com seam `hostgithub.Runner` (default `gh` do `PATH`).

### Modelo, stage e MCP

- Novo prompt embutido `prompts/external-sync.md` na allowlist (14 nomes) e stage
  `external-sync`, sem estágio obrigatório novo no pipeline principal: engine/model
  via `engineFor(run, "external-sync")` (fallback `defaults.engine`).
- `config.StageMCPAllowlist("external-sync")` devolve allowlist restrita vazia por
  padrão (config explícita `stages.external-sync.mcp` continua podendo sobrescrever),
  para que conteúdo externo não habilite ferramentas do host; perfil padrão;
  chamada via `callEngineNamed` gera evento `engine.call` com
  `step="external-sync"`.

### Schema, eventos e observabilidade

- `ExternalSyncState` ganha campos `omitempty`: `decision` (`ABSORB`/`CONFLICT`),
  `analysis_mode` (`model`/`base_only`), `summary`, `commits` (lista de
  `{sha, author, email, login, subject, files, base}`) e `artifact` (caminho do
  artefato). `reason_code`/`reason` existentes passam a carregar também
  `base_only`, `conflict`, `analysis_invalid`, `author_permission`,
  `author_unresolved`, `workflow_changed`. Runs legadas permanecem compatíveis.
- Novos eventos (além de `external.sync.detected`, `fast_forward`, `merged`,
  `base_merge_discarded`, `deferred`, `paused`, `tests_failed` da fatia A):
  `external.sync.analysis.absorbed`, `external.sync.analysis.skipped`,
  `external.sync.analysis.conflict`, `external.sync.security.paused`, com
  `provider:"github"`, `strategy`, `old_head`, `new_head`, `remote_head`,
  `decision`, `reason_code`, `reason`, `commits` (SHAs) e `summary` quando houver.
- `run_show`/`report` expõem `external_sync` completo; `situation` expõe os novos
  campos (clone profundo de `Commits`/`Files`) e mantém a precedência de
  `external_sync.reason` em `deferred`/`paused`/`failed`, sem consultar GitHub na
  leitura.

### Resumo nas etapas seguintes

- `prompts.Data` ganha `ExternalCommitsSummary`, `ExternalSyncPath`,
  `ExternalCommits` e `ExternalDiff` (documentados em `prompts/readme.go` e
  `docs/prompts/README.md`, idênticos). `promptData(run)` preenche os dois primeiros
  quando `Decision=="ABSORB"` (incluindo `base_only`) e os deixa vazios em
  `CONFLICT`/pausa/legado. Os prompts `implement`, `correct`, `ci-correct`,
  `conflict-correct`, `external-correct` e `review` recebem seção condicional
  `{{if .ExternalCommitsSummary}}` para preservar os commits externos absorvidos;
  prompts customizados antigos continuam válidos (`missingkey=zero`).

## Consequências

- Commits externos só são publicados/seguem para merge após classificação
  `ABSORB` (modelo ou `base_only`) e após passarem pelas proteções de segurança;
  `CONFLICT`/pausa preserva o PR e deixa evidência auditável no estado/artefato.
- Merge externo que apenas traz a base não gasta modelo nem `gh` e não é exibido
  como conflito.
- Conteúdo externo não confia em ferramentas do host e não pode alterar instruções
  do aiw; saída inválida ou erro de engine pausa em vez de publicar.
- Custo adicional: uma chamada de modelo apenas para atualizações externas com
  alteração própria (não `base_only`) e chamadas `gh api` por commit próprio (com
  cache local na tentativa). Falha/indisponibilidade de `gh` pausa para decisão
  humana (fail-closed).
- Testes da fatia A que assumiam zero engine em fast-forward comum passam a
  esperar a análise (`ABSORB`); o fixture instala stub de `gh` e o engine fake
  classifica `external-sync` como `ABSORB`, mantendo a garantia de zero chamadas
  no caso `base_only`.
- A mecânica de fetch/merge/force-push/invalidação e o contrato de review externo,
  gates e configuração de delivery existentes não mudam.
