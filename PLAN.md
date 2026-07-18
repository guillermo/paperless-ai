# Paperless Petra — implementation plan

## Goal

Build a manually-run Go CLI that connects to a Paperless-ngx instance, finds documents that do not have the `AI` tag, asks the local LLM service to interpret each document, and applies approved metadata updates back to Paperless.

The first version should be safe to run repeatedly, auditable, and conservative: it must never overwrite uncertain metadata or create follow-up actions without an explicit user decision.

## Working assumptions

- The Paperless instance is reachable over HTTP(S) and exposes its REST API.
- Credentials come from environment variables; no credentials are committed to the repository.
- Paperless authentication uses an API token supplied through the environment.
- `AI` is the canonical processed marker. A document with this tag is excluded from future runs.
- Field tags record which metadata Petra changed: `AI date`, `AI title`, `AI correspondent`, `AI document type`, and future function-specific tags.
- Paperless' existing OCR text is the primary input. Image understanding/OCR is a fallback capability, not part of the initial critical path.
- The model server runs on a different machine with a GPU. Petra communicates with it over a configurable HTTP endpoint.
- “Follow-up” means a proposed action associated with the document, initially stored in Petra's local state and shown in the terminal for approval. Sending email, creating calendar events, or mutating external task systems are out of scope for v1.

## Proposed user flow

1. Load and validate configuration from the environment.
2. Verify the API token and ensure the canonical and field tags exist.
3. Resolve the `AI` tag ID and fetch documents that do not contain it, using pagination.
4. For each document, fetch its full metadata and OCR content; optionally download the original/archive PDF to a temporary directory when configured or when text quality is insufficient.
5. Ensure the configured model process is healthy, starting it through the configured Makefile target when process management is enabled.
6. Send a bounded document representation to the model with a strict JSON schema.
7. Validate the model result: known IDs only, valid ISO date, confidence/reasoning present, and no unsupported fields.
8. In dry-run mode, show the proposed changes and follow-up question without changing Paperless.
9. In apply mode, ask for confirmation per document or in a review batch.
10. Apply only confirmed, non-empty changes. Add the corresponding `AI <field>` tags for fields actually changed, then add the `AI` tag last as the idempotency marker.
11. Persist an audit record containing document ID/checksum, model, prompt/schema version, proposal, decision, and Paperless update result.
12. Print a summary of processed, skipped, failed, and awaiting-review documents.

## Architecture

```text
cmd/petra                    flags, configuration, event rendering
clients/paperless            pagination, tag management, metadata updates
clients/llm                  OpenAI-compatible inference transport
services/llmserver           Start, Stop, Test, Models; buffered process logs
services/documentanalyzer    Document domain and Paperless-independent LLM analysis
services/documentprocessor   one-document analysis, approval, update, audit, and tagging
services/workflow            pagination, selection, and bounded worker scheduling
```

The workflow streams paginated eligible documents through a bounded queue and instantiates a document processor for each selected item. The processor calls the analyzer and Paperless client. A shared locked metadata catalog reuses similar correspondents/types and creates genuinely missing ones once. The analyzer calls only the LLM abstraction, treats the correspondent as the sender/issuer rather than recipient, and requires German titles to be translated to English while Spanish titles stay in Spanish.

Keep the Paperless client and model client behind interfaces so tests can use fakes. Use `context.Context` and explicit timeouts on every network operation.

The application is intended to run on the GPU workstation, not on the current CPU-only machine. The model host's existing Makefile remains the source of truth for model paths, quantization, GPU flags, and ports. Petra may either connect to an already-running model endpoint or launch a configured `make <target>` process, wait for its health endpoint, and terminate it on exit. If model process management is enabled but the configured command or health check is unavailable, Petra must fail before processing any documents.

## Metadata proposal

The model should return a versioned object similar to:

