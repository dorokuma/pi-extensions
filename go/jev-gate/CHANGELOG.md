# Changelog — go/jev-gate

## [Unreleased]

## [0.5.4] - 2026-12-26

### Security

- **Hardened interpreter & env unwrapping in `identity.go`** (`fdafeff`): unwrap `env` and leading `KEY=VAL` assignments before interpreter checks in `isAgyTokens` / `isPiPigTokens`, add per-family (`node`/`python`/`sh`/`bash`) flag tables, and support bounded recursive multi-layer interpreter penetration.

### Fixed

- **Reduced temp file churn in `cmd/jev-mcp` concurrency tests** (`fdafeff`): replaced O(N) per-round marker files with O(1) per-writer counter files in `TestWriteFileAtomicConcurrent`.

## [0.5.3] - 2026-12-10

### Changed

- **Non-root kernel-verified Magpie Hub identity support** (`resolveMagpieHubParent` in `identity.go`): added optional `ReadUID` (`/proc/<pid>/status` `Uid:` real == effective >= 0), `LookupUIDHome` (`os/user.LookupId` system account lookup, never `$HOME`), `VerifyAdminOwnedSystemMagpieExe`, `VerifyAdminOwnedReadOnlyDir`, `VerifyAdminOwnedXDGDataDir`, and `VerifyAdminProvisionedUserMagpieUnit` hooks on `IdentityEnv` (backfilled only when `!customProcReaders`, keeping existing 5-reader unit tests hermetically isolated from host `/proc` and host filesystems). For `parentUID > 0`, never trusts user-writable `<uidHome>/.local/bin/magpie` (`/root/.local/bin/magpie` remains `parentUID == 0` only): requires `root`-owned (`Uid == 0`), non-group/world-writable (`Perm&0o022 == 0`), non-symlink `/usr/local/bin/magpie` across its full ancestor directory chain (`/`, `/usr`, `/usr/local`, `/usr/local/bin`), zero `-c`/`--config`/`-config` daemon config override arguments, and clean daemon/manager environments across both `hop1Env` and `grandEnv` (blocking path/binary redirect keys `APPIMAGE`, `APPDIR`, `MAGPIE_BIN_DIR`, `MAGPIE_EXECUTABLE`, `MAGPIE_CONFIG*`, `MAGPIE_HOME*`, `MAGPIE_DATA*`, non-empty `LD_*` and `SYSTEMD_*` other than decimal `SYSTEMD_EXEC_PID`, and unverified `HOME`/`XDG_*` paths while permitting normal runtime keys such as `MAGPIE_WEB_KEY`/`MAGPIE_ADDR`, `root`-owned read-only `XDG_CONFIG_HOME`/`XDG_CONFIG_DIRS`/`XDG_DATA_DIRS` targets including unmaterialized distro paths like `/var/lib/snapd/desktop` under a verified `root`-owned depth `>= 2` parent, and the `60-flatpak` user export path `~/.local/share/flatpak/exports/share` iff its `systemd` subdirectory does not exist). User-level `0::/user.slice/user-<uid>.slice/user@<uid>.service/{app.slice/,session.slice/,}magpie.service` coexists with Magpie's live `~/.config/magpie` runtime directory while requiring a `root`-owned static unit (and optional `magpie.service.d`/`service.d` drop-ins) under `/etc/systemd/user`, `/usr/lib/systemd/user`, or `/lib/systemd/user`, line-by-line key auditing of `~/.config/environment.d/*`, and full directory scans across `/run/user/<uid>/systemd/*` and user systemd directories rejecting any `magpie.service*`, `service.d`, `*.service.d`, or alias symlinks targeting `magpie.service`.
- **Dynamic user-home lazy schema directories in `cmd/jev-mcp`**: extracted `jevSchemaDirsForHome(home)` (`os.UserHomeDir()` falling back to `os/user.Current()`) so `<home>/.gemini/antigravity-cli/mcp/jev` is always targeted while `<home>/.agy-pro-home/.gemini/antigravity-cli/mcp/jev` is appended only when `<home>/.agy-pro-home` already exists.

