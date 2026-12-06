# ADR 047 — Sincronizar branch da run com a main após implementação

- Status: aceito
- Data: 2026-12-06

## Contexto

O `base_sync` automático só roda em estágios pré-implementação
(`IsPreImplementationStage`). Em `implement`/`test`/`review`/`deliver` ele é
ignorado, então uma run pausada em `deliver` pode ficar com a branch atrás de
`origin/main`. O coordinator não tinha ferramenta segura para atualizar essa
branch.

Além disso, `awaitAndMergePR` usa `run.CIFix.LastHead` como `fixedHead`. Quando
`fixedHead` está preenchido e o PR não está `MERGED`, o loop só avança quando
`status.HeadRefOid == fixedHead`. Um push manual que não atualize o estado trava
o loop até o timeout.

## Decisão

1. **Ferramenta MCP de escrita `aiw_sync_branch`** (ação
   `control.ActionSyncBranch`). Ela valida `confirm=true`, daemon ativo, root
   canônico, `strategy`/`force` e ausência de operação `sync_branch` ativa para
   a run; enfileira a operação e devolve
   `{"operation": {"id": "op-..."}, "daemon": {...}}`. O coordinator acompanha
   por `aiw_operation_show` usando `operation.id`.
2. **Operação assíncrona no daemon.** `Executor.runSyncBranch` valida a run,
   adquire o claim por run (`state.Store.ClaimByKey`, como `runner.Resume`) e
   chama `pipeline.SyncBranch`. O lease do `OperationStore` serializa operações
   de controle por run; o claim bloqueia `resume`/recovery concorrentes.
3. **Pipeline concentra a lógica em `internal/pipeline/branch_sync.go`.** A
   ordem é rígida e fail-closed:
   - carregar a run e revalidar strategy/force;
   - detectar `already_merged` **antes** do gate de pausa (`run.PRMerged`,
     `Delivery.Status=="merged"` ou PR GitHub `MERGED`); falha do `gh` com PR
     GitHub falha fechado;
   - exigir `run.Status=="paused"` (exceto `already_merged`);
   - exigir worktree existente e limpo;
   - emitir `branch.sync.start`, fazer `fetch` obrigatório de
     `origin/<default>` (sem fallback local) e resolver `baseCommit`;
   - se a base já é ancestral, retornar `already_current` sem merge/push;
   - `merge --no-ff` (default) ou `rebase` (só com `force=true`), com
     auto-resolução de conflito opcional apenas no merge;
   - rodar testes após o merge/rebase e **antes** do push; qualquer falha
     reseta a branch local para `oldHead` e não faz push;
   - push normal (`merge`) ou `--force-with-lease` (`rebase`); depois do push,
     gravar `run.json` uma única vez.
4. **Atualização atômica de `fixedHead`.** A gravação pós-push define
   `run.BaseCommit`, `CIFix.LastHead = newHead`,
   `CIFix.LastHeadSource="branch_sync"`, limpa `LastError`/`BlockersPath` e
   remove `ci-blockers.md`. Assim, `staleHead` deixa de bloquear o loop
   `awaitAndMergePR` quando o PR aponta para o novo head.
5. **Estado dedicado `branch_sync`.** `RunState.BranchSync` (`BranchSyncState`)
   é distinto do `base_sync` pré-implementação e registra status, estratégia,
   base, heads, commits, conflitos e erro. É visível em `aiw_run_show`.
6. **Delivery coerente com o tipo.** Em runs pré-delivery o `Delivery` não é
   alterado. Em PR (`pull_request`) vai para `waiting_ci`; em entrega local vai
   para `manual_review` e limpa `ReviewMain`/`ReviewDiffHash` (o diff mudou).
   O provider é sempre `p.sourceDriver(run)` ou o já persistido, sem
   placeholder.
7. **Eventos auditáveis.** `branch.sync.start`, `branch.synced`,
   `branch.sync.noop`, `branch.sync.already_merged`, `branch.sync.conflict` e
   `branch.sync.failed` são gravados em `events.jsonl`, com head antigo/novo,
   base, commits, conflitos e motivo.
8. **Budget por operação.** `budget_usd` da operação é repassado a
   `resolveConflictWithEngine`; `0` significa sem limite.

## Estratégias

- `merge` (default): `git merge --no-ff --no-edit origin/<base>`; pode usar a
  resolução automática de conflito existente; conflito em `intake.md`,
  `spec.md` ou `plan.md` sempre falha fechado.
- `rebase`: exige `force=true`, usa `git rebase` e push
  `--force-with-lease`; não usa resolução automática nesta iteração. Conflito
  aborta o rebase, reseta e persiste `conflict`.

## Alternativas descartadas

- **Executar git direto no MCP:** quebraria o padrão assíncrono de
  `resume`/`merge`, sem lease, cancelamento ou observabilidade em
  `operation_show`.
- **Reutilizar o `base_sync` pré-implementação:** ele tem fallback silencioso
  para a base local e não atualiza `CIFix.LastHead`, mantendo o stall de
  `fixedHead`.
- **Auto-merge ou resume após o sync:** mistura responsabilidades; `aiw_merge`
  e `aiw_resume` permanecem passos explícitos.
- **Force-push por padrão:** reescreveria branch publicada sem intenção; force
  só é aceito com `rebase` e via `--force-with-lease`.
- **Atualizar `run.json` antes do push:** deixaria estado “sincronizado” mesmo
  quando o remoto não recebeu o commit; o estado só é gravado após push
  bem-sucedido.

## Consequências

Positivas:

- O coordinator consegue atualizar a branch de uma run pausada sem shell/git.
- O estado (`BaseCommit`, `CIFix.LastHead`) acompanha o push e elimina o stall
  do caso de push manual.
- Conflito, worktree inválido, fetch/teste/push com erro e run não pausada
  falham fechado, sem push parcial nem estado “sincronizado” falso.

Negativas e riscos:

- O sync é mais lento porque roda os testes antes do push.
- Indisponibilidade de rede impede o sync até retry manual (sem fallback local).
- `rebase` reescreve a branch; mitigado por `force=true` explícito e
  `--force-with-lease`.
- A consulta `gh` para detectar `already_merged` pode falhar; nesse caso o sync
  falha fechado em vez de arriscar sincronizar um PR já mergeado.
