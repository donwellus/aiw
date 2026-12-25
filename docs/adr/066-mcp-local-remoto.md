# ADR 066 — MCP local e remoto configurável por engine

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADR 012 (MCP Linear para agentes)

## Contexto

A ADR 012 definiu MCP opcional por engine apenas para servidores remotos (`url` + `headers`) em `engines.<name>.mcp.<server>`, renderizados em `.aiw/mcp/<engine>-claude.json` e `.aiw/mcp/<engine>-opencode.json` com permissão `0600`. O uso de servidores MCP locais (transporte stdio, `command`/`cwd`/`environment`) exigia configuração manual fora da gestão do AIW, sem validação estrutural no carregamento nem redação dos segredos de `environment` nos caminhos de config/logs/erros.

## Decisão

1. Estender `MCPServerConfig` com `type`, `command []string`, `cwd`, `environment map[string]string`, mantendo `url`, `headers` e `enabled`.
2. Inferir `type` quando omitido: `remote` se houver `url`, `local` se houver `command` sem `url`; configuração ambígua (`url` + `command`), sem nenhum dos dois, ou com campos do outro tipo é inválida. `type` explícito é normalizado (trim/minúsculas) e aceita apenas `remote`/`local`.
3. Validar MCP em `Config.Validate()` com erro determinístico contendo engine, servidor, campo e motivo, nunca valores sensíveis; `enabled:false` continua ignorando a renderização, mas a estrutura é validada quando presente.
4. Renderizar:
   - Claude remoto: `type:http`, `url`, `headers`; local: `type:stdio`, `command: command[0]`, `args: command[1:]`, `env`, `cwd`.
   - OpenCode remoto: `type:remote`, `url`, `oauth:false`, `codemode:false`, `headers`; local: `type:local`, `command` (array), `cwd`, `environment`.
   - Manter `--mcp-config`/`mcp__<server>` e `OPENCODE_CONFIG`/permissão `<server>_*`, arquivos em `.aiw/mcp/` (`0700`/`0600`).
5. Redação: `configedit.Get` redige `headers` e `environment` com `RedactedMarker`; erros, avisos, logs, eventos e prompts não interpolam valores. Segredos ficam apenas no arquivo `.aiw/mcp/*.json` com `0600`.
6. O AIW não inicia nem supervisiona o processo MCP local; apenas valida/renderiza e o engine client executa `command` com `cwd`/`environment`.

## Consequências

Positivas:

- Servidores MCP locais passam a ser declarados e versionados no config do AIW, com validação antecipada e renderização consistente entre Claude e OpenCode.
- Compatibilidade integral com a configuração remota existente da ADR 012.
- Segredos de `headers`/`environment` protegidos por redação em config/logs/erros e por permissão `0600`.

Negativas e riscos:

- A validação estrutural não garante que o binário/command exista; falhas de execução aparecem no engine client.
- O formato de renderização pode evoluir com mudanças de schema do Claude/OpenCode; coberto por testes de regressão.
- Servidores locais executam código arbitrário no host por decisão do usuário; o AIW não restringe permissões além das já concedidas ao engine.

## Alternativas

- **Apenas remoto (status quo):** mantém configuração local fora do AIW e sem redação/validação; descartado.
- **Iniciar/supervisionar servidores locais no AIW:** aumentaria escopo e superfície de segurança; descartado nesta fase (o engine client já é o cliente MCP).
- **Sobrescrever a ADR 012:** perderia o registro da decisão anterior; optou-se por nova ADR 066 referenciando a 012.
