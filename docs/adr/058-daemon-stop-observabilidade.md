# ADR 058 — Observabilidade do `aiw daemon stop`

- Status: aceito
- Data: 2026-12-08

## Contexto

`aiw daemon stop` podia aguardar até `--timeout` (default `5m`) imprimindo apenas
a linha final. O operador não via quais runs estavam ativas, em que estágio
cada uma estava nem o que o drain aguardava, dificultando decidir entre esperar,
aumentar o timeout ou usar `--force`. Os dados já existiam localmente em
`.aiw/state/tasks` e `.aiw/runs/<id>/run.json`.

## Decisão

1. **Leitura local.** O snapshot é coletado de `state.Open` +
   `pipeline.LoadRun`, sem depender do endpoint HTTP `/status`. A coleta ocorre
   somente com daemon vivo, após validar root/adquirir `drain.lock` e antes de
   `--force`/`draining.Write`.
2. **Definição de run ativa.** Registros com `RunID` e status não terminal
   (`control.IsTerminalStatus` falso) entram em `active_runs`, inclusive
   `queued` com `RunID` e `paused`. `queued` sem `RunID` entra em
   `queued_tasks`. Runs são deduplicadas por `RunID` mantendo o `UpdatedAt`
   mais recente e a ordem da primeira ocorrência.
3. **Contrato estável.** `ActiveRun`, `QueuedTask` e `StageTransition` são
   expostos em `Result` com arrays sempre inicializados (`[]`, nunca `null`).
   `--json` emite o próprio `Result` como objeto único, inclusive antes do erro
   de timeout. O MCP `daemon_stop` propaga o mesmo contrato sem argumentos novos.
4. **Observer por callback.** `Options.OnEvent` recebe eventos `snapshot`,
   `transition` e `heartbeat` de forma síncrona. O observer roda em paralelo ao
   `waitExit` gracioso com `ObserveInterval` injetável e é encerrado com join
   antes de `Stop` retornar; sem `OnEvent` ele continua ativo para acumular
   `Transitions`. `--force` emite somente o snapshot.
5. **Tolerância a falhas.** Erros de `run.json` ausente, parcial ou inválido
   são silenciosos e mantêm os dados do store; nunca alteram `Result.Warning`
   nem a semântica de drain/timeout/limpeza.
6. **Apresentação.** No modo humano há cabeçalho, tabela
   `TAREFA RUN ESTÁGIO STATUS ELAPSED DELIVERY`, `nenhuma run ativa` quando
   vazio, transições `run <id>: <from> -> <to>` e heartbeat apenas em TTY
   (~15s), sem `\r`/ANSI. `--quiet` emite só a linha final.

## Consequências

- O stop continua idempotente e com a mesma semântica de drain, boundary de
  estágio, `--force`, timeout e limpeza de estado; a mudança é observacional.
- `run.json` parcial/ilegível aparece com campos desconhecidos (`-`/vazios) em
  vez de derrubar o comando.
- Transições perdidas entre polls e runs iniciadas após o snapshot não são
  detectadas (best-effort).
- Pacotes afetados: `internal/daemonstop` (snapshot/observer), `internal/cli`
  (renderer/flags), `internal/mcpserver` (descrição), `README.md` e
  `docs/coordinator.md`.
