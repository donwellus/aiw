# ADR 068 — Orientação humana com saldo de rodadas por run

## Contexto

`delivery.max_fix_rounds` e `delivery.conflict_max_rounds` eram tetos vitalícios da run: `ExternalReviewState.Rounds` e `ConflictState.Attempts` só cresciam e, ao atingir o limite, a única saída era alterar o config global e reiniciar o daemon (afetando todas as runs). A orientação humana existente (`feedback/delivery.md`) só chegava ao corretor de CI (`ci-correct.md`), não aos corretores de review externo e conflito. Também não havia histórico auditável de orientações nem observabilidade de rodadas liberadas/usadas/custo desde a decisão, e o conflito usava `Attempts` tanto como limite quanto como número do artefato `conflict-round-N.md`.

A #196 já separou `AnalysisSeq` (numeração de artefatos de análise) de `Rounds` no review externo e introduziu o freio `NoProgress` e a triagem no limite. A #197 precisa estender essa base sem migrar runs antigas nem alterar o fluxo de CI.

## Decisão

1. Persistir orientações em `run.json`, em `RunState.Guidance.History`, como histórico append-only; a última entrada é a vigente e congela texto, número resolvido, origem (`informado`/`config`), ator/canal/timestamp, custo-base (`run.Usage.CostUSD`) e bases dos contadores acumulados por mecanismo (`ExternalReview.Rounds`, `Conflict.Attempts`) com saldo próprio para cada mecanismo.
2. Com orientação vigente, cada mecanismo compara `usadas = contador_atual - base` com `liberadas`; antes da primeira orientação valem os limites atuais de config. Nova orientação substitui o saldo anterior, grava novas bases iguais aos contadores atuais, reinicia a base de custo, limpa `NoProgress` e reabilita uma passagem dos itens retidos por limite/freio via flags (`ExternalReview.PendingRetry`, `Conflict.PendingDecision`), sem tocar em `Processed`. No review externo, `PendingRetry`/saldo reabilita somente itens retidos com motivo `limit`; itens com motivo `decision` (`CONFLICT`/`NEEDS_CLARIFICATION`) continuam exigindo `aiw_review_decision` e itens resolvidos/desatualizados no PR seguem a regra de poda do ADR 030 (#262) — o `guide` normaliza os motivos efetivos antes de zerar o freio e nunca apaga `PendingDecision`.
3. Expor a liberação pela CLI (`aiw guide <run-id> <orientação> [--rounds N]`, retomada síncrona como `aiw resume`) e pelo MCP (`guide`/`aiw_guide`, `confirm=true`, persistência dentro do `prepare` de `EnqueueIfIdle(ActionResume, ...)`). Config nova `delivery.guided_rounds` com default 1, `0` normalizado para 1 e negativo inválido.
4. Injetar `prompts.Data.Guidance` somente em `external-correct` e `conflict-correct`, antes do feedback/arquivos de conflito, com precedência normativa e proibição explícita de alterar intake/spec/plano. O fluxo de CI e `feedback/delivery.md` permanecem inalterados.
5. Separar no conflito o contador de limite (`Attempts`) do contador sequencial de artefatos (`ConflictState.RoundSeq`), com fallback legado `max(Attempts, maior sufixo de conflict-round-N.md) + 1`; preservar `ExternalReview.AnalysisSeq`.
6. Expor resumo derivado (`GuidanceSummary`: liberadas, usadas, restantes, custo desde a última orientação e itens pendentes por mecanismo) em pausa, `run_show` e `situation`, além do evento `guidance.recorded` com os dados da orientação.

## Alternativas consideradas

- **Reutilizar `feedback/delivery.md` para orientações:** perderia o histórico append-only (o arquivo é sobrescrito), misturaria os fluxos de CI e review/conflito e não carregaria bases/custo por orientação.
- **Aumentar `max_fix_rounds`/`conflict_max_rounds` globalmente:** mudaria todas as runs, exigiria restart do daemon e não satisfaria o saldo por run congelado.
- **Migrar/zerar contadores acumulados na orientação:** quebraria a leitura de runs antigas e a auditabilidade; bases por entrada permitem operar sem migração.
- **Apagar `PendingDecision`/`NoProgress` no apply sem flags:** apagar `PendingDecision` perderia threads reconstituídas por `Held` e marcaria indevidamente a elegibilidade; limpar `NoProgress` e controlar a reabilitação com flags preserva `Processed` e o bloqueio da passagem periódica.
- **Gate de `CONFLICT` de conflito sempre ativo:** bloquearia retries legados antes da primeira orientação; aplicar o gate apenas com orientação vigente mantém compatibilidade.
- **Injetar orientação em todos os prompts (`promptData` global):** vazaria texto para intake/requirements/architect/spec/plan/validadores e CI; preencher apenas nos dois corretores é mais seguro.

## Consequências

- **Positivas:** runs pausadas no limite voltam a avançar sem alterar config nem reiniciar daemon; saldo e texto ficam congelados por run e sobrevivem a restart; histórico e evento auditam quem orientou, quando, com qual número/origem e custo-base; prompts priorizam a orientação humana; contadores de artefato não se sobrescrevem; fluxo de CI permanece estável.
- **Negativas / custos:** mais campos em `run.json` e novas regras de estado a manter (bases por mecanismo, flags de reabilitação, `RoundSeq`); a interface cresce em CLI/MCP/config/templates/docs e exige atualização de testes canônicos e versões de coordinator; o gate de pendência de conflito tem que distinguir mudança de head/base para não prender retries legítimos; não há autenticação forte de ator (apenas usuário local/fallback e canal).
- **Compatibilidade:** runs antigas sem nenhum campo novo carregam sem migração, mantêm os limites de config e, na primeira orientação, usam o contador atual como base (mesmo acima do limite). Runs com `analysis_seq` da #196 continuam válidas.
- **Atualização #262:** a orientação destrava apenas itens `limit` (limite de rodadas/freio `no_progress`); itens `decision` (`CONFLICT`/`NEEDS_CLARIFICATION`) só saem por `aiw_review_decision` ou por resolução no PR (leitura completa), e pendências mistas continuam bloqueadas citando só os itens de decisão. A resposta de `aiw guide`/`aiw_guide` traz `warning`/`review_decision_required` quando a orientação não basta, e as guardas de passagem periódica/`resume`/auto-merge/`base_update` usam a mesma regra do ADR 030 (#262).
