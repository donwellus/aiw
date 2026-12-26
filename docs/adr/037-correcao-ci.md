# ADR 037 — Correção automática de falhas de CI no delivery

- Status: aceito
- Data: 2026-11-28

## Contexto

Quando o CI de um PR falhava, o delivery pausava e não distinguia código
quebrado de teste desatualizado. O coordenador não pode editar nem executar git,
então o humano precisava intervir fora do fluxo.

## Decisão

1. O delivery coleta o check que falhou e o log do GitHub Actions.
2. Um agente de qualidade no mesmo worktree/PR decide:
   - `FIX_CODE`: corrigir implementação/testes afetados;
   - `FIX_TEST`: ajustar teste quando a expectativa ficou incompatível com a spec;
   - `RETRY_CI`: reexecutar falha aparentemente flaky;
   - `NEEDS_CLARIFICATION`: pausar para decisão humana.
3. A correção passa por guardrails:
   - somente checks que casam `delivery.ci_fix_checks` (literal, glob `*`/`?`/`[`
     ou `re:`regex, case-insensitive; default `verify`);
   - `security` e checks não configurados pausam;
   - `FIX_TEST` só altera testes/fixtures;
   - workflows e artefatos de requisitos/spec/plano são proibidos;
   - testes locais precisam passar;
   - limite `delivery.max_ci_fix_rounds` (default 3) e budget.
4. O pipeline valida o diff, commita e faz push na mesma branch, aguardando novo
   CI e merge.
5. Em falha ambígua, limite atingido ou check não elegível, grava
   `ci-blockers.md` e pausa. O log de falha é sempre persistido na pausa,
   independente de o check estar em `delivery.ci_fix_checks`; o coordenador
   expõe o blocker via `aiw_ci_status` e o log via `aiw_ci_log` (read-only).
   Ver [ADR 046](046-ci-log-readonly.md).
6. Uma decisão humana pode ser registrada por `aiw_ci_decision`
   (`FIX_CODE`, `FIX_TEST`, `RETRY_CI`); o feedback é anexado ao prompt e o
   resume é enfileirado. O coordenador não edita nem executa git.

## Espera, classificação e auditoria de falhas de CI

O loop de correção não trata mais "log indisponível" como CI quebrado. A
remediação faz uma tentativa de leitura por ciclo e devolve um erro tipado; o
retry/cadência ficam no loop externo de `awaitAndMergePR`/`prReviewPass`, que
usa o deadline de `delivery.ci_timeout` e o intervalo
`delivery.ci_poll_interval` (defaults atuais, sem novo knob de configuração).
Tentativas transitórias consecutivas por check são persistidas em
`CIFixState.ci_log_waits` com contador, deadline próprio, próximo instante e
marca de pausa: o status de delivery permanece estável (sem alternar
`waiting_ci`/`remediating`/`manual_review`), o backoff é exponencial limitado
(`poll × 2^(tentativa-1)`, teto `8 × poll`) e o limite é finito
(`4 × max_ci_fix_rounds`, default 12). O contador zera no sucesso da captura,
na mudança de alvo (URL do check/head), quando o check deixa de falhar e em
retomada humana; ao esgotar o limite ou o deadline, pausa uma única vez com
`ci.fix.blocked` `kind=timeout` e `ci-blockers.md`.

1. **Referência e job id**: a URL canônica
   `https://github.com/<owner>/<repo>/actions/runs/<run>[/job/<job>]` é
   interpretada por `ci.ParseRunRef`, que fornece owner/repo/run/job. Quando a URL
   não contém job, o id é resolvido via API de jobs do run, casando por nome
   exato (`EqualFold`) apenas entre jobs com `conclusion=failure`. Sem match
   único, cai no modo "sem job id".
