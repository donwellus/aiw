# 045 — Stop do daemon pelo CLI e MCP

## Contexto

Havia `aiw daemon start` e `aiw daemon restart`, mas nenhum caminho suportado
para encerrar o processo do daemon. `aiw pause` apenas grava o marcador global
`.aiw/PAUSE` e mantém o processo vivo em idle. Como `daemon restart` reutiliza os
args gravados em `daemon.json`, não havia como aplicar novos valores de
configuração (`--workers`, etc.) sem matar o processo manualmente.

## Decisão

1. Adicionar `aiw daemon stop` e a ferramenta MCP `daemon_stop`, ambos
   compartilhando o pacote `internal/daemonstop`.
2. **Drain (padrão)**: enviar `SIGINT` ao PID, aguardar a saída até `--timeout`
   (default 5m). Se sair no prazo → `drained=true`, `forced=false`, exit 0.
3. **Estouro do drain**: escalonar com `SIGTERM`, aguardar 5s e enviar `SIGKILL`;
   retornar erro não-nil (exit != 0) citando o timeout, mesmo com o processo já
   encerrado.
4. **`--force`**: não aguarda drain; `SIGTERM` imediato, carência de 5s e
   `SIGKILL` se necessário. `forced=true`, `drained=false`.
5. **Idempotência**: sem `daemon.json`, com PID morto, `PID<=0` ou JSON
   corrompido → sucesso (exit 0) e limpeza do estado obsoleto; nunca é erro
   "daemon não está ativo".
6. **Limpeza robusta**: `removeState` remove `daemon.json` mesmo quando
   `control.RemoveDaemonInfo` não removeria (JSON inválido/PID obsoleto), mas
   preserva o estado de um PID divergente vivo (corrida com um daemon novo),
   emitindo `warning`.
7. **Validação de root**: recusar execução a partir de worktree AIW e nomear o
   repositório principal, espelhando o comportamento do start.
8. O MCP exige `confirm=true`, aceita `force`/`timeout_seconds` (10–3600, default
   300) e compartilha a mesma lógica do CLI, sem duplicar sinais/limpeza.

## Consequências

- O fluxo `stop` → ajustar config → `start --workers N` aplica os novos valores;
  `restart` continua reutilizando os args antigos.
- `pause` e `stop` têm papéis distintos: `pause` deixa o daemon idle; `stop`
  encerra o processo.
- O sinal é enviado apenas ao PID do daemon, não ao grupo de processos; parar
  runs filhas é responsabilidade do drain do próprio daemon.
- Um `SIGKILL` não executa o `defer` do daemon, por isso a limpeza é feita pelo
  `stop` via `removeState`.
