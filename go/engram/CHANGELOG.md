# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/engram` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.0] - 2026-12-28

首次正式发布。PiG 原生 Go 扩展 `engram`，把外部 `engram` 二进制的单工具 MCP 服务器（`engram` 工具，`action=` 多路复用）接入 pig。

### Added

- **静态注册单工具 `engram`**：`Exposure: sdk.ToolExposureDirect`（模型顶层与 pig codemode `tools.engram` 同时可达），参数 schema 对齐 `engram/internal/mcpserver` 的 `Args`；不注册 `before_agent_start` 系统提示词改写钩子，每轮系统前缀保持稳定。
- **只读斜杠命令 `/engram-info`**：仅显示解析到的二进制路径、读写模式与启动快照依据、allowed-roots、子进程运行状态，绝不发起 MCP RPC。
- **启动快照角色判定（2A）**：`Extension()` 构建时一次性快照 `DISPATCH_ROLE` / `DISPATCH_REPORT_PATH` / `DISPATCH_REPORT_PARENT`、`os.Args` 与 `PIG_HARNESS_ARGV_FILE` 桥接 argv，此后不再读取可变环境变量。`PIG_HARNESS_ARGV_FILE` 非空时一次性读取并解析其 JSON 字符串数组（与 `go/tool-guard` 的 `LoadEffectiveArgs` 语义对齐，且绝不删除该环境变量），文件不可读、JSON 非法、`null` 或非字符串数组元素时记录 `ArgvLoadErr`；`os.Args` 与桥接 argv 分开剥离 prompt 旗标后各自扫描派发痕迹。`DISPATCH_ROLE=worker` 为可写；空环境且无派发痕迹的交互主 pig 为可写；其余一切情况（scout/planner/researcher/verifier/reviewer/oracle、未知非空角色、空环境但带派发痕迹、坏桥）fail-closed 只读，精确 `DISPATCH_ROLE=worker` 优先可写。派发痕迹覆盖 `--name role-`、`--name=role-`、`--agent`/`--agent=...`、`/tmp/dispatch-` 与 `/tmp/herdr-role-sessions`，并补齐子代理负向标记 `PI_SUBAGENT=1` 与非空 `PI_ROLE`。派发痕迹识别对齐本机 `pig --help` 的无值布尔旗标（`--no-stdin`、`--listen-share-extensions`、`--continue`/`-c`、`--resume`/`-r`、`--no-session`、`--no-tools`/`-nt`、`--no-builtin-tools`/`-nbt`、`--no-extensions`/`-ne`、`--no-mcp`、`--no-skills`/`-ns`、`--no-prompt-templates`/`-np`、`--no-themes`、`--no-context-files`/`-nc`、`--verbose`、`--approve`/`-a`、`--no-approve`/`-na`、`--offline`、`--help`/`-h`、`--version`/`-v` 不打开值槽）；值槽前瞻对齐 pig CLI 解析规则：进入解析前先按 pig `ApplyAgentDirArg` 规则在 `--` 之前预扫描 `--agent-dir <dir>` 并将路径按值槽送检，再对剩余参数应用 `parseArgs` 对齐的值槽前瞻规则（23 个无条件值旗标外加 `--piglet`/`--agent`、4 个 `-` 守卫值旗标、31 个无值布尔旗标，以及可选/未知长旗标不吞 `-`/`@` 开头后继）；inline `=` 形式与未知短旗标不打开值槽。`--name`/`-n`/`--agent`（含 `--name=`/`--agent=`）仅在非值槽且 `--` 之前识别为角色标记，尊重 `--` 结束选项解析与 `---` 开头的 prompt 文本；路径子串标记对无空白 token、`@` 文件引用（含空白及 `--` 之后）、旗标值槽位及 `--` 前旗标形状 token 生效，含空白/换行的裸位置 prompt 正文不再误判为派发路径。
- **只读前置门闩（防御纵深）**：只读模式下在拉起子进程或发出任何 RPC 之前强校验 `action` 白名单（`prime`/`recall`/`timeline`/`batch_get`/`graph`/`check_diff`/`list`/`get`/`audit`/`consolidate`/`doctor`），拒绝写动作（`record`/`link`/`verify`/`supersede`/`archive`/`sync_push`/`sync_pull`）、未知动作与缺失/非字符串动作；对双态开关 `archive_merged_dead_ends`（audit）、`apply`（consolidate）、`fix`（doctor），只要参数存在且不是布尔 `false`（含 `true` 与非布尔值）即前置拒绝，返回 `is_error=true` 且不启动子进程。
- **`project_path` 补全（3A）**：浅拷贝入参后，仅在 `project_path` 缺失或为空白字符串且 `ctx.Cwd()` 为非空绝对路径时补填 `filepath.Clean(cwd)`；显式传值原样透传，越界校验仍由后端 `--allowed-roots /root/workspace --require-project-path` 强制。
- **安全二进制解析**：绝不使用 `exec.LookPath`，只从固定信任绝对路径候选（`$HOME/.local/bin/engram`、`/usr/local/bin/engram`、`/root/.local/bin/engram`）解析可执行普通文件，PATH 劫持无效。
- **加固的 stdio JSON-RPC 2.0 客户端**：写模式 `mcp --allowed-roots /root/workspace --require-project-path`，只读模式追加 `--read-only`；独立 starter/reaper goroutine `runtime.LockOSThread()` 规避 Go #27505，`Setpgid: true` + Linux `Pdeathsig: SIGTERM`；`protocolVersion` 钉死 `2025-06-18`，严格 `initialize` → `notifications/initialized` → `tools/call`；`bufio.Scanner` 单行上限 64 MiB，超限/断流即杀进程组并失败在途请求（不复用失步管道），下次调用自动重建；`writeMu` 串行写 stdin，pending 按请求 id 多路复用；忽略无 id 通知，对服务器发起的带 id 请求回 `-32601`；单次调用 30s 默认超时并响应 `ctx.Done()`；MCP `result.isError=true` 准确映射为 PiG `is_error=true`；有界 stderr 尾缓冲（≤8 行 / 512 B）；`OnSessionShutdown` 与断连执行有界关闭（关 stdin → SIGTERM 1s 宽限 → SIGKILL 进程组）。

