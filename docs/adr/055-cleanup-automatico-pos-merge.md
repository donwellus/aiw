# ADR 055 — Cleanup automático após sucesso/merge (inclui squash)

- Status: aceito
- Data: 2026-12-08
- Issues: #89 (complementa o ADR 020)

## Contexto

O `aiw clean` existe desde o ADR 020 e só rodava por demanda. Duas limitações
ficaram evidentes:

1. não havia configuração para limpar worktrees/branches automaticamente após
   uma entrega concluída;
2. a detecção de branch entregue usava apenas ancestralidade git
   (`git merge-base --is-ancestor`). Com `delivery.method: squash`, a branch
   `aiw/<run-id>` nunca é ancestral da base e o `clean` exigia `--force` para
   apagar uma branch já entregue.

O estado da run já registra a entrega: `RunState.PRMerged` e
`RunState.Delivery.Status == "merged"` (entrega local e merge de PR gravam esses
campos). Não é necessário `fetch`, consulta de PR ou rede.

## Decisão

### 1. Config opt-in na raiz (`cleanup`)

```yaml
cleanup:
  enabled: false        # nenhuma automação por default
  on_success: true      # limpa após run succeeded + entrega merged
  interval: 10m         # varredura periódica do daemon; 0 desabilita
  keep_branches: false  # true = remove só o worktree
  force: false          # nunca remover worktree sujo por default
```

- `enabled=false` é no-op absoluto para os gatilhos automáticos; não altera o
  `aiw clean` manual.
- `on_success` e `interval` são ponteiros para distinguir ausência de `false`/`0`
  explícitos. Accessors: `OnSuccessEnabled()` e `IntervalValue()`.
- `interval` negativo é erro de validação
  (`cleanup.interval não pode ser negativo`).
- Os cinco paths entram na allowlist do `aiw config`
  (`cleanup.enabled/on_success/interval/keep_branches/force`), com validação do
  YAML completo no preview/apply.

### 2. Elegibilidade estrita da automação

A automação só age quando **todas** as condições valem:

1. `run.Status == "succeeded"`;
2. branch com prefixo `aiw/` (worktree e branch ficam intocados caso contrário);
3. entrega confirmada:
   - `Delivery != nil` exige `Delivery.Status == "merged"` (estados `open`,
     `manual_review`, `pr_open`, `paused`, `conflict`, `push_failed`,
     `tests_failed`, `waiting_ci`, `needs_clean_main` etc. bloqueiam, mesmo com
     `PRMerged=true`);
   - `Delivery == nil` exige `PRMerged == true` (runs legadas);
4. o registro mais recente da tarefa, se existir, tem status `succeeded`;
5. `run.Repo` é um repositório git válido (`worktree.TopLevel`) e o worktree,
   quando existe, está sob `cfg.WorktreesDir()`;
6. não há claim para a run nem claim canônico da tarefa; worktree sujo só é
   removido com `force=true`;
7. após adquirir o claim, a run é relida e a elegibilidade é revalidada.

A varredura também pré-filtra silenciosamente runs não elegíveis, para não gerar
eventos a cada tick.

### 3. Gatilhos

| Caminho | Quando |
|---|---|
| `aiw run` | depois de `runner.Execute` retornar `succeeded` (claim já liberado) |
| `aiw resume` single/`--all` | após cada `Resume` bem-sucedido |
| `aiw work` | após o pool terminar, fora do callback, para outcomes `succeeded` |
| daemon | callback do pool apenas enfileira; worker dedicado executa |
| `aiw merge` | depois de atualizar `TaskRecord` para `succeeded` |
| control executor | hook opcional após `resume`/`resume_all`/`refine`/`rerun`/`merge` |

O disparo nunca acontece dentro de `pipeline`/`runner`: o claim é liberado por
`defer` no runner e precisa estar livre antes do `clean`.

### 4. Correção de squash no `clean`

`delivered(run)` é `Delivery.Status == "merged"` ou `PRMerged`. Depois de
`worktree.BranchMerged`:

