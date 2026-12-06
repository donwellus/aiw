# 045 — Restart do daemon aplica a config atual

## Contexto

O restart supervisionado reconstruía o processo a partir dos argumentos da subida
anterior (`info.Args`). Alterar `defaults.workers`, `defaults.interval` ou a
source no config e chamar `aiw daemon restart` mantinha as flags antigas,
mascarando a configuração. O `daemon start` já montava esses argumentos com uma
lógica de precedência própria; o restart não a reutilizava.

## Decisão

1. Centralizar a resolução em `internal/daemonstart`:
   - `ResolveOptions(cfg, overrides)` aplica `override > config > default` e
     valida workers, interval, source, engine, budget e max-tasks.
   - `BuildArgs(cfg, resolved)` monta os argumentos do processo `daemon`.
   - `buildSpec` (start) e o restart passam a usar o mesmo builder.
2. Adicionar `defaults.interval` com default `1m`, retrocompatível com o valor
   atual do CLI, permitindo que o intervalo venha do config.
3. O restart preserva apenas as flags não gerenciadas do processo antigo
   (`--repo`, `--auto`, `--no-write-back`, `--status-addr`, `--webhook-addr`,
   `--drain-timeout`, `--pause-poll` e flags desconhecidas) e reconstrói o
   prefixo `--root`/`--config`/`daemon`.
4. `--engine` é exceção à precedência: só é emitido quando há override
   explícito. Sem override, o pipeline continua resolvendo `defaults.engine` e
   `stages.<stage>.engine`.
5. Validar tudo antes do `SIGINT`: override inválido grava `State` `failed` e
   libera o lock sem sinalizar o daemon.
6. Auditar `old_args`, `new_args` e `workers` efetivos no `State`
   (`latest.json`), em `.aiw/control/restarts/<id>.log` e na saída do CLI/MCP.

## Consequências

- `aiw daemon restart` e `aiw_daemon_restart` aplicam a config atual por padrão e
  aceitam overrides pontuais.
- Start e restart compartilham validação e formatação de flags, evitando nova
  divergência.
- O default da flag `--interval` do `daemon start` passa a ser `0` ("default do
  config"); sem config o valor efetivo continua `1m`.
- Webhook/status/drenagem herdados não regridem no restart.
- O restart pode descartar `--force`/`--max-tasks` antigos, pois essas flags não
  têm chave de config; para mantê-las é necessário override explícito.
