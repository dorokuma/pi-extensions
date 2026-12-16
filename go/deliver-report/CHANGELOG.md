# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/deliver-report` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.2.0] - 2026-12-17

### Changed

- **`deliver_report` 开放进 codemode 沙盒**：工具 `Exposure` 由 `ToolExposureModelOnly` 改为 `ToolExposureDirect`，既对模型顶层声明，又可在 codemode 沙盒内通过 `tools.deliver_report` 调用。
- **PiG SDK 模块路径迁移**：跟随提交 `77bb6af`（`chore(sdk): migrate PiG SDK module path to Pi-in-Go`），PiG SDK 依赖由 `github.com/MichaelKinsy/PiG/extensions/sdk` 迁移至 `github.com/Pi-in-Go/PiG/extensions/sdk`。

## [0.1.1] - 2026-12-10

### Changed

- **非 root 用户 `dispatch-report` 路径动态探测**：按序探测并去重 `/usr/local/bin/dispatch-report`、`$HOME/.local/bin/dispatch-report`（`os.UserHomeDir()`）、`exec.LookPath("dispatch-report")` 解析出的绝对路径，最后兜底 `/root/.local/bin/dispatch-report`。

## [0.1.0] - 2026-12-08

首次正式发布。新增 PiG 原生 Go 扩展 `deliver-report`，为派发子代理提供唯一标准报告交付工具 `deliver_report`。

### Added

- **`deliver_report` 原生报告回传工具**：对接 `/usr/local/bin/dispatch-report`（回退 `/root/.local/bin/dispatch-report`），以独立进程组与 35 秒超时控制完成加锁、原子写盘、父终端回执与 `.sent` 去重。
- **宿主环境与输入校验**：读取宿主环境 `DISPATCH_REPORT_PATH` 与 `DISPATCH_REPORT_PARENT`（校验 `^t[0-9a-z]+$` 终端地址并阻断 `HC_TERMINAL_ID == DISPATCH_REPORT_PARENT` 自通知环路），校验单参数 `content` 为 1 字节至 1 MiB 的合法 UTF-8 报告正文。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/deliver-report/v0.2.0...HEAD
[0.2.0]: https://github.com/dorokuma/pi-extensions/compare/go/deliver-report/v0.1.1...go/deliver-report/v0.2.0
[0.1.1]: https://github.com/dorokuma/pi-extensions/compare/go/deliver-report/v0.1.0...go/deliver-report/v0.1.1
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/deliver-report/v0.1.0
