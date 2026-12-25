# ADR 046 — Log de falha de CI exposto ao coordinator (read-only)

- Status: aceito
- Data: 2026-12-06

## Contexto

O delivery só baixava e persistia o log de uma falha de CI quando o check estava
em `delivery.ci_fix_checks` e a remediação automática rodava. Checks fora do
allowlist pausavam com apenas o nome do check em `ci-blockers.md`, sem URL,
conclusão ou log. O coordinator (`aiw_ci_status`) via somente o resumo do
blocker, sem evidência para decidir entre `FIX_CODE`, `FIX_TEST`,
`NEEDS_CLARIFICATION` ou `RETRY_CI`.

A leitura de CI (parser de URL, resolução de job, status do run e `gh run view
--log-failed`) vivia em `internal/pipeline/ci_fix.go`, acoplada ao fluxo de
remediação e sem interface testável.

A captura por `gh run view <run> --job <id> --log-failed` é recusada pelo
GitHub enquanto qualquer job do mesmo workflow run ainda está em andamento,
mesmo que o job falho já tenha concluído; isso mantinha o delivery alternando
`waiting_ci`/`remediating` sem capturar o log.

## Decisão

1. **Pacote `internal/ci` provider-agnóstico.** Nova camada única para leitura
   de log, com:
   - erros sentinela `ErrTransient`/`ErrPermanent`;
   - contrato `LogProvider` e tipos `LogRequest`, `LogMetadata`, `LogResult`;
   - implementação GitHub (`GitHubProvider`) que interpreta `CheckURL`, resolve
     run/job e captura o log preferencialmente por `gh api
     repos/<owner>/<repo>/actions/jobs/<jobID>/logs`, com fallback para
     `gh run view <run> --log-failed [--job <id>]` (API indisponível/log
     vazio/owner-repo ausente); sem job id, mantém o status do run e só baixa o
     log quando concluído;
   - `RunRef`/`ParseRunRef` exportados para o rerun continuar em
     `internal/pipeline` sem duplicar regex.
   PR/merge/review/rerun permanecem em `internal/pipeline`; a fronteira é
   leitura de CI vs. operações de PR.
2. **`CheckURL` como fonte de resolução.** O caller monta o `LogRequest` a
   partir do `prCheck` real (`DetailsURL` ou `TargetURL`, `CheckName`,
   `Conclusion`). `RunID`/`JobID` são apenas hints; o provider resolve run/job
   sem depender de `LastRunID` pré-existente. `Workdir`/`Repository` são sempre
   propagados e os comandos usam `cmd.Dir`.
3. **Persistência na pausa, independente do allowlist.** `CIFixState` ganha
   `CILogs map[string]CILogState` (`ci_logs`). Ao pausar por check falho, o
   pipeline captura o log, grava `ci-failure-<check-sanitizado>.log` via
   `writeWork` (espelhado no `RunsDir`) e registra metadados
   provider-agnósticos (`provider`, `provider_run_id`, `provider_job_id`,
   `url`, `conclusion`, `path`). O caminho canônico é o espelho em `RunsDir`;
   `<worktree>/.aiw-run/` permanece como fallback de leitura.
4. **Transitório vs. pausa.** “Run still in progress”, log ainda indisponível e
   timeouts são transitórios: o loop aguarda com backoff exponencial limitado e
   limite finito de tentativas (`4 × max_ci_fix_rounds`, default 12) além de
   `delivery.ci_timeout` (o que ocorrer primeiro), sem contar rodada e mantendo
   o status de delivery estável; ao esgotar, pausa uma única vez como `timeout`.
   Erros permanentes (incluindo HTTP 410/log expirado) pausam de imediato. A
   pausa por limite de rodada também persiste o log antes de gravar
   `ci-blockers.md`.
5. **Ferramenta dedicada `aiw_ci_log` (read-only).** Expõe `run_id`, `check`,
   `provider`, `provider_run_id`, `provider_job_id`, `url`, `conclusion`,
   `log_path`, `log`, `truncated`, `original_bytes`, `source`
   (`persisted|on_demand`), `transient`, `status`, `retry_after_seconds` e
   `error`. Lê o log persistido (ordem `CILogs[].Path` → `RunsDir` → worktree);
   sem persistência e com `fetch=true`, faz uma única tentativa read-only no
   provider. Nunca grava `run.json`, artefatos, eventos ou `CIFixState`.
6. **Redaction antes do truncamento.** Tokens (`ghp_`, `github_pat_`, `gh[pousr]_`,
   `sk-`, `AKIA...`), `Bearer`, `Authorization` e pares
   `api_key|secret|token|password` são redigidos antes de truncar em
   `DefaultMaxLogBytes = 64 KiB`. O MCP aceita `max_bytes` até o hard cap
   `256 KiB`. O conteúdo persistido e o devolvido passam pela mesma função.
7. **Metadados provider-agnósticos.** O evento `ci.fix.blocked` passa a emitir
   `provider`, `provider_run_id`, `provider_job_id`, `check_url`, `conclusion`
   e `log_path`; não há novas chaves `gh_*`.

## Consequências

Positivas:

- Todo bloqueio por CI tem log persistido e auditável, mesmo fora do allowlist.
- O coordinator diagnostica com evidência e metadados completos, sem escrever.
- A leitura de CI fica isolada, testável com fake provider e independente de
  `gh`/rede nos testes.

Negativas e riscos:

- Consumidores que dependiam de `gh_run_id`/`gh_job_id` no evento precisam
  migrar para `provider_run_id`/`provider_job_id` (sem camada dupla nesta
  tarefa).
- Runs legadas sem `CILogs`, sem URL de check e sem `LastRunID`/`LastJobID`
  recebem erro explicativo em `aiw_ci_log` em vez de reconstrução via PR.
- O log ocupa espaço no espelho da run; o limite de 64 KiB e o truncamento
  controlam o impacto.
