# Project context (to resume later)

Last updated: 2026-12-27

## Goal

A Go workflow that downloads all Gmail emails, classifies each one into the
configured labels using **Claude Haiku 5.5** and applies the labels in Gmail.

## Decisions made

| Topic | Decision |
|---|---|
| Language | Go (`github.com/anthropics/anthropic-sdk-go/v2` v2.7.0). Everything in the repo (code, logs, CLI text, prompt, docs) is in English. |
| Email provider | Gmail API, OAuth "Desktop app", `gmail.modify` scope (reads and labels, does not delete) |
| Labels per email | Several (or none) |
| Execution | Message Batches API (50% cheaper, asynchronous) |
| Model | `claude-haiku-5-5`, effort `low`, `max_tokens` fixed at the model maximum (128K; the API requires it, not configurable), default adaptive thinking |
| Output | Structured outputs: JSON schema with an `enum` of the label names → the model does not invent labels |
| Email body | `text/plain`, or HTML converted to text; sent in full, no truncation (removed 2026-12-27); attachments ignored |
| Gmail quota | 90 units/s, burst 100 (published limit: 6,000 units per user per minute); `messages.get` with `format=full` costs 60, so `fetch` downloads about 90 emails per minute (updated 2026-12-27) |
| Hierarchy | **2 levels, no prefix**: `Parent/Child` in the config becomes `Parent › Child` in Gmail (`label_prefix: ""`) |
| Existing labels | Reused if the name matches (case-insensitive); the parent is created if missing |
| System labels | Never reused (SPAM, TRASH, INBOX…); a name that matches one is an error in `apply` |

## Structure

```
main.go         CLI: auth, fetch, classify, collect, apply, run, status
config.go       YAML config, defaults, validation, Version() (config hash)
store.go        One JSON per item in data/{emails,results,batches}/ (resumable, atomic writes)
mime.go         Gmail message → Email parsing (headers, body, latin1 → UTF-8)
gmail.go        OAuth (loopback + PKCE), gmailClient (quota-unit limiter + retry with Retry-After), fetch/apply with errgroup, ensureLabels
ratelimit.go    Retry-After, jitter, context-aware sleep
classify.go     Prompt, schema, batch submission, result collection, parseLabels
email2_test.go  Unit tests (MIME, request JSON, parsing, version, nested validation, store)
ratelimit_test.go  Tests for retry/limiter behavior
config.example.yaml  Example with 16 labels in 2 levels (config.yaml is gitignored)
```

Flow: `fetch → data/emails → classify (batch) → data/results → apply → Gmail`.

- **Reclassification:** if labels, descriptions, model, effort, instructions or `promptVersion` change, `Version()` changes and the next `classify` reclassifies everything. Old labels in Gmail are **not** removed.
- **Failures:** request errors in a batch → resubmitted on the next `classify`. Refusal, invalid JSON or `max_tokens` → saved with `error` and resubmitted with `classify -retry-failed`.
- **Prompt language:** the system prompt was translated to English and `promptVersion` bumped to `v2` (2026-12-06), so results from before that are stale and get reclassified on the next `classify`.

## Status

- [x] Code written; `go vet` and `go test` pass; the binary builds (`go build -o email2 .`)
- [x] `config.yaml` created from the example (2 levels, no prefix)
- [x] Scope narrowed to Gmail's Updates category (2026-12-26): `gmail.query: "category:updates"` in `config.yaml`. The query only filters `fetch`; `classify` processes everything already in `data/emails`
- [ ] **Not really tested** against Gmail or the Anthropic API
- [ ] User needs to: create `credentials.json` (Google Cloud → Gmail API → OAuth Desktop app), `export ANTHROPIC_API_KEY`, adjust labels/descriptions in `config.yaml`, run `./email2 auth`
- [ ] Suggested first test: `./email2 run -dry-run`, then `./email2 apply`

## Open ideas (offered, not decided)

1. A real-time test call with 1 email to confirm the API accepts the schema before the full batch.
2. Apply the parent label automatically when the child is chosen (`Finance/Invoices` → also `Finance`).
3. An `email2 labels` command that lists the existing Gmail labels and generates a `config.yaml` snippet.
4. Send the email's current labels to the model as context.
5. Skip emails that already have some user label.

## Cost estimate

About US$ 2–3 for ~20k emails (~2k tokens each) with the batch discount. `./email2 status` shows the real tokens.
