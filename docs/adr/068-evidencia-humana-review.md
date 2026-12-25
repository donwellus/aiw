# ADR 068 — Evidência humana para bloqueio que o corretor não resolve

- Status: aceito
- Data: 2026-12-25
- Relacionado: ADR 028 (review/correção/merge) e ADR 062 (retomada do review e
  checkpoints por parte)

## Contexto

O `reviewLoop` lia apenas `parseBlocking` da saída do revisor. O corretor já
respondia por bloqueio com `FIXED`, `DISPUTED` ou `NEEDS_CLARIFICATION`, mas o
pipeline não interpretava esses desfechos: um bloqueio que dependia de ação
humana (permissão, serviço externo, credencial) voltava igual até o limite de
`max_review_rounds`, quando a run pausava com a mensagem de limite. Além disso,
retomar o estágio `review` reaproveitava checkpoints apenas por
`(round, arquivos, hash do diff)`; evidência nova não mudava o diff e todas as
partes eram reutilizadas sem chamar o revisor.

## Decisão

1. **Desfecho do corretor interpretado por bloqueio**. O prompt `correct`
   pede linhas determinísticas `- <OUTCOME> [B<n>]: <resposta>` com
   `COMANDO:`/`COMANDO SUGERIDO:`/`SUGGESTED_COMMAND:` opcional (sugestão
   textual para o humano, nunca executada pelo aiw). O parser é tolerante a
   bullets, ênfase/código, caixa mista e respostas antigas sem `[Bn]`, e associa
   o desfecho por referência explícita, texto normalizado ou localização única.
   Associação ausente/ambígua mantém o comportamento legado (bloqueio
   corrigível), sem falhar a run.

2. **Pendência humana persistida**. `RunState` ganha `review_pending`
   opcional (`ReviewPendingState`) com bloqueios de ID estável (`b1`, `b2`, ...),
   texto original, `missing`, `suggested_command`, `parts`, `from_round` e
   `status` (`pending`, `evidence_recorded`, `evidence_insufficient`), além de
   evidências (`id`, `blocker_ids`, autor, data/hora UTC, hash do diff, conteúdo
   inline, origem/`bytes` e `applied`). `run.json` legado continua carregando.
   A revisão é a única fonte de remoção de bloqueios: evidência não remove nem
   aprova nada.

3. **Pausa por pendência humana**. O pipeline continua corrigindo bloqueios
   corrigíveis mesmo com pendências humanas misturadas. Quando só restam
   pendências humanas, a run pausa com status `paused` (não `needs_input`),
   `ErrPaused`, sem incrementar `round` e sem chamar o corretor; a mensagem,
   `review-blockers.md`, `run_show` e `situation` mostram o que falta, o comando
   sugerido e como registrar (`aiw evidence <run-id> --blocker <id> ...`).
   `resume` sem evidência nova não chama o engine.

4. **Registro de evidência auditável**. Novo comando `aiw evidence <run-id>`
   e tool MCP `aiw_evidence` (`evidence` no catálogo do servidor) gravam
   conteúdo inline em `run.json` somente para run pausada com pendência humana.
   Exigem exatamente uma fonte (`--text`/`--file`), autor (default do usuário
   do SO na CLI; obrigatório e com `confirm=true` no MCP), limite duro de
   64 KiB e hash do diff atual calculado pelo mesmo algoritmo da revisão. O
   registro emite `review.evidence.recorded`, não retoma a run, não executa o
   comando sugerido, não altera `allowed_tools` e não lê comentários de
   issue/PR.

5. **Retomada cirúrgica e checkpoints sensíveis à evidência**. A chave lógica
   do checkpoint passa a incluir `evidenceDigest` (sha256 canônico das
   evidências aplicáveis à parte: IDs, bloqueios, hash do conteúdo, data/hora,
   `DiffHash` e estado de vencimento) — vazio sem evidência, mantendo entradas
   legadas válidas. A evidência entra no prompt como bloco delimitado de **dado
   não confiável**, truncada em 16 KiB por item e 32 KiB no total, com aviso do
   revisor (soberano para manter o bloqueio) e aviso explícito quando o
   `DiffHash` registrado difere do diff atual. Só as partes afetadas são
   re-revisadas; as demais reutilizam checkpoint sem chamar o engine. Eventos:
   `review.pending_human`, `review.evidence.resumed` e
   `review.evidence.recorded`, preservando `review.blocking`,
   `review.part.reused` e `correction.done`.

6. **Rodadas pós-evidência**. A revisão disparada por evidência (`PostEvidence`
   persistido em `review_progress`) não consome `max_review_rounds` e pode
   aprovar seguindo para `deliver`. Se apontar bloqueio corrigível, ainda
   permite ao menos uma rodada de correção (incrementando `round` como hoje);
   na revisão seguinte o limite normal volta a valer. Sem evidência, o limite,
   eventos e mensagem legados permanecem. `PrepareRefine` limpa também
   `review_pending` e os checkpoints.

## Consequências

- Bloqueios que dependem de ação humana ficam visíveis e acionáveis sem
  consumir rodadas de correção nem repetir o engine.
- O conteúdo da evidência é tratado como dado (não instrução), limitado e
  auditável; nenhum bloqueio é dispensado sem passar pelo revisor e nenhum
  comando sugerido é executado pelo aiw.
- `run.json` cresce com o conteúdo inline das evidências (limite duro de
  64 KiB por registro), trade-off aceito para sobreviver a restart e manter
  `run_show`/`situation` imediatos.
- A mudança é retrocompatível com runs e checkpoints legados (campos
  `omitempty`, `evidence` vazio e flags booleanas opcionais).