```json
{
  "title": "string or null",
  "document_date": "YYYY-MM-DD or null",
  "correspondent_name": "string or null",
  "document_type_name": "string or null",
  "follow_up": {
    "required": true,
    "summary": "string",
    "due_date": "YYYY-MM-DD or null",
    "question": "string"
  },
  "confidence": 0.0,
  "evidence": ["short quoted snippets or page references"]
}
```

Petra resolves correspondent and document type names against existing Paperless objects. It must not invent new objects in v1. If a match is ambiguous, leave the field unchanged and ask for a decision. The source date should update Paperless' `created`/document date only when explicitly extracted with sufficient confidence; the ingest date must never be replaced accidentally.

## Configuration

Initial environment contract:

- `PETRA_PAPERLESS_URL` — base URL, including scheme.
- `PETRA_PAPERLESS_TOKEN` — API token; do not log it.
- `PETRA_AI_TAG` — defaults to `AI`.
- `PETRA_AI_FIELD_TAGS` — configurable field-to-tag mapping, defaulting to `date=AI date,title=AI title,correspondent=AI correspondent,document_type=AI document type`.
- `--model` — hardcoded chat profile: `gemma-4-12b` (default) or `qwen3.5-9b`; choices are listed by `-h`.
- `PETRA_MODEL_URL` — llama.cpp `llama-server` OpenAI-compatible endpoint on the GPU workstation.
- `PETRA_MODEL_WORKDIR` — directory containing the model-host Makefile/project.
- `PETRA_MODEL_HEALTH_URL` — endpoint used to confirm readiness.
- `PETRA_MODEL_LOG_DIR` — destination for buffered model output when startup or runtime fails.
- `PETRA_MODEL_MANAGED` — whether Petra validates and starts/stops the selected Make target.
- `PETRA_STATE_PATH` — local audit database/file.
- `PETRA_DRY_RUN` — defaults to true until explicitly disabled.
- `PETRA_MAX_DOCUMENT_CHARS`, `PETRA_REQUEST_TIMEOUT`, and `PETRA_MODEL_REQUEST_TIMEOUT` — document, Paperless API, and model-call safety/resource limits.

The CLI schedules per-document processors using `--queue-size` and `--concurrency`. The current model server has one inference slot, so concurrency 1 is the measured reliable default. `--apply-all` bypasses per-document confirmation and must be used only after a dry run.

`--reprocess` includes documents already marked with the AI tag. Use it after changing prompt or metadata-resolution policy so prior documents can receive newly created/reused correspondents and document types.

Redact the API token and model credentials from logs and error messages.

## Model strategy

Phase 1 uses Paperless OCR text with a text-only model. Keep model paths, credentials, GPU flags, and host-specific launch settings outside this repository. Petra should invoke the selected target from the Makefile configured by `PETRA_MODEL_WORKDIR`, or call an already-running model endpoint.

Use structured JSON output rather than free-form parsing. Start with a capable instruct model already supported by the remote host, benchmark a smaller model for latency, and record the selected model in the audit trail. Do not add embeddings or image models until representative documents show a need.

If OCR is missing or demonstrably poor, add a separate fallback interface later:

```text
document -> extract text -> quality check -> optional render pages -> vision/OCR model -> proposal
```

That keeps GPU image processing optional and prevents a remote model outage from blocking ordinary text documents.

## Paperless integration details

- Use API pagination and stable ordering; never assume all documents fit in one response.
- Resolve the canonical `AI` tag and every configured field tag at startup. Create missing tags only when explicitly enabled by configuration; otherwise fail clearly rather than silently creating differently-cased tags.
- Fetch document details before analysis, including OCR content and current metadata.
- Cache downloaded content only temporarily and clean it up on exit.
- Update fields with a narrow PATCH/PUT request and verify the response.
- Add field tags only when their corresponding field was changed. Add `AI` only after all metadata/field-tag updates and the audit write succeed.
- Treat network errors, 429s, and 5xx responses as retryable with bounded exponential backoff.
- Handle a document changing between list and update; re-fetch and require review if the checksum or relevant metadata changed.

## Follow-up handling

For v1, follow-ups are a review queue, not autonomous actions:

