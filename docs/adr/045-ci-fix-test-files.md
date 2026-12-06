# 045 — Allowlist de arquivos de suporte a teste no `FIX_TEST`

## Contexto

O guardrail de `FIX_TEST` em `internal/pipeline/ci_fix.go` aceita apenas arquivos
que passam em `isTestFile`, uma heurística de path (`/test/`, `/tests/`,
`/e2e/`, `/__tests__/`, `/fixtures/`, `testdata/`, `.test.`, `.spec.`). Essa
heurística não reconhece arquivos de suporte a teste compilados/executados pelos
testes, como `internal/engine/fake.go` (engine `fake` usado em smoke/evals) e
`scripts/smoke.sh`. O agente de qualidade decide corretamente `FIX_TEST`, mas a
run pausa com `FIX_TEST só pode alterar testes/fixtures; arquivo rejeitado: ...`.

O repositório já tem o padrão de allowlist de checks em
`internal/config/check_pattern.go` (`MatchCheckPattern`) e
`delivery.ci_fix_checks`, incluindo validação sem mutação e teste de `Load` com
config inválida. Esta decisão segue o mesmo desenho.

## Decisão

Adicionar a allowlist opt-in `delivery.ci_fix_test_files`, que amplia — somente
para a decisão `FIX_TEST` — o conjunto de arquivos aceitos pelo guardrail. Sem a
allowlist, o comportamento atual (estrito) é preservado byte a byte. `FIX_CODE` e
`isTestFile` não mudam.

## Semântica de matching

- Paths relativos à raiz do repositório, separador `/`.
- Normalização idêntica para padrão e arquivo: `strings.TrimSpace`,
  `filepath.ToSlash`, remoção de prefixo `./`, `path.Clean` e lowercase. Um valor
  que limpa para `.` é tratado como vazio.
- Case-insensitive, consistente com `isTestFile` e `MatchCheckPattern`.
- Sem semântica de regex: `re:` não é especial e é tratado como literal.
- Literal é igualdade; padrões com `*`, `?` ou `[` usam `path.Match`. Não há
  glob recursivo `**` e `*` não cruza `/`.
- Padrão inválido no matching retorna `false` (nunca entra em pânico).
- A validação da config classifica cada entrada exatamente como o matching e
  rejeita glob malformado com mensagem contendo `delivery.ci_fix_test_files` e o
  padrão ofensor, sem mutar o slice.

## Default estrito

`nil`/vazio significa allowlist desligada: nenhum arquivo extra é aceito. Não há
default em `applyDefaults`.

## Auditoria

Quando `FIX_TEST` aceita ao menos um arquivo via allowlist (e não pela
heurística), o pipeline emite o evento `ci.fix.test_allowlist` uma vez por
rodada, antes dos testes locais, com `files` (apenas os aceitos via allowlist),
`round` e `check`. Não há evento para `FIX_CODE`, allowlist sem match ou arquivo
aceito apenas por `isTestFile`.

## Alternativas descartadas

- **Auto-classificar `fake*`**: ampliaria a superfície sem controle explícito do
  mantenedor.
- **Suporte a regex (`re:`)** na allowlist de arquivos: a issue pede paths/globs;
  regex fica fora para não ampliar a superfície nem criar ambiguidade com
  `delivery.ci_fix_checks`.
- **Rejeitar paths com `..` em vez de normalizar**: `path.Clean` é mais
  previsível para paths de `git diff`.

## Consequências e riscos

- Abrir demais o guardrail é mitigado por allowlist explícita, default estrito e
  proibição incondicional de `.github/workflows/` e `.aiw-run/`.
- Normalização divergente entre validação e matching é mitigada por compartilhar
  a mesma função de normalização e por testes.
- Case-insensitive em paths, embora o Linux seja case-sensitive, segue a
  convenção do repositório.
- Paths que escapam da raiz (`../x`) não casam allowlists relativas normais e são
  rejeitados.
