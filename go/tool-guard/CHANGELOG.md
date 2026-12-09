# Changelog — go/tool-guard

## [Unreleased]

### Upgrade / Migration

- **从 `exclude-tools-guard` 升级到 `tool-guard`**：升级前请先移除旧软链 `/root/.pig/agent/extensions/exclude-tools-guard` 以及任何残留的 `exclude-tools-guard.ts`，再新建指向本组件 `tool-guard` 的软链；避免新旧扩展并存导致事件重复注册。`federated/registry.json` 已是唯一数据源，分发同步仍走 `bash install.sh`，不直写 live 目录。

### Fixed

- 修复 `tokenize` 对裸 `(` / `)` / `>(...)` / `<(...)` / `{}` 的死循环挂死，加入每轮迭代 `pos` 必须前进的防呆守卫；`$((...))` 识别为算术字面量而不是命令替换。
- 修复空词 `''` / `""` 被 `path.Base("")` 误判为 `.`（source）导致整句放行；空段不再丢弃已有命中。
- 修复 heredoc 消费时机（声明行剩余 token 继续解析）、`<<` 精确匹配 / `<<-` 仅剥前导 tab、以及终止行后的语句边界。
- 修复命令选项语义：`command -v/-V` 查询放行、`--help` / `--version` / `rg -V` / `rg --files` 放行（`grep -h` 仍为 `--no-filename`）；`sed` 组合短旗标与所有就地修改形式、`tail` 跟随旗标、`bash/sh -c` 组合短旗标、`echo`/`printf` 多替换逐一分析；`2>&1` / `<&3` fd 复制不再吞掉后续操作数。
- 从审计日志与 `reason` 中移除原命令回显，防止凭据或敏感搜索词进入日志。
- 按 `sessionID` 隔离工具快照与 codemode 降级位（`sessions map[string]*sessionState` + `sync.RWMutex`），移除实例级单例游标；无法确定 session 时使用保守默认且不写共享槽位。
- 管道首段为纯辅助段时继续检查后续带文件/目录操作数的被禁读取器/搜索器；`tee` / `xargs` 从 `sideEffectExternal` 移除，不再洗白 `cat a.go | tee /dev/null`。
- `onCodemodeResult` 仅在 `isError` 且首行以 `Script failed` 开头、`Script sandbox failed:` 出现在末尾 `Script error:` 宿主诊断段内时置降级（脚本输出/`<console_output>` 中的同名文本不降级）；引导文案区分 codemode 激活/降级与嵌套调用。
- 移除 `reflect` 反射读 SDK 私有字段；改用官方持锁 `ctx.GetSessionID()`：无已注册会话时冷路径零 RPC 走保守默认；普通事件上下文读取本地副本零 RPC，stale/错误时回退保守默认。
- 统一各命令选项游标（附着/独立值、`--` 后位置参数）：查询旗标只在真实选项位判定；读取族精准扣除选项值/脚本参数算 `hasData`；搜索族全参数扫描并区分管道首段（无操作数也拦）与下游（纯 stdin 过滤放行）。
- 替换集合改三态判定：未知/复杂命令整句 Fail-Open；单层替换判定先于查询旗标提前返回；纯赋值严格限 `depth == 0`。
- `scanWord` 转义字符同样置 quoted；多位十进制 fd 前缀与复制目标完整识别（`10>out` / `10>&2` 不再吞掉操作数，`\1>out` 仍按文件名拦截）。

### Changed

- **改名 `go/exclude-tools-guard` → `go/tool-guard`**：Go module 路径、`package toolguard`、`sdk.New("tool-guard")`、packed-cell 成员键夹具（`PIG_EXT_SOCKET_TOOL_GUARD`）全仓同步；`go/go.work`、`go/jev-gate`、`federated/registry.json` 联动收口。身份解析/工具排除核心能力（`ResolveAgentIdentity`、`IsSubagentSession`、`FilterActiveTools`、`EnforceToolExclusions`、`CleanPromptOptions`、`StripAddendumBlock`、`DetectSubprocessForm` 等）完整保留，`DetectSubprocessForm` 仍按 `PIG_EXT_SOCKET_` 前缀扫描。
- **职责扩展**：从「工具隔离守卫」升级为「工具隔离 + bash 只读滥用守卫」。

### Added

- **bash 只读滥用拦截引擎**（`bash_guard.go` + `bash_guard_test.go`）：根治 `pig` 执行体滥用 `bash` 做只读文件读取/文本搜索（`cat`/`sed -n`/`head`/`tail`/`nl`/`grep`/`rg`/`awk NR 切片`/`less`/`bat` 等）。
  - 仅挂 `tool_call`（bash）与 `tool_result`（codemode），**不挂** `user_bash`；无已注册会话时冷路径零 RPC 走保守默认；普通事件上下文读取本地副本零 RPC，stale/错误时回退保守默认；活动工具集快照只在 `session_start` / `before_agent_start` 更新。
  - 纯 Go shell 词法分析，零外部依赖，Fail-Open：引号/转义/注释/重定向/heredoc/`;`/`&&`/`||`/`|`/`\n` 全处理；剥 `VAR=val` 与 `sudo`/`env`/`command`/`time`/`nohup` 包装；绝不子串匹配（`git grep`/`git show` 放行）；单层 `bash -c`/`$(...)`/反引号剥离。
  - 管道首段决定：`git diff | grep foo`、`make check | tail`、`ps aux | grep pig` 放行；上游命中时下游过滤器不洗白；`cat a.sql | psql` 等外部汇（psql/mysql/curl/ssh 等）下沉放行，而 `tee` / `xargs` 仍视为回显/中转，保持拦截。
  - 模式开关 `PIG_BASH_READ_GUARD`（off/audit/enforce，默认 enforce，无 strict，解析异常 Fail-Open）；`DISPATCH_ROLE=verifier` 默认豁免（显式 enforce 覆盖）；仅读进程环境，命令行 `DISPATCH_ROLE=verifier cat f` 前缀无效。
  - `codemode` 降级状态机（按 sessionID，并发安全）：仅 `isError && Script sandbox failed` 置降级，`Script completed` 清除；引导文案区分嵌套（不提示新开 codemode）、单次读取/搜索、多次聚合。
  - `find`、`if`/`for`/`while`/`case`、`python -c`、`<(...)` 进程替换等复杂结构 v1 明确 Fail-Open 放行。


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
