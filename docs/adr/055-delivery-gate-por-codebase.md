# ADR 055 — Delivery por codebase: modo resolvido, persistência e fixtures de PR

- Status: aceito
- Data: 2026-12-08
- Issues: #83 (parte 3/3), continua #81/ADR 053 e #82/ADR 054

## Contexto

As partes 1 (ADR 053) e 2 (ADR 054) criaram `delivery.mode`
(`auto|pr|local|none`), o bloco `codebase` e a resolução de
path/remote/provider/branch sem rede. A entrega, porém, ainda era decidida pelo
**driver do tracker**:

- `Run`/`Resume` derivavam `Options.CreatePR` de
  `delivery.pr`/`PREnabled()` + `source.Driver == "github"`;
- `deliver` só abria PR para driver `github` e só entregava local para
  `github|folder`;
- `MergeLocal` rejeitava qualquer outro tracker, e `ensureLocalDelivery`
  gravava o driver como provider;
- `control.Executor` injetava `CreatePR = true` em toda operação;
- `rerun` criava uma run nova a partir da config atual, perdendo o modo da run
  anterior;
- `delivery_resume`/`branch_sync`/`adopt` consultavam o driver;
- `createPR` chamava `gh` diretamente, sem seam, e os testes não conseguiam
  cobrir PR sem rede/`gh` autenticado.

Consequências: tarefa Linear/Jira com codebase GitHub não abria PR; `local`
com remote não-GitHub era rejeitado; control/resume podiam forçar PR em runs
`local`/`none`; e não havia fixture determinística para PR.

## Decisão

### 1. Um resolvedor único de modo

`internal/pipeline/delivery_mode.go` introduz:

```text
codebase.Resolve → Provider/Remote/Branch/Warnings
configuredDeliveryMode(cfg)      → auto|pr|local|none (legado delivery.pr)
resolveDeliveryMode(...)         → pr|local|none ou erro
RunState.DeliveryMode persistido → pr|local|none (nunca auto)
```

Matriz:

| `delivery.mode` | remote | provider | Resultado |
| --- | --- | --- | --- |
| `none` | qualquer | qualquer | `none` |
| `local` | vazio | `local` | `local` (sem push) |
| `local` | nomeado | `github` | `local` (push git) |
| `local` | nomeado | `unsupported` | `local` (push git permitido) |
| `pr` | vazio | `local` | erro claro, sem fallback |
| `pr` | nomeado | `unsupported` | erro claro, sem fallback |
| `pr` | nomeado | `github` | `pr` |
| `auto` | vazio | `local` | `local` |
| `auto` | nomeado | `github` | `pr` |
| `auto` | nomeado | `unsupported` | erro claro sugerindo `local`/`none` |

`auto` é apenas entrada; nunca é persistido. `RunState.DeliveryMode` é a fonte
de verdade e `CreatePR` vira espelho de compatibilidade
(`true` somente em `pr`). `Options.CreatePR` permanece como escape hatch
explícito: `false` não impede `mode: pr`; `true` só é aceito quando o modo
resolvido é `pr`.

### 2. Resolução antes de criar run/worktree

`Run`/`rerun` resolvem o modo **antes** de gerar run dir, `task.json` e
worktree. `pr` sem remote/provider GitHub ou `auto` com provider não suportado
falham sem gravar `runs/<id>/run.json`. `Resume` usa/backfilla o modo persistido
e nunca re-resolve pela config atual; `DeliveryModeOverride` é exclusivo de
`Run`/`rerun` e nunca aceita `auto`.

### 3. Backfill codebase → modo

Todo caminho que lê/infere uma run existente executa, nesta ordem:

```text
carregar run → ensureCodebaseState(ctx, run, dir) → ensureDeliveryMode(run, dir)
```

Vale para `Resume`, `MergeRun`, `MergeLocal` e `control.runRerun` (via
`pipeline.EnsureDeliveryMode(ctx, cfg, run, dir)`). Sem o backfill, uma run
antiga sem `CodebaseRemote`/`CodebaseProvider`/`BaseBranch` inferiria `local`
mesmo com `codebase.remote` GitHub na config atual.

### 4. Entrega por modo

- `pr`: exige remote/provider GitHub mesmo quando `PRURL` já existe; faz push
  real, abre PR via `gh` e, com `merge: auto`, aguarda CI e mergeia. Com
  `manual|delegated`, fica em `manual_review`/`ErrDeliveryPending`.
- `local`: fast-forward da base, `git push` no remote configurado e verificação
  do SHA remoto; aceita `github` e `unsupported`, nunca chama `gh`; sem remote,
  integra local sem push. `push_failed` mantém a task **não concluída**, grava
  `delivery.status=push_failed` e retorna erro com o remote e “a task não foi
  concluída”.
