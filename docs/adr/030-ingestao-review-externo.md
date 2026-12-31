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

## Atualização #137 — thread como conversa e desfecho por item

### Contexto

A leitura do host tratava cada comentário de thread como item isolado, removia
qualquer corpo com o marcador de resposta do aiw e o pipeline publicava o `REPLY`
global em todo item sem `ITEM_REPLY`. Na prática, respostas do autor do PR
reportando correção/decisão voltavam como feedback novo, o corretor não via a
conversa da thread e um pedido de nova revisão no topo era respondido como se
fosse um pedido técnico novo.

### Decisão

1. A thread aberta/não desatualizada passa a ser **um único item** de leitura com
   todos os comentários em ordem cronológica, de qualquer autor, inclusive
   respostas do aiw identificadas com `[resposta do aiw]`. O marcador HTML não
   aparece no texto entregue. O ID é `thread-comment:<último comentário>`: resposta
   do aiw por último encerra a pendência sem estado extra e réplica externa gera
   ID novo.
2. O host não filtra por autor do PR nem por “dono da conta”; entrega a conversa
   e o corretor decide. Review formal e comentário de topo continuam itens
   próprios e ainda filtram respostas do aiw.
3. `ITEM_REPLY` ganha desfecho local em três partes:
   `ITEM_REPLY: <id> | FIXED|DEFENDED|SKIP | <texto>`. O formato antigo de duas
   partes, desfecho desconhecido e `FIXED`/`DEFENDED` sem texto são ausência de
   desfecho. `SKIP` aceita texto vazio.
4. Só `FIXED` e `DEFENDED` publicam. `SKIP` marca o item como processado e fica em
   silêncio. Item sem desfecho não publica, não recebe `REPLY` global e continua
   pendente, limitado por `max_fix_rounds`. O `REPLY` global deixa de ser fallback
   e, quando usado, é apenas cabeçalho opcional do agregado de itens sem thread
   publicáveis; o agregado só existe havendo ao menos um desses itens.
5. Em `FIXED`, o SHA completo do commit da rodada é lido após o commit e antes do
   push; `Corrigido em <sha>.` é acrescentado ao texto de cada item `FIXED` antes
   de publicar. Se o SHA não puder ser obtido, a rodada falha como
   `ErrDeliveryPending` antes de publicar ou marcar itens.
6. Depois de `FIXED` com push, autores de itens `FIXED` desta rodada recebem
   pedido de nova revisão: humanos via `gh pr edit --add-reviewer` em lote; bots
   via comando opt-in em `delivery.external_review_bot_commands`, publicado como
   comentário de topo. Bot sem comando gera aviso e evento
   `external_review.rereview` (`status=skipped`). Falhas nunca bloqueiam a entrega
   e o pedido é independente de `external_reply: never`.
7. `CONFLICT`/`NEEDS_CLARIFICATION` e o limite de rodadas preservam o
   comportamento da #132: a mensagem global é publicada em todos os pendentes
   (respeitando `external_reply`) e nenhum item é marcado como processado.

### Consequências

- Threads tratadas não geram resposta duplicada quando o autor apenas reporta a
  correção/decisão; o `SKIP` mantém o PR silencioso.
- Respostas `FIXED` apontam para o commit exato da rodada; `DEFENDED` publica a
  justificativa sem SHA.
- O agregado de topo fica mais raro e só cita itens realmente publicáveis.
- O corretor precisa emitir `ITEM_REPLY`; sem ele o item volta na rodada seguinte.
- Bots de review precisam de comando configurado para receber novo pedido; o
  mapa é editável pelo fluxo `config_preview`/`config_apply`.
- O SHA é lido antes do push para evitar retry com commit duplicado; uma falha de
  leitura deixa o commit local e retorna pendência sem publicar.

## Atualização #179 — pending_decision segura a passagem periódica

### Contexto

Feedback que terminava em `CONFLICT`/`NEEDS_CLARIFICATION` ou no limite de rodadas
ficava em `pending_decision`, mas a lista era só observabilidade. Com isso:

