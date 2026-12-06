# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

`email2` is a single-package Go CLI (`package main`, flat layout) that downloads all Gmail messages, classifies each one into user-defined labels with Claude Haiku 5.5 through the Message Batches API, and applies the labels in Gmail. The user communicates in Portuguese (pt-BR), but everything in the repo is in English: code, comments, logs, CLI text, errors, the classifier prompt, tests, and docs. Write new project text in English. `CONTEXT.md` holds the design decisions, status, and open ideas. Read it before proposing changes and keep it current.

## Commands

```sh
go build -o email2 .          # build (the binary is gitignored)
go vet ./... && go test ./... # checks; add -race when touching concurrent code
go test -run TestName .       # single test (tests live in email2_test.go)

./email2 auth                 # one-time OAuth (needs credentials.json)
./email2 run -dry-run         # fetch + classify + wait, without applying
./email2 apply                # apply labels to Gmail
./email2 status               # progress, per-label counts, tokens
```

Individual stages: `fetch`, `classify` (`-no-wait`, `-retry-failed`), `collect` (`-wait`), `apply` (`-dry-run`). Every command accepts `-config <file>` (default `config.yaml`). Needs `ANTHROPIC_API_KEY` or an `ant auth login` profile.

## Architecture

Pipeline: `fetch → data/emails/*.json → classify (Batches API) → data/results/*.json → apply → Gmail labels`.

- `main.go`: flag parsing and command dispatch.
- `config.go`: YAML config, defaults, validation. `Config.Version()` hashes labels, descriptions, model, effort, instructions, and `promptVersion`.
- `store.go`: one JSON file per item under `data/{emails,results,batches}/`, written atomically. This is what makes every stage resumable: existing items are skipped.
- `mime.go`: Gmail message to `Email` (headers, text/plain or HTML-to-text body, latin1 to UTF-8).
- `gmail.go`: OAuth loopback + PKCE, `gmailClient` (Gmail service + shared quota-unit limiter; all calls go through `gmailClient.call`), fetch via `errgroup`, `ensureLabels`, and concurrent apply via `batchModify`.
- `classify.go`: prompt, JSON schema, batch submission, result collection, `parseLabels`, and `newClaudeClient` (Anthropic client with a shared rate-limiter middleware).
- `ratelimit.go`: `Retry-After` parsing, jitter, and a context-aware sleep.

Behaviors that span files:
- **Reclassification:** a changed `Config.Version()` makes the next `classify` redo all emails. Bump `promptVersion` when you change the prompt or schema. Old labels already in Gmail are not removed.
- **Failure handling:** request-level batch errors are resent on the next `classify`. Refusals, invalid JSON, and `max_tokens` are saved with an `error` field and resent only with `classify -retry-failed`.
- **Structured output:** the schema's `enum` is the configured label names, so the model cannot invent labels. Multi-label, possibly none.
- **Nested labels:** config `Parent/Child` becomes the Gmail label `Parent › Child` (`label_prefix` is empty). Existing labels are reused when the name matches case-insensitively, and the parent is created if missing. System labels (SPAM, TRASH, INBOX, …) are never reused, so a config name that matches one is an error in `apply`.
- **Scope:** OAuth scope is `gmail.modify`: it reads and labels but never deletes.

## Config and secrets

`config.yaml` (personal labels), `credentials.json`, `token.json`, and `data/` are gitignored. `config.example.yaml` is the tracked template. `config2.yaml` is an untracked alternate config, so pass it with `-config config2.yaml`.

## Project rules (`.claude/rules/concurrency/`)

These are mandatory for any concurrent or API-calling code, and the current code follows them. Keep it that way:
- **Parallelism:** independent I/O runs through `errgroup` with `SetLimit` and a named constant (`cfg.Gmail.Concurrency`, `maxConcurrentApplies`). No fire-and-forget goroutines. Each goroutine writes only to its own result slot. `fetch` deliberately collects per-message errors instead of cancelling the group, so one bad message doesn't abort a large download.
- **Rate limits:** the Gmail limiter is counted in quota units (`gmailUnitsPerSecond`, per-method `gmailCost*` constants), so pass the right cost to `gmailClient.call`. Never call `gc.svc` directly. The Anthropic limiter is middleware in `newClaudeClient`, so it also covers SDK retries. Retries honor `Retry-After`, otherwise use exponential backoff with jitter, bounded by `gmailMaxRetries` and `gmailCallTimeout`.
- Run `go test -race ./...` after touching any of this.
