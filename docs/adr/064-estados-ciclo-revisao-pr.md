# ADR 064 — Estados do ciclo de revisão do PR e de quem é a vez

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADRs 056 (`delivery.merge: delegated`) e 063 (pausa na chamada de engine)

## Contexto

Com o PR aberto, a run atravessa revisão, correção, respostas, CI e sincronização
várias vezes, mas o estado observável em `delivery.status` quase não mudava:
durante revisão externa, correção de CI e `sync_branch` a run continuava em
`manual_review`/`pr_review` (nomes legados), ou sem estado próprio. Consultas (`run_show`, `runs`,
`status`, `report`, `situation`, `aiw status`) não mostravam rodada, origem da
revisão, início do estado, responsável nem se o worktree estava em uso pelo aiw.

## Decisão

### Estados e responsáveis

O estágio `deliver` é mantido e o ciclo é representado em `delivery.status`:

| Estado | `owner` | Quando |
|---|---|---|
| `awaiting_review` | `reviewer` | PR aberto sem feedback pendente nem aprovação; repouso de revisão em `manual` e `delegated` (inclui legados de leitura) |
| `fixing` | `aiw` | chamada única do corretor de review (tria e corrige) |
| `answering` | `aiw` | commit, push, respostas e novo pedido de revisão |
| `waiting_ci` | `ci` | CI pendente/em execução ou aguardando o PR refletir o head |
| `remediating` | `aiw` | corrigindo check de CI que falhou |
| `syncing` | `aiw` | `sync_branch` trazendo a base, testando e fazendo push |
| `resolving_conflict` | `aiw` | resolvendo conflito com a base |
| `merging` | `aiw` | concluindo o merge direto (modo `auto`) |
| `needs_decision` | `human` | feedback `CONFLICT`/`NEEDS_CLARIFICATION`, limite de rodadas, CI sem correção, sync bloqueado |
| `ready_to_merge` | `human` | aprovado e CI verde em `delivery.merge: manual` |

`awaiting_review` é o único repouso de revisão de PR nos dois modos. O que
distingue `delegated` depois da aprovação é o repouso pós-aprovação
`auto_merge_enabled` (contra `ready_to_merge` no `manual`) e a conclusão em
`merged`. `manual_review` fica só na entrega local sem PR; `pr_review` é alias
legado de leitura (assim como `manual_review` de PR), normalizado para
`awaiting_review` ou `needs_decision` com `PendingDecision`.

### Metadados e transições

Cada transição persiste em `run.json` (`delivery`) **antes** do trabalho começar:
`round`, `review_origin` (`internal`/`external`), `started_at` (UTC), `reason`,
`worktree_in_use` e `worktree_reason`. A transição emite
`delivery.state.ended`/`delivery.state.started` e `delivery.status`; transição
para o mesmo estado é no-op (não altera `started_at` nem reemite eventos).

Um helper único (`transitionDeliveryState`) aplica a tabela; a visão derivada
(`DeriveDeliveryStateView`) com `status`, `owner`, `round`, `review_origin`,
`started_at`, `reason`, `worktree_in_use` e `worktree_reason` é exposta em todas
as superfícies (`run_show`, `runs`, `status`, `report`, `situation`,
`report.Build`, `aiw status` tabela/JSON e resultados de control).

### `NO_ACTION` e `fixing`

A triagem e a correção saem da mesma chamada de engine, então o veredito
(`FIXED`, `NO_ACTION`, `CONFLICT`, `NEEDS_CLARIFICATION`) só é conhecido depois
dela. Toda rodada que chama o corretor persiste `fixing` antes da chamada; em
`NO_ACTION` o `fixing` existe só enquanto o engine avalia o feedback, sem
alterar worktree, commit, push ou head, e `answering` apenas publica respostas.
`CONFLICT`/`NEEDS_CLARIFICATION` seguem `fixing → needs_decision`, sem
`answering`/`waiting_ci`. Limite de rodadas é detectado antes do corretor e vai
direto de `awaiting_review` para `needs_decision`, sem `fixing` e sem incrementar
rodada. Rodadas externas emitem `external_review.round.started/ended` em todos
os desfechos.

### Contrato de `needs_decision` e passagem periódica

