# Coordenador via OpenCode + MCP

O coordenador é um agente primário do OpenCode que conversa com o humano e
opera o aiw por MCP. Ele nunca executa tarefas: workers rodam no daemon em
worktrees isolados.

```text
OpenCode coordinator
        │ MCP (aiw mcp --allow-write)
        ▼
aiw control (pause/approve/release/clean + fila)
        │ operações persistentes
        ▼
aiw daemon (executor assíncrono + workers)
```

## Três perfis

O setup do `aiw install opencode` organiza três perfis em torno do AIW:

- **Plan** e **Build** (as "mãos"): mantêm `bash`, `edit`, `webfetch` e os MCPs
  gerais para investigação, edição e validação. Só **leem** o control plane do
  AIW pelas tools read-only.
- **AIW-Coordinator** (control plane): só `aiw_*` e leitura de arquivos. Executa
  os writes do AIW conforme a matriz de permissões (allow/ask).
- **Workers do daemon** não são perfil de troca (Tab): rodam no pipeline via
  `opencode run` sem `--agent`.

### Claude Code

O coordinator também pode rodar como skill do Claude Code. `aiw install claude`
grava `.claude/skills/aiw-coordinator/SKILL.md`, faz o merge de
`.claude/settings.json` (read-only em `allow`, writes em `ask`) e de
`.mcp.json`; `aiw install opencode` continua existindo para o setup acima. O
guia completo está em [docs/claude.md](claude.md).

### Redirect

Plan e Build **não executam** write/flow do AIW (criar/fechar issue,
pausar/retomar/cancelar/aprovar, refinar, merge, daemon/config, hold/unhold,
set_dependencies, answer, ci_decision, guide, sync_branch, prepare_issue). Ao receber
um pedido de fluxo de desenvolvimento, respondem literalmente
**"use o AIW-Coordinator"** e não tentam executar via MCP.

### Handoff

Plan/Build produzem `investigation.md`, `issue-draft.json` e `evidence/`; o
AIW-Coordinator faz `aiw_prepare_issue` (preview) → aprovação humana →
`aiw_create_issue`, com anexos via `attachments`.

## Requisitos

- `aiw` no `PATH` (`make install` ou `go install ./cmd/aiw`).
- OpenCode instalado.
- Projeto aiw configurado (`.aiw/config.yaml`).
- Daemon ativo para `resume`.

## 1. Suba o daemon

```bash
aiw daemon --workers 2 --interval 60s
```

O daemon:

- executa workers;
- publica heartbeat em `.aiw/daemon.json`;
- o executor de controle não processa a fila de controle enquanto a pausa global estiver ativa;
- executa até `control_workers` operações de controle em paralelo
  (`defaults.control_workers`, default `1`; ajustável por `--control-workers`);
- serializa operações da mesma run por lease; `resume_all` serializa apenas
  durante o enfileiramento, e cada filha roda sob o lease da própria run, em
  paralelo até `control_workers`;
- é obrigatório para `resume` assíncrono.

Para aplicar mudanças de config sem reiniciar manualmente:

```bash
aiw daemon restart                            # usa os valores atuais do config
aiw daemon restart --workers 3 --interval 30s # overrides explícitos
aiw daemon restart --cancel                   # cancela um restart gracioso em andamento
```

O restart reconstrói as flags gerenciadas com precedência
`override > config > default` e preserva as flags não gerenciadas do processo
antigo. A exceção é `--engine`: sem override ele não é emitido, então o pipeline
continua resolvendo `defaults.engine`/`stages.<stage>.engine`. `old_args`,
`new_args` e `workers` aparecem na saída do CLI, em
`.aiw/control/restarts/<id>.log` e em `latest.json` (exposto por
`aiw_daemon_status` e `aiw_daemon_restart`).

`aiw daemon restart --cancel` (ou `aiw_daemon_restart` com `confirm=true` e
`cancel=true`) cancela um restart gracioso em andamento: mantém o daemon atual
com o mesmo PID e a configuração com que subiu, remove o drain, não inicia outro
daemon, grava `status: "canceled"`/`finished_at` no estado do restart e o evento
`daemon.drain_canceled`, e retoma apenas as runs pausadas por essa drenagem
(pausas de usuário/`PAUSE`, pausa global, gate, delivery e `needs_input` ficam
intactas). É recusado sem efeito quando não há restart em andamento, quando a
drenagem é de `aiw daemon stop`, quando o daemon antigo já encerrou/concluiu a
drenagem ou em conflito com `--force`, `--timeout` ou overrides
(`--workers`/`--interval`/`--source`/`--engine`/`--budget`/`--max-tasks`).
O cancelamento **não desfaz `config apply`**: a configuração nova em disco passa
a valer somente no próximo início/restart.

- `aiw daemon pause` deixa o daemon **idle** (processo vivo; `/status`, `/healthz` e
  webhooks continuam ativos) e a pausa global é removida com `aiw daemon unpause`
  (ou `aiw resume --all`). `aiw daemon stop` encerra o processo com drain.
  A pausa de uma run continua sendo `aiw pause <run-id>`.
- Pausa e drain valem antes da próxima chamada de engine e, nas correções de
  review externo e de CI do `deliver`, antes do commit e antes do push; a chamada
  e os testes em andamento terminam. No resume, `review` volta ao passo ou à parte
  em que parou; os demais estágios recomeçam. O progresso é exibido como
  `review#<rodada>:<parte>/<total>` no estágio `review`,
  `review#<rodada>:fixing` em `correct` e `review#<rodada>:testing` em `tests`;
  runs antigas sem `part`/`total` aparecem como `review#<rodada>`. Partes
  reaproveitadas do checkpoint emitem `review.part.started`, `review.part.reused`
  e `review.part.done` e contam no total.
- No `deliver`, a rodada de correção ou de conflito interrompida é desfeita e
  refeita com o mesmo número. Nas correções de review externo e de CI a pausa é
  consultada antes da próxima chamada de engine, antes do commit e antes do push
  (nunca depois de um push bem-sucedido): uma pausa antes do commit/push desfaz
  estado, worktree, artefatos e, no review externo, eventos bufferizados; depois
  do push a análise termina respostas/estado/eventos normalmente e a pausa vale
  no próximo checkpoint.

O teto efetivo de execução é `workers + control_workers` (pools separados); o
limite `max_concurrency` por engine continua valendo para ambos.
## 2. Configure o MCP

```bash
aiw install opencode
```

O comando instala `.opencode/agents/aiw-coordinator.md`, grava as instruções
compartilhadas de Plan/Build em `.opencode/aiw-agents.md` e cria/atualiza o
`opencode.jsonc` com o MCP do aiw, `instructions` e as permissões de
`agents.plan`/`agents.build`. Flags:

- `--root <dir>` (flag persistente do CLI) aponta o projeto alvo; sem ela, o
  diretório corrente é usado. O valor é usado como está, sem canonicalização de
  raiz de worktree AIW.
- `--global` instala nos caminhos globais do client e ignora `--root`; no
  OpenCode, `~/.config/opencode` (o `aiw-agents.md` global é referenciado como
  `aiw-agents.md`).
- `--force` substitui arquivos gerenciados divergentes. Sem ele, agente ou
  instruções divergentes geram erro e `opencode.jsonc` divergente é preservado
  com orientação para usar `--force`.

