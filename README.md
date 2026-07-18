# Paperless Petra

Manual Go CLI that uses a local/remote LLM to enrich Paperless-ngx documents.

## Quick start

```sh
cp .env.example .env
# edit .env, then export the variables
make build
./bin/petra --dry-run
./bin/petra --apply
./bin/petra --apply-all
```

The default is dry-run. `AI` is the processed marker; field tags such as `AI title` and `AI date` record which metadata Petra changed. The Paperless API token must be supplied through `PETRA_PAPERLESS_TOKEN`.

Petra uses the llama.cpp `llama-server` recipes in the Makefile configured by `PETRA_MODEL_WORKDIR`. The default profile is `gemma-4-12b`; select the slower fallback with `--model qwen3.5-9b`. Run `./bin/petra -h` to see all profiles and flags. Gemma maps to the model Makefile's existing `gema-4-12b` spelling.

The workflow streams eligible documents into a bounded queue and creates one document processor per item. Defaults are `--queue-size 4 --concurrency 1`, matching the server's single inference slot. Keep concurrency 1 until the model target gains parallel slots. `--apply` confirms each proposal; `--apply-all` applies every proposal above the confidence threshold. `--max-chars 12000` keeps the start and end of long OCR text and is the recommended bulk profile.

When `PETRA_MODEL_MANAGED=true`, Petra validates and starts the model target, hides its stdout/stderr in a memory buffer, and waits for `/health`. Model calls use `PETRA_MODEL_REQUEST_TIMEOUT` (default `5m`) independently from the Paperless API timeout. If startup or a model call fails, buffered output is written to `PETRA_MODEL_LOG_DIR` (the current directory by default), and the terminal error prints the exact log path.

See [PLAN.md](PLAN.md) for the full design and [`.env.example`](.env.example) for configuration.

## Architecture

- `clients/paperless` implements paginated Paperless API access and updates.
- `clients/llm` implements the OpenAI-compatible model request.
- `services/llmserver` exposes one server instance with `Start`, `Stop`, `Test`, and `Models`.
- `services/documentanalyzer` owns `Document` and validates LLM proposals without importing Paperless.
- `services/documentprocessor` fetches, analyzes, approves, updates, audits, and AI-tags one document.
- `services/workflow` lists and selects documents, then schedules per-document processors through a bounded worker pool.

Prompts are standard Go templates under `clients/llm/prompts/` and are embedded into the binary. The analyzer asks the model to translate German titles to English while preserving Spanish titles. It includes every existing correspondent and document type in the prompt. A shared catalog reuses exact, case/diacritic-equivalent, or uniquely close names. When the model identifies a genuinely missing sender/issuer or document type, the processor creates it once and makes it available to later prompts; a concurrency lock prevents duplicates. The prompt explicitly forbids treating recipients or document subjects as correspondents.

Use `--reprocess` to include documents already carrying the AI tag, for example when a prompt or metadata policy changes: `./bin/petra --apply-all --reprocess --max-chars 12000`. Combine it with `--min-document-id ID` to resume a policy migration from a known document boundary.

For an inspected low-confidence exception, `--override-title`, `--override-correspondent`, and `--override-document-type` replace inference for one required `--document-id`. Overrides still pass through proposal validation, catalog reuse/creation, audit writing, field tags, and the final AI tag.

## Model benchmark

Run `mise exec -- make benchmark` to compare both models on the same two documents without mutations. Use `--document-id ID` for a specific quality case or change `--max-chars` to compare prompt sizes. The benchmark reports latency, validation, confidence, populated fields, and proposals.

On the current GPU with 12k-character prompts, Gemma averaged **43.7s/document** and Qwen averaged **98.1s/document** on the same two-document sample. Both outputs were valid; Gemma was also more complete on the German reminder sample (five proposed fields versus three). This small sample supports Gemma as the bulk default, while labeled representative documents remain the reliable way to measure semantic quality.
