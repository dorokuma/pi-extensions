<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/logo-light.svg">
  <img alt="pi-extensions logo" src="assets/logo-light.svg" width="64" height="64">
</picture>

# pi-extensions

**面向 PiG 与 Pi 编程代理的原生 Go 扩展、TypeScript 扩展、System One 分类器门禁、角色安全守卫与联邦式分发套件。**

[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&labelColor=18181b&logo=go)](https://go.dev)
[![活跃 Go 模块: 16](https://img.shields.io/badge/Active%20Go%20Modules-16-818cf8?style=flat-square&labelColor=18181b)](#原生-go-模块)
[![注册表条目: 21](https://img.shields.io/badge/Registry%20Entries-21-34d399?style=flat-square&labelColor=18181b)](#联邦注册表与分发机制)
[![托管 TS 扩展: 4](https://img.shields.io/badge/Hosted%20TS-4-3178C6?style=flat-square&labelColor=18181b&logo=typescript)](#typescript-扩展与上游级联条目)
[![PiG & Pi](https://img.shields.io/badge/Runtime-PiG%20%2F%20Pi-fbbf24?style=flat-square&labelColor=18181b)](#架构概览)

[架构概览](#架构概览) · [原生 Go 模块](#原生-go-模块) · [联邦注册表与分发](#联邦注册表与分发机制) · [开发与验证](#开发与验证)

[English](README.md) · **简体中文**

</div>

## 架构概览

`pi-extensions` 以 [`federated/registry.json`](federated/registry.json) 为唯一权威数据源，协同管理两套运行时栈与统一分发工具链：

1. **原生 Go 工作区（[`go/`](go)）**：基于 Go `1.26.0` 与 PiG Extension SDK（`github.com/MichaelKinsy/PiG/extensions/sdk`）构建的零 Node 依赖模块，由 PiG 直接按 `~/.pig/agent/extensions/<name>/go.mod` 原生加载；同时包含 `pi-ext-install`、`jev-mcp` 与 `verifier-expect-fail` 三个纯 Go 独立命令行工具。
2. **TypeScript 扩展（[`extensions/`](extensions)）与联邦安装器（[`install.sh`](install.sh)）**：托管本仓 `hosted` TypeScript 扩展与上游宿主仓 `federated` 级联同步，由 `go/cmd/pi-ext-install` 统一驱动，内置原生 Go 目录接管识别、残留 `.ts` 自愈清理与无 Node 宿主机防崩溃保护。

```mermaid
flowchart LR
    Reg["federated/registry.json (21 条注册项)"] --> CLI["bash install.sh (go/cmd/pi-ext-install)"]
    CLI --> Guard["无 Node 宿主机与原生 Go 共存保护"]
    Guard --> Dest["~/.pig/agent/extensions/"]
    GoSrc["go/* (13 个原生 PiG 扩展模块)"] --> Dest
    SDK["~/.pig/state/pigsdk/sdk-*"] --> GoSrc
    Dest --> Runtime["PiG 原生运行时 / Pi TS 运行时"]
```

### 当前仓库组件盘点

- **21 条联邦注册表记录**（[`federated/registry.json`](federated/registry.json)）：`13` 个 `native` 原生 Go 扩展、`4` 个 `hosted` 仓内 TypeScript 扩展、`2` 个 `federated` 上游级联扩展、`2` 个 `external` 外部只读巡检条目。
- **16 个活跃 Go 模块**（纳入 `make check` 全量门禁）：`13` 个原生 PiG 扩展模块、根模块 [`go/go.mod`](go/go.mod)（含安装器 [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) 与 `go/internal/version`）、独立 MCP 服务 [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) 以及反例断言工具 [`go/verifier-expect-fail`](go/verifier-expect-fail)。
- **示例与归档源码**：最小 SDK 示例 [`go/examples/hello`](go/examples/hello)（`1` 个独立模块）；`3` 个保留在 [`go/go.work`](go/go.work) 供参考但不参与部署与默认构建循环的归档 Go 模块（`herdsman`、`moshi-hooks`、`pi-context-pruning`，见 [`go/Makefile`](go/Makefile) `RETIRED_COMPONENTS`）；已被原生 `go/tool-guard` 接替的历史 TS 源码 [`extensions/exclude-tools-guard`](extensions/exclude-tools-guard) 以及归档目录 [`archive/herdsman-bridge-ts`](archive/herdsman-bridge-ts)。

## 原生 Go 模块

### 活跃 PiG 原生扩展（13 个模块）

PiG 在会话启动时直接扫描并加载 `~/.pig/agent/extensions/<destName>/go.mod` 对应的原生 Go 扩展目录或软链接。

| 模块路径 | 部署目录名 | 核心职责 |
| --- | --- | --- |
| [`go/tool-guard`](go/tool-guard) | `tool-guard` | 子代理 fail-closed 身份识别与角色工具隔离守卫（由 `exclude-tools-guard` 演进改名）。通过 `herdr-core`（`hc` Unix 套接字 `terminal.get`）顶层终端校验与 `/proc/<pid>` 祖先链扫描（识别 `DISPATCH_ROLE`、`PI_SUBAGENT=1`、`PI_ROLE` 及中间代理运行时），在子代理会话中剥离主代理专属工具（`jev_check`、`ask_user_question`）并清理 `<addendum>` 提示块，同时保持 `grep`、`find`、`ls`、`bash` 原生工具正常开放 |
| [`go/jev-gate`](go/jev-gate) | `jev-gate` | System One 分类器门禁扩展：注册 `magpie-jev` 分类器提供方（默认 `http://127.0.0.1:3425/v1`，模型 `group/classifier`）与 `jev_check` 工具，固化 `contract_lint`、`gate_scan`、`return_triage`、`disagreement`、`source_audit` 五类结构化判定任务；在子代理会话中自动清空分类器提供方以防子代理自审 |
| [`go/auto-continue`](go/auto-continue) | `auto-continue` | 回合结束状态机：检测助手在多步计划中途非预期停步，仅在会话空闲、无上游报错且编辑器无待发用户输入时按轮次上限自动触发续跑提示 |
| [`go/cache-stats`](go/cache-stats) | `cache-stats` | 零侵入提示词缓存观测扩展：统计单轮与全会话缓存命中率、对比相邻请求的系统提示词与工具定义前缀漂移、渲染 TUI 底部状态栏，并提供 `/cache-stats`（`enable`、`disable`、`reset`、`prefix`）命令 |
| [`go/codegraph-go`](go/codegraph-go) | `codegraph-go` | [`codegraph-go`](https://github.com/dorokuma/codegraph-go) 原生客户端桥接扩展：自动判定有效工作区根目录，按需惰性拉起子进程并通过 JSON-RPC 多路复用转发图谱查询 |
| [`go/no-tables`](go/no-tables) | `no-tables` | 零配置终端 Markdown 净化转换器：在 `message_end` 阶段将助手输出中的 Markdown 表格转换为分项列表，规整 `h3` 至 `h6` 标题、图片、链接以及粘连代码块围栏与加粗闭合标记 |
| [`go/pi-vcc`](go/pi-vcc) | `pi-vcc` | 会话全局 `#N` 编号上下文压缩器（`before_compact` 钩子与按 Token 预算排序的结构化摘要），配套 `recall` 工具及 `/pi-vcc`、`/vcc-recall` 命令检索或展开已压缩的历史片段 |
| [`go/pi-my-compact-ui`](go/pi-my-compact-ui) | `pi-my-compact-ui` | 紧凑型工具调用分组 TUI 渲染器，支持原生思考块折叠抑制与自定义压缩摘要视图 |
| [`go/rpiv-ask-user-question`](go/rpiv-ask-user-question) | `rpiv-ask-user-question` | 交互式结构化提问 TUI 浮层（注册 `ask_user_question` 工具，单次最多 4 题、每题 2 至 4 项，支持多选、双栏 Markdown 预览、外部编辑器输入及 9 种界面语言） |
| [`go/pi-emphasis`](go/pi-emphasis) | `pi-emphasis` | 跟随 TUI 实时主题切换的 Markdown 重点着色转换器，并按渲染能力动态注入 `reply_style` 系统提示段落 |
| [`go/pi-env`](go/pi-env) | `pi-env` | 分层读取项目级 `.pi/settings.json` 与全局 `settings.json` 中的 `env` 字段并注入进程环境变量，支持 `$VAR` / `${VAR}` 插值、覆盖告警、`/env` 命令及上下文消息过滤 |
| [`go/pi-tinyfish`](go/pi-tinyfish) | `pi-tinyfish` | 基于 TinyFish 接口的网页搜索与多 URL 批量抓取工具（单次最多 10 个 URL），内置确定性的行数与字节截断元数据汇报 |
| [`go/deliver-report`](go/deliver-report) | `deliver-report` | 受控子代理报告投递工具（1 MiB 载荷上限、35 秒超时控制），将结构化结果安全递送至匹配 `^t[0-9a-z]+$` 的 `dispatch-report` 终端地址 |

### 独立 Go 命令行工具与 SDK 示例

| 模块路径 | 可执行产物 / 入口 | 用途说明 |
| --- | --- | --- |
| [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) | `pi-ext-install` | `bash install.sh` 背后的纯 Go 安装与巡检实现，解析 `federated/registry.json` 执行 `--list`、`--audit`、`--dry-run`、`--all` 与按名安装 |
| [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) | `jev-mcp`（常部署为 `jev-mcp-go`） | 纯 Go MCP stdio 服务端（同时兼容 NDJSON 行定界与 `Content-Length` JSON-RPC 2.0 帧），复用 `go/jev-gate` 的 S1 至 S4 身份判定核与惰性 Schema 落盘逻辑对外提供 `jev_check` |
| [`go/verifier-expect-fail`](go/verifier-expect-fail) | `verifier-expect-fail` | 双快照对照与反例探针机械断言包装器：直接以原始 `argv` 执行子命令，严格校验非零退出码、`--expect-re` 命中、可选 `--reject-re` 排除以及跨 Go `go test`、Python `unittest`/`pytest`、Rust `cargo test` 解析的 `--min-tests` 实际执行用例数下限 |
| [`go/examples/hello`](go/examples/hello) | `Extension()` | PiG Extension SDK 最小参考示例，注册 `hello_ping` 工具（可通过 `make -C go examples-smoke` 冒烟验证） |

在 [`go/`](go) 工作区内单独编译各命令行工具：

```bash
# 编译联邦安装器 CLI
go -C go build -o bin/pi-ext-install ./cmd/pi-ext-install

# 编译纯 Go Jev MCP 服务端（首次需先建立 staged PiG SDK 软链接）
make -C go sdk-link
go -C go/jev-gate/cmd/jev-mcp build -o ../../../bin/jev-mcp-go .

# 编译反例期望失败断言工具
go -C go/verifier-expect-fail build -o ../bin/verifier-expect-fail .
```

## 联邦注册表与分发机制

根目录 [`install.sh`](install.sh) 是薄兼容入口，自动委托给 [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) 并以 [`federated/registry.json`](federated/registry.json) 为唯一配置源。默认目标目录为 `~/.pig/agent/extensions`（支持 `--dest-dir <DIR>` 或环境变量 `PI_EXT_DEST_DIR` 覆盖）。

### 四类注册表条目（共 21 条）

| 类别（`category`） | 数量 | 注册条目清单 | `install.sh` 行为语义 |
| --- | --- | --- | --- |
| `native` | 13 | `auto-continue-go`, `cache-stats`, `codegraph-go-ext`, `tool-guard`, `jev-gate-go`, `no-tables-go`, `pi-emphasis`, `pi-env`, `pi-my-compact-ui`, `pi-tinyfish`, `pi-vcc`, `rpiv-ask-user-question`, `deliver-report` | 由 PiG 按 `<destDir>/<destName>/go.mod` 直接加载；`install.sh` 不做 TS 覆盖，仅在 `--list` 与 `--audit` 中执行只读巡检 |
| `hosted` | 4 | `auto-continue`, `no-tables`, `jev-gate`, `magpie-image` | 从本仓 `extensions/<name>/src/<name>.ts` 按 MD5 幂等安装（`0644`）；若目标存在同名原生 Go 扩展目录则自动跳过并清理残留 `.ts` |
| `federated` | 2 | `codegraph-go`, `pi-cache-stats` | 级联调用上游宿主仓 `integrations/pi/install.sh`（注入 `PI_EXT_DEST`）；若原生 Go 扩展目录在位则同样自动跳过级联 |
| `external` | 2 | `herdr-agent-state`, `moshi-hooks` | 外部工具带外生成与维护（其中 `herdr-agent-state.ts` 受硬编码 `neverWrite` 拒绝名单双重锁定），仅在 `--audit` 时只读核查，绝不写入 |

### TypeScript 扩展与上游级联条目

- **[`extensions/magpie-image`](extensions/magpie-image)**（`hosted`，仅 TypeScript 版本）：将本地 Magpie 网关（默认 `POST http://127.0.0.1:3425/v1/images/generations`，支持 `MAGPIE_IMAGE_BASE_URL` 与 `MAGPIE_IMAGE_MODEL` 覆盖）注册为独立图像提供方 `magpie-image`，供 `models.generateImages()` 调用且不覆盖 `models.json` 中的 `magpie` 对话模型配置。
- **[`extensions/auto-continue`](extensions/auto-continue)**、**[`extensions/no-tables`](extensions/no-tables)**、**[`extensions/jev-gate`](extensions/jev-gate)**（`hosted`）：面向具备 Node.js 运行时的 Pi 环境保留的 TypeScript 实现；在 PiG 环境下由同名原生 Go 模块接管。

### 安装与只读审计命令

```bash
# 列出全部 21 条注册扩展的类别、权威源与当前部署状态
bash install.sh --list

# 执行只读漂移巡检（核对 MD5、文件权限、原生 Go 目录状态及目标目录未登记文件告警）
bash install.sh --audit

# 预演全量同步动作，不改动任何磁盘文件
bash install.sh --dry-run --all

# 将 hosted 与 federated TypeScript 扩展同步至隔离暂存目录
bash install.sh --dest-dir /tmp/pi-ext-staging --all

# 在具备 Node.js 的环境下单独安装指定 hosted 扩展
bash install.sh magpie-image
```

### 无 Node 宿主机与原生共存安全机制

- **原生 Go 优先接管与残留自愈**：当目标目录下存在含 `go.mod` 的同名原生 Go 扩展目录时，`install.sh` 对相应的 `hosted` 或 `federated` 条目自动跳过 `.ts` 写入，并清理已存在的旧 `.ts` 文件或失效软链接，防止新旧扩展并存触发重复事件。
- **无 Node 宿主机启动保护**：在未安装 `node` 的纯 Go PiG 宿主机上，向真实 `~/.pig/agent/extensions` 目录写入无原生目录接管的 `.ts` 扩展会导致会话启动报错。`install.sh --all` 会自动跳过此类 `.ts` 写入并清理残留文件；显式按名安装 `.ts` 扩展则会直接报错退出（除非显式传入 `--dest-dir <暂存目录>` 或设置 `PI_EXT_ALLOW_ZERO_NODE_TS=1`）。
- **`neverWrite` 双重写保护**：`herdr-agent-state.ts` 同时写入 `federated/registry.json` 的 `neverWrite` 清单与 `pi-ext-install` 编译期硬编码拒绝表，任何参数组合均不会覆盖该文件。

## 开发与验证

### PiG SDK 软链接与模块替换守卫

原生 Go 扩展统一导入 `github.com/MichaelKinsy/PiG/extensions/sdk`。本地开发与检查时，`make -C go sdk-link` 会自动查找 `${PIG_HOME:-~/.pig}/state/pigsdk/sdk-*` 下最新释放的 SDK 目录，并在 `go/pigsdk`（已被 `.gitignore` 忽略）建立符号链接。

为防止篡改 PiG 运行时（`GOWORK=off`）的 staged SDK 注入通道，`make -C go mod-guard` 强制执行两项静态检查：

1. 除独立 CLI `go/jev-gate/cmd/jev-mcp/go.mod` 允许严格指向 `../../../pigsdk` 外，其余所有 `go.mod` 与 `go/go.work` 严禁对 `github.com/MichaelKinsy/PiG/extensions/sdk` 声明 `replace`。
2. `go/go.work` 必须包含 `./pigsdk` 且完整覆盖全部活跃顶层组件。

### 运行 `make check` 门禁

根目录 [`Makefile`](Makefile) 提供仓库唯一标准检查入口 `make check`：

```bash
make check
```

`make check` 串联执行以下两阶段验证：

1. **`make install-check`**：对 `install.sh` 与 `tests/install.test.sh` 执行 `bash -n` 语法校验，运行 `GOWORK=off go test -race -count=1 ./cmd/pi-ext-install/...` 竞态单元测试，并在装有 `jq` 的环境中编译临时二进制跑通 [`tests/install.test.sh`](tests/install.test.sh) 全部 86 项端到端安装与防护断言。
2. **`make go-check`**（`make -C go check`）：依次执行 `mod-guard`、`fmt-check`（`gofmt -l`）、`sdk-link`、`go vet ./...`、`go build ./...` 以及 `env -u PIG_EXT_HOST_INFO go test -p 2 -count=1 ./...`，覆盖 `go` 根模块及全部 15 个活跃子模块（`auto-continue`、`cache-stats`、`codegraph-go`、`deliver-report`、`jev-gate`、`jev-gate/cmd/jev-mcp`、`no-tables`、`pi-emphasis`、`pi-env`、`pi-my-compact-ui`、`pi-tinyfish`、`pi-vcc`、`rpiv-ask-user-question`、`tool-guard`、`verifier-expect-fail`）。

在未安装本地 PiG 运行时的 GitHub Actions 环境（[`.github/workflows/ci.yml`](.github/workflows/ci.yml)）中，CI 自动执行 `make install-check` 与 `make -C go mod-guard`；在已完成 PiG SDK 释放的开发宿主机上则执行完整 `make check`。
