# ADR 060 — `dependencies.start_after` e empilhamento de runs

- Status: aceito
- Data: 2026-12-18

## Contexto

Uma tarefa com `depends_on` só era liberada com a dependência concluída
(`succeeded`, run `succeeded`/`PRMerged` ou fonte em `done`). Em cadeias longas
(A → B → C), o trabalho ficava serializado até o merge de cada PR. As ADRs 039,
040 e 047 já tinham a base necessária: `codebase`/`remote` e `BaseBranch`,
worktree na branch base, sync de base (`SyncBranch`/`ensureBaseInBranch`),
delivery por PR (`manual`, `delegated`, `auto`) e retarget/sync de branch.

## Decisão

1. **Configuração global `dependencies.start_after`** com valores `done`
   (default), `pr_open` e `pr_approved`, normalizada em trim/minúsculas,
   validada no load/parse/preview/apply e exibida efetiva em `config get` /
   `config_get`.
2. **Resolver fail-closed**: em `pr_open`/`pr_approved` só libera quando há
   exatamente uma dependência pendente, da mesma source e do mesmo
   `run.Repo`/codebase, com `PRURL`, `PRMerged=false`, PR `OPEN` (e
   `reviewDecision=APPROVED` em `pr_approved`). Mais de uma pendência,
   cross-source/codebase, ciclo, ausência ou erro de leitura mantêm bloqueado.
   A checagem vale só para liberar; depois de criada a run, perder aprovação no
   pai não desempilha.
3. **Criação empilhada**: a run filha faz fetch obrigatório da branch head do
   PR pai, fixa `BaseBranch`/`BaseCommit` no head remoto, persiste
   `StackParent`/`Stacked` e emite `stack.started`. O PR filho é aberto com
   `--base` na branch do pai.
4. **Máquina de estados durável no `run.json`**:
   `StackParent` (vínculo ativo) → `StackRetargetBase` (retarget pendente) →
   `StackSyncPending` (sync da nova base pendente) → `StackResumePending`
   (retomada automática no `auto`). A trava de merge é derivada de
   `StackParent != nil || StackRetargetBase != "" || StackSyncPending`:
   nenhum desses estados permite `gh pr merge` nem `--auto`, inclusive com
   `no_checks`.
5. **Detecção central**: todo merge passa por `recordPRMerged(ctx, run, status)`
   (valida a base do filho `Stacked` contra a base real do codebase, fail-closed
   para mismerge, reconcilia filhos) e todo `CLOSED` sem merge por
   `recordPRClosed(ctx, run, status)` (filhos vão a `needs_input` com
   `stack.parent_closed`). `finishDeliverySuccess` também reconcilia e recusa
   conclusão com `StackMismerged`.
6. **Propagação assíncrona**: o daemon executa `EnqueueStackPropagations` a cada
   ciclo, na ordem: retry de retarget → `SyncBranch` merge sem force-push quando
   a base do pai andou (filho `paused` pós-implementação) → conclusão de
   `StackSyncPending` já atual (`CompleteStackPropagation`) → resume automático
   no modo `auto`. O retarget persiste `StackRetargetBase` antes de chamar
   `gh pr edit --base`, é idempotente (não repete se a base já é a alvo) e
   sobrevive a falhas.
7. **Transição de delivery pós-sync**: `updateDeliveryAfterStackSync` volta a
   `manual_review` (manual), `pr_review` limpando auto-merge armado
   (delegated) ou `waiting_ci` + `StackResumePending` quando desempilhado
   (auto). O sync não empilhado mantém `waiting_ci` como na ADR 047.
8. **Conflitos de propagação** viram `needs_input` com
   `BaseSync.Status=conflict`, `BranchSync.Status=conflict`, reset para o head
   anterior sem push parcial e eventos `branch.sync.conflict`/`base.conflict`;
   o sweep não reenfileira para o mesmo alvo até decisão humana.

## Riscos e alternativas descartadas

- **Squash do pai**: o merge `--no-ff` da branch do pai no filho pode conflitar
  pelo histórico reescrito; o fluxo cai em conflito e não faz rebase nem
  force-push. O retarget idempotente cobre o GitHub já ter movido o PR filho ao
  apagar a branch do pai.
- **Merge errado do filho na base do pai**: validado em todo registro de merge
  de run `Stacked`; divergência/não confirmável leva a `needs_input` sem
  `MarkDone` e sem propagar retarget.
- **Rejeitados**: rebase/force-push automático, branch de integração para dois
  ou mais pais, pilha cross-source/codebase, override por tarefa,
  desempilhamento após perda de aprovação e tabela nova de estado (o estado
  fica no `run.json`).

## Atualizações

- [ADR 066](066-gate-por-par-de-commits-no-sync-de-pilha.md) complementa a
  propagação de pilha com gate por par de commits, preservação/reuso da
  resolução de conflito, retry limitado de falhas transitórias e evento de pulo
  único (`branch.sync.skipped`), mantendo a máquina de estados no `run.json`.
