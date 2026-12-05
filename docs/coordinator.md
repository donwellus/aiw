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
- processa a fila de controle a cada ~1s, inclusive em pausa global;
- é obrigatório para `resume` assíncrono.

## 2. Configure o MCP

```bash
aiw opencode install
```

O comando instala `.opencode/agents/aiw-coordinator.md` e cria/atualiza o
`opencode.jsonc` com o MCP do aiw. Use `--force` para substituir arquivos
existentes e `--global` para instalar em `~/.config/opencode`. O comando
registra:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "aiw": {
        "type": "local",
        "command": ["aiw", "mcp", "--allow-write"],
        "cwd": "."
      }
    }
  }
}
```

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
| `aiw_situation` | snapshot completo: daemon, capacidade, queued, running, paused com gate/blockers, operações, claims e alertas |
| `aiw_status` | resumo, running/queued/paused/needs_input, claims, alertas e pausa |
| `aiw_report` | relatório completo ou `summary_only` |
| `aiw_ci_status` | estado do loop de correção de CI, blockers e feedback |
| `aiw_runs` | runs atuais por tarefa; `all=true` inclui histórico |
| `aiw_run_show` | run + eventos |
| `aiw_events` | eventos recentes |
| `aiw_daemon_status` | heartbeat/atividade e último restart |
| `aiw_operations` | operações assíncronas |
| `aiw_operation_show` | detalhe/resultado de operação |
| `aiw_clean_preview` | prévia do clean |
| `aiw_questions` | perguntas/intake de uma run needs_input |
| `aiw_diff` | diff.patch da run para revisão manual |
| `aiw_config_get` | config redigido com path, hash, daemon ativo e restart_required |
| `aiw_config_preview` | prévia de alteração com diff, hashes, runs ativas e restart_required |

O daemon usa o config do repositório principal. Se `aiw_situation.root` ou
`daemon.root` apontar para `/.aiw/worktrees/`, não inicie/reinicie: isso indica
sessão aberta na worktree errada.

Controle:

| Ferramenta | Comportamento |
|---|---|
| `aiw_pause` | pausa global ou por run |
| `aiw_unpause` | remove somente a pausa global; não retoma runs — confirmação no OpenCode |
| `aiw_resume` | enfileira resume; retorna `operation_id` |
| `aiw_merge` | mergeia PR existente ou entrega local (folder/GitHub sem PR) — confirmação no OpenCode |
| `aiw_daemon_start` | inicia daemon em background usando o root/config do repositório; worktrees AIW são redirecionadas para a raiz principal — confirmação no OpenCode |
| `aiw_daemon_restart` | restart drenado com espera do processo antigo — confirmação no OpenCode |
| `aiw_approve` | aprova gate intake/spec/plan |
| `aiw_release` | libera claim/estado — confirmação no OpenCode |
| `aiw_clean_apply` | exige `confirm=true` + confirmação no OpenCode |
| `aiw_operation_cancel` | cancela operação pendente/em execução |
| `aiw_cancel` | cancela run em andamento, pausada ou needs_input |
| `aiw_answer` | publica resposta na fonte e enfileira rerun (só `needs_input`) |
| `aiw_refine_preview` | prévia read-only do feedback/impacto do refine |
| `aiw_refine` | refina gate pausado; exige `preview_id` e confirmação |
| `aiw_sources` | lista fontes configuradas, fonte ativa e suporte a criação |
| `aiw_prepare_issue` | valida e formata draft de issue; não cria |
| `aiw_create_issue` | cria issue na fonte ativa; exige `preview_id` |
| `aiw_close_issue` | fecha issue com motivo; exige confirmação e cancelamento prévio de run ativa |
| `aiw_hold` / `aiw_unhold` | adiciona/remove `aiw:hold` para pausa manual — confirmação no OpenCode |
| `aiw_set_dependencies` | define/substitui `depends_on` na mesma source — confirmação no OpenCode |
| `aiw_ignore_visual_reference` | dispensa auditável do gate de anexo quando o termo visual é falso positivo; grava marcador e rerun — confirmação no OpenCode |
| `aiw_ci_decision` | decisão humana `FIX_CODE`/`FIX_TEST`/`RETRY_CI` para run pausada em delivery |
| `aiw_config_apply` | aplica preview do config com `preview_id`, `confirm=true` e motivo — confirmação no OpenCode |

### Alteração de config

O coordinator pode alterar apenas campos operacionais do `.aiw/config.yaml`.
O fluxo é sempre:

```text
aiw_config_get
  → mostra config redigido (segredos como <redacted>)

