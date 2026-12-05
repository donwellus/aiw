# 044 — Contrato de entrega local e remota

## Contexto

`delivery.merge` só era aplicado quando a run criava PR. Runs GitHub sem `--pr`
e runs folder terminavam `succeeded` apenas com uma branch local, e o
`close_on_done` permitia manter a issue aberta mesmo após o AIW considerar a
task concluída.

## Decisão

1. `delivery.pr` é configuração, default `false`; `--pr` deixa de existir.
2. `delivery.pr:true` só afeta GitHub. Folder ignora PR.
3. `delivery.merge` é `manual` ou `auto`.
4. Folder e GitHub `pr:false` usam entrega local:
   - commit da branch;
   - integração da `main` na branch;
   - resolução de conflitos e testes;
   - `manual` pausa em `manual_review`, sem done;
   - `auto` faz fast-forward da `main`, depois done.
5. GitHub `pr:false` exige push e verificação de `origin/main` antes de done.
   Falha de push mantém a `main` local avançada e a run pausada em
   `push_failed`, sem done.
6. GitHub `pr:true` mantém PR/CI/merge remoto e `Closes #N`.
7. `close_on_done` foi removido: `done` é terminal e sempre conclui a fonte.
   O fechamento GitHub é idempotente.
8. `aiw_merge` unifica merge de PR e integração local.
9. `aiw_diff` expõe o diff para revisão manual.
10. Se a `main` avançar durante revisão e o diff mudar, a run pausa novamente
    para revisão.

## Consequências

- Uma run não termina `succeeded` apenas com branch local no GitHub.
- Folder só move para `done_dir` após integração.
- Push da `main` é obrigatório para concluir GitHub sem PR; é local-only apenas
  quando a fonte não é remota.
- Branch protection pode exigir `delivery.pr:true`.
