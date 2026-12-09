# Changelog — go/tool-guard

## [Unreleased]

### Upgrade / Migration

- **从 `exclude-tools-guard` 升级到 `tool-guard`**：`federated/registry.json` 是唯一数据源，hosted `exclude-tools-guard`（TS）条目已随改名移除，`tool-guard` 以 native Go 扩展条目登记（`category: native`，`targetPath` = `/root/.pig/agent/extensions/tool-guard`）。`bash install.sh` 只管理 hosted/federated 扩展，不按名安装 native 扩展（对 native 条目直接拒绝：`refusing to install native Go extension`），native Go 扩展由 PiG 按 `<destDir>/<destName>/go.mod` 加载。升级核查本地状态用只读审计：`bash install.sh --audit`，`tool-guard` 行应显示 `NATIVE — native Go active (/root/.pig/agent/extensions/tool-guard)`；若 dest-dir 内仍残留旧 `exclude-tools-guard` 软链或旧 `exclude-tools-guard.ts`，可在 `bash install.sh --audit` 输出的 `UNREGISTERED_ENTRY` 明细中核对：软链先按文件类型匹配，即使名称以 `.ts` 结尾也列为 `WARN: UNREGISTERED — symlink entry in dest-dir`；顶层普通 `.ts` 文件归入 `other *.ts`，除明细行外还在汇总中额外提示 `WARN: unregistered *.ts`。严禁直写 live 目录 `/root/.pig/agent/extensions/`，也不要保留旧 `exclude-tools-guard.ts`，避免新旧扩展并存导致事件重复注册。

### Changed

- **改名 `go/exclude-tools-guard` → `go/tool-guard`**：Go module 路径、`package toolguard`、`sdk.New("tool-guard")`、packed-cell 成员键夹具（`PIG_EXT_SOCKET_TOOL_GUARD`）全仓同步；`go/go.work`、`go/jev-gate`、`federated/registry.json` 联动收口。身份解析/工具排除核心能力（`ResolveAgentIdentity`、`IsSubagentSession`、`FilterActiveTools`、`EnforceToolExclusions`、`CleanPromptOptions`、`StripAddendumBlock`、`DetectSubprocessForm` 等）完整保留，`DetectSubprocessForm` 仍按 `PIG_EXT_SOCKET_` 前缀扫描。
- **职责收敛为三项核心能力**：本组件只负责子代理 fail-closed 身份识别、按角色排除工具（子代理排除 `jev_check` / `ask_user_question`）与清理子代理 `<addendum>` 提示；`Extension()` 仅注册 `session_start` 与 `before_agent_start` 两个事件。

### Removed

- **移除 bash 只读滥用事后拦截引擎**（`bash_guard.go` + `bash_guard_test.go`）：含 `tool_call`(bash) 拦截、`tool_result`(codemode) 降级状态机、`PIG_BASH_READ_GUARD` 模式开关、按 `sessionID` 的活动工具集快照与 shell 词法分析/审计日志代码，`tool-guard` 内不再保留任何 bash 拦截逻辑。治本方案改为结构性约束：`codemode.mode = "only"` 引导用 codemode 批量聚合 `tools.read` / `tools.grep`，同时 `+grep` / `+find` / `+ls` 原生工具全面解禁，不再依赖 `bash` 事后拦截。


## [0.4.1] - 2026-12-08

### Changed

- **补齐 `DISPATCH_ROLE` 负向环境标记与 S4 祖先环境扫描**：在 `SubagentLaunchMarker` 首项增加 `DISPATCH_ROLE` 非空判定，并在 S4 祖先链扫描中读取 `/proc/<pid>/environ` 拦截祖先进程携带的 `DISPATCH_ROLE`、`PI_SUBAGENT=1` 或 `PI_ROLE` 标记（对齐 `go/jev-gate` 身份协议）。
- **补齐 S4 现役运行时祖先黑名单**：保持 `hostIndex` 宿主锚定仅认 `pi` / `pig` / `claude` 家族不变，在 S4 中间祖先扫描中额外拦截 `agy`、`antigravity`、`codex`、`grok`、`dispatch-agent` 与 `dispatch-agent-go`（含 GNU `env` 与解释器包装穿透），并清理旧注释。

