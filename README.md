# email2

Downloads all your Gmail emails, classifies each one into the labels you
configured using **Claude Haiku 5.5** (through the Message Batches API, 50% cheaper)
and applies the labels in Gmail. An email can get several labels or none.

```
Gmail ──fetch──> data/emails/*.json ──classify (Batches)──> data/results/*.json ──apply──> labels in Gmail
```

Every stage is resumable: whatever is already in `data/` is skipped. Running
again only processes the new emails.

## Setup

1. **Google credentials** (once):
   - In the [Google Cloud Console](https://console.cloud.google.com/), create a project and enable the **Gmail API**.
   - Under *Google Auth Platform → Audience*, add your email as a test user.
   - Under *Clients*, create an OAuth client of type **Desktop app** and download the JSON as `credentials.json` in the project root.
2. **Anthropic key**: `export ANTHROPIC_API_KEY=...` (or `ant auth login`).
3. **Config**: `cp config.example.yaml config.yaml` and edit the labels.
4. **Build and authorization**:
   ```sh
   go build -o email2 .
   ./email2 auth        # opens the browser; saves token.json
   ```

## Usage

```sh
./email2 run -dry-run   # downloads, classifies and shows how many emails would go to each label
./email2 apply          # actually applies in Gmail
./email2 status         # progress, per-label counts, tokens spent
```

Or stage by stage: `fetch`, `classify` (`-no-wait` to not wait for the batch),
`collect -wait`, `apply`.

Batches usually finish in minutes, but can take up to 24h. If you interrupt
`classify`, run `./email2 collect -wait` afterwards.

## How it works

- **Labels**: defined in `config.yaml` with a name + description. The
  description is what the model reads to decide.
- **Structured output**: the response is constrained by a JSON schema to a list
  of the configured names, so the model does not invent labels.
- **Reclassification**: the config produces a "version" (hash of labels,
  descriptions, model, effort, instructions). If you change anything, the next
  `classify` reclassifies everything. Labels already applied in Gmail by old
  versions are **not** removed.
- **Email body**: uses the `text/plain` part (or the HTML converted to text),
  cut to `max_body_chars` characters. Attachments are ignored.
- **Failures**: request errors go back into the next batch automatically;
  refusals/invalid JSON are recorded and resubmitted with `classify -retry-failed`.
- **Gmail scope**: `gmail.modify` (read and label; it cannot permanently delete
  emails).

## License

[MIT](LICENSE)
