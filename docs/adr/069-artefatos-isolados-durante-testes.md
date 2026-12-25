# ADR 069 — Artefatos isolados durante `test_commands`

## Status

Aceita (2026-12-25)

## Contexto

O aiw grava os artefatos da run em `<worktree>/.aiw-run/` e apenas os exclui do
git via `info/exclude` (`ensureExcluded`). Ferramentas de lint/teste que varrem
a worktree sem respeitar o exclude do git (por exemplo Biome com
`vcs.useIgnoreFile: true` e sem `.aiw-run` no `.gitignore`) analisavam esses
arquivos durante `test_commands` e reprovavam runs por problemas que não estão
no diff.

Além disso, alguns JSONs gravados pelo aiw (como
`review-checkpoints.json` e `run.json`) não tinham quebra de linha final,
gerando diff/ruído em ferramentas que exigem newline ao final do arquivo.

## Decisão

1. **Estacionamento durante testes:** antes do primeiro comando de
   `test_commands`, `runTests` move `<worktree>/.aiw-run` para
   `<runs-dir>/<run-id>/.aiw-run.parked` e restaura em `defer` (sucesso, falha,
   timeout, cancelamento e erro) antes de gravar `test.log`, espelhar artefatos
   ou emitir eventos. Todos os estágios que executam testes convergem para
   `runTests`, então o isolamento cobre implementação/retries, correção de
   revisão, `ci_fix`, review externo, conflito, `branch_sync` e entrega local.
2. **Caminhos dos engines inalterados:** os prompts e `workArtifact`/`writeWork`/
   `readWork`/`mirror` continuam usando `<worktree>/.aiw-run/...`; nenhum engine
   executa enquanto os testes estão em andamento, então a movimentação é
   transparente.
3. **Marcador estável:** `<runs-dir>/<run-id>/.aiw-run.parked.json` registra
   versão, worktree, diretório estacionado, fase (`planned`, `copying`,
   `parked`, `restoring`) e timestamp, com escrita atômica e JSON terminado em
   `\n`. O marcador é gravado antes do move e removido só após a restauração
   completa.
4. **Fallback cross-filesystem:** se `rename` retornar `EXDEV`, o conteúdo é
   copiado para o destino, verificado (diretórios, symlinks, tamanhos e hash dos
   arquivos) e só então a origem é removida. Falhas no meio deixam origem,
   marcador e cópia parcial para recuperação; nunca removem a origem antes de
   verificar o destino.
5. **Restauração idempotente:** `RestoreParkedArtifacts` tolera queda em qualquer
   ponto:
   - marcador sem estacionado: limpa o marcador e preserva a origem;
   - estacionado sem origem: move de volta para a worktree;
   - ambos presentes: mescla arquivos únicos, descarta duplicatas idênticas e,
     em conflito de conteúdo, mantém a versão da worktree e preserva a
     estacionada em `arquivo.recovered`, `arquivo.recovered-2`, ...;
   - nenhum dos dois: limpa o marcador sem erro;
   - worktree inexistente: retorna erro mantendo marcador e estacionado.
   A restauração roda no início de `Resume` (incluindo o caminho
   daemon/control), antes de qualquer leitura/escrita de artefatos, e em
   `PrepareRefine`.
6. **Compatibilidade com runs antigas:** `loadReviewCheckpoints` procura, em
   ordem, na worktree, no local estacionado e no espelho do diretório da run.
   `loadReviewState`, `reviewArtifactBytes`, `reviewStateInvalidated`,
   `PrepareRefine`, `diagnose` e `PersistedCILogCandidates` também consideram a
   cópia estacionada. `PrepareRefine` remove checkpoints das três cópias
   consideradas.
7. **Nomes reservados no diretório da run:** `.aiw-run.parked` e
   `.aiw-run.parked.json` são reservados; `mirror` ignora caminhos relativos
   homônimos para não sobrescrevê-los.
8. **JSON com newline final:** o pacote `internal/jsonfile` centraliza
   `Marshal`/`MarshalIndent`/`EnsureTrailingNewline`; todos os escritores JSON
   em arquivo do aiw usam o helper (incluindo `run.json`,
   `review-checkpoints.json`, `review-state.json`, operações, estado, daemon,
   `results.json`, MCP, claude, configedit, draining e restart). O conteúdo JSON
   permanece semanticamente idêntico; apenas uma `\n` final é garantida sem
   duplicar. JSONL de eventos/erros e payloads de rede/stdout mantêm o formato.

## Alternativas consideradas

- **Adicionar `.aiw-run` ao `.gitignore` ou configurar linters do projeto:**
  violaria a restrição de não alterar arquivos versionados do projeto e não
  cobriria ferramentas que não leem `.gitignore`.
- **Mover artefatos para um diretório temporário fora do diretório da run:**
  dificultaria a recuperação determinística após queda; o diretório da run já é
  o local estável da run.
- **Apenas apagar `.aiw-run` durante testes:** perderia artefatos e quebraria
  retomada/checkpoints após interrupção.
- **Reescrever os caminhos dos engines para fora da worktree:** mudaria prompts
  e contratos de artefatos, contrariando o escopo.
- **Acrescentar `\n` manualmente em cada escritor:** sujeito a esquecimentos e
  duplicação; o helper central elimina a classe de erro.

## Consequências

- **Positivas:** `test_commands` não enxerga `.aiw-run` em nenhum estágio; runs
  interrompidas durante testes recuperam artefatos sem perda; checkpoints de runs
  antigas continuam válidos; arquivos JSON gerados pelo aiw terminam com `\n`.
- **Negativas / custos:** movimentação adiciona custo de cópia apenas no caso
  raro de cross-filesystem; conflitos de mesclagem podem gerar arquivos
  `*.recovered[-N]` extras; o diretório da run reserva dois nomes com prefixo
  `.aiw-run.`; `ensureExcluded`/`info/exclude` permanecem como proteção
  secundária.
