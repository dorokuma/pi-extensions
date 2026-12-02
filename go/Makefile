# Default PiG home: $PIG_HOME if set, else ~/.pig (production home after trial drop).
PIG_HOME_DIR ?= $(or $(PIG_HOME),$(HOME)/.pig)
PIG := ./bin/pig-test
PIG_ISOLATED_DIR ?= $(PIG_HOME_DIR)/agent

# RETIRED: herdsman, moshi-hooks and pi-context-pruning are retired from the
# deployed ~/.pig/agent/extensions set (no symlinks there anymore). Their
# sources stay archived in this tree and in go.work for reference, but they no
# longer participate in the default build/vet/test loop. Run
# `cd <component> && go build/vet/test ./...` manually if the archived source
# needs to be exercised. (herdr-agent-state was removed entirely with the
# classic herdr retirement; it is not listed here.)
RETIRED_COMPONENTS := herdsman moshi-hooks pi-context-pruning ctxmode ctx-orchestrate
ALL_COMPONENTS := $(filter-out pigsdk,$(patsubst %/go.mod,%,$(wildcard */go.mod */cmd/*/go.mod)))
COMPONENTS := $(filter-out $(RETIRED_COMPONENTS),$(ALL_COMPONENTS))

.PHONY: all build test vet fmt-check check sdk-link install-test examples-smoke examples-run help

all: help

help:
	@echo "Available targets:"
	@echo "  build           - Compile root module and all component modules"
	@echo "  test            - Run tests across root module and all component modules"
	@echo "  vet             - Run static analysis on root module and all component modules"
	@echo "  fmt-check       - Verify gofmt cleanliness of root module and all component modules"
	@echo "  check           - fmt-check + sdk-link + vet + build + test"
	@echo "  sdk-link        - Symlink ./pigsdk to latest staged PiG SDK under $(PIG_HOME_DIR)/state/pigsdk"
	@echo "  install-test    - Validate and install into isolated directory (PIG_ISOLATED_DIR)"
	@echo "  examples-smoke  - Load examples/hello in PiG and call hello_ping (JSON output; makes one model call)"
	@echo "  examples-run    - Same as examples-smoke, plain text output (makes one model call)"
	@echo "  help            - Show this help message"

sdk-link:
	@staged=""; \
	for d in "$(PIG_HOME_DIR)"/state/pigsdk/sdk-*; do \
		[ -d "$$d" ] || continue; \
		case "$$d" in \
			*'*') continue ;; \
		esac; \
		[ -f "$$d/go.mod" ] || continue; \
		if [ -z "$$staged" ] || [ "$$d" -nt "$$staged" ]; then \
			staged="$$d"; \
		fi; \
	done; \
	if [ -z "$$staged" ] || [ ! -d "$$staged" ]; then \
		echo "FAILED: staged PiG SDK not found under $(PIG_HOME_DIR)/state/pigsdk (run pig once to stage it)" >&2; \
		exit 1; \
	fi; \
	if [ -e pigsdk ] && [ ! -L pigsdk ]; then \
		echo "FAILED: ./pigsdk exists and is not a symlink; remove it first" >&2; \
		exit 1; \
	fi; \
	ln -sfn "$$staged" pigsdk; \
	echo "OK: pigsdk -> $$staged"

build: sdk-link
	@echo "==> [root module] go build ./..."
	@go build ./... || { echo "FAILED: ." >&2; exit 1; }
	@for dir in $(COMPONENTS); do \
		echo "==> [component: $$dir] go build ./..."; \
		(cd "$$dir" && go build ./...) || { echo "FAILED: $$dir" >&2; exit 1; }; \
	done

test: sdk-link
	@echo "==> [root module] env -u PIG_EXT_HOST_INFO go test ./..."
	@env -u PIG_EXT_HOST_INFO go test ./... || { echo "FAILED: ." >&2; exit 1; }
	@for dir in $(COMPONENTS); do \
		echo "==> [component: $$dir] env -u PIG_EXT_HOST_INFO go test ./..."; \
		(cd "$$dir" && env -u PIG_EXT_HOST_INFO go test ./...) || { echo "FAILED: $$dir" >&2; exit 1; }; \
	done

vet: sdk-link
	@echo "==> [root module] go vet ./..."
	@go vet ./... || { echo "FAILED: ." >&2; exit 1; }
	@for dir in $(COMPONENTS); do \
		echo "==> [component: $$dir] go vet ./..."; \
		(cd "$$dir" && go vet ./...) || { echo "FAILED: $$dir" >&2; exit 1; }; \
	done

fmt-check:
	@files=$$(gofmt -l .); \
	if [ -n "$$files" ]; then \
		echo "FAILED: ." >&2; \
		echo "$$files" >&2; \
		exit 1; \
	fi
	@for dir in $(COMPONENTS); do \
		files=$$(cd "$$dir" && gofmt -l .); \
		if [ -n "$$files" ]; then \
			echo "FAILED: $$dir" >&2; \
			echo "$$files" >&2; \
			exit 1; \
		fi; \
	done
	@echo "gofmt clean"

check: fmt-check sdk-link vet build
	@echo "==> [root module] env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./..."
	@env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./... || { echo "FAILED: ." >&2; exit 1; }
	@for dir in $(COMPONENTS); do \
		echo "==> [component: $$dir] env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./..."; \
		(cd "$$dir" && env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./...) || { echo "FAILED: $$dir" >&2; exit 1; }; \
	done
	@echo "OK: go check passed"

install-test:
	@if [ "$$(realpath -m "$(PIG_ISOLATED_DIR)")" = "$$(realpath -m "/root/.pi/agent")" ] || [ "$(PIG_ISOLATED_DIR)" = "/root/.pi/agent" ]; then \
		echo "CRITICAL: Refusing to operate on production /root/.pi/agent!" >&2; \
		exit 1; \
	fi
	@if [ ! -d "$(PIG_ISOLATED_DIR)" ]; then \
		echo "Notice: Isolated directory $(PIG_ISOLATED_DIR) does not exist. Creating it..."; \
		mkdir -p "$(PIG_ISOLATED_DIR)"; \
	else \
		echo "Isolated directory verified: $(PIG_ISOLATED_DIR)"; \
	fi
	go build ./...
	@echo "install-test validation succeeded for isolated directory: $(PIG_ISOLATED_DIR)"

examples-smoke:
	$(PIG) -e ./examples/hello --mode json -p "调用 hello_ping 工具并返回其结果"

examples-run:
	$(PIG) -e ./examples/hello -p "调用 hello_ping 工具并返回其结果"
