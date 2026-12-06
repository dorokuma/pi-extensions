# AGENTS.md — pi-extensions

- 唯一数据源：`federated/registry.json`；严禁写 `/root/.pi/agent/extensions/` 与 `herdr-agent-state.ts`。
- 唯一门禁：`make check`（`install-check` + `go-check`）；分发同步走 `bash install.sh`。
- 禁止在本仓改 `federated` 宿主仓扩展与已退役组件（见 `go/Makefile`）。