- `merged` → `git branch -d`;
- `merged == false && delivered` → `git branch -D` internamente, **sem exigir
  `--force`** do usuário, com motivo “branch entregue (squash)”;
- `!merged && !delivered` → mantém o comportamento manual: skip sem `--force`,
  `-D` com `--force`.

A correção vale para todos os modos de `clean.Run`, então o `aiw clean` manual e
as tools MCP `clean_preview`/`clean_apply` herdam apenas isso. Não há rede, PR
ou `fetch` na decisão.

### 5. Varredura no daemon

Com `enabled=true` e `interval>0`, um ticker próprio (independente do
`--interval` da fonte) tenta enfileirar um job de `sweep`. A varredura:

- não inicia com pausa global (`pause.Active`) ou drain persistido/local;
- lê apenas `cfg.RunsDir()`, reutilizando o `clean` e suas proteções;
- usa um worker serializado com fila em memória; o callback do pool e o ticker
  só enfileiram (nunca executam `clean.Run` no slot de tarefa);
- coalesce sweeps pendentes e ativos;
- no drain: para de aceitar, congela pendentes e só conclui quando o job em voo
  termina. O drain persistido concluído descarta pendentes; um drain cancelado
  reabilita o worker;
- no shutdown, processa `on_success` já aceitos com
  `context.WithoutCancel` + timeout e descarta sweeps pendentes. Com contexto
  já cancelado, descarta tudo e espera apenas o job em voo (timeout próprio);
- `--once` não inicia o ticker; o `Shutdown` processa a fila.

Falhas de cleanup não derrubam o daemon nem impedem o próximo job/ciclo.

### 6. Eventos e último resultado

- `.aiw/control/cleanup.json` (escrita atômica temp+rename, `0644`) guarda
  `updated_at`, `trigger`, `run_id`, `dry_run`, `summary`, `actions`, `errors` e
  um `reason` de skip de nível superior.
- Eventos `cleanup.done` e `cleanup.skipped` vão para
  `.aiw/control/daemon-events.jsonl` e, quando há `run_id`, também para
  `.aiw/runs/<run-id>/events.jsonl`.
- A persistência é opt-in por `clean.Options.Record`: `nil` preserva o contrato
  das tools MCP e de callers antigos. O CLI manual passa `manual`; a automação
  passa `on_success`/`sweep`. `--dry-run` grava `dry_run: true` e emite
  `cleanup.done` quando a ação *seria* remoção.
- Falha ao gravar arquivo/evento vai para `Result.Errors`/log; nunca desfaz a
  limpeza nem altera `run.Status`/`TaskRecord`/exit code.

### 7. Observabilidade

`aiw doctor` mostra a config efetiva, o último resultado (ou “nenhum”) e emite
`warn` quando `force=true`, mesmo com `enabled=false`. `aiw status` mostra as
mesmas linhas no resumo sem argumentos, inclusive no early-return quando não há
tarefas ativas.

## Consequências

Positivas:

- Entrega local/PR `merged` passa a liberar worktree e branch sem intervenção,
  inclusive com squash.
- Defaults seguros: desligado, sem `force`, elegibilidade estrita e claim.
- Auditoria e último resultado rastreáveis; `doctor`/`status` descobrem a
  config.
- O motor destrutivo continua único (`internal/clean`); a orquestração é
  separada (`internal/cleanup`).

Negativas e limitações:

- `cleanup.json` é global last-writer-wins; execuções concorrentes de roots
  diferentes não são mescladas.
- Sem hot-reload: `cleanup` vale no próximo start/restart do daemon;
  `run`/`resume`/`merge` leem a config a cada invocação.
- A automação não limpa `failed`/`canceled` (só `succeeded` + entrega merged); o
  `aiw clean` manual mantém a seleção histórica.
- Branches remotas/PRs não são apagados; a varredura não descobre outros
  repositórios/roots.
- `clean_preview`/`clean_apply` não persistem resultado nem emitem eventos; só
  herdam a correção de squash.
- Runs com `PRMerged=true` e `Delivery` pendente não são limpas
  automaticamente (proteção contra remoção prematura).
