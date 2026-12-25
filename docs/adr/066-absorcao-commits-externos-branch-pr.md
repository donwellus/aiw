# 066 — Absorção de commits externos na branch do PR (mecânica de sync e histórico)

- Status: aceita
- Data: 2026-12-24
- Issue: #200 (fatia A da #186)

## Contexto

Commits enviados diretamente para a branch de uma run com PR aberto (push
externo, humano ou de outro agente) não estavam sendo trazidos para o worktree.
O `reconcileHead` apenas registrava o novo head em `CIFix.LastHead` como externo,
o worktree continuava no commit antigo e o `ensureBaseInBranch` podia tentar
`gh pr update-branch`/esperar CI mesmo quando o PR já continha a base. Correções,
commits e pushes seguintes podiam partir de código desatualizado e sobrescrever o
commit externo.

## Decisão

### Ordem, gatilhos e ponto único

`absorbExternalHead` centraliza a absorção e é chamado em todas as entradas que
podem alterar ou publicar a branch de uma run com PR (`Resume`/`runPipeline`
antes do sync de base e do `execute`, `deliver` antes de `snapshotDiff`/
metadados/commit e novamente após um commit local em worktree sujo,
`prReviewPass`, `awaitAndMergePR`, `PollDelivery` e `MergePR` nos três modos).
A ordem por entrada é: (1) absorver o remoto; (2) rerun único de testes
invalidados; (3) publicar por push normal o head absorvido ainda não publicado;
(4) seguir com sync de base, correção, commit, push, conflito, CI, auto-merge ou
merge. Runs sem PR ou fora de `delivery.mode: pr` não são afetadas.

### Classificação e absorção

Após `fetch` restrito (`+refs/heads/<branch>:refs/remotes/<remote>/<branch>`),
o helper compara `HEAD` local com o head remoto por ancestralidade (`igual`,
`local à frente`, `remoto à frente`, `divergente`). Em `igual`/`local à frente`
não há mudança de worktree/HEAD nem eventos `external.sync.*` de absorção; a
transição para `up_to_date` nunca sobrescreve estado `failed`/`paused`/
`deferred` com testes invalidados ou publicação pendente.

- **Remoto à frente**: fast-forward (`merge --ff-only`), sem commit de merge e
  sem chamar engine/modelo.
- **Divergente**: descarta apenas o merge automático da base criado pelo aiw
  quando o predicado exato com trailer `AIW-Base-Merge: base=<sha>` é verdadeiro
  (merge de dois pais, trailer único cujo SHA é um dos pais, o outro pai
  ancestral do remoto e `git rev-list L ^R ^P_base` contendo só `M`). Não há
  fallback estrutural: merge antigo/sem trailer ou merge local legítimo gera
  merge normal `--no-ff`, preservando os dois históricos. `CommitBaseMerge` grava
  o trailer em `SyncBase` e na resolução de conflito da base; merges de PR e de
  absorção usam `CommitMerge` sem trailer.
- **Conflitos**: usam `resolveConflictWithEngine` em conflitos de texto e
  `delivery.conflict_max_rounds` (mínimo de uma rodada por absorção). Arquivos
  protegidos (`intake.md`, `spec.md`, `plan.md`) abortam com
  `AbortMergeAndReset` e pausam com `protected_conflict`; falha/limite pausa com
  `conflict_failed`, sem `MERGE_HEAD` residual.
- **Proibição de force**: absorção e publicação usam apenas `Push` normal (`git
  push -u <remote> <branch>`); não há `--force`, `--force-with-lease`, refspec
  `+` de push, rebase ou reescrita de histórico.

### Publicação do head absorvido e CI

`ExternalSync.NewHead` é sempre o novo HEAD local absorvido (`R` em
fast-forward/descarte, `M2` em merge divergente). `RemoteHead` permanece `R` até
o push normal de publicação confirmar `N`; só então `setPushedHead(N)` grava
`CIFix.LastHead=N`/`LastHeadSource="pushed"` e emite apenas `ci.head.pushed`.
`CIFix` usa `R/absorbed` após absorver; `reconcileHead` reconhece `absorbed` e
não reclassifica como externo um head contido no HEAD local.

