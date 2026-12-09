# ADR 056 — Delivery delegated: auto-merge nativo após aprovação

- Status: aceito
- Data: 2026-12-08
- Issues: #78 (depende de #81/ADR 053, #82/ADR 054 e #83/ADR 055)

## Contexto

O bloco `delivery` já aceitava `merge: manual|auto|delegated`, mas `delegated`
era tratado como `manual`: o pipeline apenas marcava `manual_review` e retornava
`ErrDeliveryPending`. Além disso:

- o review externo (`external_review: consume|require`) só era lido dentro de
  `awaitAndMergePR`, portanto só funcionava no modo `auto`;
- `aiw merge` fazia merge direto em `manual`, mesmo sem revisão no host;
- CLI e control marcavam a task como `succeeded` sempre que `MergeRun` não
  retornava erro, inclusive quando apenas um PR era armado para merge;
- `DeliveryState` não registrava auto-merge e o status do PR não lia
  `autoMergeRequest`;
- `aiw doctor` não verificava `Allow auto-merge` nem required reviews.

O produto precisa do fluxo em que o PR é revisado por terceiros: o AIW não
mergeia, processa o review e habilita o auto-merge nativo do host somente depois
da aprovação e das condições de CI/mergeabilidade. Enquanto o review humano não
acontece, o worker não pode ficar ocupado.

## Decisão

### 1. Review/CI ≠ merge

Uma passagem única e não bloqueante (`prReviewPass`) lê o status, reconcilia head
externo, aplica `resume_policy`, resolve conflito, processa feedback externo e
remedia CI. Ela não faz polling, não espera review humano e executa no máximo uma
ação por chamada. `awaitAndMergePR` do modo `auto` permanece com o loop atual; os
helpers (`evaluatePRStatus`, `resolveMergeConflict`, `remediateCIFailure`) são
reutilizados sem mudar a ordem do `auto`.

### 2. `delegated` nunca faz merge direto

O único comando de merge no modo é:

```text
gh pr merge <pr-url> --auto --squash   # ou --merge / --rebase
```

Com `reviewDecision: APPROVED`, `MERGEABLE` e (quando `require_ci`) checks
obrigatórios verdes, o AIW arma o auto-merge e deixa o host concluir. Sem
aprovação, com `CHANGES_REQUESTED`, CI falhando/pendente ou conflito resolvido na
mesma passagem, a run permanece em `pr_review` e retorna `ErrDeliveryPending`.
Não há `--admin`, bypass de branch protection nem fallback para merge direto.

### 3. `manual` vira reconcile-only no `aiw merge`

- `resume` em `manual` processa feedback/CI e nunca arma auto-merge nem mergeia;
  termina em `manual_review` e pendente.
- `aiw merge` em `manual` só reconcilia PR já `MERGED`; PR aberto retorna erro
  claro e `CLOSED` informa que não há merge a reconciliar.

### 4. Abertura não bloqueante

Em `delegated`, a criação do PR grava `pr_review`, emite `delivery.pr_review` e
retorna `ErrDeliveryPending` imediatamente, sem consultar CI, reviewer ou
`gh pr merge`. A retomada padrão é a passagem periódica do daemon contínuo
(seção 9); `resume` e `aiw merge` forçam uma passagem imediata.

### 5. Host é fonte de verdade

`DeliveryState` ganha `auto_merge_enabled`, `auto_merge_method` e
`auto_merge_enabled_at` com `omitempty`; `prStatus` ganha `AutoMergeRequest`
(lido best-effort com `gh pr view --json autoMergeRequest` somente em
`delegated`). Se o host já reporta auto-merge, o comando não se repete; se a run
diz habilitado mas o host não reporta, o AIW reabilita quando as condições
continuam válidas. O estado é histórico/auditoria; o host prevalece.

### 6. Eventos e reconciliação centralizados

