# 045 — Política de coleta por autor (owner/groups/others)

## Contexto

O daemon coletava qualquer issue que casasse com labels/estado, sem conhecer o
autor. Um autor externo podia disparar processamento automático apenas abrindo
uma issue com o label base. Era necessário distinguir owner, colaboradores com
escrita e demais autores, com possibilidade de exigir aprovação humana.

## Decisão

1. A fonte `github` expõe `source.Authorizer`, uma capacidade opcional com
   `CollectionPolicyEnabled()` e `Authorize(ctx, task)`.
2. A classificação é fixa: `owner` (autor == login autenticado), `groups`
   (permissão efetiva `push`, `maintain` ou `admin`) e `others` (todo o resto,
   incluindo `triage`, `pull`/`read`, `none`, 404 e autor ausente).
3. Cada nível recebe uma decisão `auto`, `manual` ou `deny` via
   `sources.<nome>.collection`. Ausência do bloco preserva o comportamento
   legado; níveis omitidos assumem `auto`.
4. `manual` grava `needs_approval` no estado, sem criar run, e só é liberado
   pelo label de aprovação (`approval_label`, default `aiw:approved`). `deny`
   grava `denied` e nunca é sobrescrito pelo label.
5. O runner avalia a política em `Collect` **depois** de `Runner.Check` e antes
   de PR aberto/dependências, para não regredir estados terminais ou em execução.
6. Login autenticado (`gh api user`) e permissão efetiva
   (`gh api repos/{owner}/{repo}/collaborators/{user}/permission`) são cacheados
   em memória por processo, com TTL único `cache_ttl` (default `5m`).
7. Falha de API necessária para decidir é **fail-closed**: decisão `manual`,
   motivo preenchido e aviso no log, sem abortar o ciclo. 404 de colaborador
   inexistente é `none`, não falha.
8. A aprovação é exposta pelo MCP `aiw_approve_issue`, que exige `confirm=true`
   e adiciona o label de aprovação e os labels base de forma idempotente.
9. `aiw run --task` é explícito e não passa por `Collect`, logo ignora a
   política. `--force` continua sendo apenas bypass de deduplicação.

## Consequências

- Configurar apenas GitHub nesta entrega; `collection` em outro driver falha na
  validação, evitando falsa sensação de segurança.
- `needs_approval` aparece em estado, relatório, `aiw status` e
  `aiw_situation`, com autor e motivo; `denied` fica no relatório/estado, fora
  da lista de ativas.
- O cache não é persistido: reiniciar o daemon repopula login/permissões.
- Autores legítimos fora de `owner`/`groups` precisam da aprovação manual quando
  `others: manual` (recomendado).
