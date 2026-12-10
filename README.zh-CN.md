<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/logo-light.svg">
  <img alt="pi-extensions logo" src="assets/logo-light.svg" width="64" height="64">
</picture>

# pi-extensions

**面向 PiG 与 Pi 编程代理的原生 Go 扩展、TypeScript 扩展与统一安装管理工具集。**

[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&labelColor=18181b&logo=go)](https://go.dev)
[![Go 扩展: 14](https://img.shields.io/badge/Go%20Extensions-14-818cf8?style=flat-square&labelColor=18181b)](#扩展模块一览)
[![注册项: 22](https://img.shields.io/badge/Registry%20Entries-22-34d399?style=flat-square&labelColor=18181b)](#快速开始)
[![PiG & Pi](https://img.shields.io/badge/Runtime-PiG%20%2F%20Pi-fbbf24?style=flat-square&labelColor=18181b)](#扩展模块一览)

[快速开始](#快速开始) · [扩展模块一览](#扩展模块一览) · [独立命令行工具](#独立命令行工具) · [开发与检查](#开发与检查)

[English](README.md) · **简体中文**

</div>

`pi-extensions` 集中维护 14 个由 PiG 直接加载的纯 Go 扩展（[`go/`](go)），以及面向 Node 环境 Pi 的 TypeScript 扩展（[`extensions/`](extensions)）。全部 22 项扩展清单统一登记在 [`federated/registry.json`](federated/registry.json) 中，通过 [`install.sh`](install.sh) 完成状态巡检与分发。

## 快速开始

运行 `install.sh` 需本机已安装 **Go 1.26+**（脚本在本地编译并运行 Go 安装器，不从 Release 下载预编译二进制）。首次克隆仓库尚未执行 `make -C go sdk-link`（或当前机器未安装 PiG）时，请在命令前加上 `GOWORK=off`（或先编译一次 `go/bin/pi-ext-install`）。默认目标目录为 `~/.pig/agent/extensions`，可通过 `--dest-dir <DIR>` 或 `PI_EXT_DEST_DIR` 指定其他目录：

```bash
# 列出全部 22 项注册扩展的类型与当前状态
GOWORK=off bash install.sh --list

# 只读巡检文件校验和、权限与未登记的多余文件
GOWORK=off bash install.sh --audit

# 预览同步操作，不修改任何磁盘文件
GOWORK=off bash install.sh --dry-run --all

# 将 TypeScript 扩展同步到独立暂存目录
GOWORK=off bash install.sh --dest-dir /tmp/pi-ext-staging --all

# 在已安装 Node.js 的机器上单独安装指定 TypeScript 扩展
GOWORK=off bash install.sh magpie-image
```

### 多环境共存保护

部署原生 Go 扩展时，将 `go/<模块>` 软链或复制到 `~/.pig/agent/extensions/<目标目录>` 即可供 PiG 直接加载；`install.sh` 仅对 `native` 条目做只读巡检，不会为其执行写入操作。

| 注册类型 | 数量 | `install.sh` 处理方式 |
| --- | --- | --- |
| `native` | 14 | 由 PiG 直接从 `<destDir>/<destName>/go.mod` 加载，`--list` 与 `--audit` 仅做只读巡检，不执行写入 |
| `hosted` | 4 | 从 `extensions/<name>/src/<name>.ts` 复制安装；检测到对应 `<destDir>/<destName>/go.mod` 时自动跳过 |
| `federated` | 2 | 未部署对应 `<destDir>/<destName>/go.mod` 时，自动调用上游仓库的 `integrations/pi/install.sh` |
| `external` | 2 | 外部维护条目（`herdr-agent-state`、`moshi-hooks`），仅在 `--audit` 时只读核查，绝不改写 |

- **原生 Go 扩展优先**：一旦检测到 `<destDir>/<destName>/go.mod`（`<destName>` 与对应 `.ts` 基名对齐，例如 `pi-cache-stats` 安装为 `cache-stats.ts` 并对应 `cache-stats/` 目录），`install.sh` 会自动跳过 `.ts` 文件复制并清理旧的 `.ts` 残留，避免重复触发钩子。
- **无 Node 机器防报错**：无 `node` 保护仅针对默认 `~/.pig/agent/extensions` 目录。当 `PATH` 中没有 `node` 时，`--all` 会自动跳过无 Go 替代版的 `.ts` 扩展，按名称单独安装则会报错退出；传入 `--dest-dir` 暂存到其他目录或设置 `PI_EXT_ALLOW_ZERO_NODE_TS=1` 不受此限制。
- **外部文件只读保护**：对 `herdr-agent-state.ts` 等外部工具维护的文件仅在 `--audit` 时做只读检查，绝不覆盖写入。

## 扩展模块一览

### PiG 原生 Go 扩展（14 个模块）

| 模块路径 | 解决的实际问题 |
| --- | --- |
| [`go/auto-continue`](go/auto-continue) | 多步任务执行中途如果助手意外停下，且当前没有报错或待发送的用户输入，自动发消息让任务续跑 |
| [`go/no-tables`](go/no-tables) | 把终端里容易换行错位的 Markdown 表格自动转成清晰的分项列表，并顺手修复破损的标题与代码块格式 |
| [`go/cache-stats`](go/cache-stats) | 在终端底部状态栏实时显示单轮与累计提示词缓存命中率，支持用 `/cache-stats` 排查提示词前缀变化 |
| [`go/tool-guard`](go/tool-guard) | 在子代理会话中自动屏蔽主代理专属工具（`jev_check`、`ask_user_question`），同时保留常规文件查找与命令行工具 |
| [`go/jev-gate`](go/jev-gate) | 注册 `magpie-jev` 分类器源与 `jev_check` 工具，请求经本地 Magpie 网关转发至云端 **Cloudflare Workers AI Clef**（请勿传入未脱敏密钥），用于子代理回传与发版前把关的 5 类事后审阅任务（契约核对、质量扫描、回执分拣、分歧判别与出处核验） |
| [`go/codegraph-go`](go/codegraph-go) | 按需启动本地 [`codegraph-go`](https://github.com/dorokuma/codegraph-go) 子进程，提供 `codegraph` 工具与 `/codegraph-start`、`/codegraph-stop`、`/codegraph-info` 命令 |
| [`go/pi-vcc`](go/pi-vcc) | 将超长历史对话压缩为带 `#N` 编号的精简摘要（`/pi-vcc`），并提供 `vcc_recall` 工具与 `/pi-vcc-recall` 命令随时找回早期对话细节 |
| [`go/pi-my-compact-ui`](go/pi-my-compact-ui) | 将连续的工具调用合并为紧凑视图，折叠冗长的思考过程，让终端界面更清爽 |
| [`go/rpiv-ask-user-question`](go/rpiv-ask-user-question) | 在终端弹出交互式多选题面板（`ask_user_question`），支持多选、Markdown 双栏预览、调用外部编辑器输入与 9 种语言 |
| [`go/pi-emphasis`](go/pi-emphasis) | 跟随终端当前配色主题，自动调整 Markdown 重点文字的高亮颜色 |
| [`go/pi-env`](go/pi-env) | 按项目 `.pi/settings.json`（不存在时回退读取 `.pig/settings.json`）与全局 `settings.json` 分层加载环境变量，支持 `$VAR` 变量展开与 `/env` 查看 |
| [`go/pi-tinyfish`](go/pi-tinyfish) | 基于 TinyFish 接口提供网页搜索与单次最多 10 个网址的批量正文抓取，自动标注截断行数与字节数 |
| [`go/deliver-report`](go/deliver-report) | 提供 `deliver_report` 工具，调用 `dispatch-report` CLI 将子代理报告（上限 1 MiB，超时 35 秒）回传并通知上层父终端 |
| [`go/tool-loop-guard`](go/tool-loop-guard) | 检测到重复的工具调用或反复换名运行的临时调试脚本时自动中止，不影响正常的分段读文件与修改后复查 |

### TypeScript 扩展与上游同步项

- **[`extensions/magpie-image`](extensions/magpie-image)**：将本地 Magpie 网关（默认 `POST http://127.0.0.1:3425/v1/images/generations`，支持 `MAGPIE_IMAGE_BASE_URL` 与 `MAGPIE_IMAGE_MODEL`）注册为独立的 `magpie-image` 图像生成源，不会覆盖原有的 `magpie` 对话模型配置。
- **Node 版 Pi 对应扩展与上游条目**：[`extensions/auto-continue`](extensions/auto-continue)、[`extensions/no-tables`](extensions/no-tables) 与 [`extensions/jev-gate`](extensions/jev-gate) 供依赖 Node.js 的 Pi 环境使用；`codegraph-go` 与 `pi-cache-stats` 在未部署原生 Go 目录时会自动调用各自上游仓库的安装脚本。
- **历史退役归档目录**：`go/herdsman`、`go/moshi-hooks`（勿与现役外部扩展 `moshi-hooks` 混淆）、`go/pi-context-pruning` 与 `extensions/exclude-tools-guard` 为历史退役归档目录，不计入 22 项现役注册表。

## 独立命令行工具

| 路径 | 可执行文件 | 用途说明 |
| --- | --- | --- |
| [`go/cmd/pi-ext-install`](go/cmd/pi-ext-install) | `pi-ext-install` | `bash install.sh` 调用的纯 Go 安装与状态检查程序 |
| [`go/jev-gate/cmd/jev-mcp`](go/jev-gate/cmd/jev-mcp) | `jev-mcp`（`jev-mcp-go`） | 独立 stdio MCP 服务端，向外部 MCP 客户端提供 `jev_check` 工具并自动拦截子代理越权自检 |
| [`go/verifier-expect-fail`](go/verifier-expect-fail) | `verifier-expect-fail` | 测试反向验证包装器，校验命令非零退出码、`--expect-re` 报错特征匹配以及 Go / Python / Rust 最低执行用例数 |

[`go/examples/hello`](go/examples/hello)（`Extension()`）为 PiG Extension SDK 示例扩展包而非独立 CLI 二进制；运行 `make -C go examples-smoke` 需本机已安装 PiG 并消耗一次模型请求。

在 PiG 之外的其他 MCP 客户端中接入 `jev-mcp-go`：

```json
{
  "mcpServers": {
    "jev-gate": {
      "command": "/path/to/pi-extensions/go/bin/jev-mcp-go"
    }
  }
}
```

## 开发与检查

单独编译命令行工具（两个纯标准库工具在未链接 PiG SDK 前可通过 `GOWORK=off` 直接编译）：

```bash
# 编译扩展安装管理 CLI（纯标准库）
GOWORK=off go -C go build -o bin/pi-ext-install ./cmd/pi-ext-install

# 编译期望失败测试验证工具（纯标准库）
GOWORK=off go -C go/verifier-expect-fail build -o ../bin/verifier-expect-fail .

# 首次编译前先链接本地 PiG SDK，再编译 Jev MCP 服务端
make -C go sdk-link
go -C go/jev-gate/cmd/jev-mcp build -o ../../../bin/jev-mcp-go .
```

原生 Go 扩展基于 `github.com/MichaelKinsy/PiG/extensions/sdk` 构建。执行 `make -C go sdk-link` 会将 `${PIG_HOME:-~/.pig}/state/pigsdk/sdk-*` 下最新的 SDK 链接到 `go/pigsdk`；`make -C go mod-guard` 则负责检查各模块未违规篡改 PiG 运行时的 SDK 路径。

在仓库根目录通过 [`Makefile`](Makefile) 运行完整的安装器测试与 Go 全模块检查：

```bash
make check
```
