# ADR 064 — Decisão por item de review externo e emenda de spec/plano

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADR 030 (ingestão de review externo) e ADR 045 (preview validado de config)

## Contexto

Quando o corretor externo devolve `DECISION: CONFLICT` ou `NEEDS_CLARIFICATION`, a
run pausa em `deliver` e os itens ficam em `run.external_review.pending_decision`.
Não havia fluxo humano para aceitar, rejeitar ou adiar item por item e emendar
apenas `spec.md`/`plan.md` sem abrir nova run ou refazer `intake`, `requirements`,
`architect`, `implement`, `test` e `review`. O `refine` é bloqueado quando os
estágios downstream já foram concluídos, e `resume` reenvia o mesmo pedido com a
mesma spec. Correções já feitas no worktree na rodada do conflito ficam sem
commit e precisam ser preservadas.

## Decisão

1. **Decisão por item via CLI/MCP.** Novos comandos `aiw review-decision-preview`
   e `aiw review-decision` e tools `aiw_review_decision_preview` (read-only) e
   `aiw_review_decision` (escrita) registram decisões por item (`ACCEPT`,
   `REJECT`, `DEFER`) com justificativa obrigatória e `decided_by` (informado ou
   `cli`/`coordinator`). `decided_at` é o instante UTC do apply. O lote não aceita
   item repetido, item fora de `pending_decision` ou item já decidido. `refine`
   não é estendido. Comentário/resposta no PR nunca é decisão humana.
2. **Preview persistido, uso único e isolado.** O preview lê o review vivo do
   host, resolve todos os itens de `pending_decision` sem mutar o estado, calcula
   o fingerprint `ff-<sha256>` de todo `Feedback` e `Threads`, e persiste em
   `<runs_dir>/<run_id>/previews/review-decision/<preview_id>.json` (TTL de 30min,
   lock `.apply.lock` com `O_EXCL`). Quando há `ACCEPT`, o modelo roda em diretório
   temporário fora do worktree, recebe apenas cópias de intake/spec/plano e o bloco
   `HumanDecisions`, devolve JSON estrito com `scope` (`OK`|`SCOPE_CHANGE`),
   motivo e conteúdo completo proposto de `spec.md`/`plan.md`; os diffs são
   calculados localmente. O preview não escreve `run.json`, `events.jsonl`,
   worktree nem `.aiw-run`. O `preview_id` (`rd-<16 hex>`) é o hash canônico do
   payload (conteúdo/diff/escopo/fingerprint/estado). O apply nunca chama o
   modelo e grava exatamente os bytes salvos no preview.
3. **Estado aditivo e sem snapshot separado.** `ExternalReviewState` ganha
   `decisions`, `amendments` e `decision_resume` (`omitempty`). Não existe
   `external-review-pending.json`; o snapshot do feedback fica em
   `decisions[].feedback` antes de o item sair de `pending_decision`.
4. **Emenda cirúrgica e histórico.** Itens `ACCEPT` geram emenda atômica de
   `spec.md`/`plan.md` via temporários e rename, com histórico em
   `<runs_dir>/<run_id>/amendments/<amendment_id>/` (`amd-<16 hex>`). Falha em
   qualquer etapa restaura os arquivos byte a byte, remove histórico temporário/
   publicado e não deixa decisão/emenda/retomada parcial em `run.json`; o preview é
   mantido para retry idempotente e eventos `external_review.amendment_refused`/
   `external_review.amendment_rollback` são registrados. `SCOPE_CHANGE` é sempre
   recusado no apply com sugestão de abrir nova run, sem alterar artefatos,
   decisões ou `pending_decision`.
5. **Retomada condicional.** Somente com ao menos um `ACCEPT` o apply cria
   `decision_resume` (`phase=pending_correction`, `amendment_id`,
   `accepted_item_ids`, `baseline_head`) e a mesma run retoma no corretor externo
   real (`prompts/external-correct.md`, role `correct`, billing `deliver`), sem
   reexecutar estágios `done`, sem incrementar `ExternalReview.Rounds` e
   consumindo `max_fix_rounds: false`. O prompt recebe a spec emendada, o feedback
   dos `ACCEPT` vindo de `decisions[].feedback` e `HumanDecisions` para todos os
   itens do lote; `REJECT`/`DEFER` são apenas contexto e não recebem nova
   resposta. `REJECT`/`DEFER` publicam a justificativa conforme
   `delivery.external_reply` e saem de `pending_decision` no apply. Itens sem
   decisão permanecem pendentes e bloqueiam entrega/auto-merge.
