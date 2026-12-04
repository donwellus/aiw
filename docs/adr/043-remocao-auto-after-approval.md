# 043 — Remoção do alias auto_after_approval

## Contexto

`delivery.merge: auto` e `auto_after_approval` eram aliases exatos. Manter dois
nomes para o mesmo comportamento gerava configuração ambígua e documentação
duplicada.

## Decisão

- `delivery.merge` aceita somente `manual` ou `auto`.
- `manual` é o default e mantém a entrega aguardando revisão/merge.
- `auto` faz o merge automático após as validações/CI aplicáveis.
- `auto_after_approval` é rejeitado pela validação da configuração.
- Configs ativas foram migradas para `auto`; worktrees históricos não são
  reescritos.

## Consequências

- Configs antigas com `auto_after_approval` precisam ser migradas antes de
  iniciar daemon/run novo.
- Não há período de compatibilidade silenciosa: o erro é explícito.
