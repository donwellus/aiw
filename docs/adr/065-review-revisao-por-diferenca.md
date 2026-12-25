# ADR 065 — Re-revisão restrita à diferença desde a última revisão

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADR 062 (`062-review-retomada-checkpoints.md`)

## Contexto

O estágio `review` sempre enviava ao revisor o diff completo contra
`run.BaseCommit`, e `snapshotDiff` regravava `diff.patch` após cada correção.
Os checkpoints do ADR 062 preservavam partes apenas na mesma rodada: na rodada
seguinte, arquivos não tocados pela correção voltavam ao engine e o revisor
dependia do relato do corretor (`correction-round-<n>.md`) para saber o que
mudou. Bloqueios anteriores em arquivos não tocados corriam o risco de
desaparecer sem conferência.

Restrições: não criar commit nem alterar HEAD, branch, índice real ou conteúdo
do worktree ao capturar o estado; manter `diff.patch` completo disponível;
manter compatibilidade com runs antigas e prompts customizados; preservar o ADR
062 de forma aditiva; manter `go test -race ./...` e `go vet ./...` verdes.

## Decisão

1. **Estado revisado persistido por rodada concluída**:
   `.aiw-run/review-state.json` (espelhado para o diretório da run), escrito
   atomicamente, com `version`, `round`, `tree` (árvore git do worktree),
   `base_commit`, hashes sha256 de `spec.md` e `plan.md` (sentinela
   determinística para ausência) e `reviewed_files` ordenados. O estado só é
   substituído quando `runReview` conclui com sucesso; interrupção no meio da
   revisão mantém a referência anterior. Arquivo ausente, ilegível, corrompido,
   versão desconhecida ou árvore inexistente é ausência de estado confiável
   (revisão completa, nunca falha da revisão).

2. **Captura e diff sem tocar ao git**: novos métodos de worktree
   `ContentTree` (reusa `ignoredPaths`/`withContentIndex` com índice
   temporário, excluindo `.aiw-run/` e caminhos ignorados), `DiffTrees` (`git
   diff --no-color --no-ext-diff --no-renames <fromTree> <toTree>`, entre
   árvores, incluindo criação/modificação/remoção) e `HasTree` (`git cat-file
   -e <tree>^{tree}`). Nenhum deles altera HEAD, branch, índice real ou
   arquivos da worktree.

3. **Decisão de modo e fallback auditável**: a revisão usa a diferença **se e
   somente se** existir estado íntegro da rodada `n-1`, o `BaseCommit` atual for
   igual ao registrado e os hashes atuais de `spec.md`/`plan.md` forem iguais
   aos registrados, sem invalidação por `refine`. Caso contrário é completa, com
   motivos determinísticos e ordenados: `sem_estado_anterior`, `estado_invalido`,
   `refine`, `base_alterada`, `spec_alterada`, `plano_alterado` (todos os
   aplicáveis são registrados). Em cada entrada de `runReview` emite-se o evento
   `review.mode` em `events.jsonl` com `round`, `mode`
   (`completa`/`diferenca`), `reasons`, `current_tree` e, quando há estado
   anterior válido, `previous_round`/`previous_tree`. A rodada 0 emite
   `mode: completa` com `reasons: ["sem_estado_anterior"]`.

4. **Diferença real recalculada na retomada**: no modo diferença,
   `runReview` gera `DiffTrees(state.Tree, currentTree)` no momento da revisão e
   grava `.aiw-run/review-diff.patch` (espelhado). Edições manuais feitas na
   worktree com a run pausada, inclusive na mesma rodada, entram na diferença.
   O diff completo contra `BaseCommit` continua em `.aiw-run/diff.patch`.
   Diferença vazia sem bloqueios anteriores não chama o engine e resulta em
   `APROVADO` com cobertura "anterior".

