<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/logo-light.svg">
  <img alt="pi-extensions logo" src="assets/logo-light.svg" width="64" height="64">
</picture>

# pi-extensions

**Native Go and TypeScript extensions, role safety guards, and installer tooling for PiG and Pi coding agents.**

[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&labelColor=18181b&logo=go)](https://go.dev)
[![Go Extensions: 14](https://img.shields.io/badge/Go%20Extensions-14-818cf8?style=flat-square&labelColor=18181b)](#extensions)
[![Registry Entries: 22](https://img.shields.io/badge/Registry%20Entries-22-34d399?style=flat-square&labelColor=18181b)](#quick-start)
[![PiG & Pi](https://img.shields.io/badge/Runtime-PiG%20%2F%20Pi-fbbf24?style=flat-square&labelColor=18181b)](#extensions)

[Quick Start](#quick-start) · [Extensions](#extensions) · [Standalone CLI Tools](#standalone-cli-tools) · [Development](#development)

**English** · [简体中文](README.zh-CN.md)

</div>

`pi-extensions` houses 14 zero-Node Go extensions ([`go/`](go)) loaded directly by PiG alongside TypeScript extensions ([`extensions/`](extensions)) for Node-enabled Pi setups. All 22 managed, upstream, and external entries are tracked in [`federated/registry.json`](federated/registry.json) and inspected or synced through [`install.sh`](install.sh).

## Quick Start

`install.sh` requires **Go 1.26+** installed locally because it builds or runs the Go installer from source rather than downloading prebuilt release binaries. On a fresh clone before `make -C go sdk-link` has been run (or on a host without PiG installed), prefix commands with `GOWORK=off` (or build `go/bin/pi-ext-install` once first). By default, `install.sh` targets `~/.pig/agent/extensions` (overridable via `--dest-dir <DIR>` or `PI_EXT_DEST_DIR`):

```bash
# List all 22 registered extensions and their live status
GOWORK=off bash install.sh --list

# Run a read-only audit of checksums, permissions, and unregistered files
GOWORK=off bash install.sh --audit

# Preview sync actions without modifying any files
GOWORK=off bash install.sh --dry-run --all

# Stage TypeScript extensions into a separate directory
GOWORK=off bash install.sh --dest-dir /tmp/pi-ext-staging --all

# Install a single hosted TypeScript extension on a Node-enabled host
GOWORK=off bash install.sh magpie-image
```

### Safe Coexistence Rules

Deploy native Go extensions by symlinking or copying `go/<module>` to `~/.pig/agent/extensions/<destName>` so PiG loads them directly; `install.sh` inspects `native` entries read-only and never writes or installs them.

| Category | Count | How `install.sh` Handles It |
| --- | --- | --- |
| `native` | 14 | Loaded directly by PiG from `<destDir>/<destName>/go.mod`; checked read-only by `--list` and `--audit` without writing |
| `hosted` | 4 | Copied from `extensions/<name>/src/<name>.ts`, or skipped automatically when a matching `<destDir>/<destName>/go.mod` exists |
| `federated` | 2 | Delegates to the upstream repo's `integrations/pi/install.sh` when no matching `<destDir>/<destName>/go.mod` is active |
| `external` | 2 | Out-of-band files (`herdr-agent-state`, `moshi-hooks`) inspected read-only during `--audit` and never modified |

- **Native Go priority**: When `<destDir>/<destName>/go.mod` exists (aligned with the target `.ts` basename, such as `pi-cache-stats` installing as `cache-stats.ts` alongside `cache-stats/`), `install.sh` skips copying `<destName>.ts` and removes leftover `.ts` files so duplicate hooks never fire.
- **Node-free host protection**: Applies only to the default `~/.pig/agent/extensions` directory when `node` is not in `PATH`: `--all` automatically skips `.ts` extensions that have no native Go replacement, while installing one by name exits with an error. Staging into another directory via `--dest-dir` or setting `PI_EXT_ALLOW_ZERO_NODE_TS=1` bypasses this restriction.
- **External file protection**: Out-of-band files such as `herdr-agent-state.ts` are checked read-only during `--audit` and are never overwritten.

## Extensions

### Native Go Extensions for PiG (14 Modules)

| Extension | What It Solves |
| --- | --- |
| [`go/auto-continue`](go/auto-continue) | Automatically resumes multi-step tasks when the assistant stops early and no user input or error is pending |
| [`go/no-tables`](go/no-tables) | Converts Markdown tables that wrap poorly in terminals into clean bullet lists, and repairs broken headings or code blocks |
| [`go/cache-stats`](go/cache-stats) | Displays live per-turn and cumulative prompt-cache hit rates in the TUI status bar, with `/cache-stats` prefix diagnostics |
| [`go/tool-guard`](go/tool-guard) | Hides orchestrator-only tools (`jev_check`, `ask_user_question`) inside subagent sessions while keeping standard file and shell tools enabled |
| [`go/jev-gate`](go/jev-gate) | Registers the `magpie-jev` classifier provider and `jev_check` tool for 5 post-hoc review tasks on subagent returns and pre-release checks (`contract_lint`, `gate_scan`, `return_triage`, `disagreement`, `source_audit`); payloads route via the local Magpie gateway to cloud **Cloudflare Workers AI Clef** (never pass unredacted secrets) |
| [`go/codegraph-go`](go/codegraph-go) | Spawns a local [`codegraph-go`](https://github.com/dorokuma/codegraph-go) subprocess on demand, providing the `codegraph` tool and `/codegraph-start`, `/codegraph-stop`, and `/codegraph-info` commands |
| [`go/pi-vcc`](go/pi-vcc) | Compacts long conversation history into numbered `#N` summaries (`/pi-vcc`) and provides the `vcc_recall` tool and `/pi-vcc-recall` command to search or expand earlier turns |
| [`go/pi-my-compact-ui`](go/pi-my-compact-ui) | Groups consecutive tool calls into a compact TUI layout and folds verbose thinking blocks |
| [`go/rpiv-ask-user-question`](go/rpiv-ask-user-question) | Opens an interactive TUI multiple-choice prompt (`ask_user_question`) with multi-select, Markdown preview, external editor input, and 9 locales |
| [`go/pi-emphasis`](go/pi-emphasis) | Adapts Markdown emphasis styling automatically to the active TUI color theme |
| [`go/pi-env`](go/pi-env) | Loads environment variables from project `.pi/settings.json` (falling back to `.pig/settings.json`) and global `settings.json` with `$VAR` expansion and `/env` inspection |
| [`go/pi-tinyfish`](go/pi-tinyfish) | Searches the web and fetches up to 10 URLs per request through TinyFish with clear line and byte truncation limits |
| [`go/deliver-report`](go/deliver-report) | Provides the `deliver_report` tool, invoking the `dispatch-report` CLI to deliver subagent reports (up to 1 MiB, 35s timeout) and notify the parent terminal |
| [`go/tool-loop-guard`](go/tool-loop-guard) | Stops repetitive tool-call and temporary debug-script loops in place while allowing paginated file reads and post-edit verification checks |

### TypeScript and Upstream Federated Entries

- **[`extensions/magpie-image`](extensions/magpie-image)**: Registers image generation (`POST http://127.0.0.1:3425/v1/images/generations`, configurable via `MAGPIE_IMAGE_BASE_URL` and `MAGPIE_IMAGE_MODEL`) under provider `magpie-image` without overwriting chat models under `magpie`.
- **Node Pi counterparts & upstream entries**: [`extensions/auto-continue`](extensions/auto-continue), [`extensions/no-tables`](extensions/no-tables), and [`extensions/jev-gate`](extensions/jev-gate) serve Node-based Pi hosts, while `codegraph-go` and `pi-cache-stats` delegate to their upstream repository installers when native Go directories are absent.
- **Retired archive directories**: `go/herdsman`, `go/moshi-hooks` (do not confuse with the active external `moshi-hooks` extension), `go/pi-context-pruning`, and `extensions/exclude-tools-guard` are archived retired directories and are excluded from the 22 active registry entries.

## Standalone CLI Tools

| Path | Binary | Purpose |
| --- | --- | --- |
| [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) | `pi-ext-install` | Go installer and auditor backing `bash install.sh` (`--list`, `--audit`, `--dry-run`, `--all`) |
| [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) | `jev-mcp` (`jev-mcp-go`) | Standalone stdio MCP server exposing `jev_check` to external MCP clients while blocking subagent self-checks |
| [`go/verifier-expect-fail`](go/verifier-expect-fail) | `verifier-expect-fail` | Test verification wrapper asserting non-zero exit codes, `--expect-re` matches, and `--min-tests` counts across Go, Python, and Rust |

[`go/examples/hello`](go/examples/hello) (`Extension()`) is a minimal PiG Extension SDK example package rather than a standalone CLI binary; running `make -C go examples-smoke` loads `hello_ping` in a local PiG installation and consumes one model request.

Register `jev-mcp-go` in any standard MCP client when using `jev_check` outside PiG:

```json
{
  "mcpServers": {
    "jev-gate": {
      "command": "/path/to/pi-extensions/go/bin/jev-mcp-go"
    }
  }
}
```

## Development

Build the standalone CLI binaries (the two pure standard-library tools build with `GOWORK=off` before linking the PiG SDK):

```bash
# Build the installer CLI (pure standard library)
GOWORK=off go -C go build -o bin/pi-ext-install ./cmd/pi-ext-install

# Build the expected-failure verification wrapper (pure standard library)
GOWORK=off go -C go/verifier-expect-fail build -o ../bin/verifier-expect-fail .

# Link the local staged PiG SDK once, then build the Jev MCP server
make -C go sdk-link
go -C go/jev-gate/cmd/jev-mcp build -o ../../../bin/jev-mcp-go .
```

Native Go modules compile against `github.com/MichaelKinsy/PiG/extensions/sdk`. Running `make -C go sdk-link` links `go/pigsdk` to the latest staged SDK under `${PIG_HOME:-~/.pig}/state/pigsdk/sdk-*`, and `make -C go mod-guard` verifies that module files do not override PiG's runtime SDK path.

Run the full installer and Go workspace verification suite via [`Makefile`](Makefile):

```bash
make check
```
