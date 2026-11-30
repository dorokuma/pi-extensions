# jev-gate（Go 版，第 2 批）

Jev / Clef（**System One 分类器，非 LLM**）门禁与巡检扩展的 Go 移植。

- 权威源（TS）：`extensions/jev-gate/src/jev-gate.ts`（1092 行 / 53292 字节，md5
  `90ffa34f0b7a985e39c61913a20a3a1e`，2026-11-25 hc-only 迁移 + R2 严格整数加固后；紧邻基线
  `e1c4ef5` 为 1045 行 / 50720 字节 / md5 `49fb44454f2c47c93a809bafe29f9a89`；更早的 v4.2 部署快照
  为 1005 行 / 48840 字节 / md5 `f4ff427bb51b6fa378fcfd356b81fa99`，均见 git 历史）。该 TS 文件是**历史部署快照的权威源**：部署目录
  `/root/.pi/agent/extensions/` 下的 `jev-gate.ts` 及 8 个 `.bak-*` 备份只读冻结；运行态默认
  部署目录已随 `registry.json` 迁至 `/root/.pig/agent/extensions`，由本仓 `bash install.sh jev-gate`
  依 md5 幂等同步。本次 hc-only 迁移按任务纪律**未运行 `install.sh`**，部署副本需主代理后续另行同步。
- **现行部署链路是 Go 扩展 + MCP 服务器**：`extensions/jev-gate/src/jev-gate.ts` 编译部署为
  Go 扩展（本目录 `go/jev-gate`，module `github.com/dorokuma/pi-extensions/go/jev-gate`，Go 1.26，
  仅依赖标准库 + `github.com/MichaelKinsy/PiG/extensions/sdk`，本地经 `go/go.work` 解析到
  `go/pigsdk`；另有一条**测试专用** `replace ../exclude-tools-guard` —— 仅为
  `extension_test.go` 末尾的跨扩展 packed-cell 回归用例服务，非生产代码不导入它），同目录的 `cmd/jev-mcp`（`package main`）是
  `jev-mcp.mjs` 的纯 Go 替代：JSON-RPC 2.0 over stdio（newline 与 Content-Length 双 framing），
  经 `jevgate.ExecuteCheckContext` 直接调同一套判定，身份判据用共享 S1–S4 核心
  （`jevgate.ResolveMCPAgentIdentity`）。`go/Makefile` 同时覆盖根包与 `cmd/jev-mcp` 两个模块
  （`[component: jev-gate]` 与 `[component: jev-gate/cmd/jev-mcp]`）。
- 判定阈值 **冻结不变**：契约 `0.35 / 0.80`、门禁 `0.35 / 0.80`、回传分类
  `0.95`（正常）/ `0.80`（异常）。五个任务的问句表逐字照搬（英文问句 + 中文 state）。

## 文件结构

| 文件 | 行数 | 内容 |
|---|---|---|
| `questions.go` | 320 | 任务/角色枚举、问句表（`CONTRACT_FIELDS` / 门禁 / 回传标签 / 出处 / 分歧）、有序 JSON 编码、`questionsFor` |
| `gate.go` | 557 | 常量与冻结阈值、环境配置（`ConfigFromEnv`，JS `Number()` 语义）、`probOf` / `choiceOf` / `triage3` / `verdictFor` / `fmtProbs`、工具结果形状 |
| `key.go` | 214 | 凭据三步解析（环境 → `settings.json` → 本地网关令牌）、`IsLocalGatewayURL`（回环判定，含 IPv4-mapped / translated IPv6） |
| `jev.go` | 316 | `POST {base}/systemone`、响应解包（顶层 / `result` / 双层 `result.result`）、`validateAnswers` / `validateAnswer` fail-closed、截断、有界响应读取（4 MiB）、usage 归一 |
| `classify.go` | 257 | `models.classify()` 的 `typesafe-system-one` 实现（PiG 缺口绕法，见下）+ 回传前用同一套 `validateAnswer` 校验答案结构 |
| `identity.go` | 1803 | `SUBAGENT-IDENTITY` 块（S1–S4 fail-closed、`PIG_HARNESS_ARGV_FILE` 桥接的进程级临界区、真实 herdr-core socket 查询、/proc 祖先链、GNU env 选项模型） |
| `extension.go` | 357 | `executeCheck`、参数 schema、`providerConfig`、`toolDefinition`、`Extension()` 工厂 |
| `gate_test.go` / `key_test.go` / `jev_test.go` / `extension_test.go` / `identity_test.go` / `classify_test.go` | 529 / 143 / 369 / 586 / 1309 / 318 | 见「测试」 |
| `go.mod` | 8 | 独立嵌套 module（PiG 只按 `go.mod` 识别扩展单元）；含一条 `replace ../exclude-tools-guard`，仅供 `extension_test.go` 末尾的 packed-cell 跨扩展回归测试 |

`go/go.work` 仅新增一行 `./jev-gate`。

## TS → Go 行号对照

TS 行号取自 `extensions/jev-gate/src/jev-gate.ts`；Go 行号取自本目录现行文件。
注：TS 侧的 `SUBAGENT-IDENTITY` 块于 2026-11-25 迁移至 hc-only（herdr-core `terminal.get`），
TS 行号随块内增行漂移，下表身份段行号以块内函数名区为准、不再逐行钉死；此前行号见 git 历史。

