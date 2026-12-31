# Claude Code 驱动

[统一消息和驱动设计](../README.md)

## 现有链路

- `claude --print --output-format stream-json`，请求增量时加 `--include-partial-messages`。长连接输入加 `--input-format stream-json --replay-user-messages`，通过标准输入发送消息。现行 oneAgent 图片参数转为路径并由提示词引导 `Read` 工具读取。关闭工具时拒收这类图片输入。 [启动与图片](../../../engine/claude.go#L319) · [双向流](../../../engine/claude_stream.go#L98)
- 驱动解析 `stream_event` 的 `message_start`、内容块与 delta，再以完整消息收口。原生文件解析保存 transcript 的行 UUID，识别工具 ID，并过滤不属于主时间线的 sidechain 记录。 [运行解析](../../../engine/claude.go#L417) · [历史解析](../../../engine/claude_sessions.go#L48)

## 运行中插话

Claude Code 将已送达的插话保存为 `attachment.queued_command`。驱动读取 `commandMode=prompt` 的原始 `prompt`，排除非用户来源、内部消息和任务通知。队列进出记录与 `rendered` 中的系统提醒不会生成额外消息。旧记录缺少来源标记时仍按 `commandMode` 识别。

统一事件使用 `type=user` 和 `kind=steer`，以文件顺序归入当前轮次。轮次摘要通过可选的 `steers` 保留追加的用户消息及其与最后一条回复的相对位置。升级时采集器检查已读部分，只对含有这类插话的历史文件重新采集。

## 驱动实现

1. 按运行、原生消息 ID、内容块索引建流。文本和可展示的思考分块推进。工具参数片段在驱动内缓冲，完整工具调用按 `tool_use.id` 写入，结果根据 `tool_use_id` 关联。走 stdin 的回显用于发送回执或对账，保留实际内容和可用的原生 ID。
2. 保留运行流中的消息 ID 和文件行 UUID 两个字段。它们可能表示不同层级的对象。文件存在可验证的关联字段时才记别名，副本和 sidechain 按原生语义判断。多个消息／工具分块来自同一文件行时，分别保留块位置。
3. 读取原生用户内容数组里的 `image` 和文本，按实际位置写统一 `parts`。有 Base64 字节即可解析并准备附件；现行 `Read` 路径只视为对本地文件的引用。结构化发送优先验证目标版本的 stdin 图片块能力，再按验证结果启用；旧版本可保留当前工具读取策略。

验收覆盖多条 `content_block_delta`、工具调用和结果重复出现、输出完整块与文件记录顺序变化、运行消息 ID 与文件 UUID 不同、续跑以及两张原生 Base64 图片。已有样本验证原生文件写入；当时模型请求鉴权失败，完整附件回复仍待端到端验证。 [原生样本](../../cli-message-import-research.md)
