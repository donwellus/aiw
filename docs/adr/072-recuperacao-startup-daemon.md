# ADR 072 — Recuperação automática de órfãos no startup/ciclo do daemon

## Contexto

Quando o daemon morre no meio de uma operação de controle (por exemplo, a run
#262 em `deliver`/`waiting_ci` com operação `resume` `running` e lease/claim de
PID morto), o estado em disco fica inconsistente:

- operações `queued`/`running` em `.aiw/control/operations/` sem executor vivo;
- leases por run em `.aiw/control/locks/runs/` com PID inexistente/zumbi ou
  expirados;
- claims de tarefa em `.aiw/state/claims/` com PID morto que bloqueiam o
  reprocessamento até o TTL (default 2h);
- run em `running` e/ou `delivery.status` ativo (`waiting_ci`, `fixing`,
  `resolving_conflict`, `remediating`, `merging`, etc.).

A recuperação existente (`RecoverOrphanActiveDeliveryStates`) só olhava runs
`paused` em estados ativos de trabalho, não liberava claim por PID morto antes do
TTL, não cobria `delivery.merge: auto` e não retomava automaticamente a run
recuperada; a documentação exigia intervenção manual.

## Decisão

1. Introduzir um fluxo único em `internal/control`
   (`RecoverOrphanState`) executado no startup do daemon (incluindo `--once` e
   restart) e no ciclo principal periódico, em todos os modos de
   `delivery.merge`. O tick de delivery mantém o contrato: recupera órfãos em
   `manual`/`delegated` e em `auto` faz somente reconciliação de PR `MERGED`.
2. Considerar órfão o recurso cujo PID de metadata está comprovadamente morto
   (`process.Alive` falso, inclusive zumbi) ou cujo lease/claim venceu o TTL
   existente. Sem PID confiável, vale só o TTL. Recurso com PID/lease vivo
   dentro do TTL nunca é tocado. A limpeza/recheck é feita sob lease/lock de
   takeover; `FailOrphanOperation` não remove lease alheio vivo.
3. Falhar operações órfãs com `status=failed`, resultado
   `{interrupted:true, orphan:true, reason}` e motivo auditável; liberar leases e
   claims órfãos; normalizar run `running` para `paused` e delivery ativo
   interrompido para `awaiting_review` com `worktree_in_use=false`, preservando
   worktree/diff/artefatos/`PendingDecision`/`Processed`/`ExternalReview.Rounds`
   e sem chamar engine. Reconciliar `TaskRecord` `running`/`pr_open` para
   `paused`.
4. Após normalizar, enfileirar a retomada adequada via `EnqueueIfIdle` com
   revalidação sob lease:
   - `manual`/`delegated` com `poll_interval > 0` e elegível: `delivery_poll`;
   - reconciliação (`delivery_poll` + `reconcile=merged_pr`) para PR já
     `MERGED`/`PRMerged` ou quando só a reconciliação é elegível;
   - `auto` com estado ativo/interrompido ainda não conhecido como mergeado:
     `resume` (fluxo síncrono normal, preservando remediação de CI #237);
   - demais casos (sem delivery ativo, local/`none`, `poll_interval: 0`):
     `resume` genérico.
5. Gates (pausa global, drain, marcador `PAUSE`, `aiw:hold` em labels/fonte,
   dependências pendentes, `needs_input`, terminais, `waiting_network`) bloqueiam
   o enfileiramento/reconciliação, mas não impedem a limpeza/normalização de
   consistência.
6. Eventos estáveis e emitidos apenas na transição efetiva:
   `run.recovered`, `delivery.recovery.interrupted`,
   `control.operation.recovered`, `control.claim.recovered`,
   `control.lease.recovered`. Idempotência garantida por transições reais,
   `EnqueueIfIdle` e checagem de operação/lease/claim vivos.

## Consequências

Positivas:

- Run presa após crash do daemon volta a ser retomada/verificada sem `aiw_resume`
  ou `aiw release` manual, resolvendo #262 e cenários equivalentes.
- Processo/lease/claim vivos nunca são roubados; limpeza é auditável por
  operação/evento.
- `auto` continua sem passagem periódica de review/CI e sem auto-merge de PR
  `OPEN` no tick, mas recupera estado órfão no startup/ciclo.
- Recuperação não apaga trabalho local, não chama engine e é idempotente.

Negativas e limites:

- Detecção depende de `process.Alive`/TTL; PID reutilizado ou metadata ausente
  pode exigir o TTL (rechecks reduzem o risco).
- `auto` pode executar um `resume` síncrono pesado após recuperação de estado
  ativo (necessário para consultar PR/CI e remediar CI); para PR já conhecido
  como mergeado usa reconciliação leve.
- Ainda é necessário manter OpenCode e o daemon vivos; a recuperação cobre morte
  do processo anterior, não falhas de host/rede além do fluxo normal.

## Alternativas rejeitadas

- **Só recuperar quando `aiw_resume`/`aiw release` for chamado:** mantém a
  limitação atual e deixa runs presas por até o TTL/crash.
- **Resetar/limpar worktree na recuperação:** perderia trabalho local; contraria
  ADR 064.
- **Recuperar em `auto` dentro do tick de delivery:** quebraria o contrato de
  #243 (tick apenas reconcilia PR `MERGED`, sem passagem periódica/auto-merge de
  `OPEN`).
- **Enfileirar só `delivery_poll` em todos os modos:** em `auto` não há passagem
  periódica e a remediação de CI não rodaria.
- **Criar subsistema paralelo de recuperação:** duplicaria `EnqueueIfIdle`,
  locks, reconciliação e gates já testados.
