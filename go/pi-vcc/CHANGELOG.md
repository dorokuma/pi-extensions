# Changelog

本文件记录 `github.com/dorokuma/pi-extensions/go/pi-vcc` 的版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/)，发版规范遵循仓库根目录 [AGENTS.md](../../AGENTS.md)。

## [Unreleased]

## [0.4.0]

### Added

- 比例/绝对软顶（默认 70%、300000 tokens），仅在 `turn_end` 观测锁存、`agent_settled` 空闲且无排队消息时走宿主标准压缩管线；保留硬兜底、结构下界、压缩后实测动态水位、同 leaf 幂等与失败增长退避。
- 按绝对会话文件路径 SHA-256 分键的 `recall-pending` 私有原子 sidecar，跨会话切换及重启恢复，不写会话正文、凭据或 `session.jsonl`；无文件会话仅内存保存。
- 从内存最后一条压缩摘要提取最多 6 个、160 UTF-8 字节稀有词线索，同压缩代最多三次提醒逐字节恒定；整词元密钥/赋值/URL/高熵脱敏，只浅拷贝消息尾部。

### Fixed

- 切换会话 B 不再清除会话 A 的未召回水位；召回命令与工具只清当前会话 sidecar。

## [0.3.3] - 2026-12-26

### Fixed

- **分页乘法溢出防护与调试快照权限收紧**（`fdafeff`）：在 `FormatTouchedOutput` / `runTouched` 中先将 `currentPage` 钳制至 `totalPages` 再执行分页乘法，消除 `int64` 溢出 panic；调试快照迁移至 `0700` 用户私有目录并采用 `0600` 原子写入。

## [0.3.2] - 2026-12-21

补全第一层、少即是多：把确定性高价值信息直接落进压缩摘要，不新增工具、不做硬拦截。

### Changed

- **`[Original Task]` 上限放宽至 4800 字符**：`OriginalTaskMaxChars` 2400 → 4800，截断提示同步改为动态引用该上限。配合 v0.3.1 的 `PROJECT CONSTRAINTS` 折叠，真实任务书（含 `完成标准`）可在摘要中全文直出。
- **新增 `[Failed Commands]` 失败命令目录**：压缩摘要在 `Tracked Commands` 之后、`User Messages` 之前新增失败命令单行目录（上限 8 条、单条 120 B UTF-8 截断、绝不含 stdout 正文），覆盖 bash 非零/取消、命令型工具调用的失败配对结果（`isError`/非零退出码/末行退出码口径与 `after_compact` 一致）与 `nestedCalls` 错误；级联压缩合并时按命令去重保留最新 8 条。无失败时不生成该节，输出与旧版逐字节一致。

## [0.3.1] - 2026-12-20

针对近 3 天生产统计的两项明确痛点：14/14 次 `[Original Task]` 被注入的 `PROJECT CONSTRAINTS` 区块挤占截断；12/12 次 `after_compact` 首条任务在 3200 B 截断，导致约 50% 会话紧接着补调 `expand:[1]`。

### Changed

- **折叠 `PROJECT CONSTRAINTS` 区块**：新增 `collapseProjectConstraints`，在 `ExtractOriginalTask`（`replaceSkillBlocks` 后）与 `afterCompactUserText`（`cleanUserText` 后）将注入的 `==== PROJECT CONSTRAINTS (...) ==== ... ==== END PROJECT CONSTRAINTS ====` 区块（支持多个）折叠为 `[project constraints: <path>]`（括弧内含 `source: <path>`，以 `,` 或 `)` 结束）或 `[project constraints omitted]`，并一并剥离独立样板前置行「多份约束冲突时，以更深层（更靠近工作目录）为准」；无匹配时原样返回，`[User Messages]` 节的单行 300 字符逻辑不受影响。把 `[Original Task]`（2400 字符）与 `after_compact` 的黄金预算留给真正的「任务说明 + 完成标准」。
- **`after_compact` 预算放宽至 10 KB**：`AfterCompactMaxBytes` 7680 → 10240（严格 10 KB UTF-8 硬顶）、`AfterCompactTaskMaxBytes` 3200 → 5700、`afterCompactTaskSectionBudget` 3350 → 5850（5850 + 1500 + 1400 + 1300 = 10050，加 8 B 分隔符 + 108 B 尾行 = 10166 ≤ 10240，结构上永不越界）；`vcc_recall` 工具描述同步更新为 `capped at 10 KB`。