## [0.5.2] - 2026-12-08

### Changed

- Migrated subagent negative-marker role environment detection in `identity.go` (process environment and ancestor `/proc` environ scans across extension, direct MCP, and Magpie Hub modes) to `DISPATCH_ROLE`, added `codex` to `forbiddenExecutableBases` so nested `codex -> pig` / MCP ancestries fail closed at S4, and pruned retired legacy tool-bridge binary names while preserving all active agent/orchestrator checks (`claude`, `claude-code`, `claude-pty`, `codex`, `dispatch-agent`, `dispatch-agent-go`, `grok`, `pi`, `pig`, `agy`, `antigravity`).

## [0.5.1] - 2026-12-08

### Fixed

- Cleaned up dangling `README.md` and `VERSIONING.md` references in package and symbol doc comments across `extension.go`, `gate.go`, `identity.go`, and `cmd/jev-mcp/main.go` (`19f097b`), inlining self-contained notes on PiG SDK subagent provider clearing, deterministic probability-key sorting, Magpie Hub host-instance verification, and SemVer `-ldflags` version injection.

## [0.5.0] - 2026-11-30

### Added

- **Magpie Hub host-service proof for MCP mode with no
  `HC_TERMINAL_ID`** (`resolveMagpieHubParent` in `identity.go`): when the
  MCP server runs hosted by the resident `magpie.service` daemon
  (`mcpMode && HC_TERMINAL_ID == ""` — the **raw** value, so an
  all-whitespace id such as `" "` never enters the branch), the branch
  verifies the host *service instance* from the kernel instead of querying
  hc: the direct parent's `/proc/<pid>/exe` must resolve to the hard-coded
  `/root/.local/bin/magpie` (argv[0] is maskable, the kernel exe link is
  not), its `/proc/<pid>/cgroup` must carry the exact unified-hierarchy
  line `0::/system.slice/magpie.service` matched **byte-exactly per LF**
  (nothing is trimmed), the raw argv of this process and the daemon plus
  the daemon's environ must all be readable, and the daemon's raw argv[1]
  must be a magpie service subcommand. The collection is **targeted at
  three hops** — no `readAncestorChain` walk: hop 0 (this process) reads
  stat/argv/environ, hop 1 (the daemon) reads stat/argv/environ/exe/cgroup,
  and hop 2 (PID 1) reads **stat only**, as the topology endpoint (its
  cmdline/argv/environ are never read). The first two hops must carry no
  negative launch marker. This mode never proves the calling client and
  never connects to hc; the environment supplies no positive proof (it
  only selects the branch and feeds the negative markers), so no exported
  variable can forge it. The mode also **skips the independent
  lazy-schema write** — the resident daemon has no agy/antigravity reader,
  so writing would only leave an unconsumed copy.

### Fixed

- `isMagpieServiceCgroup` now matches the unified-hierarchy line **byte-exactly
  per LF** (`line == "0::/system.slice/magpie.service"` with nothing trimmed,
  never `strings.TrimSpace` and never a trailing-`\r` trim):
  `/proc/<pid>/cgroup` is LF-separated on Linux, so a line carrying a stray
  `\r` — an isolated `\r` (`0::/system.slice/magpie.service\r`) or a
  CRLF-terminated read (`...service\r\n`) — is a *different* line and no
  longer matches, exactly like a legacy v1 controller line carrying the
  same path (`1:name=systemd:/system.slice/magpie.service`) or a path with
  one leading/trailing ASCII space.
- `parseProcArgv` (extracted from `readProcArgv`) preserves internal and
  trailing empty argv entries instead of dropping them, so
  `["magpie", "", "web"]` keeps its token boundaries — dropping them
  shifted every later argument left and silently rewrote the boundaries
  both the negative-marker scan and the daemon-subcommand check rely on.
  A cmdline carrying no argument at all (nothing but NUL bytes) still
  returns nil.