aiw_config_preview {set: {"delivery.pr": true}}
  → mostra diff, base_hash/new_hash, preview_id, restart_required e runs ativas
  → não altera o arquivo

confirmação explícita do humano no OpenCode

aiw_config_apply {preview_id, confirm: true, reason: "..."}
  → lock + backup em .aiw/control/config/backups/
  → auditoria em .aiw/control/config/changes/
  → não reinicia o daemon

aiw_daemon_restart {confirm: true}
  → recarrega o config do disco após o drain
```

- Allowlist: `delivery.*` operacional, `defaults.workers/budget_usd/timeout/
  max_*/claim_ttl`, `workspace.gates.<gate>` e `stages.<stage>.engine|model`.
- Negados: `engines.*` (incluindo MCP/headers/segredos), `telemetry.*`,
  `sources.*`, `intake.*`, `default_source`, `defaults.engine`,
  `workspace.default_repo/test_commands/max_test_concurrency/repo_map` e
  qualquer path fora do config da raiz.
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

## Segurança

- O agente nega `edit`, `shell` e `subagent`.
- `refine`, `close_issue`, `ci_decision`, `unpause`, `merge`, `daemon_start`, `daemon_restart`, `release`, `hold`, `unhold`, `set_dependencies`, `ignore_visual_reference` e `clean_apply` pedem confirmação no OpenCode.
- A criação de issue usa a fonte ativa do daemon; o texto livre precisa ser
  estruturado antes de `prepare_issue`. Campos faltantes só podem ser omitidos
  com `allow_incomplete=true` e `acknowledged_missing` exato.
- Imagens locais vão em `attachments` com `attachments_authorized=true`.
  GitHub faz upload via `gh issue create --attach`; folder copia para
  `tasks/attachments/<task-id>/`.
- O coordinator deve mostrar os paths autorizados no preview; não pode usar
  shell/edit para upload.
- No `requirements`, imagens referenciadas são baixadas para
  `.aiw-run/attachments/`; se faltarem ou falharem, a run fica `needs_input` e
  não gera spec/plano.
- `folder` aceita labels no frontmatter, mas não adiciona/remove labels
  dinamicamente; a seção `## Campos pendentes` é o marcador universal.
- Dependências são resolvidas na mesma source. GitHub usa o marcador
  `<!-- aiw:depends-on #70, #72 -->`; folder usa `depends_on` no frontmatter.
  Uma dependência folder é satisfeita por `done_dir` ou estado `succeeded`;
  GitHub exige run `succeeded` ou PR mergeado. O coordinator vê o bucket
  `blocked` em `aiw_situation` e não precisa usar `aiw:hold` para fases.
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
- `close_issue` exige motivo. Com run ativa, use `cancel_run=true`; se retornar
  `closed=false`, aguarde o cancelamento e tente novamente; não feche issue com
  PR aberto.
- Em falha de CI, o worker de delivery pode corrigir código/testes dentro dos
  guardrails. Se a run pausar, use `aiw_ci_status` para mostrar o blocker e
  `aiw_ci_decision` só após confirmação humana; o coordinator não edita nem
  executa git.
- `clean_apply` também exige `confirm=true` no MCP.
- `manual_review` exige `aiw_diff` antes de `aiw_merge`. `push_failed` não é
  conclusão: a task continua fora de done e o merge pode ser tentado novamente.
- `delivery.pr` define PR no GitHub; folder ignora. Sem PR, o GitHub conclui
  somente após integração local + push verificado.
- O coordenador não faz merge direto, push ou deploy. Ele pode enfileirar
  `aiw_merge` após confirmação humana e validações aplicáveis; o merge real é do daemon.
- Workers continuam sujeitos a claims, worktrees, gates e permissões do aiw.
- Operações ficam auditáveis em `.aiw/control/operations/`.
- `aiw_situation` separa `worker_slots` de operações de controle; não interprete
  `workers` como número total de runs.
- `aiw_runs` esconde tentativas superadas por padrão; use `all=true` apenas para
  histórico.

## Limitações atuais

- Dependências são same-source; cross-source ainda não é suportado.
- Sincronização automática de base cobre estágios pré-implementação com
  worktree limpo; runs com código não commitado ainda exigem decisão humana.
- Sem prioridade por issue; `aiw:hold` continua sendo pausa manual.
- Sem notificações proativas.
- Operações `running` órfãs após crash do daemon exigem recuperação manual.
- É necessário manter OpenCode e o daemon vivos.