`recordPRMerged` é a única fonte de `delivery.merged`/`pr.merged` e é idempotente.
`markAutoMergeEnabled` é a única fonte de `delivery.auto_merge_enabled`. O status
genérico `delivery.status` continua sendo emitido nas transições. A conclusão é
centralizada em `finishDeliverySuccess`: `validateCompletion`, estágio `deliver`
done, `writeBack`/`MarkDone`, `succeeded`, limpeza de `delivery.next_poll_at` e
`run.succeeded`. Ela é usada pela passagem periódica, pelos caminhos `MERGED` de
`aiw merge`/control e por `resumeWithoutWorktree`; `aiw merge` também passou a
fazer write-back. `validateCompletion` exige `PRMerged` em `auto|delegated`, o
que impede concluir uma run que apenas armou auto-merge.

### 7. CLI/control refletem a conclusão real

`aiw merge` e `runMerge` calculam `completed` por `run.Status == succeeded`,
`run.PRMerged` ou `delivery.Status == merged`; só então atualizam o store para
`succeeded`. Em `delegated` que arma auto-merge, o comando retorna sucesso (ação
concluída) mas a task continua pendente e o result expõe
`auto_merge_enabled`/`delivery_status` (campos aditivos). A operação
`delivery_poll` segue o mesmo contrato: pendências terminam `succeeded` com a run
`paused`; só `merged` aciona o store/cleanup.

### 8. Doctor é diagnóstico, não gate

Para `delivery.merge: delegated` + modo efetivo `pr` + provider GitHub,
`aiw doctor` consulta `allow_auto_merge` e branch protection/ruleset com required
reviews. Qualquer erro de `gh`/API vira `warn`, nunca `fail`; `local|none` e
`manual|auto` não consultam. O doctor também imprime o `delivery.poll_interval`
efetivo, independentemente do `merge`.

### 9. Passagem periódica

O daemon contínuo inicia um ticker dedicado quando
`delivery.poll_interval` (default `5m`; `0` desliga) é positivo. A cada tick,
`EnqueueDeliveryPolls` considera apenas runs `paused`, `delivery.merge:
delegated`, modo PR e `delivery.status` em `pr_review`/`auto_merge_enabled` (mais
`merged` + `PRMerged` para recuperação de crash), respeitando pausa global,
drain, `PAUSE` da run e `aiw:hold`. O enfileiramento usa
`OperationStore.EnqueueIfIdle` com lease por run, que deduplica a passagem entre
ticker, MCP e daemon e grava `delivery.next_poll_at` no `prepare`, antes de a
operação ficar visível.

A passagem (`PollDelivery`) é leve: chama apenas `delegatedPRPass`/
`prReviewPass`, sem `runPipeline`, `syncBaseIfNeeded` ou `ensureBaseInBranch`;
portanto não faz o sync preventivo de base nem o push decorrente. Ela usa a mesma
`resume_policy` do `resume`, pode resolver conflito real, aplicar
`update-branch`/rerun e corrigir CI/review externo — ações que podem dar push
como resposta ao estado observado. Cada passagem executada emite
`delivery.poll` com `result` estável (`waiting_approval`, `checks_pending`,
`checks_failed`, `changed`, `auto_merge_enabled`, `merged`, `closed`, `error`) e
`reason` legível. Run inelegível entre o enqueue e a execução termina
`skipped`, sem evento e sem alterar a run.

## Alternativas consideradas

1. **Manter `delegated` como `manual`.** Não atende ao auto-merge nativo nem ao
   processamento de review fora do worker.
2. **Fazer merge direto após `APPROVED`.** Remove o controle do host, ignora
   required reviews da branch protection e conflita com o auto-merge nativo.
3. **Delegar ao host também a espera de CI.** Arriscaria auto-merge com CI
   vermelho e reduziria a auditabilidade; o AIW só arma quando os checks
   obrigatórios já estão verdes.
4. **Webhooks de review.** Aumentaria o escopo e exigiria infraestrutura; a
   reconciliação padrão é a passagem periódica do daemon, com `resume`/`aiw merge`
   como force-pass manual.
5. **Contagem própria de approvals.** Duplicaria a responsabilidade do host; a
   contagem/required reviews fica na branch protection/ruleset.

## Consequências e limitações

