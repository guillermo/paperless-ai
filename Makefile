.DEFAULT_GOAL := help

.PHONY: help build test vet run benchmark

help:
	@printf 'Available targets:\n'
	@printf '  build  build bin/petra\n'
	@printf '  test   run Go tests\n'
	@printf '  vet    run go vet\n'
	@printf '  run    run Petra in dry-run mode\n'
	@printf '  benchmark  compare all models on two documents\n'

build:
	@mkdir -p bin
	go build -o bin/petra ./cmd/petra

test:
	go test ./...

vet:
	go vet ./...

run:
	go run ./cmd/petra --dry-run

benchmark: build
	./bin/petra --benchmark --benchmark-documents 2 --max-chars 12000