- cada passagem periódica reenviava os mesmos itens ao corretor, gastando engine e
  `max_fix_rounds`; no limite, com `external_reply: auto`, repetia a mensagem no
  PR;
- uma thread em `pending_decision` sumia do feedback quando o último comentário era
  do aiw ou de bot fora da allowlist. A lista era limpa e o `delegated` armava o
  auto-merge com a decisão em aberto;
- `NO_ACTION` e `FIXED` limpavam a lista mesmo sem desfecho para os itens que
  aguardavam decisão.

### Decisão

1. `pending_decision` passa a controlar a passagem periódica. Se todos os itens
   pendentes já estão na lista, a passagem devolve `ErrDeliveryPending` com
   `feedback externo aguardando decisão humana`, sem engine, rodada, resposta nem
   evento de conflito/limite. `Processed` segue definindo o que já foi tratado.
   Isso substitui os itens 2 e 3 da #132 nesse ponto.
2. Feedback novo reabre o processamento com todos os itens pendentes. `resume` e,
   no `delegated`, `aiw merge` são pedidos de uma pessoa: reanalisam sempre,
   respeitando `max_fix_rounds`.
3. O host devolve também as threads abertas e não desatualizadas
   (`PullRequestReview.Threads`), com a conversa e os comentários externos.
   `Feedback`, a interface `PullRequestReviewer` e a query não mudam. O host
   descreve; a política fica no pipeline.
4. Exceção à #137: resposta do aiw por último não encerra uma thread em
   `pending_decision`. Ela continua aguardando decisão até ser resolvida, ficar
   desatualizada ou receber desfecho. As demais threads continuam encerradas pela
   resposta do aiw.
5. `FIXED` concluído e `NO_ACTION` deixam de limpar a lista sem condição: item que
   aguardava decisão e ficou sem `ITEM_REPLY` reconhecido permanece nela. Em
   `manual` e `delegated`, `NO_ACTION` com a lista não vazia devolve
   `ErrDeliveryPending`.
6. `FIXED` não concluído mantém na lista só as threads que o host não devolve em
   `Feedback`. Os demais itens voltam ao corretor na passagem seguinte.
7. A origem da passagem é um parâmetro interno, não persistido e separado de
   `resume`, que continua controlando só a `resume_policy`.

### Consequências

- A passagem periódica deixa de gastar engine e rodada, e de repetir mensagem,
  enquanto espera uma pessoa.
- O `delegated` não arma o auto-merge com item em `pending_decision`.
- A entrega é liberada por resposta no PR, thread resolvida, `resume` com desfecho
  para os itens ou merge humano no host.
- Review formal e comentário de topo não têm thread para resolver: a liberação
  exige descartar o review, apagar o comentário, obter desfecho em `resume` ou
  fazer o merge no host. No limite de rodadas, `resume` não reanalisa.
- Se a publicação da mensagem de conflito ou de limite falhar, a passagem periódica
  não tenta de novo; só `resume` manual ou feedback novo.
- Editar o corpo de um comentário não muda o ID e não reabre o item; `resume`
  cobre.
- `delivery.merge: auto` não usa as threads nem o novo retorno de `NO_ACTION`.
- Auto-merge já armado no host não é desarmado quando surge um conflito.

## Atualização #187 — decisão humana por item e emenda de spec/plano

### Contexto

`CONFLICT`/`NEEDS_CLARIFICATION` pausavam a run sem caminho para uma pessoa
decidir item por item e emendar apenas `spec.md`/`plan.md`, preservando o
worktree e retomando a mesma run sem refazer os estágios concluídos.

### Decisão

1. A decisão humano por item fica no run (`external_review.decisions`), com
   `ACCEPT`/`REJECT`/`DEFER`, justificativa, `decided_by`, `decided_at`, status,
   `preview_id`, `amendment_id`, `fixed_sha` e snapshot `feedback`.
2. O fluxo é `aiw_review_decision_preview` → confirmação humana →
   `aiw_review_decision` (`preview_id` + `confirm=true`), com equivalentes CLI
   `aiw review-decision-preview`/`aiw review-decision`. O preview é persistido
   em `previews/review-decision/`, tem TTL de 30 minutos, uso único, lock de
   apply, fingerprint `ff-<sha256>` do review vivo e `preview_id` hash do
   payload. O modelo de emenda roda em diretório temporário isolado e nunca no
   worktree. Comentário no PR não é decisão.
