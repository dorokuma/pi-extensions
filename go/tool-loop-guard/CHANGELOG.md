# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/tool-loop-guard` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.0] - 2026-12-10

首次正式发布。新增 PiG 原生 Go 扩展 `tool-loop-guard`，在 `tool_call` 阶段原地拦截重复工具死循环。

### Added

- **三层工具死循环熔断器**：支持连续精确复读（默认阈值 3，`PIG_TOOL_LOOP_EXACT_LIMIT`）、滑窗周期与乒乓复读（默认窗口 12 / 阈值 4，`PIG_TOOL_LOOP_WINDOW_LIMIT`）及面向 `bash`、`codemode` 与临时调试文件 `write` 的骨架归一化递增脚本复读（默认窗口 16 / 阈值 6，`PIG_TOOL_LOOP_SKELETON_LIMIT`），并支持 `PIG_TOOL_LOOP_GUARD=off` 一键旁路。
- **编辑后重读防误伤与会话状态隔离**：维护单调递增 `mutationEpoch` 使文件写入后的只读复核零误判，豁免 `ask_user_question` 交互调用，按会话键隔离并做 64 会话 LRU 上限淘汰，在新轮次提问与会话切换生命周期自动重置计数。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/tool-loop-guard/v0.1.0...HEAD
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/tool-loop-guard/v0.1.0
