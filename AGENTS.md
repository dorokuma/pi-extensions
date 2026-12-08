# AGENTS.md — pi-extensions
档位：L1

- 唯一数据源：`federated/registry.json`；严禁直写 live 目录 `/root/.pig/agent/extensions/`、历史冻结目录 `/root/.pi/agent/extensions/` 与 `herdr-agent-state.ts`。
- 唯一门禁：`make check`（`install-check` + `go-check`）；分发同步走 `bash install.sh`。
- 禁止在本仓改 `federated` 宿主仓扩展与已退役组件（见 `go/Makefile`）。
- 发版红线：遵循 SemVer 发版；已发布 Tag 不可复用、移动或删除，禁止 force push。
- 禁在 `go.mod`/`go.work` replace PiG SDK（仅 `go.work` 的 `use ./pigsdk` 与 `jev-mcp` 的 `../../../pigsdk` 例外），防止劫持 staged SDK 注入通道。
