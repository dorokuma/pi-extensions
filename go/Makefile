# Default PiG home: $PIG_HOME if set, else ~/.pig (production home after trial drop).
PIG_HOME_DIR ?= $(or $(PIG_HOME),$(HOME)/.pig)
PIG := ./bin/pig-test
PIG_ISOLATED_DIR ?= $(PIG_HOME_DIR)/agent

# RETIRED: moshi-hooks is retired from the deployed ~/.pig/agent/extensions set
# (no symlinks there anymore). Its source stays archived in this tree and in
# go.work for reference, but it no longer participates in the default
# build/vet/test loop. Run `cd <component> && go build/vet/test ./...` manually
# if the archived source needs to be exercised. (herdsman and pi-context-pruning
# were removed entirely with their archival cleanup; herdr-agent-state was
# removed entirely with the classic herdr retirement — neither is listed here.)
RETIRED_COMPONENTS := moshi-hooks
ALL_COMPONENTS := $(filter-out pigsdk,$(patsubst %/go.mod,%,$(wildcard */go.mod */cmd/*/go.mod examples/*/go.mod)))
COMPONENTS := $(filter-out $(RETIRED_COMPONENTS),$(ALL_COMPONENTS))
ACTIVE_TOP_COMPONENTS := $(filter-out pigsdk $(RETIRED_COMPONENTS),$(patsubst %/go.mod,%,$(wildcard */go.mod)))
# Exclude pigsdk/% (staged PiG SDK itself) and jev-gate/cmd/jev-mcp/go.mod
# (standalone CLI entrypoint checked separately below: if it replaces PiG SDK,
# New.Path must equal ../../../pigsdk). Include root go.mod explicitly.
MOD_GUARD_FILES := go.mod $(filter-out pigsdk/% jev-gate/cmd/jev-mcp/go.mod,$(sort $(wildcard */go.mod */*/go.mod */*/*/go.mod)))
# Shared awk check rejecting any Replace entry for PiG's SDK in `go mod edit -json`
# and `go work edit -json` outputs.
SDK_REPLACE_AWK := 'BEGIN { in_replace = 0; in_old = 0; bad = 0 } /^\t"Replace": \[/ { in_replace = 1; next } in_replace && /^\t\]/ { in_replace = 0; in_old = 0; next } in_replace && /"Old": \{/ { in_old = 1; next } in_old && /\}/ { in_old = 0; next } in_old && /"Path": "github\.com\/Pi-in-Go\/PiG\/extensions\/sdk"/ { bad = 1 } END { exit bad }'
# Reject any non-pigsdk go.work use module whose Module.Path declares PiG's SDK.
SDK_MODULE_AWK := 'BEGIN { in_mod = 0; bad = 0 } /^\t"Module": \{/ { in_mod = 1; next } in_mod && /^\t\}/ { in_mod = 0; next } in_mod && /"Path": "github\.com\/Pi-in-Go\/PiG\/extensions\/sdk"/ { bad = 1 } END { exit bad }'
# For jev-gate/cmd/jev-mcp/go.mod: allow non-SDK replaces, and if an SDK Replace
# exists, require its New.Path to be strictly ../../../pigsdk.
JEV_MCP_SDK_AWK := 'BEGIN { in_replace = 0; in_old = 0; in_new = 0; old_sdk = 0; new_path = ""; bad = 0 } /^\t"Replace": \[/ { in_replace = 1; next } in_replace && /^\t\]/ { in_replace = 0; next } in_replace && /^\t\t\{/ { old_sdk = 0; new_path = ""; next } in_replace && /^\t\t\}/ { if (old_sdk && new_path != "../../../pigsdk") bad = 1; next } in_replace && /^\t\t\t"Old": \{/ { in_old = 1; next } in_old && /^\t\t\t\}/ { in_old = 0; next } in_old && /"Path": "github\.com\/Pi-in-Go\/PiG\/extensions\/sdk"/ { old_sdk = 1; next } in_replace && /^\t\t\t"New": \{/ { in_new = 1; next } in_new && /^\t\t\t\}/ { in_new = 0; next } in_new && /"Path": "/ { s = $$0; sub(/^.*"Path": "/, "", s); sub(/".*$$/, "", s); new_path = s; next } END { exit bad }'

.PHONY: all build test vet fmt-check mod-guard check sdk-link install-test examples-smoke examples-run help

all: help

help:
	@echo "Available targets:"
	@echo "  build           - Compile root module and all component modules"
	@echo "  test            - Run tests across root module and all component modules"
	@echo "  vet             - Run static analysis on root module and all component modules"
	@echo "  fmt-check       - Verify gofmt cleanliness of root module and all component modules"
	@echo "  mod-guard       - Guard go.mod against SDK replace directives and verify go.work consistency"
	@echo "  check           - mod-guard + fmt-check + sdk-link + vet + build + test"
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

mod-guard:
	@for m in $(MOD_GUARD_FILES); do \
		out=$$(GOWORK=off go mod edit -json "$$m") || { echo "FAILED: mod-guard could not parse $$m" >&2; exit 1; }; \
		if ! printf '%s\n' "$$out" | awk $(SDK_REPLACE_AWK); then \
			echo "FAILED: $$m must not replace github.com/Pi-in-Go/PiG/extensions/sdk" >&2; \
			exit 1; \
		fi; \
	done
	@jev_mcp_json=$$(GOWORK=off go mod edit -json jev-gate/cmd/jev-mcp/go.mod) || { echo "FAILED: mod-guard could not parse jev-gate/cmd/jev-mcp/go.mod" >&2; exit 1; }; \
	if ! printf '%s\n' "$$jev_mcp_json" | awk $(JEV_MCP_SDK_AWK); then \
		echo "FAILED: jev-gate/cmd/jev-mcp/go.mod SDK replace must target ../../../pigsdk" >&2; \
		exit 1; \
	fi
	@work_json=$$(GOWORK=off go work edit -json go.work) || { echo "FAILED: mod-guard could not parse go.work" >&2; exit 1; }; \
	if ! printf '%s\n' "$$work_json" | awk $(SDK_REPLACE_AWK); then \
		echo "FAILED: go.work must not replace github.com/Pi-in-Go/PiG/extensions/sdk" >&2; \
		exit 1; \
	fi; \
	use_paths=$$(printf '%s\n' "$$work_json" | awk ' \
		/^\t"Use": \[/ { in_use = 1; next } \
		in_use && /^\t\]/ { in_use = 0; next } \
		in_use && /"DiskPath":/ { \
			s = $$0; sub(/^.*"DiskPath": "/, "", s); sub(/".*$$/, "", s); print s \
		}'); \
	has_pigsdk=0; \
	norm_uses=""; \
	for u in $$use_paths; do \
		if [ "$$u" = "./pigsdk" ] || [ "$$u" = "pigsdk" ]; then \
			has_pigsdk=1; \
			continue; \
		fi; \
		if [ ! -d "$$u" ] || [ ! -f "$$u/go.mod" ]; then \
			echo "FAILED: go.work use path missing go.mod: $$u" >&2; \
			exit 1; \
		fi; \
		u_json=$$(GOWORK=off go mod edit -json "$$u/go.mod") || { echo "FAILED: mod-guard could not parse $$u/go.mod" >&2; exit 1; }; \
		if ! printf '%s\n' "$$u_json" | awk $(SDK_MODULE_AWK); then \
			echo "FAILED: go.work use path $$u must not declare module github.com/Pi-in-Go/PiG/extensions/sdk" >&2; \
			exit 1; \
		fi; \
		norm=$${u#./}; \
		norm_uses="$$norm_uses$$norm\n"; \
	done; \
	if [ "$$has_pigsdk" != "1" ]; then \
		echo "FAILED: go.work must use ./pigsdk" >&2; \
		exit 1; \
	fi; \
	for c in $(ACTIVE_TOP_COMPONENTS); do \
		if ! printf '%b' "$$norm_uses" | grep -qxF "$$c"; then \
			echo "FAILED: active component $$c ($$c/go.mod) is not listed in go/go.work" >&2; \
			exit 1; \
		fi; \
	done
	@echo "OK: mod-guard passed"

check: mod-guard fmt-check sdk-link vet build
	@echo "==> [root module] env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./..."
	@env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./... || { echo "FAILED: ." >&2; exit 1; }
	@for dir in $(COMPONENTS); do \
		echo "==> [component: $$dir] env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./..."; \
		(cd "$$dir" && env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./...) || { echo "FAILED: $$dir" >&2; exit 1; }; \
	done
	@echo "OK: go check passed"

install-test:
	@iso_norm="$$(realpath -m "$(PIG_ISOLATED_DIR)")"; \
	root_pi_norm="$$(realpath -m "/root/.pi/agent")"; \
	home_pi_norm=""; \
	if [ -n "$(HOME)" ]; then home_pi_norm="$$(realpath -m "$(HOME)/.pi/agent")"; fi; \
	if [ "$$iso_norm" = "$$root_pi_norm" ] || [ "$(PIG_ISOLATED_DIR)" = "/root/.pi/agent" ] || \
	   { [ -n "$$home_pi_norm" ] && { [ "$$iso_norm" = "$$home_pi_norm" ] || [ "$(PIG_ISOLATED_DIR)" = "$(HOME)/.pi/agent" ]; }; }; then \
		echo "CRITICAL: Refusing to operate on production ~/.pi/agent ($(PIG_ISOLATED_DIR))!" >&2; \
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
