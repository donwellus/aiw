# 039 — Dependências entre tarefas

## Contexto

As fases de um trabalho às vezes precisam rodar em ordem, mas o AIW só tinha
`aiw:hold` manual. O hold não registra a relação entre tasks, não desbloqueia
sozinho e não aparece como motivo no estado.

## Decisão

1. **Modelo**: `source.Task` e `source.TaskDraft` ganham `depends_on []string`.
   Dependências são resolvidas na mesma source; cross-source fica fora.
2. **GitHub**: o body mantém um bloco gerenciado com seção visível
   `## Dependências` e o marcador
   `<!-- aiw:depends-on #70, #72 -->`. O marcador é a fonte de verdade.
3. **Folder**: `depends_on` no frontmatter YAML.
4. **Satisfação**:
   - GitHub: task `succeeded` ou run com `PRMerged=true`/`status=succeeded`.
     Issue fechada sozinha não satisfaz.
   - Folder: arquivo em `done_dir` ou estado `succeeded`.
   - `failed`, `paused`, `needs_input`, `running`, `queued`, `blocked` e
     `pr_open` não satisfazem.
5. **Bloqueio**: `runner.Collect` avalia o grafo a cada ciclo e grava
   `status=blocked`, `blocked_by` e `blocked_reason` em `state.TaskRecord`.
   Quando a dependência conclui, a task volta a ser candidata automaticamente.
   `--force` não ignora dependências.
6. **Ciclos e ausência**: auto-dependência, ciclos e dependências inexistentes
   bloqueiam com motivo explícito.
7. **Hash**: o bloco gerenciado de dependências não entra no `ContentHash`.
   Editar somente dependências não deve rerodar tasks `needs_input`/`paused`.
8. **Coordinator**: `aiw_prepare_issue`/`aiw_create_issue` aceitam `depends_on`
   e `aiw_set_dependencies` altera a fonte. Além disso, `aiw_set_dependencies`
   persiste o `TaskRecord` local (`depends_on`, `blocked_by`, `blocked_reason` e
   status) de forma atômica e imediata, via `state.Store.Put`, sem esperar a
   próxima coleta; ciclos completos continuam sendo detectados na coleta.
   `blocked` aparece em `aiw_situation` e no report.
9. **Semântica de conclusão**: `done_dir` é o equivalente folder de PR
   mergeado; `succeeded` cobre o caso em que o write-back moveu o arquivo ou
   foi desabilitado.

## Consequências

- Fases sequenciais não precisam mais de `aiw:hold`, embora o hold continue
  disponível para pausa manual.
- O estado local é a fonte de verdade; múltiplos clones/daemons não compartilham
  conclusão de dependências nesta versão.
- O body GitHub ganha um bloco gerenciado; edições humanas dentro da seção
  `## Dependências` podem ser substituídas pela ferramenta.
- O `ContentHash` ignora o bloco para evitar reruns causados apenas por mudança
  de dependência.