3. `ACCEPT` emenda `spec.md`/`plan.md` atomicamente (histórico em
   `amendments/<amendment_id>/`, rollback completo em falha,
   `SCOPE_CHANGE` sempre recusado) e cria `decision_resume` para retomar no
   corretor externo sem consumir `max_fix_rounds`. `REJECT`/`DEFER` publicam a
   justificativa conforme `external_reply`, saem de `pending_decision` e vão para
   `Processed`; itens sem decisão continuam em `pending_decision` e bloqueiam
   entrega/auto-merge.
4. A retomada exige `FIXED` com `ITEM_REPLY FIXED` para todos os `ACCEPT`, roda
   testes e revisão proporcional (`prompts/proportional-review.md`) do diff
   `baseline_head → worktree` contra a spec emendada antes de commit/push/resposta
   com SHA. Bloqueios vão para `correction_blocked` ou `proportional_blocked`;
   `aiw resume` explícito concede uma nova tentativa e a passagem periódica não
   reexecuta nem arma auto-merge. Novas decisões são recusadas enquanto
   `decision_resume` está ativo.
5. Eventos `external_review.*` cobrem decisão, emenda aplicada/recusada/rollback,
   correção excepcional, bloqueios, validação proporcional, itens corrigidos e
   falha de resposta; `run_show`/`situation` expõem decisões, emendas e
   `decision_resume`.

Detalhes completos em `docs/adr/064-decisao-review-externo-emenda-spec.md`.

## Atualização #196 — rodada de correção versus análise

### Contexto

O contador `external_review.rounds` era usado ao mesmo tempo para comparar com
`max_fix_rounds` e para numerar os artefatos
`external-review-feedback-round-N.md` e `external-review-round-N.md`. Ele era
incrementado antes de chamar o corretor, então uma análise que terminava em
`NO_ACTION`, `CONFLICT` ou `NEEDS_CLARIFICATION` consumia uma rodada sem tentar
corrigir. Itens sem `ITEM_REPLY` reconhecido também reapareciam em toda
passagem periódica, e só o limite de rodadas interrompia o ciclo. Por fim, uma
correção já completa terminava testes, commit e push antes de observar a pausa.

### Decisão

1. **Rodada de correção x análise.** `rounds` continua sendo o contador
   comparado com `delivery.max_fix_rounds` (default inalterado em 3) e passa a
   contar somente uma tentativa real de correção: `FIXED` no modo normal ou uma
   tentativa de correção que falha em engine/testes/commit/push. `NO_ACTION`,
   `CONFLICT`/`NEEDS_CLARIFICATION` e a triagem no limite não incrementam
   `rounds`. `ExternalReviewState` ganha `analysis_seq` (aditivo,
   `omitempty`), que numera **toda** análise nos artefatos
   `external-review-feedback-round-N.md`/`external-review-round-N.md`, no
   `ExternalRound` do prompt e no campo `round` dos eventos de análise. Runs
   antigas sem `analysis_seq` derivam o próximo número de
   `max(rounds, maior sufixo de artefato encontrado no worktree/runDir) + 1`,
   sem migração manual; `rounds` já gravado continua limitando as correções.
2. **Modo normal.** Com `rounds < max_fix_rounds`, a análise grava o feedback e
   chama o corretor; erro não-pausa do engine ou veredito `FIXED` consomem
   exatamente uma rodada (retry de `COMMIT:` e retry de testes não incrementam
   de novo). `FIXED` valida `COMMIT:`, roda testes, faz commit e push; só
   bloqueios efetivos (testes vermelhos ou retry da tentativa 2 inválido/mudando
   a decisão) gravam `external-review-blocked.md`. `NO_ACTION` publica respostas
   e marca em `processed` apenas itens com `ITEM_REPLY` reconhecido;
   `CONFLICT`/`NEEDS_CLARIFICATION` preservam alterações do worktree para
   decisão humana e preenchem `pending_decision`.
