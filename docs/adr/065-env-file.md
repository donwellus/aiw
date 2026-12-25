# ADR 065 — Arquivo de variáveis de ambiente (`env_file`) para testes e engines

- Status: aceito
- Data: 2026-12-24
- Relacionada a: ADRs 032 (resolução de conflitos), 037 (correção de CI), 047
  (`047-sync-branch-pos-implementacao.md`), 063 (pausa na próxima chamada de
  engine) e 064 (prioridade da fila)

## Contexto

O ambiente de testes e engines era herdado de quem iniciou o daemon. Um
`start`/`restart` feito de outra sessão podia perder variáveis sem aviso, e um
comando de teste que pula testes de banco quando a URL não está definida podia
passar em falso. Definir `VAR=valor comando` no próprio comando de teste quebra
o casamento por prefixo de `allowed_tools`.

A issue pede um campo opcional `env_file` por projeto, lido a cada execução, com
precedência sobre o ambiente herdado, falha explícita, privacidade dos valores e
diagnóstico no `aiw doctor`.

## Decisão

1. **Campo opcional no topo da config.** `env_file` em `.aiw/config.yaml`
   (string, ausente/vazio desliga). O caminho é relativo a `cfg.Root`;
   `Normalize`/`Validate` fazem apenas a validação lexica do caminho
   (rejeitam absoluto e escape como `../fora`), sem ler o arquivo.
   `${VAR}` no config continua expandido pelo `ParseBytes` antes da resolução.
2. **Parser próprio (`internal/envfile`).** Formato restrito:
   - linhas separadas por `\n`, tolerando `\r\n` e última linha sem newline;
   - linhas vazias/whitespace e comentários de linha inteira (`#` no primeiro
     caractere não branco) ignorados;
   - `CHAVE=valor`: chave aparada casando `[A-Za-z_][A-Za-z0-9_]*`; valor é
     tudo após o primeiro `=` preservado literalmente (espaços, `=`, aspas,
     `$`, `#` no meio, barras e espaços finais), sem shell, `export`, aspas,
     escapes, expansão, interpolação ou multilinha;
   - chave duplicada: a última vence; linha sem `=` ou chave inválida invalida
     o arquivo;
   - erros carregam apenas caminho relativo, linha 1-based e chave (truncada
     quando aplicável) — nunca valor, linha crua ou conteúdo; arquivo ausente e
     erro de leitura carregam caminho e causa de sistema.
3. **Snapshot por execução.** No início de cada execução (run nova em
   `runPipeline`, `Resume`, e cada operação de controle que alcança
   engine/testes: `SyncBranch`, `MergeRun`, `MergePR`, `MergeLocal`,
   `PollDelivery`) o preflight lê o arquivo e cria um `executionEnv` imutável
   (snapshot + ambiente efetivo `snap.Env(os.Environ())`) no
   `context.Context`. Chamadas aninhadas reutilizam o snapshot; o `Pipeline`
   compartilhado não guarda estado ambiental entre execuções. Editar o arquivo
   no meio de uma execução não afeta a execução corrente; a próxima relê sem
   reiniciar o daemon. O snapshot não vai para `run.json` nem artefatos.
4. **Precedência e mescla.** O arquivo vence o ambiente herdado; variáveis
   herdadas não citadas permanecem; o ambiente final é deduplicado (last-wins).
   `Pipeline.runTests` recebe `cmd.Env = envEfetivo` (o `/bin/sh -c` recebe o
   ambiente completo) e `callEngineNamed` preenche `engine.Request.Env` com o
   ambiente efetivo. As engines (`claude`, `exec`, `opencode`) usam
   `mergeEnv`/`commandEnv` (last-wins, sem duplicatas); `OPENCODE_CONFIG` interno
   continua vencendo como override reservado. Sem `env_file`, `cmd.Env` e
   `Request.Env` permanecem nil e o comportamento não muda.