| TS | 内容 | Go |
|---|---|---|
| `64-79` | `PROVIDER` / `DEFAULT_BASE_URL` / `DEFAULT_MODEL_ID` / `KEY_ENV_NAMES` / `LOCAL_GATEWAY_KEY` / `MAX_STATE_CHARS` / `TIMEOUT_MS` | `gate.go:23-49`（常量）、`gate.go:74-120`（`Config` + `ConfigFromEnv`） |
| `90-97` | 冻结阈值 `FIELD_MISSING_MAX` … `TRIAGE_ANOMALY_MIN` | `gate.go:53-66` |
| `99-103` | `TASKS` / `ROLES` | `questions.go:25-54` |
| `105-107` | `isLoopbackIpv4` | `key.go:30-37` |
| `109-139` | `isLocalGatewayUrl` | `key.go:79-114`（+ `embeddedLoopbackIPv4` `key.go:44-72`） |
| `141-168` | `keyLookupError` / `resolveApiKey` | `key.go:135-199`（`KeyResolution` + `ResolveAPIKey`）、`key.go:203-214`（`resolveKeyOrError` 的 fail-closed 文案） |
| `170-186` | `noul()` / `choice()` | `questions.go:92-99`（+ `MarshalJSON` `questions.go:104-150`） |
| `188-230` | `CONTRACT_FIELDS`（7 角色硬字段） | `questions.go:201-243` |
| `232-238` | `GATE_QUESTIONS`（g1–g4） | `questions.go:248-254` |
| `240-253` | `TRIAGE_CRITERIA`（8 标签） | `questions.go:258-267` |
| `255-258` | `oneLine` | `gate.go:169-176` |
| `260-262` | `isRecord` | `gate.go:179-182` |
| `264-271` | `isValidProb` | `gate.go:185-187` |
| `273-284` | `probOf` | `gate.go:236-269`（`probOf` / `probOfMap`） |
| `286-303` | `choiceOf` | `gate.go:283-327`（`choiceOf` / `choiceOfMap`） |
| `305-308` | `Line` | `gate.go:330-333`（+ `line` `gate.go:336-342`） |
| `310-317` | `fmtProbs` | `gate.go:374-384`（+ `sortedKeys` `gate.go:389-400`） |
| `320-330` | `JevCall` | `jev.go:55-72`（`Truncation` / `JevUsage` / `JevCall`） |
| `333-347` | `unwrapSystemOneBody` | `jev.go:116-136` |
| `349-381` | `validateAnswers` | `jev.go:141-199`（`validateAnswers` / `validateAnswer`） |
| `383-454` | `callJev` | `jev.go:216-299`（截断 `jev.go:100-112`、传输错误 `jev.go:204-212`、usage `jev.go:303-316`、有界响应体 `jev.go:43-52`） |
| `456-458` | `ADVISORY` | `gate.go:69-70` |
| `461-465` | `SOURCE_QUESTIONS` | `questions.go:270-274` |
| `467-470` | `DISAGREEMENT_QUESTIONS` | `questions.go:278-281` |
| `472-478` | `DISAGREEMENT_RELATION` | `questions.go:284-290` |
| `480-519` | `questionsFor` | `questions.go:293-320` |
| `522-528` | `triage3` | `gate.go:347-360` |
| `530-628` | `verdictFor` | `gate.go:410-547`（`Verdict` `gate.go:403-407`、`toolResult` `gate.go:550-557`） |
| `630-699` | `executeCheck` | `extension.go:99-223`（`ExecuteCheck` / `executeCheck` / `failedResult` / `errorResult`） |
| `737-741` | `BUILTIN_CLASSIFIER_PROVIDER = "typesafe"`（含上方注释块，常量本体在 `741`） | `gate.go:31` |
| `743-745` | `SUBAGENT-IDENTITY-BEGIN` 块头 | `identity.go` 顶部块说明 |
| `782-788` | `HC_SOCKET_FILE` / `IDENTITY_QUERY_TIMEOUT_MS` / `IDENTITY_ANCESTOR_MAX_HOPS` / `HC_TERMINAL_ID_PATTERN` | `identity.go` 常量区（`HcSocketFile` / `identityQueryTimeout` / `identityAncestorMaxHops` / `hcTerminalIDPattern`） |
| `807-897` | `queryHcTerminalInfo` | `identity.go:122-221`（`queryHcTerminalInfo`，JSON-RPC 2.0 `terminal.get`，同一 wire 形状） |
| `900-920` | `readProcPpid` / `readProcCmdline` | `identity.go:229-248`（`readProcPpid`）、`identity.go:268-270`（`readProcCmdline`；`readProcArgv` `252-265` 同段） |
| `923-937` | `readAncestorChain` | `identity.go:294-321`（`readAncestorChain`） |
| `940-947` | `isAgentRuntimeCmdline` | `identity.go`（token 家族判定，见 `executableTokenOf` `identity.go:1003` 起） |
| `949-957` | `subagentLaunchMarker` | `identity.go:1200-1215`（`subagentLaunchMarker`） |
| `963-999` | `resolveAgentIdentity` | `identity.go:1514-1608`（`resolveIdentity` 共享主体）+ `identity.go:1762-1764`（`resolveAgentIdentityWithEnv`） |
| `1002-1008` | `isSubagentSession` | `identity.go:1793-1803`（`IsSubagentSession` 导出入口） |
| `1011-1092` | `export default async function (pi)`：子代理早退 + `registerProvider` + `registerTool` | `extension.go:323-357`（`Extension` / `newExtension`）、`extension.go:270-290`（provider config）、`extension.go:293-316`（tool definition）、`extension.go:236-266`（schema） |

TS 侧无对应的 Go 加固：有界响应读取 `jev.go:43-52`（含常量/哨兵为 `33-52`）、分类器答案结构校验 `classify.go:164-186`（含辅助函数 `questionMember` / `criteriaLabels` 为 `158-218`）、argv 桥进程级临界区 `identity.go:282-323`（含注释为 `275-323`）。

## 共享 S1–S4 身份核心（扩展与 MCP 同一套判据）

`identity.go` 是扩展（`ResolveAgentIdentity`）与 `cmd/jev-mcp`（`ResolveMCPAgentIdentity`）**共用**
的 fail-closed 判据：负向启动标记（env + argv，prompt 参数剥离——与 PiG `args.go` 的 `-p/--print`
消费规则一致：@file 不吞、`-` 开头不吞、`---` 开头吞）、S1/S2 的 hc 正证明、S3/S4 祖先链证明。
**自 v0.4.0（2026-11-25）起 herdr-core（`hc`）是唯一的 S1/S2 正证明路径**（经典 herdr
`herdr.sock` / `HERDR_PANE_ID` / `pane.process_info` 分支随 herdr 退役整体移除，与
`go/exclude-tools-guard` v0.2.0+ 对齐）：`HC_TERMINAL_ID` 必须匹配 `^t[0-9a-z]+$`，连接写死的
`/run/user/0/herdr-core/default.sock`（不读 `HC_TERMINAL_SOCKET`）发 JSON-RPC 2.0
`terminal.get`，回执必须 `id` 回环、`address` 回环、`state` 存在时必须为 `"live"`、
`parent` 键必须存在且为 JSON 字面 `null`（顶层主终端；`hc run --bg` 的子代理终端必带父
地址，`parent` 缺失/`""`/非字符串、非 `"live"` 的 `state` 一律 fail-closed）、`pid > 0`
后作为 `shell_pid` 供 S3 严格祖先链与 S4 继续证明；MCP 模式允许 jev-mcp 与终端 shell 之间至多一层宿主
（agy/antigravity 或 pi/pig），其余 hop 一律 fail-closed。**注意这条 hc-only 口径不是「所有模式都查
hc」的泛称**：它只适用于**扩展模式**与 **MCP 直连模式**（`HC_TERMINAL_ID` 在场）这两类；MCP 模式
下还有一种**不查 hc** 的宿主形状——常驻 `magpie.service` 代表主代理托管 jev-mcp、其环境里没有任何
`HC_TERMINAL_ID`（原始值为 `""`）——那类走下面的 Magpie Hub 宿主服务实例分支，见「三种宿主模式」③。