- `none`: nenhuma entrega; não cria `DeliveryState`/`PRURL`, preserva
  branch/worktree e conclui com write-back.
- `auto`: resolve para `pr` com GitHub e `local` sem remote; erro com provider
  não suportado.

`delivery.merge: delegated` continua aceito e cai no fluxo manual; nada da #78
é antecipado.

### 5. Provider de delivery reflete o codebase

`DeliveryState.Provider` em PR é `github`; em entrega local é
`codebaseProvider(run)` (`github|local|unsupported`). `ensureLocalDelivery` e
`setDeliveryStatus` normalizam runs legadas cujo provider ainda era o driver do
tracker e não criam estado em `none`.

### 6. Control, CLI, runner e rerun

- `control.NewExecutor` perde o parâmetro `createPR`; `options()` não injeta
  mais `CreatePR`.
- `internal/cli` deixa de passar `cfg.Delivery.PREnabled()` em
  `pipeline.Options`; `daemonInfo.CreatePR` permanece apenas como campo de
  exibição/legado.
- `internal/runner` remove `resumeOptions`; `pipeline.Resume` é a única fonte do
  modo persistido.
- `rerun` carrega a run anterior, faz `EnsureDeliveryMode`, passa o modo
  herdado em `Options.DeliveryModeOverride` e usa `runner.Request.Force: true`.
  `Force` bypassa `runner.Check` (runs `paused`/`succeeded` não retornam
  `skipped`), sem ignorar o claim. O override é revalidado contra o codebase do
  novo run: `pr` herdado sem codebase compatível falha; `local|none` continuam
  `local|none` mesmo que a config tenha mudado.

### 7. Merge, sync e adoção respeitam o modo

- `MergeRun`: `pr` com `PRURL` usa `MergePR`; `pr` sem PRURL erra sem fallback
  local; `none` erra; `local` usa `MergeLocal`.
- `MergeLocal`: backfill de codebase antes do modo; qualquer tracker é aceito
  quando o modo é `local`; `pr`/`none` erram sem alterar `main`.
- `branch_sync` usa `deliveryModeOf` (somente leitura, com inferência legada)
  para status de PR e `DeliveryState`; não persiste modo.
- `delivery_resume` só faz refresh de CI/PR quando o modo é `pr` **e** há
  `PRURL`; `local`/`none` não chamam provider de PR.
- `AdoptPR` exige/backfilla codebase GitHub antes de mutar a run e grava
  `DeliveryMode=pr`/`CreatePR=true` mesmo que a config atual diga
  `local`/`none`.
- `resumeWithoutWorktree` só recupera PR; `local|none` sem worktree retornam
  erro claro sem `gh`.

### 8. Seam e fixture de PR

`Pipeline.createPRFn` (`createPRFunc`) permite injetar a criação de PR nos
testes; o default `createPRWithGH` mantém `gh pr create` e a classificação de
rede. `createPR` valida o remote, define `wt.Remote`, faz o push real e só então
chama a seam. A fixture de remote local usa bare + `url.<bare>.insteadOf` para
a URL GitHub (cobre `push` e `ls-remote` sem rede) e fake `gh` quando o pipeline
é construído internamente. Testes cobrem tarefa Linear/Jira/GitHub/folder com
codebase GitHub: o tracker não bloqueia PR.

### 9. Documentação e config

O warning de conflito passa a ser `delivery.mode %q conflita com delivery.pr;
modo explícito vence`. `delivery.pr` continua aceito como legado de config, mas
não decide o runtime. README e `docs/coordinator.md` descrevem o gate por
codebase, a matriz, o push local não-GitHub e a exigência de
`codebase.remote: origin` para PR em configs legadas.

## Consequências

- Configs legadas sem `codebase.remote` entregam **local**; para manter PR é
  necessário declarar um remote GitHub. A falha de `pr` sem remote é intencional
  e não faz fallback silencioso.
- `auto` com host não-GitHub (GitLab, GHE, bare local) passa a falhar; use
  `delivery.mode: local` ou `none`.
- `run.json` ganha `delivery_mode`; runs antigas são backfilladas por
  `ensureCodebaseState` + `ensureDeliveryMode` no resume/merge/rerun.
- A assinatura de `control.NewExecutor` muda (sem `createPR`), e o control não
  força mais PR.
- PR continua GitHub-only; `delegated` não ganha comportamento novo (fica para
  a #78).
- A fixture de PR depende de `insteadOf` configurado antes do primeiro
  push/fetch; `pushurl` sozinho não cobre `ls-remote`.
