# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/tool-loop-guard` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.1] - 2026-12-13

修复 `codemode` 合法分页读取被骨架检测误拦的问题，并加固滑窗隔离与解析防绕过。

### Fixed

- **`codemode` 纯 `tools.read` 合法分页豁免**：脚本仅访问 `tools.read` 且同一路径 offset 跳变达到最小步长（随 `limit` 缩放，下限 20、上限 100）时视为合法翻页，跳过 Detector 3 骨架计数；`|delta|` 小于最小步长的细粒度伪翻页仍被拦截，重复/乒乓页继续由 Detector 1/2 覆盖。
- **多路径读取归并比对**：单脚本读取多个路径时按路径归并并取最大 offset 作为代表页，避免同脚本第二次读取与第一次读取的写回值相互误比产生伪 delta。
- **JS 注释/字符串/模板插值防绕过**：分页豁免解析跳过 JS 注释与引号字符串，含 `${...}` 模板插值的反引号字面量视为可能隐藏任意表达式，保守作废全部页记录。
- **`skeletonSig` 绑定 `mutationEpoch`**：骨架签名携带当前变异 epoch，确定性写入即作废旧骨架槽；临时调试文件写入（如 `/tmp` 路径）不再推进 `mutationEpoch`，避免写后重读复核被误隔离。
- **`parentToolCallId` 嵌套调用不冲刷顶层滑窗**：带父调用 ID 的子工具事件仅推进确定性写 epoch，不参与顶层精确/骨架滑窗与连续计数。

### Changed

- **SDK 模块路径对齐**：依赖从 `github.com/MichaelKinsy/PiG/extensions/sdk` 迁移至 `github.com/Pi-in-Go/PiG/extensions/sdk`（`go.mod` 与 `go/go.work`，本仓全部 Go 扩展同步）。

## [0.1.0] - 2026-12-10

首次正式发布。新增 PiG 原生 Go 扩展 `tool-loop-guard`，在 `tool_call` 阶段原地拦截重复工具死循环。

### Added

- **三层工具死循环熔断器**：支持连续精确复读（默认阈值 3，`PIG_TOOL_LOOP_EXACT_LIMIT`）、滑窗周期与乒乓复读（默认窗口 12 / 阈值 4，`PIG_TOOL_LOOP_WINDOW_LIMIT`）及面向 `bash`、`codemode` 与临时调试文件 `write` 的骨架归一化递增脚本复读（默认窗口 16 / 阈值 6，`PIG_TOOL_LOOP_SKELETON_LIMIT`），并支持 `PIG_TOOL_LOOP_GUARD=off` 一键旁路。
- **编辑后重读防误伤与会话状态隔离**：维护单调递增 `mutationEpoch` 使文件写入后的只读复核零误判，豁免 `ask_user_question` 交互调用，按会话键隔离并做 64 会话 LRU 上限淘汰，在新轮次提问与会话切换生命周期自动重置计数。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/tool-loop-guard/v0.1.1...HEAD
[0.1.1]: https://github.com/dorokuma/pi-extensions/releases/tag/go/tool-loop-guard/v0.1.1
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/tool-loop-guard/v0.1.0