**三种宿主模式**（共用同一套负向标记口径，但「谁能证明宿主」与「是否写 schema」各不相同）：
① 扩展模式（`IsSubagentSession`，`mcpMode == false`）只认 hc S1–S4；② MCP 直连模式
（`ResolveMCPAgentIdentity` 且 `HC_TERMINAL_ID` 非空）同样走 hc S1–S4，并同步写出 agy 的
懒加载 schema；③ MCP Magpie Hub 托管模式（`mcpMode && HC_TERMINAL_ID` **原始值为 `""`**——
全空白如 `" "` 仍算在场，走 hc 路径并按专用 S1 空白拒绝（`S1: HC_TERMINAL_ID is blank, not a terminal
address`，先于 `^t[0-9a-z]+$` 形状校验））没有终端 id
可查，**不查询 hc、不证明调用客户端**，改用内核级 `/proc` 证据（父进程
`exe` + `cgroup` 按 LF 逐字节精确行 + 定向三跳采集 + 前两跳原始 argv 均可读且
hop 1（daemon）的 environ 强制可读、hop 0 的 environ 可回退，且无负向标记）
证明宿主服务实例，**跳过独立懒加载 schema 写入**。三条路径的完整判据、
fail-closed 条件与信任边界分工见「与 TS 的行为差异」第 25 条。环境变量不提供宿主/服务正证明
（三种模式都不得凭 `MAGPIE_HUB` / `MCP_HUB` 等变量放行），但参与分支选择（`HC_TERMINAL_ID`
原始值为空）与负向标记否决。解释器脚本提取
（`isAgyTokens` / `isPiPigTokens`）与 `checkExecutableTokens` 共用同一张 flag 表：`--` 与
`-m`/`--module` 取下一个 token 判定，`inlineTextFlags`（`-e`/`--eval`/`-c`/`--command`/
`-p`/`--print`）立即结束扫描（`bash -c "agy"` 不会被当成 agy 宿主），`flagsWithArgument`
（`-r`/`--require` 等）跳过其参数 token。`env` 包装层按 GNU coreutils 9.7 实测解析
（`envCommandTokens`）：长选项支持无歧义前缀缩写（`--argv`/`--arg`/`--un`/`--spl` 等），
短簇逐字符（`-ia mask`、`-uFOO`），`-S/--split-string` 的重切分结果回到选项相位重扫；
缺参尾随、未知/歧义选项、`--help`/`--version`、`-0`+命令、无参选项带 `=值` 一律
按「无可执行体」处理（env 实际 exit 125 不 exec），绝不把下一 token 误当可执行体。
`PIG_HARNESS_ARGV_FILE` 桥接跨扩展保留（`ArgvCache` 进程级缓存 + 一把锁包住临界区），
packed cell 兄弟进程共享该文件。

## 与 TS 的行为差异（逐条）

1. **子代理身份判定（SUBAGENT-IDENTITY）采用家族已审 Go 语义**，与 TS 块有差异；
   **自 v0.4.0（2026-11-25）起 Go 扩展、`cmd/jev-mcp` 与两份 TS 权威源的 hc 正证明判据重新对齐**
   （此前分叉期的记录见 git 历史）；**但 hc-only 口径只覆盖扩展模式与 MCP 直连模式**：
   MCP Magpie Hub 托管模式（常驻 `magpie.service` 代表主代理托管 jev-mcp、`HC_TERMINAL_ID`
   原始值为 `""`）不走 hc，改为按宿主服务实例的内核级 `/proc` 证明提前放行，详见下方
   「三种宿主模式与信任边界分工」：
   - S1/S2 只有 hc 形状：`HC_TERMINAL_ID` 匹配 `^t[0-9a-z]+$` 且 `terminal.get` 回执为存活顶层
     记录（parent 为 JSON null）——伪造终端 id 仍须过 S2/S3/S4，与 TS 方向一致。
   - 宿主锚点由「固定 hop」改为「自身向上第一个 agent-runtime 祖先」（子进程形态）或「自身」
     （融合形态），并新增 `PIG_HARNESS_ARGV_FILE` + `ArgvCache` 桥接（PiG 的 Go 扩展子进程
     argv 为空，负向标记必须从该文件读，读失败即 fail-closed）。
   - 新增 `DetectSubprocessForm`（`PIG_EXT_SOCKET` / `PIG_EXT_SOCKET_<NAME>` /
     `PIG_EXT_PACKED_CELL` / `PIG_EXT_ACTIVE_MEMBERS`）：PiG 的 Go 扩展默认以 packed cell 成员
     运行，只看 `PIG_EXT_SOCKET` 会把真主代理误判成子代理。
   - 未确证时用 `sync.Once` 打一行 stderr 警告（PiG 会丢弃扩展 stderr，见 D56，属尽力信号）。
   - S2 的 1500ms 预算与「不重试、不延长」纪律保持不变；socket 路径仍是硬编码常量。
   - **残余面**：若子代理未携带任何负向标记
     （`PI_SUBAGENT` / `PI_ROLE` / 三条 argv 标记都不可见），且进程链形态看起来就是「顶层终端
     shell 直接起 agent」（宿主是 pi、终端 shell 是宿主的严格祖先（含父进程）、无中间 agent
     runtime），S1–S4 会全部成立而被判 main，子代理分支的摘工具/清 addendum 不会发生。
2. **`models.classify()` 的 provider 注册方式不同（PiG 缺口，见下节）**：TS 只注册模型、依赖
   pi-ai 内置 transport；Go 版额外注册 `classifiers["typesafe-system-one"]` 回调，协议与
   `ai.ClassifyTypesafeSystemOne` 对齐（URL `<baseUrl>/systemone`、body `{model,state,questions}`）。
   `jev_check` 自身不用这条路径（仍直连 HTTP），因此五个任务的判定完全未变。
3. **choice 概率的展示顺序**：TS 用上游 JSON 的键序（`Object.entries`），Go 的 `map` 无序，故
   `probs: kind:*` 行与 `structuredContent.probabilities` 的键按升序输出。**数值、verdict 文本、
   阈值判定均不变**，仅展示顺序。
4. **字符计数口径**：payload 截断与 `oneLine` 截断按「字符」（Go rune）计，TS 按 UTF-16 码元计。
   BMP 文本（中文/英文）完全一致；仅星平面字符（emoji 等）边界略有差别。截断标记文本逐字一致。
5. **`JEV_MAX_STATE_CHARS` 为负数时**：TS 会 `slice(0, -n)` 从尾部砍掉 n 个字符（JS 怪癖）；
   Go 视为「关闭截断」。NaN / `Infinity` 两边都是关闭截断。属有意收敛，不改变默认行为。
