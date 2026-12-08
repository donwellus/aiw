# ADR 054 — Codebase: resolução, remote/provider e base da worktree

- Status: aceito
- Data: 2026-12-07
- Issues: #82 (parte 2/3), continua #81/ADR 053

## Contexto

A parte 1 (ADR 053) criou o bloco `codebase` (`path`/`remote`/`branch`/
`test_commands`) e a migração, mas o runtime continuava resolvendo repo por
`--repo` > frontmatter `repo:` (`Task.RepoHint`) > label `repo:*` +
`workspace.repo_map` > `workspace.default_repo`, sem warning. A worktree partia
sempre de `HEAD`, e base/push/PR/clean fixavam `origin`, ignorando
`codebase.remote`/`branch`.

O intake da issue fixou `DECISION: READY` com quatro decisões de produto:
remote vazio/`none` = local; `codebase.branch` é a base da worktree; warnings no
run + doctor; `--repo` é o único override explícito.

## Decisão

### 1. Um único ponto de resolução — `internal/codebase`

```go
type Resolved struct {
    Path       string   // absoluto e limpo; preserva o path configurado
    Remote     string   // nome efetivo; "" = local
    Branch     string   // branch lógica (configurada ou default detectado)
    BaseRef    string   // revisão git usada como base
    BaseCommit string   // SHA completo resolvido localmente
    Provider   string   // github | local | unsupported
    Warnings   []string // deduplicados por mensagem exata
}
```

`SelectPath` é seleção pura (sem git/warnings), usada por `runner.Collect`,
`cli run` e pelo probe de rede. `Resolve` valida path/git, detecta
remote/provider, resolve branch/base e calcula warnings. Nenhum outro pacote
escolhe repo em runtime.

**Precedência de path**: `--repo` (override explícito) > `codebase.path` >
`cfg.Root` (fallback apenas de config montada à mão sem `codebase.path`).
Relativo resolve contra `cfg.Root`. `Resolved.Path` preserva o path configurado
(pode ser subdiretório do repo); `worktree.Create` resolve o top-level
internamente. `workspace.default_repo` não é lido pelo runtime fora de
`normalize.go`; `Task.RepoHint` só é lido pelo resolver para warning; label
`repo:*`/`workspace.repo_map` só geram warning.

### 2. Matriz de provider (sem rede)

| Remote | URL/host | Provider | Efeito |
| --- | --- | --- | --- |
| vazio / `none` (case-insensitive) | — | `local` | entrega estritamente local |
| nomeado e existente | `github.com` (https, ssh, scp-like) | `github` | push + PR/CI |
| nomeado e existente | qualquer outro host/URL (`gitlab`, `file://`, caminho) | `unsupported` | warning; push git permitido, PR/CI na parte 3 |
| nomeado e **inexistente** | — | `local` | warning e nenhum push |

A detecção usa apenas `git config --get remote.<nome>.url`. Não há
`ls-remote`, `fetch` ou `gh` na resolução; URL inacessível resolve sem espera.
Remote configurado inexistente vira `""` + warning
`codebase.remote %q não existe no repositório; usando entrega local`.

### 3. Branch e base da worktree

- `codebase.branch` configurada é **erro** se não existir (local ou em
  `refs/remotes/<remote>/<branch>`), sem fallback silencioso.
- Sem configuração, o default é detectado por
  `refs/remotes/<remote>/HEAD` e fallback `main`, `master`, branch atual
  (`HEAD` detached é descartado). Sem `ls-remote`.
- `BaseRef` prefere `refs/remotes/<remote>/<branch>` quando existe; senão a
  branch local. `BaseCommit` é o SHA resolvido localmente.
- `worktree.Create(ctx, repo, dataDir, runID, baseRef)` resolve o SHA **antes**
  de criar a worktree e usa `git worktree add -b aiw/<runID> <path> <sha>`; o
  `HEAD` do repo principal não muda. `baseRef` vazio preserva o comportamento
  de partir de `HEAD`.

### 4. Canal de warnings por run

`Resolved.Warnings` é deduplicado por mensagem exata, na ordem de primeira
ocorrência:

- `Task.RepoHint %q diverge do codebase %q; ignorado`
- `label %q aponta para %q via workspace.repo_map, diverge do codebase %q; ignorado`

