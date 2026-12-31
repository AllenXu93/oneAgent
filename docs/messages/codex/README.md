# Codex CLI 驱动

[统一消息和驱动设计](../README.md)

## 现有链路

- 独立启动 `codex app-server`，通过标准输入输出的 JSON-RPC 执行 `thread/start` 或 `thread/resume`、`turn/start`，使用 `clientUserMessageId`，把图片参数转为 `localImage`。运行中追加指令走 `turn/steer`。 [发送实现](../../../engine/codex.go#L505) · [输入映射](../../../engine/codex.go#L626)
- 实时处理器已能按 thread、turn 和 item 处理 `item/agentMessage/delta`、`item/reasoning/summaryTextDelta`，使用同一 item 身份关联 `item/completed`。App Server 启动时的通知白名单当前漏掉这两类增量，真实进程的通知因此进不了处理器。 [处理器](../../../engine/codex.go#L242) · [通知白名单](../../../engine/codex.go#L438)
- 原生采集既读活跃与归档 JSONL，也读归档压缩日志。同一会话优先用明文副本，标题可从旁路数据库读取。现有解析覆盖 `response_item` 的文本、图片、工具，以及 `event_msg` 的部分状态和用量。 [发现与解析](../../../engine/codex_sessions.go#L28) · [记录解析](../../../engine/codex_sessions.go#L194)

## 驱动实现

1. 把两类 delta 注册到真实 App Server 的分发入口。先收到通知再收到 `turn/start` 回执时，沿用现有等待队列，在已确认的 thread 和 turn 下释放。增量以运行、turn、item 和内容块为范围，只有摘要进入可显示的思考内容。 [回执前通知](../../../engine/codex.go#L196)
2. `item/completed` 生成最终消息或工具记录，并指出要完成哪些流。`turn/completed` 更新轮次状态。渲染以最终 item 为准，断线重接仍可先展示活跃块快照。
3. 历史解析保留 rollout 中实际出现的原生字段，以及文件代际、记录位置、内容块位置。`response_item` 用于带图文的用户消息。若两个事件包装的是同一原生记录，只有在 ID 或已验证的同一轮次记录关系能够匹配时才归并。`clientUserMessageId` 可用来核对实时回执，是否能关联原生落盘仍由实际字段证明。
4. 管理态发送建立请求与 native thread、turn 和可用的 user item 的关系。只有采集侧见到可关联的记录才把正式消息与发送中的草稿合并。直接在原生 CLI 发出的同文消息按各自的源记录导入。当前可实时观察的范围取决于能访问的运行接口。

验收覆盖真实通知分发入口、回执先后颠倒、多 item 连续增量、一轮之内多条同文、最终消息到达后重放 delta，以及使用两个不同图片块的原生会话重导。 [原生样本](../../cli-message-import-research.md)

## 定时任务

驱动按 `automation_heartbeat_scheduled` 识别定时轮次，从 `automation_run` 或旧版 `automation_update` 读取该次执行的指令。任务名取自同一线程的本地配置，无法匹配时显示任务 ID。指令保留为任务信息，不计为手动提问或工具调用。应用更新中断任务后，紧接着的恢复轮次可以沿用任务 ID。

只解析定时轮次最终回复中的完整回执。单独的回执显示 `message`。报告末尾另起一行附带回执时，保留报告原文和链接，省略重复的通知摘要。`NOTIFY` 直接展示正文，`DONT_NOTIFY` 默认收起正文和执行过程，桌面端可点击检查记录展开。任务说明独立展开。普通聊天、未完成或无法识别的标记保留原文。旧版采集记录通过版本 8 按定时轮次标记重放。