2. **Preferência por API de logs do job**: com job id e owner/repo, captura
   primeiro `gh api repos/<owner>/<repo>/actions/jobs/<id>/logs`, que funciona
   para um job concluído mesmo com outros jobs do workflow em andamento; em
   erro, log vazio ou ausência de owner/repo, cai no fallback `gh run view
   <run> --job <id> --log-failed`. Quando API e fallback falham, qualquer
   `ErrPermanent` torna o erro final permanente; sem `ErrPermanent`, é
   transitório. Sem job id, consulta `gh run view <run> --json
   status,conclusion` e só baixa `--log-failed` quando `status == "completed"`;
   enquanto o run não conclui, o ciclo é transitório e não pausa.
3. **Classificação transitório vs permanente**: `classifyCILogError` trata como
   permanente URL inválida, 401/403, autenticação/`gh auth login`, 404/410
   (run inexistente ou logs expirados) e argumento inválido; e como transitório
   "still in progress", "logs will be available", timeouts/rede (i/o timeout,
   connection reset/refused, no such host, tls handshake, EOF) e 429/5xx. Erros
   ambíguos são **transitórios** por conservadorismo: nunca se declara CI
   quebrado apenas por não conseguir o log.
4. **Timeout e limite finito**: transitórios são reprocessados com backoff e
   até esgotar `ci_timeout` ou o limite de `4 × max_ci_fix_rounds` tentativas
   transitórias consecutivas por check (default 12), o que ocorrer primeiro;
   nesse ponto a run pausa uma única vez com motivo claro
   `timeout aguardando conclusão/log do CI: run <gh run> check <check> job <gh job>`
   (com sufixo do limite quando aplicável) e com os ids preservados. O estado
   persistido em `CIFixState.ci_log_waits` evita repetir a pausa/evento nos
   ciclos seguintes.
5. **Auditoria**: as pausas delegam para `pauseCIFixKind`, que grava
   `ci-blockers.md` (incluindo `Run AIW:`, `Provider:`, `Run:`, `Job:`,
   `Check URL:`, `Conclusão:` e `Arquivo do log:` quando disponíveis) e emite
   `ci.fix.blocked` com `check`, `reason`, `kind` (`permanent|timeout|blocked`),
   `aiw_run_id`, `provider`, `provider_run_id`, `provider_job_id`, `check_url`,
   `conclusion` e `log_path`; `appendEvent` acrescenta `time` e `name`. Pausas
   legadas continuam como `kind=blocked`.
6. **Guardrails inalterados**: `FIX_CODE`, `FIX_TEST` e `RETRY_CI` mantêm o mesmo
   contrato; `RETRY_CI` usa `ci.ParseRunRef`/`ref.RunID` e adiciona `--job` quando
   a URL o traz.


## Consequências

Positivas:

- Falhas de teste/código podem ser resolvidas dentro do fluxo, sem edição manual.
- Testes não podem ser simplesmente removidos ou silenciados.
- O humano continua no controle de casos ambíguos e de segurança.
- O mesmo PR/branch é mantido, sem criar uma task concorrente.

Negativas e riscos:

- Exige leitura de logs do provedor e um engine de correção com permissão no
  worktree.
- A correção automática de testes ainda depende de evidência de spec; mudanças
  amplas pausam.
- Cada rodada consome budget e aumenta o tempo até o merge.

## Compatibilidade da auditoria e eventos genéricos (ADR 047)

O modelo de auditoria de CI passou a ser provider-agnostic. Eventos novos
(`ci.freshness`, `ci.refresh`, `ci.refresh.skipped`, `ci.rerun`,
`ci.rerun.skipped`, `ci.head.observed`, `ci.head.external`, `ci.head.pushed`)
usam apenas as chaves genéricas `provider`, `provider_run_id` e
`provider_job_id` (esta omitida quando o job não é resolvível, por exemplo em
`StatusContext` sem run ou quando o run não é identificável).

Durante uma janela mínima de uma release, `ci.fix.blocked` continua emitindo
também as chaves legadas `gh_run_id`/`gh_job_id` com os mesmos valores de
`provider_run_id`/`provider_job_id`, para não quebrar consumidores existentes.
A remoção das chaves legadas fica para uma issue futura. Ver
[ADR 047](047-delivery-resume-ci-refresh.md).