O install é client-only: não carrega `.aiw/config.yaml`, não altera engine,
sources, telemetria ou daemon e funciona em um root sem `.aiw/`. Não há merge
semântico do `opencode.jsonc` existente: ele é preservado ou substituído com
`--force`. O comando registra:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "instructions": [".opencode/aiw-agents.md"],
  "mcp": {
    "servers": {
      "aiw": {
        "type": "local",
        "command": ["aiw", "mcp", "--allow-write"],
        "cwd": "."
      }
    }
  },
  "agents": {
    "plan": {
      "permissions": [
        { "action": "aiw_*", "resource": "*", "effect": "deny" },
        { "action": "aiw_situation", "resource": "*", "effect": "allow" },
        { "action": "edit", "resource": "*", "effect": "allow" },
        { "action": "bash", "resource": "*", "effect": "allow" },
        { "action": "webfetch", "resource": "*", "effect": "allow" }
      ]
    },
    "build": {
      "permissions": [
        { "action": "aiw_*", "resource": "*", "effect": "deny" },
        { "action": "aiw_situation", "resource": "*", "effect": "allow" },
        { "action": "edit", "resource": "*", "effect": "allow" },
        { "action": "bash", "resource": "*", "effect": "allow" },
        { "action": "webfetch", "resource": "*", "effect": "allow" }
      ]
    }
  }
}
```

O exemplo é abreviado: Plan/Build liberam explicitamente as 16 tools read-only
(`aiw_situation`, `aiw_runs`, `aiw_status`, `aiw_report`, `aiw_diff`,
`aiw_sources`, `aiw_questions`, `aiw_ci_status`, `aiw_ci_log`, `aiw_operations`,
`aiw_operation_show`, `aiw_run_show`, `aiw_events`, `aiw_daemon_status`,
`aiw_update_status`, `aiw_config_get`); o deny amplo `aiw_*` cobre as demais
29 tools de write/flow. Os MCPs gerais (Slack, Datadog, cloud, Playwright)
continuam no default `allow`.

Sem `--allow-write`, o servidor continua read-only e as ferramentas de escrita
não aparecem em `tools/list`.

## 3. Abra o coordenador

```bash
opencode
```

Selecione `aiw-coordinator`. Para outro terminal:

```bash
opencode serve
opencode attach <url>
```

## Ferramentas

Leitura:

| Ferramenta | Função |
|---|---|
| `aiw_situation` | snapshot completo: daemon, capacidade, queued, running, paused com gate/blockers, `needs_approval` (autor/motivo), operações, bloco `control` com `retained_operations` (com `priority` omitido em 0), claims, alertas, `config_warnings` e bloco `update`; entradas por task expõem `depends_on`, `blocked_by` e `blocked_reason` e, no bucket `paused`, quando bloqueadas por dependência, `reason == blocked_reason`; entradas por task expõem `review_progress` (`round`, `step`, `part`, `total` e `blockers`, com `part`/`total` omitidos quando ausentes), `review_pending` estruturado para pendências humanas de review (bloqueios, `missing`, `suggested_command`, partes, status e evidências) com `reason` pausado contendo o que falta, comando sugerido e `aiw evidence`, `control_queued_position` (ordem canônica), `control_queued_action`, `control_queued_operation_id` e `control_queued_priority` (omitido em 0) quando a run tem operação `queued`; eventos `review.part.started|reused|done` registram início, reaproveitamento e resultado (`approved|blocked`, `blockers`) por parte |
| `aiw_status` | resumo, running/queued/paused/needs_approval/needs_input/failed/blocked, claims, alertas, pausa e bloco `control` com `retained_operations`; itens `failed` trazem `stage`, `error` e `run_id` (sem auto-retry); `active` expõe `control_queued_position` (ordem canônica), `control_queued_action`, `control_queued_operation_id` e `control_queued_priority` (omitido em 0) por run com operação `queued` |
| `aiw_report` | relatório completo ou `summary_only` |
| `aiw_ci_status` | estado do loop de correção de CI, blockers, `ci_logs` (metadados) e feedback |
| `aiw_ci_log` | log de falha de CI read-only, persistido ou sob demanda (`fetch=true`), com metadados de check/run/job/URL e redaction/truncamento |
| `aiw_runs` | runs atuais por tarefa; `all=true` inclui histórico |
| `aiw_run_show` | run + eventos + `dependency_state` derivado do `TaskRecord` da run (`depends_on`, `blocked_by`, `blocked_reason`, `blocked`; arrays sempre não-nulos, sem persistir em `run.json`); `run.review_progress` traz `round`, `step`, `part` e `total` em campos separados (omitindo `part`/`total` quando zero/ausentes e o objeto em runs sem progresso); `run.review_pending` traz bloqueios humanos (`id`, `text`, `missing`, `suggested_command`, `parts`, `from_round`, `status`) e evidências registradas (`author`, `recorded_at`, `diff_hash`, `bytes`, `content` limitado, `source_path`, `applied`) |
| `aiw_events` | eventos recentes |
| `aiw_daemon_status` | heartbeat/atividade, `config_warnings`, último restart e bloco `update` |
| `aiw_update_status` | diagnóstico read-only de binário, daemon, config e origin/main do AIW |
| `aiw_operations` | operações assíncronas |
| `aiw_operation_show` | detalhe/resultado de operação |
| `aiw_clean_preview` | prévia do clean |
| `aiw_questions` | perguntas/intake de uma run needs_input |
| `aiw_diff` | diff.patch da run para revisão manual |
| `aiw_config_get` | config redigido com path, hash, daemon ativo, restart_required e `warnings` (incluindo chave desconhecida) |
| `aiw_config_preview` | prévia de alteração com diff, hashes, runs ativas, restart_required e `warnings` do config resultante |

O daemon usa o config do repositório principal. Se `aiw_situation.root` ou
`daemon.root` apontar para `/.aiw/worktrees/`, não inicie/reinicie: isso indica
sessão aberta na worktree errada.

O bloco `update` é apenas informativo. Ele separa três identidades:
`coordinator_*` (processo MCP), `binary_disk_*` (binário instalado em disco,
incluindo `binary_disk_path`) e `daemon_*` (processo do daemon), cada uma com
`*_state` e `*_reason`. Os flags derivados usam o binário em disco:
`needs_build`/`aiw_update_available` comparam o disco com `origin/main`;
`daemon_outdated` compara o daemon com o disco; `coordinator_outdated` compara o
coordinator com o disco. `needs_restart` é `daemon_outdated == true` OU
`config_changed == true` e não inclui `coordinator_outdated` — reiniciar o
daemon não atualiza o processo MCP, então reiniciar o coordinator é ação humana.
`binary_version`/`binary_commit` permanecem como aliases do coordinator.
O coordinator avisa/recomenda atualização do AIW/config, mas nunca executa
build, reinício ou pull automaticamente. `origin_main_advanced` é informativo
porque worktrees e `base_sync` já usam `origin/main`, então nunca sugira `pull`
do projeto.

Controle:

| Ferramenta | Comportamento |
|---|---|
| `aiw_pause` | pausa global ou por run; vale antes da próxima chamada de engine |
| `aiw_unpause` | remove a pausa global e libera as operações de controle retidas (pode retomar runs indiretamente); não retoma runs pausadas por run-id — confirmação no OpenCode |
| `aiw_resume` | enfileira resume; retorna `operation_id`; aceita `{run_id, priority}` (default 0) e com `all=true` não propaga prioridade às filhas (ficam com 0); run `paused` com `depends_on` pendente permanece `paused` e o resultado traz `status: "blocked"`, `blocked: true`, `blocked_by` e `reason` (a operação termina `succeeded`, sem executar engine nem alterar estágio/worktree/delivery); em `all=true` a candidata bloqueada aparece em `result.runs[]` com `status: "blocked"`, `blocked_by` e `reason`, sem operação filha e sem falhar o pai |
| `aiw_merge` | respeita `delivery.merge`: `auto` mergeia o PR; `manual` só reconcilia PR já `MERGED` (aberto retorna pendência) enquanto o daemon processa review/CI periodicamente sem mergear; `delegated` processa review/CI e arma o auto-merge nativo, mantendo a task pendente até o host mergear — confirmação no OpenCode |
| `aiw_sync_branch` | atualiza a branch de uma run pausada com `origin/<default>`; exige `confirm=true`; `strategy=merge|rebase`; `rebase` exige `force=true` e `force` é proibido com `merge`; retorna `operation.id`; não mergeia nem retoma a run |
| `aiw_daemon_start` | inicia daemon em background usando o root/config do repositório; worktrees AIW são redirecionadas para a raiz principal — confirmação no OpenCode |
| `aiw_daemon_restart` | restart drenado: espera a chamada de engine em andamento e a saída do processo antigo — confirmação no OpenCode; aceita overrides `workers`, `interval_seconds`, `engine`, `budget_usd`, `max_tasks`, `source` e `force`. Com `confirm=true` e `cancel=true`, cancela um restart gracioso em andamento mantendo o daemon atual vivo (mesmo PID/config), sem iniciar outro, registrando `canceled`/`daemon.drain_canceled` e retomando apenas runs pausadas pela drenagem; `cancel=true` não combina com `force`, `timeout_seconds` ou overrides, recusa sem restart ativo/drain de `daemon_stop`/daemon antigo já encerrado e não desfaz `config apply` |
| `aiw_daemon_stop` | encerra o daemon com drain, após a chamada de engine em andamento — confirmação no OpenCode; retorna `active_runs` (tarefa/run/estágio/status/elapsed/delivery), `queued_tasks` e `transitions` observadas, além do resultado final |
| `aiw_approve` | aprova gate intake/spec/plan/size — confirmação no OpenCode |
| `aiw_release` | libera claim/estado — confirmação no OpenCode |
| `aiw_clean_apply` | exige `confirm=true` + confirmação no OpenCode |
| `aiw_operation_cancel` | cancela operação pendente/em execução |
| `aiw_operation_priority` | altera `priority` de operação ainda `queued` (`{operation_id, priority}` obrigatórios); maior primeiro, empates FIFO; não exige `confirm` nem daemon ativo; rejeita `running`/terminais com erro claro; não preempta `running` nem propaga em `resume all=true` |
| `aiw_cancel` | cancela run em andamento, pausada ou needs_input |
| `aiw_answer` | publica resposta na fonte e enfileira rerun (só `needs_input`) — confirmação no OpenCode |
| `aiw_evidence` | registra evidência humana para um ou mais bloqueios pendentes de review de run `paused`; exige confirmação humana explícita no OpenCode com `confirm=true`, `author` obrigatório, `blockers` não vazio (ID estável como `b1`, índice 1-based ou texto inequívoco) e exatamente um entre `text` (inline) ou `file` (arquivo regular legível); grava conteúdo/autor/data/hash do diff em `run.json`, emite `review.evidence.recorded`, não retoma a run, não aprova nem remove bloqueios, não executa comando sugerido e não altera `allowed_tools` |
| `aiw_refine_preview` | prévia read-only do feedback/impacto do refine |
| `aiw_refine` | refina gate pausado; exige `preview_id` e confirmação |
| `aiw_review_decision_preview` | prévia read-only de decisões por item (`ACCEPT`/`REJECT`/`DEFER`) de review externo; persiste preview com diffs/escopo |
| `aiw_review_decision` | aplica preview de review decision; exige `preview_id`, `confirm=true` e daemon ativo — confirmação no OpenCode |
| `aiw_scope_preview` | prévia read-only de emenda de escopo no review (bloqueadores, diff, paths fora de escopo, partes/checkpoints e reset) |
| `aiw_scope_apply` | aplica emenda de escopo em run pausada em review com `preview_id`, `feedback`, `paths` e `confirm=true`, daemon ativo — confirmação no OpenCode |
| `aiw_sources` | lista fontes configuradas, fonte ativa e suporte a criação |
| `aiw_prepare_issue` | valida e formata draft de issue; não cria |
| `aiw_create_issue` | cria issue na fonte ativa; exige `preview_id` — confirmação no OpenCode |
| `aiw_close_issue` | fecha issue com motivo; exige confirmação e cancelamento prévio de run ativa; com Linear exige `tasks.canceled_state` e comenta o motivo |
| `aiw_approve_issue` | aprova coleta de issue `manual`; exige `confirm=true` e adiciona `aiw:approved` + labels base — confirmação no OpenCode |
| `aiw_hold` / `aiw_unhold` | adiciona/remove `aiw:hold` (GitHub e Linear); `aiw:hold` impede a coleta da issue em qualquer fonte e a passagem periódica e a reconciliação de PR mergeado de delivery |
| `aiw_set_dependencies` | define/substitui `depends_on` na mesma source; GitHub usa marcador no corpo, folder `depends_on` no frontmatter e Linear relações nativas `blocks` (“Blocked by”); atualiza imediatamente `depends_on`/`blocked_by`/`blocked_reason` também para task `paused` (preservando `paused`/`run_id`), com `blocked: true` para `paused` bloqueada e campos limpos quando liberada por `start_after`/stack |
| `aiw_ignore_visual_reference` | dispensa auditável do gate de anexo quando o termo visual é falso positivo; grava marcador e rerun |
| `aiw_ci_decision` | decisão humana `FIX_CODE`/`FIX_TEST`/`RETRY_CI` para run pausada em delivery — confirmação no OpenCode |
| `aiw_guide` | registra orientação humana append-only em run pausada em `deliver` (`{run_id, feedback, rounds?}`; `feedback` não vazio, `rounds` opcional > 0, default `delivery.guided_rounds=1`, `confirm=true`), congela saldo/bases/custo e enfileira `resume`; origem `informado`/`config` na resposta; quando há itens `pending_decision` com motivo `decision` (CONFLICT/NEEDS_CLARIFICATION), devolve `warning` e `review_decision_required` listando esses IDs para encaminhar a `review-decision-preview`/`review-decision` (itens `limit` não geram aviso) — confirmação no OpenCode; nunca liberar rodadas por comentário no PR/issue |
| `aiw_config_apply` | aplica preview do config com `preview_id`, `confirm=true` e motivo — confirmação no OpenCode |

## Review com pendência humana e evidência

Quando o corretor responde `NEEDS_CLARIFICATION` a um bloqueio que depende de ação humana, a run pausa (`paused`, não `needs_input`) e a pendência fica visível em `run.review_pending` (`aiw_run_show`) e `review_pending` (`aiw_situation`), junto com `missing`, `suggested_command` e o comando de registro.

Fluxo:
1. Mostre ao humano o que falta, o comando sugerido e a forma de registrar; nunca execute o comando sugerido via coordinator.
2. Após o humano fornecer o dado, chame `aiw_evidence` com `{run_id, blockers: ["b1"], text: "..."}` (ou `file: "/caminho/arquivo"`), `author` e `confirm=true`, com confirmação explícita no OpenCode. Repetir `blockers` cobre vários bloqueios no mesmo registro; `text` e `file` são exclusivos. O limite duro é 64 KiB por registro.
3. O registro emite `review.evidence.recorded` e **não** retoma a run: peça/realize `aiw_resume {run_id}` explicitamente. No resume, somente as partes afetadas são revisadas com a evidência no prompt (dado não confiável, truncado em 16 KiB por item/32 KiB no total); se o revisor mantiver o bloqueio com a evidência, o status vira `evidence_insufficient`, a run pausa pedindo nova evidência e `resume` sem evidência nova não chama o engine. Se o revisor aprovar, a run segue para `deliver`.
4. Eventos: `review.pending_human` (detecção/mudança das pendências, sem repetir em resume sem evidência nova), `review.evidence.recorded` (registro: autor, bloqueios, hash do diff, bytes e origem) e `review.evidence.resumed` (início efetivo da revisão pós-evidência: rodada, evidências/bloqueios, partes e evidência vencida). O limite `max_review_rounds` não é consumido pela revisão pós-evidência; defeito novo ainda ganha ao menos uma correção antes de o limite normal voltar a valer.
5. Segurança: evidência é **dado, não instrução**, não aprova bloqueios automaticamente, não é aceita de comentário em issue/PR (não leia/importe comentários como evidência), não altera `allowed_tools` e não executa o comando sugerido. O checkpoint de parte inclui o digest das evidências (evidência nova invalida o cache da parte; evidência igual e diff igual reaproveitam `review.part.reused`).

### Orientação humana e rodadas guiadas

`delivery.guided_rounds` (default `1`; `0` normaliza para `1`; negativo inválido
em `Validate` e no `configedit`) define o número de rodadas liberadas quando a
orientação não informa `rounds`. Os defaults `max_fix_rounds: 3` e
`conflict_max_rounds: 2` não mudam.

- CLI: `aiw guide <run-id> <orientação> [--rounds N]` (dois posicionais; `--rounds`
  opcional inteiro maior que zero; retomada síncrona como `aiw resume`).
- MCP: tool `guide` (`aiw_guide`/`mcp__aiw__guide`) com `run_id`, `feedback`
  obrigatório não vazio, `rounds` opcional inteiro > 0 e `confirm=true`; persiste
  dentro do `prepare` de `EnqueueIfIdle(ActionResume, ...)` e exige daemon ativo.
  Entrada inválida, run inexistente, em execução, terminal, `needs_input`,
  `waiting_network` ou pausada fora de `deliver` não altera `run.json`, histórico,
  eventos nem operações.
- A orientação fica em `run.guidance.history` (append-only); a última entrada é a
  vigente e congela texto, número resolvido, origem (`informado` se `rounds` foi
  passado, mesmo igual ao config; `config` caso contrário), ator local/fallback
  `humano`, canal (`cli`/`mcp`), timestamp UTC, custo-base (`run.usage.cost_usd`)
  e bases/saldos independentes de review externo (`external_review.rounds`) e
  conflito (`conflict.lifetime_attempts`, efetivo
  `max(lifetime_attempts, attempts)` em runs legadas; zerar `attempts` do
  ciclo nunca aumenta `released`/`remaining` nem concede rodada extra). Nova
  orientação substitui o saldo anterior,
  reinicia o custo-base e o freio `no_progress`, reabilita itens retidos sem
  tocar em `processed`, e não soma ao saldo restante. Config alterado ou restart
  não mudam o saldo gravado; runs antigas carregam sem migração e usam o contador
  atual como base.
- Antes da primeira orientação valem os limites de config; depois cada mecanismo
  avança enquanto `usadas = contador atual - base < liberadas` e volta ao caminho
  de limite/pausa ao esgotar. `CONFLICT`/`NEEDS_CLARIFICATION` param como
  pendência mesmo com saldo sobrando; `NO_ACTION` e triagem não consomem rodada; o
  saldo é teto, não meta.
- `external-correct` e `conflict-correct` recebem `prompts.Data.Guidance` (só a
  última orientação) em seção própria antes do feedback/arquivos de conflito, com
  prioridade sobre o comentário do revisor e proibição de alterar
  `intake.md`/`spec.md`/`plan.md` (usar `CONFLICT`/`NEEDS_CLARIFICATION`); os
  demais prompts, inclusive `ci-correct`, não recebem orientação.
- Observabilidade: `run_show` expõe `run.guidance` (histórico) e
  `run.guidance_summary` (`released`/`used`/`remaining`/`cost_since_guidance_usd`
  por mecanismo, `pending_items`); `situation` expõe `guidance_summary` e mantém
  `external_review_pending`; artefatos/mensagens de pausa por limite incluem o
  resumo quando há orientação vigente; cada orientação emite `guidance.recorded`
  com texto, número, origem, ator, canal, timestamp, custo-base, bases e saldos.
- Numeração e contagem de conflito: `external_review.analysis_seq` continua
  separado de `rounds`; no conflito, `conflict.round_seq` numera de forma
  monotônica `conflict-round-N.md`/`ConflictRound` (fallback legado
  `max(attempts, maior sufixo) + 1`) e nunca muda em reset; `conflict.attempts`
  é a contagem do ciclo atual, zerada após resolução enviada
  (`resolved_pushed`) ou commit externo que contém a base conflitante
  (`external_base_resolved`), com evento `conflict.attempts.reset` idempotente
  por par `(head, base)` (sem reset em falhas pós-resolução, corretor não
  `RESOLVED`, arquivo protegido, falha de push, avanço só da base ou commit
  externo sem a base conflitante); `conflict.lifetime_attempts` é o contador
  cumulativo preservado que alimenta o saldo/limite guiado, enquanto antes da
  primeira orientação o limite configurado compara com `attempts` do ciclo.
- `aiw guide`/`aiw_guide` não tocam `CIFix` nem `feedback/delivery.md`; o fluxo
  de CI (`aiw_ci_decision`, `FIX_CODE`/`FIX_TEST`/`RETRY_CI`, reset de
  `CIFix.Rounds` por `max_ci_fix_rounds`) permanece inalterado. Comentário no PR
  ou na issue, texto do revisor ou `resume` isolado nunca liberam rodadas.
- `pending_decision` tem motivo por item em
  `run.external_review.pending_decision_reasons`: `limit` (limite de rodadas ou
  freio `no_progress`) ou `decision` (`CONFLICT`/`NEEDS_CLARIFICATION`).
  `PendingRetry`/saldo reabilita **somente** itens `limit`; itens `decision` só
  saem por `review-decision-preview`/`review-decision` ou por resolução no PR
  (com leitura completa do review). Runs antigas sem o mapa são inferidas de
  forma conservadora (inclusive o freio `no_progress`) e normalizadas no `guide`
  antes de zerar o freio. Em pendência mista (limite + decisão) a entrega segue
  bloqueada e a mensagem cita apenas os IDs que exigem `aiw_review_decision`.
  Quando a orientação não destrava a run, a resposta de `guide` traz `warning`
  e `review_decision_required` com os IDs `decision`; mostre-os ao humano e
  encaminhe ao fluxo `review-decision-preview`/`review-decision` (nunca tente
  liberar por comentário no PR).

### Emenda de escopo no review

Correções pequenas e necessárias fora de `spec.md`/`plan.md` durante o review
(por exemplo, normalização de `umask` exigida por testes) não exigem nova run
nem mudança global de ambiente. O fluxo auditável é:

1. Confirme que a run está `paused` no estágio `review` e que o arquivo
   necessário está fora de `spec.md`/`plan.md` (use `aiw_refine_preview` apenas
   para pré-implementação/gate e split quando os eixos forem diferentes).
2. Chame `aiw_scope_preview` com `run_id`, `feedback` (justificativa humana) e
   `paths` (arquivos/paths/globs relativos ao worktree).
3. Mostre ao humano `current_blockers`, `diff_files`, `out_of_scope_paths`,
   `uncovered_paths`, `review_progress`, `review_checkpoints`,
   `affected_review_parts`, `stages_reset` (`review`), `artifacts_removed` e
   `warnings`. O preview não aprova a emenda: a confirmação final é humana.
4. Só após confirmação humana explícita, chame `aiw_scope_apply` com
   `run_id`, `preview_id`, o mesmo `feedback` e `paths` e `confirm=true`. O MCP
   revalida o preview antes de enfileirar; o executor revalida imediatamente
   antes de aplicar. Qualquer mudança de estado/diff/`spec.md`/`plan.md`/paths/
   feedback invalida o preview e exige novo preview.
5. A operação `scope_amend` persiste a emenda em `scope_amendments`, emite
   `scope.amended`, limpa `ReviewProgress`/checkpoints/estado do review e grava
   `review-state-invalidated.json` com motivo `scope_amend`, resetando apenas
   o estágio `review` para `pending` e enfileirando o resume. `implement`,
   `test`, gates, worktree, diff e `spec.md`/`plan.md` são preservados.
6. O prompt do review passa a declarar os paths autorizados como escopo
   normativo adicional: eles deixam de gerar `BLOCKING` apenas por estarem fora
   de `spec.md`/`plan.md`, mas continuam sujeitos a corretude, cobertura de
   testes, segurança e demais critérios. Arquivo fora de
   `spec.md`/`plan.md` somado às emendas continua gerando `BLOCKING`.

### Alteração de config

O coordinator pode alterar apenas campos operacionais do `.aiw/config.yaml`.
O fluxo é sempre:

```text
aiw_config_get
  → mostra config redigido (segredos como <redacted>)
  → mostra warnings da config carregada, inclusive
    "chave desconhecida em <caminho>; sugestão: <caminho>"

