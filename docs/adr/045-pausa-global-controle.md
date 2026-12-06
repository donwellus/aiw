# ADR 045 — Pausa global cobre operações de controle

- Status: aceito
- Data: 2026-12-05

## Contexto

A pausa global é representada pelo marker `.aiw/PAUSE` e era consultada pelo
pool de coleta do daemon e por guards síncronos de CLI/MCP, mas não pelo
executor da fila de controle. Operações assíncronas `resume`, `resume_all`,
`rerun`, `refine` e `merge` continuavam sendo executadas durante a pausa global,
podendo iniciar ou retomar runs e fazer merge enquanto o operador esperava o
fluxo parado.

Além disso, `resume_all` limpava `.aiw/PAUSE` incondicionalmente ao executar, o
que poderia apagar uma pausa reativada durante a operação.

## Decisão

1. **Gate no executor**: o executor de controle consulta `pause.Active` antes
   de `ClaimNext`. Enquanto a pausa global estiver ativa, nenhuma operação é
   claimada e todas permanecem `queued`, sem `StartedAt`/`FinishedAt`, sem arquivo
   `.claim` e sem erro. O ticker de ~1s continua vivo, então a remoção do marker
   libera a fila no mesmo processo, sem restart do daemon.
2. **Cobertura uniforme**: todas as ações do executor (`resume`, `resume_all`,
   `rerun`, `refine`, `merge`) são contidas, sem allowlist. Operações já
   `running` quando a pausa é ativada não são interrompidas; `cancel` continua
   disponível.
3. **`resume_all` sem limpeza implícita**: `runResumeAll` deixa de chamar
   `pause.Clear` e de emitir `cleared_pause`. A liberação passa a ser
   responsabilidade exclusiva de `unpause` (CLI/MCP) ou do caminho síncrono
   explícito `aiw resume --all`. Isso evita apagar uma pausa reativada durante a
   execução.
4. **Divisão CLI × MCP**: o CLI `aiw resume <run-id>` permanece síncrono e
   bloqueado durante a pausa, agora citando `aiw unpause`. O MCP `aiw_resume`
   (run único ou `all=true`) enfileira a operação mesmo com pausa ativa; ela fica
   retida até `aiw_unpause`.
5. **Contrato de observabilidade**: `aiw_situation` e `aiw_status` expõem um
   bloco top-level `control` com `paused`, `retained_count` e
   `retained_operations` (somente `queued` quando pausado, ordenadas por
   `requested_at` e depois `operation_id`, com motivo
   `pausa global ativa (.aiw/PAUSE)`). Lista sempre presente, vazia em vez de
   `null`, e erro de leitura do store degrada para bloco vazio.
6. **Telemetria**: o executor recebe `telemetry.Client` e emite transições
   edge-triggered `control.paused` e `control.resumed`, com um evento por
   operação retida/liberada. `control.resumed` é emitido antes do claim para
   registrar `status == "queued"`.

## Consequências

Positivas:

- A pausa global passa a parar de fato o fluxo de controle, sem perder, falhar
  ou cancelar operações.
- Liberação automática no mesmo processo ao remover `.aiw/PAUSE`.
- Retenção observável e auditável via bloco `control` e telemetria.

Negativas e riscos:

- `resume_all` assíncrono deixa de limpar a pausa implicitamente; caminhos
  explícitos (`unpause`, `aiw resume --all`) passam a ser necessários.
- Operações `running` na ativação da pausa seguem até terminar.
- Novos enfileiramentos durante pausa já ativa não geram novo trace (apenas
  transições); a observabilidade cobre via bloco `control` derivado.