- `delegated` é GitHub-only nesta versão; a primitiva `gh pr merge --auto` está
  encapsulada em `enableAutoMerge` e pode ser mapeada para outros provedores.
- Não há webhooks: a reconciliação é periódica, feita pela passagem do daemon a
  cada `delivery.poll_interval`. Sem daemon, `resume`/`aiw merge` forçam a
  passagem; `delivery.poll_interval: 0` deixa a run dependente de ação manual.
- Não há contagem própria de approvals, merge queue, rebase automático,
  `--admin` ou bypass de branch protection.
- A abertura do PR não bloqueia, mas `ensureBaseInBranch` continua com o
  comportamento atual e pode aguardar convergência de head quando ele próprio
  faz push/update-branch. Uma issue futura pode separar esse sync.
- O auto-merge pode ser aceito pelo `gh` antes de o host refletir; a releitura é
  best-effort e a próxima passagem reavalia/reabilita. O estado pode ser
  reabilitado se o host cancelar/consumir o auto-merge.
- `aiw doctor` alerta, mas não configura `Allow auto-merge` nem rulesets.

## Atualização #102 — review externo no host do codebase

### Contexto

O review externo (`external_review: consume|require`) era obtido pela interface
`source.PullRequestReviewer` da **source da tarefa**, mas apenas o driver GitHub
de source a implementava. Com source Linear, Jira, Trello ou folder, toda
passagem caía em `ErrDeliveryPending`, então a run nunca avançava; em
`delivery.merge: delegated`, a run ficava parada em `pr_review` mesmo com o PR
aberto em um codebase GitHub. O doctor também não mostrava de onde vinha o
reviewer nem validava as permissões do `gh`.

### Decisão

1. A leitura e a resposta de review passam a pertencer ao **host do codebase**
   GitHub (`internal/host/github`), com a mesma query GraphQL, mutation de
   thread, filtros, marcador e IDs de antes. O driver `internal/source/github`
   apenas delega, sem duplicar a implementação.
2. O pipeline resolve o reviewer por `run.CodebaseProvider`, nunca por
   `p.Sources.Open(run.Source)`. O slug `owner/repo` vem de `run.PRURL` e, como
   fallback, do remote do codebase.
3. `delivery.external_review: consume|require` exige provider GitHub. A regra é
   centralizada em `codebase.ValidateExternalReviewMode`, com o erro tipado
   `codebase.ExternalReviewError`, aplicada em `codebase.Resolve` e no backfill
   `ensureCodebaseState` de `Run`/`Resume`/`MergePR`/`MergeRun`. Erros genéricos
   de codebase continuam best-effort; o erro de provider incompatível **não** é
   rebaixado a warning e **não** é embrulhado em `ErrDeliveryPending`.
4. O `aiw doctor` mostra `reviewer=codebase github (owner/repo)` e
   `mode=<modo>` e valida, best-effort, `gh`/autenticação/permissões de leitura
   de reviews e escrita em threads. Falhas de `gh`/API são warnings (exit 0),
   alinhadas à decisão 8; a única falha nova é o provider incompatível, que já
   sai de `codebase.Resolve` como `fail codebase:`.

### Consequências

- `consume|require` passa a funcionar com qualquer source desde que o codebase
  seja GitHub; trocar a source da tarefa para GitHub deixa de ser uma forma de
  habilitar review externo.
- Codebase `local`/`unsupported` com `consume|require` falha cedo e claramente,
  inclusive em `delivery.mode: local|none`, como configuração enganosa.
- A interface `source.PullRequestReviewer` e os tipos de PR foram preservados;
  o driver GitHub de source continua compatível e coberto pelo teste de
  regressão.
- O schema do `run.json`, o enum de `external_review`, o gate
  `reviewDecision: APPROVED`, a semântica de auto-merge e o limite de rodadas
  não mudaram.

## Atualização #124 — passagem periódica no manual

### Contexto