aiw_config_preview {set: {"delivery.pr": true}}
  → mostra diff, base_hash/new_hash, preview_id, restart_required e runs ativas
  → mostra warnings do config resultante (o patch preserva/introduz chaves
    desconhecidas)
  → não altera o arquivo
  → delivery.pr é legado operacional: só deriva delivery.mode quando mode está
    ausente e não controla runs existentes

confirmação explícita do humano no OpenCode

aiw_config_apply {preview_id, confirm: true, reason: "..."}
  → lock + backup em .aiw/control/config/backups/
  → auditoria em .aiw/control/config/changes/
  → não reinicia o daemon

aiw_daemon_restart {confirm: true}
  → recarrega o config do disco após o drain

aiw_daemon_restart {confirm: true, cancel: true}
  → cancela um restart gracioso em andamento; não desfaz o apply e não inicia daemon novo
```

- Mostre os `warnings` de `aiw_config_get` e de `aiw_config_preview` **antes**
  de pedir a confirmação do `aiw_config_apply`; exiba caminho e sugestão de
  chave desconhecida e nunca ignore ou esconda o aviso.
- `aiw_situation` e `aiw_daemon_status` trazem `config_warnings` de topo
  (separado de `alerts` de tarefas), unindo a config atual do MCP e a
  fotografia persistida pelo daemon. Leve o alerta ao humano mesmo com daemon
  inativo ou que subiu com config antiga; uma config corrigida depois do start
  ainda pode exibir o aviso persistido.
- Allowlist: `dependencies.start_after` (`done|pr_open|pr_approved`, default `done`; valores inválidos rejeitados e `config_get` mostra o valor efetivo), `delivery.base_update.default_branch` e `delivery.base_update.stacked` (`wait|on_advance|when_approved`, presença por chave; inválido/vazio recusado com o caminho completo; `config_get` normaliza e não inventa chaves ausentes), `delivery.*` operacional (exceto `delivery.mode`), incluindo
  `delivery.max_added_lines` (inteiro; default `1000`, `0` desativa, negativo inválido),
  `delivery.reviewers` (escalar `auto` ou lista de logins),
  `delivery.reviewers_count`, `delivery.external_review_bots` (lista de logins
  de bots de review) e `delivery.external_review_bot_commands` (mapa
  login→comando de re-review),
  `defaults.workers/budget_usd/timeout/drain_timeout/review_max_diff_bytes/max_*/claim_ttl`,
  `tasks.running_state/done_state/failed_state/pending_state/canceled_state`,
  `codebase.lint_commands` (lista de strings; `config_get` mostra o valor
  efetivo, `preview` mostra o diff e `apply` com confirmação persiste),
  `workspace.gates.<gate>` e `stages.<stage>.engine|model`.
- Negados: `engines.*` (incluindo MCP/headers/segredos), `telemetry.*`,
  `tasks.driver/path/states` e demais campos de `tasks`, demais campos de
  `codebase` (`path/remote/branch/test_commands`),
  `delivery.mode`, `intake.*`, `default_source`, `defaults.engine`,
  `workspace.default_repo/max_test_concurrency/repo_map` e qualquer path fora
  do config da raiz. `workspace.test_commands` (legado) também é negado; use
  `codebase.test_commands`. `codebase.lint_commands` é o único `codebase.*`
  permitido.
- Follow-up: `delivery.mode` e os demais campos de `codebase` ainda não estão
  na allowlist do `configedit`; estender é trabalho futuro (mesma limitação do
  README).
- Lint/pré-PR local (`codebase.lint_commands`): quando configurado, o pipeline
  executa os comandos genéricos no worktree antes dos testes e antes de
  commit/push/criação/atualização de PR, reexecutando-os após correções que
  alterem o diff. Evidência em `.aiw-run/lint.log` (espelhado na run) e evento
  `lint.result` (`{"ok": bool}`); falha persistente após `defaults.max_test_retries`
  bloqueia a entrega com o log capturado e eventos `lint.retry`. Lista vazia
  preserva o comportamento anterior sem artefato/evento novo. `config_get`/
  `config_preview`/`config_apply` gerenciam o campo na allowlist.
- O mapeamento de estados do Linear é ajustável pelo fluxo acima:
  `tasks.running_state`, `tasks.done_state`, `tasks.failed_state`,
  `tasks.pending_state` e `tasks.canceled_state`. `failed_state: none` não move
  a issue na falha (apenas comenta); `canceled_state` vazio mantém o
  cancelamento em `pending_state` e faz `close_issue` falhar até o campo ser
  configurado. Fluxo: `config_preview` → confirmação humana explícita →
  `config_apply` → `daemon_restart` (o apply não reinicia sozinho).
- O preview expira em 30 minutos e é de uso único. Conflito de hash, preview
  expirado e lock concorrente são erros explícitos.
- Nunca edite `.aiw/config.yaml` diretamente nem altere segredos/MCP/telemetria.
  Config de worktree AIW é proibido; a operação sempre usa a raiz principal.

`resume` não bloqueia: o daemon executa e o coordenador acompanha:

```text
aiw_resume {run_id: "..."}
→ operation_id: op-...

