# Repository Guidelines

## Project Structure & Module Organization

Petra is a Go CLI that enriches Paperless-ngx documents through a local LLM. `cmd/petra` handles flags and output. API adapters live in `clients/paperless` and `clients/llm`; prompt templates live in `clients/llm/prompts`. `services/llmserver` owns model lifecycle, `services/documentanalyzer` owns LLM-only analysis, `services/documentprocessor` handles one document, and `services/workflow` lists and schedules work. Tests are colocated as `_test.go` files.

## Build, Test, and Development Commands

Use the Makefile as the primary command interface:

- `make build` compiles `./cmd/petra` to `bin/petra`.
- `make test` runs the complete Go test suite with `go test ./...`.
- `make vet` performs Go's standard static checks.
- `make run` starts Petra in safe, dry-run mode.
- `./bin/petra -h` lists model, batching, concurrency, and apply modes.
- `make benchmark` compares both models on the same documents without mutations.

For a first run, export the configured environment, run `make build`, then use `./bin/petra --dry-run`. Use `--apply` for confirmation, `--apply-all` only after review, and `--reprocess` only for intentional policy migrations. Keep actions to one line; buffer managed-model output and dump it only on failure.

## Coding Style & Naming Conventions

Follow standard Go conventions, package comments, and documentation for exported APIs. Run `gofmt` on changed files. Preserve boundaries: the analyzer must not import Paperless; processors handle individual updates; workflow owns selection and scheduling. Wrap errors with `%w`.

## Testing Guidelines

Write `TestBehavior` tests with Go's `testing` package. Prefer `httptest.Server` for API behavior and fakes for worker scheduling. Cover malformed proposals, authentication, pagination, cancellation, metadata reuse, and failure logs. Run `make test` and `make vet` before submitting.

## Commit & Pull Request Guidelines

The repository has no established commit history yet. Use short, imperative subjects such as `Validate model response dates`, and keep each commit focused. Pull requests should explain the behavior change, note configuration additions, list verification commands, and include representative dry-run output when processing behavior changes. Link relevant issues or `PLAN.md` items.

## Security & Configuration

Never commit Paperless tokens, document content, `.env`, audit logs, or `petra-model-*.log`. Preserve dry-run. Metadata creation must go through the shared catalog so concurrent processors cannot create duplicates; prompts must distinguish senders from recipients.
