# ADR 047 — Robustez do resume/entrega: freshness de CI, head externo, worktree ausente e base pós-implementação

- Status: aceito
- Data: 2026-12-06

> Nota: `045` está duplicado no diretório e `046-ci-log-readonly.md` já existe,
> por isso este ADR usa `047`.

## Contexto

A entrega assíncrona (`Resume`/`deliver`/`MergePR`) assumia que o estado do PR,
do CI e do worktree não mudava fora do controle do AIW. Casos reais mostraram
quatro fragilidades:

- o `Resume` relia o mesmo resultado de CI antigo, sem refresh;
- `fixedHead` travava quando `update-branch`/push externo mudava o head;
- worktree ausente (removido por `gh pr merge --delete-branch`) falhava em
  `os.Stat` mesmo com o PR já `MERGED`;
- o sync de base só rodava em estágios pré-implementação; em `deliver` o merge
  local da base nunca era empurrado, então o CI não refletia a base.

## Decisão

### 1. Freshness determinística por SHA realmente testado

Cada `prCheck` passa a carregar `head_sha`, `started_at` e `completed_at`; o
adapter GitHub enriquece o `statusCheckRollup` com `check-runs`/`status` por
commit e resolve `baseRefOid`. A classificação usa o SHA do próprio check, nunca
igualdade com `merge_commit_sha`:

- `in_progress` quando o check não concluiu;
- `stale` quando o check foi produzido para outro head ou quando a base atual
  não é a base incorporada à branch (`run.BaseCommit`);
- `real_failure` para `FAILURE`/`STARTUP_FAILURE`;
- `transient` para `CANCELLED`/`TIMED_OUT`/`ACTION_REQUIRED`/`STALE`/`ERROR` e
  conclusões ambíguas;
- `fresh` para `SUCCESS`/`SKIPPED`/`NEUTRAL`.

A agregação é `stale > real_failure > transient > in_progress > fresh`. Base ou
head desconhecidos degradam de forma conservadora: nunca marcam `stale` apenas
por falta de informação.

### 2. Provider de CI injetável

Nova interface `CIProvider` (`Checks`, `Freshness`, `Rerun`, `Refresh`) com
implementação `githubCIProvider` (via `gh`/`git`) e fake determinístico para
testes (`Pipeline.CheckProvider`). `Pipeline.CI` continua sendo o provider de
log; os dois campos não colidem. A allowlist `delivery.ci_fix_checks`, a
proibição de `--admin` e a não alteração de workflows são preservadas.

### 3. `delivery.resume_policy`

Configuração `off|wait|rerun|refresh` (default `refresh`) aplicada apenas quando
a execução vem de `Resume`/`MergePR` (`Options.ResumeMode`). A entrega inicial
(`Run`) mantém o comportamento legado:

| Freshness      | off    | wait   | rerun                   | refresh                          |
|----------------|--------|--------|-------------------------|----------------------------------|
| fresh          | segue  | segue  | segue                   | segue                            |
| in_progress    | espera | espera | espera                  | espera                           |
| stale          | legado | legado | legado                  | refresh 1x/SHA; ainda stale pausa |
| transient      | legado | legado | rerun 1x/SHA; depois real | legado                         |
| real_failure   | ci_fix | ci_fix | ci_fix                  | ci_fix                           |

Rerun/refresh são idempotentes por SHA (`CIFix.LastRerunSHA`/
`LastRefreshSHA`) e falhas viram pausa auditada (`ErrDeliveryPending` +
`ci.refresh.failed`/`ci.refresh.exhausted`/`ci.head.sync_timeout`), nunca
`failed`.

### 4. Head externo sem `fixedHead`

`CIFix.LastHead` + `LastHeadSource` (`observed|pushed|external`) substituem o
`fixedHead` rígido. A cada leitura, `reconcileHead`:

- inicializa como `observed` (sem emitir `ci.head.external` na primeira
  leitura);
- trata diferença após push do AIW como lag de provider enquanto o novo head
  for ancestral do head empurrado;
- aceita head externo, emite `ci.head.external` (old/new) e reavalia o loop;
- limita a 5 heads distintos por ciclo e pausa com `ci.head.reconcile_limit`.

### 5. Worktree ausente + PR `MERGED`

No `Resume`, se `os.Stat(worktree)` falha, o PR é consultado sem depender do
worktree. Se `run.PRMerged` ou o PR está `MERGED`, a run conclui com
`run.succeeded` (`reason=worktree_missing_pr_merged`) e executa write-back
(respeitando `DisableWriteBack`). PR `OPEN`/`CLOSED` retorna erro claro, sem
tentar `gh pr merge` sem worktree.

### 6. Sync de base pós-implementação refletido no PR/CI

`syncBaseIfNeeded` passa a sincronizar também em `implement/test/review/deliver`
quando `SyncBase` está ativo. Worktree sujo registra
`base.sync.skipped reason=dirty_worktree` e não falha o resume; em `deliver`,
após o commit, `ensureBaseInBranch` garante a base na branch e reflete no PR:

- push real quando a branch tem commit local à frente do remoto;
- fallback `gh pr update-branch` (sem `--rebase`/`--admin`/force) quando não é
  possível empurrar;
- espera dependente da estratégia (push exige convergir para o HEAD local;
  update-branch exige head novo + check do novo SHA);
- early-return quando `run.PRURL == ""` (o `createPR` faz o push);
- idempotência 1x/SHA; falhas viram pausa auditada.

### 7. Compatibilidade da auditoria

Eventos novos (`ci.freshness`, `ci.refresh`, `ci.refresh.skipped`, `ci.rerun`,
`ci.rerun.skipped`, `ci.head.*`) usam apenas chaves genéricas (`provider`,
`provider_run_id`, `provider_job_id` condicional). `ci.fix.blocked` mantém as
chaves legadas `gh_run_id`/`gh_job_id` durante a janela de compatibilidade; a
remoção fica para uma release futura. `ciAudit` mantém os aliases legados
`GHRunID`/`GHJobID`.

## Consequências

- O resume não fica preso a um head antigo nem relê CI obsoleto.
- PRs mergeados concluem mesmo sem worktree, preservando o write-back.
- Base pós-implementação aparece no PR e gera novo evento de CI.
- A indisponibilidade de `gh api` degrada para classificação conservadora.
- Testes cobrem freshness, matriz de políticas, idempotência 1x/SHA, auditoria
  provider-agnostic, head externo, worktree ausente e sync/push de base.
