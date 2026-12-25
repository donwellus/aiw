# 070 — Emenda de escopo auditável no review

## Contexto

O estágio `review` trata `spec.md` e `plan.md` como escopo normativo e o
revisor gera `BLOCKING` para qualquer arquivo alterado fora deles. Correções
pequenas e necessárias fora do escopo exigidas por testes não tinham ação
oficial: `refine` é rejeitado depois que `implement`/`test` começaram
(`ensureNoCompletedDownstream`), e as alternativas eram nova run, mudança
global de `codebase.test_commands`/ambiente ou edição manual não auditável.

Caso real (#205): `internal/worktree/snapshot_test.go` falha com `umask 0002`
e a normalização é bloqueada por estar fora de `spec.md`/`plan.md`.

## Decisão

- Adicionar as tools MCP `scope_preview` (read-only, `readOnlyHint=true`,
  permitida sem daemon e sem `--allow-write`) e `scope_apply` (write, `ask` no
  OpenCode/Claude, exige `confirm=true`, `preview_id`, `feedback` e `paths`
  revalidados contra o preview, daemon ativo e run `paused` em `review`).
- Nova ação de controle `scope_amend` (`ActionScopeAmend`), executada pelo
  executor: revalida o preview via `ApplyScopeAmend` (mesma validação do MCP)
  antes de qualquer mutação e então chama `Resume`.
- Preview determinístico e estritamente read-only (`ContentTree` + `DiffTrees`,
  sem `git add -A -N`, sem restaurar artefatos estacionados, sem gravar
  arquivos/eventos). O `preview_id` (`sp-` + 16 hex de SHA-256) cobre
  run/status/estágio/estágios/gates/progresso/emendas/paths+feedback
  normalizados, hash do diff completo e hashes de `spec.md`/`plan.md`
  (incluindo ausência). Qualquer mudança invalida o preview.
- Validação/normalização conservadora de `paths`: caminhos relativos POSIX
  dentro do worktree, sem `..` antes/depois do `path.Clean`, sem bytes de
  controle/volumes Windows, sem escape inclusive por symlink (resolve o
  ancestral existente mais profundo via `EvalSymlinks`), deny-list mínima de
  estado/segredos (`.aiw-run`, `.aiw`, `.git`, `.ssh`, `.aws`, `.gnupg`,
  `.env*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `id_rsa*`, `id_ed25519*`,
  `.netrc`, `.npmrc`, `.pypirc`) e suporte a globs `*`/`?`/`[...]`/`**`;
  deduplicação estável.
- `ApplyScopeAmend` restaura artefatos estacionados (somente no apply),
  acrescenta `ScopeAmendment` (`paths`, `feedback`, `round`, `origin:"human"`,
  `created_at` UTC) em `run.ScopeAmendments` (`scope_amendments,omitempty`),
  emite `scope.amended` em `events.jsonl`, salva `run.json` atomicamente e
  reseta **apenas** o estágio `review` (`pending`, rounds/custo/erros/timestamps
  zerados), limpando `ReviewProgress`, removendo `review-checkpoints.json` e
  `review-state.json` das cópias e gravando `review-state-invalidated.json` com
  motivo `scope_amend`. `implement`/`test`, gates, worktree, diff e
  `spec.md`/`plan.md` são preservados.
- Injeção no prompt via `prompts.Data.ScopeAmendments`, herdado por
  `reviewBaseData` (review por partes e por diferença). O bloco condicional em
  `prompts/review.md` declara os paths autorizados como escopo normativo
  adicional (não geram `BLOCKING` apenas por escopo, mas seguem sujeitos a
  corretude/testes/segurança) e mantém `BLOCKING` para arquivos fora de
  `spec.md`/`plan.md` + emendas. Sem emendas o prompt não muda.
- Auditoria/relatório: `run_show` expõe `scope_amendments` e
  `report.Task.ScopeAmendments` aparece em JSON/YAML quando presente.

## Consequências / trade-offs

- O preview usa `ContentTree` + `DiffTrees`, que criam um índice temporário no
  diretório git da worktree (removido em defer) para não alterar o índice real;
  exige worktree git válida e pode custar mais que um `git diff` simples em
  repositórios grandes.
- `scope_apply` repete `feedback` e `paths` do preview (padrão stateless,
  como `refine`): estado de servidor é mínimo e a revalidação é determinística,
  mas o humano precisa repetir os mesmos valores.
- A extração de escopo de `spec.md`/`plan.md` é heurística (tokens de caminho
  relativos com diretório); o revisor no prompt continua sendo a autoridade
  final e a emenda explícita cobre o arquivo mesmo se o preview não o liste.
- A autorização é aplicada pelo prompt do review (não há enforcement
  programático de escopo no pipeline); a policy de arquivos protegidos
  (spec/plano/requirements) não muda.
- A deny-list é mínima e documentada em constantes; extensões futuras (por
  exemplo `.github/workflows/`) podem ser adicionadas sem mudar o contrato.
- Emendas são aditivas e todas permanecem ativas; revogação não faz parte
  desta issue.

## Alternativas rejeitadas

- **Nova run**: descarta worktree/diff e reexecuta `implement`/`test`.
- **Configuração global de `umask`/`codebase.test_commands`**: afeta todas as
  tarefas e esconde a necessidade específica da run.
- **Aprovação pelo próprio agente (worker/revisor/corretor)**: perde a
  garantia de que somente um humano autoriza escopo fora do spec/plano.
- **Reescrever `spec.md`/`plan.md`**: destrói a trilha de auditoria e o
  contrato do gate.
- **Revogação de emenda**: fora de escopo nesta issue; exigirá estado próprio.
