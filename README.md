# email2

Baixa todos os seus emails do Gmail, classifica cada um nas labels que você
configurou usando o **Claude Haiku 5.5** (via Message Batches API, 50% mais barato)
e aplica as labels no Gmail. Um email pode receber várias labels ou nenhuma.

```
Gmail ──fetch──> data/emails/*.json ──classify (Batches)──> data/results/*.json ──apply──> labels no Gmail
```

Cada etapa é retomável: o que já está em `data/` é pulado. Rodar de novo só
processa os emails novos.

## Setup

1. **Credenciais do Google** (uma vez):
   - No [Google Cloud Console](https://console.cloud.google.com/), crie um projeto e ative a **Gmail API**.
   - Em *Google Auth Platform → Público-alvo*, adicione seu email como usuário de teste.
   - Em *Clientes*, crie um OAuth client do tipo **Desktop app** e baixe o JSON como `credentials.json` na raiz do projeto.
2. **Chave da Anthropic**: `export ANTHROPIC_API_KEY=...` (ou `ant auth login`).
3. **Config**: `cp config.example.yaml config.yaml` e edite as labels.
4. **Build e autorização**:
   ```sh
   go build -o email2 .
   ./email2 auth        # abre o navegador; salva token.json
   ```

## Uso

```sh
./email2 run -dry-run   # baixa, classifica e mostra quantos emails iriam pra cada label
./email2 apply          # aplica de fato no Gmail
./email2 status         # progresso, contagem por label, tokens gastos
```

Ou etapa por etapa: `fetch`, `classify` (`-no-wait` para não esperar o batch),
`collect -wait`, `apply`.

Batches geralmente terminam em minutos, mas podem levar até 24h. Se você
interromper o `classify`, rode `./email2 collect -wait` depois.

## Como funciona

- **Labels**: definidas no `config.yaml` com nome + descrição. A descrição é o
  que o modelo lê para decidir.
- **Saída estruturada**: a resposta é restrita por JSON schema a uma lista dos
  nomes configurados, então o modelo não inventa labels.
- **Reclassificação**: a config gera uma "versão" (hash de labels, descrições,
  modelo, effort, instructions). Se você mudar algo, o próximo `classify`
  reclassifica tudo. Labels já aplicadas no Gmail por versões antigas **não** são
  removidas.
- **Corpo do email**: usa a parte `text/plain` (ou o HTML convertido em texto),
  cortado em `max_body_chars` caracteres. Anexos são ignorados.
- **Falhas**: erros de requisição voltam para o próximo batch automaticamente;
  recusas/JSON inválido ficam registrados e são reenviados com `classify -retry-failed`.
- **Escopo do Gmail**: `gmail.modify` (ler e rotular; não consegue apagar emails
  permanentemente).

## Licença

[MIT](LICENSE)
