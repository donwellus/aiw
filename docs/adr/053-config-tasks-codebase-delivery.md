# ADR 053 — Config por root: tasks, codebase e delivery.mode

- Status: aceito
- Data: 2026-12-07
- Issues: #81 (parte 1/3)

## Contexto

O `.aiw/config.yaml` carregava dois modelos concorrentes:

- `sources` era um mapa `nome → SourceConfig` e `default_source` escolhia a
  fonte ativa. O mesmo root podia declarar vários aliases `folder` para a mesma
  pasta (ver ADR 015), o que tornava o "root do projeto" implícito e ambíguo.
- `workspace.test_commands` era o único lugar de comandos de teste, lido direto
  pelo pipeline.
- `delivery.pr` (`*bool`) era o único seletor de entrega; não existia
  `delivery.mode`.

Além disso, `internal/eval` montava um `config.Config` em memória sem passar pelo
loader, então a migração/defaults não era reutilizável. Os helpers de teste do
CLI escreviam stdout e stderr no mesmo buffer, o que impedia publicar avisos em
stderr sem poluir saídas `--json`.

A issue #81 entrega apenas a **config**: o gate de delivery continua lendo
`delivery.pr`/`PREnabled()` nesta parte.

## Decisão

1. **Um root = um tasks + um codebase.** O modelo canônico de entrada é:

   ```yaml
   tasks:
     driver: github
     repo: owner/name
     repo_path: ../app

   codebase:
     path: ../app
     remote: origin
     branch: main
     test_commands: ["go test ./..."]

   delivery:
     mode: local   # auto | pr | local | none
   ```

   `SourceConfig`/`sources` não mudam de formato; `Tasks` é um único
   `*SourceConfig`. `workspace.test_commands` continua na struct apenas para a
   migração (nunca é lido em runtime).

