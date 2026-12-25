# ADR 066 — Gate por par de commits, reuso de resolução e retry limitado no sync de pilha

- Status: aceito
- Data: 2026-12-24
- Atualiza: [ADR 060](060-dependencias-start-after-empilhamento.md)

## Contexto

A propagação de commits do pai para runs empilhadas (`sync_branch` com
`stack:true`) resolvia conflitos pelo engine, rodava testes e, em falha,
resetava o worktree para o head anterior descartando a resolução já paga. O
sweep `EnqueueStackPropagations` não reconhecia falha de teste para o mesmo par
de commits e voltava a enfileirar o sync a cada ciclo, repetindo
`branch.sync.start` → engine → testes → `branch.sync.failed` sem limite e sem
ação esperada visível. A ADR 060 definiu a máquina de estados no `run.json`,
mas não cobria esse retry nem a preservação da resolução.

## Decisão

1. **Estado durável no `BranchSyncState` (`run.json`)**: campos `omitempty`
   para `Stage`, `FailureKind` (`test`, `transient`, `permanent`, `conflict`),
   `Attempts`, `NextRetryAt`, `ExpectedAction`, `SkipNotified`,
   `ManualRetryRequested` e metadados `Resolution*`. `run.json` antigo continua
   compatível e o registro sobrevive a restart do daemon.
2. **Gate por par de commits**: o sweep só enfileira sync automático quando não
   há falha registrada para o mesmo `(from_head, to_commit)` — head atual da run
   e alvo atual da base. Falha de teste/permanente ou transitória esgotada
   bloqueia até commit novo na base ou na branch da run; `sync_branch`
   explícito e `resume` ignoram o gate. Em falha de teste, a run permanece
   `paused` com `BranchSync.Status=failed`, `Stage=tests`, `LastError` e
   `ExpectedAction` (não vira `needs_input`). Conflito não resolvido continua
   `needs_input`/`base_sync=conflict`, sem reenfileirar para o mesmo alvo.
3. **Evento único de pulo**: quando o sweep bloqueia por falha terminal, emite
   `branch.sync.skipped` uma única vez por par, deduplicado pelo flag persistido
   `SkipNotified`; novo par libera nova emissão em caso de nova falha.
4. **Resolução preservada e reutilizada**: após merge/resolução com falha de
   teste, push ou pins, o commit de merge é gravado em
   `refs/aiw/stack-sync/<runID>/resolution` antes do `ResetHard` e os metadados
   do par ficam no `run.json`. Em nova tentativa com o mesmo par e estratégia
   `merge`, o commit é validado (existe, pai 1 = `from_head`, `to_commit`
   ancestral, árvore diferente) e reaplicado por reset, pulando merge/engine e
   indo direto aos testes (`branch.sync.resolution_reused`). Par/estratégia
   divergente descarta a ref e os metadados; validação/reaplicação inválida
   falha fechado em `Stage=resolution` sem engine e sem push.
5. **Retry de falhas transitórias**: fetch, rev-parse, push e verificação de
   pins classificam erro de rede via `netcheck` e reutilizam `network.*`
   (`max_retries`, `initial_backoff`, `max_backoff`, `jitter`) sem chave nova
   de config. Antes do limite, `Attempts` incrementa e `NextRetryAt` agenda a
   próxima tentativa (o sweep respeita o horário); ao esgotar, para de
   enfileirar mantendo a run `paused` com motivo/ação. Sucesso ou mudança de
   par zeram contador/backoff.
6. **Sem push parcial**: todo caminho de falha (teste, resolução inválida,
   push, rede, conflito) faz reset para o head anterior antes de retornar; só
   tentativa com testes verdes chega ao push.
7. **Observabilidade retrocompatível**: `situation` expõe `branch_sync` (e
   `branch_sync_action`) nas tarefas pausadas e ajusta `reason` com
   estágio/erro/ação quando há falha de sync; `run_show` mantém `run`/`events`
   e adiciona `branch_sync`/`branch_sync_action`; `report.Task` propaga os
   campos. Eventos existentes (`branch.sync.start`, `branch.sync.failed`,
   `branch.sync.conflict`, `branch.synced`) preservam seus campos.
8. **Pedido explícito**: `sync_branch` manual envia `automatic=false` e não
   passa pelo gate; `resume` de run empilhada `paused` com falha de sync executa
   uma tentativa explícita reaproveitando a resolução. `ManualRetryRequested`
   persistido permite que o sweep libere um pedido explícito pendente.

## Riscos e alternativas descartadas

- **Patch/artefato textual**: descartado porque não cobre binários,
  submódulos/gitlinks e metadados de merge; o commit preservado em ref git
  mantém o objeto alcançável contra `git gc`.
- **Reutilizar `waiting_network`/`NetworkState` no sync**: mudaria o status e o
  conjunto de runs do coordinator; o sync mantém `paused` com `NextRetryAt` no
  próprio `BranchSyncState`.
- **Deduplicar pulo só em memória ou lendo eventos**: não sobrevive a restart;
  o flag persistido garante emissão única por par.
- **Tabela/estado externo**: mantida a decisão da ADR 060 de guardar o estado
  durável no `run.json`.
