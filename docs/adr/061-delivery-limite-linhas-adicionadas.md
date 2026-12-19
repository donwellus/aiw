# ADR 061 — Gate de processo `size` para limite de linhas adicionadas

- Status: aceito
- Data: 2026-12-19

## Contexto

Uma entrega com diff muito grande pode passar por implementação, testes e
review e só ser percebida no PR, gerando retrabalho e reviews extensos (caso
PLA-848). O AIW precisa de um limite configurável (`delivery.max_added_lines`,
default `1000`, `0` desativa) e de um ponto de decisão humana antes de o PR ser
criado/atualizado.

O repositório já possui gates persistidos em `RunState.Gates`, aprovação via
`control.Approve`/CLI/MCP, geração de `.aiw-run/diff.patch` por `snapshotDiff`,
eventos em `events.jsonl` e o padrão de campo opcional com `0` explícito
(`delivery.poll_interval`).

## Decisão

1. **Gate de processo**: modelar o limite em `RunState.Gates["size"]`
   (`escalated`/`approved`), fora de `workspace.gates` (não é gate de artefato
   configurável). A contagem usa apenas linhas `+` de hunks do `diff.patch`,
   excluindo binários e arquivos de teste pelos padrões documentados
   (`_test.go`, `*.test.*`, `*.spec.*` e segmentos `test`, `tests`, `testdata`,
   `__tests__`, `spec`, `specs`, case-insensitive).
2. **Configuração**: `delivery.max_added_lines` como `*int` com
   `MaxAddedLinesValue()`; ausência preserva o default `1000`, `0` explícito
   desativa o enforcement e negativo é rejeitado no `Validate()`. O campo entra
   na allowlist do `configedit` e o `aiw doctor` exibe ativo/desativado.
3. **Dois pontos de checagem**: início do estágio `review` (após
   `snapshotDiff`, cobrindo pós-implement/testes e independente de
   `delivery_mode`) e início do estágio `deliver` (após novo `snapshotDiff`,
   antes de commit, push, criação ou atualização de PR, inclusive PR existente).
4. **Estado e artefato**: persistir a última avaliação em
   `RunState.DeliverySize` (`delivery_size` no `run.json`: `added_lines`,
   `limit`, `files`, `status`, `evaluated_at`), além do artefato legível
   `.aiw-run/delivery-size-blocked.md` (espelhado em `.aiw/runs/<run-id>/`).
   O artefato e o evento `delivery_size.blocked` orientam os dois caminhos de
   saída: aprovar e seguir acima do limite ou dividir manualmente/coordenador
   em issues/PRs empilhados via `depends_on`/`start_after` (a pipeline não cria
   issues automaticamente).
5. **Retomada**: quando o bloqueio ocorre, o estágio permanece `pending` (não
   `gated`), com erro que satisfaz `ErrPaused` e um sentinel interno de bloqueio
   de tamanho. Assim `resume` reexecuta o estágio e recheca o tamanho sem exigir
   aprovação de um gate `review`/`deliver` inexistente.
6. **Decisão humana**: `control.Approve` aceita `size` (CLI
   `aiw approve <run-id> size` e MCP `aiw_approve`), persiste
   `Gates["size"] = "approved"` e emite `gate.approved` (`gate: "size"`) +
   `delivery_size.approved` com os dados da última avaliação persistida
   (fallback: limite efetivo da config e contagem `0`). A aprovação é a fonte de
   verdade e persiste para todas as checagens seguintes da run, inclusive a
   rechecagem no `deliver`.

## Riscos e alternativas descartadas

- **Default vs `0` explícito**: preencher o campo na normalização converteria
  `0` em `1000`; a distinção fica preservada com `*int` e accessor dedicado.
- **Parsing de diff**: contar `+++ ` de cabeçalho ou payload binário como
  adição; o parser controla linhas de hunk, reseta em `diff --git` e trata
  binários explicitamente.
- **Ordem no `deliver`**: a checagem precede qualquer mutação/push/PR para não
  materializar entrega bloqueada, inclusive em PR existente e retomadas.
- **Gate fora de `workspace.gates`**: `size` não é configurável; decorre apenas
  de `delivery.max_added_lines`.
- **Fora de escopo**: criação automática de issues/PRs empilhados, revisão por
  partes no prompt, estimativa de tamanho no plano/plan-validator, padrões de
  teste configuráveis e alteração de modos de entrega/merge/refine.
