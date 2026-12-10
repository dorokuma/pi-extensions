<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/logo-light.svg">
  <img alt="pi-extensions logo" src="assets/logo-light.svg" width="64" height="64">
</picture>

# pi-extensions

**Native Go and TypeScript extensions, classifier gates, role-aware safety guards, and federated distribution tooling for PiG and Pi coding agents.**

[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&labelColor=18181b&logo=go)](https://go.dev)
[![Active Go Modules: 16](https://img.shields.io/badge/Active%20Go%20Modules-16-818cf8?style=flat-square&labelColor=18181b)](#native-go-modules)
[![Registry Entries: 21](https://img.shields.io/badge/Registry%20Entries-21-34d399?style=flat-square&labelColor=18181b)](#federated-registry-and-distribution)
[![Hosted TS: 4](https://img.shields.io/badge/Hosted%20TS-4-3178C6?style=flat-square&labelColor=18181b&logo=typescript)](#typescript-and-federated-entries)
[![PiG & Pi Ready](https://img.shields.io/badge/Runtime-PiG%20%2F%20Pi-fbbf24?style=flat-square&labelColor=18181b)](#architecture)

[Architecture](#architecture) · [Native Go Modules](#native-go-modules) · [Federated Distribution](#federated-registry-and-distribution) · [Development & Verification](#development-and-verification)

**English** · [简体中文](README.zh-CN.md)

</div>

## Architecture

`pi-extensions` maintains two runtime layers coordinated by a single declarative manifest, [`federated/registry.json`](federated/registry.json):

1. **Native Go Workspace ([`go/`](go))**: Zero-Node Go modules (`go 1.26.0`) built against the PiG Extension SDK (`github.com/MichaelKinsy/PiG/extensions/sdk`), loaded directly by PiG from `~/.pig/agent/extensions/<name>/go.mod`, alongside standalone pure-Go CLI binaries (`pi-ext-install`, `jev-mcp`, and `verifier-expect-fail`).
2. **TypeScript Extensions ([`extensions/`](extensions)) & Federated Installer ([`install.sh`](install.sh))**: In-repo `hosted` TypeScript sources and upstream `federated` cascade entries managed by `go/cmd/pi-ext-install`, with automatic native-Go takeover detection and zero-Node host protection.

```mermaid
flowchart LR
    Reg["federated/registry.json (21 entries)"] --> CLI["bash install.sh (go/cmd/pi-ext-install)"]
    CLI --> Guard["Zero-Node & Native-Go Coexistence Guard"]
    Guard --> Dest["~/.pig/agent/extensions/"]
    GoSrc["go/* (13 Native PiG Modules)"] --> Dest
    SDK["~/.pig/state/pigsdk/sdk-*"] --> GoSrc
    Dest --> Runtime["PiG Native Runtime / Pi TS Runtime"]
```

### Repository Inventory at `HEAD`

- **21 Registry Entries** in [`federated/registry.json`](federated/registry.json): `13` `native` Go modules, `4` `hosted` TypeScript extensions, `2` `federated` upstream cascades, and `2` `external` read-only audited entries.
- **16 Active Go Modules** verified by `make check`: `13` native PiG extensions, the root [`go/go.mod`](go/go.mod) module (housing [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) and `go/internal/version`), [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp), and [`go/verifier-expect-fail`](go/verifier-expect-fail).
- **Additional In-Tree Sources**: [`go/examples/hello`](go/examples/hello) (`1` minimal PiG SDK smoke-test module), `3` archived Go modules kept in [`go/go.work`](go/go.work) for reference (`herdsman`, `moshi-hooks`, `pi-context-pruning`, excluded via `RETIRED_COMPONENTS` in [`go/Makefile`](go/Makefile)), legacy TypeScript source [`extensions/exclude-tools-guard`](extensions/exclude-tools-guard) (superseded by native `go/tool-guard`), and [`archive/herdsman-bridge-ts`](archive/herdsman-bridge-ts).

## Native Go Modules

### Active PiG Native Extensions (13 Modules)

PiG loads each active Go extension directly from a directory (or symlink) containing `go.mod` under `~/.pig/agent/extensions/<destName>`.

| Module Directory | Deployed Name | Core Capabilities |
| --- | --- | --- |
| [`go/tool-guard`](go/tool-guard) | `tool-guard` | Fail-closed subagent identity and role boundary guard (evolved from `exclude-tools-guard`). Verifies `herdr-core` (`hc` Unix socket `terminal.get`) top-level terminal lineage and walks `/proc/<pid>` ancestry for `DISPATCH_ROLE`, `PI_SUBAGENT=1`, `PI_ROLE`, and intermediate agent runtimes; strips orchestrator-only tools (`jev_check`, `ask_user_question`) and `<addendum>` prompt sections from subagents while keeping `grep`, `find`, `ls`, and `bash` enabled |
| [`go/jev-gate`](go/jev-gate) | `jev-gate` | System One classifier gate registering the `magpie-jev` provider (`http://127.0.0.1:3425/v1`, model `group/classifier`) and the `jev_check` tool across 5 frozen tasks (`contract_lint`, `gate_scan`, `return_triage`, `disagreement`, `source_audit`); clears classifier providers inside subagent sessions |
| [`go/auto-continue`](go/auto-continue) | `auto-continue` | Turn-lifecycle state machine that detects premature mid-plan assistant stops and dispatches bounded continuation messages only when the session is idle with no errors or pending user input |
| [`go/cache-stats`](go/cache-stats) | `cache-stats` | Non-intrusive prompt-cache observer tracking per-run and cumulative session cache hit rates, system/tools prefix drift diagnostics, TUI footer metrics, and `/cache-stats` (`enable`, `disable`, `reset`, `prefix`) |
| [`go/codegraph-go`](go/codegraph-go) | `codegraph-go` | Lazy-spawning JSON-RPC stdio client bridge connecting PiG sessions to a local [`codegraph-go`](https://github.com/dorokuma/codegraph-go) server with automatic workspace root resolution |
| [`go/no-tables`](go/no-tables) | `no-tables` | Zero-config `message_end` Markdown transformer converting tables into bullet lists, normalizing `h3` to `h6` headings, unwrapping links, and repairing malformed code fences and bold closers for terminal renderers |
| [`go/pi-vcc`](go/pi-vcc) | `pi-vcc` | Session-global `#N` context compactor (`before_compact` hook with token-budgeted ranked briefs) paired with the `recall` tool and `/pi-vcc` / `/vcc-recall` commands for searching or expanding compacted history |
| [`go/pi-my-compact-ui`](go/pi-my-compact-ui) | `pi-my-compact-ui` | Compact grouped tool-call TUI renderer, native thinking block suppression, and custom compaction summary presentation |
| [`go/rpiv-ask-user-question`](go/rpiv-ask-user-question) | `rpiv-ask-user-question` | Interactive multi-question TUI overlay (`ask_user_question`, up to 4 questions with 2 to 4 options each, multi-select, side-by-side Markdown preview, external editor input, and 9 locales) |
| [`go/pi-emphasis`](go/pi-emphasis) | `pi-emphasis` | Live-theme TUI Markdown emphasis transformer paired with conditional `reply_style` system-prompt guidance |
| [`go/pi-env`](go/pi-env) | `pi-env` | Hierarchical `settings.json` environment loader (project `.pi/settings.json` overriding global settings) with `$VAR` / `${VAR}` interpolation, override warnings, `/env` command, and LLM context filtering |
| [`go/pi-tinyfish`](go/pi-tinyfish) | `pi-tinyfish` | Web search and multi-URL fetch tools (up to 10 URLs per request) backed by TinyFish with deterministic byte and line truncation reporting |
| [`go/deliver-report`](go/deliver-report) | `deliver-report` | Bounded subagent report delivery tool (1 MiB cap, 35s timeout) forwarding structured findings to `dispatch-report` terminal addresses (`^t[0-9a-z]+$`) |

### Standalone Go CLIs and SDK Example

| Module / Path | Binary / Entrypoint | Purpose |
| --- | --- | --- |
| [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) | `pi-ext-install` | Pure-Go installer and auditor executed by `bash install.sh` to drive `--list`, `--audit`, `--dry-run`, `--all`, and named installs from `federated/registry.json` |
| [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) | `jev-mcp` (`jev-mcp-go`) | Pure-Go MCP stdio server (supporting both NDJSON and `Content-Length` JSON-RPC 2.0 framing) exposing `jev_check` to external MCP hosts with shared S1 to S4 subagent identity verification and lazy schema generation |
| [`go/verifier-expect-fail`](go/verifier-expect-fail) | `verifier-expect-fail` | Mechanical counterexample and dual-snapshot failure wrapper enforcing non-zero exit, `--expect-re`, optional `--reject-re`, and `--min-tests` parsed across Go `go test`, Python `unittest` / `pytest`, and Rust `cargo test` |
| [`go/examples/hello`](go/examples/hello) | `Extension()` | Minimal PiG Extension SDK reference module registering the `hello_ping` tool (`make -C go examples-smoke`) |

Build any standalone CLI binary from [`go/`](go):

```bash
# Build the federated installer CLI
go -C go build -o bin/pi-ext-install ./cmd/pi-ext-install

# Build the pure-Go Jev MCP server (requires `make -C go sdk-link` once first)
make -C go sdk-link
go -C go/jev-gate/cmd/jev-mcp build -o ../../../bin/jev-mcp-go .

# Build the mechanical failure-assertion wrapper
go -C go/verifier-expect-fail build -o ../bin/verifier-expect-fail .
```

## Federated Registry and Distribution

[`federated/registry.json`](federated/registry.json) is the single source of truth for [`install.sh`](install.sh) (a thin Bash shim that delegates to [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install)). Target paths default to `~/.pig/agent/extensions` (overridable via `--dest-dir <DIR>` or `PI_EXT_DEST_DIR`).

### Registry Categories (21 Entries)

| Category | Count | Registry Entries | Installer Behavior |
| --- | --- | --- | --- |
| `native` | 13 | `auto-continue-go`, `cache-stats`, `codegraph-go-ext`, `tool-guard`, `jev-gate-go`, `no-tables-go`, `pi-emphasis`, `pi-env`, `pi-my-compact-ui`, `pi-tinyfish`, `pi-vcc`, `rpiv-ask-user-question`, `deliver-report` | Loaded directly by PiG from `<destDir>/<destName>/go.mod`; inspected read-only during `--list` and `--audit` |
| `hosted` | 4 | `auto-continue`, `no-tables`, `jev-gate`, `magpie-image` | MD5-idempotent `0644` copy from `extensions/<name>/src/<name>.ts`, skipped automatically when an active `<destDir>/<name>/go.mod` native Go directory takes over |
| `federated` | 2 | `codegraph-go`, `pi-cache-stats` | Cascades to the upstream host repository's `integrations/pi/install.sh` with `PI_EXT_DEST`, skipped automatically when the native Go directory is active |
| `external` | 2 | `herdr-agent-state`, `moshi-hooks` | Out-of-band managed files (`herdr-agent-state.ts` is enforced by a hardcoded `neverWrite` denylist); read-only inspected by `--audit` and never written |

### TypeScript and Federated Entries

- **[`extensions/magpie-image`](extensions/magpie-image)** (`hosted`, TypeScript-only): Registers the local Magpie gateway (`POST http://127.0.0.1:3425/v1/images/generations`, configurable via `MAGPIE_IMAGE_BASE_URL` and `MAGPIE_IMAGE_MODEL`) under distinct provider ID `magpie-image` so `models.generateImages()` works without overwriting chat models under provider `magpie`.
- **[`extensions/auto-continue`](extensions/auto-continue)**, **[`extensions/no-tables`](extensions/no-tables)**, **[`extensions/jev-gate`](extensions/jev-gate)** (`hosted`): TypeScript counterparts for Node-enabled Pi environments; superseded on PiG hosts by `auto-continue-go`, `no-tables-go`, and `jev-gate-go`.

### Installer and Audit Usage

```bash
# List all 21 registered entries, their authority kind, and live status
bash install.sh --list

# Read-only audit: MD5 drift, permissions, native Go takeover, and unregistered files
bash install.sh --audit

# Rehearse installation without modifying the filesystem
bash install.sh --dry-run --all

# Stage hosted and federated TypeScript extensions into an isolated directory
bash install.sh --dest-dir /tmp/pi-ext-staging --all

# Install a specific hosted extension when Node.js is available
bash install.sh magpie-image
```

### Zero-Node Host & Native Coexistence Guarantees

- **Native Go Takeover & Self-Healing**: Whenever `<destDir>/<name>/go.mod` exists for a `hosted` or `federated` target, `install.sh` skips writing `<name>.ts` and removes any stale `<name>.ts` file or dangling symlink so duplicate event handlers cannot fire.
- **Zero-Node Crash Prevention**: On hosts without `node` in `PATH`, writing `.ts` files into `~/.pig/agent/extensions` would cause PiG startup failure when no native Go directory takes over. `install.sh --all` automatically skips unprotected `.ts` entries (and removes stale `.ts` files), while explicit named `.ts` installs fail closed unless `--dest-dir <staging-dir>` or `PI_EXT_ALLOW_ZERO_NODE_TS=1` is passed.
- **Hard `neverWrite` Denylist**: `herdr-agent-state.ts` is protected both in `federated/registry.json` (`neverWrite`) and in a compiled Go denylist inside `pi-ext-install`, guaranteeing zero writes even if registry metadata is altered.

## Development and Verification

### PiG SDK Staging and Module Guard

Native Go extensions import `github.com/MichaelKinsy/PiG/extensions/sdk`. During local development, `make -C go sdk-link` resolves the newest staged SDK directory under `${PIG_HOME:-~/.pig}/state/pigsdk/sdk-*` to the gitignored symlink `go/pigsdk`.

To protect PiG's own compile-time SDK staging channel (`GOWORK=off`), `make -C go mod-guard` statically verifies:

1. No component `go.mod` or `go/go.work` contains a `replace` directive for `github.com/MichaelKinsy/PiG/extensions/sdk` (the sole permitted exception is `go/jev-gate/cmd/jev-mcp/go.mod`, whose standalone CLI `replace` must point strictly to `../../../pigsdk`).
2. `go/go.work` includes `./pigsdk` and every active top-level Go module.

### Running `make check`

[`Makefile`](Makefile) exposes `make check` as the single repository verification entrypoint:

```bash
make check
```

`make check` runs two stages in order:

1. **`make install-check`**: Validates Bash syntax (`bash -n install.sh tests/install.test.sh`), runs `GOWORK=off go test -race -count=1 ./cmd/pi-ext-install/...`, and executes the 86-assertion end-to-end installer test matrix ([`tests/install.test.sh`](tests/install.test.sh)) when `jq` is installed.
2. **`make go-check`** (`make -C go check`): Runs `mod-guard`, `fmt-check` (`gofmt -l`), `sdk-link`, `go vet ./...`, `go build ./...`, and `env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./...` across the root `go` module and all 15 active component modules (`auto-continue`, `cache-stats`, `codegraph-go`, `deliver-report`, `jev-gate`, `jev-gate/cmd/jev-mcp`, `no-tables`, `pi-emphasis`, `pi-env`, `pi-my-compact-ui`, `pi-tinyfish`, `pi-vcc`, `rpiv-ask-user-question`, `tool-guard`, and `verifier-expect-fail`).

In GitHub Actions ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)), runners without a local PiG installation execute `make install-check` and `make -C go mod-guard`, while hosts with PiG staged under `~/.pig/state/pigsdk` run the full `make check` suite.