## [0.4.0] - 2026-12-08

### Changed

- **放开原生基础工具**（`55b3331`）：清空全局 `excludedTools`，对主代理与子代理会话直接开放 `grep`、`find`、`ls`、`bash` 原生工具（子代理仍排除主代理专属的 `jev_check` 与 `ask_user_question`）。

### Removed

- **移除已退役 `codemode` 互锁策略与 `ctxmode` 进程名识别**（`55b3331`）：随 `ctxmode` / `ctx-orchestrate` 退役下线，移除 `EnforceToolExclusions` 中基于 `ctx_search_digest` 与 `[codemode-guard:v1]` 的 `codemode` 互锁探测及告警逻辑，并从 `IsAgentRuntimeCmdline` 移除 `ctxmode` 进程名匹配。

## [0.3.0] - 2026-11-24

### Added

- **codemode 互锁守卫**：当过滤后的激活工具集仍包含 `codemode` 时，每次评估会检查嵌套调用守卫是否就位，需同时满足以下三项条件才保留 `codemode`，否则将其剥离：
  - 已注册名为 `ctx_search_digest` 的工具；
  - 该工具并非 `.ts` 实现（TS 移植版无嵌套调用守卫）；
  - 其描述携带能力标记 `[codemode-guard:v1]`。
- **探测失败 fail-closed**：工具列表查询报错或守卫缺失时，记录告警并将 `codemode` 从激活集剥离，同时继续照常应用基础排除集。

## [0.2.0] - 2026-11-22

### Added

- Recognize Claude Code (`claude`, `claude-code`, `claude-pty`, and `/claude/versions/` paths) as agent runtimes in both subprocess and fused-process identity checks.
- Isolate the per-call argument cache when no explicit cache is provided so isolated checks never inherit markers from the process-wide cache.

### Breaking Changes

- **Removed classic herdr identity support** (`herdr.sock` / `HERDR_PANE_ID`): herdr-core (`hc` via `HC_TERMINAL_ID` + `terminal.get`) is now the sole terminal identity verification path.
  - `HC_TERMINAL_ID` must match `^t[0-9a-z]+$` and the `terminal.get` record must be live, top-level (`parent` is JSON `null`), and carry a positive `pid`; any failure resolves fail-closed to subagent.
  - **Migration**: Sessions relying on classic `HERDR_*` pane identity now resolve as subagent; run inside a herdr-core (`hc`) terminal or accept the subagent tool set.

## [0.1.0] - 2026-11-10

Initial release. Go port of the `exclude-tools-guard` Pi extension: strips dispatch-layer tools from the visible tool set per role.

### Added

- Support for herdr-core (`hc`) terminal identity verification: when `HERDR_PANE_ID` is empty and `HC_TERMINAL_ID` matches `^t[0-9a-z]+$`, queries `/run/user/0/herdr-core/default.sock` with JSON-RPC 2.0 `terminal.get` and verifies a live, top-level (`parent` is JSON `null`) terminal record with `pid > 0` before running process ancestry checks.

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/exclude-tools-guard/v0.4.1...HEAD
[0.4.1]: https://github.com/dorokuma/pi-extensions/compare/go/exclude-tools-guard/v0.4.0...go/exclude-tools-guard/v0.4.1
[0.4.0]: https://github.com/dorokuma/pi-extensions/compare/go/exclude-tools-guard/v0.3.0...go/exclude-tools-guard/v0.4.0
[0.3.0]: https://github.com/dorokuma/pi-extensions/compare/go/exclude-tools-guard/v0.2.0...go/exclude-tools-guard/v0.3.0
[0.2.0]: https://github.com/dorokuma/pi-extensions/compare/go/exclude-tools-guard/v0.1.0...go/exclude-tools-guard/v0.2.0