3. **Freio de `NO_ACTION` sem desfecho.** `ExternalReviewState.no_progress`
   (aditivo, `omitempty`) conta por ID de item quantas análises `NO_ACTION`
   terminaram sem desfecho reconhecido, com teto no `max_fix_rounds` efetivo
   (sem configuração nova). Item com desfecho reconhecido sai de `no_progress`;
   ao atingir o teto o item é incluído em `pending_decision`. O teto controla
   somente a passagem periódica e a entrada em `pending_decision`: uma passagem
   forçada por `resume`/`aiw merge` com `rounds < max_fix_rounds` reanalisa
   itens ainda não `processed`, inclusive os retidos pelo freio, e não
   incrementa `rounds` só por isso. Feedback novo de item distinto continua
   reabrindo a análise.
4. **Triagem no limite.** Com `rounds >= max_fix_rounds` e feedback novo (item
   não registrado em `pending_decision`), a passagem executa uma análise de
   triagem no mesmo engine da fase `correct`, com o prompt `external-correct`
   acrescido ao final da instrução normativa `externalTriageInstruction`: não
   editar código/testes, não rodar testes, não commitar e não fazer push. A
   triagem avança `analysis_seq`, grava o par `round-N` e nunca incrementa
   `rounds`: `NO_ACTION` e `CONFLICT`/`NEEDS_CLARIFICATION` seguem o tratamento
   normal sem correção; `FIXED` indica que uma correção seria necessária, grava
   `external-review-limit.md`, preenche `pending_decision` e pausa a entrega.
   Sem feedback novo (`allRegistered`), a passagem periódica continua
   curto-circuitada pela #179 e `resume`/`aiw merge` mantém o caminho de limite
   sem engine (`external-review-limit.md` e mensagem de limite).
5. **Eventos `counted`.** Todo evento `external_review.*` de análise recebe o
   campo booleano `counted`, `true` somente quando aquela análise incrementou
   `rounds` (`FIXED` consumado ou tentativa de correção que falha) e `false` em
   `NO_ACTION`, conflito, limite/triagem e `rereview` sem rodada; `round` passa a
   ser o `analysis_seq` da análise. No caminho de limite sem análise
   `external_review.limit` mantém `round = rounds` e recebe `counted=false`.
6. **Pausa com checkpoints seguros.** A análise (normal ou triagem) é envolvida
   por `beginDeliveryRound` com restauração de estado, worktree e artefatos
   (`round-N`, `test.log`, `external-review-conflict.md`,
   `external-review-limit.md`, `external-review-blocked.md`) e os eventos
   `external_review.*` são bufferizados e só gravados quando a análise não é
   desfeita por pausa. Nas correções de review externo e de CI a pausa é
   consultada antes do commit e antes do push, além da checagem da próxima
   chamada de engine; **não há checagem nem rollback depois de `wt.Push`
   retornar sucesso**. Assim uma pausa antes do commit/push desfaz a análise
   inteira (inclusive commit local ainda não publicado) e a repetição refaz a
   mesma análise com o mesmo número; uma pausa ativada durante/depois do push
   deixa a análise concluir respostas, estado, eventos, mirror e nova revisão, e
   vale no próximo checkpoint/engine.

### Consequências

- `NO_ACTION`/conflito não gastam `max_fix_rounds` e não bloqueiam uma correção
  posterior; a numeração dos artefatos aumenta a cada análise sem sobrescrever
  o histórico.
- O freio `no_progress` impede repetição ilimitada de `NO_ACTION` sem desfecho
  na passagem periódica, sem transformar `max_fix_rounds` em limite de análises
  e sem bloquear feedback novo ou `resume`/`aiw merge` abaixo do limite.
- No limite, feedback novo ainda é triado e respondido sem corrigir nem gastar
  rodada; se a triagem indicar correção (`FIXED`), a run para em
  `pending_decision`.
- Runs antigas continuam válidas sem migração (`analysis_seq`/`no_progress`
  ausentes derivam/começam vazios).
- Pausas não deixam contador, artefato ou evento de análise pela metade, e um
  push já publicado nunca é desfeito.

