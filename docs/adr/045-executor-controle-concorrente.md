# 045 — Executor de controle concorrente com lock por run

## Contexto

O executor de operações de controle era single-threaded: `Executor.Run`
claimava uma operação, executava `resume`/`refine`/`merge` de forma síncrona e
só então voltava ao loop. Como uma run retomada ocupa o executor até
pausar/concluir, operações de runs distintas ficavam serializadas mesmo com
vários workers de coleta disponíveis.

O `OperationStore.ClaimNext` já garantia exclusão por operação via
`O_CREATE|O_EXCL`, e o `engine.Limiter` já aplicava `max_concurrency` por engine
para o pool de coleta e o executor (mesmo `Pipeline`/`Runner`). O gargalo era
somente o loop do executor.

## Decisão

1. **`defaults.control_workers`** define quantas operações de controle rodam em
   paralelo. O default é `1` (comportamento anterior); `<= 0` no config é
   normalizado para `1`.
2. **`--control-workers`** no `aiw daemon` e `aiw daemon start`:
   - ausente: usa `defaults.control_workers`;
   - informada com valor `< 1`: erro `--control-workers precisa ser >= 1`;
   - informada com valor `>= 1`: sobrepõe o config.
   O valor resolvido é gravado em `cfg.Defaults.ControlWorkers`, gravado em
   `DaemonInfo.ControlWorkers` e propagado nos `Args` do `daemon start` para que
   `daemon restart` o preserve.
3. **Executor concorrente**: `Executor.Run` sobe `control_workers` goroutines,
   cada uma com seu ticker, executando `ClaimNext` + `execute` de forma
   síncrona. O limite de concorrência é estrutural; não há semáforo extra. O
   teto efetivo é `defaults.workers + control_workers`.
4. **Lease por run em filesystem** (`control/locks`):
   - `locks/global.lock` para `resume_all` (RunID vazio);
   - `locks/runs/<run_id>.lock` para operações por run;
   - `run_id` é validado com `ValidateRunID` antes de compor o caminho.
5. **Aquisição atômica**: `Acquire` faz poda de órfãos, checagem cruzada
   (global × por run) e criação `O_EXCL` sob o mesmo `sync.Mutex`, de modo que
   dois chamadores não obtêm simultaneamente um lease global e um por run. A
   exclusão atômica é intra-processo; coordenação entre daemons fica fora de
   escopo e o arquivo serve para restart/recuperação.
6. **Integração com o claim**: `ClaimNext` mantém o claim `O_EXCL` por
   operação e, em seguida, adquire o lease da run. Se o lease estiver ocupado,
   o claim recém-criado é removido e a varredura FIFO continua, preservando o
   atendimento de outras runs. Operações da mesma run nunca ficam `running`
   simultaneamente.
7. **TTL e renovação**: leases órfãos além de `claim_ttl` (default `2h`) são
   podados; leases em posse do processo (`held`) nunca são podados. Enquanto a
   operação roda, o loop de `watchCancel` renova o lease periodicamente.
8. **`Finish`** libera o lease em `defer`, inclusive quando a escrita do status
   falha. O cancelamento mantém a semântica atual via marcador + `watchCancel`.
9. **FIFO**: cada worker claima a operação `queued` mais antiga e elegível no
   momento. Com múltiplos workers, a ordem de início entre runs distintas pode
   variar; o FIFO garantido é o de seleção/claim.
10. **Observabilidade**: `aiw_situation` expõe `control_workers` em `daemon` e
    `capacity`; `aiw_status` expõe `control_operations` (running/queued, limite
    20) e `control_summary`.

## Consequências

- Runs distintas podem ser retomadas em paralelo conforme `control_workers`.
- A mesma run continua serializada; `resume_all` serializa com todas as runs.
- O limite por engine permanece garantido pelo `engine.Limiter` compartilhado,
  sem mudanças no pipeline.
- Um `resume_all` longo reduz o paralelismo (intencional, pois detém o lease
  global).
- O executor agora cria `control/locks` ao abrir o store; configs sem `Root`
  válido falham mais cedo.

## Atualização #127

O `resume_all` virou fan-out de operações `resume` filhas: o pai mantém o lease
global apenas durante o enfileiramento e termina sem executar runners; cada
filha é claimada e executada normalmente, em paralelo até `control_workers`.
As consequências históricas “`resume_all` serializa com todas as runs” e “um
`resume_all` longo reduz o paralelismo” passam a valer somente para a janela de
enfileiramento.
