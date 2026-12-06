# ADR 048 — Resiliência de rede: `waiting_network` em vez de `failed`

- Status: aceito
- Data: 2026-12-06

## Contexto

Qualquer erro não tratado de um estágio virava falha permanente: `run.status =
failed`, `stage.status = failed`, `MarkFailed` no write-back e, no runner,
`TaskRecord.Status = failed`. Uma queda transitória de internet derrubava a run
mesmo preservando worktree e progresso.

O caso #23 falhou no estágio `architect` por `opencode ... exit status 1` e
`gh issue edit ... error connecting to api.github.com`. Esses erros são
transitórios: a run deveria esperar a conexão voltar em vez de falhar.

Antes deste ADR não havia classificação central de rede. A classificação local
de CI (`ErrCITransient`/`ErrCIPermanent`) misturava "CI ainda em progresso" com
falhas de rede e não era reutilizável por coleta, write-back, PR ou engine.

## Decisão

### 1. Pacote central `internal/netcheck`

- `ClassifyText(msg, exitCode)` e `IsNetwork(err)` decidem se um erro é de rede.
  A precedência é **permanente > transitório**.
- Evidência tipada: `*net.OpError`, `*net.DNSError`, `*url.Error`,
  `net.Error.Timeout/Temporary`, `ECONNREFUSED/ECONNRESET/EHOSTUNREACH/ENETUNREACH`,
  `io.ErrUnexpectedEOF`.
- Evidência textual para `gh`/engines: `error connecting to `, `dial tcp`,
  `i/o timeout`, `connection refused/reset`, `could not resolve host`,
  `temporary failure in name resolution`, `TLS handshake`, `unexpected EOF`,
  `HTTP 5xx`, `HTTP 429`, `rate limit`, `network/host is unreachable`.
- Padrões permanentes invalidam a classificação transitória: `bad credentials`,
  `HTTP 401/403/404`, `unknown flag`, `invalid argument`, `no such run`,
  `could not resolve to a run`, validação de spec/plan, `not found`.
- Fallback **conservador**: sem evidência inequívoca de rede, o erro continua
  permanente.
- `context.DeadlineExceeded` isolado **não** é rede (pode ser timeout de
  estágio/orçamento/CI). Só conta com `*net.OpError`, `*net.DNSError`,
  `*url.Error`, `net.Error.Timeout()` ou marcador textual de rede.
  `context.Canceled` nunca é rede.
- `TransientError{Op, Attempt, Detail, Err}` preserva `errors.Is/As` via
  `Unwrap`. `ClassifyOutput` envolve saídas de `gh`/engine sem descartar
  `stdout`/`Result` nem o erro original.

### 2. Estado `waiting_network` e backoff

- `waiting_network` é não-terminal e ativo: aparece em `aiw status`, `aiw
  report`, `aiw_situation` e no `/status` do daemon, mas não conta como
  `cycleFailures`.
- `RunState.Network *NetworkState` persiste `operation`, `attempts`,
  `last_error`, `next_retry_at`, `updated_at`, de modo que o backoff sobrevive a
  ciclos e resumes.
- `netcheck.Backoff` usa exponencial `initial * 2^(attempt-1)` limitado por
  `max_backoff`, com jitter multiplicativo em `[1-jitter, 1+jitter]` e fonte
  injetável para testes.
- `network.max_retries` é o **total de tentativas**. A primeira falha incrementa
  `Attempts` para 1; enquanto `Attempts < MaxRetries` a run fica
  `waiting_network`; ao atingir o limite vira `paused` com motivo explícito,
  nunca `failed`.

### 3. Integração

- Pipeline: `execute` mantém o estágio `pending` (sem `stage.failed`, sem
  incrementar `Rounds`) e devolve o erro de rede; `runPipeline` classifica antes
  do fallback `failed` e transita via `handleNetworkFailure`.
- A classificação cobre coleta, write-back, PR/CI, fetch de logs, sync de base e
  engine (`exec`/`opencode`/`claude`) e `gh` (source e CI).
- Write-back de **sucesso** é o único caminho que pode transformar uma run em
  `waiting_network`; write-back de falha continua best-effort e nunca mascara um
  `failed` já decidido.
- Runner mapeia `ErrWaitingNetwork` para `Outcome.Status`/`TaskRecord.Status =
  waiting_network` e não chama `MarkFailed`.
- Control expõe `EnqueueNetworkRecoveries` (respeita `NextRetryAt` e evita
  duplicar operação ativa, emitindo `network.restored`) e inclui
  `waiting_network` em `ResumeCandidates`.
- Daemon roda o healthcheck em goroutine dedicada, atualiza `DaemonInfo.Network`
  e enfileira resumes quando a rede volta. `--once` nunca falha por erro de rede
  na coleta.
- Probe default: alvo explícito > `github` (`gh api rate_limit`) > engine
  (`opencode models`, host do `claude`, `git ls-remote` para exec). Erro
  permanente (auth/binário ausente) mantém a rede considerada disponível.

### 4. Configuração

```yaml
network:
  enabled: true
  timeout: 30s
  max_retries: 5
  initial_backoff: 5s
  max_backoff: 5m
  jitter: 0.2
  healthcheck_interval: 30s
  healthcheck_target: ""
```

`enabled: false` preserva o comportamento anterior. Valores inválidos
(`max_retries < 1`, `initial_backoff > max_backoff`, `jitter` fora de `[0,1]`)
falham em `Validate`.

### 5. Eventos

`network.unavailable`, `network.retry`, `network.paused` e `network.restored`
carregam `operation`, `error`, `attempt` (e `next_retry_at`/`run_id` quando
aplicável).

## Consequências

- Quedas de internet deixam de virar `failed`; a run preserva worktree,
  progresso e voltar automaticamente (ou fica `paused` retomável por
  `aiw resume`).
- O pipeline não faz retry inline (não prende workers em sleep): o estado
  persistido + daemon/resume aplicam o backoff.
- Um estágio interrompido por rede é reexecutado ao retomar; o custo é
  registrado em `Usage`/eventos.
- Textos novos de `gh`/engine não reconhecidos continuam `failed` (falso
  negativo conservador); `network.healthcheck_target` permite sonda explícita.
- `429`/rate limit é tratado como transitório de rede, sem afetar o fluxo de
  autenticação 401/403/404.