## [0.3.0] - 2026-12-18

面向 128k 上下文窗口的高频压缩场景：保留永不冲刷的原始任务锚点、按模型上下文窗口自适应尾部切分预算，并为 `vcc_recall` 增加一键精简恢复与 16 KB 护栏。

### Added

- **`[Original Task]` 锚点节（首节）**：新增 `ExtractOriginalTask`（上限 2400 字符），取首条真实用户任务，放行 `<USER_REQUEST>` 开头的任务书、折叠 `<skill>`、丢弃 `injected`/纯图片占位/合成工具包装标签；级联压缩时 `Original Task` 固定保留前序摘要锚点（`mergeHeaderSection` 永不冲刷），旧版 `v0.2.0` 摘要升级时由分支根节点补齐真实首条任务。
- **128k 友好尾部预算**：`ResolveTailBudgetPolicy` 读取 `ctx.GetModelInfo()`（回退 `ctx.GetContextUsage()`）的 `contextWindow`：`<= 160000` 时 `MaxTokens = clamp(window/8, 4000, 25000)`、`OversizedFactor = 1.5`（`131072 -> 16384 * 1.5 = 24576`）；`200k`/`1M`/未知窗口保持 `25000 * 2.5 = 62500`。
- **`vcc_recall` `after_compact: true` 恢复包**：独立 `aftercompact.go` 组装四段式恢复包（首条任务原文 <= 3200 B、压缩前最后 5 条非注入用户消息、带 `[created]`/`[modified]`/`[read]` 与 `#N` 的 touched 文件清单 <= 15、零 stdout 的最近失败/非零退出命令 <= 8），硬顶 7680 B；兼容 `afterCompact`、`mode:"after_compact"`、`/pi-vcc-recall after_compact` 输入。
- **可选配置项**：`maxSmartTailTokens`、`oversizedTailFactor`、`recallOutputBytes`、`pairedResultChars`（fail-closed 校验；缺省时不写入脚手架默认块，自动跟随模型窗口）。
- **压缩后未召回提醒**：`EventSessionCompact` 置位实例级水位线（`sync.Mutex` + sessionID 绑定 + 3 次熔断），`EventContext` 在末条消息浅拷贝追加单行 `<system-reminder>`（不改写持久化会话、不新增角色轮次），调用一次 `vcc_recall` 或 `/pi-vcc-recall` 立即清除；上下文无 `compactionSummary` 或其后已召回时自检清除。

### Changed

- **默认召回上限收紧**：`RecallOutputBytes` 从 50 KB 收紧为 16 KB、`PairedResultChars` 从 4000 收紧为 2000，支持 `RecallView` 与配置覆盖。
- **`RecallNote` 三段式回查协议**：保留上游逐字前缀、全文不含 `[`；`StripRecallNote` 兼容剥离 `v0.2.0` 旧尾注。
- **`vcc_recall` 工具描述与 schema**：新增 `after_compact` 布尔参数与三段式回查协议说明，强调禁止空参或大跨度 `range` 全篇重读。
- **诊断报告**：`report.go` 的节计数与 `request` 探针同步支持 `Original Task`。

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

[Unreleased]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.4.0...HEAD
[0.4.0]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.3.3...go/pi-vcc/v0.4.0
[0.3.3]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.3.2...go/pi-vcc/v0.3.3
[0.3.2]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.3.1...go/pi-vcc/v0.3.2
[0.3.1]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.3.0...go/pi-vcc/v0.3.1
[0.3.0]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.2.0...go/pi-vcc/v0.3.0
[0.2.0]: https://github.com/dorokuma/pi-extensions/compare/go/pi-vcc/v0.1.0...go/pi-vcc/v0.2.0
[0.1.0]: https://github.com/dorokuma/pi-extensions/releases/tag/go/pi-vcc/v0.1.0
