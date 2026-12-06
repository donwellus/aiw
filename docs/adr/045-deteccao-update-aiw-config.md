# 045 — Detecção read-only de atualização do AIW e do config

## Contexto

O coordinator não sabia se o binário/daemon do AIW em execução estava
atualizado, se o config em disco mudou desde o start do daemon, nem como
distinguir isso do checkout local do projeto. O repositório não possui tags de
release, então não há "latest release" confiável para comparar. Worktrees e
`base_sync` já usam `origin/main`; a `main` local do projeto nunca deve gerar
recomendação de atualização.

## Decisão

1. A referência canônica do AIW é `origin/main` do checkout do AIW. Não há
   detecção de release/tags nesta entrega.
2. A identidade é SHA-1 completo (40 hex). Formas abreviadas servem apenas para
   exibição; ancestralidade só é calculada com commits completos via
   `git rev-list --count`. Update do AIW é estritamente por commit.
3. O checkout do AIW é detectado pelo `go.mod` (`module github.com/donwellus/aiw`)
   no root; senão por `self_update.repo`/`AIW_SELF_REPO`. Sem checkout, o estado
   é `unknown` com motivo.
4. O fetch é obrigatório antes de comparar, com timeout curto de 5s. Quando o
   checkout do AIW é o próprio repositório do projeto, um único fetch é
   reutilizado. Falha de fetch força `unknown`, mesmo que exista `origin/main`
   local (que é exposto apenas como informação).
5. O hash do config é SHA-256 dos bytes crus, calculado uma única vez no start
   do daemon e persistido em `DaemonInfo.config_hash`. O heartbeat reescreve o
   mesmo struct sem recalcular. Daemon antigo sem hash => `config_changed`
   `unknown` até reiniciar.
6. Todo o diagnóstico é tri-estado (`*bool` nulo = `unknown`) e nunca retorna
   erro de domínio: git, rede ou arquivo viram `unknown` + `reason`, sem
   derrubar `aiw_situation`/`aiw_daemon_status`.
7. `origin_main_advanced` compara a `main` local com `origin/main` e é apenas
   informativo; nunca compõe `needs_build`/`needs_restart` nem recomenda `pull`.
8. O sinal `daemon_outdated` é estruturado; `needs_restart` é a agregação
   (`daemon_outdated == true` OU `config_changed == true`).
9. Nenhuma ação automática: sem auto-pull, auto-build, auto-restart, hot reload
   de config ou self-update. Build/install é manual e humano-triggered; restart
   só via `aiw_daemon_restart` com confirmação explícita.

## Revisão (#50) — três identidades independentes

O diagnóstico passa a separar três identidades, antes misturadas no par
`binary_version`/`binary_commit`:

- `coordinator_version`/`coordinator_commit`: processo MCP que serve as tools;
- `binary_disk_version`/`binary_disk_commit`: binário instalado em disco
  (`DaemonInfo.Binary` ou `bin/aiw` do checkout/root);
- `daemon_version`/`daemon_commit`: processo do daemon.

Cada identidade expõe `*_state` (`resolved`/`unknown`, e `inactive` para o
daemon) e `*_reason` quando indisponível. `binary_version`/`binary_commit`
permanecem como aliases depreciados iguais ao coordinator.

A referência de `needs_build`, `aiw_update_available` e `daemon_outdated` passa a
ser o **binário em disco**, não o processo MCP: `needs_build` compara o disco com
`origin/main`, `daemon_outdated` compara daemon com disco e o novo
`coordinator_outdated` compara coordinator com disco. `coordinator_outdated` é
independente e **não** compõe `needs_restart` (reiniciar o daemon não atualiza o
processo MCP; restart do coordinator é decisão humana). `needs_restart` continua
`daemon_outdated == true` OU `config_changed == true`.

A leitura do disco é read-only: apenas `<binary> version` (timeout de 5s) e, para
commits abreviados, `git rev-parse --verify` no checkout. `binary_disk_state`
desconhecido vira `unknown` com motivo e deixa os flags derivados `nil`, sem
fabricar `current`/`outdated`.

## Consequências

- O coordinator e o `aiw doctor` apenas avisam/recomendam, sem executar ações.
- O bloco `update` aparece em `aiw_situation`, `aiw_daemon_status` e
  `aiw_update_status` (read-only).
- Falhas de rede degradam para `unknown` com motivo, preservando o status.
- Mudanças em variáveis referenciadas por `${VAR}` no config não são detectadas
  porque o hash é dos bytes crus (fora de escopo).