6. **`JEV_TIMEOUT_MS` 非数值/0/溢出**：复现 Node `setTimeout` 的钳制（一律 1ms），因此超时消息
   会是 `timeout after NaNms` 之类（TS 同样会在 1ms 后以 abort reason 报错）。数值解析复现
   `Number()`（空白、`Infinity`、`0x` 十六进制、NaN）。
7. **`IsLocalGatewayURL` 不做 WHATWG IPv4 数字简写归一**：`http://127.1/` 这类简写在浏览器/Node
   里会规范化成 `127.0.0.1`，Go 版判为远端（fail-closed，不静默放宽）。完整写法、`localhost.`、
   `::1`、IPv4-mapped（`[::ffff:7f00:1]`）与 IPv4-translated（`[::ffff:0:127.0.0.1]`、展开形态）
   的回环判定与 TS 等价（有表驱动测试）。
8. **未注册命令与事件钩子**：TS 权威源文件头明确「不 spawn 进程、不注册 command、不动 settings.json」，
   实现里也只有 `registerProvider` + `registerTool`。任务书提到的「命令 `/jev`」「事件钩子」在
   权威源中不存在，按**源码事实优先**未实现（见「任务书偏差」）。
9. 工具结果形状用 `sdk.ToolResult`（`Content` 为字符串），`Details` / `StructuredContent` 字段名与
   TS 一致；`isError` 分支的 `structuredContent` 与 TS 完全相同（前三类错误只有 `error`，
   catch 分支带 `task/error/advisory`）。
10. 启动告警文案与 TS 同形（`missing MAGPIE_API_KEY/WINDHUB_API_KEY: ...`），写 stderr。
11. 子代理分支清空内置分类器 provider 用 `registerProvider("typesafe", {models: []})`：已核对 PiG
    `composeNativeProvider`（`definitions != nil` 时按定义列表重建），空列表即清空，与 TS 的
    「提供 models 即整体替换」语义一致。
12. **响应体上限与分类器答案校验（TS 侧无对应加固）**：`jev.go` / `classify.go` 的 HTTP 响应改为
    有界读取（`maxResponseBodyBytes = 4 MiB`，`io.LimitReader(..., +1)`，超出即
    `response body too large` fail-closed，不再随上游无限缓冲）；`classifyWith` 在回传前用与
    `validateAnswers` **同一套** `validateAnswer` 校验每个答案（`noul`/`bool` 概率有限且在 `[0,1]`、
    `choice` 的 `probabilities` 对象与 `confidence` 均在 `[0,1]` 且标签属于 `criteria`、`score`
    为有限数且 `>=0`，有 `criteria` 时上界 `len(criteria)-1`，`criteria` 亦接受 `[]any` / `[]string`
    标签数组；未知 question `type` 一律拒绝），畸形答案返回 `error` 而不是 `stopReason: "stop"`。
    `PIG_HARNESS_ARGV_FILE` 桥接改为一把锁包住整段临界区（cache 命中直接返回），并发调用不会各自
    重读或退回空 argv。
13. **HTTP 重定向与凭据外发加固**：`jev.go` 的 `Call`、`classify.go` 的 `classifyWith` 与
    `DefaultJevAPI()` 一律使用 `noRedirectClient()` / `noRedirectDoer()`
    （`CheckRedirect` 返回 `http.ErrUseLastResponse`）：任何 3xx 都作为非 2xx HTTP 状态码报错返回，
    绝不自动跟随重定向转发 `payload` 或 `Authorization` 头。TS 侧对应改动是 `fetch` 的
    `redirect: "error"`。
14. **`classifyWith` 的 `baseUrl` 信任校验**：`model["baseUrl"]` 与 `api.Config.BaseURL` 不同且不是
    本机回环网关时，拒绝使用 `api.Lookup` 中的凭据并发起请求
    （`refusing to send credentials to untrusted model baseUrl ...`），防止凭据被带到第三方 host。
15. **回环判定收紧与 agent 目录解析**：`IsLocalGatewayURL` 对任何 userinfo（含空用户名
    `http://@127.0.0.1`）直接判远端；`ResolveAPIKey` 在 agent 目录无法解析（`HOME` 未设）时不再
    回退相对路径 `.pig/agent`：本机网关仍返回 `LocalGatewayKey`，否则 fail-closed
    （`cannot resolve agent config directory (HOME unset)`）。
16. **`details.summary` 完整拼接**：`executeCheck` 的 `summary` 由「第一条 verdict」改为
    `strings.Join(verdict.Verdict, " | ")`，`UNCERTAIN` 中间带与 `material disagreement` 不再
    从摘要里丢失（TS 侧同步改为 `verdict.join(" | ")`）。
17. **`bool` 题型与 `score` 数组 `criteria`（公开 API 层）**：`type: "bool"` 的公开题型在发往
    `/systemone` 的 wire 里改为 `type: "noul"`（不改动调用方原表，`criteria` 的 `{true,false}`
    对象原样携带），答案回传时还原为 `{"type":"bool","probability":p}`；校验侧
    `validateClassifierAnswers` 只接受 `noul` / `bool` / `choice` / `score` 四种题型
    （`bool` 按 `noul` 的 `[0,1]` 闭区间校验），其余（如 `invalid_type`）继续 fail-closed。
18. **`cmd/jev-mcp` 协议层安全上限**：`maxFrameBytes = 16 << 20`（16 MiB）作为解析前原始
    JSON-RPC 帧体与无换行单行缓冲的显式防线——`JEV_MAX_STATE_CHARS` 是进入 `Call` 之后的文本
    截断预算，`maxFrameBytes` 是解析前的协议层安全上限，超限拒绝是有意的防 OOM 行为；
    `maxHeaderBytes = 1 << 20` 限制未闭合的 Header 缓冲。**帧体/终止符口径统一**：原始帧体
    ≤16MiB，终止符（LF 或 CRLF）不计入帧体——完整行分支 `nl` 前紧邻 `\r` 时帧体按 `nl-1`
    计，无终止符累积分支仅在缓冲超过「帧体上限+1」时拒绝（恰为上限+1 且尾字节是 `\r` 时
    允许再等一字节作为合法 CRLF 的另一半，尾字节非 `\r` 即拒，悬挂 CR 不获无限缓冲豁免；
    EOF 前悬挂 `\r` 按超限拒）。`Content-Length` 分支用**减法比较** `len(carry)-headerEnd-
    sepLen < bodyLen` 判断字节是否到齐，消除加法溢出与切片 panic；`bodyLen < 0` 或
    `> maxFrameBytes` 时丢弃异常头部并回报 `-32700 Invalid Content-Length header`。
    EOF 对未终止尾帧同样施加帧体上限。
