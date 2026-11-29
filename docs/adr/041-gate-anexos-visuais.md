# 041 — Gate de anexos visuais sem falsos positivos

## Contexto

O gate de `requirements` tratava a palavra `screenshot` como referência visual
obrigatória. Issues sobre testes de regressão visual passavam a exigir uma
imagem que não existe, mesmo com intake `READY` e resposta humana dizendo que
não havia referência. Reescrever a issue não resolve porque o gate também lê
comentários e o termo aparece em código/testes.

## Decisão

1. **Classificação mais precisa** em `source.MentionsVisualRequirement`:
   - remover blocos/inline code antes da detecção;
   - exigir frases fortes (`wireframe`, `mockup`, `conforme desenho`, `imagem
     de referência`, etc.);
   - `screenshot` só conta quando há contexto visual, e não quando está em
     contexto de teste (`baseline`, Playwright, regressão visual);
   - respeitar negação explícita (`não há imagem de referência`).
2. **Waiver auditável**: o marcador
   `<!-- aiw:visual-reference:none -->` em descrição/comentário dispensa apenas
   o gate de “referência visual sem anexo”. Imagens reais ainda precisam ser
   baixadas; falhas de download continuam bloqueando.
3. **Decisão do coordinator**: `aiw_ignore_visual_reference` valida que a run
   está `needs_input` em `requirements` por anexo, publica o marcador via
   comentário e enfileira rerun. Permissão `ask`.
4. **Coordinator**: deve reconhecer terminologia de teste e não pedir upload
   nesse caso; usa o waiver após confirmação humana. Referências visuais reais
   continuam exigindo imagem.

## Consequências

- Issues de testes de regressão visual não exigem screenshots artificiais.
- O waiver fica no histórico da issue e vale para reruns futuros.
- O mecanismo não mascara imagens reais ausentes ou URLs quebradas.
- Novas heurísticas de termos visuais devem considerar código, negação e
  contexto de teste.
