# Vicar-QQ 工作规则

- 在 SP 工作区先读 `Vicar/AGENTS.md` 的适配器规则。独立检出时从 [README](README.md)、`go.mod` 和 [示例配置](config/vicar.example.json)确认依赖、构建与契约入口。
- QQ 的网关、群消息、面板和 Portal Chat 按钮回调位于 `qq/`。修改事件订阅和回复时，检查识别与恢复、群引用回复、主动发送和按钮回调中受影响的路径。
- 用 `go test -race ./...` 验证，按 README 构建 `./cmd/vicar-qq`。QQ 通过 Vicar 生产脚本发布，核对其上游版本和配置后按工作区发布规则执行。
