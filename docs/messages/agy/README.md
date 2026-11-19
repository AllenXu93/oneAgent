# agy 驱动

[统一消息和驱动设计](../README.md)

## 现有链路

- 当前驱动通过 `agy --print ... --output-format stream-json` 启动。`step_update` 中的 `agent_response` 提供 `text_delta`。驱动累积到助手文本块，在切换到工具或到达 `result` 时收口。有流文本时跳过重复的 `result.response`。 [进程启动](../../../engine/agy.go#L73) · [流量解析](../../../engine/agy.go#L277)
- 原生采集找各会话 brain 下的 `.system_generated/logs/transcript.jsonl`，结合 `conversation_summaries.db` 和 workspace 索引补充标题及工作目录。当前驱动未声明图片发送能力，原生 CLI 图片落盘方式也未验证。 [文件发现](../../../engine/agy_sessions.go#L17) · [记录解析](../../../engine/agy_sessions.go#L162)

## 驱动实现

1. 实时块以运行或可验证的原生轮次、conversation、step 和块位置标识，避免不同轮次重用 step 编号。工具以轮次内的 step 或明确的工具 ID 关联。以既有流事件累积，并核对最终返回的完整文本。能够确认重复的完整快照时可以覆盖草稿。重复的 token 字符串仍可能是正常增量。
2. `result` 报告该轮结束。已完成的最后文本块与原生 transcript 分别保存来源。利用原生可证的身份或轮内位置关联，关联不充分时继续以已落盘历史作为正式记录，此时实时文本仅为草稿。数据库和索引文件变化只更新元数据。 [采集监听](../../daemon-session-collection.md)
3. 保持当前 `stream-json` 路径。Agents Anywhere 和 T3 Code 的 ACP 实现可用于能力验证，接入前先确认续跑、可用会话标识、实时序号和文件对应关系。图片等明确能力按实际版本探测。若原生消息只有占位或路径，图片状态按原始证据填入。

验收覆盖一个回复被工具切开的场景、只有最终 `result.response`、结果重复当前草稿、不同 turn 复用 step 编号，以及重连后按 transcript 收口。原生图片与 ACP 的跨链路映射需补实测。 [原生样本与参考](../../cli-message-import-research.md)