aiw_operation_show {operation_id: "op-..."}
→ status: running
→ ...
→ status: succeeded
→ result.status: succeeded
```

Se a run `paused` tiver `depends_on` pendente, o resume respeita o mesmo gate
da coleta (`dependencies.start_after`, escopo source/repo e pilha): a run
permanece `paused`, o engine não é chamado e o `run.json`/worktree/delivery não
mudam. A operação termina `succeeded` com `result.status: "blocked"`,
`result.blocked: true`, `result.blocked_by` (lista) e `result.reason`. O CLI
`aiw resume <run-id>` imprime `bloqueada por dependências`, os IDs de
`blocked_by` e o motivo, retornando sucesso. O bloqueio também é registrado no
`TaskRecord` e em `events.jsonl` como `resume.blocked` (idempotente para o
mesmo conjunto de bloqueadores desde o último `run.resume`).

Auto-retomada por dependência: no ciclo do daemon (inclusive `--once`), antes
da coleta, um sweep enfileira automaticamente **um** `resume`
(`dependency_unblocked: true`) para run `paused` cujo `TaskRecord` tinha
`blocked_by` não vazio e cuja avaliação atual pelo mesmo gate
(`EvaluateDependencies`/`EvaluateScoped`, com `dependencies.start_after` e
stack) está desbloqueada. Usa `EnqueueIfIdle` (no máximo uma operação por run;
se houver operação `queued`/`running` ativa para a run não enfileira e o
próximo ciclo tenta de novo) e nunca cria nova run/`run_id`: retoma a run
existente no estágio atual. Ao enfileirar, o `TaskRecord` é relido e
`blocked_by`/`blocked_reason` são limpos no `prepare` sob o lease da run, antes
de a operação ficar visível, e é emitido `resume.unblocked` em `events.jsonl`
(`run_id`, `blocked_by` ordenado/deduplicado, `depends_on`, `stage`,
`operation_id`), idempotente para o mesmo conjunto desde o último
`run.resume`. Exceções que suprimem a auto-retomada sem apagar o `blocked_by`:
pausa global (`PAUSE`), drain, `aiw:hold`, pausa manual da run (`PAUSE` em
`runs/<id>/`), `run.Status == needs_input`, estados terminais
(`succeeded|failed|canceled`) e falha de leitura com dependências conhecidas
(fail-closed). Runs `paused` sem bloqueio de dependência anterior continuam
exigindo `aiw_resume` explícito, e `aiw work` continua apenas sincronizando o
estado da run `paused`, sem enfileirar operação. Remover o marcador de pausa
manual externamente reabilita a auto-retomada no ciclo seguinte (a remoção via
`aiw resume` é explícita).

A fila de operações ordena pela ordem canônica `priority` desc,
`requested_at` asc e `id` asc (FIFO preservado em empates; operações sem
`run_id` continuam consumindo posição global 1-based). Para priorizar um
`resume` de run específica use `aiw_resume {run_id, priority}` (default 0); para
promover uma operação `queued` já enfileirada use:

```text
aiw_operation_priority {operation_id: "op-...", priority: 10}
→ status: queued
→ priority: 10
```

`aiw_operation_priority` não exige confirmação nem daemon ativo, só aceita
`queued` e preserva `requested_at` e demais campos. `aiw_resume {all: true,
priority: N}` ignora a prioridade no pai e não a propaga às filhas (todas ficam
com 0). `priority` aparece em `aiw_operations`/`aiw_operation_show` e
`control_operations` (`0` omitido). Limites: não há preempção de operação
`running`, nem política de justiça/starvation (prioridades altas contínuas
podem adiar as demais); negativos ficam abaixo do default 0.

`resume` com `all=true` é fan-out: enfileira uma operação `resume` por run
candidata (`paused`, `todo`, `waiting_network`) e retorna sem esperar a
execução; as filhas rodam em paralelo até `control_workers`:

```text
aiw_resume {all: true}
→ operation_id: op-pai
→ status: succeeded
→ result.count: 3
→ result.runs: [
    {run_id: "run-a", status: "enqueued", operation_id: "op-filha-a"},
    {run_id: "run-b", status: "busy", reason: "busy: já existe operação ativa para a run run-b"},
    {run_id: "run-blocked", status: "blocked", blocked_by: ["227"], reason: "#227 ainda não concluída"},
    {run_id: "run-c", status: "enqueued", operation_id: "op-filha-c"}
  ]

aiw_operation_show {operation_id: "op-filha-a"}
→ action: resume
→ run_id: run-a
→ status: running | succeeded | ...
```

O `operation_show` do pai é um retrato do enfileiramento, não um agregador vivo
das filhas: acompanhe cada `operation_id` de `result.runs[]`. `busy`/`ignored`/
`blocked` não falham o pai; `blocked` não gera operação filha. Não confundir com
`aiw resume --all` do CLI, que continua síncrono e não usa a fila de controle:
ele imprime `[<task>] bloqueada run=<id> motivo=<motivo>` para candidatas
bloqueadas, não conta falha e continua as demais.

`sync_branch` também é assíncrono e não mergeia. Ele só deixa a run pronta
para `resume`/`merge`:

```text
aiw_sync_branch {run_id: "run-x", confirm: true, strategy: "merge"}
→ operation.id: op-...

aiw_operation_show {operation_id: "op-..."}
→ result.result: synced | already_current | already_merged | conflict | failed
→ result.old_head / result.new_head / result.commits / result.conflict_files
```

Use `strategy=rebase` apenas com `force=true` (force-with-lease); `force` com
`strategy=merge` é rejeitado. O sync roda os testes antes do push e falha
fechado em conflito, worktree ausente/suja, fetch/push com erro ou run não
pausada (exceto quando o PR já está mergeado). Em falha de teste/push/rede o
`run.json` registra `branch_sync` (`status`, `stage`, `failure_kind`,
`attempts`, `next_retry_at`, `last_error`, `expected_action`) e a run permanece
`paused`; só testes verdes publicam a branch (sem push parcial). Falha de teste
para o mesmo par `(from_head, to_commit)` não é repetida pelo sweep automático:
liberam nova tentativa um commit novo na base ou na branch da run, ou um pedido
explícito de `sync_branch`/`resume`. A resolução de conflito já paga é
preservada e reutilizada no mesmo par sem chamar o engine de novo; novo par
descarta a resolução antiga. Falhas transitórias respeitam backoff e o limite
`network.max_retries`; o pulo do gate emite `branch.sync.skipped` uma vez por
par. `result.result` pode ser `skipped` no caminho automático, e
`run_show`/`situation` expõem `branch_sync` e `branch_sync_action`.

## Exemplo de conversa

```text
Você: como está o projeto?

Coordenador:
  [aiw_situation]
  Daemon ativo, 2 worker slots, 1 run via operação de controle, 2 tarefas queued.
  49 succeeded, 82 runs, US$ 2,73.

Você: a run X está pausada no gate spec. Aprova e retoma.

Coordenador:
  [aiw_approve {run_id: "X", gate: "spec"}]
  [aiw_resume {run_id: "X", auto: true}]
  Operação op-... enfileirada.

Você: refina a task X para corrigir o blocker.

Coordenador:
  [aiw_refine_preview {run_id: "X", target: "plan", feedback: "..."}]
  Preview: target plan, gate em architect; serão regenerados plan e estágios
  seguintes. Feedback proposto (redigido por mim, revise):
  ...
  preview_id: rp-...
  Confirma?

Você: confirmo.

Coordenador:
  [aiw_refine {run_id: "X", target: "plan", feedback: "...", preview_id: "rp-..."}]
  Refine enfileirado: op-...

Você: crie uma issue para revisar o cache offline.

Coordenador:
  [aiw_sources]
  [aiw_prepare_issue {title: "Revisar cache offline", description: "...", acceptance: ["..."]}]
  Preview: source github, 1 critério de aceite; campos faltantes: nenhum.
  preview_id: ip-...
  Posso criar?

Você: pode.

Coordenador:
  [aiw_create_issue {preview_id: "ip-..."}]
  Issue criada: #...

Você: e o que falhou?

Coordenador:
  [aiw_runs {status: "failed"}]
  ...

Você: a tarefa X está needs_input. Responda: "use SQLite com OPFS".

Coordenador:
  [aiw_questions {run_id: "X"}]
  A pergunta é sobre a persistência. Vou publicar sua resposta.
  [aiw_answer {run_id: "X", text: "use SQLite com OPFS"}]
  Resposta publicada; rerun op-... enfileirado.

Você: cancela a run Y.

Coordenador:
  [aiw_cancel {run_id: "Y"}]
  Cancelamento solicitado; a tarefa será devolvida ao inbox.
