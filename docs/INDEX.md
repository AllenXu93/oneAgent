# oneAgent 文档索引

## 工程与模块

- [架构与模块规范](architecture.md) 涵盖[改动范围与收敛](architecture.md#改动范围与收敛)、分层、包职责、接口与类型归属、体积红线和测试规范
- [模块指引](modules/README.md)：[engine](modules/engine.md)、[session](modules/session.md)、
  [daemon](modules/daemon.md)、[store](modules/store.md)、[入口与能力包](modules/cli.md)、
  [桌面](modules/desktop.md)

## 会话架构设计

| 主题 | 文档 |
| --- | --- |
| Server、daemon 与 App | [会话架构与实时订阅](app-daemon-stream-design.md)、[daemon 原生会话采集](daemon-session-collection.md)、[桌面与手机的会话缓存及增量同步](app-session-cache.md) |
| 远程会话传输 | [文本压缩实验与两种加密方案](session-sync-codecs.md) |
| daemon 数据通路 | [daemon 事件驱动与变更通知](daemon-event-driven.md) |
| 桌面渲染与交互 | [桌面会话渲染与交互设计](desktop-conversation-rendering.md) |
| 工作区与关联会话 | [工作区、关联会话与运行上下文设计](workspace-and-linked-sessions.md) |
| 本机项目记忆 | [启用、跨会话召回与方案调研](project-memory.md) |
| 本地事项管理 | [启用与停用](usage.md#本地事项管理) · [找回历史事项](usage.md#找回历史事项) · [自动识别与存储设计](本地事项管理设计.md) |
| CLI 驱动与消息 | [统一消息和驱动设计](messages/README.md)、[Codex](messages/codex/README.md)、[Claude Code](messages/claude/README.md)、[Pi](messages/pi/README.md)、[agy](messages/agy/README.md)、[Grok](messages/grok/README.md) |
| 完成提醒 | [桌面和手机提醒样式与事件契约](turn-completion-notifications.md) |
| 会话终端 | [桌面、手机与 CLI 跨机接管会话](session-terminal.md) |
| 会话交互 | [Codex 审批和补充信息](session-agent-actions.md) |
| 会话结果 | [本轮图片、按文件查看改动与只读产物](session-results.md) |
| 外部调研 | [原生历史和图片导入](cli-message-import-research.md)、[Agents Anywhere 与 T3 Code 的实现参考](reference-projects-research.md)、[产品功能对照](product-capability-research.md) |

## 现有产品与协议

- [助理运行时与桌面、手机接口](assistant-runtime.md)

- [总体设计](design.md)、[客户端](client.md)、[移动端 App](mobile-app-design.md)、[移动端 Gateway](mobile-gateway.md)
- [协议](protocol.md)、[驱动与同步现状](driver-and-sync.md)、[SDK](sdk.md)、[UHP 对齐](uhp-alignment.md)
- [CLI 设计](cli-redesign.md)、[使用指南](usage.md)、[工作区交接](工作区交接指南.md)
- [性能与功耗](performance.md)

会话架构设计描述目标行为。现有产品与协议文档用于核对当前实现，等到相应功能交付时再更新协议和使用说明。

- [定时任务、GitHub 审阅和访客分享](automation-and-sharing.md)