19. **`cmd/jev-mcp` 异步取消与有界退出**：`ExecuteCheckContext(ctx, params)` 让
    `notifications/cancelled` / `$/cancelRequest` 真正中断底层 `http.Request`（客户端主动取消
    返回 `jev_check failed: cancelled by MCP client`，与自身超时区分）；读循环与 `tools/call`
    执行解耦（`inFlightWg`），请求级 framing 显式传入 `dispatchPayload` → `handleRPC` →
    `sendResult`/`sendError`，消除共享 `responseWriter.current` 的 data race。EOF 时**不**立即取消
    在途请求（half-close 客户端在预算内仍能拿到回包），而是等待 `inFlightWg.Wait()`，同时以
    `drainTimeout = callTimeout() + 2s` 为界：超预算则 `cancelAllInFlight()` 并最多再等 200ms 退出，
    进程退出绝对有界；**超出该预算、进程退出前尚未写出的回包会被丢弃**（如实记录，不承诺
    「全部写出」）。同一 id 并发两条 `tools/call` 时后者立即返回
    `duplicate in-flight request id` 错误结果（requestKey 带类型标签，数字 `1` 与字符串 `"1"`
    互不覆盖），保证登记、取消、清理一一对应。**响应可见前的 id 注销**：worker 在向客户端
    写出响应之前先 `dropInFlight`（「客户看到响应 ⇒ id 已可复用」），defer 带校验的幂等
    注销只做带内清理——仅当表项仍是本 handler 的登记时才删除，不会误删复用该 id 的新登记。
20. **全局 schema 原子写入（惰性、先于响应）**：`cmd/jev-mcp` 的懒加载 schema
    （`~/.gemini/antigravity-cli/mcp/jev/`）由 `writeFileAtomic`（同目录 `CreateTemp` + 完整写入 +
    `Chmod` + **显式检查 `Close()`** + `Rename` 原子替换，进程内 `schemaWriteMu` 串行化）落盘，
    并发 agy 读者永远看到完整文件；写入在**每个 `tools/list` 允许分支**触发（`writeFileAtomic`
    内容一致时幂等跳写）且**在 tools/list 响应发出之前完成 best-effort 写入尝试**——写失败不
    阻断响应（`ensureLazySchemaFiles` 忽略写入错误），故不保证 schema 必然已存在；启动路径与
    被拒分支一律不写全局 schema（子代理被拒时连后台 fire-and-forget 写都不起）。「每个 `tools/list`
    允许分支」仅指 **MCP 直连模式**下的 `tools/list` 放行（这一类才有 agy 读取方；schema 写入是
    `cmd/jev-mcp` 这条 MCP 服务进程的行为，扩展模式不经过 `cmd/jev-mcp`，不是 schema 的写入方）；
    **不写情形是 `"mcp-hub:"` 放行**（Magpie Hub 托管模式）：托管 jev-mcp 的常驻
    `magpie.service` 守护进程没有 agy 读取方，写盘只会留下无人消费的独立副本；对比之下普通
    S1–S4 放行照旧写。多进程并发写 +
    并发读实测见 `TestWriteFileAtomicConcurrent`（真实 OS 子进程）。
21. **`jsNumber` 二进制/八进制与超时整数化**：`jsNumber` 在 `0x` 之外支持 `0b`/`0B`（基数 2）与
    `0o`/`0O`（基数 8）；带符号前缀（`+0b10`）仍为 NaN。`nodeSetTimeout` 对 `[1, maxTimeoutMs]`
    内的浮点数执行 `math.Trunc` 整数毫秒化（`1500.75` → `1.5s`）。
22. **`env` 包装层解析（GNU coreutils 9.7）**：`checkExecutableTokens` 与
    `executableTokenOf` 共用 `envCommandTokens`：长选项支持无歧义前缀缩写（`--argv`/`--arg` →
    `--argv0`、`--un` → `--unset`、`--spl` → `--split-string`），短簇逐字符（`-ia mask`、
    `-uFOO`、簇内 `a/u/C/S` 余部即参数），必需参数消费下一 token 或 `=` 内联值，可选参数
    （`--block-signal` 等）只取 `=` 值，`--` 终止选项相位、赋值与裸 `-` 终结选项解析。
    缺参尾随（`env -a`/`--argv0`/`-u`/`-C`/`-S` 无参数）返回「无可执行体」而非 panic；未知
    或歧义选项、`--help`/`--version`、`-0`+命令、无参选项带 `=值` 一律解析为「无可执行体」
    ——env 实际会 exit 125 不 exec，该 hop 的下一 token 既不被消费也不被当可执行体，
    `env --argv mask-name ctxmode` 这类 argv0 掩码不再漏检。
23. **PiG 提示词参数剥离**：`StripPromptArgTokens` 与 PiG `args.go` 的 `-p/--print` 消费规则
    一致——下一个 token 非 `@` 前缀且（非 `-` 前缀或为 `---` 前缀）才作为提示词吞掉：
    @file 与 `-` 开头的 marker 保留可见（`pi -p --name role-x` 仍是 marker，`pi -p @file`
    中 @file 不被吞），`---` 开头的提示词文本被吞。`-i/--prompt/--print` 同规则处理
    （PiG `args.go` 不含 `-i/--prompt` 定义，保留剥离属兼容面，不臆造 PiG 选项语义）。
24. **TS 空 userinfo 大小写**：`jev-gate.ts` 的 `^https?:\/\/[^/?#]*@` 加 `i` flag——
    `HTTP://@127.0.0.1`/`HtTp://@127.0.0.1` 这类大写 scheme 的空 userinfo 此前漏判回环。