Comparações usam caminho resolvido/limpo (`cfg.ResolvePath` + `Abs` + `Clean`),
nunca strings cruas. Divergência de `--repo` **não** gera warning. O prefixo
`repo:` é detectado case-insensitive, mas a chave do `repo_map` é exata
(`repo:app` não consulta `APP`).

`Pipeline.Run` persiste `base_branch`, `codebase_remote`, `codebase_provider` e
`codebase_warnings` no `run.json` **antes** de emitir `codebase.warning` e log;
`Pipeline.Resume` emite apenas a diferença e faz backfill best-effort de runs
antigas (falha de resolução não aborta o resume; evento
`codebase.resolve_failed`). `aiw doctor` é o canal estático:
`ok/warn/fail codebase:`.

### 5. Remote em base/push/delivery/clean

`Worktree` ganhou `Remote`. `Push`/`PushForceWithLease`, `SyncBase`,
`BaseBehind`, `resolveBase` e `DefaultBranch` usam o remote efetivo; `origin`
fica apenas como fallback legado quando a string recebida é vazia. Todos os
fluxos de delivery/sync/conflict/CI/clean usam `run.CodebaseRemote` normalizado
e os helpers `remoteEfetivo`/`baseBranch`/`remoteRef`:

- entrega local (`deliverLocal`, `prepareLocalDelivery`, `finishLocalDelivery`,
  `MergeLocal`): base = `baseBranch(run)`; push de `main` e verificação do SHA
  remoto **somente** com remote efetivo; sem remote → `merged` +
  `delivery.local_merged` com `pushed=false`.
- `branch_sync`/`conflicts`/`delivery_resume`/`ci_provider`: fetch, merge/rebase,
  push e `rev-parse` usam `<remote>/<branch>`; sem remote o fluxo é local e
  `Pushed=false`.
- `createPR` exige remote efetivo (erro claro) e usa `wt.Remote`.
- `clean` usa `run.BaseBranch`, e depois `DefaultBranch(ctx, repo, remote)` com
  fallback de `cfg.Codebase.Remote` apenas para runs antigas (sem
  `CodebaseProvider`); cache de bases por `(repo, remote)`.

### 6. Config, prompts e criação de task

- `PromptDirectory(repoOverride string)` (sem `sourceName`): override >
  `codebase.path` > `Root`. `source.repo_path` não influencia prompts.
- `taskcreate.normalizeDraft`: draft explícito > `codebase.path` literal;
  `source.repo_path`/`workspace.default_repo` não são fallback.
- `runner.Collect` e `cli run` usam `codebase.SelectPath`; `ResolveRepo` foi
  removido.

## Contrato para a parte 3 (#83)

Esta parte **não** implementa o gate de `delivery.mode`/provider, nem o erro
claro de `delivery.mode: pr` sem remote; somente evita push quando o remote é
vazio. A parte 3 deve consumir:

- `Resolved.Provider` (`github`/`local`/`unsupported`) e
  `run.CodebaseProvider` para decidir PR vs local;
- `run.CodebaseRemote`/`remoteEfetivo` para PR/CI e `baseBranch` para a base;
- os warnings canônicos e `CodebaseWarnings` persistidos para o gate;
- o erro de `createPR` (`criar PR exige codebase.remote configurado`) como
  base do erro claro de `mode: pr` sem remote.

## Consequências e limitações

- **Sem `codebase.remote`, a entrega é local.** Configs legadas que contavam
  com `origin` implícito deixam de fazer push até declararem
  `codebase.remote: origin`. O config pessoal do AIW precisa desse ajuste antes
  da parte 3 para manter entrega via PR.
- Provider `unsupported` (inclusive bare local de testes) gera warning por run;
  é intencional e deduplicado.
- `codebase.path` em subdiretório é preservado em `run.Repo`; chaves de
  concorrência que usam o path passam a distinguir subdiretórios do mesmo repo.
  Fica para iteração futura normalizar para top-level se necessário.
- `codebase.branch` existente apenas como `refs/remotes/<remote>/<branch>` cria
  a worktree corretamente, mas a entrega local/fast-forward pressupõe branch
  local de mesmo nome; não é criada branch local nesta parte.
- Repo sem commit falha na resolução (`fail codebase:` no doctor), pois não há
  SHA de base.
- `gh pr create` pode continuar inferindo `origin` quando o remote é outro; o
  gate completo de PR fica na parte 3.
