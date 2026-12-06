# ADR 051 — Instalador genérico de coordinator por client

- Status: aceito
- Data: 2026-12-06
- Issue: 60 — Instalador genérico de coordinator: `aiw install <client>` (target OpenCode)

## Contexto

A instalação do coordinator nasceu acoplada a um único client e a um grupo de
comando dedicado no CLI. Esse grupo chamava diretamente
`internal/opencode.Install`, e os assets, templates, caminhos, versão do
coordinator, renderização do `opencode.jsonc` e a inspeção usada pelo `doctor`
também viviam em `internal/opencode`. Não existia contrato comum, então
adicionar o client `claude` exigiria duplicar dispatch, validação de flags e
formatação de saída no CLI.

A instalação já era **client-only**: gravava apenas os assets do client, não
carregava `.aiw/config.yaml` e não iniciava daemon nem engine.

A decisão de produto desta rodada consolidou a instalação em uma única entrada,
`aiw install <client>`, e removeu o caminho legado de instalação via OpenCode
sem alias, sem campo `Deprecated` e sem período de depreciação. A entrada
canônica passa a ser `aiw install opencode`; qualquer variante do caminho antigo
falha como comando desconhecido.

O diretório `docs/adr/` não tem índice e o número 050 já está ocupado por dois
arquivos (`050-prompts-customizados.md` e `050-status-failed-visivel.md`), por
isso este ADR usa o número 051.

## Decisão

### 1. Comando e flags

- `aiw install <client>` exige exatamente um client posicional. Zero
  argumentos, mais de um argumento ou client desconhecido retornam erro com a
  lista ordenada de targets disponíveis (`opencode` nesta issue).
- `aiw install opencode` instala os três assets do target OpenCode com o mesmo
  conteúdo e a mesma saída textual da primeira execução do caminho legado.
- `--root` permanece a flag persistente do CLI e aponta o projeto alvo. O
  comando usa esse valor cru, sem canonicalização de raiz de worktree.
- `--global` instala nos caminhos globais do target e ignora `--root`. No target
  OpenCode: `~/.config/opencode`.
- `--force` sobrescreve os arquivos gerenciados divergentes.
- Não existe flag `--binary`: o binário usado no MCP é `Options.Binary` quando
  fornecido (testes), ou `os.Executable()` com fallback `"aiw"` (CLI).
- O comando é client-only: não chama `opts.load()`, não valida
  `.aiw/config.yaml` e funciona em um root sem `.aiw/`.

### 2. Contrato de target em `internal/install`

O pacote `internal/install` concentra o contrato comum e **não** importa
`internal/opencode`:

```go
type Options struct {
    Global bool
    Force  bool
    Binary string
}

type Target interface {
    Name() string
    Install(ctx context.Context, root string, opts Options) (Result, error)
    Inspect(ctx context.Context, root string, opts Options) (Status, error)
}
```

A assinatura de instalação é `Install(ctx, root, options)`: `ctx` para
cancelamento, `root` como parâmetro explícito e `options` com `Global`, `Force`
e `Binary`. A inspeção equivalente é `Inspect(ctx, root, options)`.

`Result` descreve o resultado por arquivo gerenciado:

- `Files []FileResult`, com `Kind` (`agent`, `instructions`, `config`),
  `Label` humano (`agente`, `instruções`, `config`), `Path`, `Changed` e
  `Preserved`;
- `Message` (mensagem final), `Hint` (linha opcional, como `commite ...`) e
  `AlreadyCurrent` (config existente byte a byte idêntico).

`Status` descreve a inspeção usada pelo `doctor`: `Path`, `Installed`,
`Version`, `ExpectedVersion` e `Current`.

### 3. Registro e dispatch

`Registry` indexa os targets por `Name()`. `Names()` retorna a lista ordenada e
estável usada em help e mensagens de erro; `Get` busca por nome e rejeita nome
vazio/desconhecido; `ClientError` valida zero, um ou mais argumentos; e
`Install`/`Inspect` despacham para o target resolvido.

O registro é montado em um único ponto no CLI (`installTargets()` em
`internal/cli/install.go`), compartilhado pelo comando `install` e pelo
`doctor`. Adicionar o target `claude` na issue dependente exige apenas a nova
implementação e sua inclusão nesse registro, sem alterar a lógica central de
dispatch.

### 4. Target OpenCode