O modo `delivery.merge: manual` já abria o PR, gravava
`delivery.status=manual_review` e retornava pendente; a retomada executava
`prReviewPass`, mas nada disparava essa passagem periodicamente. Cada rodada de
comentários exigia `resume` manual, e um PR mergeado por uma pessoa só concluía
a run via `aiw merge`. A elegibilidade da passagem (`DeliveryPollEligible`) e o
enfileiramento (`EnqueueDeliveryPolls`) aceitavam apenas `delegated` e os status
`pr_review`/`auto_merge_enabled`.

### Decisão

1. A passagem periódica passa a ser elegível também para `delivery.merge:
   manual`, restrita a runs `paused`, entrega PR com `PRURL` e
   `delivery.status=manual_review`; `merged` + `PRMerged` continua aceito para
   recuperação de crash entre `recordPRMerged` e a conclusão. `auto` e valor
   desconhecido não são elegíveis, e `manual_review` de entrega local continua
   excluído pelo filtro de modo PR.
2. O caminho manual do `PollDelivery` chama somente `prReviewPass`, como a
   retomada de `deliverPRManual`: processa head externo, `resume_policy`,
   conflito, review externo e CI, mas nunca chama `enableAutoMerge`,
   `delegatedPRPass` nem `gh pr merge`/`--auto`, não emite
   `delivery.auto_merge_enabled` e não faz o sync preventivo de base
   (`syncBaseIfNeeded`/`ensureBaseInBranch`). Ações reativas de review/CI podem
   commitar e dar push como resposta ao estado observado, como no `delegated`.
3. Toda saída que não conclui restaura `delivery.status=manual_review` antes de
   retornar (`changed`, `waiting_approval`, `checks_pending`, `checks_failed`,
   `closed`, pendências e erros recuperáveis), para que estados transitórios de
   `prReviewPass` (`resolving_conflict`/`remediating`) não deixem a run
   inelegível ao próximo tick.
4. O estado pronto para merge humano usa o resultado aditivo
   `DeliveryPollReadyToMerge = "ready_to_merge"`, sem reutilizar
   `auto_merge_enabled` e mantendo `DeliveryPollResult.AutoMergeEnabled=false`.
5. Quando `prReviewPass` observa `MERGED`, o caminho manual chama
   `recordPRMerged` e `finishDeliverySuccess` — o mesmo caminho de sucesso do
   `delegated`, com write-back/`MarkDone`, `run.Status=succeeded`,
   `PRMerged=true`, `delivery.status=merged`, limpeza de
   `delivery.next_poll_at`, evento `run.succeeded` e atualização do
   `state.Store`. A recuperação `merged` + `PRMerged` usa
   `delivery_poll_recovery`.
6. `EnqueueDeliveryPolls` normaliza `delivery.merge` com trim/lowercase e aceita
   `manual` e `delegated`; `auto` e desconhecido retornam `0`. Pausa global,
   drain, `PAUSE` da run, `aiw:hold`, deduplicação por lease e `next_poll_at`
   gravado no prepare continuam valendo para os dois modos.
7. `delivery.poll_interval` (default `5m`; `0` desliga) passa a valer para os
   dois modos, sem chave nova. O ticker do daemon já era independente do modo; o
   `aiw doctor` passa a citar `manual` e `delegated`.
8. O modo `delegated` permanece inalterado: elegibilidade, resultados
   (`auto_merge_enabled` continua sendo o resultado de `Ready`), auto-merge
   nativo, `reviewDecision` e recuperação mantêm o contrato anterior.

### Consequências

- Runs `manual` pausadas em `manual_review` avançam sozinhas no daemon e
  concluem quando o PR é mergeado por qualquer ator, sem que o AIW faça merge.
- `resume` continua sendo o force-pass imediato de review/CI; `aiw merge` no
  manual apenas reconcilia um PR já `MERGED` (PR aberto retorna
  pendência/erro claro) e não promete forçar review.
- `ready_to_merge` pode se repetir a cada tick enquanto o estado não muda, pois
  há um evento `delivery.poll` por passagem executada; não há deduplicação de
  resultados nesta atualização.
- Sem daemon ou com `delivery.poll_interval: 0`, runs manuais dependem de
  `resume` (force-pass de review/CI) ou de `aiw merge` após o merge no host
  (reconciliação), como antes.
