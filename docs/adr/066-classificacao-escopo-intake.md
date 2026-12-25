# ADR 066 — Classificação de escopo no intake e atalho da BOUNDED

- Status: aceito
- Data: 2026-12-25
- Relacionado: [ADR 005](005-intake-e-gates.md)

## Contexto

Toda tarefa percorria a mesma sequência de estágios, mesmo quando a mudança era
pequena e bem delimitada num fluxo existente. O intake já explorava o
repositório e terminava com `DECISION`/`RISK`, mas não influenciava o caminho:
`requirements` sempre chamava o engine de spec e o `spec-validator`.

## Decisão

1. **Contrato do intake**: o arquivo termina com `DECISION:`, `RISK:`,
   `SCOPE:` e `SCOPE_REASON:` nessa ordem. `SCOPE` aceita somente `BOUNDED` ou
   `ARCHITECTURAL`; `SCOPE_REASON` é uma linha livre e, quando `BOUNDED`, cita
   o fluxo existente afetado. `NEEDS_INPUT` também emite `SCOPE`/`SCOPE_REASON`
   (usando `ARCHITECTURAL` na dúvida).
2. **Configuração `intake.scope_mode`**:
   - `off` (default): nada é classificado/persistido, nenhum evento `scope.*` é
     emitido e o fluxo é idêntico ao legado, inclusive para prompts customizados
     sem `SCOPE`;
   - `classify`: classifica, aplica fallbacks e persiste/emite
     `scope.classified`, mantendo `requirements` + `spec-validator`;
   - `shortcut`: além de classificar, habilita o atalho determinístico da
     `BOUNDED`.
   Valor ausente/vazio vira `off` sem warning; valor inválido vira `off` com
   warning de config (sem falhar o load).
3. **Estado e precedência monotônica**: `RunState.Scope` (`ScopeState` com
   `class`, `reason`, `origin`, `mode`, `escalated`, todos `omitempty`) é a
   fonte de verdade do caminho, inclusive em retomadas. A classificação ocorre
   depois do DoR e antes do gate do intake, só sobe de classe:
   - label `aiw:architectural` na tarefa → `ARCHITECTURAL` (origem `label`);
   - `RISK: HIGH` ou label de `intake.risk_labels` → `ARCHITECTURAL` (origem
     `fallback`);
   - `SCOPE` ausente ou inválido → `ARCHITECTURAL` (origem `fallback`);
   - caso contrário usa `SCOPE`/`SCOPE_REASON` do intake (origem `intake`), com
     `SCOPE_REASON` ausente persistindo motivo explícito de fallback.
   O gate humano do intake (`gates.intake`/`RISK`) não muda.
4. **Atalho da `BOUNDED`**: quando `Scope.Mode == shortcut`, `Class == BOUNDED`
   e `!Escalated`, `requirements` executa primeiro o preparo/bloqueio de anexos
   existente, monta `spec.md` deterministicamente a partir de `intake.md` e da
   tarefa (sem inventar requisitos), emite `scope.shortcut`, aplica o gate
   `spec` configurado e marca o estágio `done` — sem chamar engine de
   `requirements` nem `spec-validator`. Fora disso (inclusive `off`, `classify`,
   `ARCHITECTURAL`, escalado ou run legado), o caminho completo é executado.
   `architect`/`plan-validator` e os estágios seguintes não mudam.
5. **Subida única de classe**: `architect.md` e `plan-validator.md` recebem
   `ScopeClass`, `ScopeReason` e `ScopeShortcut` em `prompts.Data` e podem
   emitir `SCOPE_ESCALATE: <motivo>` no `plan.md` ou `plan-review.md`. Quando o
   atalho está ativo, isso promove `Scope` para `ARCHITECTURAL`/`Escalated`
   (origem `plan` ou `plan-validator`), emite um único `scope.escalated`,
   remove `spec.md`, `spec-review.md`, `plan.md` e `plan-review.md` do worktree,
   do diretório da run e de `Artifacts`, reseta `requirements`/`architect` e os
   gates `spec`/`plan`, persiste antes de qualquer novo engine e retoma o mesmo
   run a partir de `requirements`. A rodada do pedido não entra em
   `validation.rejected` nem consome `max_gate_rounds`; pedidos seguintes são
   ignorados.
6. **`refine`**: `PrepareRefine` com `target=spec` em run `BOUNDED` no atalho
   promove para `ARCHITECTURAL` com origem `human`, emite `scope.escalated` e
   reaproveita o reset existente; `PreviewRefine` continua read-only.
7. **Visibilidade**: `run_show` expõe `run.scope`; `situation` expõe `scope`
   na task; o relatório expõe o escopo em JSON/YAML e adiciona coluna/campos em
   tabela/Markdown/HTML somente quando há escopo. Campos opcionais e
   `omitempty` preservam runs antigas e o modo `off`.

## Consequências

Positivas:

- Tarefas `BOUNDED` claras economizam duas chamadas de engine (spec e
  `spec-validator`) sem perder anexos, gates, plano nem validação do plano.
- A decisão fica auditável em `run.json`, `events.jsonl` e nas interfaces de
  leitura, com fallback conservador para `ARCHITECTURAL`.
- O modo `off` é retrocompatível e configs antigas continuam sem warnings.
- A subida no plano/validador/refine recupera o caminho completo no mesmo run,
  sem criar issue ou run nova.

Negativas e riscos:

- Prompts customizados que omitam `SCOPE` caem em fallback `ARCHITECTURAL` nos
  modos que classificam; o modo `off` permanece seguro.
- O label `aiw:architectural` vale para o `run.Task.Labels` carregado no início
  da run/rerun; `Resume` não refaz consulta de rede à fonte.
- A classificação depende do contrato Markdown do intake; `SCOPE_ESCALATE`
  também usa linha de controle textual com parse tolerante.
- Com atalho, a spec derivada é mais enxuta; revisão e plano continuam
  obrigatórios como rede de segurança.

## Alternativas

- **Sempre gerar spec por engine**: simples, porém mantém o custo alto em
  tarefas pequenas.
- **Pular também o plano ou os gates**: reduziria mais custo, mas aumenta o
  risco de mudanças estruturais passarem sem validação; fora do escopo.
- **Rebaixar a classe ou reclassificar na retomada**: mudaria o caminho após
  pausa/crash e tornaria o comportamento dependente da config atual; descartado
  em favor do estado persistido e monotônico.
