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
   `ci-blockers.md` e pausa. O coordenador expõe o blocker via `aiw_ci_status`.
6. Uma decisão humana pode ser registrada por `aiw_ci_decision`
   (`FIX_CODE`, `FIX_TEST`, `RETRY_CI`); o feedback é anexado ao prompt e o
   resume é enfileirado. O coordenador não edita nem executa git.

## Espera, classificação e auditoria de falhas de CI

O loop de correção não trata mais "log indisponível" como CI quebrado. A
remediação faz uma tentativa de leitura por ciclo e devolve um erro tipado; o
retry/cadência ficam no loop externo de `awaitAndMergePR`, que usa o deadline
único de `delivery.ci_timeout` e o intervalo `delivery.ci_poll_interval`
(defaults atuais, sem novo knob de configuração).

1. **Referência e job id**: a URL canônica
   `https://github.com/<owner>/<repo>/actions/runs/<run>[/job/<job>]` é
   interpretada por `parseCIRunRef`, que fornece owner/repo/run/job. Quando a URL
   não contém job, o id é resolvido via API de jobs do run, casando por nome
   exato (`EqualFold`) apenas entre jobs com `conclusion=failure`. Sem match
   único, cai no modo "sem job id".
2. **Preferência por `--job`**: com job id, baixa
   `gh run view <run> --job <id> --log-failed`. Sem job id, consulta
   `gh run view <run> --json status,conclusion` e só baixa `--log-failed`
   quando `status == "completed"`; enquanto o run não conclui, o ciclo é
   transitório e não pausa.
3. **Classificação transitório vs permanente**: `classifyCILogError` trata como
   permanente URL inválida, 401/403, autenticação/`gh auth login`, 404/run
   inexistente e argumento inválido; e como transitório "still in progress",
   "logs will be available", timeouts/rede (i/o timeout, connection reset/refused,
   no such host, tls handshake, EOF) e 429/5xx. Erros ambíguos são
   **transitórios** por conservadorismo: nunca se declara CI quebrado apenas por
   não conseguir o log.
4. **Timeout**: transitórios são reprocessados até esgotar `ci_timeout`, quando a
   run pausa com motivo claro
   `timeout aguardando conclusão/log do CI: run <gh run> check <check> job <gh job>`
   e com os ids preservados.
5. **Auditoria**: as pausas delegam para `pauseCIFixKind`, que grava
   `ci-blockers.md` (incluindo `Run AIW:`, `Run GitHub:` e `Job GitHub:` quando
   disponíveis) e emite `ci.fix.blocked` com as chaves de metadados `check`,
   `reason`, `kind` (`permanent|timeout|blocked`), `aiw_run_id` (`RunState.ID`),
   `gh_run_id` (`CIFixState.LastRunID`) e `gh_job_id`
   (`CIFixState.LastJobID`); `appendEvent` acrescenta `time` e `name`. Pausas
   legadas continuam como `kind=blocked`.
6. **Guardrails inalterados**: `FIX_CODE`, `FIX_TEST` e `RETRY_CI` mantêm o mesmo
   contrato; `RETRY_CI` usa `parseCIRunRef`/`ref.RunID` e adiciona `--job` quando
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