### Fixed

- **退休进程摘除顺序竞态**：`retire()` 在唤醒 `pending` 等待者之前摘除 `c.proc` 并关闭 `stdin`，保持先通知 `pending` 后 `close(p.done)`，避免等待者紧接重试时 `ensure()` 再拿到已退休进程。
- **启动/关停代际竞态**：客户端新增受 `c.mu` 保护的 `stopGen` 代际计数；`stop()` 在锁内递增代际并同时取出清空 `c.proc` 与 `c.startingProc`（两处非空均停止）。`ensure()` 记录启动代际，`start()` 在子进程启动后与握手完成后均复核代际，代际变化即杀掉进程组并返回已停止错误；握手成功后在同一临界区清空 `startingProc` 并发布 `c.proc`，消除双 nil 窗口。`stop()` 只取消进行中的启动，不是永久停用：下一次调用仍会重新拉起后端。既有「单次请求超时不杀子进程、晚到响应按 id 丢弃」设计不变。

### Notes

- **工具层角色隔离边界**：`DISPATCH_ROLE` 只约束本扩展暴露的 `engram` 工具调用（防误调用 + 后端 `--read-only` 纵深）。它**不拦截** pig 的 `bash` 工具——子代理仍可自行调用 `engram` CLI，因此不得把本扩展当作只读会话的强制沙箱；强制隔离依赖后端 `--read-only` 与 `--allowed-roots` 自身。
- **快照不可变**：启动后 `os.Unsetenv("DISPATCH_ROLE")` 之类的同进程环境改写不会提权，判定结果在 `Extension()` 时刻固化。

### Deployment

- **部署顺序红线（先 engram 后扩展）**：启用/软链 `go/engram` 之前，必须先升级宿主机 `/root/.local/bin/engram` 使其支持 `--read-only`；否则只读会话启动 `engram mcp --read-only ...` 会因未知旗标失败并 fail-closed 拒绝调用。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/engram/v0.1.0...HEAD
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/engram/v0.1.0
