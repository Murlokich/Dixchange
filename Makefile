.PHONY: help fmt env unit-test e2e-test fuzz fuzz-steps fuzz-replay validate-replay analyze-replay bench-replay bench-throughput bench-latency bench-memory bench-tuning clear-results clear-tuning gen lint infra-up rebuild-up up down

help:  ## Show this help message
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

fmt:  ## Format the code
	@goimports -w .
	@gofmt -s -w .

# The app's env file for local runs and docker compose; not committed, it holds the JWT keys.
ENV_FILE ?= envs/app/.env

env: ## Create envs/app/.env from .env.example with new JWT keys (never overwrites)
	@if [ -e $(ENV_FILE) ]; then echo "$(ENV_FILE) already exists, not overwriting it"; exit 1; fi
	@keys=$$(mktemp -d) && trap 'rm -rf "$$keys"' EXIT && \
		openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$$keys/private.pem" 2>/dev/null && \
		openssl pkey -in "$$keys/private.pem" -pubout -out "$$keys/public.pem" && \
		sed -e "s|^JWT_PRIVATE_KEY_B64=.*|JWT_PRIVATE_KEY_B64=$$(openssl base64 -A -in "$$keys/private.pem")|" \
			-e "s|^JWT_PUBLIC_KEY_B64=.*|JWT_PUBLIC_KEY_B64=$$(openssl base64 -A -in "$$keys/public.pem")|" \
			envs/app/.env.example > "$$keys/.env" && \
		mv "$$keys/.env" $(ENV_FILE) && \
		echo "created $(ENV_FILE)"


unit-test: ## Run tests and display coverage
	@go tool gotestsum --format pkgname --format-hide-empty-pkg -- -cover ./...

# The env files e2e-test loads; the first listed file wins (godotenv): the tests' own
# settings, then the app config the e2e tests run differently, then the app config itself.
# CI has no envs/app/.env and passes its own: make e2e-test E2E_APP_ENV=...
E2E_APP_ENV ?= envs/app/.env
E2E_ENV_FILES = envs/tests/e2e.env,envs/app/e2e.env,$(E2E_APP_ENV)

e2e-test: ## Run e2e tests (needs Docker)
	@go tool godotenv -f $(E2E_ENV_FILES) \
		go tool gotestsum --format testname -- -tags e2e -count=1 ./test/e2e/...

# Fuzzing of the ordered maps in ds (see FuzzOrderedMap in ds/fuzz_test.go). A failing input is
# saved to ds/testdata/fuzz/FuzzOrderedMap/<CASE>; plain make unit-test runs it again.
FUZZ_TIME ?= 60s

fuzz: ## Fuzz the ordered maps in ds for FUZZ_TIME (default 60s)
	@go test ./ds -run='^$$' -fuzz=FuzzOrderedMap -fuzztime=$(FUZZ_TIME)

fuzz-steps: ## Print the operations of a saved fuzz input: make fuzz-steps CASE=<hash>
	@test -n "$(CASE)" || { echo "usage: make fuzz-steps CASE=<hash>"; exit 1; }
	@go test ./ds -run='FuzzOrderedMap/$(CASE)' -count=1 -v -steps

fuzz-replay: ## Run one saved fuzz input against all the ordered maps: make fuzz-replay CASE=<hash>
	@test -n "$(CASE)" || { echo "usage: make fuzz-replay CASE=<hash>"; exit 1; }
	@go test ./ds -run='FuzzOrderedMap/$(CASE)' -count=1 -v

validate-replay: ## Replay the Nasdaq input files on every order book structure and check them against the BBO
	@go run ./nasdaq-replay/cmd/validate

analyze-replay: ## Count the order book's calls to its price-level structure and measure the book's size per symbol
	@go run ./nasdaq-replay/cmd/analyze

# The CPUs all bench targets run on, as a taskset list: by default the fast cores of a CPU that has fast and slow ones
# (Intel hybrid), all cores on any other CPU. make bench-... CPUS=2-5 picks others, CPUS= turns it off.
CPUS ?= $(shell cat /sys/devices/cpu_core/cpus 2>/dev/null)
bench-replay bench-throughput bench-latency bench-memory bench-tuning: export CPUS := $(CPUS)