2. **`Sources`/`DefaultSource` são projeção interna normalizada de exatamente um
   item.** Registry, taskkey, taskcreate, control, run state e o link
   source-aware do PR (#72/#73) continuam funcionando sem migração ampla.
   `SourceConfig(name)` permanece lookup permissivo; a invariante de um source
   fica em `Normalize`/`Validate`, e `SourceAlias(name)` é o helper estrito do
   `--source`.

3. **`(*Config).Normalize()` reutilizável e idempotente**, chamado por
   `ParseBytes`, pelo caminho de `Load` sem arquivo e por `eval.caseConfig`.
   Ordem fixa:

   ```
   normalizeTasks → normalizeCodebase → normalizeTestCommands
   → normalizeDelivery → applyDefaults → mirrorTasks
   ```

   A projeção é reconhecida por estrutura (`len(Sources)==1`,
   `reflect.DeepEqual(val, *Tasks)` e `DefaultSource` vazio ou igual à única
   chave), nunca recalculando o nome a partir do `driver`. O espelhamento de
   `Tasks` após `applyDefaults` mantém a projeção válida na segunda chamada.
   Warnings são deduplicados por texto em `Config.Warnings`, sem flags privadas
   (configs são copiadas por valor em `eval`).

4. **O `default_source` original é preservado durante a migração.**
   `normalizeTasks` captura `originalDefault` antes de materializar/sobrescrever
   e valida com `checkDefaultSource(original, nome)`. Sem isso, um
   `default_source` divergente passaria silenciosamente e configs sem
   `default_source` ganhariam warning indevido.

5. **`codebase.test_commands` vira o runtime de testes**, via
   `(*Config).TestCommands()`. `workspace.test_commands` é alias legado copiado
   com warning; quando ambos existem, `codebase.test_commands` vence.

6. **`delivery.mode`** é aceito, normalizado (`auto|pr|local|none`) e validado.
   `delivery.merge: delegated` passa a ser aceito (o comportamento de delegated
   fica para #78). O gate atual continua em `Delivery.PR`/`PREnabled()`;
   `delivery.pr` só deriva `Mode` quando o modo é omitido.

7. **`--source` estrito.** Todos os comandos com a flag (`list`, `run`, `work`,
   `daemon`, `daemon start`, `daemon restart`, `sync` e `report` quando a flag é
   usada) resolvem via `SourceAlias` após o load e antes de abrir fonte ou
   produzir side effects. O erro lista o nome válido. `--task` continua
   canônico no `run` (caminho, `id` puro e `source:id`), com o prefixo validado
   contra o source único.

8. **Warnings em stderr.** O CLI imprime cada `Config.Warnings` como
   `aviso: <mensagem>` em `cmd.ErrOrStderr()`; stdout permanece puro para
   `--json`/`--yaml`/`--md`/`--html`. `doctor` lista os warnings com o helper
   `warn` (`warn config: ...`) e não usa a impressão genérica. Helpers de teste
   usam buffers separados (`runCLIStreams`/`executeRootStreams`).

## Tabela de migração

| Legado | Novo | Comportamento |
| --- | --- | --- |
| `sources` com 1 item | `tasks` | Migra preservando a chave original (`folder`, `github`, `alias`…); warning `sources é legado; migrado para tasks (source %q)` |
| `sources` com >1 item | — | Erro `sources com %d itens; um root = um tasks (use um config por projeto)` |
| `tasks` + `sources` divergentes | — | Erro `config ambíguo: tasks e sources definidos; use apenas tasks (um root = um tasks)` |
| `tasks` + `sources` idênticos (projeção) | — | Aceito sem erro; `sources: {}` equivale a ausente |
| `default_source` igual ao tasks | — | Warning `default_source é legado; o tasks deste root é %q` |
| `default_source` divergente | — | Erro `default_source %q não corresponde ao tasks %q; remova default_source` |
| sem `tasks`/`sources` | `tasks.driver: folder` | Materializa `folder` + `./tasks` antes dos defaults; warning `tasks ausente; usando driver folder` |
| `workspace.test_commands` | `codebase.test_commands` | Copia com warning; quando ambos existem e diferem, `codebase.test_commands` vence (warning); iguais não avisam; legado é limpo em memória |
| `delivery.pr: true` | `delivery.mode: pr` | Deriva `pr` com warning |
| `delivery.pr: false` | `delivery.mode: local` | Deriva `local` com warning |
| `delivery.pr` ausente | `delivery.mode: auto` | Default sem warning |
| `delivery.mode` explícito + `delivery.pr` | modo explícito vence | Só avisa quando diverge; consistente não avisa |
| `delivery.merge: delegated` | — | Aceito e validado; sem comportamento nesta parte (#78) |

## Quebra intencional: múltiplas sources por root

Configs com mais de uma source deixam de carregar. Isso remove os aliases
`folder` para a mesma pasta (ADR 015): o claim canônico continua valendo para
runs/claims/estados legados, mas novas configs não podem declarar dois aliases
no mesmo root. Quem precisa de coleta de fontes diferentes usa um config por
projeto/root.

Fixtures em memória (`daemonstart`, `daemonrestart`,
`TestPromptDirectoryPrecedence`, testes de PR) continuam podendo montar várias
sources diretamente e usar `SourceConfig`; apenas o loader/`Validate` impõem a
invariante.

## `--source` estrito, `--task` e `report --source`

- Sem `--source`, o único tasks é usado.
- Com `--source`, o nome precisa bater exatamente; o erro cita o nome válido.
- `--task` aceita caminho, `id` puro e `source:id`; o prefixo inválido falha com
  o mesmo erro de alias.
- `report --source` é **opt-in**: sem a flag o comando não abre, não valida e
  não faz chamadas de rede; com a flag valida o alias e coleta o snapshot.

## Limitações e follow-ups

- `internal/configedit` (D10) fica fora do escopo: `tasks.*`, `codebase.*` e
  `delivery.mode` continuam rejeitados pela allowlist. Estender a allowlist e o
  contrato MCP de `config_apply` é follow-up.
- **Parte 2**: resolução de `codebase.path/remote/branch` na worktree,
  detecção de provider e mudança de `ResolveRepo`/`PromptDirectory`.
  `workspace.default_repo` é mantido como compatibilidade transitória.
- **Parte 3**: gate de delivery por codebase/provider, push local,
  `control/resume` e a decisão PR/local lendo `delivery.mode`.
- `delivery.merge: delegated` só é aceito/validado; o comportamento vem com
  #78.
- A migração do `.aiw/config.yaml` pessoal (não versionado) é feita em memória
  pelo loader, com warnings; o arquivo não é reescrito.
