# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/pi-vcc` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.2.0] - 2026-12-09

同步上游 `@sting8k/pi-vcc` 从 `0.11.2` 至 `0.13.1`（覆盖 `0.12.0`、`0.12.1`、`0.13.0`、`0.13.1` 四个版本），继续原生保留 `ctx-run` 命令追踪与 `recall-note` 尾注两个本地补丁。当前验证宿主环境为 `pig: 0.9.0`（固定上游 `pi: 1.7.0`）。

### Added

- **VCC 分支摘要（#36）**：对接 `session_before_tree` 钩子，在 `/tree` 选择普通 Summarize 时直接用 VCC 算法生成分支摘要（无模型调用），默认启用 `summarizeBranches: true` 并在启动时自动补写缺失配置键；支持合并前序 `pi-vcc` compaction 与 `context_edit` 投影。
- **`codemode` 嵌套子调用摘要与召回（#74）**：从 `toolResult.nestedCalls`（`calls[].{name,arguments,status,error}` 与 `complete`）读取脚本内部调用：摘要 brief 行展示合并计数与 `// @goal:`（无记录时回退首行非噪声代码）；子调用同步计入 `[Files And Changes]`、`[Commits]`、`[Tracked Commands]` 及排序打分；`vcc_recall` 结果行首展示 `calls:` 与 `[record incomplete]` 标记，且支持 `mode:'touched'` 与 `#N:path` 下钻；列表展示中超长 `command`/`query`/`code` 按 300 字符截断并附 `…`（`expand` 仍输出全文）。
- **中日韩分词召回（#75）**：检索时对汉字/假名/谚文连写片段补充二字切分（同时保留整词，确保短语不同措辞仍能命中）。
- **扩展消息召回（#77）**：`vcc_recall` 与摘要索引支持扩展插入的 `custom_message`（不含 `vcc-recall` 自身输出）：挂在相邻计数条目 `#N` 下、标记为 `[ext:<type>]`（不占用新 `#N` 号），遵守 `skipCustomTypes` 过滤，且不改变原有 BM25 词频统计排序。

### Changed

- **移除 `[Early Session Requests]`（#67）**：所有用户消息统一直接进入 `[User Messages]`；合并历史摘要时自动丢弃旧版 `[Session Goal]` 与 `[Early Session Requests]`。
- **召回 50 KB 上限按 UTF-8 字节计数（#68）**：`RecallOutputBytes` 改为精确按 UTF-8 字节计数且绝不切断多字节字符，告警报告字节数；移除 `drilldown` 中 `#N:path:full` 的重复 50 KB 检查。
- **移除旧版自动续跑调度（#76）**：Pi >= 1.0 已原生支持自动压缩后续跑，移除 `continueAfterThresholdCompact` 配置项（旧配置中保留该键时静默忽略）与 `before_agent_start` / `session_compact` 自动续跑调度逻辑，仅保留 `context` 钩子以清理历史 `pi-vcc-auto-continue` 标记消息。

### Fixed

- **用户消息与分支摘要归属（#67、#69）**：`branchSummary` 与 `compactionSummary` 标记为 `injected: true`，不再混入 `[User Messages]`；`FilterNoise` 保留用户消息的全局 `(#N)` 引用。
- **提交提取与哈希绑定修复（#71）**：跳过非 shell（`bash`/`sh`/`zsh`/`dash`/`ksh`/`ssh` 之外）heredoc 正文中的 `git commit` 文本；提交哈希仅从明确关联该提交的输出（主题匹配行、`[branch hash]`、range 或裸哈希行）提取，避免误抓无关十六进制串。
- **本地补丁兼容验证**：保留 `ctx-run`（兼容历史 `ctx_run`/`exec_cmd` 工具参数）与 `recall-note` 尾注补丁，并通过测试锁定 `nestedCalls` 与 `ctx-run` 不重复计数、合并摘要不叠加尾注。

### Known Risks

- 本模块仅供 PiG 作为 factory 扩展加载，不能作为独立 Go 库通过 `go get` 引入。
- **有意偏差（泰/老/高棉/缅文分词，#75）**：上游使用 `Intl.Segmenter` 切分泰文、老挝文、高棉文、缅文，纯 Go 无 cgo 环境下无等价词典分词器，本移植版本对上述四类文字退化为整段匹配（中日韩二字切分已完整实现）。
- 上游尚未合并的 PR（`#41`、`#61`、`#62`）未包含在本版本中（原 `#66` 已合入 `0.12.0`，`#65` 已关闭）。
- 中文/CJK 短句词数统计采用近似算法，极少数两字短句与 `Intl.Segmenter` 存在分歧；工具参数名按字典序输出。

## [0.1.0] - 2026-11-22

`go/pi-vcc` 首个正式发布版本：`@sting8k/pi-vcc`（0.11.2）的 PiG Go 移植版本，并原生合入 `ctx-run` 命令追踪与 `recall-note` 尾注两个本地补丁（模块版本独立编号）。

### Added

- **对外接口**：提供工具 `vcc_recall`、斜杠命令 `/pi-vcc` 与 `/pi-vcc-recall`，以及上下文压缩相关生命周期钩子（compaction entry `details.compactor` 为 `"pi-vcc"`、`details.version` 为 `2`）。
- **摘要结构**：生成 `[Early Session Requests]`（前 3 条用户消息）、`[Files And Changes]`（Modified/Created/Read 各最新 10 个）、`[Commits]`（最多 8 行去重）、`[Tracked Commands]` 与 `[User Messages]`（最新 15 条）；`injected` 消息仅进 brief。
- **召回护栏**：单条召回结果硬顶 50 KB（超限按 UTF-16 安全截断并附首尾提示）、搜索摘要单行裁 300 字符窗口、搜索与 BM25 语料跳过 1000+ 字符的混合 Base64 串（不影响存储与 `expand` 原文）。
- **本地补丁原生实现**：
  - 支持从 `ctx_run` 等任意工具调用中提取 shell 命令文本纳入跨压缩命令追踪；
  - 压缩摘要保留 `vcc_recall` 召回引导尾注并在再次合并前自动去重，避免尾注叠加。
- **PiG 平台适配**：支持 `context_edit` 语义以便 worker 会话压缩；按 `PIG_EXT_HOST_INFO.agentDir` → `$PI_CODING_AGENT_DIR` → `$PIG_CODING_AGENT_DIR` → `$PIG_HOME/agent` → `~/.pig/agent` 解析配置目录（不回退 `~/.pi`，支持 `$PI_VCC_CONFIG_PATH` 覆盖）；异常会话树容错；每扩展实例状态隔离。

### Known Risks

- 本模块仅供 PiG 作为 factory 扩展加载，不能作为独立 Go 库通过 `go get` 引入。
- 上游尚未合并的 PR（`#41`、`#61`、`#62`、`#65`、`#66`）未包含在本版本中。
- 中文/CJK 短句词数统计采用近似算法，极少数两字短句与 `Intl.Segmenter` 存在分歧；工具参数名按字典序输出。

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.2.0...HEAD
[0.2.0]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.1.0...go/pi-vcc/v0.2.0
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/pi-vcc/v0.1.0