5. **Falhas: startup × runtime.**
   - `aiw daemon`, `aiw daemon start` e `aiw daemon restart` (incluindo
     `BuildRestartPlan` usado pelo MCP) validam existência/sintaxe antes de
     qualquer efeito colateral; no restart a validação acontece antes de
     drenar/sinalizar o daemon antigo, que permanece vivo em erro.
   - Em runtime, falha no preflight é `envFileExecutionError` que envolve
     `ErrPaused` e `envfile.ErrEnvFile`: nenhuma engine/teste roda; a run fica
     `paused` com `run.Error` seguro e eventos `env_file.error`/`run.paused`;
     estágios, rodadas, tentativas, conflitos, revisão externa, CI fix e
     orçamento não são incrementados.
   - Em operação de controle, a run alvo fica/continua `paused` e a operação
     falha com o erro claro (`errors.Is(err, envfile.ErrEnvFile)`); o executor
     não engole esse erro em `resume`/`refine`/`rerun`. Sem run alvo, a operação
     apenas falha.
6. **Privacidade e observabilidade.** Logs e eventos nunca contêm valores: no
   sucesso `env_file.loaded` registra apenas `path` relativo e `variables`
   (nomes ordenados); no erro `env_file.error` registra `path`, `line`/`key`
   quando seguros e a mensagem. `run.json`, artefatos, erros, doctor e
   telemetria não recebem valores.
7. **`aiw doctor`.** Com `env_file`, falha (`fail`) se ausente, inválido,
   rastreado pelo git, não ignorado quando a raiz está em repo git, ou com
   bits de leitura para grupo/outros (`mode & 0o044 != 0`, recomendando `0600`).
   Sucesso imprime `ok` com caminho e nomes ordenados, sem valores. Sem
   `env_file` o check é no-op e não altera a saída.
8. **Documentação.** `README.md` e `SECURITY.md` descrevem formato, precedência,
   reload, falhas, doctor e o aviso de que o agente/processos filhos leem os
   valores, não sendo lugar para segredo de produção.

## Exemplo

```yaml
# .aiw/config.yaml
env_file: .aiw/env
```

```text
# .aiw/env (chmod 600, ignorado no git)
DATABASE_URL=postgres://user:pass@localhost:5432/db_test
VALOR_LITERAL=a=b "c" $HOME # não expande
```

## Consequências e limites

- Configs sem `env_file` permanecem válidas e idênticas em comportamento; a
  chave é reconhecida pelo `unknownkeys` via tag `yaml` e sugerida em erros de
  digitação.
- Variáveis são globais para a execução (não por estágio/engine) e o ambiente
  herdado não é limpo/filtrado, apenas sobrescrito. O restante da config não é
  recarregado sem reiniciar o daemon.
- O formato não é compatível com dotenv completo (`export`, aspas, escapes,
  interpolação, multilinha, comentário inline).
- O agente e processos filhos conseguem ler os valores; não é cofre de segredo
  de produção, apenas variáveis de teste/desenvolvimento. Recomenda-se `0600`,
  arquivo fora do git/ignorado e revisão dos valores.
- A validação de caminho é lexical: um symlink dentro da raiz pode apontar para
  fora; o parser lê o alvo e o doctor verifica as permissões do alvo.
- O `env_file` não protege contra o próprio projeto imprimir valores no
  `test.log` da run; o `aiw` em si não registra valores.
- `internal/eval` não participa deste mecanismo.

## Alternativas rejeitadas

- **Herdar `VAR=valor` no `test_commands`:** quebra o casamento por prefixo de
  `allowed_tools` e não cobre engines.
- **Recarregar o daemon para aplicar:** atrito operacional; o snapshot por
  execução resolve o reload sem estado no `Pipeline`.
- **Parser dotenv completo via biblioteca:** escopo e riscos de interpretação
  (shell/expansão/aspas) maiores que o necessário; o formato literal é
  previsível e auditável.
- **Guardar o snapshot em `run.json`:** vazaria valores em artefato e misturaria
  ambiente com estado da run.
- **Validar permissões/git no startup:** bloquearia runs por detalhes
  operacionais; ficam como diagnóstico no `aiw doctor`.