`internal/opencode` passa a ser uma implementação de `Target` com
`Name() == "opencode"`, reaproveitando:

- os templates embutidos `templates/agents/aiw-coordinator.md`,
  `templates/aiw-agents.md` e `templates/opencode.jsonc`;
- `CoordinatorVersion = "10"` e o marcador `<!-- aiw-coordinator: v10 -->`;
- `paths(root, global)` (projeto: `<root>/.opencode` e `<root>/opencode.jsonc`;
  global: `~/.config/opencode` e `~/.config/opencode/opencode.jsonc`);
- `renderConfig`, `instructionsRef`, `commentVersion` e a lógica de binário do
  MCP;
- a inspeção do coordinator e a versão esperada.

O conteúdo funcional dos templates e a matriz de permissões V2 de Plan/Build
não mudam. O target `claude` é apenas planejado nesta issue: nenhum asset ou
comportamento do `claude` é implementado.

### 5. Arquivos tocados e não tocados

Arquivos gerenciados e tocados pelo target OpenCode:

- `<root>/.opencode/agents/aiw-coordinator.md`;
- `<root>/.opencode/aiw-agents.md`;
- `<root>/opencode.jsonc`.

No modo `--global`, os equivalentes em `~/.config/opencode`:
`agents/aiw-coordinator.md`, `aiw-agents.md` e `opencode.jsonc`.

Arquivos e áreas **não** tocados:

- `CLAUDE.md` e `AGENTS.md` (existentes permanecem idênticos; ausentes
  continuam ausentes);
- `.aiw/config.yaml` e todo o diretório `.aiw/` (nenhum `daemon.json`, nenhuma
  operação de controle, nenhum daemon iniciado ou reiniciado);
- engine, defaults, sources, telemetria e MCP do engine;
- qualquer arquivo não gerenciado pelo target.

### 6. Idempotência, preservação e `--force`

Sem `--force`:

- agente ou instruções existentes com conteúdo divergente: erro explícito
  mencionando o path e orientando `--force`, sem sobrescrever;
- `opencode.jsonc` existente divergente: preservado sem erro, com aviso
  orientando `--force` (`Preserved` no resultado);
- conteúdo idêntico: idempotente, sem reescrita desnecessária, com
  `Changed=false` e `AlreadyCurrent=true` para o config.

Com `--force`, os arquivos gerenciados divergentes são substituídos pelo
conteúdo gerado.

Não há merge semântico de JSONC nesta versão: a preservação é em nível de
arquivo, não de chaves. Também não há `uninstall`, migração de config legado,
auto-update ou instalador de shell completion.

### 7. `aiw doctor`

O `doctor` obtém o target `opencode` pelo registro compartilhado e chama
`Inspect` do contrato, sem referenciar o pacote de implementação diretamente.
As mensagens continuam reportando coordinator ausente, sem versão e
desatualizado, agora apontando para `aiw install opencode` (e
`aiw install opencode --force` quando aplicável). Nenhuma verificação do
`claude` entra nesta issue, para evitar warnings falsos.

### 8. Entrada única

`aiw install opencode` é a única forma de instalar o coordinator. O caminho
legado de instalação via OpenCode foi removido por completo: não há alias, não
há campo `Deprecated`, não há aviso de depreciação e não há menção ao comando
antigo no código ou na documentação.

## Consequências

Positivas:

- O dispatch e as mensagens de erro ficam centralizados e testáveis com um
  target fake, sem depender do OpenCode.
- A issue do `claude` não precisará alterar a lógica central de dispatch.
- O CLI deixa de importar detalhes internos do pacote OpenCode para formatar a
  saída e para o `doctor`.
- A separação install (client) x config/engine continua explícita.
- A semântica de idempotência e preservação fica documentada e coberta por
  testes, incluindo o que **não** é tocado (`CLAUDE.md`, `AGENTS.md`,
  `.aiw/config.yaml`, `.aiw/`).

Negativas e riscos:

- Remover o caminho legado quebra usuários acostumados com ele; a mitigação é
  documental (README, `docs/coordinator.md` e este ADR) e foi aceita pela spec.
- A paridade textual exige que o formatador replique comportamentos legados
  pouco intuitivos (config idêntico exibido como `preservado`).
- `Result` é uma abstração nova; qualquer campo extra específico de target deve
  caber em `Files`/`Message`/`Hint` para não vazar dependências.
