# 040 — Sincronização automática da base no worktree

## Contexto

Runs criadas antes de um merge na branch principal continuam usando o commit
antigo. O intake pode parar em `needs_input` porque uma dependência já mergeada
não existe na base da run, exigindo cancelamento/rerun manual.

## Decisão

1. **Detecção**: antes de retomar runs nos estágios `intake`, `requirements` e
   `architect`, o AIW verifica se a base atual é ancestral do `HEAD` do
   worktree.
2. **Sincronização**: se estiver atrasado e o worktree estiver limpo, o AIW faz
   `fetch` da base remota (`origin/<default>`, com fallback local), mergeia no
   branch da run e atualiza `run.BaseCommit`.
3. **Conflitos**: usa o resolvedor `conflict-correct` existente, sem executar
   testes nem push nessa fase. Conflitos em `intake.md`, `spec.md`, `plan.md`,
   decisão `CONFLICT` ou `NEEDS_CLARIFICATION` param em `needs_input` com
   `base-conflict.md`.
4. **Recuperação**: o daemon varre runs `needs_input` pré-implementação com
   worktree limpo e base atrasada, e enfileira um `resume` com
   `sync_base=true` e `allow_needs_input=true`. Operações são deduplicadas.
5. **Limites**:
   - runs com alterações não commitadas não são sincronizadas automaticamente;
   - estágios pós-implementação continuam usando o fluxo de conflitos de
     delivery;
   - tentativas de sync têm limite por base para evitar loop;
   - falha de rede pode ser retentada, mas é registrada em `base_sync`.
6. **Observabilidade**: `run.json`, `report` e `aiw_situation` expõem
   `base_sync` com status, commits, arquivos em conflito e último erro.
7. **Coordinator**: não pedir cancel/rerun só por base atrasada; pedir decisão
   humana apenas para conflito de base ou de negócio.

## Consequências

- Runs antigas deixam de depender de atualização manual da main local.
- O branch da run ganha um merge commit da base; o `BaseCommit` passa a ser a
  base sincronizada.
- Conflitos reais continuam exigindo humano, mas com artefatos padronizados e
  visíveis no `aiw_situation`.

## Sync pós-implementação e push refletido no PR/CI (ADR 047)

O sync de base deixou de ser exclusivo dos estágios pré-implementação. Com
`sync_base` ativo (resume), `implement`, `test`, `review` e `deliver` também
trazem a base para a branch quando o worktree está limpo. Worktree sujo registra
`base.sync.skipped reason=dirty_worktree` e não falha o resume.

Em `deliver`, após o commit das alterações pendentes, `ensureBaseInBranch`
verifica se a base está contida no `HEAD`, aplica o mesmo fluxo de sync/conflito
e reflete o resultado no PR:

- quando a branch local tem commits à frente do remoto, faz push real e emite
  `base.sync.pushed` + `ci.head.pushed`;
- quando não é possível empurrar, usa `gh pr update-branch` (sem `--rebase`,
  `--admin` ou force-push) uma vez por SHA;
- aguarda o head do PR convergir (push) ou um head novo com check para o novo
  SHA (update-branch), reconciliando o head como externo;
- sem PR (`run.PRURL == ""`) retorna sem consultar o remoto; o `createPR` faz o
  push.

Assim o novo evento de CI passa a refletir a base efetivamente presente na
branch, e não apenas o estado local do worktree.
