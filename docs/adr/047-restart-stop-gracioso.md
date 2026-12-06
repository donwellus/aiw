# ADR 047 — Restart/stop gracioso do daemon

- Status: aceito
- Data: 2026-12-06

## Contexto

`aiw daemon stop` e `aiw daemon restart` interrompiam trabalho em andamento. O
caminho de stop enviava `SIGINT` e, no timeout, escalava para `SIGTERM`/`SIGKILL`,
matando o processo mesmo sem `--force`. O restart reutilizava um `restart.lock`,
sinalizava com `SIGINT` e não possuía `--force`; no timeout também não preservava
o daemon antigo. O loop do daemon encerrava ao drenar e o `defer` cancelava o
executor de controle, abortando operações `resume`/`refine`/`merge` em voo.

O único estado de pausa existente era `.aiw/PAUSE`, intencional e persistente.
Era preciso um estado de drain separado, reversível, observável e que não
confundisse parada graciosa com pausa do operador.

## Decisão

1. **Drain ≠ PAUSE.** Novo estado em `.aiw/control/draining.json`
   (`internal/draining`), com `request_id`, `pid` do daemon alvo,
   `requester_pid`, timestamps e motivo. O drain nunca cria, remove ou lê
   `.aiw/PAUSE`; um `.aiw/PAUSE` pré-existente é preservado.
2. **Arquivo + polling, não sinal dedicado.** O daemon observa o arquivo a cada
   `--drain-poll` (default `1s`). `SIGINT` continua sendo o drain one-shot
   irreversível de `work`/Ctrl+C; `SIGTERM` passa a significar cancelamento
   imediato e é usado por `--force`.
3. **Reversibilidade.** O caminho gracioso não fecha o canal one-shot
   `Options.Drain`; `pipeline.Options.DrainFile` consulta
   `draining.Active(dataDir)` na fronteira de estágio. Se o arquivo for removido
   (timeout sem `--force`), o pool é despausado e o daemon retoma coleta e claim
   sem reiniciar o processo. Apenas jobs submetidos pelo daemon recebem
   `DrainFile: true`, evitando que resíduos afetem `aiw work` ou operações
   manuais.
4. **Fronteira de estágio + operações em voo.** `Pool.Active()` e
   `Executor.Active()` permitem aguardar runs e operações `running` até
   concluírem. Operações `queued` permanecem na fila para o próximo daemon/ciclo;
   o executor não faz `ClaimNext` enquanto `draining.Active`.
5. **Timeout sem `--force` não derruba.** Stop/restart removem o estado de
   drain, preservam `daemon.json`/processo e retornam erro claro citando o
   timeout. A corrida “processo saiu logo após o timeout” é tratada como sucesso.
6. **`--force` é bypass do drain.** Encerra com `SIGTERM`, carência curta e
   `SIGKILL`; limpa drain e `daemon.json`. No restart, o novo processo sobe
   normalmente. `restart --force` deixa de propagar `--force` de deduplicação ao
   novo daemon: a semântica antiga (`daemonstart.Options.Force`) não é herdada.
7. **Lock compartilhado.** `drain.lock` (`internal/draining`) serializa stop e
   restart; pedidos concorrentes falham com “já existe stop/restart em
   andamento”, sem estado corrompido. O antigo `restart.lock` deixa de existir.
8. **Reconciliação de resíduos.** O daemon remove drain cujo PID não é o seu no
   boot (`draining.Reconcile`); `daemonstart.Start` limpa resíduos quando não há
   daemon ativo; o restart limpa o drain antes de subir o novo processo.
9. **Auditoria.** `internal/daemonevents` grava
   `.aiw/control/daemon-events.jsonl` e, quando configurada, envia à telemetria
   os eventos `daemon.started`, `daemon.draining`, `daemon.drain_timeout` e
   `daemon.stopped`. O contrato do MCP `events` (eventos de run) não muda;
   `daemon_status` expõe `draining`.

## Consequências

- `aiw daemon stop`/`restart` aguardam a fronteira de estágio e as operações de
  controle `running`; runs pausadas permanecem resumíveis (`status=paused`).
- Um timeout de drain é agora um erro recuperável: o daemon continua vivo e
  volta a operar. Estágios longos ainda limitam a parada; o operador pode usar
  `--force` ou aumentar `--timeout`.
- `restart --force` mudou de significado (antes dedup). Quem precisar de
  deduplicação deve usar `daemon start --force` ou o flag correspondente no
  ciclo.
- Stop e restart concorrentes passam a falhar rapidamente com erro explícito, em
  vez de disputar sinais.
- Pacotes afetados: `internal/draining` e `internal/daemonevents` (novos);
  `internal/daemonstop`, `internal/daemonrestart`, `internal/daemonstart`,
  `internal/control`, `internal/runner`, `internal/pipeline`, `internal/cli` e
  `internal/mcpserver` (ajustados).
