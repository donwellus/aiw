# 042 — Start do daemon pelo CLI e coordinator

## Contexto

O coordinator conseguia apenas reiniciar um daemon já ativo. Para começar um
projeto novo era necessário abrir shell e iniciar o processo manualmente.

## Decisão

1. Adicionar `aiw daemon start`, que inicia o daemon em background, destacado,
   com log em `.aiw/daemon.log`.
2. Reutilizar a mesma lógica no MCP via `aiw_daemon_start`.
3. O start:
   - usa o root/config da sessão atual;
   - recusa se já houver daemon ativo;
   - recusa se houver processo registrado com heartbeat expirado;
   - valida source e webhook (webhook apenas GitHub);
   - espera o heartbeat antes de retornar;
   - retorna PID, versão, source, workers, intervalo e log.
4. O MCP exige `confirm=true` e permissão `ask`; o coordinator só inicia após
   pedido explícito do humano.
5. Start não substitui restart: restart continua exigindo daemon ativo e faz
   drain supervisionado.

## Consequências

- O coordinator consegue iniciar o AIW para o repositório em que está rodando.
- Múltiplos projetos continuam exigindo um daemon por root, mas cada
  coordinator pode iniciar o seu.

## Atualização

Desde o ADR 045, `start` e `restart` compartilham o builder de
`internal/daemonstart` (`ResolveOptions` + `BuildArgs`), garantindo a mesma
precedência `override > config > default`. Ver
`docs/adr/045-daemon-restart-config.md`.
