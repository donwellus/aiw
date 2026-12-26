package prompts

// ReadmeMarkdown é o conteúdo canônico de .aiw/prompts/README.md, criado por
// aiw init e versionado em docs/prompts/README.md. Os três devem permanecer
// idênticos (coberto por teste).
const ReadmeMarkdown = `# Prompts customizados por repositório

Este diretório permite sobrescrever os prompts embutidos do AIW por
repositório. O conjunto é carregado e validado no início do processo do daemon
ou do comando, é imutável durante toda a vida do processo e é usado tanto pelos
estágios quanto pelo eval-judge.

## Caminho

O AIW procura os prompts em:

    <repositório-de-atuação>/.aiw/prompts/<nome>.md

A precedência do repositório de atuação é única para todos os entrypoints:

1. --repo explícito;
2. repo_path da source ativa;
3. a raiz do projeto (Root).

Sem --repo, vale repo_path da source; sem repo_path, vale a raiz do projeto. O
repo da tarefa (frontmatter repo:, label repo:<nome> ou workspace.default_repo)
não participa desta resolução nesta entrega.

## Precedência

- arquivo custom presente e válido: substitui o prompt embutido;
- arquivo ausente: usa o prompt embutido;
- arquivo custom inválido ou vazio: o processo falha, sem fallback silencioso.

## Nomes permitidos

Somente estes 16 nomes são reconhecidos (o arquivo correspondente é <nome>.md):

| Nome | Arquivo |
|---|---|
| intake | intake.md |
| requirements | requirements.md |
| spec-validator | spec-validator.md |
| architect | architect.md |
| plan-validator | plan-validator.md |
| implement | implement.md |
| review | review.md |
| correct | correct.md |
| ci-correct | ci-correct.md |
| conflict-correct | conflict-correct.md |
| external-correct | external-correct.md |
| review-decision-preview | review-decision-preview.md |
| proportional-review | proportional-review.md |
| external-sync | external-sync.md |
| pr | pr.md |
| eval-judge | eval-judge.md |

Qualquer .md fora desta lista (por exemplo README.md ou foo.md) é ignorado com
um warning e não impede o carregamento. Arquivos que não terminam em .md são
ignorados silenciosamente. Subdiretórios não são varridos recursivamente.

## Validação

Todo prompt selecionado (custom ou embutido) é validado no carregamento:

1. o template precisa ser sintaticamente válido;
2. a execução com o dado zero da estrutura correspondente não pode referenciar
   campos inexistentes.

Prompts de estágio usam prompts.Data. Somente eval-judge usa
prompts.JudgeData. Conteúdo vazio ou apenas whitespace é rejeitado. A mensagem
de erro contém o caminho absoluto do arquivo e o motivo.

## Campos de prompts.Data

Os 15 prompts de estágio recebem prompts.Data. Campos disponíveis:

| Campo |
|---|
| prompts.Data.Task |
| prompts.Data.Repo |
| prompts.Data.Worktree |
| prompts.Data.RunDir |
| prompts.Data.RunID |
| prompts.Data.Branch |
| prompts.Data.Stage |
| prompts.Data.IntakePath |
| prompts.Data.QuestionsPath |
| prompts.Data.SpecPath |
| prompts.Data.SpecReviewPath |
| prompts.Data.PlanPath |
| prompts.Data.PlanReviewPath |
| prompts.Data.ImplementPath |
| prompts.Data.PRJSONPath |
| prompts.Data.ReviewPath |
| prompts.Data.CorrectionPath |
| prompts.Data.DiffPath |
| prompts.Data.TestLogPath |
| prompts.Data.ResearchPath |
| prompts.Data.TestLog |
| prompts.Data.Diff |
| prompts.Data.PRPath |
| prompts.Data.Feedback |
| prompts.Data.HumanFeedback |
| prompts.Data.Guidance |
| prompts.Data.ReviewRound |
| prompts.Data.ExternalFeedback |
| prompts.Data.ExternalPath |
| prompts.Data.ExternalRound |
| prompts.Data.HumanDecisions |
| prompts.Data.ReviewDecisionFeedback |
| prompts.Data.ProportionalDiff |
| prompts.Data.ReviewDecisionSpec |
| prompts.Data.ReviewDecisionPlan |
| prompts.Data.AmendmentID |
| prompts.Data.ConflictFiles |
| prompts.Data.ConflictPath |
| prompts.Data.ConflictRound |
| prompts.Data.CICheck |
| prompts.Data.CIFailure |
| prompts.Data.CIFailurePath |
| prompts.Data.CIFailureStrategy |
| prompts.Data.CIFailureShownBytes |
| prompts.Data.CIFailureTotalBytes |
| prompts.Data.CIFailureTruncated |
| prompts.Data.CIFailureFailureIndex |
| prompts.Data.CIFailureOmittedRanges |
| prompts.Data.CIFixPath |
| prompts.Data.CIFixRound |
| prompts.Data.Attachments |
| prompts.Data.TestCommands |
| prompts.Data.MaxAddedLines |
| prompts.Data.ScopeClass |
| prompts.Data.ScopeReason |
| prompts.Data.ScopeShortcut |
| prompts.Data.ScopeAmendments |
| prompts.Data.DiffIndex |
| prompts.Data.DiffTotalBytes |
| prompts.Data.DiffLimitBytes |
| prompts.Data.DiffOmitted |
| prompts.Data.ReviewPartNumber |
| prompts.Data.ReviewPartTotal |
| prompts.Data.ReviewPartFiles |
| prompts.Data.ReviewDiffPath |
| prompts.Data.ReviewDiffIndex |
| prompts.Data.PreviousReviewPath |
| prompts.Data.ReviewSupportFiles |
| prompts.Data.ReviewPreviousBlockers |
| prompts.Data.ReviewMode |
| prompts.Data.TestLogTruncated |
| prompts.Data.TestLogShownBytes |
| prompts.Data.TestLogTotalBytes |
| prompts.Data.TestLogStrategy |
| prompts.Data.TestLogFailureIndex |
| prompts.Data.TestLogOmittedRanges |
| prompts.Data.ReviewEvidence |
| prompts.Data.ReviewEvidenceShownBytes |
| prompts.Data.ReviewEvidenceTotalBytes |
| prompts.Data.ReviewEvidenceTruncated |
| prompts.Data.ReviewEvidenceOmittedBytes |
| prompts.Data.ExternalCommitsSummary |
| prompts.Data.ExternalSyncPath |
| prompts.Data.ExternalCommits |
| prompts.Data.ExternalDiff |

Obs.: Task é a estrutura da tarefa e expõe campos como .Task.Title,
.Task.Description e .Task.ExternalID.

O prompt external-sync recebe .ExternalCommits e .ExternalDiff preenchidos com
o conteúdo dos commits externos dentro de bloco delimitado marcado como dado
não confiável. Após absorção ABSORB (inclusive base_only), as etapas seguintes
recebem .ExternalCommitsSummary com SHAs/autores/assuntos/resumo e
.ExternalSyncPath apontando .aiw-run/external-sync.md; em CONFLICT/pausa ou run
legada os campos ficam vazios.

## Contratos de escopo

- O intake termina com as linhas de controle DECISION:, RISK:, SCOPE: e
  SCOPE_REASON:, nesta ordem. SCOPE aceita somente BOUNDED ou ARCHITECTURAL;
  SCOPE_REASON cita o fluxo existente quando BOUNDED.
- prompts.Data.ScopeClass (vazio em off/run legado), ScopeReason e
  ScopeShortcut (verdadeiro apenas no atalho BOUNDED não escalado) ficam
  disponíveis aos prompts, em especial architect e plan-validator.
- No atalho BOUNDED, o plano pode ser curto e proporcional ao fluxo existente;
  o validador não deve recusá-lo apenas por brevidade.
- architect (no plan.md) e plan-validator (no plan-review.md) podem pedir
  subida única de classe com uma linha própria SCOPE_ESCALATE: <motivo>.
  Fora do atalho, essa linha é ignorada.

## Re-revisão no prompt review

Emendas de escopo autorizadas por humano chegam em .ScopeAmendments
(lista com Paths, Feedback e Round, em ordem) e são herdadas pela revisão por
partes e por diferença; sem emendas a lista fica vazia.

O prompt review recebe .ReviewMode com um destes valores:

- completa: revisão do diff completo contra BaseCommit; todos os arquivos são
  numerados na cobertura e .Diff recebe o diff completo (ou fica omitido acima
  do limite, com .DiffPath e .DiffIndex);
- diferenca: re-revisão restrita à diferença real entre a árvore da última
  revisão concluída e a árvore atual. .ReviewDiffPath aponta para
  review-diff.patch, .ReviewDiffIndex lista os arquivos da diferença,
  .DiffPath/.DiffIndex continuam apontando o diff completo (consulta),
  .PreviousReviewPath aponta review-round-<n-1>.md quando existe,
  .ReviewPreviousBlockers lista os bloqueios da revisão anterior e
  .ReviewSupportFiles lista arquivos não alterados de apoio (fora da diferença
  e das partes). Quando cabe no limite, .Diff recebe a diferença; na revisão por
  partes, apenas arquivos da diferença entram em .ReviewPartFiles;
- verificacao: chamada dedicada para conferir bloqueios anteriores em arquivos
  fora da diferença, com .ReviewPreviousBlockers e .ReviewSupportFiles.

A tabela de cobertura distingue arquivos revisados nesta rodada (número da
parte) de arquivos revisados anteriormente ("anterior"). Campos novos são
strings/slices com valor zero; prompts customizados que não os usem continuam
válidos com missingkey=zero. Em modo diferenca, .Diff carrega a diferença quando
cabe no limite; prompts customizados que esperem .Diff como diff completo devem
consultar .DiffPath.

## Evidência de pesquisa e research.md

Os estágios de investigação (intake, requirements e architect) recebem
{{.ResearchPath}}, que aponta para .aiw-run/research.md. Os prompts
instruem o agente a consultar apenas MCPs/ferramentas autorizados, citar URLs,
consultas/pesquisas e comandos usados (ou declarar "Nenhuma fonte externa
consultada"), registrar os MCPs/ferramentas usados e as conclusões com
evidência, e gravar/atualizar uma seção do estágio preservando as seções dos
estágios anteriores. O pipeline não fabrica evidência: se o agente não gravar o
arquivo, ele apenas não existirá. Quando presente, .aiw-run/research.md é
espelhado em .aiw/runs/<run-id>/research.md e registrado em run.artifacts.
Prompts customizados antigos continuam válidos com missingkey=zero (o campo
ausente renderiza vazio).

## Campos de prompts.JudgeData

O prompt eval-judge recebe prompts.JudgeData. Campos disponíveis:

| Campo |
|---|
| prompts.JudgeData.TaskTitle |
| prompts.JudgeData.TaskDescription |
| prompts.JudgeData.Rubric |
| prompts.JudgeData.Spec |
| prompts.JudgeData.Diff |

Campos de prompts.Data não valem para eval-judge e vice-versa.

## Exemplo de implement.md

    Implemente a tarefa abaixo seguindo a especificação e o plano.

    Tarefa: {{.Task.Title}}
    Descrição:
    {{.Task.Description}}

    Repositório: {{.Repo}}
    Especificação: {{.SpecPath}}
    Plano: {{.PlanPath}}
    Metadados do PR: {{.PRJSONPath}}

## Exemplo de eval-judge.md

    Avalie a mudança com ceticismo.

    Tarefa: {{.TaskTitle}}
    Descrição:
    {{.TaskDescription}}

    Rubrica:
    {{.Rubric}}

    Especificação:
    {{.Spec}}

    Diff:
    {{.Diff}}

    Termine com uma única linha: SCORE: <número de 0 a 10>

## Auditoria

Cada renderização grava um evento prompt.selected em events.jsonl com apenas
metadados: prompt (nome), source (embedded ou custom), path e sha256 dos bytes
crus do template. O corpo renderizado não é gravado.

## Restart

O conjunto é imutável desde o início do processo. Alterações nos arquivos deste
diretório só passam a valer após restart do processo (aiw daemon restart para um
daemon em background, ou uma nova execução para aiw run/work/eval).

## Versionamento

O diretório .aiw/ é ignorado pelo .gitignore do projeto. Nesta entrega, prompts
customizados são locais e não versionados. Para repositórios já inicializados,
copie docs/prompts/README.md de um checkout do AIW para .aiw/prompts/README.md
em vez de rodar aiw init --force, que também sobrescreve a config.
`
