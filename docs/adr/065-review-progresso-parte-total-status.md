# ADR 065 — Progresso de review com parte/total e eventos por parte

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADR 062 (`062-review-retomada-checkpoints.md`)

## Contexto

O `review_progress` em `run.json` já persiste `round`, `step` (`review`,
`correct`, `tests`) e `blockers`, usado na retomada do `reviewLoop` (ADR 062).
Porém:

- O `aiw status` mostra apenas `review` na coluna `ESTÁGIO`, sem indicar rodada,
  parte ou passo.
- A revisão por partes (`review_max_diff_bytes`) mantém a parte/total apenas em
  memória; o estado persistido não registra a parte corrente, e não há eventos
  de início/fim por parte.
- `aiw_situation` não expõe o progresso de review; `aiw_run_show` já retorna o
  `run` bruto.
- Runs antigas e runs em andamento precisam continuar legíveis e retomáveis sem
  migração; o conteúdo byte a byte de `review.md` e `review-part-<n>.md`, a
  divisão em partes e o limite de bytes não podem mudar.

## Decisão

1. **Estado compacto e retrocompatível**: adicionar `part` e `total` com
   `omitempty` a `ReviewProgressState`. Normalização única
   (`normalizeReviewProgressState`) preserva o par somente quando ambos `>=1` e
   `step == review`, zera o par caso contrário, mantém as regras atuais de
   `round`/`step` e é reutilizada por `normalizedReviewProgress`,
   `persistReviewProgress` e pelo novo helper exportado
   `ReviewStageLabel(*ReviewProgressState)`.
2. **Formatação centralizada no pipeline**: `ReviewStageLabel` produz
   `review#<round+1>:<part>/<total>`, `review#<round+1>` (sem parte/total),
   `review#<round>:fixing` e `review#<round>:testing`. O CLI chama o helper
   somente quando `Stage == "review"` e preserva a composição atual de delivery
   nos demais estágios, sem coluna nova.
3. **Persistência da parte corrente**: `runReview` grava `part/total` antes de
   cada parte (passada única grava `1/1`; partes do checkpoint também gravam o
   par atual); todos os pontos do `reviewLoop` fora do `runReview`, incluindo
   `correct`/`tests`, gravam `part=0,total=0`.
4. **Eventos por parte**: `review.part.started` antes de iniciar a parte;
   `review.part.reused` (payload atual) em cache hit; `review.part.done` ao
   concluir com `round`, `part`, `total`, `result` (`approved|blocked`) e
   `blockers` (contagem de `parseBlocking` do conteúdo final, sem chamada extra
   à engine). Ordem em cache hit: `started` → `reused` → `done`.
5. **Exposição MCP**: `aiw_run_show` expõe o objeto pelo `run` bruto;
   `aiw_situation` adiciona `review_progress` ao `situationTask` copiando o
   progresso quando presente, sem campos planos duplicados.
6. **Retomada**: mantém a estratégia de checkpoints do ADR 062
   `(round, arquivos ordenados, hash)`; a parte persistida é observável, partes
   concluídas são reaproveitadas e a interrompida é refeita.

## Consequências

Positivas:

- Operadores e o coordenador enxergam rodada, passo e parte no `aiw status` e
  nas ferramentas MCP, inclusive durante chamadas longas de engine.
- Runs antigas continuam carregando sem migração: ausência de `part/total`
  resulta em `review#<round+1>` no passo `review` e chaves omitidas no JSON.
- A regra de normalização fica em um único lugar, evitando divergência entre
  retomada, formatação e persistência.
- Eventos permitem auditar o resultado (aprovada/bloqueada e número de
  blockers) de cada parte reutilizada ou gerada, sem alterar a saída da
  revisão.

Trade-offs / negativas:

- `review.part.started`/`done` são reemitidos em retomadas porque partes
  concluídas são reexecutadas pelo replay com cache hit; consumidores devem
  interpretar eventos por `(round, part, total)` e não assumir unicidade global.
- Pausa entre partes mantém em `run.json` a última parte concluída, não a
  próxima; o progresso volta a zero ao entrar/sair de `reviewLoop` fora do
  `runReview`.
- Há writes adicionais em `run.json` por parte para tornar o progresso
  observável durante a chamada da engine.
- O helper ignora o estágio e pressupõe ser chamado apenas quando a run está em
  `review`; a guarda fica no CLI, onde a composição de delivery já é decidida.
