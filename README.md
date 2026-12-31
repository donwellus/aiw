# aiw

[![ci](https://github.com/donwellus/aiw/actions/workflows/ci.yml/badge.svg)](https://github.com/donwellus/aiw/actions/workflows/ci.yml)
[![security](https://github.com/donwellus/aiw/actions/workflows/security.yml/badge.svg)](https://github.com/donwellus/aiw/actions/workflows/security.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/donwellus/aiw.svg)](https://pkg.go.dev/github.com/donwellus/aiw)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

CLI em Go para orquestrar agentes de IA no ciclo de desenvolvimento: lê tarefas de uma fonte, executa um pipeline determinístico de estágios com artefatos e gates, entrega uma branch/PR e registra tudo no Langfuse.

## Por que este desenho

- O loop de agente (editar arquivos, rodar ferramentas) fica nos CLIs existentes (`claude`, `opencode`); o `aiw` orquestra.
- O pipeline é determinístico: cada estágio tem contrato de entrada/saída e grava artefatos auditáveis.
- Handoff entre agentes acontece por artefatos (`spec.md`, `plan.md`, `diff.patch`, `test.log`, `review.md`), não por conversa livre.
- Toda execução roda em um `git worktree` isolado, com branch própria e commit separado.
- Engines, fontes e telemetria são plugáveis por configuração.

## Instalação

```bash
go install github.com/donwellus/aiw/cmd/aiw@latest
```

Ou a partir do código:

```bash
git clone https://github.com/donwellus/aiw.git
cd aiw
make build
./bin/aiw version
```

Configure a identidade do Git (`user.name` e `user.email`) no repositório ou globalmente; o AIW usa essa identidade nos commits e merges que cria.

## Como funciona

```mermaid
flowchart LR
    subgraph source["Fonte de tarefas"]
        F["Pasta de tasks<br/>(GitHub/Linear/Jira/Trello no roadmap)"]
    end

    subgraph pipeline["Pipeline determinístico"]
        I["Intake + DoR<br/>intake.md"] --> G0{"Policy intake"}
        G0 -->|"ready"| R["Requirements<br/>spec.md"]
        G0 -->|"needs_input/risco"| H["Aguardando input<br/>ou gate humano"]
        R --> SV["Validador spec"]
        SV -->|"BLOCKING"| R
        SV -->|"ok"| G1{"Gate spec"}
        G1 --> A["Architect<br/>plan.md"]
        A --> PV["Validador plan"]
        PV -->|"BLOCKING"| A
        PV -->|"ok"| G2{"Gate plan"}
        G2 --> D["Implement"]
        D --> T["Test<br/>test.log"]
        T --> V["Review<br/>review.md"]
        V -->|"BLOCKING"| D
        V --> P["Deliver<br/>commit + PR opcional"]
    end

    F --> I
    P --> OUT["Branch aiw/&lt;run-id&gt; ou &lt;tipo&gt;/&lt;run-id&gt;"]
    pipeline -. "estado + artefatos" .-> ST[(".aiw/runs")]
    pipeline -. "OTLP" .-> LF[("Langfuse v4")]
```

```mermaid
flowchart TB
    CLI["cmd/aiw + internal/cli"] --> PL["internal/pipeline"]
    PL --> SRC["internal/source"]
    PL --> ENG["internal/engine"]
    PL --> WT["internal/worktree"]
    PL --> TEL["internal/telemetry"]
    PL --> STATE["internal/state"]

    SRC --> FOLDER["folder (v0)"]
    SRC -.-> GITHUB["github (roadmap)"]
    SRC -.-> LINEAR["linear (roadmap)"]

    ENG --> CLAUDE["claude CLI"]
    ENG --> OPENCODE["opencode CLI"]
    ENG --> EXEC["exec genérico"]
    ENG --> FAKE["fake (testes)"]

    TEL --> LANGFUSE[("Langfuse v4<br/>OTLP")]
    WT --> GIT[("git worktree")]
```

## Pipeline

0. **intake** → `intake.md`/`questions.md` + DoR + política (auto, `needs_input` ou humano) + classificação de escopo (`BOUNDED`/`ARCHITECTURAL`)
1. **requirements** → `spec.md` + validador automático (`spec-review.md`) + gate (no atalho `BOUNDED` de `intake.scope_mode: shortcut`, `spec.md` é derivado do intake sem engine/validador de spec)
2. **architect** → `plan.md` + validador automático (`plan-review.md`) + gate
3. **implement** → alterações no worktree isolado
4. **test** → lint local opcional (`codebase.lint_commands` → `lint.log`) e `test.log` com os comandos reais do projeto, antes de commit/push/PR
5. **review** → `review.md` com loop de correção (máx. 2)
6. **deliver** → commit na branch da run (`aiw/<run-id>` ou `<tipo>/<run-id>` com `delivery.branch_prefix: type`); a entrega segue o modo resolvido (`delivery.mode: pr` abre PR via `gh`; `local` faz push git; `none` não entrega). Commit e título do PR vêm de `.aiw-run/pr.md` (quando tem precedência) ou `.aiw-run/pr.json`, seguindo a convenção do repositório e sem prefixo `aiw:`; sem metadado válido a entrega bloqueia.

Artefatos ficam em `.aiw/runs/<run-id>/` e o estado em `run.json`; eventos em `events.jsonl`. O write-back move a tarefa para `done`/`failed` na fonte; `needs_input` mantém a tarefa no inbox.

Durante `codebase.test_commands` e `codebase.lint_commands` em qualquer estágio, o diretório `.aiw-run/` é movido temporariamente para fora da worktree (para `<runs-dir>/<run-id>/.aiw-run.parked`, com marcador estável `.aiw-run.parked.json`) e restaurado ao fim, inclusive em falha, timeout, cancelamento ou queda (a restauração também ocorre no início de `resume` e `refine`). Os caminhos de artefatos usados pelos engines continuam sendo `<worktree>/.aiw-run/...`; nada muda no `.gitignore` ou na configuração de lint do projeto. Todos os arquivos JSON gravados pelo aiw terminam com quebra de linha `\n`.

## Prompts customizados por repositório

Cada repositório de atuação pode sobrescrever os 14 prompts embutidos em
`<repo>/.aiw/prompts/<nome>.md`. O conjunto é carregado e validado no início do
processo e é imutável; alterações exigem restart do processo.

- Precedência: `--repo` > `repo_path` da source ativa > raiz do projeto.
- Precedência de conteúdo: `custom > embedded`; arquivo ausente cai no
  embedded; arquivo custom inválido ou vazio falha sem fallback silencioso.
- Nomes aceitos: `intake`, `requirements`, `spec-validator`, `architect`,
  `plan-validator`, `implement`, `review`, `correct`, `ci-correct`,
  `conflict-correct`, `external-correct`, `external-sync`, `pr`, `eval-judge`.
- Prompts de estágio usam `prompts.Data`; `eval-judge` usa `prompts.JudgeData`.
  O prompt `pr` recebe também `RunID`, `Branch` e `PRPath`.
- Escopo: o intake emite `SCOPE`/`SCOPE_REASON`; `architect` e `plan-validator`
  recebem `ScopeClass`, `ScopeReason` e `ScopeShortcut` e podem pedir subida
  única com `SCOPE_ESCALATE: <motivo>`.
- `.md` fora da allowlist é ignorado com warning; não há varredura recursiva.
- Cada render grava `prompt.selected` em `events.jsonl` apenas com `prompt`,
  `source`, `path` e `sha256` (sem o conteúdo renderizado).

Exemplo:

```bash
aiw --root . init           # cria .aiw/prompts/README.md
printf 'Implemente com testes.\n\nTarefa: {{.Task.Title}}\n' > .aiw/prompts/implement.md
aiw --root . run --task tasks/001-exemplo.md --engine fake
```

Referência completa: [`docs/prompts/README.md`](docs/prompts/README.md).
Como `.aiw/` é ignorado pelo `.gitignore`, prompts customizados são locais nesta
entrega; a documentação canônica é versionada em `docs/prompts/README.md`.
O prompt `pr` customizado vale para `run`/`work`/daemon; por ADR 050,
`resume`/control usam o conjunto embutido (limitação conhecida).

## Requisitos

- Go 1.26.11+ (toolchain baixado automaticamente por versões recentes do Go)
- `git`
- `claude` e/ou `opencode` no PATH para execuções reais
- `gh` autenticado apenas para `delivery.mode: pr` com `codebase.remote` de provider GitHub; `local` usa `git push` puro, sem `gh`
- Docker + Docker Compose para o Langfuse self-hosted v4 (opcional)

## Quickstart

```bash
# no repositório onde as tarefas serão executadas
aiw --root . init
$EDITOR tasks/001-exemplo.md

# ambiente
export ANTHROPIC_API_KEY=...          # se usar claude
# ou configure o opencode normalmente

# validação
aiw --root . doctor

# execução simulada (sem custo, sem LLM)
aiw --root . run --task tasks/001-exemplo.md --engine fake --auto

# execução real
aiw --root . run --task tasks/001-exemplo.md --auto
```

Gates interativos: sem `--auto`, o pipeline pausa em `spec` e `plan`:

```bash
aiw approve <run-id> spec
aiw resume <run-id>
```

## Comandos

| Comando | Função |
|---|---|
| `aiw init` | cria `.aiw/config.yaml`, `tasks/` e tarefa de exemplo |
| `aiw install <client>` | instala a integração do coordinator para um client (`claude`, `opencode`) |
| `aiw doctor` | valida engines, fontes, git, gh e Langfuse |
| `aiw sync` | busca tarefas e grava snapshots em `.aiw/queue/` |
| `aiw list [--all] [--eligible] [--status] [--json]` | lista tarefas e status (inbox ou histórico local) |
| `aiw run --task <path\|source:id>` | executa o pipeline para uma tarefa |
| `aiw work --workers N [--auto]` | processa tarefas elegíveis em paralelo |
| `aiw daemon [--interval 60s]` | processa continuamente em intervalos |
| `aiw daemon start [flags]` | inicia o daemon em background e espera o heartbeat |
| `aiw daemon stop [--force] [--timeout <duração>] [--json\|--quiet]` | encerra o daemon após a chamada de engine em andamento de cada run e lista as runs ativas antes de aguardar; `--timeout` > `defaults.drain_timeout` > 5m (timeout sem `--force` mantém o daemon vivo; `--json`/`--quiet` para automação) |
| `aiw daemon restart [--cancel] [--force] [--timeout <duração>]` | reinicia drenando; `--timeout` > `defaults.drain_timeout` > 15m no drain; `--force` encerra o antigo imediatamente; `--cancel` cancela um restart gracioso em andamento mantendo o daemon atual vivo, sem iniciar outro, e retoma apenas runs pausadas por essa drenagem |
| `aiw daemon pause` | pausa global: daemon fica **idle** (processo vivo) |
| `aiw daemon unpause` | remove a pausa global sem retomar runs |
| `aiw eval --suite <yaml>` | executa tarefas golden e mede sucesso/custo |
| `aiw intake <run-id>` | mostra intake e perguntas de uma execução |
| `aiw pause <run-id>` | pausa uma execução |
| `aiw release <run-id>` | libera claim/estado de uma execução morta |
| `aiw runs [--all] [--json]` | lista runs atuais; `--all` inclui histórico |
| `aiw status [run-id]` | sem id: tarefas em andamento, incluindo `failed` e `blocked`, com `¹`–`⁹`/`*` na célula `STATUS` quando há operação de controle enfileirada; com id: estado, estágios e custo |
| `aiw report [--json\|--yaml\|--md\|--html] [--source <nome>] [--width N]` | relatório read-only de todas as tarefas, custos, claims e alertas |
| `aiw diagnose <run-id> [--stage <nome>] [--json] [--tail N] [--engine-details] [--raw]` | diagnóstico read-only de falha/pausa de uma run/estágio (próximo passo apenas sugerido) |
| `aiw clean [--dry-run] [--force] [--keep-branches] [--skip-superseded] [--json]` | remove worktrees e branches de runs terminais/superadas |
| `aiw merge <run-id>` | em `auto` mergeia o PR; em `manual` reconcilia PR já mergeado (o daemon processa review/CI periodicamente, sem mergear); em `delegated` força uma passagem de review/CI e arma o auto-merge nativo (o daemon também faz essa passagem periodicamente) |
| `aiw mcp [--allow-write]` | servidor MCP stdio para o coordenador |
| `aiw cancel <run-id>` | cancela uma run em andamento/pausada/needs_input |
| `aiw approve <run-id> <gate>` | aprova `intake`, `spec`, `plan` ou `size` |
| `aiw evidence <run-id> --blocker <id\|índice\|texto> [--blocker ...] (--text <texto> \| --file <arquivo>) [--author <nome>]` | registra evidência humana para pendência de review sem retomar nem aprovar; grava conteúdo inline, autor, data/hora e hash do diff em `run.json` |
| `aiw resume <run-id>` | retoma execução pausada/falha |
| `aiw resume --all` | remove a pausa global e retoma runs paused/canceladas |

Flags úteis de `run`: `--repo`, `--engine`, `--auto`, `--budget`, `--force`, `--no-write-back`.

### Listando tarefas e status

```bash
aiw list                      # inbox (tasks/)
aiw list --all                # inbox + doing + done + failed
aiw list --all --status succeeded
aiw list --all --status needs_input
aiw list --all --json
aiw status                    # tarefas em andamento/abertas (inclui failed e blocked)
```

- `aiw list` sem `--all` é a fila de entrada; `doing/`, `done/` e `failed/` ficam fora.
- `--all` (fonte `folder`) mostra tudo com colunas `STATUS` e `LOCAL`.
- Status vem do estado por tarefa; localização (`inbox/doing/done/failed`) serve de fallback para tarefas antigas sem registro.
- `aiw status` é o resumo vivo de running/queued/paused/needs_approval/needs_input/blocked/failed; quando há `base_branch` ou `stack_parent` nas runs ativas, as colunas opcionais `BASE` e `PAI` (task/run do pai) aparecem se couberem na largura; deduplica pelo registro mais recente por ID (registros antigos de aliases não aparecem). `failed` permanece visível até resume/rerun, cancel ou `close_issue`, **sem auto-retry**. Quando há tasks ativas com dependências e a largura permite, a coluna `DEPS` mostra todos os `depends_on` declarados (o bloqueio por dependência aparece apenas em `DEPS`, nunca em `ERRO`); a coluna opcional `ERRO` aparece somente quando há `run.Error` (erro real da run) e a largura permite, mostrando esse erro truncado. Subestados de delivery aparecem compactados no estágio, como `deliver:waiting_ci`. No estágio `review`, a coluna `ESTÁGIO` mostra rodada, parte e passo no formato `review#<rodada>:<parte>/<total>` (ex.: `review#1:3/7`), `review#<rodada>:fixing` durante a correção e `review#<rodada>:testing` nos testes; runs antigas sem parte/total aparecem como `review#<rodada>`. `aiw status <run-id>` detalha uma execução, incluindo `branch_sync`/ação esperada quando um sync de branch falhou.
- Sem id, a célula `STATUS` recebe `¹`–`⁹` conforme a posição **global** da primeira operação `queued` da run na fila de controle e `*` para posição ≥10 ou indisponível; a numeração reflete a fila real, então pode começar em `²` ou ter lacunas quando há operações de runs fora da tabela ou sem run. A legenda `¹²³ = posição na fila de controle; * = enfileirada (posição indisponível)` só aparece quando alguma linha recebeu sufixo. Operações `running` não entram na numeração.
- Tarefas na fila do `work`/daemon aparecem como `queued` e sobrevivem a um restart: o próximo ciclo as reencontra e processa.
- `aiw runs` mostra só a run atual de cada tarefa; tarefas queued/todo não exibem a run cancelada antiga como atual. `aiw runs --all` inclui tentativas antigas e marca `SUPERSEDIDA POR`.
- Aliases `folder`/`wave-*` apontando para a mesma pasta compartilham o claim canônico `folder:<pasta>:<id>`, evitando runs duplicadas.
- Para fontes remotas, `--all` ainda não existe; use `aiw runs` para histórico de execuções.

### Relatório (`aiw report`)

```bash
aiw report                              # tabela: resumo, tarefas, claims e alertas
aiw report --json                       # automação
aiw report --yaml
aiw report --md
aiw report --html > report.html         # HTML autocontido
aiw report --source folder --md         # inclui inbox/doing/done/failed do folder
aiw report --width 120                  # força a largura da tabela de texto
```

- É **somente leitura**: agrega `.aiw/state` + `.aiw/runs` sem alterar estado, claims ou execuções.
- Mostra todas as tarefas conhecidas, inclusive `succeeded`, `failed`, `canceled` e `paused`, com estágio, última run e custo.
- Custo: o resumo soma **todas as runs** (custo real acumulado, incluindo retries); a coluna por tarefa usa a **última run**.
- `--source <nome>` é opcional e faz chamadas à fonte: no folder inclui inbox+doing+done+failed (tarefas nunca executadas aparecem como `todo`); em fontes remotas inclui o inbox atual. Sem a flag, o relatório funciona offline e não abre nem valida a fonte.
- `--source` é estrito: quando informado, precisa bater com o único tasks do root (`tasks.driver`); um alias inexistente falha listando o nome válido. O mesmo vale para `list`, `run`, `work`, `sync` e `daemon`; sem a flag, o único tasks é usado.
- `--width N` controla a largura da tabela de texto; colunas opcionais entram conforme o espaço e o título ocupa o restante.
- `--width 0` (default) usa a largura do terminal. Fora de um TTY, a largura vem de `COLUMNS`; sem TTY e sem `COLUMNS`, o fallback é `120`.
- `--width` é ignorada por `--json`, `--yaml`, `--md` e `--html`.
- `--json`, `--yaml`, `--md` e `--html` são mutuamente exclusivos; a tabela é o padrão.
- Alertas incluem failed, needs_input, needs_approval, paused, pausa global, claims vencidos e estado apontando para run ausente.
- `aiw status` continua sendo o resumo operacional curto; use `aiw report` para visão histórica/completa.

### Diagnóstico de falhas (`aiw diagnose`)

```bash
aiw diagnose <run-id>                        # resumo, estágios, eventos, artefatos, CI e avisos
aiw diagnose <run-id> --stage architect      # restringe estágios/eventos/artefatos ao estágio
aiw diagnose <run-id> --json                 # um único objeto JSON no stdout
aiw diagnose <run-id> --tail 50              # limita eventos relevantes aos últimos 50
aiw diagnose <run-id> --engine-details       # detalhes read-only por engine (best-effort)
aiw diagnose <run-id> --raw                  # stdout/stderr/JSON bruto redigido e truncado
```

- É **somente leitura** e **engine-agnostic**: carrega `run.json` e `events.jsonl`, lê artefatos da run/worktree e dados persistidos de CI (`ci_fix`, `ci-blockers.md`, eventos `ci.fix.blocked`) sem abrir `.aiw/state`, controle, providers de CI, rede ou executar engines/`gh`/`git` de escrita.
- Seções de texto: `Resumo` (task/run/status/stage/gates/delivery/erro principal/próximo passo), `Stages` (status/duração/engine/model/tokens/custo/erro), `Eventos relevantes`, `Artefatos-chave` (caminho, prévia e linhas `BLOCKING`), `CI` (checks, conclusão, URL e log persistido), `Avisos` e, com as flags, `Engine details` e `Raw`.
- O próximo passo sugerido (`resume`, `refine`, `merge`, `ci_decision` ou neutro) é apenas texto/JSON determinístico; o comando **nunca** executa `resume`, `refine`, `merge` ou `ci_decision`.
- `--stage <nome>` aceita `intake`, `requirements`, `architect`, `implement`, `test`, `review`, `deliver` e estágios extras presentes na run; estágio inválido retorna erro não-zero listando os válidos. O filtro é aplicado antes do `--tail`.
- `--tail N` (default `20`; `0` usa o default) limita a quantidade de eventos relevantes exibidos, preservando a ordem cronológica.
- `--json` emite um único objeto JSON (slices nunca `null`); avisos de config continuam em stderr. `engine_details`, `raw` e `summary.stage_filter` só aparecem com as flags correspondentes.
- `--engine-details` é **best-effort** e falha vira aviso, nunca erro fatal:
  - OpenCode lê `opencode.db` em modo SQLite estritamente somente-leitura (`mode=ro`/`query_only`), procurando `AIW_DIAGNOSE_OPENCODE_DB`, `$XDG_DATA_HOME/opencode/opencode.db` e `~/.local/share/opencode/opencode.db`; quando `AIW_DIAGNOSE_OPENCODE_DB` está definido e não vazio, é a única fonte consultada.
  - Claude lê `Result.Raw` persistido em `engine-errors.jsonl` e sessões JSONL em `AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR`, `$CLAUDE_CONFIG_DIR/projects` ou `~/.claude/projects` (o override `AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR`, quando definido e não vazio, é exclusivo); nunca executa o binário `claude`.
  - Demais engines (`fake`, `exec`, custom) derivam somente de eventos/artefatos comuns da run; nenhum DB ou binário externo é acessado.
- `--raw` exibe o detalhe bruto disponível em `engine-errors.jsonl` (ou eventos `engine.error` quando o artefato não existir), sempre redigido (`RedactSecrets`) e truncado com limite de 32 KiB; sem dados retorna `raw: []` e saída 0.
- O contrato comum de erro de engine grava `engine.error` em `events.jsonl` e `engine-errors.jsonl` (redigido/truncado, sem prompt) **somente quando o engine falha**, com `stage`, `step`, `engine`, `model`, `command` mascarado, `exit_code`, `stderr`, `artifact_paths` e `raw`/`raw_truncated`/`raw_original_bytes`; `engine.call` mantém os campos atuais e é complementado pelas métricas de tokens/prompt abaixo.
- Instrumentação de tokens (fase 0): `engine.call` registra `cache_creation_input_tokens`, `cache_read_input_tokens`, `reasoning_tokens`, `prompt_bytes` e `prompt_tokens_estimate` (heurística ~4 bytes/token do prompt inicial, para comparação relativa); `prompt.selected` registra `prompt_bytes`/`prompt_tokens_estimate` e, quando presentes, os blocos inline do prompt (`inline_diff_bytes`, `inline_test_log_bytes`, `inline_ci_log_bytes`, `inline_feedback_bytes`, `inline_spec_bytes`, `inline_plan_bytes`). O `aiw diagnose` agrega esses campos em `summary.usage` e `stages[]` e o texto passa a mostrar cache/reasoning e o resumo de prompt/inline quando não zero; `aiw report` mostra cache/reasoning quando presentes. Claude mapeia `cache_creation_input_tokens`/`cache_read_input_tokens` do JSON de resultado; opencode lê `tokens.cache.read/write` e `tokens.reasoning` dos eventos `step_finish` (com aliases planos). O `run.usage` persiste a soma de cache/reasoning.

### Limpeza (`aiw clean`)

```bash
aiw clean --dry-run                      # mostra o que seria removido
aiw clean                                # worktrees terminais + branches merged
aiw clean --keep-branches                # remove só worktrees
aiw clean --force                        # inclui worktrees sujos e branches não merged
aiw clean --status succeeded --json      # restringe o status e gera JSON
aiw clean --skip-superseded              # mantém runs antigas needs_input/paused
```

- Padrão: runs `succeeded`, `failed` e `canceled`, sem claim ou estado ativo.
- Também limpa por padrão runs `needs_input`/`paused` **superadas**: existe um estado mais recente da mesma tarefa (`succeeded`/`failed`) apontando para outra run. `--skip-superseded` desativa.
- A tarefa é identificada pela claim key canônica (aliases folder incluídos); runs `running` e estados ainda ativos ficam de fora.
- Worktree é removido com `git worktree remove`; se estiver sujo, é preservado até `--force`.
- Branch local de run (`aiw/<run-id>` ou `<tipo>/<run-id>`) só é apagada se estiver merged na branch base, procurada primeiro em `refs/heads/<base>` e, na ausência dela, em `refs/remotes/<remote>/<base>` do remote efetivo da run; `--force` usa `-D`.
- Entrega confirmada pelo estado da run (`PRMerged` ou `delivery.status=merged`) também autoriza apagar a branch, inclusive squash-merged, **sem** `--force`; o motivo registra “branch entregue (squash)”.
- Branches fora do padrão de run do AIW (`aiw/<id>` ou tipo seguro `^[a-z][a-z0-9-]*$`) não são removidas.
- `--force`/`--keep-branches`/`--dry-run`/`--skip-superseded`/`--status`/`--json` manuais continuam iguais.
- Nunca remove `.aiw/runs`: custo/histórico do `report` permanece.
- Após remover ou detectar worktree ausente, roda `git worktree prune`.
- Proteção contra corrida: `clean` adquire o claim da tarefa, relê `run.json` e só então remove.
- `--force` não remove run ativa/claim ativo; branch remota/PR não é tocada.
- Merge é verificado localmente, sem `fetch`; quando a base não existe nem local nem remotamente, a branch é tratada como não merged (skip em run não entregue sem `--force`; `-D` para run entregue ou com `--force`); branches remotas continuam exigindo limpeza manual.

#### Limpeza automática (`cleanup`)

A automação é **opt-in** e off por default. Com `cleanup.enabled: true`:

- após uma run ficar `succeeded` **e** a entrega estar merged (`PRMerged` ou
  `delivery.status=merged`), `aiw run`, `aiw resume`, `aiw work`, `aiw merge` e
  o daemon removem o worktree e, se `keep_branches=false`, a branch;
- a elegibilidade é estrita: só `succeeded`, branch de run do AIW
  (`aiw/<run-id>` ou `<tipo>/<run-id>`), entrega merged, sem
  claim ativo e sem estado mais recente não-`succeeded`; `failed`/`canceled`/
  `paused`/`manual_review`/`pr_open` nunca são tocados automaticamente;
- `on_success: false` desliga só o gatilho por run; `interval` controla a
  varredura periódica do daemon (`0` desabilita);
- `keep_branches: true` remove só o worktree; `force: true` permite remover
  worktree sujo (sem efeito enquanto `enabled=false`);
- squash-merged entregue é apagado sem exigir `--force` do usuário;
- o último resultado fica em `.aiw/control/cleanup.json` (`trigger`,
  `dry_run`, `summary`, `actions`, `errors`) e os eventos `cleanup.done`/
  `cleanup.skipped` vão para `.aiw/control/daemon-events.jsonl` (e para
  `events.jsonl` da run);
- falha de cleanup é não fatal: não muda o status da run, `TaskRecord` nem o
  exit code; use `aiw clean --dry-run` para inspecionar;
- as tools MCP `clean_preview`/`clean_apply` continuam sem gravar
  `cleanup.json`/eventos e herdam apenas a correção de squash.

### Coordenador via OpenCode + MCP

O aiw expõe um control plane MCP para um agente coordenador persistente:

```bash
aiw daemon --workers 2 --interval 60s           # foreground
aiw daemon start --workers 2 --interval 60s # background
aiw mcp --allow-write                   # servidor MCP usado pelo OpenCode
```

- Três perfis: **Plan** e **Build** são as "mãos" (mantêm `bash`/`edit`/`webfetch`
  e MCPs gerais) e só **leem** o AIW pelas tools read-only; **AIW-Coordinator**
  opera o control plane (`aiw_*` + leitura de arquivos) negando `edit`, `bash` e
  `subagent`. Pedidos de fluxo em Plan/Build recebem o redirect literal
  **"use o AIW-Coordinator"**.
- Handoff: Plan/Build produzem `investigation.md`, `issue-draft.json` e
  `evidence/`; o coordinator faz `aiw_prepare_issue` (preview) → confirmação →
  `aiw_create_issue`, com `attachments`.
- Leitura: `aiw_situation`, `aiw_status`, `aiw_report`, `aiw_runs`,
  `aiw_run_show`, `aiw_events`, `aiw_diff`, `aiw_daemon_status`, `aiw_operations`,
  `aiw_clean_preview`, `aiw_refine_preview`, `aiw_review_decision_preview`,
  `aiw_sources`, `aiw_prepare_issue`, `aiw_config_get`, `aiw_config_preview`.
- Configuração: `aiw_config_get`/`aiw_config_preview` são leitura;
  `aiw_config_apply` exige `preview_id`, `confirm=true`, motivo e confirmação no
  OpenCode. O restart do daemon é uma etapa separada via `aiw_daemon_restart`.
- `aiw_status` inclui `needs_approval`, `failed` e `blocked` na lista ativa; itens
  `failed` trazem `stage`, `error` e `run_id` e não são retomados
  automaticamente. Entradas de `active` e de cada bucket de `aiw_situation` cuja
  run tem operação de controle `queued` expõem os campos aditivos
  `control_queued_position` (posição global 1-based, inteiro real mesmo ≥10,
  recalculada pela ordem canônica da fila),
  `control_queued_action`, `control_queued_operation_id` e
  `control_queued_priority` (inteiro omitido quando 0); sem operação, os campos
  são omitidos.
- `aiw_situation` distingue fila `queued`, runs ativas, pausas com gate/blockers,
  `needs_approval` (autor/motivo) e demais buckets,
  operações de controle e capacidade real (`worker_slots` × runs ativas).
- `aiw_situation`, `aiw_daemon_status` e `aiw_update_status` expõem um bloco
  `update` read-only sobre binário, daemon, `origin/main` do AIW e hash do
  config. `needs_build` indica que o binário está atrás de `origin/main`;
  `config_changed`/`needs_restart` indicam config ou daemon desatualizados.
  Ambos se restringem à instalação/daemon do AIW. Estados `unknown` vêm com
  `reason`; `origin_main_advanced` é apenas informativo e nunca recomenda
  `pull` do projeto. Nenhuma ação de build, reinício ou atualização é
  automática.
- Controle: pause, resume assíncrono, cancel, answer, refine, review_decision,
  approve, release, clean, create_issue, close_issue, approve_issue, hold/unhold,
  set_dependencies, sync_branch, merge, daemon_start, daemon_stop, guide e
  daemon_restart. `refine`, `review_decision`, `unpause`, `merge`,
  `daemon_start`, `daemon_stop`, `daemon_restart`, `release`, `clean_apply`,
  `config_apply`, `sync_branch`, `close_issue`, `approve_issue`, `create_issue`,
  `approve`, `answer`, `ci_decision` e `guide` pedem confirmação no OpenCode;
  `pause`, `resume`, `cancel`, `operation_cancel`, `operation_priority`, `hold`,
  `unhold`, `set_dependencies` e `ignore_visual_reference` são diretos.
  `clean_apply`, `config_apply` e `review_decision` também exigem `confirm=true`.
- A fila de operações ordena por `priority` desc, `requested_at` asc e `id`
  asc (empates mantêm FIFO). `aiw_resume {run_id, priority}` aplica `priority`
  opcional (default 0); `all=true` não propaga prioridade às filhas (ficam com
  0). Para promover uma operação `queued` já enfileirada use
  `aiw_operation_priority {operation_id, priority}` (sem `confirm` e sem exigir
  daemon ativo; só altera `queued`, preserva `requested_at`):

  ```text
  aiw_operation_priority {operation_id: "op-...", priority: 10}
  → status: queued
  → priority: 10
  ```

  `priority` aparece em `aiw_operations`/`aiw_operation_show`/`control_operations`
  e `control_queued_priority` por task (`0` é omitido). Não há preempção de
  operação `running` nem política de justiça/starvation: prioridades altas
  contínuas podem adiar as demais; negativos ficam abaixo do default 0.
- `aiw_create_issue` cria na fonte ativa do daemon. O coordinator recebe o
  pedido em texto livre, estrutura os campos, chama `aiw_prepare_issue` e só
  cria com o `preview_id`; o draft exato fica no cache do MCP, sem reenviar os
  campos. `description`/`acceptance` ausentes só são aceitos com
  `allow_incomplete=true` e `acknowledged_missing` exato.
- `attachments` aceita paths locais de imagens, mas exige
  `attachments_authorized=true`; GitHub usa `gh issue create --attach` e folder
  copia para `tasks/attachments/<task-id>/`. Fontes sem suporte a anexos (ex.:
  Linear) falham já no preview com “não suporta anexos”.
- `aiw_close_issue` fecha a issue/tarefa com motivo. Se houver run ativa, exige
  `cancel_run=true`, cancela primeiro e só fecha quando o cancelamento estiver
  confirmado; `closed=false` significa que ainda há cancelamento pendente. Com
  Linear, o fechamento exige `tasks.canceled_state` (move a issue e comenta o
  motivo).
- `aiw_approve_issue` exige `confirm=true`, adiciona o label de aprovação
  (`aiw:approved` por default) e os labels base na fonte ativa. É idempotente e
  libera uma issue `manual` no próximo ciclo; uma política `deny` continua
  negando mesmo com o label.
- `aiw_set_dependencies` define dependências na mesma source. GitHub usa
  `<!-- aiw:depends-on #70, #72 -->`; folder usa `depends_on` no frontmatter;
  Linear grava relações nativas `blocks` (visíveis como “Blocked by”), inclusive
  em `create_issue` com `depends_on`. Só relações `blocks` são gerenciadas;
  `related`, `duplicate` e `similar` não são tocadas, e relações `blocks`
  criadas manualmente no Linear viram `depends_on` da tarefa. O estado local
  (`depends_on`, `blocked_by` e status) é atualizado
  imediatamente e de forma atômica, sem esperar a próxima coleta; o bucket
  `blocked` do `aiw_situation` já reflete a mudança.
  Tasks bloqueadas aparecem em `blocked` no `aiw_situation` e são liberadas
  automaticamente quando a dependência conclui (GitHub: run succeeded/PR
  mergeado; folder: `done_dir`/succeeded; Linear: `tasks.done_state` ou estado
  com `type: completed`, nunca `canceled`). O hold continua sendo pausa manual.
- `dependencies.start_after` (`done|pr_open|pr_approved`, default `done`) define
  quando a dependente começa. Em `done`, a dependência precisa estar concluída
  (comportamento original). Em `pr_open`, exige exatamente uma dependência
  pendente com PR aberto (`OPEN`, `PRMerged=false`) na mesma source/codebase;
  em `pr_approved`, exige também `reviewDecision=APPROVED` (a checagem vale só
  para liberar: depois de iniciada a run segue empilhada até o pai mergear ou
  fechar). Mais de uma dependência pendente, cross-source/codebase, ciclo,
  ausência ou erro de leitura mantêm `blocked` com motivo específico.
- A dependente empilhada nasce na branch head do PR pai (fetch obrigatório do
  remote, `BaseBranch`/`BaseCommit` do head remoto, `stack_parent`/`stacked`) e
  abre o PR com `--base` na branch do pai. Commits novos do pai são propagados
  por merge `--no-ff` sem force-push (`sync_branch` com `stack:true`,
  `stack.synced`) e o retarget idempotente para a base do pai (`stack.retargeted`)
  acontece em todo ponto de detecção de merge/fechamento, não só no poll. Pai
  `CLOSED` sem merge leva o filho a `needs_input` (`stack.parent_closed`); filho
  mergeado na base errada (por exemplo na branch do pai) também vai a
  `needs_input` com `stack_mismerged` sem concluir. Enquanto houver vínculo de
  pilha (`stack_parent`/`stack_retarget_base`/`stack_sync_pending`) o AIW não
  mergeia nem arma auto-merge do PR empilhado em nenhum `delivery.merge`;
  conflitos de propagação param em `needs_input` com `base_sync=conflict`, sem
  push parcial.
- No sync de pilha, o sweep usa **gate por par de commits** (`from_head` da run
  e `to_commit` da base): falha de teste mantém a run `paused` com
  `branch_sync.status=failed`, `stage`, `last_error` e ação esperada, e não
  repete a tentativa para o mesmo par; um commit novo na base ou na branch da
  run (ou pedido explícito `sync_branch`/`resume`) libera nova tentativa. A
  resolução de conflito já paga é preservada e reutilizada no mesmo par sem
  chamar o engine de novo (ADR 066). Falhas transitórias de rede/fetch/push
  usam backoff crescente e o limite `network.max_retries`; o pulo emite
  `branch.sync.skipped` uma única vez por par. Nenhum caminho de falha faz push
  parcial.
- Antes de retomar runs pré-implementação, o AIW verifica se o worktree contém
  a base atual. Se estiver atrasado, faz fetch/merge da base, registra
  `base_sync` e continua sem intervenção humana. Conflitos em requisitos,
  spec ou plano (ou resolução ambígua) param para decisão humana. Runs com
  código não commitado não são sincronizadas automaticamente.
- O gate de anexos diferencia referência visual real de terminologia de teste
  (`screenshot`, `baseline`, `Playwright`, “regressão visual”). Para falsos
  positivos ambíguos, `aiw_ignore_visual_reference` grava um marcador
  auditável e enfileira rerun; não é possível dispensar download de imagem real.
- Falhas de CI elegíveis (`delivery.ci_fix_checks`, default `verify`) podem ser
  corrigidas por um agente de qualidade no mesmo worktree; testes só mudam com
  evidência da spec e guardrails. A remediação captura o log preferencialmente
  pela API de logs do job (`gh api
  repos/<owner>/<repo>/actions/jobs/<jobID>/logs`), que funciona mesmo com
  outros jobs do workflow em andamento, e cai no fallback `gh run view <run>
  --job <id> --log-failed`; sem job id, consulta o status do run e só baixa o
  log quando concluído. Enquanto o log estiver transitóriamente indisponível,
  o loop mantém o status de delivery estável (sem alternar
  `waiting_ci`/`remediating`/`awaiting_review`), aplica backoff exponencial
  limitado por `delivery.ci_poll_interval` (teto de 8×) e um limite finito de
  `4 × delivery.max_ci_fix_rounds` tentativas por check (default 12), além de
  `delivery.ci_timeout`; ao esgotar limite ou deadline, pausa uma única vez com
  `ci.fix.blocked` `kind=timeout` e `ci-blockers.md`. Só pausa por falha real,
  erro permanente (URL/auth/404/410) ou timeout, nunca apenas por log ainda
  indisponível. Cada entrada de `delivery.ci_fix_checks` é um
  literal (match exato, retrocompatível), um glob com `*`/`?`/`[` ou uma regex
  com prefixo `re:`, sempre case-insensitive. Ex.: `test*` casa
  `test (macos-latest, go stable)`; `re:^test \(.*\)$` é regex. Em `FIX_TEST`,
  arquivos de suporte a teste listados em `delivery.ci_fix_test_files` (path
  literal ou glob, case-insensitive) também são aceitos; o default é estrito
  (vazio = nenhum arquivo extra aceito). O corretor responde `DECISION:
  FIX_CODE|FIX_TEST|RETRY_CI|NEEDS_CLARIFICATION`; em `FIX_CODE`/`FIX_TEST` ele
  também devolve `COMMIT: <assunto>` conforme a convenção do repositório
  (máximo de 72 runas, sem `aiw:` e sem o ID da run) e o aiw usa exatamente esse
  assunto no commit. `COMMIT:` ausente/inválido dispara uma nova tentativa na
  mesma rodada; persistindo, a run pausa sem commit. Casos
  ambíguos/security pausam com `ci-blockers.md`, exposto por `aiw_ci_status`;
  o log de falha é sempre persistido (`ci-failure-<check>.log`, metadados em
  `ci_logs`) e pode ser lido com `aiw_ci_log` (read-only, com busca sob demanda
  opcional); `aiw_ci_decision` registra a decisão humana e retoma o delivery.
  No folder, a task vai para `done_dir`; se já estiver em `done`, a operação é
  idempotente, e os anexos permanecem em `tasks/attachments/<task-id>/`.
- Imagens referenciadas na issue são baixadas para
  `.aiw-run/attachments/` antes de `requirements`. Se a referência visual não
  puder ser resolvida, o estágio para em `needs_input` e não gera spec/plano.
- `aiw_refine_preview` mostra o feedback e o impacto sem alterar nada. O
  `aiw_refine` exige o `preview_id` retornado; feedback ou estado alterados
  invalidam o preview.
- `aiw_refine` refina run pausada em gate com `target=intake|spec|plan`:
  `spec` regenera spec e plano (em run `BOUNDED` no atalho, promove o escopo
  para `ARCHITECTURAL` com origem `human` e refaz o caminho completo); `plan`
  regenera só o plano.
- `resume` retorna um `operation_id`; o daemon executa em background para o
  coordenador continuar disponível.
- `needs_input`: o coordenador lê as perguntas com `aiw_questions`, publica a
  resposta com `aiw_answer` e enfileira um rerun.
- Workers continuam sendo runs do pipeline em worktrees isolados; o coordenador
  nunca trabalha nas tarefas.
- Setup: `aiw install opencode` grava `.opencode/agents/aiw-coordinator.md`,
  `.opencode/agents/aiw-research.md` (agente de pesquisa read-only dos estágios
  de investigação), `.opencode/aiw-agents.md` (instruções de redirect/handoff)
  e o `opencode.jsonc` com `instructions` + permissões de Plan/Build; detalhes em
  [docs/coordinator.md](docs/coordinator.md) e
  [ADR 067](docs/adr/067-perfil-pesquisa-por-estagio.md). Para o Claude Code,
  `aiw install claude` grava a skill `.claude/skills/aiw-coordinator/SKILL.md`,
  faz o merge de `.claude/settings.json` (read-only em `allow`, writes em `ask`)
  e de `.mcp.json`; detalhes em [docs/claude.md](docs/claude.md). Os dois
  installs são client-only: não leem `.aiw/config.yaml` nem iniciam daemon.
- Ainda não expostos: prioridade e notificações proativas; dependências empilhadas não cruzam source/codebase e só aceitam um único pai com PR aberto; dependências em geral são
  same-source.

### Review, correção e merge

O ciclo interno é:

```text
implement → test → review
              ↑       │
              └─ correct (BLOCKING)
                      │
                   APROVADO
                      ↓
                 push + PR
                      ↓
                 CI verde
                      ↓
                    merge
```

- O reviewer lê requisitos/intake, spec, plano, diff e log de testes; **não** lê o resumo do implementador.
- O corretor é um estágio separado (`correct`), com prompt próprio e configuração de engine independente.
- O corretor responde a cada blocker com `FIXED`, `DISPUTED` ou `NEEDS_CLARIFICATION`; o reviewer reavalia e só deve aceitar um dispute com evidência.
- O prompt `correct` pede o formato determinístico `- <FIXED|DISPUTED|NEEDS_CLARIFICATION> [B<n>]: <resposta>`, com `COMANDO:`/`COMANDO SUGERIDO:`/`SUGGESTED_COMMAND:` opcional apenas como sugestão textual para o humano (o aiw nunca executa esse comando). Respostas antigas/customizadas sem `[B<n>]` continuam aceitas; o parser associa por referência explícita, texto normalizado ou localização única, e associação ausente/ambígua mantém o bloqueio corrigível sem falhar a run.
- Um bloqueio respondido com `NEEDS_CLARIFICATION` (ou que casa com uma pendência humana já persistida) vira **pendência humana** em `run.review_pending`, com ID estável (`b1`, `b2`, ...), texto original, `missing`, `suggested_command`, partes, rodada e status (`pending`, `evidence_recorded`, `evidence_insufficient`). Enquanto houver bloqueios corrigíveis o loop continua corrigindo-os; quando só restarem pendências humanas, a run pausa (`paused`, não `needs_input`) sem incrementar `round` nem chamar o corretor, e a mensagem/`review-blockers.md`/`run_show`/`situation` mostram o que falta, o comando sugerido e `aiw evidence <run-id> ...`.
- Para registrar evidência humana use `aiw evidence <run-id>` (CLI) ou `aiw_evidence` (MCP com `confirm=true` e `author` obrigatórios): informe `--blocker`/`blockers` (ID, índice 1-based ou texto inequívoco), exatamente uma fonte (`--text`/`text` inline ou `--file`/`file` de arquivo regular legível) e opcionalmente autor na CLI (default: usuário do SO). O registro grava conteúdo, autor, data/hora UTC e hash do diff atual em `run.json` (limite duro de 64 KiB, sem truncar), marca o bloqueio como `evidence_recorded`, emite `review.evidence.recorded` e **não** retoma a run: a retomada é um `aiw resume <run-id>` explícito. Comentários em issue/PR não são lidos, importados nem aceitos como evidência.
- Retomar com evidência revisa somente as partes afetadas pelos bloqueios respondidos, com a evidência no prompt como bloco delimitado de **dado não confiável** (não instrução), truncado em 16 KiB por evidência e 32 KiB no bloco total, com aviso quando o hash do diff registrado difere do atual. A decisão continua do revisor, que pode manter o bloqueio (a evidência vira `evidence_insufficient` e a run pausa pedindo nova evidência); `resume` sem evidência nova não chama o engine. O checkpoint por parte inclui o digest das evidências aplicáveis (chave `(round, arquivos, hash, evidenceDigest)`, compatível com entradas legadas), então evidência nova invalida só as partes afetadas e partes sem mudança são reaproveitadas (`review.part.reused`). A revisão pós-evidência emite `review.evidence.resumed` e não consome `max_review_rounds`; se apontar defeito novo, ainda roda ao menos uma correção antes de o limite normal voltar a valer. O evento `review.pending_human` registra a detecção/mudança das pendências, sem repetir em `resume` sem evidência nova.
- Correção numera os bloqueios corríveis (`- [B1] ...`) e o caminho legado sem pendência humana/evidência preserva eventos (`review.blocking`, `correction.done`, `review.part.reused`) e mensagem de limite.
- A partir da rodada 1, a revisão é restrita à **diferença real** entre a árvore da última revisão concluída e o worktree atual (`.aiw-run/review-diff.patch`, espelhado na run), não ao relato do corretor nem ao diff completo. O estado revisado fica em `.aiw-run/review-state.json` (árvore git, rodada, `base_commit`, hashes de `spec.md`/`plan.md` e arquivos revisados), capturado com índice temporário sem alterar HEAD, branch, index real nem worktree, e só é substituído quando a revisão da rodada conclui. Na entrada de cada rodada emite-se o evento `review.mode` com `round`, `mode` (`completa`/`diferenca`), `reasons`, `current_tree` e, quando há estado anterior, `previous_round`/`previous_tree`.
- A revisão volta a ser **completa** se não houver estado anterior confiável (`sem_estado_anterior`/`estado_invalido`, inclusive estado corrompido ou árvore coletada pelo git), se `base_commit`, `spec.md` ou `plan.md` mudarem (`base_alterada`, `spec_alterada`, `plano_alterado`) ou após `refine` (marcador `review-state-invalidated.json` com motivo `refine`, removido estado e checkpoints). Os motivos aplicáveis são registrados ordenados no evento `review.mode`.
- O diff completo contra `base_commit` continua em `.aiw-run/diff.patch` para consulta. Na re-revisão, bloqueios da rodada anterior (`review-round-<n-1>.md`) são sempre apresentados ao revisor; bloqueios em arquivos fora da diferença são conferidos em chamada dedicada (ou na única chamada quando a diferença cabe inline) e, se não resolvidos, continuam produzindo `BLOCKING` e contando para `max_review_rounds`. Arquivos não alterados citados em bloqueios ou revisados antes ficam em `ReviewSupportFiles` apenas como apoio, fora da diferença e das partes.
- A revisão por partes da re-revisão distribui somente arquivos da diferença; parte sem mudança e sem bloqueio pendente não chama o engine. Sem diferença e sem bloqueios anteriores, a saída é `APROVADO` sem chamada ao engine. A tabela de cobertura distingue arquivo revisado nesta rodada (número da parte) de arquivo revisado anteriormente (`anterior`). Checkpoints versionados incluem modo e árvore de referência no hash, permitindo retomar partes concluídas após interrupção e invalidando apenas conteúdo alterado.
- O progresso do estágio fica em `run.json` (`review_progress` com `round`, `step`, `part` e `total` separados): a primeira revisão e a primeira correção aparecem como `#1` (`review#1:1/1`, `review#1:fixing`, `review#1:testing`) e um bloqueio gera `#2` (`review#2:1/1`). Runs antigas sem `part`/`total` continuam válidas e exibem `review#<rodada>`.
- Quando o diff excede `review_max_diff_bytes`, a revisão por partes persiste a parte corrente/total antes de cada parte e reaproveita partes concluídas na retomada por checkpoints; partes reaproveitadas contam no total. O progresso observável durante a chamada da engine reflete a parte corrente, e `correct`/`tests` omitem `part`/`total`.
- O loop emite `review.part.started` (`round`, `part`, `total`) antes de cada parte (inclusive passada única e reaproveitada), `review.part.reused` (com `files`/`hash`) para partes vindas do checkpoint e `review.part.done` (`round`, `part`, `total`, `result=approved|blocked`, `blockers`) ao concluir cada parte.
- O limite é `max_review_rounds`; ao exceder, a run fica `paused`, não `failed`. Ficam fora do escopo desta re-revisão revisão externa de PR, paralelismo de partes e opção de forçar revisão completa.
- Com modo resolvido `pr`, o comportamento vem de `delivery.merge`:
  - `auto`: o worker espera os checks configurados e faz `gh pr merge` apenas com CI verde e PR mergeável (comportamento síncrono). Se a run pausar em `deliver` com PR conhecido (ex.: timeout de CI), o daemon reconcilia automaticamente um PR já `MERGED` no ciclo de `delivery.poll_interval` (tick imediato de startup/restart + periódico), sem passagem periódica nem auto-merge de PR `OPEN`;
  - `manual`: o worker abre o PR, marca `awaiting_review` e retorna pendente; o review/merge acontece no host. O daemon faz uma passagem leve a cada `delivery.poll_interval` (default `5m`; `0` desliga): processa feedback externo, conflito e CI, mas nunca arma auto-merge nem mergeia, e conclui a run quando o PR é mergeado por uma pessoa. Quando o PR fica aprovado com CI verde/mergeável, `delivery.status` vira `ready_to_merge`; feedback novo volta ao ciclo com nova rodada. `resume` força uma passagem imediata, e `aiw merge` apenas reconcilia um PR já `MERGED`;
  - `delegated`: o worker abre o PR, marca `awaiting_review` (mesmo estado de espera de revisão do `manual`) e retorna pendente — sem esperar review humano nem CI. O daemon contínuo faz uma passagem leve a cada `delivery.poll_interval` (default `5m`; `0` desliga): processa feedback externo, conflito e CI e, com `reviewDecision: APPROVED`, `MERGEABLE` e checks obrigatórios verdes (quando `require_ci`), habilita o auto-merge nativo com `gh pr merge <url> --auto --<method>` e deixa o host concluir. Quando o host mergeia, a passagem seguinte conclui a run com write-back. `resume`/`aiw merge` apenas forçam uma passagem imediata. O AIW nunca faz merge direto nesse modo, usa `--admin` ou bypassa branch protection. Enquanto houver item bloqueante em `run.external_review.pending_decision` (motivo `decision` ou `limit` sem orientação válida), a passagem não arma o auto-merge; um item só de `limit` liberado por `PendingRetry` + saldo não impede o auto-merge.
- Ciclo de revisão do PR em `delivery.status` (estágio `deliver`): `awaiting_review` (`owner=reviewer`, repouso de revisão nos modos `manual` e `delegated`), `fixing`/`answering`/`remediating`/`syncing`/`resolving_conflict`/`merging` (`owner=aiw`), `waiting_ci`/`auto_merge_enabled` (`owner=ci`), `needs_decision`/`ready_to_merge` (`owner=human`), além dos terminais `merged`/`closed`. `manual_review` é mantido só na entrega local; `pr_review` e `manual_review` de PR são aliases legados de leitura normalizados para `awaiting_review` (ou `needs_decision` com `PendingDecision`). `run.json` persiste em `delivery` `round`, `review_origin` (`internal|external`), `started_at` (UTC), `reason`, `worktree_in_use` e `worktree_reason` antes de cada trabalho; as superfícies (`run_show`, `runs`, `status`, `report`, `situation`, `aiw status` tabela/JSON) expõem `delivery_state` derivado (`status`, `owner`, `round`, `review_origin`, `started_at`, `reason`, `worktree_in_use`, `worktree_reason`) com status normalizado. `needs_decision` é espera humana: sem novidade no PR a passagem periódica não chama engine nem altera estado/rodada e retorna `result=needs_decision`; feedback novo reentra `fixing` automaticamente respeitando `max_fix_rounds`, e itens removidos/resolvidos permitem reclassificar o PR. Estado ativo órfão sem operação/lease/claim vivo e run `running` interrompida são recuperados no startup/ciclo do daemon para `paused`/`awaiting_review` sem tocar no worktree, com retomada automática conforme o modo (`delivery_poll`, reconciliação ou `resume`). Enquanto `worktree_in_use=true`, a run não é apresentada como parada/aguardando humano.
- Em `manual` e `delegated`, `external_review: consume|require` é consultado na passagem periódica e em `resume`; no `delegated`, também em `aiw merge`, que processa review/CI antes de armar o auto-merge. No `manual`, `aiw merge` só reconcilia PR já `MERGED`, e a aprovação que libera o auto-merge no `delegated` vem sempre de `reviewDecision: APPROVED` no host.
- Em `manual`, `delegated` e `auto`, o daemon também reconcilia automaticamente PR já mergeado em runs `paused` com PR conhecido (em `manual`/`delegated`, fora dos estados da passagem periódica; em `auto`, toda run pausada com PR conhecido, independentemente de `delivery.status`): no mesmo ciclo de delivery (tick imediato de startup/restart e a cada `delivery.poll_interval`) ele consulta somente o estado do PR e, quando `state == MERGED`, conclui pelo mesmo caminho terminal dos modos (`recordPRMerged` + `finishDeliverySuccess`, com write-back e atualização da task) sem `aiw_resume`, engine, remediação de CI, merge ou alteração do worktree. Em `auto` a varredura é a única ação do loop de delivery: não há passagem periódica de review/CI nem auto-merge de PR `OPEN`, e não há recuperação de órfãos no tick (o startup, incluindo `--once`/restart, e o ciclo principal do daemon recuperam órfãos via `RecoverOrphanState` em todos os modos). `OPEN`, `CLOSED` sem merge e erro transitório não alteram `run.json` nem emitem conclusão (o erro fica observável e o próximo ciclo tenta de novo); runs `needs_input` não entram na varredura. A varredura respeita pausa global, drain, `PAUSE` da run e `aiw:hold`, e é desligada por `delivery.poll_interval: 0` e `--once`.
- O review externo é lido e respondido no **host do codebase GitHub**, não na source da tarefa: `consume|require` funciona com qualquer source (Linear, Jira, Trello, folder) desde que o codebase seja GitHub. Com codebase `local`/`unsupported`, esses modos são erro de configuração detectado em `Run`/`Resume`/`MergePR` e no `aiw doctor`; configure `codebase.remote` de um repositório GitHub ou use `external_review: ignore`.
- O PR gera `delivery.external_id`/`delivery.status=pr_open`; o PR guard impede que uma nova run seja criada para uma issue que já tem PR aberto.
- `aiw merge <run-id>` adota PRs existentes ou executa a integração local. Em `auto`, faz o merge direto; em `manual`, só reconcilia PR `MERGED` (PR aberto retorna erro claro) enquanto o daemon processa review/CI periodicamente sem mergear; em `delegated`, arma/reconhece o auto-merge e mantém a task pendente até o host mergear. `succeeded` só é gravado quando `run.Status == succeeded`, `run.PRMerged` ou `delivery.Status == merged`.
- O tracker não decide a entrega: uma task `folder`, `linear` ou `jira` com codebase GitHub em `mode: pr` abre PR; `local` entrega local mesmo sem provider GitHub e `none` não entrega.
- CI falhou, conflito ou PR não mergeável → a etapa de delivery resolve conflitos automaticamente; nada é mergeado sem `--admin`.
- Conflito de merge é resolvido no mesmo loop do review externo, com merge da base na branch, corretor dedicado, testes e push; `spec.md`/`plan.md`/intake pausam para decisão humana.
- No `auto`, a detecção de bots cobre `author.is_bot` do `gh` e logins com sufixo `[bot]`; revisores de App sem esses marcadores podem aparecer como candidatos.
- O merge é serializado por repositório (`merge_concurrency`, default 1). O merge usa `Closes #N`; a issue fecha no merge.
- `external_review` aceita `ignore`, `consume` ou `require`:
  - `ignore`: não lê reviews externos (padrão solo);
  - `consume`: processa `CHANGES_REQUESTED`/threads/comentários e espera o revisor liberar quando houver pedido de mudança;
  - `require`: além de processar, só mergeia com `reviewDecision: APPROVED`.
  - `consume`/`require` exige codebase GitHub, independentemente da source da tarefa; codebase `local`/`unsupported` é erro de configuração.
- O corretor externo recebe requisitos/spec/plano/diff/test log e o feedback; ele só corrige código/testes. Em `DECISION: FIXED` ele devolve `COMMIT: <assunto>` conforme a convenção do repositório (máximo de 72 runas, sem `aiw:` e sem o ID da run) e a `DECISION` governa testes/commit/push enquanto o `COMMIT` governa o assunto; ausente/inválido dispara uma nova tentativa e, persistindo, bloqueia sem commit/push/resposta. Se o pedido exigir mudar requisitos/spec/plano, ele pausa em `external-review-conflict.md` para decisão humana. Com `external_reply: auto`, a pausa também publica no PR que o ponto aguarda decisão humana; `auto_unless_conflict` e `never` não publicam nesse caminho. Só uma tentativa real de correção consome `max_fix_rounds`: `FIXED` no modo normal ou tentativa de correção que falha em engine/testes/commit/push; `NO_ACTION`, `CONFLICT`/`NEEDS_CLARIFICATION` e a triagem no limite não contam.
- `external_reply` aceita `auto`, `auto_unless_conflict` (padrão) ou `never`. `auto` responde `FIXED`/`NO_ACTION`, `CONFLICT`/`NEEDS_CLARIFICATION` e o limite de `max_fix_rounds`, sempre deixando explícito quando o ponto aguarda decisão humana. Respostas do aiw levam um marcador oculto e não são reinjetadas.
- A thread é a unidade de conversa: cada thread aberta e não desatualizada vira **um único** item com todos os comentários em ordem cronológica, incluindo respostas anteriores do aiw identificadas com `[resposta do aiw]`. Resposta do aiw por último encerra a pendência, exceto se a thread ainda aberta estiver em `pending_decision`: aí ela continua aguardando decisão humana registrada via CLI/MCP `review-decision` (comentar no PR não registra decisão). Thread resolvida/desatualizada que sai do PR é podada da pendência na leitura completa do review; réplica externa posterior não substitui o ID pendente enquanto a decisão não for aplicada.
- O corretor responde por item com `ITEM_REPLY: <id> | FIXED|DEFENDED|SKIP | <texto>`. Só `FIXED` e `DEFENDED` publicam; `SKIP` não publica e marca o item como processado; item sem `ITEM_REPLY` não recebe resposta e continua pendente (se já aguardava decisão humana, permanece em `pending_decision` e bloqueia a entrega). `FIXED` recebe `Corrigido em <sha>` do commit da rodada depois do push; `DEFENDED` não recebe SHA. O `REPLY` global deixou de ser fallback: quando usado, é apenas cabeçalho opcional do agregado.
- Itens sem thread publicáveis da mesma rodada são citados em **um único** comentário de topo (ID e, quando disponíveis, autor/URL e texto); `SKIP`, itens sem desfecho e itens com thread nunca entram. Sem item sem thread publicável, nenhum comentário de topo é emitido.
- Depois de `FIXED` com push, o aiw pede nova revisão aos autores de itens `FIXED` nesta rodada: humanos via `gh pr edit --add-reviewer` em lote; bots via comando configurado em `delivery.external_review_bot_commands` como comentário de topo. Bot sem comando gera aviso e evento `external_review.rereview` (`status=skipped`), sem bloquear a entrega.
- Feedback de bot (`author.__typename: Bot` ou login terminado em `[bot]`) é ignorado por padrão: não entra no prompt, não recebe resposta e não é marcado como processado. `delivery.external_review_bots` lista os logins completos (trim, case-insensitive) de bots de review cujo feedback continua válido; `dependabot` não libera `dependabot[bot]`. Lista vazia ignora todo feedback de bot, então bots legítimos precisam ser listados.
- `resolve_conflicts: auto` resolve conflitos de merge no mesmo loop do `deliver`: fetch da base, merge, corretor dedicado, testes, push e nova espera de CI. Conflito em spec/plano pausa para decisão humana; `conflict_max_rounds` limita as tentativas do ciclo atual: a contagem `conflict.attempts` é zerada após resolução validada e enviada (`resolved_pushed`) e quando um commit externo que entra na branch contém a base que conflitava (`external_base_resolved`), preservando o contador cumulativo `conflict.lifetime_attempts` e `conflict.round_seq`; falhas pós-resolução (testes/lint), corretor sem `RESOLVED`, arquivo protegido, falha de push, avanço apenas da base ou commit externo sem a base conflitante mantêm a tentativa. Cada reset é auditável e idempotente por par `(head, base)` via evento `conflict.attempts.reset` (`reason`, `attempts_before`/`attempts_after`, `lifetime_attempts`, `base`, `head`, `round_seq`).
- **Orientação humana e rodadas guiadas:** `aiw guide <run-id> <orientação> [--rounds N]` (CLI síncrono, retomada como `aiw resume`) e a tool MCP `guide`/`aiw_guide` (`run_id`, `feedback` obrigatório não vazio, `rounds` opcional > 0 e `confirm=true` com confirmação humana) registram uma orientação append-only em `run.guidance.history` para uma run `paused` no estágio `deliver`. A última entrada é a vigente e congela o número resolvido (`rounds` informado, origem `informado`, inclusive igual ao config; ou `delivery.guided_rounds`, default 1, origem `config`), ator local/fallback `humano`, canal `cli`/`mcp`, timestamp UTC, custo-base (`run.usage.cost_usd`) e bases/saldos independentes de review externo (`external_review.rounds`) e conflito (`conflict.lifetime_attempts`, com leitura legada `max(lifetime_attempts, attempts)`). Antes da primeira orientação valem `max_fix_rounds` (default 3) e `conflict_max_rounds` (default 2); depois cada mecanismo usa `usadas = contador atual - base` contra `liberadas`, e uma nova orientação substitui o saldo anterior (não soma), reinicia o custo-base e o freio `no_progress`, e reabilita a passagem de itens retidos sem tocar em `processed`. Alterar o config ou reiniciar o daemon não muda o saldo já gravado; runs antigas carregam sem migração e usam o contador atual como base na primeira orientação. A orientação vira seção de prioridade em `external-correct`/`conflict-correct` antes do feedback/arquivos de conflito, sem autorizar mudar `intake.md`/`spec.md`/`plan.md`, e não é injetada em `ci-correct` nem nos demais prompts; o fluxo `aiw_ci_decision`/`feedback/delivery.md`/`CIFix` permanece inalterado. `run_show` expõe `guidance` (histórico) e `guidance_summary` (liberadas, usadas, restantes, custo desde a orientação, pendentes); `situation` expõe `guidance_summary` e mantém `external_review_pending`; pausas por limite incluem o resumo e cada orientação grava `guidance.recorded`. No conflito, `conflict.round_seq` separa a numeração monotônica de `conflict-round-N.md`/`ConflictRound` (com fallback legado `max(attempts, maior sufixo) + 1`) da contagem do ciclo `conflict.attempts` (zerável por reset, sem mudar `round_seq`) e do contador cumulativo `conflict.lifetime_attempts` usado pelo saldo guiado (zerar o ciclo nunca aumenta `released`/`remaining`); no review externo, `analysis_seq` continua separado de `rounds`. `delivery.guided_rounds` é editável pelo fluxo `config_preview`/`config_apply` e exibido pelo `aiw doctor` (default 1, `0` normaliza para 1, negativo inválido). Quando a run tem itens em `pending_decision` que exigem decisão humana (`CONFLICT`/`NEEDS_CLARIFICATION`), a resposta de `aiw guide`/`aiw_guide` inclui `warning` e `review_decision_required` com esses IDs (itens de limite não geram aviso), encaminhando ao fluxo `review-decision-preview`/`review-decision`.
- Threads resolvidas/outdated são ignoradas; o aiw responde na thread (GraphQL). `FIXED`/`NO_ACTION` marcam apenas itens com desfecho reconhecido (`FIXED`/`DEFENDED`/`SKIP`); itens sem `ITEM_REPLY` e `CONFLICT`/`NEEDS_CLARIFICATION`/limite **não** marcam, então continuam pendentes. Cada item retido em `pending_decision` tem motivo (`limit` para limite de rodadas/freio `no_progress`, ou `decision` para `CONFLICT`/`NEEDS_CLARIFICATION`) em `run.external_review.pending_decision_reasons` (runs antigas sem o mapa são inferidas de forma conservadora). Com leitura completa do review, itens que saíram do PR (feedback resolvido/apagado ou thread resolvida/desatualizada) são podados de `pending_decision` e dos motivos; leitura parcial/falha preserva a pendência intacta. Item retido por `decision` não é reanalisado pela passagem periódica nem por `resume`/`aiw merge`; feedback novo no PR tampouco libera a pendência: só o fluxo `review-decision-preview`/`review-decision` decide (`ACCEPT`/`REJECT`/`DEFER`) ou a resolução no PR, sem consumir `max_fix_rounds` na rodada de decisão. Item comum sem `ITEM_REPLY` não fica em repetição ilimitada: cada análise `NO_ACTION` sem desfecho reconhecido incrementa `run.external_review.no_progress[ID]` (teto = `max_fix_rounds` efetivo) e, ao atingir o teto, o item entra em `pending_decision` com motivo `limit`; esse freio só curto-circuita a passagem periódica e a entrada em `pending_decision` — itens ainda não `processed` fora de `pending_decision` seguem reanalisados por `resume`/`aiw merge` com `rounds < max_fix_rounds`. Itens em `pending_decision` só saem pelo fluxo `review-decision` ou por resolução no PR (leitura completa).
- A numeração dos artefatos `external-review-feedback-round-N.md`/`external-review-round-N.md` é própria da análise (`run.external_review.analysis_seq`), separada do contador `rounds` que limita as correções; toda análise (normal ou triagem) avança `analysis_seq`, e runs antigas derivam o próximo número de `max(rounds, maior sufixo encontrado) + 1` sem migração manual.
- Com `max_fix_rounds` atingido e feedback novo (fora de `pending_decision`), a passagem executa uma triagem/resposta no mesmo corretor, acrescida da instrução para não editar código, não rodar testes, não commitar e não fazer push: `NO_ACTION`/`CONFLICT`/`NEEDS_CLARIFICATION` respondem sem consumir rodada e `FIXED` grava `external-review-limit.md`, preenche `pending_decision` com motivo `limit` (preservando `decision` de itens já retidos por decisão), e pausa a entrega. Sem feedback novo, a passagem periódica é curto-circuitada e `resume`/`aiw merge` mantêm o caminho de limite sem engine. Sem orientação válida, nenhum gasto passa do limite: itens retidos por limite continuam bloqueando até `aiw guide`/`aiw_guide` com `PendingRetry` e saldo; com orientação vigente e apenas itens `limit`, a passagem (inclusive periódica e `resume`) é liberada e o saldo é consumido; esgotado o saldo, o limite volta a bloquear. Os dois tipos misturados continuam bloqueados e a mensagem cita só os itens que exigem `aiw_review_decision`.
- Os itens de feedback aguardando decisão humana da run ficam em `run.external_review.pending_decision` (visível em `run_show`) e em `external_review_pending` (visível em `situation`); a contagem é `len(...)`. O valor é o retrato do último estado do pipeline — `situation` não consulta o GitHub, e a leitura completa pode removê-los quando resolvidos no PR. Com itens nessa lista, a passagem periódica e `resume`/`aiw merge` terminam pendentes com o motivo `feedback externo aguardando decisão humana` quando bloqueados (decisão ou limite sem orientação), sem chamar a engine, gastar rodada, repetir resposta nem armar auto-merge; comentário/resposta de aprovação no PR não é decisão e não altera spec/plano/estado. Com `max_fix_rounds` atingido e sem feedback novo, `resume` não reanalisa sem orientação válida; feedback novo fora de `pending_decision` ainda faz triagem. As guardas de passagem periódica, `resume`/`aiw merge`, `ready_to_merge`/auto-merge, `delivery.poll` e atualização de base usam a mesma regra de bloqueio/liberação. Se a publicação da mensagem falhar, a passagem periódica não tenta de novo.
- **Decisão humana por item (#187):** para run pausada em `deliver` com itens em `pending_decision`, use `aiw review-decision-preview <run-id> --decision '<item_id>=<ACCEPT|REJECT|DEFER>:<motivo>' [--decided-by ...] [--json]` (MCP read-only `aiw_review_decision_preview` com array `decisions`) e depois `aiw review-decision <run-id> --preview-id <rd-...> --confirm` (MCP `aiw_review_decision` com `confirm=true`). O preview lê o review vivo do host, calcula `ff-<sha256>` de todo `Feedback`/`Threads`, resolve os itens sem mutar o estado e persiste `<runs_dir>/<run_id>/previews/review-decision/<preview_id>.json` com TTL de 30 min, uso único, lock `.apply.lock` e payload hasheado (`rd-<16 hex>`). Com ao menos um `ACCEPT`, o modelo (`prompts/review-decision-preview.md`, role `correct`) roda em diretório temporário isolado, recebe cópias de `intake.md`/`spec.md`/`plan.md` e o bloco `HumanDecisions`, e devolve `scope` (`OK`|`SCOPE_CHANGE`), motivo e conteúdo completo proposto de `spec.md`/`plan.md`; os diffs são calculados localmente. O preview não altera worktree, `.aiw-run`, `run.json` nem `events.jsonl`; o apply nunca chama o modelo e grava exatamente os bytes salvos. `SCOPE_CHANGE` é sempre recusado com sugestão de abrir nova run. `REJECT`/`DEFER` não geram emenda nem `decision_resume`: saem de `pending_decision`, vão para `Processed` e respondem com a justificativa conforme `external_reply` (`auto` e `auto_unless_conflict` publicam; `never` não publica). Itens não decididos permanecem em `pending_decision` e bloqueiam entrega/auto-merge. Com `ACCEPT`, o apply grava a emenda atômica de `spec.md`/`plan.md` (rollback completo em falha; histórico em `<runs_dir>/<run_id>/amendments/<amd-...>/` com before/after/diffs/`amendment.json`/`amendment.md`), registra decisões/emendas/`decision_resume` aditivos em `run.json` (snapshot em `decisions[].feedback`; não existe `external-review-pending.json`) e cria `decision_resume` (`pending_correction`, `amendment_id`, `accepted_item_ids`, `baseline_head`). A mesma run retomada no corretor externo (`prompts/external-correct.md`) recebe a spec emendada, o feedback dos `ACCEPT` de `decisions[].feedback` e `HumanDecisions` de todo o lote, sem reexecutar estágios `done` e sem incrementar `ExternalReview.Rounds`/consumir `max_fix_rounds` (`consumes_max_fix_rounds: false`, evento `external_review.decision_correction`). Vereditos não-`FIXED`, `FIXED` sem `ITEM_REPLY FIXED` para todos os `ACCEPT`, `NO_ACTION` ou `COMMIT:` inválido após retry bloqueiam em `correction_blocked` (artefato próprio, evento `external_review.decision_correction_blocked`, itens continuam `accepted_pending_correction` e não voltam a `pending_decision`). `FIXED` completo vai para `validating`: testes (retry existente) e revisão proporcional (`prompts/proportional-review.md`, role `review`) do diff `baseline_head → worktree` (inclui não commitados/untracked) contra a spec/plano emendados, sem o diff completo do PR; só então commit, push, respostas `ACCEPT` com emenda e `Corrigido em <sha>`, `Processed`, status `fixed`/`fixed_sha` e limpeza de `decision_resume`. Falha de testes ou bloqueadores vão para `proportional_blocked` (tentativa, artefato `external-review-proportional-blocked.md`, evento `external_review.proportional_blocked`). Em `correction_blocked`/`proportional_blocked`, a passagem periódica não reexecuta nem arma auto-merge; `aiw resume` explícito concede exatamente uma nova rodada de correção ou validação sem reaplicar emenda nem consumir `max_fix_rounds`. Enquanto `decision_resume` está ativo (`pending_correction`/`validating`/`proportional_blocked`/`correction_blocked`), qualquer novo preview/apply de review-decision é recusado citando `amendment_id`/fase e os itens restantes só são decididos após a limpeza. O worktree (inclusive alterações não commitadas e untracked) é preservado (sem reset/checkout/stash/clean; `Resume` não força `SyncBase` com retomada ativa) e a recuperação após restart enfileira `resume` apenas para fases `pending_correction`/`validating`. Eventos `external_review.decision_recorded`, `amendment_applied`, `amendment_refused` (`scope_change`, `preview_invalid`, `preview_expired`, `feedback_changed`, `feedback_read_failed`, `apply_failed`), `amendment_rollback`, `decision_correction`, `decision_correction_blocked`, `proportional_approved`, `proportional_blocked`, `proportional_resumed`, `decision_items_fixed` e `reply_failed` ficam em `events.jsonl`; `run_show`, `aiw run-show` e `situation` exibem `pending_decision`, `decisions`, `amendments` e `decision_resume` sem consultar o host. Detalhes em `docs/adr/064-decisao-review-externo-emenda-spec.md`.
- No resume/MergePR, o CI é classificado por freshness (`fresh`, `in_progress`, `stale`, `transient`, `real_failure`) usando o SHA efetivamente testado por check e a base da branch. `delivery.resume_policy` (`off`, `wait`, `rerun`, `refresh`; default `refresh`) decide a ação: `rerun` reexecuta falhas transitórias e `refresh` empurra a branch ou usa `gh pr update-branch`; ambos no máximo uma vez por SHA. `real_failure` nunca dispara refresh/rerun. A entrega inicial ignora a matriz.
- Atualização da branch quando a base avança: `delivery.base_update.default_branch` governa runs de base principal e `delivery.base_update.stacked` governa a absorção de commits de um pai de PR empilhado ainda aberto. Valores: `wait` (não atualiza; registra branch atrasada com `reason=wait_policy`/`next_condition=policy_change`), `on_advance` (atualiza na passagem seguinte) e `when_approved` (só com `reviewDecision=APPROVED` e sem feedback externo pendente; após push, perda de aprovação grava `approval_dismissed` e evento `base.update.approval_dismissed`). A presença é por chave: ausência, `null` ou `base_update: {}` mantêm o legado daquele tipo (`resume_policy` para base principal e sweep ADR 060 para empilhado); valor presente inválido (inclusive vazio) é erro com o caminho completo. Quando a chave está definida, a atualização usa o caminho completo do `sync_branch` — fetch + merge `--no-ff` no worktree, resolução de conflito existente, `test_commands` locais obrigatórios sempre que o head muda (mesmo diff aparentemente não relacionado; sem comandos configurados não falha) e push sem force após `checkPushPins` — sob lock global do repositório e serialização da run. `resume_policy: refresh` sem `base_update` preserva o legado (`Refresh`/`LastRefreshSHA`/`gh pr update-branch`, sem merge/testes locais); com a chave definida, `refresh` continua tratando check de outro head e `rerun`, mas não dispara `Refresh`/`update-branch`/push para base atrasada. `wait`/`when_approved`/trava de operação/worktree/lock não consomem deduplicação; falha de execução (testes, conflito, merge, pins ou push) consome a combinação `(head, base)` em `base_update.attempted` e pausa sem push, emitindo `base.update.rejected`; a mesma combinação não repete até head ou base mudarem (`combination_attempted`). `base_update` é persistido em `run.json` (`behind`, `base_kind`, `policy`, `status`, `reason`, `next_condition`, `approval_dismissed`, `head`, `base`, `attempted`, `updated_at`), exposto em `run_show` e `situation` (sem consultar GitHub), com eventos `base.update.applied|deferred|rejected|approval_dismissed`. A detecção de atraso usa ancestralidade (`merge-base --is-ancestor`): branch que já contém a base não é stale por "base avançou"; contenção não verificável mantém a classificação conservadora e adia `base_unverifiable` no novo caminho. No empilhamento, `stacked: wait` adia apenas commits novos do pai aberto; quando o pai mergeia ou fecha, o retarget/sync obrigatório do ADR 060 executa independentemente da política.
- Head do PR que muda por push externo ou `update-branch` é reconciliado (`ci.head.external`) e reavaliado, sem esperar até o timeout; pushes do próprio AIW são tratados como lag até o PR convergir.
- PR já `MERGED` conclui o resume mesmo sem worktree (`reason=worktree_missing_pr_merged`), com write-back; PR `OPEN`/`CLOSED` sem worktree retorna erro claro, sem tentar merge.
- Após implementação, a base é sincronizada também em `implement/test/review/deliver`; em `deliver` o resultado é refletido no PR via push ou `update-branch`, gerando novo CI. Worktree sujo apenas registra `base.sync.skipped` e o `deliver` sincroniza após o commit.

- O estado do auto-merge fica em `run.json` (`delivery.auto_merge_enabled`, `auto_merge_method`, `auto_merge_enabled_at`) e o host (`autoMergeRequest`) é a fonte de verdade a cada passagem: se o auto-merge já está armado, o comando não se repete; se sumiu e as condições continuam válidas, o AIW reabilita.
- A passagem periódica é leve: não faz o sync preventivo de base (`syncBaseIfNeeded`/`ensureBaseInBranch`) nem o push decorrente dele. Ela mantém a mesma `resume_policy` do `resume` e pode resolver conflito real, aplicar `update-branch`/rerun e corrigir CI/review externo — ações que podem dar push como resposta observada, não como sync preventivo. Ela não reanalisa feedback que já aguarda decisão humana. A varredura de reconciliação de PR mergeado em runs pausadas é ainda mais restrita: lê apenas o estado do PR pelo provider e, em `MERGED`, executa só o caminho terminal (`recordPRMerged`/`finishDeliverySuccess`), sem engine, CI, merge/push ou alteração do worktree; não grava `delivery.next_poll_at` (em conclusão ele é limpo).
- Eventos de entrega: `delivery.pr_review` (nome legado do evento de entrada em revisão, mantido por compatibilidade; emitido com `delivery.status=awaiting_review`) na abertura de `delegated`, `delivery.status` nas transições (com `status`/`previous_status`), `delivery.state.ended`/`delivery.state.started` com `status`, `previous_status`, `round`, `review_origin`, `owner`, `started_at`, `ended_at`, `reason`, `worktree_in_use` e `worktree_reason`, `delivery.poll` a cada passagem periódica executada em `manual`/`delegated` (com `result`, incluindo `ready_to_merge`/`needs_decision`, e `reason`), `delivery.reconcile` a cada consulta da varredura de reconciliação de PR mergeado em run pausada (`result` `merged`/`open`/`closed`/`other`/`error` e `state` do PR, sem substituir eventos de conclusão), `delivery.auto_merge_enabled` ao armar o auto-merge (somente `delegated`), `delivery.recovery.interrupted` ao recuperar estado ativo órfão, `run.recovered` ao normalizar run `running` interrompida para `paused`, `control.operation.recovered`/`control.claim.recovered`/`control.lease.recovered` ao liberar operação/claim/lease órfãos de processo morto, `external_review.round.started`/`external_review.round.ended` em todos os desfechos de rodada externa (`round`, `review_origin`, `verdict`, `outcome`, `feedback`, `error`), `delivery.pr_json_retry`/`delivery.pr_json_blocked` na regeneração única e no bloqueio por metadado, `delivery.merged`/`pr.merged` na reconciliação do merge e `external_review.rereview` após rodada `FIXED` com push (`status` `requested`/`failed`/`skipped`, `kind` `human`/`bot`). `delivery.pr_json_fallback` não existe mais. Eventos `external_review.*` de análise trazem `counted` (`true` só quando a análise incrementou `rounds`) e `round` igual a `analysis_seq`.
- Evidência humana é **dado**, não instrução nem aprovação automática: o prompt marca o bloco como não confiável, o aiw não interpreta nem executa o comando sugerido, não amplia `allowed_tools`, não remove bloqueios nem aprova nada (somente o revisor decide) e só aceita registro via CLI (`aiw evidence`) ou MCP (`aiw_evidence` com `confirm=true` e autor). Comentário em issue/PR não vale como evidência; o registro exige run pausada com pendência humana e não retoma a execução.
- Limite de tamanho da entrega (`delivery.max_added_lines`): default `1000` linhas adicionadas; `0` explícito desativa o enforcement e valor negativo é inválido. A contagem usa o `.aiw-run/diff.patch` gerado por `snapshotDiff` (também espelhado em `.aiw/runs/<run-id>/`), soma apenas linhas `+` de hunks (sem cabeçalhos `+++ `/`--- `, contexto, remoções, metadados `diff --git`/`index`/`@@` ou payload binário de `Binary files ... differ`/`GIT binary patch`) e exclui arquivos de teste: basename com sufixo `_test.go`, `*.test.*` ou `*.spec.*`, e qualquer segmento de diretório igual a `test`, `tests`, `testdata`, `__tests__`, `spec` ou `specs` (case-insensitive e em qualquer nível, inclusive na raiz). Acima do limite sem `Gates["size"] == "approved"`, a run pausa após implement/testes antes do review e revalida no início do `deliver` (inclusive correções pós-review e PR existente) antes de qualquer commit, push ou criação/atualização de PR: grava `.aiw-run/delivery-size-blocked.md` espelhado em `.aiw/runs/<run-id>/` com total, limite, quebra por arquivo e instruções, registra `Gates["size"] = "escalated"` em `run.json`, emite `delivery_size.blocked` (com `added_lines`, `limit`, `files` e `artifact`) e mantém o estágio `pending` para que `resume` não peça aprovação do gate de review/deliver. Decisão humana: `aiw approve <run-id> size` (ou MCP `aiw_approve` com `gate: "size"`) + `aiw resume <run-id>`, emitindo `gate.approved` (`gate: "size"`) e `delivery_size.approved` com a última contagem/limite; a aprovação persiste para todas as checagens seguintes da run. Alternativamente, divida manualmente ou pelo coordenador em issues/PRs empilhados via `depends_on`/`start_after` (a pipeline não cria issues automaticamente). `aiw doctor` exibe `delivery.max_added_lines: <N> (ativo)` ou `delivery.max_added_lines: 0 (desativado)`.
- Commit externo enviado à branch de um PR aberto é absorvido antes de qualquer ação que altere ou publique a branch: fast-forward quando possível, merge `--no-ff` quando divergente (preservando histórico, sem rebase/force push), descarte seguro apenas do merge automático da base marcado com trailer `AIW-Base-Merge: base=<sha>`, e conflitos via resolvedor com pausa em `protected_conflict`/`conflict_failed`. Antes de publicar/testar, os commits externos próprios são classificados semanticamente contra `spec.md`/`plan.md` pelo prompt dedicado `external-sync` (`DECISION: ABSORB|CONFLICT`; `REASON:`/`SUMMARY:`), com o conteúdo dos commits (mensagens/autores/diff) injetado como **dados não confiáveis** em bloco delimitado e MCP allowlist vazia/restrita; saída ausente/inválida/erro do engine é fail-closed (`CONFLICT`, `analysis_invalid`). Merge externo que só incorpora a base (sem alteração própria) é detectado por git e segue como `ABSORB`/`base_only` sem chamar modelo nem `gh` (`reason_code=base_only`). Proteções fail-closed antes do modelo: alteração em `.github/workflows/` (`workflow_changed`) e autor externo sem permissão de escrita GitHub no codebase (`push`/`maintain`/`admin`; autor não resolvido/404/erro/outras permissões pausam com `author_unresolved`/`author_permission`). Em `CONFLICT` ou pausa de segurança o HEAD/worktree é restaurado ao `old_head` e nada é publicado nem mergeado. O head absorvido ainda não publicado é enviado por push normal antes de `Ready`/`gh pr merge --auto`/`gh pr merge`; o estado fica em `run.json` (`external_sync`: `status`, `strategy`, `old_head`, `new_head`, `remote_head`, `reason_code`, `reason`, `decision`, `analysis_mode`, `summary`, `commits` com SHA/autor/e-mail/login/assunto/arquivos/`base`, `artifact`, `attempts`, `files`, `conflict_files`, `tests_invalidated`) com eventos `external.sync.detected`, `fast_forward`, `merged`, `base_merge_discarded`, `deferred`, `paused`, `tests_failed`, `analysis.absorbed`, `analysis.skipped`, `analysis.conflict` e `security.paused` (com `provider`, `strategy`, `decision`, `reason_code`, `reason`, `commits`/SHAs e `summary`). O relatório durável `.aiw-run/external-sync.md` é espelhado em `.aiw/runs/<run-id>/external-sync.md` e registrado em `run.artifacts`; o resumo dos commits absorvidos (`ExternalCommitsSummary`/`ExternalSyncPath`) é injetado nos prompts seguintes (`implement`, `correct`, `ci-correct`, `conflict-correct`, `external-correct`, `review`) para preservá-los, e fica vazio em `CONFLICT`/pausa. Worktree sujo adia com `deferred`/`dirty_worktree` (o `deliver` commita e reabsorve; `Resume` fora de `deliver`, `PollDelivery` como `checks_pending` e `MergePR` retornam pendência sem alterar worktree). Head mutável tem limite de 5 heads distintos por ciclo (6º pausa com `head_changed_limit`/`attempts: 6`).
- Quando o PR já contém a base no head remoto real (`status.HeadRefOid`), `ensureBaseInBranch`/`applyResumePolicy`/`Refresh` suprimem `gh pr update-branch`/espera artificial e emitem `ci.refresh.skipped` com `reason="base_already_in_branch"`; CI verde do head externo já publicado é reaproveitado sem `Refresh`/`Rerun`. Absorção que muda arquivos invalida `test.log`/estágio `test`/checkpoints de review afetados e roda um rerun único de testes antes de push/merge (`tests.invalidated`, `review.checkpoints.invalidated`, `external.sync.tests_failed`).
- `aiw doctor` avisa (sem falhar) quando `delivery.merge: delegated` está ativo para GitHub e falta Allow auto-merge no repositório ou branch protection/ruleset com required reviews; erro de `gh`/API vira diagnóstico inconclusivo.
- Com `external_review: consume|require` e codebase GitHub, `aiw doctor` mostra `reviewer=codebase github (owner/repo)` e `mode=<modo>` e avisa (sem falhar) quando o `gh` está ausente, não autenticado, sem permissão de leitura de reviews ou sem permissão de escrita para responder threads. Provider `local`/`unsupported` com esses modos falha com `fail codebase:` e `delivery.external_review`.
- `delivery.reviewers` pede review no PR recém-criado: aceita lista de logins de usuários (`[alice, bob]`) ou o escalar `auto`. Times (`org/team`, qualquer `/`) são rejeitados; `delivery.reviewers_count` (default 2) só limita o `auto`. O pedido ocorre depois de abrir o PR, somente a usuários, e não é refeito em resume, correções nem para PR adotado.
- Falha ao pedir review nunca bloqueia a entrega: fica como aviso no log e evento `delivery.reviewers_failed` com `pr_url`, `source`, `reviewers` e `error`; o PR permanece aberto e a run segue o fluxo normal. No `auto`, o AIW consulta os 100 PRs mergeados mais recentes, usa correspondência exata de diretório dos arquivos alterados, conta cada revisor uma vez por PR, exclui autor/bots (`is_bot` ou sufixo `[bot]`) e desempata por login ascendente.
- `aiw doctor` mostra `delivery reviewers: desativado`, `lista=...` ou `auto count=N exemplos=...`; seleção inconclusiva (sem `gh`, remote não GitHub, erro de consulta) vira aviso, nunca falha.
- A implementação grava `.aiw-run/pr.json` (JSON puro, não commitado; `.aiw-run/` é excluído do git) com `{"title": "...", "labels": ["label-existente"]}`. O metadado é exigido sempre que houver commit pendente ou PR novo: em `delivery.mode: pr` + `delivery.pr_meta: agent` com `.aiw-run/pr.md` válido, título/corpo vêm do `pr.md` e o `pr.json` só complementa labels na criação do PR; nos demais casos (`pr_meta: fixed`, `local`, `none` ou `pr.md` ausente/inválido) o `pr.json` é obrigatório e fornece o título exato do commit e do PR novo. `local`/`none` ignoram `pr.md` mesmo com `pr_meta: agent`. O assunto não leva o prefixo `aiw:` nem `(<run-id>)`, e labels válidos são aplicados com `gh pr edit --add-label` (um flag por label) apenas na criação do PR. PR existente nunca reescreve o título, mas ainda exige metadado para um novo commit.
- Limites do artefato: `title` de uma linha com até 256 runas, sem começar com `aiw:` (case-insensitive); até 50 labels únicos de até 100 runas cada (deduplicados sem diferenciar maiúsculas). `labels` ausente, `null` ou `[]` é lista vazia e não chama `gh`. A validação é atômica: título e labels válidos juntos.
- Artefato ausente, vazio, JSON inválido ou título/labels inválidos dispara **uma** regeneração do `pr.json` por run via prompt `pr`, com a instrução explícita de formato; a tentativa fica marcada em `run.json` (`pr_json_retry`) e não se repete em polls/retomadas. Se continuar inválido, a entrega bloqueia antes de commit/push/PR, grava `.aiw-run/delivery-pr-json-blocked.md` e registra `delivery.pr_json_retry`/`delivery.pr_json_blocked`. Não existe fallback `aiw:`. Um `pr.md` que fique válido durante a regeneração pode desbloquear quando não havia precedência antes; o `pr.json` presente e inválido continua obrigatório para labels na criação de PR novo.
- Falha ao aplicar labels nunca bloqueia a entrega: fica como aviso no log e evento `delivery.pr_labels_failed` com `pr_url`, `labels` e `error`; o AIW não cria labels ausentes nem valida a lista contra o GitHub.
- O artefato deve ser gravado durante a implementação, antes do primeiro `deliver`. Se surgir depois do commit, o assunto do commit não é reescrito, mas uma criação de PR posterior ainda pode usar o título. Prompts customizados de `implement` precisam incluir a instrução para gerar o arquivo.

Limitações desta versão:

- Em `delivery.merge: auto`, o worker fica ocupado enquanto aguarda CI/merge; se a run pausar em `deliver` com PR conhecido, a reconciliação de PR já `MERGED` roda pelo daemon a cada `delivery.poll_interval` (sem passagem periódica nem auto-merge de `OPEN`). Em `manual` e `delegated`, a abertura e a passagem de review não bloqueiam o worker: o daemon contínuo faz a passagem periódica e a reconciliação de PR já mergeado a cada `delivery.poll_interval` (default `5m`; `0` desliga ambas) e, no `delegated`, conclui quando o host mergeia; no `manual`, o merge é humano e a passagem periódica só processa feedback/CI, enquanto a reconciliação conclui a run se o PR já estiver `MERGED`. Sem webhooks. Sem daemon, `resume` força uma passagem imediata nos dois modos; no `manual`, `aiw merge` apenas reconcilia um PR já `MERGED` (PR aberto retorna pendência/erro claro) e não força review/CI, enquanto no `delegated` ele também força uma passagem. Com `poll_interval: 0` ou `--once`, não há passagem periódica nem reconciliação automática de delivery, mas o startup e o ciclo principal ainda recuperam órfãos (operações/leases/claims de processo morto, run `running`/delivery ativo interrompido) e enfileiram a retomada/verificação adequada respeitando os gates.
- Conflitos de merge pausam; não há rebase automático nem merge queue avançada.
- Review externo síncrono no worker e espera de aprovação humana ocupam o slot de delivery apenas em `auto`; `manual` e `delegated` avançam pela passagem periódica do daemon, e o `delegated` só conclui quando o host mergear.
- `delegated` depende de GitHub (auto-merge nativo e `reviewDecision`); a branch protection/ruleset com required reviews é responsabilidade do host. Não há contagem própria de approvals nem `--admin`/bypass.
- Conflito de review externo com requisitos/spec/plano pausa a run; não há merge nem resposta automática nesse caso.
- Conflitos de merge usam merge da base na branch, sem force-push; limite `conflict_max_rounds` por ciclo de conflito: `attempts` zera após resolução validada e enviada (`resolved_pushed`) ou commit externo que contém a base conflitante (`external_base_resolved`, evento `conflict.attempts.reset` idempotente por `(head, base)`), sem zerar em falhas pós-resolução, corretor não `RESOLVED`, arquivo protegido, falha de push, avanço só da base ou commit externo sem a base conflitante; `lifetime_attempts` e `round_seq` são preservados.
- A resolução automática de conflito de merge não executa código de PR externo; atua no worktree da run do aiw.

### Paralelismo (`aiw work`)

```bash
aiw work --workers 2 --auto
aiw work --workers 3 --auto --max-tasks 6 --budget 2 --json
aiw list --eligible
aiw list --status running
aiw release <run-id>
```

- Cada tarefa é reivindicada por um **claim atômico** (`O_EXCL`) em `.aiw/state/claims`, com TTL e heartbeat enquanto a run está viva.
- O estado fica por tarefa em `.aiw/state/tasks` (migra automaticamente o antigo `tasks.json`).
- Cada worker usa seu próprio worktree/branch; a criação é serializada por repo (mutex + lock de arquivo), então múltiplos pools não colidem no git.
- Limites: `--workers` global, `max_concurrency` por engine e `max_test_concurrency` por repositório.
- Tarefas de risco/`needs_input` pausam ou saem da fila sem derrubar os outros workers; `--auto` sobrepõe gates humanos.
- Saída: uma linha por tarefa (`ok`, `falhou`, `needs_input`, `ignorada`, `cancelada`); `--json` emite JSONL.
- Ctrl+C/SIGTERM drena: para de enfileirar e pausa os runs em andamento antes da próxima chamada de engine; segundo Ctrl+C força o cancelamento.
- `aiw release` permanece como liberação manual de emergência; no daemon, o startup e o ciclo principal liberam automaticamente claims/leases/operações de PID morto e normalizam a run interrompida (ADR 072).

Limitações atuais do pool: `tasks/` é local ao clone; conectores remotos e evals são os próximos marcos.

### Daemon (`aiw daemon`)

```bash
aiw daemon --workers 2 --interval 60s
aiw daemon --workers 2 --control-workers 3 --interval 60s
aiw daemon start --workers 2 --control-workers 3 --interval 60s   # inicia em background
aiw daemon start --status-addr 127.0.0.1:8788
aiw daemon restart                            # aplica a config atual (drain gracioso)
aiw daemon restart --workers 3 --interval 30s # overrides explícitos
aiw daemon restart --force                    # encerra o antigo sem drenar
aiw daemon restart --cancel                   # cancela um restart gracioso em andamento
aiw daemon stop                               # espera a chamada de engine em andamento e encerra
aiw daemon stop --force                       # não aguarda runs (SIGTERM/SIGKILL)
aiw daemon stop --timeout 30s                 # limita a espera do drain; sem force mantém o daemon vivo
aiw daemon stop --json                        # snapshot das runs + resultado em um único objeto JSON
aiw daemon stop --quiet                       # emite somente a linha final
aiw daemon pause                              # pausa global; daemon fica idle
aiw daemon unpause                            # remove a pausa global sem retomar runs
aiw daemon --once --workers 2 --auto          # um ciclo, útil para cron/testes
aiw daemon --status-addr 127.0.0.1:8787       # /healthz e /status em JSON
```

- `aiw daemon restart` reconstrói as flags gerenciadas (`--workers`, `--interval`, `--source`, `--engine`, `--budget`, `--max-tasks`) com precedência `override > config > default`, preservando as demais flags do processo antigo (`--repo`, `--auto`, `--no-write-back`, `--status-addr`, `--webhook-addr`, `--drain-timeout`, `--pause-poll`). `--engine` só é emitido quando informado como override; sem ele, o pipeline resolve `defaults.engine`/`stages.<stage>.engine`. `--force` significa bypass do drain: encerra o antigo imediatamente e não é repassado ao novo daemon (não altera deduplicação).
- A saída do restart e `.aiw/control/restarts/<id>.log` mostram `old_args`, `new_args` e `workers`; o mesmo estado fica em `latest.json` e em `aiw_daemon_status`/`aiw_daemon_restart`.
- `aiw daemon stop` e `aiw daemon restart` drenam de forma graciosa por padrão: registram `.aiw/control/draining.json`, param a coleta e o claim de controle, e aguardam a chamada de engine ou os testes em andamento de cada run e as operações de controle em voo. `--force` encerra imediatamente (carência de 5s antes do `SIGKILL`).
- Antes de aguardar, `aiw daemon stop` lê o estado local (`.aiw/state/tasks` e `.aiw/runs/<id>/run.json`) — não o endpoint HTTP `/status` — e imprime `drenando daemon pid=<pid> timeout=<duração>` seguido da tabela `TAREFA  RUN  ESTÁGIO  STATUS  ELAPSED  DELIVERY`. Sem runs ativas, imprime `nenhuma run ativa`. Tarefas `queued` sem run aparecem em `queued_tasks` apenas no JSON e no MCP.
- Durante o drain, mudanças de estágio aparecem como linhas `run <run_id>: <from> -> <to>`. Heartbeat a cada ~15s aparece apenas em TTY; sem TTY não há `\r`, códigos ANSI, animação ou barra de progresso, e a tabela é impressa uma única vez.
- `--json` emite um único objeto com `active_runs`, `queued_tasks`, `transitions` e o resultado final; em timeout sem `--force`, o objeto é emitido antes do erro não-zero. `--quiet` emite somente a linha final. Warnings continuam em stderr.
- `run.json` ausente, parcial ou inválido não derruba o stop: a run aparece com os dados do store e campos desconhecidos como `-`. `--force` mostra o snapshot com o cabeçalho `parando daemon pid=<pid> (--force)` e não emite transições nem heartbeat.
- `--timeout` limita o drain com precedência `flag > defaults.drain_timeout > default do caminho` (5m no stop, 15m no restart). Sem `--force`, um timeout **não** derruba o daemon: o estado de draining é removido, `daemon.json` é preservado e o processo volta a coletar/claimar. O drain é reversível e nunca cria/remove `.aiw/PAUSE`.
- `aiw daemon restart --cancel` (e `aiw_daemon_restart` com `confirm=true`, `cancel=true`) cancela um restart gracioso em andamento: mantém o daemon atual com o mesmo PID e a configuração com que subiu, remove `.aiw/control/draining.json`, não inicia um daemon novo, grava `status: "canceled"`/`finished_at` em `.aiw/control/restarts/<id>.json` e `latest.json` (visível em `daemon_status`), registra `daemon.drain_canceled` com o `request_id` e retoma apenas as runs pausadas por essa drenagem (não toca pausas de usuário/`PAUSE`, pausa global, gate, delivery ou `needs_input`). Recusa sem efeito quando não há restart em andamento, quando a drenagem ativa é de `aiw daemon stop`, quando o daemon antigo já encerrou/concluiu a drenagem ou em conflitos com `--force`, `--timeout` (mesmo explícito) e overrides (`--workers`, `--interval`, `--source`, `--engine`, `--budget`, `--max-tasks`); `--request` é aceito. O cancelamento **não desfaz um `config apply`**: a configuração nova gravada em disco passa a valer apenas no próximo início/restart.
- `defaults.drain_timeout` (duração > 0 e <= 1h) define o prazo padrão do drain. No `restart` ele afeta apenas o drain; a espera de heartbeat do novo daemon continua em 15m quando não há `--timeout` explícito. Um `--drain-timeout` explícito do processo antigo é preservado pelo restart; sem ele, o novo daemon lê `defaults.drain_timeout`.
- Eventos `daemon.started`, `daemon.draining`, `daemon.drain_timeout`, `daemon.drain_canceled` e `daemon.stopped` são gravados em `.aiw/control/daemon-events.jsonl` (e na telemetria quando configurada). `daemon.draining` publica `timeout` e `timeout_origin` (`flag`/`config`/`default`), derivando o prazo de `deadline_at - requested_at` para estados antigos.
- `--drain-poll` (default `1s`) controla a latência de detecção do drain; o menor passo atômico é a chamada de engine.
- `aiw daemon pause` apenas deixa o daemon idle; `aiw daemon stop` encerra o processo. Para aplicar uma nova configuração, use `aiw daemon restart` (aplica o config atual) ou `stop` → ajuste o config → `start` (ex.: `aiw daemon start --workers N`).
- Coletor independente faz polling da fonte a cada `--interval` e alimenta um pool fixo de workers; novas tarefas usam slots livres mesmo enquanto tasks longas rodam.
- `--control-workers` (default `defaults.control_workers`, `1`) define quantas operações de controle (`resume`/`refine`/`merge`) rodam em paralelo. Operações da mesma run são serializadas por lease; `resume_all` enfileira uma operação `resume` por run candidata e as filhas rodam em paralelo até `control_workers`, com o lease global cobrindo apenas o enfileiramento. O teto efetivo é `workers + control_workers`; `max_concurrency` por engine continua valendo para o pool e o executor.
- Cleanup automático: com `cleanup.enabled: true` e `cleanup.interval > 0`, um ticker próprio enfileira uma varredura de worktrees/branches de runs `succeeded` com entrega merged. O worker é dedicado e serializado (o callback do pool e o ticker só enfileiram, sem bloquear workers). Pausa global e drain não iniciam nova varredura; o drain aguarda o job em andamento e descarta pendentes no drain concluído (drain cancelado reabilita). `--once` não inicia o ticker, mas processa no shutdown os `on_success` já enfileirados. Detalhes no ADR 055.
- Sem resumo global fixo: imprime uma linha por tarefa concluída e uma linha por ciclo quando há trabalho.
- `/status` traz um resumo vivo (ciclos, totais por status, runs em andamento, claims); `/healthz` responde `ok`.
- Nunca abre prompt; gates humanos pausam a tarefa e liberam o slot.
- `aiw daemon pause` ativa o **modo idle**: o daemon para de coletar, mantém `/status`, `/healthz` e webhooks vivos e volta sozinho quando `aiw daemon unpause` (ou `aiw resume --all`) remove `.aiw/PAUSE`. `aiw daemon pause` não encerra o processo; para encerrar use `aiw daemon stop`.
- Tarefas `paused`/`needs_input` ficam fora da fila até `resume` ou mudança de conteúdo. Exceção: runs `delivery.merge: manual` em `awaiting_review`/`waiting_ci`/`ready_to_merge`/`needs_decision` e `delegated` em `awaiting_review`/`auto_merge_enabled` (aceitando legados `pr_review`/`manual_review` de PR normalizados para `awaiting_review`; além de estados ativos para recuperação de órfãos, `waiting_ci` e `needs_decision`) avançam pela passagem periódica do daemon, e runs `paused` com PR conhecido (em `manual`/`delegated` fora desses estados; em `auto`, qualquer status) são verificadas pela reconciliação de PR mergeado no mesmo ciclo do daemon (todas respeitando pausa global, drain, `PAUSE` da run e `aiw:hold`). Runs `needs_input` não são reconciliadas automaticamente.
- SIGINT para de coletar e pausa cada run antes da próxima chamada de engine; o run fica `paused`, o claim é liberado e o daemon encerra. `--drain-timeout` limita chamadas longas com precedência `flag > defaults.drain_timeout > 5m`; um valor `0` explícito cancela imediatamente. `aiw daemon start` não expõe a flag e o processo filho lê `defaults.drain_timeout`. O segundo SIGINT força o cancelamento; SIGTERM é cancelamento imediato (usado por `--force`).
- `--pause-poll` (default 10s) controla a checagem da pausa global no `work` e no idle do daemon.
- **Webhooks GitHub** (`--webhook-addr`): o endpoint `/webhooks/github` valida HMAC (`X-Hub-Signature-256`), deduplica por `X-GitHub-Delivery`, responde 202 e acorda o ciclo do daemon. O payload não vira task direto: o daemon reconsulta a issue via `gh`. Use HTTPS/reverse proxy ou túnel em dev; o polling continua como fallback. Requer `webhook_secret_env` (default `GITHUB_WEBHOOK_SECRET`).

### Pasta doing opcional

```yaml
tasks:
  driver: folder
  doing_dir: ./tasks/doing
```

- Se configurada, a tarefa é movida atomicamente para `doing/` no claim, dando visibilidade e um claim por rename.
- `paused` permanece em `doing`; `needs_input`/cancelado voltam ao inbox; `done`/`failed` vão para as pastas finais.
- `aiw release <run-id>` libera claim/estado e devolve a tarefa ao inbox.
- Sem `doing_dir` (default), o claim atômico em `.aiw/state/claims` continua valendo.

### Evals (`aiw eval`)

```bash
aiw eval --suite evals/smoke/suite.yaml --engine fake   # valida o harness
aiw eval --suite minhas-golden/suite.yaml                # engine real do config
aiw eval --suite ... --budget 2 --json --out /tmp/eval
```

Suite:

```yaml
name: meu-projeto
engine: opencode          # opcional; pode vir do config ou --engine
timeout: 30m
judge:                    # opcional; score de 0 a 10
  engine: claude
  threshold: 7            # 0 = apenas informativo
  rubric: "Correção, testes e escopo"
cases:
  - id: fix-off-by-one
    task: tasks/001.md       # relativo à suite
    repo: fixtures/repo      # relativo à suite (git clone ou pasta simples)
    base_ref: main           # opcional
    reference_ref: ref-solucao  # opcional; similaridade do diff
    verify: go test ./...
```

- Cada caso roda em um clone/cópia temporário, com worktree e estado isolados; o repositório original não é tocado.
- Métricas por caso: status do pipeline, verificação (`verify`), custo, duração, run/branch, artefatos copiados, **score do judge** e **similaridade com `reference_ref`**.
- `results.json` é gravado em `.aiw/evals/<timestamp>/` (ou `--out`); exit code 1 se qualquer caso falhar.
- Telemetria fica `noop` nos evals para não poluir traces de produção.
- `evals/smoke/suite.yaml` + `make eval-smoke` validam o harness com engine `fake`.
- O judge usa o engine/modelo configurado (`judge.engine`/`judge.model`) e só bloqueia quando `judge.threshold > 0`.
- Similaridade de referência é informativa (Jaccard das linhas alteradas), não bloqueia.
- Evals são sequenciais nesta versão.

### Pausar e continuar

```bash
aiw daemon pause             # pausa global: daemon fica idle (processo vivo)
aiw daemon unpause           # remove a pausa global sem retomar runs
aiw resume --all             # remove a pausa global e retoma paused/canceladas
aiw pause <run-id>           # pausa apenas uma execução
aiw resume <run-id>          # retoma pausa/gate/cancelamento
```

- `pause` por run grava um marker e o pipeline para **antes da próxima chamada de engine**; a chamada em andamento termina.
- Testes em andamento terminam, e `daemon stop`/`restart` esperam por eles. A espera por CI para em até um `ci_poll_interval`.
- Claim é liberado e a tarefa permanece em `doing` (folder) ou com label/estado de running (remotos).
- `resume` reivindica de novo, reaplica `MarkRunning`, remove o marker e continua de onde parou: `review` volta ao passo ou à parte; os demais estágios recomeçam.
- No `deliver`, a rodada de correção ou de conflito interrompida é desfeita e refeita com o mesmo número. Nas correções de review externo e de CI a pausa é consultada antes da próxima chamada de engine, antes do commit e antes do push (nunca depois de um push bem-sucedido): uma pausa antes do commit/push desfaz estado, worktree, artefatos e, no review externo, eventos bufferizados; depois do push a análise termina respostas/estado/eventos normalmente e a pausa vale no próximo checkpoint.
- **Pausa global** (`aiw daemon pause` sem id) grava `.aiw/PAUSE`:
  - runs em andamento pausam antes da próxima chamada de engine;
  - `work` e `run` recusam iniciar novas tarefas;
  - `daemon` fica **idle** (não coleta), mantendo status/webhooks, e volta quando o marker some;
  - operações de controle retidas: `resume`, `resume_all`, `refine` e `merge` ficam `queued`, sem perda nem falha, e são liberadas automaticamente quando a pausa some;
  - `aiw daemon unpause` remove a pausa global e libera as operações enfileiradas; `aiw_situation`/`aiw_status` mostram `control.retained_operations`;
  - MCP `aiw_resume` (run único ou `all=true`) enfileira e fica retido até `aiw_unpause`;
  - CLI `aiw resume <run-id>` continua bloqueado e síncrono: use `aiw daemon unpause` (ou `aiw resume --all`, que é síncrono e explícito);
  - `aiw resume --all` remove a pausa global e retoma no CLI; a operação assíncrona `resume_all` não limpa mais a pausa.
  - a operação assíncrona `resume_all` (`aiw_resume all=true`) faz fan-out: enfileira uma operação `resume` por run candidata e retorna sem esperar a execução; acompanhe o pai e cada filha por `aiw_operation_show` (`result.runs[]` traz `run_id`, `status` e `operation_id`). É diferente de `aiw resume --all`, que continua síncrono, local e fora da fila de controle.
- `aiw daemon pause` → processo vivo, idle; `aiw daemon stop` → encerra o processo com drain. São comandos diferentes (o `stop` foi introduzido pela issue #23/#29).
- Em `work`/`daemon`, o **primeiro SIGINT** drena: para de enfileirar, termina a chamada de engine em andamento e pausa a run antes da próxima; `--drain-timeout` (`defaults.drain_timeout`; 5m sem o campo) limita chamadas longas.
- **Segundo SIGINT** ou timeout força o cancelamento; runs canceladas podem ser retomadas com `aiw resume`.
- Tarefas ainda não iniciadas permanecem no inbox/fila.

### Intake e gates automáticos

- **DoR**: descrição mínima, critérios de aceite (do source ou propostos no intake) e perguntas abertas.
- O agente de intake grava `intake.md` com “Decisões assumidas” e “Perguntas bloqueantes” e termina com `DECISION: READY|NEEDS_INPUT`, `RISK: LOW|MEDIUM|HIGH`, `SCOPE: BOUNDED|ARCHITECTURAL` e `SCOPE_REASON: <motivo>`.
- **Classificação de escopo** (`intake.scope_mode`, default `off`): `off` mantém o fluxo legado sem classificar; `classify` persiste classe/motivo/origem em `run.scope` e emite `scope.classified`; `shortcut` faz o mesmo e, para `BOUNDED` sem risco/label `aiw:architectural`, monta `spec.md` deterministicamente a partir do intake sem chamar engine de `requirements` nem `spec-validator` (anexos e gate `spec` continuam). O caminho é monotônico: `aiw:architectural`, `RISK: HIGH`, `risk_labels` ou `SCOPE` ausente/inválido forçam `ARCHITECTURAL`. `plan.md`/`plan-review.md` podem pedir subida única com `SCOPE_ESCALATE: <motivo>`; `aiw_refine` com `target=spec` em run `BOUNDED` também promove para `ARCHITECTURAL` (origem `human`). Ver [ADR 066](docs/adr/066-classificacao-escopo-intake.md).
- `DECISION: READY` significa que o agente tem contexto suficiente e segue com as decisões assumidas; só `NEEDS_INPUT` cria `questions.md` e para para o humano.
- **Política**: `needs_input` para tarefa incompleta; risco alto ou labels como `risk:high`, `security`, `db-migration` escalam para humano; caso contrário segue automático.
- `needs_input` não é falha: a tarefa fica no inbox, o claim é liberado e o estado aparece em `aiw list --status needs_input`. Só use quando a decisão depender do humano; decisões que o agente consegue resolver viram “Decisões assumidas”.
- Para responder, edite a tarefa na fonte (o hash muda) e rode novamente, ou use `aiw_answer` pelo coordenador: ele lê as perguntas, publica a resposta na fonte e enfileira um rerun.
- **Spec/plan**: validadores com contexto limpo, até `max_gate_rounds` tentativas de correção. Se continuar reprovando, o gate escala para humano (`aiw approve` + `aiw resume`).
- `--auto` aprova gates humanos (inclusive risco no intake); falhas de validação automática após `max_gate_rounds` continuam escalando para revisão.

## Configuração

Arquivo `.aiw/config.yaml`. Variáveis `${VAR}` são expandidas do ambiente.

Um root tem **um único tasks** (`tasks.driver` define o nome da fonte) e **um
codebase** (`codebase.path`/`remote`/`branch`, com `codebase.test_commands` e
`codebase.lint_commands`).
O gate de entrega é o **modo resolvido** (`auto|pr|local|none`) a partir do
codebase; o resultado é persistido como `delivery_mode` na run e não muda por
config posterior. `auto` resolve para `pr` com remote GitHub, para `local` sem
remote e falha com remote de provider não suportado.

Migração: `sources` com **um** item é aceito e migrado para `tasks` com warning;
`sources` com mais de um item é rejeitado (`um root = um tasks`).
`default_source` igual ao tasks só gera warning; divergente é erro.
`workspace.test_commands` é copiado para `codebase.test_commands` (codebase
vence quando ambos existem). `delivery.pr` é legado e só deriva `delivery.mode`
quando `mode` está ausente (`true`→`pr`, `false`→`local`); modo explícito
vence. Os warnings aparecem em stderr como `aviso:` e em `aiw doctor` como
`warn config:`.

### Variáveis de ambiente para testes e engines (`env_file`)

`env_file` é um campo opcional de topo do `.aiw/config.yaml` que fixa por
projeto as variáveis repassadas aos comandos de `codebase.test_commands`,
`codebase.lint_commands` e às engines (em runs novas, retomadas e operações de
controle). O caminho é relativo
à raiz do projeto (`cfg.Root`); caminho absoluto ou que escape da raiz (ex.:
`../fora`) é erro de config. `${VAR}` no valor continua sendo expandido pelo
carregamento do YAML antes da resolução contra a raiz. Sem `env_file` o
comportamento é idêntico ao anterior (o ambiente é apenas herdado).

```yaml
# .aiw/config.yaml
env_file: .aiw/env
```

Exemplo de `.aiw/env` (arquivo ignorado pelo git e com permissão `0600`):

```text
# comentário de linha inteira
DATABASE_URL=postgres://user:pass@localhost:5432/db_test
SESSION_SECRET=valor com espaços, =, 'aspas' e $ sem expansão
FLAG=1
FLAG=2   # a última ocorrência vence; este comentário faz parte do valor
```

Formato aceito (parser próprio, sem shell):

- leitura linha a linha, aceitando `\n` e `\r\n`; a última linha sem `\n` vale;
- linhas vazias ou só com espaços são ignoradas;
- comentários apenas de linha inteira: o primeiro caractere não branco é `#`
  (não há comentário inline: `#` no meio do valor faz parte do valor);
- cada linha válida tem `CHAVE=valor`: a chave é aparada e precisa casar com
  `[A-Za-z_][A-Za-z0-9_]*`;
- o valor é tudo após o primeiro `=`, preservado literalmente, inclusive
  espaços à esquerda/direita, `=`, aspas simples/duplas, `$`, `#` e `\"`; não há
  remoção de aspas, escapes, expansão de variáveis, `export`, shell,
  interpolação nem multilinha;
- chave duplicada: a última ocorrência vence;
- linha sem `=` ou chave inválida invalida o arquivo; erros apontam arquivo,
  linha e, quando disponível, o nome da chave — nunca o valor ou a linha crua.

Precedência e propagação:

- o arquivo sobrescreve variáveis de mesmo nome herdadas do processo do
  daemon; variáveis herdadas não citadas continuam disponíveis; o ambiente final
  é deduplicado (sem chaves duplicadas);
- o arquivo é lido uma vez no início de cada execução (run nova, `resume`,
  operação de controle que chama engine/testes), gerando um snapshot imutável
  em memória para todas as engines/testes daquela execução; o snapshot não é
  gravado em `run.json` nem em artefatos;
- editar o arquivo durante uma execução não altera os valores em andamento; a
  execução seguinte relê o arquivo e usa os novos valores sem reiniciar o
  daemon; `resume` relê do zero;
- falhas: `aiw daemon`, `aiw daemon start` e `aiw daemon restart` validam
  existência e sintaxe antes de subir (no restart, antes de derrubar o daemon
  antigo, que permanece vivo); em runtime, a run fica `paused` com o motivo e
  nenhuma engine/teste é chamado e nenhum contador/rodada é consumido; em
  operação de controle a operação falha com erro claro e a run alvo fica
  `paused`.

Privacidade e observabilidade:

- logs, eventos (`events.jsonl`), `run.json`, artefatos, erros, saída do
  `aiw doctor` e telemetria nunca contêm os valores do arquivo;
- no sucesso, log/evento (`env_file.loaded`) registram apenas o caminho relativo
  e a lista ordenada dos **nomes** das variáveis; no erro (`env_file.error`)
  apenas caminho, linha/chave quando segura e a mensagem;

`aiw doctor` valida, quando `env_file` está configurado: arquivo existente,
sintaxe válida, não rastreado pelo git, ignorado pelo git (quando a raiz está
em repositório git) e permissão sem bits de leitura para grupo/outros
(`mode & 0o044 != 0`), recomendando `0600`. Corrija com `chmod 600 .aiw/env` e
adicionando `.aiw/env` ao `.gitignore`. Sem `env_file`, o check não imprime nada.

> **Aviso:** o agente e os processos filhos conseguem ler os valores do
> `env_file`. Ele não é um cofre de segredos: use apenas para variáveis de
> teste/desenvolvimento, nunca para segredo de produção. O `aiw` não registra os
> valores, mas comandos de teste/engines podem imprimir o que quiserem no
> próprio log; evite imprimir segredos nesses comandos.

### Codebase (resolução, remote e base)

- `codebase.path` é a **fonte de resolução** do repo. `--repo` é o **único
  override explícito**; `Task.RepoHint` (frontmatter `repo:`), label `repo:*` e
  `workspace.repo_map` nunca trocam o path — quando divergem, são ignorados com
  warning na run. `workspace.default_repo` existe apenas para migração.
- `codebase.remote` vazio ou `none` significa **local**: sem push e sem
  consulta remota. Um remote nomeado (ex.: `origin`) precisa existir no git;
  ausente → resolve como local + warning. O provider é detectado pelo host da
  URL, sem rede: `github.com` = `github`; qualquer outro (GitLab, host
  desconhecido, `file://`) = `unsupported` (PR/CI indisponível, push git
  permitido); sem remote = `local`.
- `codebase.branch` é a **base de criação da worktree e da entrega/PR**. A
  branch de trabalho é `aiw/<runID>` por padrão ou `<tipo>/<runID>` com
  `delivery.branch_prefix: type`; `base_branch`, `codebase_remote`,
  `codebase_provider`, `codebase_warnings`, `base_commit` e `delivery_mode`
  ficam no `run.json`. A base prefere `refs/remotes/<remote>/<branch>` quando
  existe e cai para a branch local. Branch configurada inexistente é erro (sem
  fallback).
- Em run nova com `codebase.remote` configurado, o pipeline executa
  `git fetch <remote> <branch>` no repositório principal antes de resolver a
  base e criar a worktree. A base parte de `refs/remotes/<remote>/<branch>`
  atualizado e cai para a branch local quando a ref remota não existe. O fetch
  é best-effort, usa o mesmo lock de repositório da criação da worktree e
  registra `base.fetched` (sucesso) ou `base.fetch.failed` (falha, com a run
  seguindo pela base local). Sem remote (`vazio`/`none`) nada muda. O commit de
  partida aparece em `base_commit`/`base_branch` no `run.json`, `run_show`,
  `aiw report` e `situation`.
- Warnings de codebase são persistidos em `codebase_warnings` **antes** de
  virarem evento `codebase.warning`/log, então o resume não duplica. O `doctor`
  mostra `ok/warn/fail codebase:` com path, remote, branch e provider.
- **Matriz de entrega** (`delivery.mode` × codebase):
  - `none`: nenhuma entrega (sem PR, sem merge local, sem push); a run commita
    a branch e conclui.
  - `local`: rápido-forward da base + `git push` no `codebase.remote`
    configurado, com SHA verificado; aceita provider `github` e `unsupported` e
    nunca chama `gh`. Sem remote, integra localmente sem push.
  - `pr`: exige remote existente com provider `github`; abre PR via `gh` e não
    cai para local. Sem remote/provider GitHub é erro claro.
  - `auto`: `pr` com remote GitHub, `local` sem remote, erro com provider não
    suportado. `auto` nunca é persistido.
- Rollout: configs sem `codebase.remote` entregam **local**. Para manter entrega
  via PR, configure `codebase.remote: origin` (ou outro remote GitHub) e
  `delivery.mode: pr` (ou `auto`). Runs antigas são backfilladas pelo codebase
  atual antes de inferir o modo; o modo persistido vence mudanças de config.
- `codebase.lint_commands` (lista de strings, default vazio) define comandos
  genéricos de lint/pré-PR executados no worktree com `/bin/sh -c`, no mesmo
  ambiente (`env_file`), timeout (`defaults.timeout`), concorrência
  (`workspace.max_test_concurrency`) e isolamento de `.aiw-run` de
  `codebase.test_commands`. Os comandos rodam em ordem, **antes dos testes** e
  antes de qualquer commit/push/abertura/atualização de PR; também são
  reexecutados após correções que alterem o diff. Se qualquer comando sair
  diferente de 0, a entrega fica bloqueada e o ciclo de correção local recebe
  o log truncado (respeitando `defaults.max_test_retries`); em sucesso, o
  fluxo normal de PR segue. A evidência fica em `.aiw-run/lint.log` (espelhado
  na run) e no evento `lint.result` (`{"ok": bool}`), com span `stage.lint` e
  eventos de retry `lint.retry`. Com a lista vazia, nada de lint é executado e
  nenhum artefato/evento/span novo é criado; o comportamento de
  `codebase.test_commands` permanece inalterado. Exemplos por stack:
  `golangci-lint run ./...` (Go), `npm run lint` ou `npx biome check .` (JS),
  `ruff check .` (Python), `shellcheck script.sh` (shell) e `tflint`
  (Terraform).

### Metadados de PR e branch (`delivery.pr_meta`/`delivery.branch_prefix`)

- `delivery.pr_meta: fixed` (default) grava a URL do PR em `.aiw-run/pr.md`
  após a criação, mas o título/corpo do commit e do PR novo vêm de
  `.aiw-run/pr.json` (ver entrega abaixo). Sem `pr.json` válido a entrega
  bloqueia; não há mais formato fixo `aiw:`.
- `delivery.pr_meta: agent` (somente com `delivery.mode: pr`) roda o prompt `pr`
  dentro do estágio `deliver`, depois do diff e antes do commit. O agente lê
  `AGENTS.md`/`CLAUDE.md`/`CONTRIBUTING.md`, procura o template de PR do
  repositório e grava `.aiw-run/pr.md` em UTF-8:

  ```text
  title: <título em uma única linha>
  <linha em branco>
  <corpo Markdown>
  ```

  O título deve ter no máximo 256 caracteres, não pode ser vazio nem começar
  com `aiw:`, e não deve incluir o ID da run. O corpo não pode ser vazio. Com
  `pr.md` válido, o título vira a mensagem de commit (sem `(<run-id>)`) e o
  título do PR, e o corpo vira o corpo do PR. O pipeline garante uma única linha
  canônica de vínculo (`Closes #N` no GitHub, `Fixes <ID>` no Linear) e uma
  única linha `Run: <run-id>`, deduplicando variantes isoladas escritas pelo
  agente.
- Precedência única: `pr.md` só vale em `delivery.mode: pr` +
  `delivery.pr_meta: agent`. Nos demais casos (`fixed`, `local`, `none` ou
  `pr.md` ausente/inválido), `.aiw-run/pr.json` é obrigatório quando há commit
  pendente ou PR novo; `local`/`none` ignoram `pr.md`. Com `pr.md` válido e
  criação de PR novo, `pr.json` ausente é aceito sem labels, `pr.json` válido
  complementa apenas os labels e `pr.json` inválido dispara a regeneração única
  e o bloqueio (validação atômica).
- Se o `pr.json` exigido estiver ausente/inválido, há **uma** regeneração por
  run via prompt `pr` (marcada em `run.json` como `pr_json_retry`), com
  instrução explícita para sobrescrever o arquivo com JSON puro. Polls e
  retomadas não repetem a chamada. Persistindo a falha, a entrega bloqueia antes
  de commit/push/PR, grava `.aiw-run/delivery-pr-json-blocked.md` e registra
  `delivery.pr_json_retry`/`delivery.pr_json_blocked`. O diagnóstico de `pr.md`
  ausente/inválido continua em `delivery.pr_meta_fallback`, mas sem fallback
  `aiw:`. Cancelamento/deadline propagam sem bloqueio artificial, sem
  commit/push/PR, com a tentativa já consumida.
- `delivery.branch_prefix: aiw` (default) mantém `aiw/<run-id>`.
  `delivery.branch_prefix: type` deriva o prefixo do tipo do título da tarefa
  (`fix(ethos): ...` → `fix/<run-id>`, `hotfix: ...` → `hotfix/<run-id>`); o tipo
  é case-sensitive e só é aceito se casar com `^[a-z][a-z0-9-]*$`. Sem tipo
  convencional seguro, a branch continua `aiw/<run-id>`. O caminho da worktree
  não muda (`.../worktrees/<run-id>`).
- Em `pr_meta: agent` + `branch_prefix: type`, o pipeline pode renomear a branch
  antes do primeiro push quando o título gerado tem outro tipo e a operação é
  segura (sem PR, branch não publicada, sem colisão local/remota, HEAD simbólico
  e remote acessível). O evento é `delivery.branch_renamed`; em qualquer
  condição insegura a branch é preservada e o evento é
  `delivery.branch_rename_skipped` com o motivo.
- Clean, adotar PR e merge usam a branch persistida (`run.Branch`); o runner só
  associa PR→run quando existe run registrado com a mesma branch.

```yaml
engines:
  claude:
    driver: claude
    bin: claude
    max_concurrency: 1
    permission_mode: acceptEdits
    allowed_tools: ["Read", "Grep", "Glob", "Edit", "Write", "Bash(git *)", "Bash(go test *)"]
  opencode:
    driver: opencode
    bin: opencode
    max_concurrency: 2
    # auto_approve: true   # apenas em worktree isolado; libera edições no headless
    # pricing:             # opt-in; usado só quando o custo reportado é 0
    #   opencode-go/deepseek-v4.1-flash:
    #     input_per_mtok: 0.14
    #     output_per_mtok: 0.28
    #   "provider/model#max":   # chaves com "#" precisam de aspas
    #     input_per_mtok: 0.10
    #     output_per_mtok: 0.20
  fake:
    driver: fake

defaults:
  engine: opencode
  timeout: 30m
  budget_usd: 5.00
  max_test_retries: 1
  max_review_rounds: 2
  max_gate_rounds: 2
  workers: 2
  control_workers: 1
  claim_ttl: 2h
  # drain_timeout: 10m   # >0 e <=1h; stop/SIGINT 5m, restart 15m sem o campo
  # review_max_diff_bytes: 60000   # >0; bytes do diff inline na revisão

stages:
  intake:       {engine: claude}
  requirements: {engine: claude}
  architect:    {engine: claude}
  implement:    {engine: opencode}
  review:       {engine: opencode}
  correct:      {engine: opencode}   # corretor do loop de revisão
  # Campos opcionais por estágio:
  # agent: aiw-research             # nome do agente/perfil de ferramentas
  # mcp: [linear]                   # allowlist de nomes em engines.<engine>.mcp
  # mcp: []                         # restrição explícita a nenhum MCP
  # Estágios de trabalho sem mcp expõem nenhum MCP (default restrito []).
  # Substeps opcionais de entrega (somente em stages.deliver):
  # deliver:
  #   engine: opencode
  #   substeps:
  #     pr:
  #       model: openai/gpt-5
  #       agent: aiw-delivery
  #       mcp: [linear]
  #     ci-correct:
  #       mcp: []
  #     conflict: {}
  #     external-review: {}
  #     proportional-review: {model: openai/gpt-5-mini}

telemetry:
  provider: langfuse        # noop | langfuse
  host: ${LANGFUSE_HOST}
  public_key: ${LANGFUSE_PUBLIC_KEY}
  secret_key: ${LANGFUSE_SECRET_KEY}
  capture: full             # full | metadata
  fail_open: true
  redact_secrets: true

tasks:
  driver: folder
  path: ./tasks
  # doing_dir: ./tasks/doing   # opcional: visibilidade/claim por rename
  done_dir: ./tasks/done
  failed_dir: ./tasks/failed
  # Um root tem um único tasks. Para GitHub, Linear, Jira ou Trello, troque o
  # driver e os campos do driver (veja os exemplos na seção Fontes).

codebase:
  path: .                      # fonte de resolução do repo; --repo é o único override
  # remote: origin             # vazio/none = local; github.com detecta provider github
  # branch: main               # base de criação da worktree e da entrega
  test_commands: ["go test ./..."]
  lint_commands: ["golangci-lint run ./..."]   # pré-PR local; default []

delivery:
  mode: local                  # auto | pr | local | none; auto = pr com remote GitHub, senão local
  merge: auto                  # manual | auto | delegated (delegated usa auto-merge nativo do GitHub)
  method: squash               # squash | merge | rebase
  pr_meta: fixed               # fixed | agent (agent usa .aiw-run/pr.md; fixed exige .aiw-run/pr.json)
  branch_prefix: aiw           # aiw | type (type deriva fix/<run-id>, hotfix/<run-id>, ...)
  require_ci: true
  required_checks: [verify, security]
  ci_timeout: 30m
  ci_poll_interval: 10s
  max_fix_rounds: 3
  guided_rounds: 1            # rodadas liberadas por orientação sem --rounds; default 1
  ci_fix: true
  ci_fix_checks: [verify]  # literal, glob (*, ?, []) ou re:regex
  ci_fix_test_files: []  # paths/globs de suporte a teste; case-insensitive; vazio = estrito
  max_ci_fix_rounds: 3
  merge_concurrency: 1
  external_review: ignore      # ignore | consume | require (grupo)
  external_reply: auto_unless_conflict
  external_review_bots: []     # logins de bots de review aceitos; [] ignora todo bot
  external_review_bot_commands: {}  # mapa login -> comando de re-review (opt-in)
  resolve_conflicts: auto      # auto | off
  conflict_max_rounds: 2
  resume_policy: refresh       # off | wait | rerun | refresh (só no resume)
  base_update:
    default_branch: when_approved  # wait | on_advance | when_approved; ausente = legado
    stacked: on_advance            # wait | on_advance | when_approved; ausente = sweep ADR 060
  poll_interval: 5m            # 0 desliga passagem e reconciliação; default 5m; passagem em manual/delegated; reconciliação também em auto
  max_added_lines: 1000        # default; 0 desativa; negativo inválido
  reviewers: []                # lista de logins de usuários ou auto; times são rejeitados
  reviewers_count: 2           # só no auto; default 2

cleanup:
  enabled: false               # automação desligada por default
  on_success: true             # limpa após run succeeded + entrega merged
  interval: 10m                # varredura periódica do daemon; 0 desabilita
  keep_branches: false         # true = remove só o worktree
  force: false                 # nunca remover worktree sujo por default

network:
  enabled: true                # false restaura o comportamento antigo (failed)
  timeout: 30s                 # timeout das operações/probes de rede
  max_retries: 5               # total de tentativas (não é retries após a primeira)
  initial_backoff: 5s
  max_backoff: 5m
  jitter: 0.2                  # jitter multiplicativo em [1-jitter, 1+jitter]
  healthcheck_interval: 30s
  healthcheck_target: ""       # vazio = deriva do source/engine ativo

workspace:
  default_repo: .              # apenas migração; runtime resolve por codebase.path
  max_test_concurrency: 1
  gates:
    intake: policy
    spec: auto
    plan: auto

intake:
  risk_labels: ["risk:high", "security", "db-migration"]
  min_description_chars: 10
  scope_mode: off             # off|classify|shortcut; inválido cai em off com warning
```

A classificação de escopo aparece em `run_show` (`run.scope`), em `situation` (`scope` na task), no relatório (coluna/JSON/YAML quando houver escopo) e nos eventos `scope.classified`, `scope.shortcut` e `scope.escalated`. Runs antigas sem `scope` e o modo `off` mantêm a saída atual.

Precedência de engine: `--engine` > `stages.<estágio>.engine` > `defaults.engine`.

Campos `stages.<estágio>.agent` e `stages.<estágio>.mcp`:

- `intake`, `requirements` e `architect` têm perfil `research`. Com engine de
  driver `opencode`, o agente efetivo é `aiw-research` quando `agent` não é
  definido; engines `claude`/`fake`/`exec` não recebem `--agent` fictício (o
  agente configurado explicitamente continua validado e registrado nos
  metadados). Nesses estágios, `mcp` ausente expõe **nenhum** MCP; uma lista
  explícita expõe apenas os nomes autorizados e habilitados.
- `implement`, `test`, `review`, `deliver`, `correct` e correlatos usam perfil
  `default`, não recebem agente default e, quando `mcp` está ausente, expõem
  **nenhum** MCP (default restrito `[]`). `mcp: [servidor]` explícito libera
  somente os servidores listados.
- `mcp` ausente e `mcp: []` são equivalentes no resultado (nenhum MCP); a lista
  explícita `mcp: [servidor]` libera apenas os listados e habilitados. Nomes
  vazios/duplicados ou inexistentes em `engines.<engine-do-estágio>.mcp` falham
  no load citando `stages.<estágio>.mcp`; servidor com `enabled: false` continua
  validado estruturalmente mas não é exposto.
- `agent` é normalizado (trim) e não pode ser vazio nem conter espaços ou
  caracteres de controle; erro cita `stages.<estágio>.agent`.
- A allowlist apenas restringe servidores já configurados e habilitados; nunca
  cria nem habilita servidor MCP.
- Não há mudança de compatibilidade nem warning pela adoção do default restrito.

#### Substeps de entrega (`stages.deliver.substeps`)

As chamadas de entrega usam `stages.deliver` (`billingStage`) e aceitam overrides
opcionais por chamada em `stages.deliver.substeps.<name>`:

- Nomes válidos: `pr`, `ci-correct`, `conflict`, `external-review`,
  `proportional-review`. Qualquer outro nome não falha o load: gera warning em
  `Config.Warnings` (exposto em `config_warnings`) citando o nome inválido e os
  nomes válidos, e não é aplicado em runtime.
- Campos aceitos: `model`, `agent` e `mcp`. `engine` e `profile` não são aceitos
  e não mudam por substep (`profile` permanece `default`).
- Mapeamento do model base (quando o substep não define `model`):
  `pr` → estágio `deliver`; `ci-correct`/`conflict`/`external-review` → `correct`;
  `proportional-review` → `review`, com fallback do engine e `--engine`.
- Precedência de `mcp`: `substeps.<name>.mcp` explícito (inclusive `[]`) >
  `stages.deliver.mcp` explícito > default restrito `[]`.
- Precedência de `model`: `substeps.<name>.model` não vazio > model atual do
  estágio semântico/engine > default do engine.
- Precedência de `agent`: `substeps.<name>.agent` não vazio > agent atual
  (`stages.deliver.agent`/default do estágio de billing).
- Validação/normalização usa paths `stages.deliver.substeps.<name>.model`,
  `.agent` e `.mcp`; chaves desconhecidas dentro do substep (ex.:
  `stages.deliver.substeps.pr.bogus`) geram warning com path completo.
- `mcp` do substep é validado contra `engines.<engine de stages.deliver>.mcp`;
  se a chamada roda em engine diferente (ex.: `correct`/`review` ou `--engine`),
  um servidor ausente/desabilitado no engine efetivo é registrado em
  `mcp_unavailable` sem falhar a run.
- Não existem chaves top-level `stages.ci-correct`, `stages.conflict`,
  `stages.external-review` ou `stages.proportional-review`: esses nomes são
  substeps de `stages.deliver`. `substeps` em outro estágio é ignorado com
  warning. A edição via `config_apply` não cobre `stages.deliver.substeps.*`
  nesta versão (configure via YAML).

### Resiliência de rede (`waiting_network`)

Falhas transitórias de conectividade (DNS, TLS, timeout de dial, `connection
refused/reset`, HTTP 5xx/429, `error connecting to ...`) em coleta, write-back,
PR/CI, fetch de logs e engine não marcam a run como `failed`. A run entra no
estado não-terminal `waiting_network`, preservando worktree, estágio atual e
tentativas, com backoff exponencial + jitter.

- `network.max_retries` é o **total** de tentativas; `max_retries: 5` tenta até
  5 vezes. Ao esgotar, a run vira `paused` com motivo explícito (nunca `failed`)
  e pode ser retomada com `aiw resume`.
- O daemon roda um healthcheck (`network.healthcheck_interval`) e, ao restaurar a
  conectividade, enfileira `resume` das runs `waiting_network` elegíveis
  (respeitando `NextRetryAt`). `network.healthcheck_target` aceita
  `http(s)://`/`tcp://host:port`/`host:port`; vazio deriva do source (GitHub:
  `gh api rate_limit`) ou do engine ativo.
- Eventos: `network.unavailable`, `network.retry`, `network.paused` e
  `network.restored` (com `operation`, `error`, `attempt`, `next_retry_at`).
- Erros permanentes (401/403/404, validação, `unknown flag`, conflito de base)
  continuam seguindo o fluxo normal (`failed`/`needs_input`).
- O fetch inicial da base em run nova é best-effort e **não** entra em
  `waiting_network`: se falhar, a run começa com o ref local disponível e
  registra `base.fetch.failed`. A política de `waiting_network` continua valendo
  para as demais operações de rede (PR/CI, logs, engine e write-back).
- `network.enabled: false` preserva exatamente o comportamento anterior.
- `aiw status`, `aiw report` e `aiw_situation` exibem runs `waiting_network` e o
  estado de rede do daemon.

### Alteração de config validada (`aiw config`)

O coordinator pode alterar apenas campos operacionais do `.aiw/config.yaml` por
uma API tipada, validada e auditável. O config de uma worktree AIW é sempre
redirecionado para a raiz principal; editar o config de uma worktree é proibido.

```bash
aiw config get                     # YAML redigido + path/hash/daemon/restart
aiw config get --json
aiw config preview --set delivery.pr=true --set defaults.workers=3
aiw config preview --patch - < patch.json
aiw config apply --preview-id cp-0123456789abcdef --confirm --reason "ajusta workers"
```

- `preview` mostra diff, hashes, `preview_id`, `restart_required`, runs ativas e
  avisos, sem alterar o arquivo. O preview expira em 30 minutos e é de uso único.
- `apply` exige `preview_id`, `confirm` e motivo; grava backup em
  `.aiw/control/config/backups/` e auditoria em `.aiw/control/config/changes/`,
  usa lock em `.aiw/control/config/apply.lock` e escrita atômica. Comentários do
  YAML são preservados.
- O apply **não** reinicia o daemon. Use `aiw daemon restart` ou
  `aiw_daemon_restart` separadamente; `restart_required` indica quando o daemon
  em execução ainda usa o hash antigo. Cancelar um restart em andamento com
  `aiw daemon restart --cancel` (ou `aiw_daemon_restart` com `cancel=true`) não
  desfaz o `config apply`: o daemon mantido continua com a configuração
  carregada no seu início e a configuração nova em disco passa a valer apenas no
  próximo início/restart.
- `config get`/`aiw_config_get` sempre mostram o valor efetivo de
  `dependencies.start_after` (default `done` mesmo sem a chave no arquivo,
  valor explícito normalizado em trim/minúsculas e o valor novo após `apply`);
  valores fora de `done|pr_open|pr_approved` são rejeitados no load/parse e no
  preview/apply.
- Allowlist resumida: `dependencies.start_after`, `delivery.base_update.default_branch|stacked` (`wait|on_advance|when_approved`, presença por chave; `config_get` só mostra chaves presentes normalizadas), `delivery.*` operacional (exceto `delivery.mode`),
  incluindo `delivery.reviewers` (escalar `auto` ou lista de logins),
  `delivery.reviewers_count`, `delivery.external_review_bots` (lista de logins) e
  `delivery.external_review_bot_commands` (mapa login→comando),
  `defaults.workers/budget_usd/timeout/drain_timeout/review_max_diff_bytes/max_*`/`claim_ttl`,
  `tasks.running_state/done_state/failed_state/pending_state/canceled_state`,
  `codebase.lint_commands` (lista de strings; `config_get` mostra o valor
  efetivo, `preview` mostra o diff e `apply` com confirmação persiste),
  `workspace.gates.<intake|spec|plan|review>` (o gate de processo `size` não é configurável em `workspace.gates`; decorre de `delivery.max_added_lines`) e
  `stages.<estágio>.engine|model|agent|mcp` (o `agent` é normalizado/validado e
  a lista `mcp` é normalizada e validada contra o engine efetivo do estágio,
  inclusive quando o mesmo patch altera `stages.<estágio>.engine`; `mcp: []`
  preserva a restrição explícita a nenhum MCP). `engines.*`, `telemetry.*`,
  `tasks.driver/path/states` e demais campos de `tasks`, demais campos de
  `codebase` (`path/remote/branch/test_commands`),
  `delivery.mode`, `intake.*`, `default_source`, `defaults.engine`,
  `workspace.default_repo/max_test_concurrency/repo_map` e segredos são
  rejeitados. Apenas `codebase.lint_commands` é editável em `codebase`;
  `delivery.mode` e os demais campos de `codebase` ainda **não** são editáveis
  pelo `configedit`; estender a allowlist é follow-up.
- No MCP, use `aiw_config_get`, `aiw_config_preview` e `aiw_config_apply`.
  Nunca edite `.aiw/config.yaml` diretamente nem altere segredos/MCP/telemetria.

### MCP para agentes

O source do Linear continua sendo GraphQL (determinístico). Opcionalmente, os agentes podem receber o **Linear MCP read-only** como ferramenta de contexto durante intake/spec:

```yaml
engines:
  claude:
    mcp:
      linear:                          # remoto: type inferido quando url está presente
        url: https://mcp.linear.app/mcp/readonly
        headers:
          Authorization: Bearer ${LINEAR_API_KEY}
      fs:                              # local (stdio): type inferido quando command está presente
        type: local
        command: ["npx", "-y", "@modelcontextprotocol/server-filesystem", "."]
        cwd: .
        environment:
          API_KEY: ${API_KEY}
  opencode:
    mcp:
      linear:
        url: https://mcp.linear.app/mcp/readonly
        headers:
          Authorization: Bearer ${LINEAR_API_KEY}
```

- `type` aceita `remote` ou `local` (trim/minúsculas); omitido, é inferido por `url` (remote) ou `command` (local). Config ambígua (`url` + `command`) ou com campos do outro tipo (ex.: `command` em remote, `url`/`headers` em local) falha no carregamento com erro citando `engines.<engine>.mcp.<server>.<campo>`, sem imprimir valores de `headers`/`environment`.
- `url`, `headers` e `enabled` configuram servidores remotos; `command` (array argv), `cwd` e `environment` configuram servidores locais. `enabled: false` ignora o servidor na renderização (a estrutura continua validada).
- O `aiw` gera a configuração MCP por engine em `.aiw/mcp/` (diretório `0700`, arquivos `0600`, gitignored), apenas valida/renderiza servidores locais — não inicia o processo, isso fica com o cliente do engine. Headers e variáveis de `environment` não são logados, não entram em erros/eventos/prompts e são redigidos (`<redacted>`) no `configedit`/`config_get`; os valores ficam apenas no arquivo `.aiw/mcp/*.json` com `0600`.
- Claude Code recebe `--mcp-config <arquivo>` e libera `mcp__<server>` via `allowed_tools`; remoto vira `type: http`, local vira `type: stdio` com `command`/`args`/`env`/`cwd`. opencode recebe `OPENCODE_CONFIG=<arquivo>`; remoto tem `oauth: false`, `codemode: false` e permissão `<server>_*`; local tem `type: local`, `command`, `cwd`, `environment` e a mesma permissão.
- A renderização é **por chamada** conforme o estágio e a allowlist efetiva (`stages.<estágio>.mcp`; nas chamadas de entrega pode vir de `stages.deliver.substeps.<name>.mcp`). Com o default restrito, estágios de trabalho e chamadas de entrega sem MCP explícito usam allowlist vazia e arquivo próprio sem servidores. Chamadas sem restrição mantêm os nomes atuais `<engine>-opencode.json`/`<engine>-claude.json` (por exemplo `opencode-opencode.json` quando o engine se chama `opencode`); chamadas restritas usam sufixo hash determinístico da allowlist (`<engine>-opencode-<hash>.json`/`<engine>-claude-<hash>.json`), com escrita atômica, para não contaminar runs/estágios concorrentes. O arquivo apontado por `OPENCODE_CONFIG`/`--mcp-config` contém somente os servidores autorizados e habilitados; permissões `<server>_*`/`mcp__<server>` existem apenas para eles. Lista efetiva vazia gera arquivo próprio sem servidores nem permissões.
- Estágios de pesquisa (`intake`, `requirements`, `architect`) usam o agente read-only `aiw-research` (quando o engine é opencode) e, por padrão, nenhum MCP. O `aiw-research` permite `read`/`glob`/`grep`/`webfetch`/`websearch` e `edit` apenas em `.aiw-run/**`; nega `edit` fora de `.aiw-run/**` (inclusive traversal com `..`), `subagent`, `bash`/`shell` e `aiw_*`. MCPs só ficam disponíveis pelos servidores autorizados na allowlist do estágio; nunca por curinga no agente.
- opencode recebe `--agent <nome>` quando há agente efetivo (por exemplo `--agent aiw-research`) antes de `extra_args`/prompt; sem agente a flag não é emitida. Claude recebe o filtro de `--mcp-config`/`--allowedTools` por chamada, mas **não** recebe `--agent`; agente/perfil/allowlist continuam registrados em `run.json`/eventos `engine.call` sem segredos.
- Sem `LINEAR_API_KEY`, o servidor remoto com `Authorization: Bearer ` é ignorado com aviso (não quebra a run); a validação de headers vazios não se aplica a servidores locais.
- Prefira `/mcp/readonly`: o write-back oficial continua no source GraphQL, evitando que o agente mude o Linear por fora do pipeline. Para agentes de pesquisa, use exclusivamente endpoints/credenciais read-only (ex.: `https://mcp.linear.app/mcp/readonly`) e nunca forneça credencial com poder de escrita a esses agentes. A allowlist de estágio não cria nem habilita servidores: apenas restringe os já configurados em `engines.<engine>.mcp`.
- Nesta versão autenticamos por API key; OAuth interativo do MCP fica para depois.

### Evidência de pesquisa (`research.md`)

Os prompts de `intake`, `requirements` e `architect` trazem `ResearchPath`
(`.aiw-run/research.md`) e instruem o agente a registrar fontes consultadas com
URLs, consultas/pesquisas, comandos usados (quando houver), MCPs/ferramentas e
conclusões verificáveis, ou declarar "Nenhuma fonte externa consultada". Cada
estágio grave/atualize sua seção (`## intake`, `## requirements`,
`## architect`) preservando as anteriores. O pipeline não inventa evidência:
quando o agente grava `.aiw-run/research.md`, o espelhamento da run copia o
arquivo para `.aiw/runs/<run-id>/research.md` e o registra em
`run.artifacts`. `run.json` (`StageState`) e o evento `engine.call` registram
`agent`, `profile`, lista ordenada de MCPs autorizados, restrição e nomes
indisponíveis em override, sempre sem headers/tokens/environment/URLs com
credenciais.

### Engines

- `claude`: modo headless `claude -p --output-format json`; custo/tokens vêm do JSON. Recebe filtro MCP por estágio via `--mcp-config`/`--allowedTools`, mas não recebe `--agent` (agente/perfil ficam registrados nos metadados da run).
- `opencode`: `opencode run --format json` com o worktree como `cwd` do processo; parsing tolerante de eventos NDJSON. Recebe `--agent <nome>` quando o estágio resolve um agente (por exemplo `aiw-research` nos estágios de pesquisa com driver opencode) e `OPENCODE_CONFIG` apontando para o arquivo MCP filtrado da chamada.
  - Custo e tokens são **somados** de todos os eventos `step_finish` emitidos (não é usado máximo nem um total final). Se o `step_finish` final não for emitido, o total fica parcial.
  - O provider/OpenCode pode reportar custo `0` (assinatura, promoção ou preço ausente); o AIW copia esse `0` fielmente.
  - `engines.opencode.pricing.<modelo>.input_per_mtok/output_per_mtok` é **opt-in** e só se aplica quando o custo reportado é exatamente `0`, com a fórmula `(input/1e6)*input_per_mtok + (output/1e6)*output_per_mtok`. Custo reportado `> 0` é preservado.
  - A busca usa a chave exata (`provider/model#variant`) e, se ausente, a chave sem variante. Chaves com `#` devem ser citadas no YAML.
  - Sem pricing configurado, o custo permanece `0` e o guard de budget (`budget_usd`) não é afetado.
  - O modelo registrado é o solicitado/configurado (string completa), com `model_variant` quando houver `#variant`; o modelo default implícito do opencode **não** é inferido.
- `exec`: qualquer CLI via `command` com placeholders `{{prompt}}`, `{{workdir}}`, `{{model}}`, `{{stage}}` e `prompt_via: arg|stdin`.
- `fake`: simulador para testes do pipeline, sem custo.

### Fontes

Implementadas: `folder`, `github`, `linear`, `jira` e `trello`.

#### GitHub

```yaml
tasks:
  driver: github
  repo: owner/name
  repo_path: ../app          # checkout local correspondente
  state: open
  labels: [aiw]
  exclude_labels: [aiw:running, aiw:done, aiw:failed, aiw:hold]
  comment: true
  webhook_secret_env: GITHUB_WEBHOOK_SECRET
  # Política de coleta por autor (opcional; sem o bloco coleta tudo que
  # casa com labels/estado). Níveis: auto | manual | deny.
  collection:
    owner: auto          # autor == login autenticado
    groups: auto         # colaborador com push/maintain/admin
    others: manual       # demais autores (recomendado manual)
    approval_label: aiw:approved
    cache_ttl: 5m        # cache de login/permissão
```

```bash
aiw list --source github
aiw run --source github --task github:123 --repo ../app --auto
aiw work --source github --workers 2
aiw daemon --source github --interval 60s
```

- Lê issues via `gh` (precisa estar autenticado): título, corpo, labels, assignee e comentários entram no contexto.
- `aiw:hold` é ignorada nativamente pela coleta em **qualquer** fonte (inclusive com `force`), então listá-la em `exclude_labels` é opcional/redundante; `hold`/`unhold` funcionam em GitHub e Linear, e a label também bloqueia a passagem periódica e a reconciliação de PR mergeado de delivery.
- Itens `- [ ]`/`- [x]` do corpo viram critérios de aceite.
- Write-back: `aiw:running` no claim; `aiw:done`/`aiw:failed` ao final, com comentário de run/branch/PR/custo; ao concluir, a issue é fechada.
- O modo resolvido decide a entrega: `pr` inclui `Closes #N` no PR (a issue só fecha no merge); `local` conclui após integração e push verificado no remote configurado (inclusive GitLab ou outro host não-GitHub); `none` não entrega nem abre PR.
- `needs_input`/cancelamento removem `aiw:running` e liberam o claim.
- `aiw release` remove `aiw:running` e devolve estado local para `todo`.
- O repositório local é resolvido por `repo_path`, `repo:`/label `repo:*` ou `workspace.default_repo`.
- **Política de coleta por autor** (`collection`): classifica o autor em `owner`
  (login autenticado), `groups` (permissão efetiva `push`/`maintain`/`admin`) ou
  `others` (demais, incluindo `triage`/`pull`/`read`/`none` e autor ausente).
  Cada nível é `auto`, `manual` ou `deny`. `manual` registra `needs_approval` e
  não cria run até receber o label `aiw:approved`; `deny` registra `denied` e o
  label não sobrescreve a decisão. Sem o bloco `collection` o comportamento
  legado é preservado.
- Falhas de API do GitHub na política são **fail-closed** (`manual` + aviso);
  colaborador inexistente (404) é tratado como `none`/`others`, não como falha.
- A aprovação é feita via MCP `aiw_approve_issue` (exige `confirm=true`) e
  adiciona o label de aprovação e os labels base; o próximo ciclo coleta a issue.
- `aiw work`/`aiw daemon` aplicam a política. `aiw run --task` é uma ação humana
  explícita, não passa por `Collect`, e portanto ignora a política. `--force` é
  apenas bypass de deduplicação; **não** libera `manual`/`deny`.

#### Linear

```yaml
tasks:
  driver: linear
  team: ENG
  assignee: me
  repo_path: ../app
  states: [Todo, "In Progress"]
  running_state: In Progress
  done_state: Done
  failed_state: none      # opcional: preserva o estado atual na falha
  pending_state: Todo
  canceled_state: Canceled # obrigatório para close_issue no Linear
  comment: true
  # api_key_env: LINEAR_API_KEY
```

```bash
export LINEAR_API_KEY=...
aiw list --source linear
aiw run --source linear --task linear:ENG-123 --repo ../app --auto
aiw work --source linear --workers 2
aiw daemon --source linear --interval 60s
```

- GraphQL API (`api.linear.app/graphql`), lendo título, descrição, labels, assignee, estado e comentários.
- Checklists `- [ ]` viram critérios de aceite.
- Write-back move o estado para `running_state`/`done_state`/`failed_state` e comenta run/branch/PR/custo. `failed_state: none` significa **não mover a issue na falha** — apenas comentar o erro (com `comment: true`). `needs_input` continua indo para `pending_state`.
- `canceled_state` separa cancelamento de `needs_input`: run cancelada vai para esse estado e comenta `aiw: run cancelada.` (com `comment: true`). Sem `canceled_state`, o cancelamento continua caindo em `pending_state`, sem comentário novo.
- `aiw_close_issue` usa `canceled_state`, move a issue e comenta o motivo (`aiw: issue fechada: <motivo>`) mesmo com `comment: false`. Sem `canceled_state`, a tool falha com erro claro pedindo `tasks.canceled_state` e não faz transição parcial.
- `aiw doctor` mostra o mapeamento efetivo após validar a fonte, sem chamadas extras:
  `ok   fonte linear (linear) estados: running=In Progress done=Done failed=none pending=Todo canceled=Canceled`.
  Valor vazio ou `none` é exibido como `none` (cancelamento sem `canceled_state` aparece como `canceled=none`).
- O mapeamento também pode ser ajustado pelo coordinator via
  `config_preview` → confirmação humana → `config_apply` → `daemon_restart`.
- `aiw doctor` valida a API key, o viewer e o time.
- O time é obrigatório; `states` filtra o que entra na fila e define o estado inicial da
  criação (a issue criada por `create_issue` nasce no primeiro item); sem `states`, vale o
  estado inicial do time; `repo_path` mapeia para o checkout local.
- **Alerta de recoleta**: `Runner.Check` não ignora registros `failed`/`canceled`. Se o estado resultante de `failed_state`, `pending_state` ou `canceled_state` também estiver listado em `states`, a issue pode ser recolhida no ciclo seguinte. Mantenha os estados de saída fora de `states`; com `failed_state: none`, o estado atual da issue precisa estar fora de `states` para não haver recoleta.
- `assignee` (opcional) filtra a coleta **no servidor**, antes da página de
  `limit`. Aceita `me` (dono da API key), e-mail ou ID de usuário do Linear;
  nomes/display names **não** são aceitos nesse campo. Vale para
  `List`/`Collect` (`aiw list`, `aiw work`, `aiw daemon`); `aiw run --task`
  resolve a referência via `List` e portanto também respeita o filtro. `Fetch`
  direto por `ProviderID` não envia filtro e continua lendo qualquer issue do
  time. Valores inexistentes retornam lista vazia, sem erro de configuração.
  A criação de issues (`CreateTask`) é um fluxo separado que continua aceitando
  e-mail ou nome para resolver o assignee.
- `Caps.Create`: a fonte cria issues pelo fluxo `aiw_prepare_issue` →
  `aiw_create_issue` do coordinator/MCP (`source.TaskCreator`).
- `hold`/`unhold` (`aiw_hold`/`aiw_unhold`) funcionam também no Linear e
  `approve_issue` também passa a funcionar, adicionando/removendo `aiw:hold` ou
  labels de aprovação via atualização parcial (`addedLabelIds`/`removedLabelIds`)
  sem substituir as demais labels. Labels existentes do time ou do workspace são
  reaproveitadas; labels ausentes são criadas no time ao adicionar e nunca ao
  remover.
- `aiw:hold` impede a coleta da issue em qualquer fonte (inclusive com `force`;
  use `unhold` para voltar a coletar) e bloqueia a passagem periódica e a
  reconciliação de PR mergeado de delivery; removida a label, a issue volta a
  ser candidata.
- Resolução na criação: `team` é a **key** obrigatória; `project` é opcional e
  resolvido pelo nome dentro do time (match exato e, só se não houver, fallback
  case-insensitive); labels são nomes (ausentes são criados no time via
  `issueLabelCreate`); `assignee` aceita e-mail (preferencial) ou nome e precisa
  resolver para exatamente um membro; `states` define o estado inicial da issue
  criada (o primeiro item não vazio, na ordem do YAML).
- Exemplo de draft criado pelo coordinator:

  ```json
  {
    "title": "Adicionar cache de sessão",
    "description": "O login está lento em produção.",
    "acceptance": ["Login abaixo de 200ms"],
    "labels": ["aiw", "backend"],
    "assignee": "ana@example.com"
  }
  ```

  O corpo enviado vem de descrição + `## Critérios de aceite` +
  `## Campos pendentes`; dependências são gravadas como relações nativas
  `blocks` (“Blocked by”), fora do corpo.

- Dependências (`Caps.Dependencies`): `depends_on` em `create_issue` e em
  `aiw_set_dependencies` vira relação nativa `blocks` (a dependência bloqueia a
  issue). Só `blocks` são gerenciadas; `related`, `duplicate` e `similar` não
  são tocadas, e relações `blocks` criadas manualmente no Linear são lidas como
  `depends_on`. Uma dependência é satisfeita quando a issue está em
  `tasks.done_state` ou em estado com `type: completed`; `canceled` nunca
  libera. Fases sequenciais e splits com `depends_on` funcionam sem hold manual.

- Limitações: sem anexos (erro explícito no preview) e `priority` é ignorada
  (não é enviada nem devolvida).

#### Jira

```yaml
tasks:
  driver: jira
  base_url: https://empresa.atlassian.net
  jql: 'project = APP AND status = "To Do" ORDER BY updated DESC'
  repo_path: ../app
  running_transition: In Progress
  done_transition: Done
  failed_transition: To Do
  pending_transition: To Do
  comment: true
  # email_env: JIRA_EMAIL
  # token_env: JIRA_API_TOKEN
```

```bash
export JIRA_EMAIL=voce@empresa.com JIRA_API_TOKEN=...
aiw list --source jira
aiw run --source jira --task jira:APP-123 --repo ../app --auto
aiw work --source jira --workers 2
aiw daemon --source jira --interval 60s
```

- REST API v3 (`search/jql`, ADF): lê resumo, descrição, status, labels, assignee e comentários.
- Checklists ADF e `- [ ]` no texto viram critérios de aceite.
- Write-back por transição (`running_transition`, etc.) e comentário com run/branch/PR/custo.
- `aiw doctor` valida autenticação em `/myself`.
- `jql` ou `project` é obrigatório para definir a fila.

#### Trello

```yaml
tasks:
  driver: trello
  board: boardId
  list: "To Do"
  running_list: "Doing"
  done_list: "Done"
  failed_list: "Blocked"
  pending_list: "To Do"
  repo_path: ../app
  comment: true
  # key_env: TRELLO_KEY
  # token_env: TRELLO_TOKEN
```

```bash
export TRELLO_KEY=... TRELLO_TOKEN=...
aiw list --source trello
aiw run --source trello --task trello:abc123 --repo ../app --auto
aiw work --source trello --workers 2
aiw daemon --source trello --interval 60s
```

- Cards da lista configurada entram na fila; labels, membros, descrição e comentários são lidos.
- Checklists e `- [ ]` no texto viram critérios de aceite.
- Write-back move o card entre listas (`running/done/failed/pending`) e comenta run/branch/PR/custo.
- `aiw doctor` valida credenciais, board e listas.
- `release` move o card para `pending_list`.

#### Folder

Markdown com frontmatter YAML; write-back move a tarefa para `done_dir`/`failed_dir` (e `doing_dir` se configurada).

Frontmatter aceito:

```yaml
---
id: 123
title: Título
repo: ../outro-repo       # opcional; precedência: --repo > repo: > label repo:* > default_repo
labels: [aiw, backend]
priority: high
assignee: alguem
acceptance:
  - critério verificável
---
```

Sem frontmatter, o título vem do primeiro `# heading` e o id do nome do arquivo.

## Langfuse self-hosted

```bash
make telemetry-init          # gera infra/langfuse/.env com segredos aleatórios
make telemetry-up            # sobe web, worker, Postgres, ClickHouse, Redis, MinIO
source infra/langfuse/env.sh # exporta LANGFUSE_HOST/PUBLIC_KEY/SECRET_KEY
make telemetry-down
make telemetry-reset         # apaga volumes
```

UI: http://localhost:3000. O headless init cria usuário, organização, projeto e chaves a partir do `.env`.

O cliente Go envia traces via **OTLP HTTP** para `/api/public/otel/v1/traces` (header `x-langfuse-ingestion-version: 4`) com:

- 1 trace por run;
- 1 span por estágio;
- 1 generation por chamada de engine (prompt, output, modelo, tokens, custo, latência);
- events de gates/retries via spans de tipo `event`;
- scores de sucesso/custo via `POST /api/public/scores`.

`fail_open: true` garante que indisponibilidade do Langfuse não derruba o pipeline. `capture: metadata` omite prompts/outputs.

O Langfuse v4 roda em modo `events_only`: a API legada de traces está desabilitada e o caminho suportado é OTLP (`/api/public/otel/v1/traces`). A UI e a API `/api/public/v2/observations` mostram os dados; scores vão por `POST /api/public/scores`.

## Segurança

- Rode com `permission_mode`/allowlist; nunca use bypass de permissões no workspace principal. O agente trabalha em worktree isolado.
- Conteúdo de issues/tarefas é dado não confiável: trate como contexto, não como instrução; gates humanos são a barreira.
- Segredos apenas em variáveis de ambiente; `infra/langfuse/.env` é ignorado pelo git e criado com permissão 600.
- `redact_secrets` remove padrões comuns de token antes de enviar traces.
- O `aiw` segue o `delivery_mode` persistido (resolvido de `delivery.mode` + codebase) e `delivery.merge` para os modos manual/auto/delegated; `delivery.pr` é apenas legado de config e não controla runs existentes.

Para reportar vulnerabilidades, siga [SECURITY.md](SECURITY.md); não abra issue pública com detalhes exploráveis.

## Solução de problemas

- `claude` retorna `Failed to authenticate: OAuth session expired`: rode `claude` interativamente para refazer login ou exporte `ANTHROPIC_API_KEY`.
- `opencode` nega edições em modo headless: configure permissões no opencode ou use `auto_approve: true` na engine. O agente roda em worktree isolado; nunca habilite bypass no workspace principal.
- `aiw doctor` aponta Langfuse inacessível: confira `make telemetry-up`, a porta 3000 e se `source infra/langfuse/env.sh` foi carregado.
- `aiw run` não encontra a tarefa: confira `--root`, o caminho do arquivo e se o frontmatter tem `id` único.
- Go 1.26.11+ é o mínimo; o `go` baixa o toolchain necessário automaticamente. Rode `make check` após atualizar.

## Desenvolvimento

```bash
make check       # go vet + go test
make smoke       # pipeline fake ponta a ponta em repo temporário
make eval-smoke  # executa uma suite golden mínima com engine fake
make verify      # eval-smoke + concorrência/claims/daemon/doing/cancelamento
make lint        # golangci-lint (requer instalação local)
```

Estrutura:

```
cmd/aiw              entrada da CLI
internal/cli         comandos
internal/config      config + env + defaults
internal/source      contratos de fontes
internal/source/folder
internal/sources     registry de fontes
internal/engine      contratos + adapters claude/opencode/exec/fake
internal/runner      claim, estado por tarefa e pool de workers
internal/pipeline    máquina de estados, gates, artefatos, budget
internal/worktree    git worktree por run
internal/state       deduplicação/lock local
internal/telemetry   noop/recorder/langfuse
prompts              templates dos estágios (go:embed)
infra/langfuse       compose vendorizado + scripts de ambiente
docs/adr             decisões de arquitetura
```

## CI e qualidade

- `ci.yml`: build, `go vet`, `go test -race`, gofmt, golangci-lint e smoke test em Ubuntu (Go 1.26 e stable) e macOS; job `integration` roda `make verify`.
- `security.yml`: gitleaks no histórico, `govulncheck` e dependency review em pull requests.
- Dependabot semanal para módulos Go e GitHub Actions.

O smoke test usa o engine `fake`: valida o pipeline inteiro (intake, validadores e entrega) sem LLM, sem rede e sem custo. O `make verify` roda o eval smoke e usa um engine `exec` lento e dois pools concorrentes para provar exactly-once, isolamento de artefatos, falha independente, cancelamento, `needs_input` → edição → reprocessamento, pasta `doing`, daemon, pausa global, `report` em todos os formatos, `clean` e release.

## Licença

Apache License 2.0. Veja [LICENSE](LICENSE).

Contribuições seguem o modelo inbound = outbound sob a mesma licença; veja [CONTRIBUTING.md](CONTRIBUTING.md).

## Limitações atuais

- Fontes `folder`, `github`, `linear`, `jira` e `trello`; MCP opcional para agentes.
- Webhooks implementados para GitHub; Linear/Jira/Trello ficam para as próximas fases. OAuth do MCP também.
- Evals cobrem pipeline + verify + judge opcional + similaridade de referência; execução paralela de casos ainda não.
- `tasks/` é local ao clone; daemon e conectores remotos (GitHub/Linear/Jira/Trello) cobrem o uso compartilhado.
- `resume` retoma o `review` do passo ou da parte; os demais estágios recomeçam, inclusive loops parciais de teste.
- Resposta inline de `needs_input` e refinamento de gates existem via MCP/coordenador; ainda não há comandos CLI dedicados.
- Review externo exige codebase GitHub (não apenas a source da tarefa) e ocupa o worker enquanto aguarda aprovação; `consume|require` com codebase `local`/`unsupported` é erro de configuração.
- Runs antigas com PR aberto precisam de `aiw merge` ou reconciliação; o guard só age nas coletas novas.
- Auto-merge valida CI pelo aiw porque o repo de exemplo não tem branch protection; não usa `--admin`.
- Existe prioridade por operação de controle (`aiw_resume` com `priority` ou
  `aiw_operation_priority`), mas não prioridade por issue/run/config; sem
  preempção de `running` e sem política de justiça/starvation. Notificações
  proativas ainda não estão expostas ao coordenador; dependências são
  same-source. Sincronização automática de base é limitada a estágios
  pré-implementação com worktree limpo.
- Pausa vale na próxima chamada de engine; não há checkpoint dentro de uma chamada. Retomada de paused/canceladas é explícita (`aiw resume <id>` ou `aiw resume --all`); runs `manual` em `awaiting_review`/`waiting_ci`/`ready_to_merge`/`needs_decision` e `delegated` em `awaiting_review`/`auto_merge_enabled` (com aliases legados `pr_review`/`manual_review` de PR normalizados) também têm a passagem periódica do daemon, runs `paused` com PR conhecido (fora desses estados em `manual`/`delegated`, ou em `auto`) são reconciliadas automaticamente quando o PR já está `MERGED` (sem `aiw_resume`, engine ou merge), e `resume` continua sendo o caminho explícito/pesado com sync de base.
- Daemon processa uma máquina/clone por vez; claim entre máquinas depende de `doing`/fonte compartilhada ou conector remoto.
- Worktrees/branches locais podem ser removidos automaticamente após entrega merged com `cleanup.enabled: true` (ADR 055); sem isso, use `aiw clean`. Branches remotas/PRs não são apagadas.
- O coordenador requer OpenCode; o `resume` assíncrono exige daemon ativo. Sem daemon, ele ainda consulta estado e executa ações síncronas; pode iniciar via `aiw_daemon_start` depois de confirmação. O daemon sempre usa a raiz/config do repositório principal; uma sessão aberta em worktree AIW é redirecionada para o repo principal.
