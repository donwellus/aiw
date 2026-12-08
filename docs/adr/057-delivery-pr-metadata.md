# ADR 057 — Metadados de PR e branch por convenção do repositório

- Status: aceito
- Data: 2026-12-08
- Issue: #103

## Contexto

O AIW fixava commit `aiw: <título> (<run-id>)`, título de PR `aiw: <título>`,
corpo gerado pelo pipeline e branch `aiw/<run-id>`. Em repositórios que usam
Conventional Commits, template de PR e merge queue por prefixo de branch, esse
formato quebra o check de changelog, ignora o template e deixa a entrega sempre
na fila normal. O merge com `COMMIT_OR_PR_TITLE` propaga o título do PR para a
branch principal.

## Decisão

- Adicionar `delivery.pr_meta: fixed|agent` (default `fixed`) e
  `delivery.branch_prefix: aiw|type` (default `aiw`), com validação e accessors
  tolerantes a caixa/espaço.
- Adicionar o prompt `pr` e o artefato `.aiw-run/pr.md` no formato
  `title: <título>` + linha em branco + corpo, gerado dentro do estágio
  `deliver` existente. O metadado é resolvido uma única vez e usado no commit e
  na criação do PR.
- Validar o artefato; ausência, invalidez, erro de engine ou de escrita cai no
  formato fixo com o evento `delivery.pr_meta_fallback`. Cancelamento e deadline
  propagam sem fallback nem commit/push.
- Garantir no corpo uma única linha canônica de vínculo (`Closes #N` no GitHub,
  `Fixes <ID>` no Linear) e uma única referência `Run: <run-id>`, deduplicando
  linhas isoladas escritas pelo agente.
- Derivar a branch do tipo do título quando `branch_prefix: type`, usando
  gramática de Conventional Commits com tipo case-sensitive
  (`^[a-z][a-z0-9-]*$`). `FEAT:`/`Delivery:`/`fix (api):` caem em `aiw/<run-id>`.
- Renomear a branch antes do primeiro push apenas quando for seguro (sem PR,
  sem branch publicada, sem colisão, remote acessível e HEAD simbólico igual à
  branch da run). Caso contrário, preservar a branch e emitir
  `delivery.branch_rename_skipped`. O rollback usa a branch antiga completa.

## Consequências

- `pr_meta: agent` adiciona uma chamada de engine por delivery; falhas comuns
  são auditáveis pelo evento de fallback, mas cancelamento/deadline abortam a
  entrega.
- Os defaults preservam byte a byte commit, título e corpo atuais. Em `fixed`,
  `.aiw-run/pr.md` continua recebendo a URL do PR; em `agent`, o artefato é o
  metadado e a URL fica apenas em `run.PRURL`/`deliver.md`.
- Clean, adopt e runner passam a reconhecer branches `aiw/<id>` e
  `<tipo>/<id>`; a associação branch→run exige run registrado com a mesma
  branch persistida, então branches humanas não viram runs.
- A mudança depende de GitHub e de `gh` para criação/consulta de PR; hosts
  adicionais ficam fora deste ADR.
