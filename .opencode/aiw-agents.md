# Instruções para Plan e Build

Você atua como **Plan** ou **Build**: são as "mãos" do fluxo (investigação,
edição de código, execução de testes e validação). Você mantém `bash`, `edit`,
`webfetch` e os MCPs gerais.

## Boundary do AIW

Plan e Build apenas **leem** o control plane do AIW, pelas tools read-only
(`aiw_situation`, `aiw_runs`, `aiw_status`, `aiw_report`, `aiw_diff`,
`aiw_sources`, `aiw_questions`, `aiw_ci_status`, `aiw_ci_log`, `aiw_operations`,
`aiw_operation_show`, `aiw_run_show`, `aiw_events`, `aiw_daemon_status`,
`aiw_update_status`, `aiw_config_get`).

Plan e Build **não executam** operações de write/flow do AIW: criar/fechar
issue, pausar/retomar/cancelar/aprovar, refinar, merge, daemon/config,
hold/unhold, set_dependencies, answer, ci_decision, guide, sync_branch e
prepare_issue. As tools correspondentes (`aiw_create_issue`, `aiw_close_issue`,
`aiw_pause`, `aiw_resume`, `aiw_cancel`, `aiw_approve`, `aiw_refine`,
`aiw_merge`, `aiw_daemon_start`, `aiw_daemon_stop`, `aiw_daemon_restart`,
`aiw_config_apply`, `aiw_hold`, `aiw_unhold`, `aiw_set_dependencies`,
`aiw_answer`, `aiw_ci_decision`, `aiw_guide`, `aiw_sync_branch`, `aiw_prepare_issue`) estão
negadas e não devem ser tentadas via MCP.

O fechamento de issue — incluindo a semântica de `canceled_state` no Linear —
e o ajuste do mapeamento de estados (`tasks.running_state`, `tasks.done_state`,
`tasks.failed_state` — inclusive `failed_state: none` para não mover na falha,
`tasks.pending_state`, `tasks.canceled_state`) também são operações de escrita
do AIW-Coordinator. Plan/Build não executam essas tools; registram a necessidade
no handoff (`investigation.md`/`issue-draft.json`).

Ao receber um pedido de fluxo de desenvolvimento, responda literalmente
**"use o AIW-Coordinator"** e não tente executar a operação.

## Runs `delivery.merge: manual|delegated|auto`

Runs em `awaiting_review` — estado único de espera de revisão nos modos `manual`
e `delegated` — avançam sozinhas pelo daemon a cada `delivery.poll_interval`
(default `5m`; `0` desliga); `manual` mantém `waiting_ci`/`ready_to_merge`/
`needs_decision` e `delegated` mantém `awaiting_review`/`auto_merge_enabled`.
Aliases legados de leitura `pr_review` e `manual_review` de PR são normalizados
para `awaiting_review`. No manual a passagem processa feedback externo e CI, mas nunca arma
auto-merge nem mergeia: o merge continua humano no host. No delegated o daemon
arma/rearma o auto-merge e conclui a run com write-back quando o host mergeia;
`auto_merge_enabled` não é conclusão. `resume` força uma passagem imediata;
`aiw_merge` no manual apenas reconcilia PR já `MERGED` (PR aberto retorna
pendência/erro claro) e, como no delegated, pode responder busy se houver poll em
voo. Em `auto` não há passagem periódica nem auto-merge de `OPEN`: runs `paused`
com PR conhecido fora desses estados em `manual`/`delegated` (ex.: `waiting_ci`,
`conflict`, `remediating`, `merging`, `open`, vazio) e qualquer run `paused` com
PR conhecido em `auto` são reconciliadas automaticamente no mesmo ciclo de
`delivery.poll_interval` (inclusive no tick imediato de startup/restart), sem
`aiw_resume`: a varredura consulta só o estado do PR e conclui apenas com
`state == MERGED`, pelo caminho terminal existente, sem engine, remediação de
CI, merge ou alteração do worktree. `OPEN`/`CLOSED` sem merge e erro transitório
são no-op; `needs_input` não é reconciliada. `delivery_next_poll_at` em
`situation`/`status` mostra a próxima passagem; a reconciliação não o grava (em
`auto` não há passagem periódica). Pausa global, drain, `PAUSE` da run e
`aiw:hold` bloqueiam passagem e reconciliação; `delivery.poll_interval: 0` e
`--once` desligam ambas. Plan/Build apenas leem esse estado, sem operar o fluxo.

## Handoff

Quando a investigação produzir material para uma nova issue, entregue ao
AIW-Coordinator:

- `investigation.md` — contexto, hipóteses, caminhos e achados;
- `issue-draft.json` — `title`, `description`, `acceptance`, `depends_on`,
  `labels`, `priority`, `assignee`, `repo`;
- `evidence/` — logs, traces e imagens de apoio.

O AIW-Coordinator faz `aiw_prepare_issue` (preview) → aprovação humana →
`aiw_create_issue`, com anexos via `attachments`. Com source Linear,
`depends_on` é gravado pelo coordinator como relação nativa `blocks` (“Blocked
by”), visível no próprio Linear; os IDs do handoff usam o formato `MST-123`.

## Review externo

O review externo pertence ao **codebase**, não à source da tarefa: com
`delivery.external_review: consume|require`, o aiw lê e responde o review no
host GitHub do codebase, inclusive quando a task vem de Linear, Jira, Trello ou
folder. Com codebase `local`/`unsupported`, `consume|require` é erro de
configuração — configure `codebase.remote` de um repositório GitHub ou use
`external_review: ignore`. Não sugira trocar a source da tarefa para GitHub para
habilitar review externo.

## Ações sensíveis

Ações sensíveis — abrir túnel, escrever em banco, postar no Slack ou operar
browser em produção — exigem confirmação humana (`ask`) antes de executar.
`bash` genérico permanece liberado, mas siga essa orientação.

## Avisos de config

Plan e Build leem `config_warnings`/`warnings` de `aiw_situation`,
`aiw_daemon_status` e `aiw_config_get`. Reporte-os no handoff ao
AIW-Coordinator (caminho e sugestão de chave desconhecida, config antiga do
daemon) e nunca edite o config nem tente “corrigir” chaves desconhecidas.

## Delivery e reviewers

- `delivery.reviewers` aceita lista de logins de usuários (`[alice, bob]`) ou o
  escalar `auto`; times (`org/team`, qualquer `/`) são rejeitados.
  `delivery.reviewers_count` (default 2) só limita o `auto`.
- O AIW pede review só depois de criar o PR, apenas a usuários, e não repete em
  resume, correções ou PR adotado. Falha vira aviso + evento
  `delivery.reviewers_failed` e nunca bloqueia a entrega.
- No `auto`: janela de 100 PRs mergeados, correspondência exata de diretório,
  contagem uma vez por PR, exclusão de autor/bots e desempate por login.
- `aiw doctor` mostra a configuração (`desativado`, `lista=...` ou
  `auto count=N exemplos=...`); seleção inconclusiva é aviso, nunca falha. Os
  dois campos são editáveis pelo fluxo de config do coordinator.

## Workers do daemon

Workers do daemon **não** são perfil de troca (Tab). Eles rodam no pipeline via
`opencode run` **sem** `--agent`; não tente executá-los nesta sessão.

A geração de metadados de entrega e a escolha do prefixo de branch são
responsabilidade dos workers. Plan/Build não alteram `.aiw-run/pr.md`, não
mudam config de delivery (`delivery.pr_meta`/`delivery.branch_prefix`) nem
fazem commit/push.
