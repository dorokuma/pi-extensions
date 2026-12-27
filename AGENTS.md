# AGENTS.md — pi-extensions
档位：L1

- 唯一数据源：`federated/registry.json`；严禁直写 live 目录 `/root/.pig/agent/extensions/`、历史冻结目录 `/root/.pi/agent/extensions/` 与 `herdr-agent-state.ts`。
- 唯一门禁：`make check`（`install-check` + `go-check`）；分发同步走 `bash install.sh`。
- 禁止在本仓改 `federated` 宿主仓扩展与已退役组件（见 `go/Makefile`）。
- 发版红线：遵循 SemVer 发版；已发布 Tag 不可复用、移动或删除，禁止 force push。
- 禁在 `go.mod`/`go.work` replace PiG SDK（仅 `go.work` 的 `use ./pigsdk` 与 `jev-mcp` 的 `../../../pigsdk` 例外），防止劫持 staged SDK 注入通道。

## 前缀隔离与大窗压缩红线

- `go/tool-guard` 的 `CleanPromptOptions`（剥离父级 `appendSystemPrompt`/`addendum`）与 `EnforceToolExclusions`（工具集裁剪）、`go/pi-emphasis` 的前缀隔离行为冻结，严禁改为段尾 `<system-reminder>`。会话动态提醒只准在 `EventContext` 对消息尾部浅拷贝追加，严禁每轮变动 `system`/`developer`/`instructions`/`tools`。
- `go/pi-vcc/beforecompact.go` 对 `>160k` 窗口保持 `MaxSmartTailTokens=25000`、`OversizedTailFactor=2.5`（保留尾 `>62500` tokens 才裁回约 `25000`）。扩展软顶有效阈值与宿主 `compaction.modelOverrides` 必须严格高于「不可压缩系统+工具前缀 + 保留尾 + 摘要余量（12000）」；严禁在 `~/.pig/agent/settings.json` 设置面向大窗的单一全局大 `compaction.reserveTokens`。

## 历史退役留痕

- `auto-continue`（TS 与 Go 版：`extensions/auto-continue`、`go/auto-continue`）已于 2026-12-27 归档停用，从现行源码、注册表与 Go 工作区剔除；无已发布 Git Tag。
- 归档：`/root/backups/auto-continue-archived-20261227.tar.zst`；压缩包 SHA-256：`7d1db68425559565354d26de12a8634bcc11712773ace4dcb051d058b8e44771`；活体逐文件对照：`/root/backups/auto-continue-archived-20261227.sha256`。
- 归档覆盖 17 份源码/测试文件、2 份 ignored 专有笔记、2 份 live 文件及原注册表两条目（基线 `cee0f8ed72c1a27572bae94637a930a8cc13f117`）；已独立解包逐文件核对活体 SHA-256。本阶段保留宿主机 live 文件、jiti 缓存、ignored 笔记原件与已加载进程，待 verifier 独立复核通过 C 档删除门禁后再由收口阶段清理。