## Atualização #197 — orientação humana libera novas rodadas

### Contexto

`delivery.max_fix_rounds` e `delivery.conflict_max_rounds` eram tetos vitalícios
da run: ao atingir o limite, a única saída era alterar o config global e
reiniciar o daemon, afetando todas as runs. A orientação humana existente
(`feedback/delivery.md`) só chegava ao corretor de CI, não aos corretores de
review externo e conflito, e o conflito usava `Attempts` tanto como limite
quanto como número do artefato `conflict-round-N.md`.

### Decisão

1. A orientação humana é persistida em `run.json` (`run.guidance.history`,
   append-only). A última entrada é a vigente e congela texto, número resolvido
   de rodadas, origem (`informado`/`config`), ator local/fallback, canal
   (`cli`/`mcp`), timestamp UTC, custo-base (`run.usage.cost_usd`) e bases e
   saldos independentes de review externo (`external_review.rounds`) e conflito
   (`conflict.attempts`). Nova orientação substitui o saldo anterior e reinicia
   o custo-base e o freio `no_progress`.
2. Antes da primeira orientação valem os limites de config atuais (defaults
   `max_fix_rounds: 3`, `conflict_max_rounds: 2`). Depois, cada mecanismo compara
   `usadas = contador atual - base` com `liberadas`; o config alterado depois não
   muda o saldo já gravado. Runs antigas carregam sem migração e, na primeira
   orientação, usam o contador atual como base.
3. `delivery.guided_rounds` (default 1; `0` normaliza para 1; negativo inválido)
   define o número quando `rounds` não é informado. A liberação é feita por
   `aiw guide <run-id> <orientação> [--rounds N]` (retomada síncrona) ou pela
   tool MCP `guide`/`aiw_guide` (`confirm=true`, persistência no `prepare` de
   `EnqueueIfIdle(ActionResume, ...)`). Entrada inválida ou run não pausada em
   `deliver` não altera estado, eventos nem operações. `feedback/delivery.md` e
   `CIFix` continuam exclusivos do fluxo `aiw_ci_decision`.
4. Somente `external-correct` e `conflict-correct` recebem
   `prompts.Data.Guidance` (última orientação, seção própria antes do
   feedback/arquivos de conflito, com precedência sobre o comentário do revisor
   e proibição de alterar `intake.md`/`spec.md`/`plan.md`). Os demais prompts,
   inclusive `ci-correct`, não recebem orientação.
5. A orientação reabilita uma passagem dos itens retidos (`PendingRetry` no
   review externo; limpeza de `Conflict.PendingDecision` no conflito) sem tocar
   em `Processed`. No conflito, `Attempts` continua como contador acumulado e um
   novo `RoundSeq` numera `conflict-round-N.md` e `ConflictRound`, com fallback
   legado `max(Attempts, maior sufixo) + 1`; `AnalysisSeq` do review externo é
   preservado.
6. Observabilidade derivada (`GuidanceSummary`: liberadas, usadas, restantes,
   custo desde a última orientação e pendentes por mecanismo) aparece em pausa
   por limite, `run_show` e `situation`; cada orientação registra o evento
   `guidance.recorded`.

### Consequências

- Runs pausadas no limite voltam a avançar sem config global nem restart.
- O histórico e o saldo sobrevivem a restart e ficam isolados por run.
- O fluxo de correção de CI e os defaults de `max_fix_rounds`/
  `conflict_max_rounds` permanecem inalterados.

## Atualização #262 — motivo da retenção, poda no PR e liberação por orientação

### Contexto

Depois da #234, qualquer item em `pending_decision` bloqueava a passagem
(período, `resume` e auto-merge) antes de podar itens que saíram do PR, calcular
a orientação vigente ou chegar ao caminho de limite. Como o próprio limite e o
freio `no_progress` gravam itens em `pending_decision`, uma run parada no limite
não era destravada por `aiw guide`.

### Decisão