- display the proposed follow-up and extracted evidence;
- allow `approve`, `edit`, `skip`, `defer`, or `quit`;
- persist the decision and question in local state;
- keep the document untagged when analysis is deferred or rejected, so it is revisited.

Later, add adapters for a task manager/calendar only after the local review model is reliable and the user explicitly chooses a target system.

## Safety and idempotency

- Default to dry-run.
- Never delete, re-upload, reprocess, or alter document content.
- Never overwrite an existing non-empty field with a low-confidence or null result.
- The presence of `AI` alone determines whether a document is eligible for processing. Field tags are descriptive and do not independently control eligibility.
- A document with no metadata changes still receives `AI` after successful analysis/review, so a second run does nothing.
- A failed, deferred, rejected, or interrupted document must not receive `AI`; it remains eligible for a later run.
- Support `--document-id`, `--limit`, `--since`, `--dry-run`, `--apply`, and `--resume` flags.
- Make one document update atomic from the CLI's perspective; if the tag update fails, record the partial state and retry safely on the next run.

## Delivery phases

### 1. Skeleton and configuration

Create the Go module, CLI entry point, config loader, logging, exit codes, and test fixtures. Add `.env.example` with placeholders only.

### 2. Paperless client

Implement authentication, health check, tag lookup, paginated document listing, document detail retrieval, object resolution, and metadata update methods. Add fake-server tests for pagination, auth errors, and update failures.

### 3. Text pipeline

Implement OCR text normalization, size limits, optional original download, temp-file cleanup, and document fingerprinting.

### 4. Structured analysis

Implement the model interface, prompt/schema versioning, JSON-schema response handling, validation, confidence thresholds, and retry behavior. Add fixture-based tests for dates, correspondents, ambiguous values, and follow-ups.

### 5. Review and audit state

Implement dry-run output, interactive approval, defer/edit flows, and durable JSONL or SQLite audit state. Prefer SQLite if resumability and concurrent safety become important; JSONL is sufficient for the first single-process CLI.

### 6. Apply workflow

Wire the order of operations, add field tags and then the `AI` tag last, support resume/retry, and add end-to-end tests against fake Paperless and model servers.

### 7. Remote GPU deployment

Document the model-host setup separately: model selection, Vulkan/driver verification, server endpoint binding, firewall/TLS/authentication, context limits, concurrency, and a health-check command. Benchmark representative document prompts before selecting the default model.

### 8. Operational polish

Add structured logs, metrics in the final summary, graceful interruption, release builds for the client machine, and a runbook for credentials, backups, failed documents, and model changes.

## Definition of done for v1

- A manual command can safely run in dry-run mode against a real Paperless instance.
- It processes only documents without the `AI` tag.
- It produces validated proposals for title, date, correspondent, type, and follow-up.
- It asks before applying changes and never silently creates follow-up tasks.
- It updates Paperless with field tags and marks a document with `AI` only after success.
- A second run skips completed documents and retries deferred/failed documents predictably.
- Tests cover pagination, authentication, malformed model output, ambiguous matches, partial updates, retries, and interruption.
- No secrets, document contents, or full OCR text appear in normal logs.

## Open decisions before implementation

1. Confirm the exact Paperless version and token permissions.
2. Decide whether missing AI tags may be created automatically or should fail startup.
3. Choose local audit storage: JSONL first, or SQLite from the beginning.
4. Confirm the GPU workstation has the selected hardcoded model target and its required `HF_TOKEN`/model cache.
6. Provide 10–20 representative documents, preferably redacted, for prompt/model evaluation.
7. Define the confidence threshold and which fields require mandatory confirmation.
8. Decide the eventual follow-up destination, if any.

## References

- [Paperless-ngx REST API](https://docs.paperless-ngx.com/api/)
- [Paperless-ngx usage and metadata](https://docs.paperless-ngx.com/usage/)
- [Ollama structured outputs](https://docs.ollama.com/capabilities/structured-outputs)
- [Ollama chat API](https://docs.ollama.com/api/chat)