6. **Máquina de estados dos vereditos.** A retomada aceita apenas `FIXED` com
   `ITEM_REPLY FIXED` para todos os `ACCEPT`. `FIXED` com assunto inválido aplica
   o retry único e bloqueia em `correction_blocked` (`commit_invalid`); `FIXED`
   incompleto bloqueia (`incomplete_item_replies`); `CONFLICT`,
   `NEEDS_CLARIFICATION`, veredito inválido/ausente e `NO_ACTION` bloqueiam em
   `correction_blocked` com artefato próprio e evento
   `external_review.decision_correction_blocked`. Nesses bloqueios os `ACCEPT`
   continuam `accepted_pending_correction` e não voltam para `pending_decision`.
   Um `aiw resume` explícito executa uma nova rodada de correção sem reaplicar a
   emenda e sem consumir `max_fix_rounds`; a passagem periódica não reexecuta.
7. **Validação proporcional antes do push.** Com `FIXED` completo, rodam os
   testes (com retry existente, sem consumir `max_fix_rounds`) e uma revisão
   proporcional (`prompts/proportional-review.md`) sobre o diff
   `baseline_head → worktree` (inclui não commitados/untracked) contra a spec/
   plano emendados, sem o diff completo do PR. Só com testes verdes e
   `DECISION: APPROVED` ocorrem commit, push, respostas `ACCEPT` com
   `Corrigido em <sha>`, `Processed`, status `fixed`/`fixed_sha` e limpeza de
   `decision_resume`. Falha/bloqueador vai para `proportional_blocked` com
   tentativa, artefato e evento; `aiw resume` explícito concede exatamente uma
   nova tentativa de validação sem chamar o corretor nem consumo de rodadas.
8. **Bloqueio de novas decisões e recuperação.** Enquanto `decision_resume`
   estiver ativo (`pending_correction`, `validating`, `proportional_blocked`,
   `correction_blocked`), qualquer preview/apply de review-decision é recusado
   citando `amendment_id`/fase; itens restantes só são decididos após a limpeza.
   Recuperação após restart enfileira `resume` apenas para `pending_correction`/
   `validating` via `EnqueueIfIdle`; fases bloqueadas exigem `resume` explícito.
   Cancelamento limpa `decision_resume`. O worktree (inclusive alterações não
   commitadas) é preservado: `Resume` não força `SyncBase` com retomada ativa e o
   fluxo nunca faz reset/checkout/stash/clean.
9. **Observabilidade.** Eventos `external_review.*` (`decision_recorded`,
   `amendment_applied`, `amendment_refused`, `amendment_rollback`,
   `decision_correction`, `decision_correction_blocked`,
   `proportional_approved`, `proportional_blocked`, `proportional_resumed`,
   `decision_items_fixed`, `reply_failed`) vão para `events.jsonl`. `run_show`
   (MCP e CLI `aiw run-show`) e `situation` exibem `pending_decision`, decisões,
   emendas e `decision_resume` sem consultar o host ao vivo.

## Consequências

Positivas:

- A decisão humana fica explícita, auditável e por item, sem transformar
  comentário no PR em autorização para mudar spec/plano.
- A run retoma sem abrir nova run nem refazer estágios já concluídos, preservando
  correções e edições humanas no worktree.
- O preview é reproduzível, expira em 30 minutos, é de uso único e invalida por
  qualquer mudança de feedback, estado, hash ou adulteração do payload.
- A máquina de estados distingue correção bloqueada de validação proporcional
  bloqueada, com retomada manual controlada e idempotente.

Negativas e limites:

- O custo do preview de emenda não é somado ao `Usage`/telemetria da run: o
  `Usage` retornado pelo engine é gravado apenas no campo `usage` do preview
  persistido (`ReviewDecisionPreview`) e devolvido no retorno da operação; não
  entra em `run.Usage`, `run.json` nem em `events.jsonl`.
- O lock `.apply.lock` órfão exige remoção manual, como em `configedit`.
- `SCOPE_CHANGE` não é aplicado; o humano precisa abrir uma nova run.
- Enquanto há `decision_resume` ativo, itens restantes aguardam a conclusão do
  lote ativo para receber decisão.