bench-replay: ## Measure one replay: make bench-replay MODE=throughput STRUCTURE=<name> SYMBOL=<name> WARMUP=<n> [DIR=<results dir>] [TAG="what it tests"]; appends to DIR/MODE.csv (default nasdaq-replay/results/final)
	@go build -o bin/bench ./nasdaq-replay/cmd/bench
	@$(if $(CPUS),taskset -c $(CPUS)) ./bin/bench $(MODE) $(STRUCTURE) $(SYMBOL) $(WARMUP) "$$TAG" $(or $(DIR),nasdaq-replay/results/final)

bench-throughput: ## Throughput (time, GC counters, CPU counters of the replay thread) of every symbol x structure in ROUNDS shuffled rounds (default 5), into nasdaq-replay/results/final/throughput.csv; TAG="what it tests" labels the runs; CPU counters need kernel.perf_event_paranoid <= 2 (<= 1 for the scheduler events)
	@go build -o bin/bench ./nasdaq-replay/cmd/bench
	@./nasdaq-replay/bench.sh

bench-latency: ## Latency of every event for every symbol x structure in ROUNDS shuffled rounds (default 5), into nasdaq-replay/results/final/latency.csv; TAG="what it tests" labels the runs
	@go build -o bin/bench ./nasdaq-replay/cmd/bench
	@MODE=latency ./nasdaq-replay/bench.sh

bench-memory: ## Memory of one replay (allocations, GC cycles, heap profiles) of every symbol x structure, once each, into nasdaq-replay/results/final (memory.csv, memory_series.csv, profiles/)
	@go build -o bin/bench ./nasdaq-replay/cmd/bench
	@MODE=memory ROUNDS=1 ./nasdaq-replay/bench.sh

bench-tuning: ## Throughput of the parameter grid (B-tree degree, skip list odds) on VYM in ROUNDS rounds (default 5), into nasdaq-replay/results/tuning/throughput.csv; TAG="what it tests" labels the runs
	@go build -o bin/bench ./nasdaq-replay/cmd/bench
	@STRUCTURE_SET=tuning SYMBOLS=VYM DIR=nasdaq-replay/results/tuning ./nasdaq-replay/bench.sh

clear-results: ## Delete the benchmark results in nasdaq-replay/results/final (throughput.csv, latency.csv, memory.csv, memory_series.csv, profiles/); not the tuning results
	@rm -rf nasdaq-replay/results/final && echo "deleted nasdaq-replay/results/final"

clear-tuning: ## Delete the tuning results (nasdaq-replay/results/tuning/throughput.csv)
	@rm -f nasdaq-replay/results/tuning/throughput.csv && echo "deleted nasdaq-replay/results/tuning/throughput.csv"

gen: ## Generate code: sqlc
	@sqlc generate
	@mockery

lint: ## Run linters
	@golangci-lint run -v --timeout=5m --build-tags e2e ./...

infra-up: ## Run infra
	@docker compose up db jaeger -d

rebuild-up: ## Rebuild the image and run the application
	@docker compose up -d --build

up: ## Run the application
	@docker compose up -d

down: ## Stop the application and infra
	@docker compose down

# Nasdaq ITCH day file (see nasdaq-data/README.md). itch2parquet runs from the nasdaq-data venv.
ITCH2PARQUET ?= nasdaq-data/.venv/bin/itch2parquet
NASDAQ_FILE ?= S061226-v50.txt.gz
NASDAQ_RAW_DIR ?= nasdaq-data/data/raw
NASDAQ_PARQUET_DIR ?= nasdaq-data/data/parquet
NASDAQ_TABLES ?= bbo,trades,messages,halts,depth

nasdaq-fetch: ## Download the Nasdaq ITCH day file NASDAQ_FILE into NASDAQ_RAW_DIR (resumes, checks md5)
	@$(ITCH2PARQUET) fetch $(NASDAQ_FILE) --dir $(NASDAQ_RAW_DIR)

nasdaq-convert: ## Convert the raw ITCH day file to Parquet tables (NASDAQ_TABLES) in NASDAQ_PARQUET_DIR
	@$(ITCH2PARQUET) convert --tables $(NASDAQ_TABLES) --price-type fixed \
		$(NASDAQ_RAW_DIR)/$(NASDAQ_FILE) $(NASDAQ_PARQUET_DIR)/