`needs_decision` é espera humana, não erro. Sem novidade no PR, a passagem
periódica não chama engine, não altera estado/rodada/`started_at`/motivo/worktree
e retorna `result="needs_decision"` (constante `DeliveryPollNeedsDecision`).
Feedback novo (`!queue.allRegistered()`) e limite não atingido reentra
automaticamente o ciclo (`fixing` com próxima rodada) sem `resume`; com limite
atingido permanece `needs_decision`. Itens pendentes removidos/resolvidos do PR
permitem reclassificação normal do PR sem engine. CI/sync em `needs_decision`
também são observados sem engine; a passagem não dispara `sync_branch` sozinha.
`resume` e decisão humana de CI seguem o mesmo contrato e podem retomar o fluxo.

Falhas bloqueantes fora dos gatilhos (`testes falhando após correção` e
`COMMIT:` inválido após retry) preservam o fluxo anterior: não viram
`needs_decision` imediatamente e não alteram `PendingDecision`.

### Elegibilidade e recuperação

`DeliveryPollEligible` normaliza o status via `NormalizeDeliveryStatus` e aceita
nos dois modos `awaiting_review` (incluindo legados `pr_review` e
`manual_review` de PR), `waiting_ci`, `needs_decision`, os estados ativos
(`fixing`, `answering`, `syncing`, `resolving_conflict`, `remediating`,
`merging`) e `merged` com `PRMerged=true`; `manual` mantém `ready_to_merge` e
`delegated` mantém `auto_merge_enabled`. `merged` sem `PRMerged` continua
inelegível, preservando a recuperação de crash pós-merge. `DeliveryReconcileEligible`
herda a mesma checagem via `DeliveryPollEligible`.

Estado ativo órfão (sem operação `queued`/`running` viva, lease vivo ou claim
vivo) é recuperado na próxima passagem/startup para `awaiting_review` nos dois
modos, com `worktree_in_use=false`, evento `delivery.recovery.interrupted` com
`status=awaiting_review` e sem reset/clean/checkout: alterações do worktree e
`PendingDecision`/`Processed` são preservados. Run `running` interrompida é
normalizada para `paused` preservando estágio/dados; delivery ativo de PR,
inclusive `waiting_ci`/`auto_merge_enabled` quando a run estava `running` ou há
operação/lease/claim órfão da run, vira `awaiting_review` e emite
`run.recovered`/`delivery.recovery.interrupted`. Após normalizar, o startup e o
ciclo do daemon enfileiram automaticamente a retomada/verificação adequada
(`delivery_poll`, reconciliação de PR mergeado ou `resume`) respeitando pausa
global, drain, `PAUSE`, `aiw:hold`, dependências, `needs_input` e terminais
(ADR 072). Estado ativo com operação/lease/claim vivo não é sobrescrito.

### Compatibilidade

Campos novos são `omitempty`. Runs antigas carregam sem migração manual:
`manual_review` e `pr_review` de PR são lidos/aliasados como `awaiting_review`
(ou `needs_decision` se `PendingDecision` não vazio); `review_origin` vazio é
derivado `external` quando `ExternalReview.Rounds > 0`. O evento
`delivery.pr_review` mantém o nome legado por compatibilidade de auditoria,
mesmo com `delivery.status=awaiting_review`. A passagem seguinte classifica a
run antiga e emite as transições.

## Consequências

Positivas:

- Uma única consulta mostra ponto do ciclo, responsável, rodada, origem e uso do
  worktree.
- Worktree em uso por `aiw` não é confundido com run parada/aguardando humano.
- Recuperação de órfão não perde trabalho local.

Negativas e limites:

- O estado em `run.json` ganhou campos e mais eventos por transição.
- `NO_ACTION` passa por `fixing` sem editar arquivos (consequência da chamada
  única de engine).
- A recuperação não tenta refazer trabalho nem limpar o worktree; o feedback
  pendente será retomado na passagem seguinte.

## Alternativas rejeitadas

- **Estado `triaging` separado:** exigiria uma chamada adicional de engine antes
  da correção; fora do escopo da v1.
- **Registrar origem da revisão como estado:** duplicaria estados e quebraria a
  semântica de "quem é a vez"; origem fica como atributo da rodada.
- **Converter qualquer falha do corretor em `needs_decision`:** mudaria o
  contrato de retry/limite de rodadas; apenas os gatilhos definidos levam a
  decisão humana.
- **Recuperar órfão com reset/clean:** descartaria alterações no worktree.
- **Tabela de estados duplicada em MCP/CLI/report:** causaria divergência; a
  visão derivada vive no pipeline.
