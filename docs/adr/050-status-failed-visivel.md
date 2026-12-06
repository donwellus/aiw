# ADR 050 — `failed` visível na lista ativa do status

- Status: aceito
- Data: 2026-12-06

## Contexto

`failed` é **terminal para retry automático**: depois de uma falha, o write-back
grava `aiw:failed` e o pipeline não tenta novamente sozinho. Para o humano,
porém, a tarefa continua sendo **trabalho aberto** até uma ação explícita
(resume/rerun, cancel ou `close_issue`).

Apesar disso, `failed` desaparecia das listas operacionais curtas:

- o `aiw status` sem argumento incluía `blocked` e os demais status ativos, mas
  não `failed`;
- o `aiw_status` (MCP) não incluía nem `failed` nem `blocked`, embora
  `aiw_situation` já tivesse buckets para ambos e `aiw_report` já alertasse
  `failed`.

Essa assimetria escondia falhas pendentes de decisão e divergia a definição de
"lista ativa" entre CLI e MCP.

## Decisão

1. **CLI** — `showActive` passa a incluir `failed` no conjunto de status ativos
   e a mensagem de lista vazia cita `failed`. A tabela ganha a coluna opcional
   `ERRO` (depois de `MOTIVO`, antes de `RUN`), no mesmo padrão de `MOTIVO`:
   aparece apenas quando alguma linha tem `run.Error` e a largura permite,
   exibindo o erro truncado.
2. **MCP** — `aiw_status.active` passa a incluir `failed` e `blocked`, alinhado a
   `aiw_situation`. Cada item continua sendo `report.Task`, já com `id`,
   `status`, `stage`, `run_id` e `error` (quando não vazio).
3. **Sem mudança de schema** e **sem auto-retry**: nada muda em retry, backoff,
   scheduler, recovery, claims, write-back, `resume`, `cancel`, `rerun` ou
   `close_issue`. A lista ativa passa a significar "trabalho aberto para o
   humano".

A tarefa `failed` some da lista quando o registro mais recente da mesma
tarefa/IP deixa de ser `failed`: resume/rerun bem-sucedido grava `succeeded`;
cancel/`close_issue` gravam `canceled` (ou `todo` com run cancelada).

## Consequências

- A lista ativa fica maior e mais duradoura — intencional, para não esconder
  falhas que exigem decisão.
- `blocked` fica alinhado entre CLI e MCP.
- Consumidores do MCP recebem itens adicionais em `active`; como é uma lista
  (não posicional), a mudança é compatível, mas quem assume apenas certos
  status pode precisar ajustar.
- A coluna `ERRO` é opcional e depende da largura do terminal, seguindo o
  mesmo trade-off de `MOTIVO`; em terminais estreitos ela pode não aparecer.
- Registros `failed` sem `RunID` aparecem no CLI sem `stage`/`error`/`run_id`
  (não há fallback por chave de tarefa); no MCP o `report.Build` já resolve a
  run mais recente.
