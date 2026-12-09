# ADR 030 — Ingestão de review externo

- Status: aceito
- Data: 2026-11-24

## Contexto

O PR era mergeado após CI verde sem ler reviews externos. Em projetos de grupo,
`CHANGES_REQUESTED`, comentários e threads podem exigir correções antes do
merge. O hook `delivery.external_review` existia, mas não tinha implementação.

## Decisão

1. **Interface opcional** `source.PullRequestReviewer`:
   - `ReadPullRequestReview` retorna `reviewDecision` e feedback acionável;
   - `ReplyPullRequestFeedback` responde threads via GraphQL ou comentário geral;
   - apenas GitHub implementa; `folder` continua sem chamadas de PR.
2. **Modos**:
   - `ignore`: comportamento anterior;
   - `consume`: processa reviews e espera liberação quando há
     `CHANGES_REQUESTED`/`REVIEW_REQUIRED`;
   - `require`: processa reviews e só mergeia com `APPROVED`.
3. **Feedback**:
   - reviews formais com corpo, threads não resolvidas/não outdated e
     comentários gerais;
   - respostas do aiw usam `<!-- aiw:external-reply -->` e são filtradas;
   - threads resolvidas/outdated são ignoradas;
   - IDs processados ficam em `run.external_review.processed`.
4. **Correção**:
   - prompt `external-correct.md` lê spec/plano/diff/test log e o feedback;
   - decide `FIXED`, `NO_ACTION`, `CONFLICT` ou `NEEDS_CLARIFICATION`;
   - só corrige código/testes; nunca altera spec/plano;
   - `FIXED` roda testes, commit local novo, push e aguarda o CI do novo HEAD;
   - `CONFLICT`/limite de rodadas pausa com `external-review-conflict.md`/`external-review-limit.md`.
5. **Respostas**:
   - `auto`: responde sempre que o corretor autorizar;
   - `auto_unless_conflict` (padrão): responde `FIXED`/`NO_ACTION`, nunca conflito;
   - `never`: não responde;
   - o aiw não aprova formalmente o próprio PR nem usa `--admin`.
6. **Merge**:
   - valida CI, mergeabilidade, `headRefOid` do novo commit e política externa;
   - `require` aguarda aprovação humana real;
   - nunca falsifica `reviewDecision`.

## Consequências

Positivas:

- Review externo aciona correção/reply sem sair do mesmo run.
- Conflitos de escopo são interrompidos para decisão humana.
- Respostas automáticas são rastreáveis e não geram loop de ingestão.
- Folder permanece inalterado.

Negativas e riscos:

- O worker fica ocupado esperando review/aprovação até `ci_timeout`.
- Não há resolução automática de threads; o revisor precisa resolver/aprovar.
- `require` depende de um revisor humano real; não funciona sem equipe.
- Feedback externo muito amplo pode consumir `max_fix_rounds`; depois pausa.

## Atualização #114 — agregação de respostas e filtro de bots

### Contexto

O corretor externo tinha uma única `REPLY`, publicada para cada item pendente.
Itens sem `ThreadID` caíam em `gh pr comment`, então uma rodada com N itens fora
de thread gerava N comentários de topo idênticos. A leitura do host também não
distinguia autores bot: avisos automáticos (por exemplo, "automatic reviews
paused") eram tratados como feedback acionável e recebiam resposta.

### Decisão

1. `source.PullRequestFeedback` ganha `IsBot` (`is_bot` no JSON). O host GitHub
   preenche a flag com `author.__typename == "Bot"` ou login terminado em
   `[bot]` (case-insensitive), mas continua devolvendo o feedback; a política de
   ignorar fica no pipeline, que conhece a allowlist.
2. `delivery.external_review_bots` é uma lista de logins completos de bots de
   review aceitos, normalizada com `NormalizeReviewersList` (trim, case-
   insensitive, sem times). O default vazio ignora todo feedback de bot.
3. `pendingExternalFeedback` descarta bot fora da allowlist em todos os `Kind` e
   `State`; o item não entra no prompt, não recebe resposta e não é gravado em
   `run.external_review.processed`.
4. O contrato do corretor ganha `ITEM_REPLY: <id> | <texto>` opcional e
   repetível. A `REPLY` global continua sendo o fallback e a `DECISION` continua
   única, governando testes/commit/push/conflito.
5. Itens com thread recebem a resposta na própria thread, com `ITEM_REPLY` do
   item quando houver. Todos os itens sem thread são citados em **uma única**
   chamada de resposta de topo por rodada, via item sintético
   `external-review:aggregate` sem `ThreadID`; a interface
   `source.PullRequestReviewer` não muda.

### Consequências

- Menos ruído: uma rodada gera no máximo um comentário de topo, mesmo com vários
  itens sem thread.
- Bots de review legítimos precisam ser listados pelo login completo exibido
  pelo host; `dependabot` não libera `dependabot[bot]`.
- `reviewDecision`, aprovação, auto-merge, branch protection e resolução de
  threads não mudam: um review de bot com `CHANGES_REQUESTED` pode continuar
  influenciando o host, mas não é tratado nem respondido.
- Comentários duplicados já publicados por versões anteriores não são apagados
  ou editados, e IDs de bots já gravados em `Processed` não são migrados nem
  reprocessados.

## Atualização #132 — conflito/limite respondem e ficam pendentes

### Contexto

Rodadas que terminavam em `CONFLICT`/`NEEDS_CLARIFICATION` ou no limite de
`max_fix_rounds` gravavam o artefato de pausa e marcavam o feedback como
processado sem publicar nada no PR. Como `pendingExternalFeedback` filtra por
`Processed`, o próximo `resume`/poll considerava o feedback já tratado e não
voltava a ele. Além disso, a política `auto` de `external_reply` não tinha efeito
nesses dois caminhos, e o estado da run não expunha quais itens aguardavam
decisão humana.

### Decisão

1. `CONFLICT`/`NEEDS_CLARIFICATION` e o limite de rodadas passam a chamar
   `replyExternalReview` com `conflict=true`: `auto` responde threads e o
   agregado de itens sem thread com o `DETAILS`/mensagem de limite e a indicação
   de decisão humana; `auto_unless_conflict` e `never` não publicam.
2. Esses dois vereditos deixam de chamar `markExternalProcessed`. `Processed`
   continua sendo a única fonte de verdade da fila: os itens voltam na primeira
   passagem após `resume`, e o limite continua bloqueio duro sem reset de
   `Rounds`.
3. `ExternalReviewState` ganha `pending_decision` (aditivo, `omitempty`) com os
   IDs reais do feedback nos ramos de conflito/limite. A lista é hint de
   observabilidade: não filtra a fila e é limpa em `FIXED`/`NO_ACTION` e quando
   não há mais feedback pendente.
4. `situation` expõe `external_review_pending` e `run_show` já serializa
   `run.external_review.pending_decision`; a contagem é `len(...)`, sem leitura
   ao vivo do GitHub.

### Consequências

- O PR recebe a informação de que o ponto aguarda decisão humana quando a
  política permite, em vez de a pausa ficar só no estado local.
- Feedback de conflito/limite não é mais descartado implicitamente; ele volta na
  próxima passagem.
- Com `auto`, cada `resume` após o limite pode repetir a resposta nas mesmas
  threads; é consequência aceita do bloqueio duro, sem deduplicação nova.
- Runs antigas que já gravaram esses IDs em `Processed` nas versões afetadas não
  são reparadas retroativamente e exigem intervenção humana no host.