1. `ExternalReviewState.PendingDecisionReasons` (aditivo, `omitempty`) registra
   por ID o motivo da retenção: `limit` (limite de rodadas ou freio
   `no_progress`) ou `decision` (`CONFLICT`/`NEEDS_CLARIFICATION`). A lista
   pública `PendingDecision` continua sendo a fonte observável; toda escrita e
   limpeza mantém mapa e lista alinhados, sem órfãs, e motivo desconhecido/ausente
   cai na inferência legada.
2. `externalReviewRequest.FeedbackComplete` distingue leitura completa do review
   (retrato de `Feedback`/`Threads`) de leitura parcial/ausente. Somente com
   leitura completa `handleExternalReview` e o pré-carregamento de delivery podem
   podar `PendingDecision`/motivos contra a fila aberta do PR. Leitura parcial,
   erro do reviewer ou caminho `delivery.merge: auto` (sem `Threads`) preservam
   pendência, motivos e `PendingRetry` intactos e nunca tratam fila vazia como
   item resolvido.
3. A regra única de classificação/liberação separa `decisionIDs` de `limitIDs`:
   itens `decision` bloqueiam a entrega e só saem por `aiw_review_decision` ou
   por resolução no PR (poda com leitura completa); itens `limit` bloqueiam sem
   orientação válida e são liberados por `PendingRetry` + saldo (`release`), sem
   remover `Processed`. Pendência mista continua bloqueada e a mensagem cita
   apenas os IDs que exigem `aiw_review_decision`.
4. Sem orientação válida nenhum gasto passa do limite; com orientação válida e
   apenas itens `limit`, a passagem (inclusive periódica e `resume`) é liberada e
   consome o saldo, voltando a bloquear quando esgotado. Escritas com motivo
   `limit` preservam `decision` de itens que já aguardavam decisão (inclusive na
   triagem sob bypass estrutural); `FIXED` preserva o motivo efetivo e
   `CONFLICT`/`NEEDS_CLARIFICATION` grava `decision`.
5. Runs antigas sem `PendingDecisionReasons` não exigem migração: o motivo é
   inferido de forma conservadora e determinística (`LastDecision` de conflito →
   `decision`; último evento `external_review.limit`/`conflict`; motivo de
   `Delivery` de limite/conflito; freio `no_progress` com `LastDecision=NO_ACTION`
   no teto e sem conflito conhecido → `limit`; demais casos → `decision`), nunca
   falhando a passagem. O `aiw guide`/`aiw_guide` normaliza e persiste os motivos
   efetivos antes de zerar `NoProgress`/`PendingRetry`, garantindo que uma run
   antiga parada pelo freio `NO_ACTION` continue destravável na passagem seguinte.
6. `aiw guide`/`aiw_guide` continua sem apagar `PendingDecision` e passa a
   devolver `warning` e `review_decision_required` quando a orientação não
   destrava a run (itens `decision`), listando apenas esses IDs; itens `limit`
   não geram aviso. A CLI imprime o aviso antes de retomar e o MCP o anexa à
   `message` e aos campos estruturados.
7. As guardas externas (`delivery_pr_pass` no pré-carregamento periódico e no
   gate de `ready`/auto-merge, `delivery_poll` na classificação de
   `DecisionBlockerExternal`, `pipeline` em `deliver`/`resume`/
   `awaitAndMergePR` e `base_update` no `when_approved`) passam a usar a mesma
   regra `externalPendingBlocksDelivery`, em vez de `len(PendingDecision) > 0`.

### Consequências

- `aiw guide` destrava novamente runs paradas no limite (periódica, `resume` e
  auto-merge), inclusive runs antigas, sem config global nem restart.
- Itens resolvidos/desatualizados no PR deixam de prender a entrega e de
  aparecer em `pending_decision`/`external_review_pending`/`GuidanceSummary`.
- `CONFLICT`/`NEEDS_CLARIFICATION` continuam exigindo decisão humana explícita,
  mesmo com orientação nova; itens de limite sem orientação não gastam além do
  teto.
- `delivery.merge: auto` mantém o contrato de não usar `Threads`/poda; nesse
  caminho a pendência retida continua bloqueando em vez de ser limpa.
- Documentação, `docs/coordinator.md` e templates do coordinator descrevem o
  aviso de `guide` e o encaminhamento a
  `review-decision-preview`/`review-decision`.