- The Magpie Hub branch now splits on the **raw** `HC_TERMINAL_ID` being
  `""`: an id that is present but all whitespace (`" "`, `"\t"`) is a
  *present* id, so it stays on the hc path and is rejected by the
  dedicated S1 blank rejection (`S1: HC_TERMINAL_ID is blank, not a
  terminal address` — the dedicated blank check runs before the
  `^t[0-9a-z]+$` shape check, which still sees the trimmed value,
  preserving hc's normalization of whitespace around a valid id)
  instead of silently selecting the hub branch.
- The Magpie Hub negative-marker scan is limited to the first two hops
  (this process and the daemon) — exactly the two hops whose raw argv and
  the daemon's environ were just forced readable. PID 1 is the topology
  endpoint, not an audited hop, so only its **stat** is read: the targeted
  three-hop collection never calls `ReadCmdline`/`ReadArgv`/`ReadEnviron`
  for PID 1, and its unreadable cmdline/environ is never mistaken for
  "clean" (a marker on it can neither reject nor allow).

## [0.4.0] - 2026-11-25

### Breaking Changes

- **Removed classic herdr identity support** (`herdr.sock` / `HERDR_PANE_ID`): herdr-core (`hc` via `HC_TERMINAL_ID` + `terminal.get` on `/run/user/0/herdr-core/default.sock`) is now the sole terminal identity verification path for both the extension and `cmd/jev-mcp`, aligned with `go/exclude-tools-guard` v0.2.0+ and the TypeScript `jev-gate` / `exclude-tools-guard` extensions.
  - `HC_TERMINAL_ID` must match `^t[0-9a-z]+$` and the `terminal.get` record must be live (when `state` is present), top-level (`parent` is JSON `null`), and carry a positive `pid`; any failure resolves fail-closed to subagent.
  - **Migration**: Sessions relying on classic `HERDR_*` pane identity now resolve as subagent; run inside a herdr-core (`hc`) terminal or accept the subagent tool set.

## [0.3.0] - 2026-11-24

### Added

- Recognize `claude`, `claude-code`, `claude-pty`, `dispatch-agent-go`, and `/claude/versions/` path segments in process ancestry checks so a Claude-family runtime appearing between the process and the pane shell fails closed in both extension and `cmd/jev-mcp` modes (also synced to `exclude-tools-guard` Go and TS).

### Fixed

- `cmd/jev-mcp`: Tolerate `tools/call` `params.arguments` delivered as a JSON-encoded string (up to 3 nested string layers) from tool bridges instead of silently falling back to `{}`; non-object or invalid JSON values now return an explicit tool error.

## [0.2.0] - 2026-11-10

### Added

- Support for herdr-core (`hc`) terminal identity verification (shared by the extension, `cmd/jev-mcp`, and `go/exclude-tools-guard`): when `HERDR_PANE_ID` is empty and `HC_TERMINAL_ID` matches `^t[0-9a-z]+$`, queries `/run/user/0/herdr-core/default.sock` with JSON-RPC 2.0 `terminal.get` and verifies matching `id`/`address`, `"live"` state (when present), explicit `parent: null` (top-level terminal), and `pid > 0` before running process ancestry checks (`HC_TERMINAL_SOCKET` is ignored).

## [0.1.1] - 2026-11-03

### Added

- Added `--version` flag and injectable build version (`-ldflags "-X main.version=X.Y.Z"`, defaulting to `dev`); MCP `initialize` `serverInfo.version` now reports the build version instead of hardcoded `1.0.0`.

## [0.1.0] - 2026-11-03

Initial release. Go port of the `jev-gate` Pi extension (judgement-evidence verifier gate) plus the `cmd/jev-mcp` MCP server binary.

### Fixed

- Set `User-Agent: jev/1.0` on requests to the magpie gateway so usage stats attribute traffic to `jev` instead of Go's default `Go-http-client/1.1`.
