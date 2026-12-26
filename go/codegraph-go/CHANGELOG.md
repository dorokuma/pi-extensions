# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/codegraph-go` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.1.1] - 2026-12-26

### Security

- **忽略不可信项目目录配置**（`fdafeff`）：在解析 `allowedRoots()` 与 `workdir` 时忽略当前工作目录下的不可信 `./codegraph-config.yaml`，防止项目内配置文件越权扩大授权根范围。

## [0.1.0] - 2026-12-09

首次正式发布。`codegraph-go` Pi stdio 桥的 PiG 原生 Go 移植版本，提供 `codegraph` 工具与 `/codegraph-start`、`/codegraph-stop`、`/codegraph-info` 命令，并同步上游 `1521eac` 关于 `impact` `depth` 参数的说明与透传约定。

### Added

- 完整移植 `codegraph-go` Pi stdio 桥接扩展，包含按需启动 MCP 子进程、工作目录授权根校验、结果压缩裁剪及系统提示词段落注入。

### Fixed

- 同步上游 `codegraph-go` 提交 `1521eac`：更新 `depth` 参数说明以明确支持 `impact`（默认 2、最大 5）与 `affected`（默认 5、最大 10），保持 `impact` 的 `depth` 与 TS 桥一致直接透传至服务端，并补充对应回归测试。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/codegraph-go/v0.1.1...HEAD
[0.1.1]: https://github.com/dorokuma/pi-extensions/compare/go/codegraph-go/v0.1.0...go/codegraph-go/v0.1.1
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/codegraph-go/v0.1.0
