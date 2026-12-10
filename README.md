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

Use `bash install.sh` to inspect installed extensions, check for file drift, or sync TypeScript extensions (defaults to `~/.pig/agent/extensions`, overridable via `--dest-dir <DIR>` or `PI_EXT_DEST_DIR`):

```bash
# List all 22 registered extensions and their live status
bash install.sh --list

# Run a read-only audit of checksums, permissions, and unregistered files
bash install.sh --audit

# Preview sync actions without modifying any files
bash install.sh --dry-run --all

# Stage TypeScript extensions into a separate directory
bash install.sh --dest-dir /tmp/pi-ext-staging --all

# Install a single hosted TypeScript extension on a Node-enabled host
bash install.sh magpie-image
```

### Safe Coexistence Rules

| Category | Count | How `install.sh` Handles It |
| --- | --- | --- |
| `native` | 14 | Loaded directly by PiG from `~/.pig/agent/extensions/<name>/go.mod`; checked read-only by `--list` and `--audit` |
| `hosted` | 4 | Copied from `extensions/<name>/src/<name>.ts`, or skipped automatically when a matching native Go directory exists |
| `federated` | 2 | Delegates to the upstream repo's `integrations/pi/install.sh` when no native Go directory is active |
| `external` | 2 | Out-of-band files (`herdr-agent-state`, `moshi-hooks`) inspected read-only during `--audit` and never modified |

- **Native Go priority**: When `<destDir>/<name>/go.mod` exists, `install.sh` skips copying `<name>.ts` and removes leftover `.ts` files so duplicate hooks never fire.
- **Node-free host protection**: On hosts without `node` in `PATH`, `install.sh --all` automatically skips `.ts` extensions that have no native Go replacement, preventing PiG startup errors.
- **External file protection**: Out-of-band files such as `herdr-agent-state.ts` are checked read-only during `--audit` and are never overwritten.

## Extensions

### Native Go Extensions for PiG (14 Modules)

| Extension | What It Solves |
| --- | --- |
| [`go/auto-continue`](go/auto-continue) | Automatically resumes multi-step tasks when the assistant stops early and no user input or error is pending |
| [`go/no-tables`](go/no-tables) | Converts Markdown tables that wrap poorly in terminals into clean bullet lists, and repairs broken headings or code blocks |
| [`go/cache-stats`](go/cache-stats) | Displays live per-turn and cumulative prompt-cache hit rates in the TUI status bar, with `/cache-stats` prefix diagnostics |
| [`go/tool-guard`](go/tool-guard) | Hides orchestrator-only tools (`jev_check`, `ask_user_question`) inside subagent sessions while keeping standard file and shell tools enabled |
| [`go/jev-gate`](go/jev-gate) | Runs fast pre-call local classification checks (`jev_check`) via the `magpie-jev` gateway across 5 review tasks (`contract_lint`, `gate_scan`, `return_triage`, `disagreement`, `source_audit`) |
| [`go/codegraph-go`](go/codegraph-go) | Connects PiG sessions on demand to a local [`codegraph-go`](https://github.com/dorokuma/codegraph-go) server for symbol and call-graph queries |
| [`go/pi-vcc`](go/pi-vcc) | Compacts long conversation history into numbered `#N` summaries (`/pi-vcc`) and provides the `vcc_recall` tool and `/pi-vcc-recall` command to search or expand earlier turns |
| [`go/pi-my-compact-ui`](go/pi-my-compact-ui) | Groups consecutive tool calls into a compact TUI layout and folds verbose thinking blocks |
| [`go/rpiv-ask-user-question`](go/rpiv-ask-user-question) | Opens an interactive TUI multiple-choice prompt (`ask_user_question`) with multi-select, Markdown preview, external editor input, and 9 locales |
| [`go/pi-emphasis`](go/pi-emphasis) | Adapts Markdown emphasis styling automatically to the active TUI color theme |
| [`go/pi-env`](go/pi-env) | Loads environment variables from project `.pi/settings.json` and global `settings.json` with `$VAR` expansion and `/env` inspection |
| [`go/pi-tinyfish`](go/pi-tinyfish) | Searches the web and fetches up to 10 URLs per request through TinyFish with clear line and byte truncation limits |
| [`go/deliver-report`](go/deliver-report) | Delivers completed subagent reports (up to 1 MiB, 35s timeout) back to the parent `dispatch-report` terminal |
| [`go/tool-loop-guard`](go/tool-loop-guard) | Stops repetitive tool-call and temporary debug-script loops in place while allowing paginated file reads and post-edit verification checks |

### TypeScript and Upstream Federated Entries

- **[`extensions/magpie-image`](extensions/magpie-image)**: Registers image generation (`POST http://127.0.0.1:3425/v1/images/generations`, configurable via `MAGPIE_IMAGE_BASE_URL` and `MAGPIE_IMAGE_MODEL`) under provider `magpie-image` without overwriting chat models under `magpie`.
- **Node Pi counterparts & upstream entries**: [`extensions/auto-continue`](extensions/auto-continue), [`extensions/no-tables`](extensions/no-tables), and [`extensions/jev-gate`](extensions/jev-gate) serve Node-based Pi hosts, while `codegraph-go` and `pi-cache-stats` delegate to their upstream repository installers when native Go directories are absent.

## Standalone CLI Tools

| Path | Binary | Purpose |
| --- | --- | --- |
| [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) | `pi-ext-install` | Go installer and auditor backing `bash install.sh` (`--list`, `--audit`, `--dry-run`, `--all`) |
| [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) | `jev-mcp` (`jev-mcp-go`) | Standalone stdio MCP server exposing `jev_check` to external MCP clients while blocking subagent self-checks |
| [`go/verifier-expect-fail`](go/verifier-expect-fail) | `verifier-expect-fail` | Test verification wrapper asserting non-zero exit codes, `--expect-re` matches, and `--min-tests` counts across Go, Python, and Rust |
| [`go/examples/hello`](go/examples/hello) | `Extension()` | Minimal PiG Extension SDK starter example registering `hello_ping` (`make -C go examples-smoke`) |

Build the standalone CLI binaries:

```bash
# Build the installer CLI
go -C go build -o bin/pi-ext-install ./cmd/pi-ext-install

# Link the local staged PiG SDK once, then build the Jev MCP server
make -C go sdk-link
go -C go/jev-gate/cmd/jev-mcp build -o ../../../bin/jev-mcp-go .

# Build the expected-failure verification wrapper
go -C go/verifier-expect-fail build -o ../bin/verifier-expect-fail .
```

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

Native Go modules compile against `github.com/MichaelKinsy/PiG/extensions/sdk`. Running `make -C go sdk-link` links `go/pigsdk` to the latest staged SDK under `${PIG_HOME:-~/.pig}/state/pigsdk/sdk-*`, and `make -C go mod-guard` verifies that module files do not override PiG's runtime SDK path.

Run the full installer and Go workspace verification suite via [`Makefile`](Makefile):

```bash
make check
```
