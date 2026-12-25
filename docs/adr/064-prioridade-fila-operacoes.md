# ADR 064 — Prioridade explícita na fila de operações

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADRs 022 (controle assíncrono), 045
  (`045-executor-controle-concorrente.md`) e 059
  (`059-status-fila-controle.md`)

## Contexto

A fila de operações de controle era estritamente FIFO por `RequestedAt`, com
desempate por `ID` (ADR 059). Uma operação urgente — por exemplo, um `rerun`
ou `resume` de uma issue específica — só poderia ser executada antes se as
operações à frente fossem canceladas ou se o operador aguardasse a fila.

A premissa registrada no ADR 059 de que a fila era FIFO sem prioridade fica
superada por este ADR: a ordem observada e a ordem de claim passam a seguir a
ordem canônica com prioridade.

## Decisão

1. **Prioridade no próprio arquivo da operação.**
   `Operation.Priority int` (`json:"priority,omitempty"`), default `0`; maior
   valor é atendido primeiro. `OperationStore.write` já grava o JSON completo
   de forma atômica, então não há formato novo. `RetainedOperation` também
   expõe `priority` (`omitempty`).
2. **Ordenação canônica centralizada.**
   Um único comparador em `internal/control/ordering.go` ordena por
   `Priority` desc, `RequestedAt` asc, `ID` asc. Ele é usado por `ClaimNext`,
   `queuedOperations`/`BuildControlSnapshot` e `QueuedByRun` (e, portanto,
   por `aiw_status`/`aiw_situation`). `OperationStore.List` continua sendo o
   histórico mais recente primeiro (`RequestedAt` desc, `ID` desc) para
   `aiw_operations` e `aiw_situation.operations`. Empates preservam o FIFO
   anterior; operações sem `RunID` continuam consumindo posição global 1-based;
   `ClaimNext` mantém um claim/lease por run.
3. **Promoção de operação `queued`.**
   `OperationStore.SetPriority(operationID, priority)` aceita qualquer inteiro
   (inclusive `0` e negativos), valida `operation_id`, aceita somente status
   `queued`, preserva `RequestedAt` e demais campos, grava atomicamente e é
   serializado com `ClaimNext`/`Cancel` pelo marker `.claim` por operação.
   Não usa o lease da run, permitindo promover uma operação `queued` mesmo
   enquanto outra operação da mesma run está `running`. Em conflito com um
   claim/cancelamento em andamento, retorna erro claro de transição sem
   corromper nem remover marcador de terceiros.
4. **MCP.**
   - Tool `operation_priority` (exposta como `aiw_operation_priority`) com
     `{operation_id, priority}` obrigatórios, anotada como escrita
     (`readOnlyHint: false`), sem `confirm=true` e sem exigir daemon ativo.
     Retorna a operação atualizada persistida; rejeições viram `toolError`.
   - `aiw_resume` aceita `priority` inteiro opcional com `run_id` (default `0`).
     Com `all=true`, a prioridade é ignorada para o pai e não é propagada às
     filhas: `resumeAllChildArgs` continua copiando apenas `auto`/`budget_usd` e
     as filhas ficam com prioridade `0`.
   - O coordinator recebe `aiw_operation_priority` como `allow` direto;
     `CoordinatorVersion` sobe de `16` para `17` e o catálogo de escrita de 44
     para 45 tools.
5. **Observabilidade.**
   `aiw_operations` e `aiw_operation_show` serializam `Operation.Priority`
   (`0` omitido). `aiw_status` e `aiw_situation` recalculam
   `control_queued_position` pela ordem canônica, expõem
   `control_queued_priority` (`omitempty`) nos itens por task e incluem
   `priority` (`omitempty`) em `control_operations`. O limite de exibição de 20
   não trunca a numeração global, calculada sobre a fila completa.
6. **Documentação.** `README.md` e `docs/coordinator.md` descrevem a regra,
   exemplos de promoção e limites.

## Exemplos

```text
aiw_resume {run_id: "run-urgente", priority: 10}
aiw_operation_priority {operation_id: "op-...", priority: 20}
aiw_operation_show {operation_id: "op-..."}
→ status: queued
→ priority: 20
```

## Limites

- Não há preempção de operação `running`: só operações `queued` podem ser
  promovidas e reordenadas; a promoção afeta o próximo `ClaimNext`.
- Não há política de justiça/starvation: prioridades altas contínuas podem
  adiar indefinidamente as demais.
- Prioridades negativas ficam abaixo do default `0`.
- `resume` com `all=true` não propaga prioridade às filhas.
- Uma promoção concorrente com um claim/cancelamento em andamento pode ser
  rejeitada com erro de transição e exigir nova tentativa; `Cancel` que chega
  durante a promoção pode gravar `.cancel` sem alterar o JSON, e o próximo
  claim/executor observa o cancelamento.
- Não existe prioridade por issue, run, config ou label; a prioridade é por
  operação de controle.

## Consequências

- É possível promover `rerun`/`resume` sem cancelar ou reenfileirar operações,
  preservando `RequestedAt`, auditoria e o FIFO em empates.
- Payloads existentes permanecem compatíveis: prioridade `0` e
  `control_queued_priority` ausente são omitidos.
- A posição exibida em `aiw status`/MCP passa a refletir a ordem real de claim
  (prioridade desc, `RequestedAt` asc, `ID` asc).
