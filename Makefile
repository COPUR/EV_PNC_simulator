SHELL := /bin/bash
.PHONY: contracts lint test build serve-hubject serve-gireve serve-cpo clean

CONTRACTS_URL ?= https://github.com/COPUR/EV_PNC_hub-contracts.git
CONTRACTS_DIR := .contracts

contracts:
	@set -euo pipefail; \
	sha=$$(awk -F= '/^commit=/{print $$2}' contracts.lock); \
	if [ -d "$(CONTRACTS_DIR)/.git" ]; then \
		git -C $(CONTRACTS_DIR) fetch --depth 1 origin "$$sha" >/dev/null 2>&1 || true; \
		git -C $(CONTRACTS_DIR) checkout -q "$$sha"; \
	else \
		git clone --no-checkout --filter=blob:none "$(CONTRACTS_URL)" "$(CONTRACTS_DIR)"; \
		git -C $(CONTRACTS_DIR) fetch --depth 1 origin "$$sha"; \
		git -C $(CONTRACTS_DIR) checkout -q "$$sha"; \
	fi

lint:
	@set -euo pipefail; \
	dirs=$$(for d in cmd internal; do [ -d "$$d" ] && echo "$$d"; done); \
	if [ -n "$$dirs" ]; then \
		unformatted=$$(gofmt -l $$dirs); \
		if [ -n "$$unformatted" ]; then \
			echo "Unformatted Go files:"; \
			echo "$$unformatted"; \
			exit 1; \
		fi; \
	fi
	go vet ./...

test: contracts
	go test -race -v ./...

build:
	go build -o ev-pnc-simulator ./cmd/ev-pnc-simulator

serve-hubject: contracts
	go run ./cmd/ev-pnc-simulator --hubject --host 127.0.0.1 --port 8080

serve-gireve: contracts
	go run ./cmd/ev-pnc-simulator --gireve --host 127.0.0.1 --port 8081 --base-url http://127.0.0.1:8081

serve-cpo:
	go run ./cmd/ev-pnc-simulator --cpo --host 127.0.0.1 --port 8082

clean:
	rm -rf ev-pnc-simulator
