# ADR 066 — Atualização da branch do PR por `delivery.base_update`

## Contexto

`delivery.resume_policy` misturava a decisão sobre checks transitórios/desatualizados
com a decisão de atualizar a branch quando a base avança. Em `refresh`, o caminho
legado (`githubCIProvider.Refresh`) podia usar `gh pr update-branch` ou empurrar o
worktree alinhado sem integrar a base ao worktree e sem rodar os testes locais.
Além disso, a freshness comparava `BaseRefOid` com `run.BaseCommit`, marcando
como atrasada uma branch que já continha a base atual (por exemplo, incorporada
fora do AIW).

PRs empilhados (ADR 060) recebem commits do pai enquanto abertos e são
retargetados/sincronizados quando o pai mergeia ou fecha. Era preciso permitir
políticas diferentes para a base principal e para o pai de PR empilhado aberto,
sem quebrar o legado nem o retarget obrigatório do ADR 060.

## Decisão

### Configuração e presença por chave

`delivery.base_update` tem duas chaves independentes:

```yaml
delivery:
  base_update:
    default_branch: when_approved # wait | on_advance | when_approved
    stacked: on_advance           # wait | on_advance | when_approved
```

A presença é por chave (`*string`): ausência/`null` da subchave usa o legado
daquele tipo; `base_update: {}` ou `base_update: null` equivale a ausência total;
valor presente, inclusive string vazia ou desconhecido, é inválido e recusado
citando o caminho completo. `default_branch` governa apenas runs não empilhadas
(ou com base que não seja PR empilhado aberto); `stacked` governa apenas a
absorção de commits de um pai ainda aberto (`run.StackParent != nil`).

A allowlist do `configedit` aceita os dois caminhos de 3 níveis, normaliza
trim/minúsculas e valida no preview. `config get`/`config_get` exibe somente as
chaves presentes normalizadas, sem inventar bloco ou chave ausente. `aiw doctor`
não é alterado.

### Políticas, adiamento x falha e deduplicação

- `wait`: não atualiza; persiste `behind=true`, `reason=wait_policy`,
  `next_condition=policy_change` e evento `base.update.deferred`, sem consumir
  deduplicação.
- `on_advance`: atualiza na passagem seguinte, desde que as travas estejam livres.
- `when_approved`: exige `reviewDecision=APPROVED` no status do PR e ausência de
  feedback externo pendente (`ExternalReview.PendingDecision` vazio/inicial);
  sem isso adia com `approval_required`/`approval` ou
  `pending_feedback`/`pending_feedback_cleared`. Depois de um push, o status é
  relido; perda de aprovação grava `approval_dismissed=true` e emite
  `base.update.approval_dismissed`, bloqueando novas atualizações até observar
  novamente `APPROVED`.

Adiamentos (`wait_policy`, `approval_required`, `pending_feedback`,
`approval_dismissed`, `operation_active`, impedimentos de worktree,
`base_unverifiable`, `lock_busy`) não registram a combinação `(head, base)` em
`base_update.attempted` e são reavaliados automaticamente. Falhas de execução
(teste, conflito não resolvido, merge, pins, push) registram a combinação,
resetam o worktree ao head anterior sem push, pausam a run com motivo legível e
emitem `base.update.rejected`; a mesma combinação não é tentada de novo até head
ou base mudarem (`combination_attempted`/`new_head_or_base`).

### Caminho de execução e serialização

Quando a chave do tipo está definida, a atualização reutiliza o miolo do
`sync_branch` (sem alterar o contrato do comando MCP):

1. serialização por run (operação/lease e travas de estado: `operation_active`)
   e lock global de repositório mantido da validação até depois do push;
2. validação do worktree alinhado ao head do PR (`worktree_behind_pr` para #186,
   `dirty_worktree`, `worktree_not_aligned`, `base_unverifiable`);
3. fetch da base e merge `--no-ff` no worktree (sem rebase/force-push), usando o
   resolvedor de conflitos existente;
4. `test_commands` locais são obrigatórios sempre que o head muda, inclusive
   quando o diff da base parece não relacionado; nenhum comando configurado
   mantém o comportamento atual de `runTests`;
5. somente após testes verdes, `checkPushPins` e push sem force, atualizando
   `BaseCommit`, estado de sync, `BranchSync` e `CIFix.LastHead/LastHeadSource`.

O sweep de pilha (ADR 060) enfileira a ação interna `base_update` para
`stacked: on_advance|when_approved`; para `stacked: wait` apenas registra o
adiamento sem operação. Quando o pai é mergeado ou fechado, o
retarget/sync obrigatório do ADR 060 continua incondicional (sujeito a
checagens/testes normais), independentemente de `base_update`.

### Detecção de base contida

A freshness classifica atraso de base por ancestralidade no repositório
(`IsAncestor`/`merge-base --is-ancestor`) entre a base atual e o head avaliado
(head do PR ou head local alinhado), e não pela mera comparação
`BaseRefOid != run.BaseCommit`. Branch que já contém a base deixa de ser stale
por "base avançou", inclusive no legado sem `base_update`. Quando a contenção
não pode ser comprovada (objeto ausente/erro git), mantém-se a classificação
conservadora anterior; no novo caminho o caso adia `base_unverifiable` sem
merge/push/`gh pr update-branch`.

### Compatibilidade com `resume_policy`

Sem a chave do tipo, o comportamento legado é preservado: `resume_policy:
refresh` continua usando `Refresh` (push de worktree limpo ou
`gh pr update-branch`), deduplicado por `LastRefreshSHA`, sem merge/testes locais;
o empilhamento usa o sweep atual. Com a chave definida, `resume_policy: refresh`
continua tratando staleness por check de outro head e `rerun` transitório, mas
não dispara `Refresh`/`update-branch`/push para staleness causada por base
atrasada (ou não verificável). Os caminhos legados que atualizam base
(`syncBaseWorktree`, `ensureBaseInBranch`) são suprimidos para runs de delivery
PR pós-implementação governadas pela chave, preservando sync pré-implementação
(ADR 040) e retarget/sync obrigatório de pilha.

### Observabilidade

`run.json` persiste `base_update` (`*BaseUpdateState`, omitido quando nunca
avaliado) com `behind`, `base_kind`, `policy`, `status` (`deferred|applied|
rejected`), `reason`, `next_condition`, `approval_dismissed`, `head`, `base`,
`attempted` e `updated_at`. `run_show` expõe o campo dentro de `run` e
`situation` o inclui por tarefa lendo apenas o `run.json` persistido, sem
consultar GitHub, omitindo-o quando nulo. Eventos normativos:
`base.update.applied`, `base.update.deferred`, `base.update.rejected` e
`base.update.approval_dismissed`.