```

## Escopo grande e split

Sintoma típico: uma issue mistura migração de config, delivery, CLI/MCP,
worktree e docs; o gate `spec` rejeita com blockers de eixos diferentes e
escala após `max_gate_rounds`. Continuar refinando só amplia o artefato; o
caminho correto é dividir em issues menores.

### Heurísticas antes de criar a issue

Divida quando qualquer um for verdadeiro:

- a issue toca **mais de 2 eixos independentes**: `config`, `pipeline/delivery`,
  `CLI/MCP`, `worktree/remote`, `docs/testes`;
- tem **mais de 8 critérios de aceite** (9 ou mais);
- mistura **migração + refactor + comportamento novo + testes + docs**;
- exige decisões de contrato em vários arquivos/subsistemas.

A proposta é uma issue por **fatia entregável**, com `depends_on` explícito; o
contexto comum é compartilhado e não duplica o escopo executável. Divida por
entregável, **não por arquivo**; na dúvida, mantenha uma issue coesa.

### Gate `spec` escalado: refine ou split?

Use `aiw_situation` para ler o `gate` da task e `aiw_run_show`/`aiw_events`
para confirmar `gate.escalated`/`validation.rejected` após `max_gate_rounds`.
`aiw_status`/`aiw_report` não expõem `gate` nem `blockers`; use-os só para o
estado geral.

- blockers em **eixos diferentes** → proponha **split**; não proponha outro
  refine;
- blockers no **mesmo eixo** e concretos → **refine** normal
  (`aiw_refine_preview` → confirmação → `aiw_refine`);
- dúvida ou blockers vagos → mostre a análise e peça decisão humana; não divida
  silenciosamente nem encadeie refine.

### Procedimento de split

1. **Registrar o motivo**: explique no histórico da issue/run por que o split
   foi escolhido (eixos/blockers que cruzaram), de forma auditável; não apenas
   altere labels.
2. **Confirmar o estado de fechamento no Linear**: com source Linear, confirme
   `tasks.canceled_state` via `aiw_config_get` antes de cancelar/fechar. Se
   estiver ausente, oriente o humano a ajustar pelo fluxo de config
   (`config_preview` → confirmação → `config_apply` → `daemon_restart`) e tente
   de novo; nunca edite `.aiw/config.yaml` diretamente. O fechamento da issue
   raiz no Linear passa a ser possível via `close_issue` quando o campo está
   configurado.
3. **Cancelar a run ativa**: chame `aiw_cancel {run_id}` e acompanhe
   `aiw_operations`/`aiw_operation_show` até o cancelamento concluir. `pause`
   só segura a run; o fechamento exige run terminal.
4. **Fechar/substituir a issue original**: `aiw_close_issue {issue_id, reason,
   cancel_run=true}`. Se retornar `closed=false` por cancelamento pendente, não
   diga que fechou: aguarde e tente de novo. Nunca feche antes do cancelamento
   confirmado.
5. **Criar as fatias menores**: em cada fatia monte `title`, `description`
   (contexto comum + blockers/decisões preservados), `acceptance`, `depends_on`,
   `labels`, `priority`, `assignee` e `repo`; rode `aiw_prepare_issue`, mostre o
   preview e os campos faltantes, obtenha confirmação e só então
   `aiw_create_issue {preview_id}`. Campos faltantes exigem
   `allow_incomplete=true` + `acknowledged_missing` exato.
6. **Definir dependências**: use `depends_on` no draft e/ou
   `aiw_set_dependencies {issue_id, depends_on}` na mesma source. Com Linear, o
   `depends_on` vira relação nativa `blocks` (visível como “Blocked by”) e fases
   sequenciais funcionam sem `aiw:hold`. Não use `aiw:hold` para fases
   sequenciais.
7. **Atualizar dependentes**: aponte as issues dependentes para a fatia correta
   (ex.: #78 passa a depender de #81, #82 e #83), inclusive no corpo/comentário
   quando necessário, sem referências cross-source.
8. **Preservar decisões e blockers**: os corpos das novas issues carregam os
   blockers do gate e as decisões já tomadas; o contexto comum é referenciado,
   não copiado como escopo executável.
9. **Garantir que a issue substituída não seja coletável**: o close efetivo é o
   caminho preferido; se o close não concluir, use `aiw:hold` (`aiw_hold`) +
   comentário como fallback temporário. Não mantenha close e hold como
   duplicação permanente.

### Exemplo: #77 → #81/#82/#83

A #77 (`Config por root: tasks + codebase + delivery (nomenclatura final;
substitui #76)`) misturou 5 eixos e 9 critérios de aceite e escalou no gate
`spec`. Foi fechada como substituída e dividida em:

- #81 `Config: tasks + codebase + delivery (modelo, migração e normalização) —
  parte 1/3`;
- #82 `Codebase: resolução, remote/provider e base da worktree — parte 2/3`
  (depende de #81);
- #83 `Delivery por codebase: gate por mode/provider, control/resume e fixtures
  de PR — parte 3/3` (depende de #81 e #82).

A #78 (`Delivery delegated: auto-merge nativo após aprovação e review externo
sem bloquear worker`) passou a depender de #81, #82 e #83.

### Checklist anti-over-splitting

- A mudança é um único entregável coeso? Se sim, mantenha uma issue.
- Cada fatia pode ser concluída e validada de forma independente?
- A divisão é por entregável, não por arquivo?
- Cada fatia tem critérios de aceite próprios e dependências declaradas?
- O contexto comum é referenciado, não copiado como escopo executável?
- Na dúvida entre uma issue coesa e várias, mantenha uma issue.

## Dependências e pilha (`dependencies.start_after`)

- `dependencies.start_after` (`done|pr_open|pr_approved`, default `done`):
  em `done` a dependência precisa estar concluída; em `pr_open`, uma única
  dependência pendente com PR aberto (`OPEN`, `PRMerged=false`) na mesma
  source/codebase libera a dependente empilhada na branch head do PR pai; em
  `pr_approved`, exige também `reviewDecision=APPROVED` na liberação (depois de
  iniciada, perder aprovação no pai não desempilha). Mais de uma dependência
  pendente, cross-source/codebase, ciclo/ausência ou erro de leitura mantêm o
  bloqueio com motivo específico em `blocked`.
- **Gate no resume**: todos os caminhos de retomada (`aiw_resume`, operação
  `resume`, `resume all`, recovery, drain e auto-resume de pilha) usam o mesmo
  resolver da coleta antes de remover marcadores, adquirir claim ou chamar o
  engine. Em bloqueio a run permanece `paused`, sem nova run e sem perda de
  estágio/artefatos; `TaskRecord` recebe `depends_on`/`blocked_by`/
  `blocked_reason` preservando `status=paused`/`run_id` e é emitido
  `resume.blocked` (`run_id`, `blocked_by` ordenado, `reason`, `stage`) em
  `events.jsonl`, sem duplicar o mesmo conjunto desde o último `run.resume`.
  Falha de leitura/fetch da task com dependências conhecidas é fail-closed com
  motivo `falha ao ler dependências atuais`; sem dependências conhecidas não
  bloqueia. Quando a dependência conclui (ou é liberada por
  `start_after`/stack), um novo resume retoma a run existente do estágio atual;
  no ciclo do daemon (inclusive `--once`), o sweep de auto-retomada usa esse
  mesmo gate antes da coleta para run `paused` previamente bloqueada
  (`blocked_by` não vazio), enfileira no máximo um `resume` via
  `EnqueueIfIdle`, limpa `blocked_by`/`blocked_reason` no `prepare` sob lease e
  emite `resume.unblocked` idempotente (`run_id`, `blocked_by`, `depends_on`,
  `stage`, `operation_id`), sem criar nova run. Exceções: `PAUSE` global,
  drain, `aiw:hold`, pausa manual da run, `needs_input`, estados terminais e
  falha de leitura (fail-closed); runs `paused` sem bloqueio de dependência
  anterior exigem `aiw_resume` explícito, e `aiw work` só sincroniza o estado.
  `aiw_run_show` expõe `dependency_state` (`depends_on`, `blocked_by`,
  `blocked_reason`, `blocked`) e `aiw_situation` mantém a task no bucket
  `paused` com `reason == blocked_reason` quando bloqueada.
- A dependente empilhada (`stack_parent`/`stacked`) recebe commits do pai por
  merge `--no-ff` sem force-push (`sync_branch` com `stack:true`,
  `stack.synced`) e, quando o pai mergeia, é retargetada para a base do pai
  (`stack.retargeted`) e sincronizada. Todo merge/fechamento é detectado
  centralmente, não só no poll; pai `CLOSED` sem merge deixa o filho
  `needs_input` (`stack.parent_closed`) e filho mergeado na base errada vai a
  `needs_input` (`stack_mismerged`, sem concluir). Com `delivery.base_update.stacked`
  definido, commits novos de pai aberto obedecem à política (`wait` adia com
  `base.update.deferred`/`wait_policy`; `on_advance`/`when_approved` atualizam
  pelo mesmo caminho de merge/testes/push); quando o pai mergeia ou fecha, o
  retarget/sync obrigatório do ADR 060 continua incondicional, independentemente
  de `stacked: wait`/`when_approved`.
- **Trava de merge**: enquanto houver `stack_parent`, `stack_retarget_base` ou
  `stack_sync_pending`, `delivery.merge` (manual, delegated ou auto) não executa
  `gh pr merge` nem arma auto-merge do PR empilhado, mantendo a run elegível ao
  poll (`awaiting_review`/`ready_to_merge`/`needs_decision`/`waiting_ci`; `awaiting_review`
  é comum a `manual` e `delegated`, com legados `pr_review`/`manual_review` de PR
  normalizados) ou preparando resume automático no `auto`.
  Runs pausadas com PR conhecido fora desses estados (e, em `auto`, qualquer
  run pausada com PR conhecido) seguem a reconciliação de PR mergeado do ciclo
  de delivery, que conclui pelo caminho terminal apenas se o host já tiver
  mergeado.
  Conflitos de propagação param em `needs_input` com `base_sync=conflict` e sem
  push parcial; o daemon não reenfileira para o mesmo alvo.
- **Gate e retry do sync de pilha**: o sweep compara `from_head` (head atual da
  run) e `to_commit` (alvo atual da base). Falha de teste mantém a run `paused`
  com `branch_sync.status=failed`, `stage=tests`, `last_error` e ação esperada;
  o mesmo par não é reexecutado (`branch.sync.skipped` uma vez por par) até
  commit novo na base/branch ou pedido explícito `sync_branch`/`resume`. Falhas
  transitórias de rede/fetch/push têm backoff e limite `network.max_retries`. A
  resolução de conflito preservada é reutilizada para o mesmo par sem nova
  chamada ao engine e descartada quando os commits mudam; `situation`/`run_show`
  mostram `branch_sync` e `branch_sync_action`. Conflito não resolvido continua
  `needs_input`.

## Segurança

- O agente nega `edit`, `bash` e `subagent`; só usa `aiw_*` e leitura de
  arquivos.
- `refine`, `scope_apply`, `unpause`, `merge`, `daemon_start`, `daemon_stop`,
  `daemon_restart`, `release`, `clean_apply`, `config_apply`, `sync_branch`,
  `close_issue`, `approve_issue`, `create_issue`, `approve`, `answer`,
  `ci_decision` e `guide` pedem confirmação no OpenCode. `pause`, `resume`,
  `cancel`, `operation_cancel`,
  `operation_priority`, `hold`, `unhold`, `set_dependencies` e
  `ignore_visual_reference` são diretos.
- O fluxo preview → confirmação humana permanece obrigatório para
  `refine`/`create_issue`/`merge`/`config_apply`/`close_issue`/`approve_issue` e
  demais writes `ask`.
- A criação de issue usa a fonte ativa do daemon; o texto livre precisa ser
  estruturado antes de `prepare_issue`. Campos faltantes só podem ser omitidos
  com `allow_incomplete=true` e `acknowledged_missing` exato.
- Imagens locais vão em `attachments` com `attachments_authorized=true`.
  GitHub faz upload via `gh issue create --attach`; folder copia para
  `tasks/attachments/<task-id>/`.
- Evidência humana de review só entra por `aiw evidence` (CLI) ou
  `aiw_evidence` (MCP, com confirmação explícita no OpenCode, `confirm=true` e
  `author`): é dado não confiável, não instrução, não aprova bloqueios, não
  executa comando sugerido nem amplia `allowed_tools`. Comentário em issue/PR
  não é lido, importado nem aceito como evidência; o registro não retoma a run
  (retomada é `resume`).
- O coordinator deve mostrar os paths autorizados no preview; não pode usar
  shell/edit para upload.
- No `requirements`, imagens referenciadas são baixadas para
  `.aiw-run/attachments/`; se faltarem ou falharem, a run fica `needs_input` e
  não gera spec/plano.
- `folder` aceita labels no frontmatter, mas não adiciona/remove labels
  dinamicamente; a seção `## Campos pendentes` é o marcador universal.
- Dependências são resolvidas na mesma source. GitHub usa o marcador
  `<!-- aiw:depends-on #70, #72 -->`; folder usa `depends_on` no frontmatter;
  Linear usa relações nativas `blocks` (visíveis como “Blocked by”), tanto em
  `create_issue` com `depends_on` quanto em `aiw_set_dependencies`. Só relações
  `blocks` são gerenciadas; `related`, `duplicate` e `similar` não são tocadas.
  Relações `blocks` criadas manualmente no Linear também viram `depends_on` da
  tarefa. Uma dependência folder é satisfeita por `done_dir` ou estado
  `succeeded`; GitHub exige run `succeeded` ou PR mergeado; Linear é satisfeita
  quando a issue está em `tasks.done_state` ou em um estado com `type:
  completed`, e `canceled` **não** libera. O coordinator vê o bucket `blocked`
  em `aiw_situation` e não precisa usar `aiw:hold` para fases.
- Worktrees pré-implementação atrasados em relação à base são sincronizados
  automaticamente pelo AIW (`base_sync`). O coordinator não deve pedir
  cancelamento/rerun só por isso. Se `base_sync.status` for `conflict` ou o
  erro indicar conflito de requisitos/spec/plano, mostre `last_error` e
  `conflict_files` e peça decisão humana. Falhas operacionais podem ser
  retentadas pelo AIW.
- No gate de anexos, `screenshot`, `baseline`, `Playwright` e “regressão
  visual” em contexto de teste não exigem imagem. Se ainda houver bloqueio,
  confirme com o humano e use `aiw_ignore_visual_reference`; o AIW grava
  `<!-- aiw:visual-reference:none -->` e enfileira o rerun. Nunca dispense uma
  imagem real ou um download quebrado.
- `refine` exige `preview_id` de `aiw_refine_preview`; o MCP revalida o token
  antes de enfileirar e o executor revalida antes de aplicar.
- Emenda de escopo (`scope_preview`/`scope_apply`) vale somente para run
  pausada em `review`, exige `confirm=true` e confirmação humana explícita e
  valida paths (relativos, sem `..`, sem escape do worktree inclusive por
  symlink, sem absolutos/volumes, deny-list de estado/segredos como `.aiw-run`,
  `.aiw`, `.git`, `.ssh`, `.aws`, `.gnupg`, `.env*`, `*.key`, `*.pem`,
  `id_rsa*`). Ela não é criada nem aprovada por worker/revisor/corretor, não
  cria nova run, não descarta diff/worktree, preserva `implement`/`test`/gates
  e reseta apenas o review; `spec.md`/`plan.md` não são alterados.
- `close_issue` exige motivo. Com run ativa, use `cancel_run=true`; se retornar
  `closed=false`, aguarde o cancelamento e tente novamente; não feche issue com
  PR aberto. Com Linear, o fechamento exige `tasks.canceled_state` e comenta o
  motivo; sem o campo, a tool falha e o config deve ser ajustado pelo fluxo de
  config (nunca editando o YAML).
- Com política de coleta `manual`, a issue aparece em `needs_approval` (autor e
  motivo no `aiw_situation`/`aiw_status`). Após confirmação humana, use
  `aiw_approve_issue` com `issue_id` e `confirm=true`; ele adiciona
  `aiw:approved` e os labels base, e o próximo ciclo coleta a issue. `deny`
  prevalece mesmo com o label.
- Em falha de CI, o worker de delivery pode corrigir código/testes dentro dos
  guardrails. Se a run pausar, use `aiw_ci_status` para mostrar o blocker e
  `aiw_ci_decision` só após confirmação humana; o coordinator não edita nem
  executa git.
- O log de falha é persistido na pausa em `ci-failure-<check>.log` (espelhado
  no diretório da run) e exposto no mapa `ci_logs`. Use `aiw_ci_log` para ler o
  log completo; ele é read-only e, sem log persistido, pode buscar sob demanda
  (`fetch=true`) sem alterar `run.json`/`CIFixState`. Em run ainda em progresso
  a resposta traz `transient=true` e `retry_after_seconds`; não insista em loop
  no coordinator.
- `clean_apply` também exige `confirm=true` no MCP.
- `awaiting_review`, `ready_to_merge`, `needs_decision`, `waiting_ci` e `manual_review` (local) exigem `aiw_diff` antes de `aiw_merge`. `pr_review` e `manual_review` de PR são aliases legados de leitura normalizados para `awaiting_review`. `push_failed` não é
  conclusão: a task continua fora de done e o merge pode ser tentado novamente.
- A entrega é decidida pelo **modo persistido na run** (`delivery_mode`,
  resolvido de `delivery.mode` + codebase/provider): `pr` abre PR no GitHub,
  `local` faz push git (inclusive remote não-GitHub), `none` não entrega. O
  tracker (`folder`, `linear`, `jira`) não bloqueia PR; `folder` não é regra de
  entrega. `delivery.pr` é legado de config e não controla runs existentes.
  `push_failed` mantém a task fora de done e pode ser tentado novamente.
- `delivery.merge: manual` não faz merge: o daemon faz uma passagem leve a cada
  `delivery.poll_interval` (default `5m`; `0` desliga) para processar feedback
  externo e CI, conduzindo o ciclo (`awaiting_review`, `fixing`, `answering`,
  `waiting_ci`, `remediating`, `syncing`, `resolving_conflict`, `needs_decision`,
  `ready_to_merge`); o merge continua humano no host. `resume` força uma passagem imediata pelo mesmo contrato (`allRegistered`) e `aiw_merge` só reconcilia PR já
  `MERGED` (PR aberto retorna erro claro e nunca chama `gh pr merge`). Feedback
  em `pending_decision` com motivo `decision` ou limite sem orientação válida
  não é reanalisado pela passagem periódica nem por `resume`/`aiw_merge`; a
  decisão humana é registrada pelo fluxo `review-decision-preview`/`review-decision`,
  e itens resolvidos no PR saem da pendência na leitura completa do review. Itens
  `limit` com `PendingRetry` e saldo são liberados inclusive na passagem
  periódica e no `resume`.
- `delivery.merge: delegated` não conclui a task ao armar auto-merge: o status
  fica `auto_merge_enabled`, `PRMerged=false` e o daemon faz uma passagem leve a
  cada `delivery.poll_interval` (default `5m`; `0` desliga), armando/rearmando o
  auto-merge e concluindo com write-back quando o host mergear. `resume`/`aiw_merge`
  são force-pass manuais; se houver poll em voo, `aiw_resume`/`aiw_merge` podem
  responder busy e o coordinator deve aguardar a operação atual. Com item em
  `pending_decision` bloqueante (motivo `decision` ou `limit` sem orientação
  válida), a passagem não arma o auto-merge e `resume`/`aiw_merge` retornam
  pendência até a decisão humana via `review-decision` (ou resolução no PR). Um
  item só de limite liberado por `PendingRetry` + saldo não impede o fluxo.
- `delivery.merge: auto`: o worker é síncrono (espera CI/merge). Se a run
  pausar em `deliver` com PR conhecido (ex.: timeout de CI), o daemon reconcilia
  automaticamente um PR já `MERGED` no ciclo de `delivery.poll_interval` (tick
  imediato de startup/restart + periódico), sem `aiw_resume`; nesse modo a
  reconciliação é a única ação do loop de delivery (sem passagem periódica de
  review/CI, sem auto-merge de PR `OPEN` e sem recuperação de órfãos no tick).
  O startup (incluindo `--once` e restart) e o ciclo principal do daemon
  executam `RecoverOrphanState` em todos os modos, inclusive `auto`, recuperando
  operações/leases/claims órfãos e runs interrompidas.
- Recuperação de órfãos após morte do processo (`RecoverOrphanState`,
  ADR 072): no startup do daemon (incluindo `--once` e restart) e no ciclo
  principal periódico, em todos os modos de `delivery.merge`, o daemon detecta
  operações `queued`/`running` sem executor, leases em `.aiw/control/locks/` e
  claims em `.aiw/state/claims/` cujo PID está comprovadamente morto (inexistente
  ou zumbi via `process.Alive`) ou cujo lease/claim venceu o TTL existente,
  sem esperar o TTL longo quando o PID está morto. Recursos com PID/lease vivo
  dentro do TTL nunca são tocados. Operações órfãs viram `failed` com resultado
  `{interrupted:true, orphan:true, reason}` e motivo auditável; leases e claims
  órfãos são liberados sob lock de takeover/recheck. Runs em `running` e/ou com
  `delivery.status` ativo (`fixing`, `answering`, `syncing`,
  `resolving_conflict`, `remediating`, `merging`, e `waiting_ci`/
  `auto_merge_enabled` quando interrompidas) são normalizadas para `paused` e
  `awaiting_review` com `worktree_in_use=false`/`worktree_reason` limpo,
  preservando worktree/diff/artefatos, `PendingDecision`, `Processed`,
  `ExternalReview.Rounds`, estágio e estado de tarefa reconciliado para
  `paused`, sem chamar engine; runs `running` sem delivery ativo apenas viram
  `paused`. Após normalizar, a retomada é enfileirada automaticamente via
  `EnqueueIfIdle` com revalidação sob lease: `delivery_poll` para PR elegível em
  `manual`/`delegated` com `poll_interval > 0`, reconciliação de PR mergeado
  (`reconcile=merged_pr`) quando cabível (inclusive `auto` com `PRMerged`/
  `merged`), `resume` (`recovery=true`) para estado ativo em `auto` ainda não
  conhecido como mergeado e para os demais casos (sem delivery ativo,
  local/`none`, `poll_interval: 0`). Gates (pausa global `PAUSE`, drain,
  marcador `PAUSE` da run, `aiw:hold` em labels/fonte, dependências pendentes,
  `needs_input`, `waiting_network` e terminais) bloqueiam o enfileiramento e a
  reconciliação, mas a normalização/limpeza de órfãos pode ocorrer para deixar o
  estado consistente. Eventos estáveis e idempotentes na transição efetiva:
  `run.recovered`, `delivery.recovery.interrupted`, `control.operation.recovered`,
  `control.claim.recovered`, `control.lease.recovered`. O tick de delivery em
  `auto` continua só reconciliando PR `MERGED` (sem recuperação de órfãos,
  passagem periódica ou auto-merge de `OPEN`); em `manual`/`delegated` o tick
  chama a recuperação via `EnqueueDeliveryPolls`. `poll_interval: 0` e `--once`
  desligam o loop/tick de delivery, mas o startup e o ciclo principal continuam
  recuperando órfãos.
- Atualização da branch quando a base avança (`delivery.base_update.default_branch`
  para base principal e `.stacked` para pai empilhado aberto; valores `wait`,
  `on_advance`, `when_approved`; ausência/`null`/`{}` mantém o legado):
  `wait` não atualiza e mostra `behind=true`, `reason=wait_policy`,
  `next_condition=policy_change`; `on_advance` atualiza na passagem seguinte;
  `when_approved` exige `reviewDecision=APPROVED` e sem feedback pendente e,
  após push, relê o PR (perda de aprovação grava `approval_dismissed=true` e
  evento `base.update.approval_dismissed`, aguardando `new_approval`). O caminho
  novo faz fetch + merge `--no-ff` no worktree, resolve conflito pelo mecanismo
  existente, exige `test_commands` e `lint_commands` locais (mesmo diff não
  relacionado) e só
  então faz push sem force; falha de execução não envia nada, pausa a run e
  consome a combinação `(head, base)` em `base_update.attempted` (nova passagem
  emite `base.update.rejected` `combination_attempted`/`new_head_or_base` sem
  repetir merge/testes/push); adiamentos (`wait_policy`, `approval_required`,
  `pending_feedback`, `approval_dismissed`, `operation_active`,
  `worktree_behind_pr`, `dirty_worktree`, `worktree_not_aligned`,
  `base_unverifiable`, `lock_busy`) não consomem a combinação e são
  reavaliados. `resume_policy: refresh` sem `base_update` preserva o caminho
  legado; com a chave definida, não dispara `Refresh`/`update-branch`/push para
  base atrasada (continua tratando check de outro head e rerun transitório).
  `run_show` expõe `run.base_update` e `aiw_situation` inclui `base_update` por
  tarefa (`behind`, `base_kind`, `policy`, `status`, `reason`, `next_condition`,
  `approval_dismissed`, `head`, `base`, `attempted`, `updated_at`) lendo apenas
  o `run.json`, sem GitHub; o campo é omitido quando nunca avaliado. Eventos:
  `base.update.applied`, `base.update.deferred`, `base.update.rejected` e
  `base.update.approval_dismissed`; branch que já contém a base não é marcada
  atrasada (detecção por ancestralidade). O comando MCP `sync_branch` mantém o
  contrato atual.
- `delivery_next_poll_at` em `aiw_situation`/`aiw_status` mostra a próxima
  passagem em `manual` e `delegated` (é um hint só da passagem periódica; em
  `auto` não há passagem periódica); `aiw:hold` e `PAUSE` da run impedem a
  passagem periódica e a reconciliação de PR mergeado.
- `delivery_state` (`status`, `owner`, `round`, `review_origin`, `started_at`,
  `reason`, `worktree_in_use`, `worktree_reason`) aparece em `run_show`,
  `runs`, `status`, `report`, `situation` e `aiw status`. Responsáveis:
  `awaiting_review`→`reviewer` (legados `pr_review`/`manual_review` de PR
  normalizados); `fixing`/`answering`/`remediating`/
  `syncing`/`resolving_conflict`/`merging`→`aiw` (worktree em uso);
  `waiting_ci`/`auto_merge_enabled`→`ci`; `needs_decision`/`ready_to_merge`→
  `human`. Em `needs_decision`, sem feedback novo a passagem periódica mantém o
  estado/motivo e retorna `result=needs_decision` sem chamar engine; feedback
  novo reentra o ciclo automaticamente, e itens removidos/resolvidos do PR
  permitem reclassificar. Em `ready_to_merge` (manual), feedback novo volta ao
  ciclo com nova rodada. Estado ativo órfão (sem operação/lease/claim vivo)
  e run `running` interrompida são recuperados para `paused`/`awaiting_review`
  sem tocar no worktree, com retomada automática após o startup/ciclo do daemon
  conforme o modo (`delivery_poll`, reconciliação ou `resume`).
- PR já mergeado em run `paused` com PR conhecido (em `manual`/`delegated`,
  fora dos estados da passagem periódica, ex.: `paused`, `conflict`, `open`,
  vazio, `merged` sem `PRMerged` ou status de modo incompatível; em `auto`,
  qualquer run pausada com PR conhecido, independentemente de `delivery.status`)
  é reconciliado automaticamente pelo daemon no ciclo de `delivery.poll_interval`
  (incluindo o tick imediato de startup/restart), sem `aiw_resume`: a varredura
  consulta apenas o estado do PR e só conclui quando `state == MERGED` (caminho
  terminal `recordPRMerged`/`finishDeliverySuccess`, com write-back e task
  `succeeded`), sem engine, remediação de CI, merge ou alteração do worktree;
  a varredura não grava `delivery_next_poll_at`. Em `auto` não há passagem
  periódica nem auto-merge de `OPEN`; a reconciliação é a única ação do loop de
  delivery, enquanto o startup e o ciclo principal ainda executam
  `RecoverOrphanState`.
  `OPEN`/`CLOSED` sem merge e erro transitório são no-op observável para o
  próximo ciclo; `needs_input` não é reconciliada. Pausa global, drain,
  `PAUSE` da run e `aiw:hold` bloqueiam a varredura, e
  `delivery.poll_interval: 0`/`--once` a desligam junto com a passagem
  periódica. Após a conclusão, `aiw_situation`/`aiw_status` mostram
  `status=succeeded`, `delivery` `merged` e `delivery_next_poll_at` limpo, sem
  consultar o GitHub na leitura.
- Absorção de commits externos na branch do PR: `run_show`/`situation` expõem
  `external_sync` (`status`, `strategy`, `old_head`, `new_head`, `remote_head`,
  `reason_code`, `reason`, `decision`, `analysis_mode`, `summary`, `commits`
  com `sha`/`author`/`email`/`login`/`subject`/`files`/`base`, `artifact`,
  `attempts`, `files`, `conflict_files`, `tests_invalidated`), e em `situation`
  o `reason` do `external_sync` tem precedência nos estados
  `deferred`/`paused`/`failed` sem nova consulta ao GitHub. O head externo é
  absorvido por fast-forward ou merge `--no-ff` sem force/rebase (merge da base
  só é descartado com o trailer `AIW-Base-Merge: base=<sha>`), invalidando
  testes/checkpoints afetados e rodando um rerun único antes de publicar por
  push normal o head absorvido; `Ready`/auto-merge/merge só avançam com o head
  publicado refletido em `status.HeadRefOid`.
- Antes de publicar/testar, commits externos próprios são classificados contra
  `spec.md`/`plan.md` pelo prompt `external-sync` (`DECISION: ABSORB|CONFLICT`
  mais `REASON:`/`SUMMARY:`), com mensagens/autores/diff em bloco delimitado de
  dados não confiáveis, stage `external-sync` com MCP restrita vazia e parser
  controlado (saída inválida/erro do engine = `CONFLICT`/`analysis_invalid`).
  Merge externo que só traz a base vira `ABSORB`/`base_only` sem modelo ou `gh`.
  Proteções fail-closed antes do modelo: `.github/workflows/`
  (`workflow_changed`) e permissão de escrita do autor no host GitHub do
  codebase (`push|maintain|admin`; senão `author_unresolved`/
  `author_permission`). Em `CONFLICT`/pausa de segurança o worktree/HEAD volta
  ao `old_head`, pausa com `ErrDeliveryPending` e não publica nem avança
  merge/auto-merge (nem em `Resume`/`PollDelivery`/`MergePR`). O artefato
  `.aiw-run/external-sync.md` (espelhado em `.aiw/runs/<id>/external-sync.md` e
  em `run.artifacts`) registra decisão, modo, motivo, heads, commits e resumo;
  após `ABSORB` o mesmo resumo chega às etapas seguintes em
  `prompts.Data.ExternalCommitsSummary`/`ExternalSyncPath` (vazio em
  `CONFLICT`/pausa/legado). Eventos: `external.sync.detected`,
  `fast_forward`/`merged`/`base_merge_discarded`, `analysis.absorbed`/
  `analysis.skipped`/`analysis.conflict`, `security.paused`, `deferred`,
  `paused`, `tests_failed`, todos com `provider:"github"`, `strategy`,
  `decision`, `reason_code`, `reason`, `commits` e `summary` quando aplicável.
  Worktree sujo adia com `deferred`/`dirty_worktree` (eventos
  `external.sync.deferred`/`detected`); `PollDelivery` retorna
  `checks_pending` mantendo a elegibilidade, enquanto `MergePR` e `Resume` fora
  de `deliver` retornam `ErrDeliveryPending`. Head mutável tem limite de 5
  heads distintos por ciclo: o 6º pausa com `head_changed_limit` (`attempts`).
  Quando a base já está contida no head real do PR (`status.HeadRefOid`),
  `update-branch` e espera artificial são suprimidos com `ci.refresh.skipped`
  `reason="base_already_in_branch"`; CI verde do head externo publicado é
  reaproveitado. Eventos `external.sync.*` incluem `provider:"github"` e
  `strategy`.
- `delivery.merge: delegated` é inerte em `delivery.mode: local|none`; exige
  GitHub, `Allow auto-merge` no repositório e branch protection/ruleset com
  required reviews na branch base. `aiw doctor` avisa quando esses requisitos
  estão ausentes ou quando a API está inconclusiva.
- Review externo (`external_review: consume|require`) é lido e respondido no
  **host do codebase GitHub**, não na source da tarefa: funciona com Linear,
  Jira, Trello e folder desde que o codebase seja GitHub. Com codebase
  `local`/`unsupported`, esses modos são erro de configuração (detectado em
  `Run`/`Resume`/`MergePR` e no `aiw doctor`); oriente configurar
  `codebase.remote` de um repositório GitHub ou usar `external_review: ignore`.
  Nunca sugira trocar a source da tarefa para GitHub como forma de habilitar
  review externo. Com codebase GitHub, `aiw doctor` mostra
  `reviewer=codebase github (owner/repo)` e `mode=<modo>` e avisa sobre `gh`
  ausente/desautenticado/sem permissão.
- Uma rodada de review externo trata a thread como conversa: cada thread aberta e
  não desatualizada vira **um único** item com todos os comentários em ordem,
  incluindo respostas anteriores do aiw com o rótulo `[resposta do aiw]`. Resposta
  do aiw por último encerra a pendência, exceto se a thread ainda aberta estiver
  em `pending_decision`: aí ela continua aguardando decisão humana registrada via
  CLI/MCP `review-decision` (comentar no PR não registra decisão); resolver ou
  ficar desatualizada no host faz a thread sair do PR e, com leitura completa do
  review, é podada de `pending_decision`. Réplica externa posterior não substitui
  o ID pendente enquanto a decisão não for aplicada.
- O corretor responde por item com
  `ITEM_REPLY: <id> | FIXED|DEFENDED|SKIP | <texto>`. Só `FIXED` e `DEFENDED`
  publicam; `SKIP` fica em silêncio e marca o item como processado; item sem
  `ITEM_REPLY` não recebe resposta e continua pendente (se já aguardava decisão
  humana, permanece em `pending_decision` e bloqueia a entrega). `FIXED` recebe
  `Corrigido em <sha>` após o push; `DEFENDED` não recebe SHA. O `REPLY` global
  deixou de ser fallback e, quando usado, é apenas cabeçalho do comentário
  agregado de itens sem thread publicáveis. A `DECISION` continua única e governa
  testes/commit/push/conflito. Só uma tentativa real de correção (`FIXED` no modo
  normal ou tentativa que falha em engine/testes/commit/push) consome
  `max_fix_rounds`; `NO_ACTION`, `CONFLICT`/`NEEDS_CLARIFICATION` e a triagem no
  limite não contam.
- Depois de `FIXED` com push, o aiw pede nova revisão aos autores de itens `FIXED`
  desta rodada: humanos via `gh pr edit --add-reviewer` em lote; bots via comando
  configurado em `delivery.external_review_bot_commands` como comentário de topo.
  Bot sem comando gera aviso e evento `external_review.rereview` (`status=skipped`),
  nunca bloqueando a entrega. O coordenador configura o mapa pelo fluxo
  `config_preview`/`config_apply`.
- Com `external_reply: auto`, `CONFLICT`/`NEEDS_CLARIFICATION` e o
  limite/triagem que pausa também respondem no PR, deixando explícito que o ponto
  aguarda decisão humana; `auto_unless_conflict` (padrão) e `never` não publicam
  nesses caminhos. `FIXED`/`NO_ACTION` marcam apenas itens com desfecho
  reconhecido (`FIXED`/`DEFENDED`/`SKIP`); itens sem `ITEM_REPLY` e
  conflito/limite **não** marcam e continuam pendentes. Item com motivo
  `decision` que aguarda decisão humana não é reanalisado pela passagem periódica
  nem por `resume`/`aiw_merge` (no `delegated`); feedback novo no PR tampouco
  libera a pendência: só o fluxo `review-decision-preview`/`review-decision` decide
  (`ACCEPT`/`REJECT`/`DEFER`) ou a resolução no PR (leitura completa). Item comum
  sem `ITEM_REPLY` é freado por
  `run.external_review.no_progress[ID]` (teto = `max_fix_rounds` efetivo): cada
  `NO_ACTION` sem desfecho reconhecido incrementa o contador e, ao atingir o teto,
  o item entra em `pending_decision` com motivo `limit`; o freio só barra a
  passagem periódica e a entrada em `pending_decision` (itens fora de
  `pending_decision` ainda são reanalisados por `aiw_resume`/`aiw_merge` com
  `rounds < max_fix_rounds`). Itens em `pending_decision` com motivo `limit`
  saem com orientação válida (`PendingRetry` + saldo) ou por resolução no PR;
  itens `decision` só saem por `review-decision` ou resolução no PR. A numeração
  dos artefatos
  `external-review-round-N.md`/`external-review-feedback-round-N.md` é própria da
  análise (`analysis_seq`), separada de `rounds`; runs antigas derivam o próximo
  número de `max(rounds, maior sufixo) + 1` sem migração manual. Os itens
  pendentes de decisão humana ficam em `run.external_review.pending_decision`
  (`run_show`) e em `external_review_pending` (`aiw_situation`); a contagem é
  `len(...)` e reflete a última passagem do pipeline, sem consulta ao GitHub.
- No limite (`rounds >= max_fix_rounds`), feedback novo (fora de
  `pending_decision`) passa por triagem/resposta no mesmo corretor com instrução
  para não editar código, não rodar testes, não commitar e não fazer push;
  `NO_ACTION`/conflito respondem sem consumir rodada e `FIXED` grava
  `external-review-limit.md`, preenche `pending_decision` e pausa a entrega. Sem
  feedback novo (`allRegistered`), a passagem periódica é curto-circuitada e
  `aiw_resume`/`aiw_merge` mantêm o caminho de limite sem engine.
- Com itens em `pending_decision` bloqueantes (motivo `decision` ou `limit` sem
  orientação válida) e sem feedback novo, a passagem periódica termina pendente
  com o motivo `feedback externo aguardando decisão humana`, sem chamar a engine,
  gastar rodada nem repetir resposta. Review formal e comentário de topo não têm
  thread: descartar o review ou apagar o comentário. Com `max_fix_rounds`
  atingido e sem feedback novo, `aiw_resume` não reanalisa; com feedback novo
  fora de `pending_decision`, faz triagem. Se a publicação da mensagem falhar, a
  passagem periódica não tenta de novo.
- Motivo, poda e liberação (#262): `run.external_review.pending_decision_reasons`
  grava `limit` (limite/freio `no_progress`) ou `decision`
  (`CONFLICT`/`NEEDS_CLARIFICATION`) por item; runs antigas sem o mapa são
  inferidas de forma conservadora a partir de `last_decision`, eventos
  `external_review.limit`/`external_review.conflict`, `delivery.reason` e do
  freio `no_progress`, sem migração manual. Com leitura completa do review, todo
  ID fora da fila aberta do PR (feedback resolvido/apagado ou thread
  resolvida/desatualizada) é podado da lista e do mapa; leitura parcial, erro ou
  ausência de retrato completo preserva `pending_decision`, motivos e
  `PendingRetry` intactos e nunca trata fila vazia como item resolvido (o modo
  `delivery.merge: auto` permanece sem poda). Sem orientação válida, itens
  `limit` continuam bloqueando (nenhum gasto passa do limite); com `PendingRetry`
  e saldo, apenas os itens `limit` são liberados e uma nova passagem (periódica
  ou `resume`) consome o saldo; itens `decision` só saem por
  `review-decision-preview`/`review-decision` ou resolução no PR. Pendência mista
  bloqueia e a mensagem cita apenas os IDs `decision`. As guardas de passagem
  periódica, `resume`/`aiw_merge`/`awaitAndMergePR`, `ready_to_merge`/auto-merge,
  `delivery.poll` e `base_update` (`when_approved`) usam a mesma regra única.
  Quando `aiw guide`/`aiw_guide` não destrava a run, a resposta traz `warning` e
  `review_decision_required` com os IDs `decision`; mostre-os ao humano e
  encaminhe ao fluxo `review-decision-preview`/`review-decision`, nunca tentando
  liberar por comentário no PR.
- Decisão humana por item e emenda de spec/plano (#187): comentário/resposta no
  PR, mesmo com texto de aprovação, **não** é decisão e não altera
  `spec.md`/`plan.md`, `pending_decision` nem `decisions`; a decisão só é
  registrada por CLI/MCP com `preview_id` confirmado. Para run `paused` em
  `deliver` com `external_review: consume|require` e itens em
  `pending_decision`, o fluxo é `aiw review-decision-preview` (MCP read-only
  `aiw_review_decision_preview`) → mostrar preview/diffs/escopo ao humano →
  confirmação explícita → `aiw review-decision --preview-id <rd-...> --confirm`
  (MCP `aiw_review_decision` com `confirm=true`) → daemon ativo enfileira a
  operação dedicada `review_decision`, que aplica sob lease/lock por run e
  revalida o preview antes de enfileirar e de qualquer efeito. O preview valida
  payload (`item_id` único em `pending_decision`, sem decisão prévia,
  `ACCEPT|REJECT|DEFER` com justificativa), lê o review vivo do host, calcula o
  fingerprint `ff-<sha256>` de todo `Feedback`/`Threads`, resolve os itens sem
  mutar estado e persiste
  `<runs_dir>/<run_id>/previews/review-decision/<preview_id>.json` com TTL de
  30 min, uso único, hash canônico `rd-<16 hex>` (inclui conteúdo proposto,
  diffs, escopo/motivo e fingerprint de feedback), `state_fingerprint` e lock
  `.apply.lock`. Com ao menos um `ACCEPT`, o modelo (`prompts/review-decision-preview.md`,
  role `correct`) roda isolado em diretório temporário fora do worktree e devolve
  `scope` (`OK`|`SCOPE_CHANGE`), motivo e conteúdo completo proposto de
  `spec.md`/`plan.md`; os diffs são calculados localmente. O preview não escreve
  no worktree, `.aiw-run`, `run.json` nem `events.jsonl`; o apply nunca chama o
  modelo, grava exatamente os bytes salvos e recusa preview ausente, expirado,
  adulterado, de outra run, com `SCOPE_CHANGE`, fingerprint/feedback alterado
  (`feedback_changed`), leitura do host falha (`feedback_read_failed`) ou hash
  de spec/plano/estado divergente (`preview_invalid`). O apply também aplica
  exatamente os diffs/bytes propostos e em sucesso grava o histórico da emenda
  em `<runs_dir>/<run_id>/amendments/<amd-...>/` (`spec.before.md`,
  `plan.before.md`, `spec.after.md`, `plan.after.md`, `spec.diff`, `plan.diff`,
  `amendment.json`, `amendment.md`), com rollback byte a byte de
  `spec.md`/`plan.md` e sem estado parcial em falha. `REJECT`/`DEFER` saem de
  `pending_decision`, entram em `Processed`, viram `rejected`/`deferred` e
  respondem com a justificativa conforme `external_reply` (`auto` e
  `auto_unless_conflict` publicam; `never` não publica), sem emenda,
  `amendment_id`, histórico ou `decision_resume`. Com `ACCEPT`, o apply grava
  `decisions` (snapshot completo em `decisions[].feedback`), `amendments` e
  `decision_resume` (`phase=pending_correction`, `amendment_id`,
  `accepted_item_ids`, `baseline_head`) antes de acionar o corretor; itens não
  decididos permanecem em `pending_decision` (decisão parcial) e mantêm a
  entrega pendente, sem reanálise/auto-merge mesmo após a retomada dos `ACCEPT`
  concluir. A retomada reutiliza o corretor externo (`prompts/external-correct.md`)
  com a spec/plano emendados, feedback dos `ACCEPT` de `decisions[].feedback`,
  bloco `HumanDecisions` de todo o lote e worktree preservado (inclusive
  alterações não commitadas/untracked, sem reset/checkout/stash/clean), sem
  reexecutar estágios `done` e sem incrementar `ExternalReview.Rounds`/consumir
  `max_fix_rounds` (`external_review.decision_correction` com
  `consumes_max_fix_rounds: false`). Só `FIXED` com `ITEM_REPLY FIXED` para
  todos os `ACCEPT` avança para `validating`; `CONFLICT`,
  `NEEDS_CLARIFICATION`, `NO_ACTION`, veredito inválido/ausente, `FIXED`
  incompleto ou `COMMIT:` inválido após o retry único bloqueiam em
  `correction_blocked` (`last_verdict`/`last_error`, artefato
  `external-review-decision-*.md`, evento
  `external_review.decision_correction_blocked`), sem commit/push/resposta e
  mantendo `decisions[].status=accepted_pending_correction` e os itens fora de
  `pending_decision`. Em `validating`, a validação proporcional roda testes
  (com retry existente) e revisão (`prompts/proportional-review.md`, role
  `review`) do diff `baseline_head → worktree` (incluindo não commitados e
  untracked) contra a spec/plano emendados, sem o diff completo do PR; só com
  testes verdes e `APPROVED` cria commit, faz push, publica respostas `ACCEPT`
  com emenda e `Corrigido em <sha>`, marca `Processed`, grava `fixed_sha` e
  limpa `decision_resume`. Testes falhos, veredito inválido ou bloqueadores vão
  para `proportional_blocked` (`proportional_attempts`, `last_error`, artefato
  `external-review-proportional-blocked.md`, evento
  `external_review.proportional_blocked`) sem commit/push/resposta. Em
  `correction_blocked`/`proportional_blocked`, a passagem periódica não
  reexecuta nem arma auto-merge; `aiw resume` explícito executa exatamente uma
  nova rodada de correção (`correction_blocked`, sem reaplicar emenda e sem
  consumir `max_fix_rounds`) ou exatamente a validação proporcional
  (`proportional_blocked`, sem chamar o corretor), incrementando a tentativa e
  atualizando artefato/evento em nova falha. Enquanto `decision_resume` estiver
  ativo (`pending_correction`, `validating`, `proportional_blocked`,
  `correction_blocked`), qualquer novo preview ou apply de `review-decision` é
  recusado citando `amendment_id`/fase e com `pending_decision`, `decisions` e
  `decision_resume` intactos; itens restantes só podem ser decididos após a
  conclusão/limpeza de `decision_resume`. A recuperação após restart enfileira
  `resume` apenas para fases `pending_correction`/`validating`, respeitando
  pausa/drain/idle. Eventos em `events.jsonl`: `external_review.decision_recorded`,
  `amendment_applied`, `amendment_refused` (`scope_change`, `preview_invalid`,
  `preview_expired`, `feedback_changed`, `feedback_read_failed`, `apply_failed`),
  `amendment_rollback`, `decision_correction`,
  `decision_correction_blocked`, `proportional_approved`,
  `proportional_blocked`, `proportional_resumed`, `decision_items_fixed` e
  `reply_failed`. `run_show` (MCP e `aiw run-show`) e `aiw_situation`
  (`external_review_pending`, `external_review_decisions`,
  `external_review_amendments` e `decision_resume`) exibem decisões
  (ação/motivo/decisor/horário/status/fixed_sha), emendas (decisor/horário/itens/
  escopo/caminho do histórico) e estado da retomada
  (fase/`amendment_id`/tentativas/`last_error`/artefato) sem consultar o host ao
  vivo.
- Feedback de bot (`author.__typename: Bot` ou login terminado em `[bot]`) é
  ignorado por padrão: não entra no prompt, não recebe resposta e não é marcado
  como processado. Só os logins completos listados em
  `delivery.external_review_bots` (trim, case-insensitive) continuam válidos;
  `dependabot` não libera `dependabot[bot]`, e lista vazia ignora todo bot.
- `delivery.reviewers` pede review no PR recém-criado: aceita lista de logins
  de usuários ou o escalar `auto`; times (`org/team`, qualquer `/`) são
  rejeitados. `delivery.reviewers_count` (default 2) só limita o `auto`. O
  pedido ocorre após abrir o PR, só a usuários, e não é refeito em
  resume/correções nem para PR adotado.
- Falha ao pedir review nunca bloqueia a entrega: fica como aviso e evento
  `delivery.reviewers_failed` com `pr_url`, `source`, `reviewers` e `error`.
  No `auto`, o AIW consulta os 100 PRs mergeados mais recentes, usa
  correspondência exata de diretório dos arquivos alterados, conta cada revisor
  uma vez por PR, exclui autor/bots e desempata por login ascendente.
- `aiw doctor` mostra `delivery reviewers: desativado`, `lista=...` ou
  `auto count=N exemplos=...`; seleção inconclusiva é aviso, nunca falha.
  `delivery.reviewers`, `delivery.reviewers_count`,
  `delivery.external_review_bots` e `delivery.external_review_bot_commands` são
  editáveis pelo fluxo `config_preview`/`config_apply`, inclusive o escalar
  `auto`, as listas de logins e o mapa login→comando de re-review de bots.
- Limite de tamanho da entrega (`delivery.max_added_lines`): default `1000`
  linhas adicionadas; `0` explícito desativa o enforcement e negativo é
  inválido. A contagem usa o `.aiw-run/diff.patch` (espelhado em
  `.aiw/runs/<run-id>/`): apenas linhas `+` de hunks, sem cabeçalhos `+++ `/
  `--- `, contexto, remoções, metadados ou binários (`Binary files ... differ`
  e `GIT binary patch`). Arquivos de teste são excluídos: basename `_test.go`,
  `*.test.*` e `*.spec.*`, e qualquer segmento de diretório `test`, `tests`,
  `testdata`, `__tests__`, `spec` ou `specs` (case-insensitive, em qualquer
  nível inclusive na raiz).
- Acima do limite sem `Gates["size"] == "approved"`, a run pausa após
  implement/testes antes do review e revalida no início do `deliver` (inclusive
  correções pós-review e PR existente) antes de qualquer commit/push/criação ou
  atualização de PR. A pausa grava `.aiw-run/delivery-size-blocked.md`
  (espelhado em `.aiw/runs/<run-id>/`) com total, limite, quebra por arquivo e
  instruções, registra `Gates["size"] = "escalated"` em `run.json` (`gate: "size"`
  em `aiw_situation`), emite `delivery_size.blocked` (`added_lines`, `limit`,
  `files`, `artifact`) e mantém o estágio `pending` (não exige aprovação do
  gate de review/deliver no resume). `delivery.max_added_lines: 0` não cria
  artefato, evento nem gate `size`; `size` não é configurável em
  `workspace.gates`.
- Decisão humana para o gate `size`: após confirmação, chame `aiw_approve` com
  `gate: "size"` (ou `aiw approve <run-id> size`) e depois `aiw_resume`/`aiw
  resume <run-id>`. A aprovação persiste em `run.json`, emite `gate.approved`
  (`gate: "size"`) e `delivery_size.approved` (`added_lines`, `limit` da última
  avaliação; fallback: limite efetivo da config e `0`) e vale para todas as
  checagens seguintes da run, inclusive no `deliver`. Alternativamente,
  proponha e execute a divisão manual/coordenador em issues/PRs empilhados via
  `depends_on`/`start_after` (`aiw_set_dependencies`, `aiw_create_issue`); a
  pipeline não cria issues automaticamente.
- `aiw doctor` exibe `delivery.max_added_lines: <N> (ativo)` ou
  `delivery.max_added_lines: 0 (desativado)`; `delivery.max_added_lines` é
  editável pelo fluxo `config_preview`/`config_apply`.
- `delivery.pr_meta` (`fixed|agent`, default `fixed`) e
  `delivery.branch_prefix` (`aiw|type`, default `aiw`) são editáveis pelo fluxo
  `aiw_config_preview` → confirmação humana → `aiw_config_apply` (com o
  `aiw_daemon_restart` separado). Com `pr_meta: agent`, os workers geram
  `.aiw-run/pr.md` e usam título/corpo no commit e no PR; nos demais casos o
  `.aiw-run/pr.json` é obrigatório para commit/PR novo. Sem metadado válido a
  entrega bloqueia (`.aiw-run/delivery-pr-json-blocked.md`, evento
  `delivery.pr_json_blocked`) após uma única regeneração do `pr.json` por run; o
  coordinator não edita esses artefatos, não faz commit/push e reporta
  `delivery.pr_meta_fallback` apenas como diagnóstico de `pr.md` ausente/inválido.
- Branches de run podem ser `aiw/<run-id>` ou `<tipo>/<run-id>` (por exemplo
  `fix/<run-id>`); clean, adopt e merge reconhecem ambas. O modo `type` é
  case-sensitive: `FEAT:`/`Delivery:` caem em `aiw/<run-id>`.
- O coordenador não faz merge direto, push ou deploy. Ele pode enfileirar
  `aiw_merge` após confirmação humana e validações aplicáveis; o merge real é do daemon.
- Workers continuam sujeitos a claims, worktrees, gates e permissões do aiw.
- Operações ficam auditáveis em `.aiw/control/operations/`.
- `aiw_situation` separa `worker_slots` de operações de controle; não interprete
  `workers` como número total de runs. Expõe `control_workers` em `daemon` e
  `capacity` e lista operações `running`/`queued` com `run_id`.
- `aiw_status` inclui `control_operations` (running/queued, até 20, com
  `run_id` e `priority` omitido quando 0) e `control_summary`
  (`active_control_operations`, `queued_control_operations`,
  `control_workers`).
- Por run, `aiw_status` e `aiw_situation` expõem `control_queued_position`,
  `control_queued_action`, `control_queued_operation_id` e
  `control_queued_priority` (omitido quando 0) da primeira operação `queued` na
  ordem canônica (`priority` desc, `requested_at` asc, `id` asc; posição global
  1-based na fila completa via `List(0)`); o limite de 20 de
  `control_operations` é apenas de exibição e não trunca a numeração. Sem
  operação, os campos são omitidos. `running` não entra na contagem e `*` é
  apenas a representação visual do `aiw status`. Prioridade é por operação de
  controle; não há preempção de `running` nem política de justiça/starvation.
- Operações da mesma run nunca rodam ao mesmo tempo; `resume_all` bloqueia
  operações por run apenas durante o enfileiramento das filhas; depois cada
  filha tem o lease da própria run.
- `aiw_runs` esconde tentativas superadas por padrão; use `all=true` apenas para
  histórico.

## Limitações atuais

- Dependências são same-source; cross-source ainda não é suportado.
- Sincronização automática de base cobre estágios pré-implementação com
  worktree limpo; runs com código não commitado ainda exigem decisão humana.
- Prioridade existe apenas por operação de controle (`aiw_resume` com
  `priority`/`aiw_operation_priority`), não por issue/run/config; sem preempção
  de `running` e sem política de justiça/starvation. `aiw:hold` continua sendo
  pausa manual.
- Sem notificações proativas.
- É necessário manter OpenCode e o daemon vivos.
