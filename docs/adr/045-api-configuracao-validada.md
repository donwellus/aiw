# 045 — API de configuração validada e auditável

## Contexto

O coordinator não conseguia alterar a configuração: qualquer ajuste exigia
edição manual de `.aiw/config.yaml` e o daemon só recarregava após restart.
Expor edição genérica de YAML permitiria alterar segredos, MCPs, engines e
permissões por prompt injection, sem validação nem auditoria.

## Decisão

1. Criar `internal/configedit` como única fronteira de escrita do config. CLI e
   MCP são adaptadores finos; o pacote concentra allowlist, conversão tipada,
   preview, apply, lock, backup e auditoria.
2. Usar allowlist positiva por path. Só campos operacionais são aceitos:
   `delivery.*`, `defaults` operacionais, `workspace.gates.<gate>` conhecidos e
   `stages.<stage>.engine|model` para os estágios conhecidos. `engines.*`,
   `telemetry.*`, `sources.*`, `intake.*`, `default_source`, `defaults.engine`,
   `workspace.default_repo/test_commands/max_test_concurrency/repo_map` e
   segredos são rejeitados estruturalmente.
3. Calcular hash SHA-256 do conteúdo bruto do arquivo, antes de expandir
   `${VAR}`. O arquivo real nunca recebe valores expandidos; a expansão ocorre
   apenas em memória para validação.
4. Redigir `telemetry.public_key`, `telemetry.secret_key` e todos os
   `engines.*.mcp.*.headers` com `<redacted>` em `Get`/`aiw_config_get`.
5. Gerar preview persistido em `.aiw/control/config/previews/<preview_id>.json`,
   com `preview_id` determinístico `cp-<16 hex>`, diff unificado, hashes, runs
   ativas e `restart_required`. O preview expira em 30 minutos, é de uso único e
   não altera o arquivo nem reinicia o daemon.
6. Aplicar com validação prévia, lock exclusivo `apply.lock` (`O_EXCL`), backup
   em `.aiw/control/config/backups/`, escrita atômica (`temp` + `sync` +
   `rename`) e verificação pós-rename com restauração do backup em caso de
   divergência. Cada apply grava auditoria JSON em
   `.aiw/control/config/changes/` com origem, motivo, patch, hashes e resultado.
7. Aplicar sobre `yaml.Node` reutilizando os nós existentes para preservar
   comentários, ordem de chaves e estilo.
8. Registrar `ConfigHash` em `control.DaemonInfo` para detectar divergência
   entre o config do disco e o carregado pelo daemon. Daemons antigos usam
   fallback por `mtime` com tolerância de 1 segundo.
9. Manter o restart separado via `internal/daemonrestart`/`aiw_daemon_restart`.
   O apply nunca reinicia, pausa ou cancela runs; apenas sinaliza
   `restart_required`.
10. Rejeitar config fora da raiz ou sob `.aiw/worktrees/`, inclusive após
    `EvalSymlinks` best-effort. A operação sempre aponta para a raiz principal.

## Consequências

- O coordinator altera operações comuns sem shell/edit, com confirmação humana,
  backup, auditoria e proteção contra concorrência.
- Segredos, MCPs, telemetria, engines, sources e intake continuam exigindo
  edição humana deliberada de arquivo.
- Adicionar um novo campo editável exige atualizar a allowlist e os tipos;
  campos novos não ficam editáveis por acidente.
- A alteração só passa a valer no restart; `restart_required` e o hash do daemon
  deixam isso explícito.
- O preview tem TTL fixo de 30 minutos nesta versão; expirou, é preciso gerar
  outro.
- Lock órfão não é limpo automaticamente; a remoção é manual e documentada.
- O formato de patch é apenas `set`; remoção de chaves e merge genérico ficam
  fora de escopo.

## Nota (2026-12-07, #81)

Com o modelo `tasks`/`codebase`/`delivery.mode` (ADR 053), os campos `tasks.*`,
`codebase.*` e `delivery.mode` **ainda não** estão na allowlist do
`configedit`. Eles continuam rejeitados junto com `sources.*`/`default_source`
legados e `workspace.test_commands`; estender a allowlist é follow-up.