25. **三种宿主模式与信任边界分工（Go 侧加固，无 TS 对应物）**：`identity.go` 的核心
    fail-closed 判据按宿主形态分成三条互不重叠的路径：
    - **① 扩展模式**（`IsSubagentSession`）：唯一入口是 hc S1–S4（`HC_TERMINAL_ID` +
      `terminal.get` 存活顶层记录 + S3 祖先链 + S4 拓扑），`mcpMode == false`，**不可能**
      走 MCP 专用分支。
    - **② MCP 直连模式**（`ResolveMCPAgentIdentity` 且 `HC_TERMINAL_ID` 在场——含全空白
      如 `" "`， trimmed 后按专用 S1 空白拒绝 `S1: HC_TERMINAL_ID is blank, not a terminal address`
      拒（该专用拒绝先于 `^t[0-9a-z]+$` 形状校验））：同样走 hc
      S1–S4，MCP 拓扑允许 jev-mcp 与终端 shell 之间至多一层宿主（agy/antigravity 或
      pi/pig），并且**同步写出** `~/.gemini/antigravity-cli/mcp/jev/` 懒加载 schema——
      这是 agy 客户端在首个 `tools/list` 响应可见前的读取对象。MCP 直连分支**只允许
      list 同步尝试写 schema**，启动路径与被拒分支一律不写。
    - **③ MCP Magpie Hub 托管模式**（`mcpMode && HC_TERMINAL_ID` **原始值为 `""`**，即
      `resolveMagpieHubParent`；全空白 `" "` 不算缺席，不会进入本分支）：常驻
      `magpie.service` 守护进程代表主代理托管 jev-mcp，
      进程树里没有任何 `HC_TERMINAL_ID` 可查，因此改用**内核级 `/proc` 证据**自证：
      **定向三跳采集**（不用 `readAncestorChain` 走链，避免多读 PID 1 与更远祖先）：
      hop 0（本进程）`ReadStat` 得 `parentPID`（要求无 err 且 `> 1`）、`ReadArgv`
      （要求无 err 且非空）、`ReadEnviron`（`nil` 时按 `negativeAncestorMarker` 原逻辑
      回退查三个变量——**hop 0 的 environ 不强求可读**）；hop 1（`parentPID`）`ReadStat` 得 `grandPID`（要求无 err 且
      `== 1`）、`ReadArgv`（要求无 err 且 `>= 2`，`Argv[0] == /root/.local/bin/magpie`
      且 `magpieDaemonSubcommands[Argv[1]]`）、`ReadEnviron`（要求无 err 且非 nil——
      **仅父进程（守护进程 / hop 1）的 environ 强制可读**）、
      `ReadExe`（要求无 err 且等于写死的 `/root/.local/bin/magpie`——argv[0] 可被
      `env -a/--argv0` 掩码改写，内核 exe 符号链接不可）、`ReadCgroup`（要求无 err 且
      `isMagpieServiceCgroup` 为真——**按 LF 逐字节精确匹配** `0::/system.slice/magpie.service`，
      不 trim 任何字符：孤立 `\r`、CRLF、前后空格、`.../magpie.service-extra`、
      `.../magpie.service/child`、legacy v1 控制器带同路径均不匹配）；hop 2（PID 1）
      **只调 `ReadStat(1)`** 确认 init 节点存在且读取无 err——PID 1 是拓扑终点而非被审跳，
      **绝不**对其调 `ReadCmdline` / `ReadArgv` / `ReadEnviron`（也不对 hop 0/1 调
      `ReadCmdline`），其不可读的 cmdline/environ 绝不能被视为「干净」。最后把
      `[hop0, hop1]` 交给 `negativeAncestorMarker(env, twoHops, 2)` 做前两跳负向标记扫描
      （只扫这两跳，因为它们的原始 `Argv` 刚刚被强制验证可读——hop 0 与 hop 1 的原始 argv 都
      必须真实可读（不可回退到 `Cmdline` 拼接）——且 hop 1 的 `Env` 亦被强制可读；hop 0
      的 `Env` 可回退，见上）。**两跳都要原始 `Argv`，但 environ 可读性要求只对 hop 1 成立**：environ
      层面仅 hop 1（daemon）强制要求可读，hop 0 的 environ 可读则用、不可读则回退到本进程的三个变量。
      任一条件不符或读取报错一律 fail-closed，退回普通 S1 判定。**该模式不写懒加载
      schema**（schema 写入只属于 **MCP 直连放行** 的每次 `tools/list`：幂等写、且在响应前完成；
      Hub 放行跳过）：托管 jev-mcp 的常驻守护进程没有 agy/antigravity 读取方，写盘只会留下
      无人消费的独立副本。
    - **信任边界分工**：`jev-mcp` 只负责「宿主服务实例」这一层核验；多客户端场景下
      「**仅主代理可调**」由前置宿主层强制隔离，不由本扩展承担——agy 侧由
      `agy-rules-hook` 拦截 `mcp_magpie_jev__jev_check` 与 `call_mcp_tool` 的
      `ToolName == "jev__jev_check"`；`claude-code` 子代理以 `--strict-mcp-config` 隔离、
      不挂 `magpie`；`pig` 子代理以 `--exclude-tools jev_check` 且不走 `magpie` hub。
      因此 jev-mcp 的放行口径是「宿主服务实例可信」，客户端级隔离规则见上述宿主层，
      本节不重复承诺其效果。

## PiG SDK / D78 缺口与绕法

- **D78（provider 对象跨进程载体）**：本次未触发。jev-gate 只用 `registerProvider(name, config)`
  这条「无函数配置」通道；`GetProvider`/`GetRegisteredNativeProvider` 的 Provider 对象载体未被使用。
- **新发现并绕过的缺口（classifier 解析是按 provider 的）**：TS 依赖 pi-ai 的**全局** API transport，
  只要 model 声明 `api: "typesafe-system-one"` 就能分类；PiG 把 classifier 实现放在每个 provider 的
  `Classifiers` 映射里（`coding/extension/model_registry.go` 的 `ProviderConfigInput.Classifiers`，
  以及 `internal/codingagent/native_provider_composer.go` 的 `base.Classify`/`extension.Classifiers`）。
  自定义 provider id `magpie-jev` 没有内置条目，若不注册实现，`models.classify("magpie-jev",...)`
  会返回 `Provider magpie-jev does not support classification`（`ai/classifier.go:231`）。
  **绕法（按 PLAN 硬规矩 6，不改 PiG 源码）**：用 SDK 支持的 `classifiers` 回调注册同一线协议
  （`ProviderClassifyFunc`），实现放在 `classify.go`，README 本节记录缺口。这是 SDK 允许的**最大
  等价面**：`jev_check` 不依赖它，`models.classify()` 与 TS 行为对齐（同样的 URL/ body / answers /
  usage 归一）。
- **D56（扩展 stderr 被丢弃）**：身份未确证的 warning 与凭据缺失告警都只能「尽力」送达，已在
  README/代码注释标注，不据此做判定。

## 任务书偏差（需 reviewer 注意）

任务书写「命令 `/jev`」「事件钩子」，但权威源 `jev-gate.ts` **既没有 command 也没有 `pi.on(...)`**
（文件头第 8–10 行：`不 spawn 任何进程、不注册 command、不动 settings.json；只做 registerProvider ×1
+ registerTool ×1`）。按「源码事实优先、不擅自扩大目标」的纪律，Go 版同样**不注册命令、不挂事件钩子**；
如需新增 `/jev`，属目标变更，应由主代理拍板后另立任务（并会引入与 TS 的行为差异）。

## 测试

全部测试零外网、零生产路径：`httptest.Server` 模拟 `/v1/systemone`（含 200 三种包裹形态、429/500、
畸形 JSON、`null`、数组、空 answers、缺键、非法概率、超时、调用方取消、截断、usage 别名、请求形状），
临时 Unix socket 模拟 herdr-core `terminal.get`（含 parent 各形态、坏 JSON、错 id、无 socket、静默超时），
`/proc` 合成祖先链覆盖 S1–S4 与负向标记、`PIG_HARNESS_ARGV_FILE` 桥接（成功/缺文件/坏 JSON/marker），
以及 `go.work` 下的并发安全（`-race`）。**不触碰**生产 `/root/.pi`、生产 herdr-core socket 与本地 Magpie：