Antes de `Ready`, `gh pr merge --auto` ou `gh pr merge` o fluxo exige publicação
pendente quitada e `status.HeadRefOid == N`; checks de `R` não são reaproveitados
para `N`. A condição "PR contém a base" (`prContainsBase`) é avaliada contra o
head remoto real do PR (`status.HeadRefOid`), nunca contra um HEAD local ainda
não publicado. Quando contida, `ensureBaseInBranch`/`applyResumePolicy`/
`githubCIProvider.Refresh` suprimem `gh pr update-branch`/espera e emitem
`ci.refresh.skipped` com `reason="base_already_in_branch"`.

### Limite de heads mutáveis

Cada invocação mantém o conjunto de heads remotos distintos vistos (`seen`) com
limite de 5. Um sexto head pausa com `external_sync.status="paused"`,
`strategy="none"`, `reason_code="head_changed_limit"`, `attempts=6` e evento
`external.sync.paused`. Push rejeitado por remoto à frente refaz a
comparação/absorção na mesma passagem sem forçar.

### Pós-absorção: estado, diff, base, testes e checkpoints

Após absorver: calcula `F = git diff --name-only old..new`, atualiza
`run.BaseCommit`/`wt.BaseCommit` quando a base atual cabe no novo head, chama
`snapshotDiff`, limpa `Delivery.ReviewDiffHash`/`ReviewMain` se o diff mudou,
remove `.aiw-run/test.log` e o espelho, marca o estágio `test` como `pending`,
marcar `TestsInvalidated=true`/`Files=F`, emite `tests.invalidated` e remove
checkpoints de review que intersectam `F` sem alterar `ReviewProgress` (evento
`review.checkpoints.invalidated`).

O rerun único de testes (`ensureFreshTestsAfterAbsorption`) roda em toda entrada
antes de qualquer push/Ready/auto-merge/merge quando `TestsInvalidated` é
verdadeiro. Falha mantém `test.log`, persiste `status="failed"`,
`reason_code="tests_failed"`, `reason` legível e `tests_invalidated=true`, emite
`external.sync.tests_failed` e retorna `ErrDeliveryPending`. Sucesso limpa o
motivo, restaura o status da absorção e permite a publicação pendente.

### Worktree sujo por caminho

Com worktree sujo (`Changed`) e remoto à frente/divergente, nenhum comando que
altere worktree, índice ou HEAD é executado: persiste `deferred`/
`dirty_worktree`, emite `external.sync.detected` (`strategy="none"`) e
`external.sync.deferred`. `deliver` commita as alterações locais e chama a
absorção de novo antes de push/merge; `Resume` fora de `deliver`, `PollDelivery`
(`checks_pending` mantendo elegibilidade) e `MergePR` retornam
`ErrDeliveryPending` com `dirty_worktree`, sem corrigir, remediar, dar push ou
mergear.

### Schema e eventos

`run.json` recebe `external_sync` (omitempty) com `status` (`up_to_date`,
`deferred`, `fast_forward`, `merged`, `base_merge_discarded`, `paused`,
`failed`), `strategy` (`none`, `fast_forward`, `merge`, `discard_base_merge`),
`old_head`, `new_head`, `remote_head`, `reason_code`, `reason`, `attempts`,
`files`, `conflict_files`, `tests_invalidated` e `updated_at`. Eventos
`external.sync.*` sempre incluem `provider:"github"` e `strategy`, com campos
específicos por estado (`detected`, `fast_forward`, `merged`,
`base_merge_discarded`, `deferred`, `paused`, `tests_failed`). `run_show` expõe
o objeto completo e `situation`/`report` expõem `external_sync`; em
`situation`, `external_sync.reason` tem precedência como motivo de
pausa/adiamento/falha sem consultar o GitHub.

## Consequências

- Commits externos são absorvidos antes de qualquer ação que altere/publique a
  branch, sem perder trabalho local nem externo e sem force push.
- Merges automáticos da base já superados são descartados com segurança apenas
  quando marcados pelo aiw; merges antigos/sem trailer viram merge normal
  (trade-off aceito).
- O CI verde do head externo já publicado é reaproveitado sem `update-branch`
  nem espera artificial; status atrasado permanece pendente até refletir `N`.
- Runs antigas continuam compatíveis (`external_sync` omitido); o comportamento
  de pausa/adiamento fica auditável em `run.json` e `events.jsonl`.
- A análise semântica dos commits externos contra spec/plano (ABSORB vs CONFLICT)
  permanece fora desta fatia (#186-B).
