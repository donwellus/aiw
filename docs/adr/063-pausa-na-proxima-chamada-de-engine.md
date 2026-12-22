# ADR 063 — A pausa vale na próxima chamada de engine

- Status: aceito
- Data: 2026-12-22
- Relacionada a: ADRs 016, 017, 036, 047 (ponto de parada) e 062 (retomada do `review`)

## Contexto

A pausa (global, por run ou por drenagem) só era consultada entre estágios. Um estágio pode fazer muitas chamadas de engine: `review` por partes, rodadas de correção, CI e conflitos no `deliver`. Com a pausa ligada, a run continuava abrindo chamadas, inclusive ao receber uma vaga de `max_concurrency` que esperava. `daemon stop` e `daemon restart` aguardavam o estágio inteiro.

Runs iniciadas pela fila de controle nem consultavam a drenagem do daemon.

A ADR 062 já permite retomar o `review` por passo e por parte, então parar no meio dele não perde trabalho.

## Decisão

1. **Ponto de parada.** A pausa vale na próxima chamada de engine. A chamada em andamento termina, e sua saída e seu custo ficam registrados.
2. **Portão único.** `callEngineNamed` consulta a pausa antes de esperar vaga, durante a espera e com a vaga obtida. Precedência: cancelamento, pausa, orçamento.
3. **Fontes por contexto.** Cada entrada declara no `context.Context` quais fontes de pausa valem. Sem declaração, vale só a pausa global. O estado não fica no `Pipeline`, que é compartilhado entre runs.

   | Entrada | Global | `PAUSE` da run | Canal `Drain` | `draining.json` |
   |---|---|---|---|---|
   | Pool do daemon | sim | sim | sim | sim |
   | `aiw work` | sim | sim | sim | não |
   | `aiw run`, `aiw resume` | sim | sim | não | não |
   | `resume`, `refine`, `rerun` pela fila | sim | sim | não | sim |
   | `delivery_poll` | sim | sim | não | sim |
   | `merge`, `sync_branch` pela fila | sim | não | não | sim |
   | `aiw merge` | sim | não | não | não |

4. **Retomada.** `review` volta ao passo ou à parte em que parou. Os demais estágios voltam a `pending` e recomeçam.
5. **`deliver` não deixa rodada pela metade.** Pausa entre a primeira chamada e o commit desfaz a rodada: contadores, status, artefatos da rodada e worktree voltam ao início dela. O worktree é restaurado por snapshot em índice git temporário, que preserva alterações anteriores, arquivos ignorados e `.aiw-run`. Merge em conflito é abortado.
6. **Exceções.**
   - Correção completa, sem chamada pendente, termina testes, commit e push antes de pausar.
   - Testes em andamento terminam.
   - Esperas por CI param em até um `ci_poll_interval`.
7. **Falha ao desfazer a rodada é erro**, nunca pausa.

## Consequências

Positivas:

- `stop` e `restart` esperam a chamada em andamento, não o estágio, fora as exceções acima.
- Runs da fila de controle respeitam a drenagem.
- Uma run na fila por vaga pausa sem esperar outra run terminar.

Negativas e limites:

- A rodada desfeita do `deliver` é paga de novo no resume.
- Eventos emitidos antes da chamada (`tests.retry`, `conflict.detected`, `base.sync.start`, `delivery.pr_json_retry`) podem se repetir.
- Todo código novo que trate erro de chamada de engine precisa propagar `ErrPauseRequested` sem convertê-lo.
- O snapshot não cobre conteúdo sujo dentro de submódulos nem repositórios git aninhados. Filtros como `autocrlf` e LFS podem normalizar bytes ao restaurar.
- O primeiro SIGINT no daemon não grava `draining.json`; operações da fila de controle em voo continuam sendo canceladas nesse caminho.

## Alternativas rejeitadas

- **Parâmetro explícito em toda a cadeia:** muda muitas assinaturas para carregar um dado transversal.
- **Alterar o `Limiter`:** afetaria as esperas `test:` e `merge:`.
- **`reset --hard` + `git clean`:** descarta alterações anteriores à rodada.
- **`git stash`:** a pilha é compartilhada entre worktrees.
- **Guardar a correção parcial para retomar:** economiza uma chamada, mas exige estado novo em `run.json`. Fica como melhoria possível.