逐包实测（`env -u PIG_EXT_HOST_INFO go test -count=1 -v ./...`，零外网、零生产路径）：

| 包 | 顶层用例 | 含子测试 PASS 条目 | FAIL | DATA RACE |
|---|---|---|---|---|
| `go/jev-gate` | 73 | 386 | 0 | 0 |
| `go/jev-gate/cmd/jev-mcp` | 18 | 45 | 0 | 0 |

```
$ gofmt -l go/jev-gate/ go/jev-gate/cmd/jev-mcp/   # 无输出
```

各包单独跑：`(cd go/jev-gate && env -u PIG_EXT_HOST_INFO go test -count=1 ./...)` 与
`(cd go/jev-gate/cmd/jev-mcp && env -u PIG_EXT_HOST_INFO go test -count=1 ./...)`，均 exit 0。

覆盖矩阵（与 TS 行为对照）：

| 面 | 测试 |
|---|---|
| 冻结阈值 | `TestFrozenThresholds`（逐个断言 0.35/0.8/0.95 数值） |
| 三档边界 | `TestTriage3Boundaries`（0.34 / 0.35 / 0.79 / 0.80 / 0.99 / 缺失） |
| 5 类任务结论 | `TestVerdictContractLint` / `…GateScan` / `…ReturnTriage`（0.94/0.95、0.79/0.80）/ `…Disagreement` / `…SourceAudit` / `TestVerdictUnknownTask` |
| 问句表 | `TestQuestionsFor`（逐任务键序与类型）、`TestQuestionWireShape`（逐字节 JSON） |
| 概率/标签解析 | `TestProbOf`（15 例）、`TestChoiceOf`（9 例非法形态） |
| 配置语义 | `TestConfigFromEnv`（默认、`MAGPIE_BASE_URL` 优先、`WINDHUB` 回落、NaN、0、十六进制/二进制/八进制、Infinity、小数毫秒截断）、`TestTruncatePayload`、`TestOneLine`、`TestFormatHelpers`、`TestNodeSetTimeoutTruncates` |
| 凭据/回环 | `TestIsLocalGatewayURL`（25 例）、`TestResolveAPIKeyOrder`、`TestResolveAPIKeyAgentDir`、`TestResolveKeyOrError` |
| HTTP 契约 | `TestCallJevAcceptedEnvelopes`（3 形态）、`TestCallJevUsageAliases`（6 例）、`TestCallJevRequestShape`、`TestCallJevFailures`（10 例）、`TestCallJevRateLimitedBody`、`TestCallJevTimeout`、`TestCallJevCallerCancellation`、`TestCallJevMissingCredential`、`TestCallJevTruncatesPayload`、`TestOversizedResponseBodyFailsClosed`（>4 MiB 响应体：`Call` / `classifyWith` 两路均 fail-closed） |
| 响应校验 | `TestUnwrapSystemOneBody`（6 例）、`TestValidateAnswers`（含 score 档位越界、未知题型 fail-closed） |
| 工具/注册 | `TestExecuteCheckInvalidTask` / `…EmptyPayload` / `…ContractLintRole` / `…Success` / `…SummaryKeepsEveryVerdictLine` / `…ContractLintSuccess` / `…Truncation` / `…HTTPError` / `…RequestBodyIsSmall`、`TestJevCheckSchema`、`TestToolDefinition`、`TestProviderConfig`、`TestNewExtensionBranches` |
| 身份判定 | `TestResolveAgentIdentityNegativeMarkers`（5 例）、`TestResolveAgentIdentityProofChain`（S1 缺失/全空白 id 单独拒、非地址形状/伪造 id 仍须过 S2、S2 查询失败、S3 不在祖先链/无运行时祖先/空 cmdline、S4 中间运行时/第二个 pi/祖先 env/CLI 标记、主代理子进程/打包单元/融合/融合未知）、`TestQueryHcTerminalInfo`（hc `terminal.get` 报文边界：`parent:null,state:"live"` 成功、缺 `parent` 键/`parent:""`/非字符串 parent/非 `"live"` state/`result:null`/错 id/address 不匹配/zero/negative/fractional/string/bool/缺失 pid/坏 JSON 一律 fail-closed，外加空回复（半关闭 EOF）、出站 `terminal.get` 报文字段抓包（jsonrpc/id/method/params.caller/params.terminal）、无 socket 与静默超时边界——后者用 `t.Cleanup` 关通道立即回收服务端协程）、`TestResolveHcTerminalIdentity`（hc 身份形状：顶层 parent null 判 main、带父地址判 subagent、pid 不在祖先链仍 S3 失败、畸形 terminal id 先于 socket 查询判死、导出 `HC_TERMINAL_SOCKET=/tmp/attacker.sock` 时拨号路径仍恒为硬编码 `HcSocketFile`）、`TestResolveMCPAgentIdentity`（MCP 拓扑：agy/pi 宿主层、`bash -c` inline 非宿主、嵌套宿主、forbidden runtime（含 `/usr/local/bin/dispatch-agent-go` 祖先 S4 拦截）、未知中间层、空 cmdline）、`TestResolveMCPMagpieHubParent`（Magpie Hub 托管模式：daemon 宿主四个服务子命令放行、扩展模式永不进该分支、**全空白 `HC_TERMINAL_ID` 不得进入该分支**（按原始值判缺席）、真实多层级 cgroup 行匹配、`exe` 不符/读取报错、`cgroup` 不符（含 `hc-hold-*.service`、`herdr-core.service`、`magpie.service-extra`、`magpie.service/child.service`、`magpie.service.d/*.conf`、空内容）/读取报错、父进程 `Env == nil`、父进程 `Cmdline` 非空而原始 `Argv` 缺失、本进程原始 `Argv` 缺失、链在父进程截断无 PID 1 节点、父进程未 reparent 到 init、非受信 argv0、非服务子命令（含 `mcp`）、缺第二 token、**必需 reader 字段为 nil 一律 fail-closed**（`ReadStat`/`ReadArgv`/`ReadEnviron`/`ReadExe`/`ReadCgroup` 五个字段逐一置 nil，不 panic）、本进程/祖先 env 与 argv 负向标记、jev-mcp 与 daemon 之间存在 agent runtime、伪造变量表无效、单跳链、`isMagpieServiceCgroup` 匹配器——按**区分性边界**逐条断言：LF 精确行/无尾换行/跨多层级正例；孤立 `\r`、CRLF、`-extra`、嵌套 child、`hc-hold-*`、`herdr-core`、legacy v1 控制器带同路径、前后空格、缺尾字符、大小写、空内容等反例）、`TestEnvArgv0Masking`（env 掩码：`-a`/`--argv0`/`--argv`/`--arg`/`-ia`/`-iam`/`-S` 七种形态×扩展/MCP 两种模式）、`TestEnvCommandTokens`（GNU env 9.7 选项表 42 例：缩写、簇、尾随缺参、未知/歧义、`-0`、可选参数、`-S` 重扫、permutation-free）、`TestPromptArgStrippingFlagBoundary`（PiG 消费规则：@file/marker 可见、`---` 提示词吞掉）、`TestResolveAgentIdentityUnreadableAncestry`、`TestDetectSubprocessForm`、`TestLoadEffectiveArgs`（6 子例，含「缓存优先于重新 export 的变量」）、`TestLoadEffectiveArgsConcurrent`（8 goroutine × 200 轮并发，`-race`）、`TestReadProcSelf`、`TestParseProcArgv`（含内部/尾部空参数保留）、`TestReadProcArgvPreservesEmptyArgs`（真实子进程跑生产 `readProcArgv(os.Getpid())`，逐项比对 `left`/`""`/`right`）、`TestPackedCellArgvFileSharedAcrossExtensions`（两顺序×双侧独立 ArgvCache） |
| 分类器回调 | `TestClassifyTypesafeSystemOne`、`…Failures`、`TestClassifyWithoutUsage`、`TestClassifyRejectsMalformedAnswers`（畸形答案 + `bool` 题型 + `score` 数组 `criteria` 正反例）、`TestClassifyBoolQuestionWireMapping`、`TestClassifyRejectsUntrustedBaseUrl` |
| 并发 | `TestExecuteCheckConcurrent`（8 goroutine × 8 次，`-race`） |

