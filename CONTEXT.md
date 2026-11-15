# Contexto do projeto (para retomar depois)

Última atualização: 2026-11-09

## Objetivo

Workflow em Go que baixa todos os emails do Gmail, classifica cada um nas
labels configuradas usando o **Claude Haiku 5.5** e aplica as labels no Gmail.

## Decisões tomadas

| Tema | Decisão |
|---|---|
| Linguagem | Go (`github.com/anthropics/anthropic-sdk-go/v2` v2.7.0) |
| Provedor de email | Gmail API, OAuth "Desktop app", escopo `gmail.modify` (lê e rotula, não apaga) |
| Labels por email | Várias (ou nenhuma) |
| Execução | Message Batches API (50% mais barato, assíncrono) |
| Modelo | `claude-haiku-5-5`, effort `low`, `max_tokens` 2048, thinking adaptativo padrão |
| Saída | Structured outputs: JSON schema com `enum` dos nomes das labels → o modelo não inventa labels |
| Corpo do email | `text/plain`, ou HTML convertido para texto; cortado em `max_body_chars` (6000); anexos ignorados |
| Hierarquia | **2 níveis, sem prefixo**: `Pai/Filho` no config vira `Pai › Filho` no Gmail (`label_prefix: ""`) |
| Labels existentes | Reaproveitadas se o nome bater (case-insensitive); a pai é criada se não existir |
| Labels de sistema | Nunca reaproveitadas (SPAM, TRASH, INBOX…); um nome que bata com uma delas dá erro no `apply` |

## Estrutura

```
main.go         CLI: auth, fetch, classify, collect, apply, run, status
config.go       Config YAML, defaults, validação, Version() (hash da config)
store.go        Um JSON por item em data/{emails,results,batches}/ (retomável, escrita atômica)
mime.go         Parse da mensagem Gmail → Email (headers, corpo, latin1 → UTF-8)
gmail.go        OAuth (loopback + PKCE), fetch concorrente com retry, ensureLabels, apply via batchModify
classify.go     Prompt, schema, envio de batches, coleta de resultados, parseLabels
email2_test.go  Testes unitários (MIME, JSON da requisição, parse, versão, validação de nested, store)
config.example.yaml  Exemplo com 16 labels em 2 níveis (o config.yaml é gitignored)
```

Fluxo: `fetch → data/emails → classify (batch) → data/results → apply → Gmail`.

- **Reclassificação:** se labels, descrições, modelo, effort, instructions ou `promptVersion` mudarem, `Version()` muda e o próximo `classify` reclassifica tudo. Labels antigas no Gmail **não** são removidas.
- **Falhas:** erros de requisição no batch → reenviados no próximo `classify`. Recusa, JSON inválido ou `max_tokens` → salvos com `error` e reenviados com `classify -retry-failed`.

## Status

- [x] Código escrito; `go vet` e `go test` passam; o binário compila (`go build -o email2 .`)
- [x] `config.yaml` criado a partir do exemplo (2 níveis, sem prefixo)
- [ ] **Não testado de verdade** contra o Gmail nem contra a API da Anthropic
- [ ] Usuário precisa: criar `credentials.json` (Google Cloud → Gmail API → OAuth Desktop app), `export ANTHROPIC_API_KEY`, ajustar labels/descrições no `config.yaml`, rodar `./email2 auth`
- [ ] Primeiro teste sugerido: `./email2 run -dry-run`, depois `./email2 apply`
- [ ] Nada commitado no git ainda

## Ideias em aberto (oferecidas, não decididas)

1. Chamada real-time de teste com 1 email para confirmar que a API aceita o schema antes do batch completo.
2. Aplicar a label pai automaticamente quando a filha for escolhida (`Financeiro/Faturas` → também `Financeiro`).
3. Comando `email2 labels` que lista as labels existentes no Gmail e gera um trecho de `config.yaml`.
4. Mandar as labels atuais do email ao modelo como contexto.
5. Pular emails que já têm alguma label do usuário.

## Estimativa de custo

Cerca de US$ 2–3 para ~20 mil emails (~2k tokens cada) com o desconto do batch. `./email2 status` mostra os tokens reais.
