# ADR 059 — Fila de controle no `aiw status` e no MCP

- Status: aceito
- Data: 2026-12-09

## Contexto

`aiw status` sem argumento monta a tabela a partir de `state.LatestByID` +
`pipeline.LoadRun`, e a célula `STATUS` mostrava apenas o status da run. A fila
de controle já existia em `.aiw/control/operations` e podia conter `resume`,
`merge`, `refine`, `sync_branch`, `rerun`, `resume_all` e `delivery_poll`, mas
uma task `failed` ou `waiting_network` com operação enfileirada não revelava
isso. O operador só descobria por `aiw_operations`, `aiw_status.control_operations`
ou `aiw_situation.operations`.

A ordenação canônica da fila já existia em `internal/control/snapshot.go`
(`queuedOperations`): filtra `StatusQueued` e ordena por `RequestedAt` asc com
desempate por `ID`. `OperationStore.List(0)` lista a fila completa, mas em ordem
descendente, obrigando cada consumidor a refiltrar e reordenar.

## Decisão

1. **Fonte única em `internal/control`.** `QueuedByRun(store)` reutiliza
   `queuedOperations` e devolve, por `run_id`, a primeira operação `queued` na
   ordem canônica, com `Position` global 1-based, `Action` e `OperationID`.
   Operações `running`/terminais não entram; operações com `RunID` vazio
   consomem posição mas não entram no mapa; store nulo ou erro degrada para mapa
   vazio. Nenhuma mudança em scheduler, `ClaimNext`, prioridade, leases ou na
   ordem real da fila.
2. **CLI apenas visual.** `showActive` abre a store de forma best-effort (depois
   do early return de lista vazia) e anota `statusRow` com
   `ControlQueued*`. A célula `STATUS` é renderizada por `statusCellValue`,
   concatenando `¹`–`⁹` (posições 1–9) ou `*` (≥10 ou posição inválida) sem
   sobrescrever `row.Status`. A legenda
   `¹²³ = posição na fila de controle; * = enfileirada (posição indisponível)`
   é impressa somente quando alguma linha recebeu sufixo. `aiw status <run-id>`
   permanece inalterado.
3. **MCP aditivo.** `aiw_status.active` usa um tipo local que embute
   `report.Task` e adiciona `control_queued_position`, `control_queued_action` e
   `control_queued_operation_id`; `situationTask` recebe os mesmos campos. As
   posições usam a fila completa (`List(0)`), sem o limite de 20 de
   `control_operations`/`situationOperations`, e expõem o inteiro real (≥10),
   não `*`. Sem operação, os campos são omitidos via `omitempty`.
   `report.Task`/`report.Build` não carregam dados de controle.

## Consequências

- A leitura é observacional e retrocompatível: consumidores antigos do MCP
  ignoram as chaves novas e a tabela mantém a semântica do status.
- A posição é global e pode começar em `²` ou ter lacunas quando há operações de
  runs fora da tabela ou sem run; isso espelha a fila real e está documentado no
  README.
- O custo adicional é uma leitura de diretório por chamada; falhas são
  silenciosas e não alteram o contrato de erro de `aiw status` nem das tools.
- Pacotes afetados: `internal/control`, `internal/cli`, `internal/mcpserver`,
  `README.md` e `docs/coordinator.md`.
