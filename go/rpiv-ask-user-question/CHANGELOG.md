# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/rpiv-ask-user-question` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.0] - 2026-12-09

首次正式发布。`@juicesharp/rpiv-ask-user-question`（`2.15.0` 基线）的 PiG 原生 Go 移植版本，并合入上游 `2.16.0` 的对话记录渲染修复与阻塞状态上报。

### Added

- 完整移植 `ask_user_question` 工具、TUI/Overlay/RPC 交互、多语言本地化（9 个语言包）、外部答案事件通道与 `before_agent_start` 工具调和逻辑。
- 合入 `2.16.0` 阻塞状态上报：在 `RemoteOverlayOptions.Blocked`（OSC 7501）与 `herdr:blocked` 事件中报告 `"question"` 等待状态，并同步 9 个语言包的 `status.blocked` 翻译键。

### Fixed

- 合入 `2.16.0` `view/transcript.ts` 回放兼容与宽度保护：新增 `recordedQuestions` 解码双层 JSON 编码参数并容错非数组/非对象元素；`widthLines.Render` 统一按终端宽度截断每一行输出，防止超宽行导致 TUI 异常。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/rpiv-ask-user-question/v0.1.0...HEAD
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/rpiv-ask-user-question/v0.1.0