5. **Bloqueios anteriores e arquivos de apoio**: bloqueios da rodada anterior são
   extraídos de `review-round-<n-1>.md` (com fallback no espelho) e sempre
   fornecidos ao revisor. Bloqueio cujo arquivo está na diferença fica coberto
   pela parte correspondente; bloqueio em arquivo não tocado ou sem localização
   reconhecível gera chamada dedicada `verificacao` (ou entra na chamada única
   quando a diferença cabe inline) e, se não resolvido, continua produzindo
   `BLOCKING` e contando para `max_review_rounds`. Arquivos de apoio são a união
   ordenada de caminhos citados em bloqueios anteriores e `reviewed_files` da
   rodada anterior, menos os arquivos da diferença; não entram na diferença nem
   nas partes.

6. **Prompts e campos de `prompts.Data`**: novos campos `ReviewDiffPath`,
   `ReviewDiffIndex`, `PreviousReviewPath`, `ReviewSupportFiles`,
   `ReviewPreviousBlockers` e `ReviewMode` (`completa`, `diferenca`,
   `verificacao`), documentados em `prompts/readme.go` e
   `docs/prompts/README.md`. No modo diferença, `Diff` recebe a diferença quando
   cabe no limite; `DiffPath` e `DiffIndex` continuam apontando o diff completo
   para consulta. Prompts customizados que não usem os campos novos continuam
   válidos com dado zero e `missingkey=zero`.

7. **Revisão por partes e cobertura**: no modo diferença, a divisão em partes
   considera somente arquivos da diferença; a tabela de cobertura distingue
   arquivo revisado nesta rodada (número da parte) de arquivo revisado
   anteriormente (`anterior`), com linhas determinísticas (partes primeiro,
   depois "anterior" em ordem lexicográfica). Em revisão completa todos os
   arquivos continuam numerados.

8. **Checkpoints v2 e retomada**: o digest das partes passa a incluir o modo e a
   árvore de referência além de rodada, arquivos ordenados e trecho cru do diff,
   com versão 2 (entradas antigas são cache miss). Interrupção no meio da
   re-revisão reaproveita partes concluídas sem chamar o engine; edição manual
   ou mudança de diff invalida apenas as partes cujo trecho cru mudou.

9. **`refine`**: `PrepareRefine` remove `review-state.json` nas duas cópias
   (worktree `.aiw-run/` e diretório da run) junto com checkpoints e
   `ReviewProgress`, e grava atomicamente `review-state-invalidated.json`
   (`{"reason":"refine"}`) nas duas cópias. `PreviewRefine` lista estado e
   marcador quando existem, sem mutar nada. A próxima revisão cai em completa
   com motivo `refine`; o marcador é removido após persistir o estado novo.

## Consequências

Positivas:

- Re-revisões focam na mudança real desde o último estado revisado, reduzindo
  custo e ruído e impedindo que o relato do corretor dirija o que é revisado.
- Bloqueios anteriores nunca desaparecem sem conferência; arquivos não tocados
  aparecem como apoio e cobertura "anterior", fora das partes.
- Fallbacks explícitos e auditáveis no evento `review.mode`; runs antigas e
  prompts customizados continuam compatíveis; estado/diff não alteram git.
- Retomada no meio da re-revisão reaproveita partes concluídas com saída final
  determinística.

Negativas / trade-offs:

- Árvores git órfãs podem ser removidas por GC; `HasTree` as trata como estado
  inválido e cai em revisão completa, nunca em falha.
- Em revisão por partes, bloqueio anterior em arquivo não tocado adiciona uma
  chamada dedicada de `verificacao`.
- `review-state.json`, `review-diff.patch` e o marcador ampliam os artefatos
  gerenciados por `refine`/preview em `.aiw-run/` e no espelho da run.
- O `snapshotDiff` legado continua usando `git add -A -N` no índice real; a
  garantia de não alterar git nesta decisão vale para captura/persistência de
  estado e geração da diferença (`ContentTree`/`DiffTrees`/`HasTree`).

## Fora de escopo

Progresso de revisão no status da run (#190), revisão externa de PR, execução
paralela de partes, mudança do limite de bytes/regra de divisão e opção
configurável para forçar uma última revisão completa.