`cmd/jev-mcp` 侧覆盖：`TestVersionFlag`、`TestIdentityResolverIsSharedCore`（真实 handleRPC
门禁路径 + 环境显式覆写）、`TestMCPIdentityEnvChains`、`TestToolsListGate`、
`TestToolsListMagpieHubHosted`（`"mcp-hub:"` 放行仍服务 `jev_check`，且不写懒加载 schema——
普通放行照旧写由 `TestToolsListGate`/`TestSchemaFilesWrittenBeforeToolsListResponse` 覆盖）、
`TestSchemaFilesWrittenBeforeToolsListResponse`（spy writer 断言响应可见时 schema 已存在且合法）、
`TestInFlightDroppedBeforeResponseVisible`（spy writer 断言响应字节已交付但 Write 未返回时 id 已注销）、
`TestLazySchemaNotWrittenWithoutToolsList`（子进程跑真实 main() 启动路径）、
`TestDrainFrameBound` / `TestReadLoopFrameBounds`（16MiB+LF/CRLF、分块 body/CR/LF 接受；
16MiB+1、悬挂 CR、EOF 前悬挂 CR 拒绝）、`TestToolsCallGate`、
`TestWriteFileAtomicConcurrent`（读者 barrier + 4 个真实 OS 写进程，仅统计首个成功写到
末位写完成间读：OVERLAP_READS≥100、EMPTY=PARSE_ERRORS=SCHEMA_INVALID=READ_ERRORS=0、
无 .tmp 残留）；正控制已移交 verifier 探针 `TestProbeSchemaReaderDetectsCorruption` 覆盖。

## 隔离 PiG 实测记录（2026-10-24）

均经 `go/bin/pig-test`（写死 `PIG_HOME=/root/.pig-test`，清除可绕过变量），生产 `/root/.pi` 零改动：

1. **加载冒烟**

   ```
   $ ./bin/pig-test -e ./jev-gate -p "回复 OK"
   EXIT=0
   OK
   ```

2. **真实入口（工具可见性）**（2026-10-24 经典 herdr 时代记录，保留备查）：
   `--mode json -p 'Call the jev_check tool …'` → `EXIT=0`，无 panic、
   无扩展加载错误；但模型回「No jev_check tool」，请求里工具只有 `read/bash/edit/write`。
   **原因（非缺陷）**：本次运行发生在嵌套派发会话内，S4 发现「宿主与终端 shell 之间存在另一个 agent
   runtime」→ 按设计 **fail-closed 判子代理** → 子代理分支不注册 `jev_check`/`magpie-jev`，只清空
   `typesafe`。
   主代理分支的注册内容由 `TestToolDefinition` / `TestProviderConfig` / `TestNewExtensionBranches`
   静态覆盖；**在真正的顶层主代理终端里看到 `jev_check` 仍需 verifier 在非嵌套会话复跑一次**（未做，
   如实记录）。

## 未做 / 遗留

- 未在真实主代理 pane 里做 `jev_check` 端到端调用（原因见上，嵌套环境下被判子代理）；未向本地
  Magpie `/v1/systemone` 发真实分类请求（避免消耗配额；HTTP 路径由 httptest 全量覆盖）。
- `calibrate/`（TS 侧校准脚本与 fixtures）不移植：它属于 TS 源仓的校准工具，读 TS 源文件抽表；
  Go 版问句表已逐字对齐并有 `TestQuestionWireShape` 钉住，改问句时仍应回 TS 侧重跑校准。
- 展示顺序（choice 概率升序）与字符计数口径差异见「与 TS 的行为差异」3、4。
- 发现但**未修改** TS 侧的健壮性隐患（按任务要求只报告）：`JEV_MAX_STATE_CHARS` /
  `JEV_TIMEOUT_MS` 用 `Number(env || default)`，拼错时得到 NaN —— 超时被 Node 钳到 1ms（每次调用
  立即 abort），截断则完全关闭；建议后续在 TS 侧对非有限值显式告警。负值 `JEV_MAX_STATE_CHARS`
  会触发 `slice(0,-n)` 的「砍尾」怪癖（Go 版已收敛为关闭截断）。分类器阈值语义本身未发现错误。
- 历史提交说明（第 2 批收尾时）：Go 版初版曾按任务要求等 C 档 verifier + reviewer + oracle
  门禁通过后才 `git commit`（提交同时带上 `go/go.work` 的 `./jev-gate` 一行）。
- 本次加固（MF-3/MF-4/MF-5、SF-1/SF-2/SF-5/SF-6、C-2）在分支 `fix/jev-gate-audit-hardening`
  以 4 个阶段性本地提交落地（未 push、未 merge）；MCP 侧 `readLoop` 的 EOF 有界收尾、原子 schema
  写入与 `maxFrameBytes` 上限均为该分支新增，TS 权威源保持稳定（TS 侧同步项仅
  `redirect: "error"`、空 userinfo 拦截与 `summary` 完整拼接三处）。
