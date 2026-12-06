# ADR 050 — Prompts customizados por repositório

- Status: aceito
- Data: 2026-12-06

## Contexto

Os 12 prompts de estágio são embutidos em prompts/*.md via //go:embed e
renderizados pelo pipeline e pelo eval. Não existia override por repositório: o
conjunto era fixo no binário e o render lia o template embutido a cada chamada.

Isso impedia ajustar o tom, o formato de saída ou detalhes específicos de um
repositório sem alterar o AIW. Também não havia auditoria de qual prompt foi
usado em cada render, dificultando diagnosticar resultados inesperados.

Esta entrega **substitui duas decisões do intake**, de forma explícita:

1. a precedência única de repositório definida aqui substitui o bullet de eval
   da decisão 3 do intake (que fixava o diretório em cfg.Root);
2. a validação estrutural por prompt substitui a decisão 6 do intake, que
   assumia prompts.Data{} para todos os templates. O prompt eval-judge usa
   prompts.JudgeData (TaskTitle, TaskDescription, Rubric, Spec, Diff).

## Decisão

### 1. Conjunto imutável carregado no start

O pacote prompts passa a expor Load(dir), Embedded(), Set, Selection e Warning.
O conjunto é carregado e validado uma única vez no início do processo. Load lê o
disco uma vez; Selected/render nunca releem arquivos. Alterações em disco só
passam a valer após restart do processo.

### 2. Precedência custom > embedded

Para cada um dos 12 nomes da allowlist:

- arquivo custom regular presente e válido: substitui o embedded;
- arquivo ausente: usa o embedded;
- arquivo custom inválido, vazio ou não regular: erro com caminho absoluto e
  motivo, sem fallback silencioso.

Arquivos .md fora da allowlist geram warning e não abortam. Não há varredura
recursiva. O conjunto embedded é construído uma única vez e um embed inválido é
defeito de build (panic), nunca fallback.

### 3. Precedência única do repositório de atuação

O diretório é sempre <repo>/.aiw/prompts, com a precedência:

1. --repo explícito;
2. repo_path da source ativa (sourceName ou DefaultSource);
3. Root.

A função é config.PromptDirectory(sourceName, repoOverride) e é aplicada por
daemon, work, run, eval, daemon start e daemon restart. O repo da tarefa
(RepoHint, label repo:, workspace.default_repo) não participa desta resolução
nesta entrega.

### 4. Validação estrutural por template

Todo template selecionado é parseado com missingkey=error e executado com o dado
zero da estrutura correta: prompts.Data para 11 prompts e prompts.JudgeData para
eval-judge. Isso detecta campos inexistentes. O render de produção continua com
missingkey=zero; missingkey=error é exclusivo da validação de Load.

### 5. Auditoria prompt.selected

Cada render de estágio grava um evento prompt.selected em events.jsonl, com
apenas metadados:

    {"name":"prompt.selected","prompt":"implement","source":"custom","path":"/abs/.aiw/prompts/implement.md","sha256":"<hex>"}

O campo name é o tipo do evento; prompt é o nome do template. O corpo
renderizado, prompts.Data e o conteúdo do template não são gravados. O
eval-judge grava o mesmo evento em <RunDir>/events.jsonl via
pipeline.AppendEventDir.

### 6. Entrypoints

- daemon, work e run carregam o set logo após carregar a config, antes de
  reconciliar drain, abrir store, resolver tarefa ou criar pipeline;
- eval carrega uma única vez no início de eval.Run e usa o mesmo set em todos os
  casos e no judge;
- daemon start valida antes de criar log/spawnar;
- daemon restart valida antes de escrever drain, sinalizar ou escalar --force;
  em erro registra o restart como failed e mantém o daemon antigo vivo;
- aiw_daemon_start (MCP) herda a guarda via daemonstart.Start.

pr, merge, resume e operações de control continuam usando pipeline.New com o
conjunto embedded.

## Consequências

- Prompts customizados são locais nesta entrega: .aiw/ é gitignored, então o
  README canônico vive em docs/prompts/README.md e aiw init cria uma cópia em
  .aiw/prompts/README.md.
- A auditoria permite saber qual fonte/hash foi usada, mas não reproduzir o
  prompt exato a partir do evento; o modo "full" fica para uma entrega futura.
- O conjunto é do repositório de atuação do processo, não da tarefa: tasks com
  RepoHint diferente usam o mesmo set. Prompts por task/multi-repo exigiriam
  resolução por run e ficam para trabalho futuro, assim como uma config
  prompts.dir para diretório versionado.
- A validação depende de manter Data/JudgeData sincronizados com os templates;
  o teste dos 12 embeds detecta divergências.

## Trabalho futuro

- config prompts.dir para diretórios versionados;
- prompts por task/multi-repo;
- modo "full" para gravar o prompt renderizado no evento.
