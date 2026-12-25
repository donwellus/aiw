# ADR 062 — Retomada do estágio `review` com progresso persistido e checkpoints por parte

- Status: aceito
- Data: 2026-12-19
- Atualizado por: ADR 068 (a chave lógica do checkpoint passa a incluir o
  `evidenceDigest` opcional, vazio quando não há evidência aplicável à parte;
  entradas legadas sem o campo `evidence` continuam válidas)

## Contexto

O estágio `review` do pipeline aiw não tinha retomada real:
`reviewLoop` sempre chamava `runReview` com `round=0`, inicializava
`rounds := 0`, e `runReview` por partes removia o artefato anterior e chamava o
engine para cada parte sem consultar nada de execuções anteriores. Uma
interrupção (restart forçado, queda do processo, erro/timeout do engine)
descartava todas as partes já revisadas, voltava à rodada 0 e reiniciava o
orçamento de `max_review_rounds`. O `StageState.Rounds` era gravado mas não
lido na entrada do estágio, e `PrepareRefine` apenas zerava `Rounds`.

Restrições relevantes:

- `run.json` precisa permanecer compatível com runs antigas (campo novo
  opcional, `omitempty`).
- A saída final (`review.md` e `review-round-<n>.md`, incluindo tabela de
  cobertura e ordem dos blockers) deve ser byte a byte igual à execução sem
  interrupção.
- O reaproveitamento só pode ocorrer na mesma rodada, com o mesmo conjunto de
  arquivos e o mesmo trecho cru do diff; qualquer mudança (diff, rodada,
  arquivos, divisão ou `refine`) deve invalidar o que for afetado.
- O caminho de passada única e os prompts/formato de saída estão fora de
  escopo de alteração.

## Decisão

1. **Progresso persistido no `RunState`**: novo campo ponteiro
   `ReviewProgress *ReviewProgressState` (`json:"review_progress,omitempty"`),
   com `round`, `step` (`review`, `correct`, `tests`) e `blockers` opcional.
   `reviewLoop` vira uma máquina de estados que lê esse progresso ao entrar
   (ausência ⇒ `round=0, step=review`), restaura `StageState.Rounds` a partir
   dele e persiste via `saveRun`/`p.save` antes de cada chamada longa e após
   cada transição (parte concluída, correção concluída, testes concluídos).
   `max_review_rounds` passa a valer contra `round` absoluto da run. Evento
   `review.blocking` é emitido só na transição `review → correct`.

2. **Checkpoints por parte fora do `run.json`**: arquivo JSON único
   `worktree/.aiw-run/review-checkpoints.json`, escrito atomicamente (temp +
   rename), espelhado pelo `mirror` para o diretório da run e removido pelo
   `PrepareRefine` (nas duas cópias). Cada entrada guarda `round`, `files`
   ordenados, `hash` sha256 do trecho cru do diff desses arquivos (obtido de
   `parseDiffFiles`/`splitDiffLines`) e o `content` final de
   `finalizeReviewArtifact`. A chave lógica é
   `(round, arquivos ordenados, hash)` e não inclui o número da parte. Em cache
   hit o engine não é chamado, `review-part-<n>.md` é materializado com o
   conteúdo salvo e emite-se `review.part.reused`. Arquivo ausente/corrompido é
   tratado como cache miss. Entradas de rodadas antigas são podadas ao salvar
   a rodada corrente.

3. **Limpeza no `refine`**: `PrepareRefine` zera `ReviewProgress` junto com
   `Rounds` dos estágios resetados e remove os checkpoints; `PreviewRefine`
   lista `review-checkpoints.json` em `preview.Artifacts` quando existir, sem
   mutar nada.

4. **Retomada de `review` pausado (`gated`)**: `execute` não aplica o fluxo
   genérico de gate ao estágio `review`; uma run pausada por `ErrPaused` no
   review reentra em `reviewLoop` a partir do progresso salvo.

## Consequências

Positivas:

- Interrupções no meio da revisão por partes reaproveitam as partes concluídas
  e não refazem trabalho nem reiniciam o limite de rodadas.
- O estado de retomada é explícito e auditável em `run.json`; runs antigas
  continuam carregando sem migração.
- A saída final é determinística e idêntica à execução sem interrupção, pois a
  montagem continua sendo feita pelos mesmos helpers sobre os conteúdos salvos.
- `refine` garante ausência de reaproveitamento após mudança de spec/plano.

Negativas / trade-offs:

- O arquivo de checkpoints duplica o conteúdo final das partes em
  `.aiw-run/` (e no espelho da run). O descarte de rodadas antigas e a limpeza
  no `refine` limitam o acúmulo; não se limpa ao concluir o estágio para não
  abrir uma janela de queda que reiniciaria a revisão.
- `review_progress` permanece no `run.json` após sucesso (auditoria e
  simplicidade), omitido quando ausente em runs antigas/novas.
- `stage review` `gated` deixa de ser aprovável por gate genérico e passa a
  reexecutar o passo salvo; isso é intencional porque o estágio só fica
  `gated` por `ErrPaused` e não é um gate configurável do workspace.
- Persistir `blockers` é redundante com `review-round-<n>.md`; mantém-se o
  campo por robustez e há fallback de leitura do artefato se ele faltar.
