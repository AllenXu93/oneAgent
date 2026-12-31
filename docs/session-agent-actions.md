# 会话内审批和补充信息

桌面新建对话时勾选「审批与问答」。选项随这个托管会话保存，之后的消息沿用同一设置。未勾选时保留原有运行策略，包括执行机已有的 `[codex].interactive = true` 设置。启用后，哪些操作需要确认仍由 CLI 和它的权限规则决定。

当智能体要求确认或补充信息时，桌面和手机在输入区上方显示卡片。查看命令、目录和请求原因后再决定。问题可以包含选项说明、单选、多选或文本框。填写全部问题后点「提交回答」。在一个设备上处理完后，其他设备通过会话事件同步结果。失败时保留原卡片和输入，方便重试。

| 驱动 | 原生交互 | 可用操作 |
| --- | --- | --- |
| [Codex](https://learn.chatgpt.com/docs/app-server) | App Server v2 的命令、文件、网络、额外权限和 `item/tool/requestUserInput` | 按请求允许一次、拒绝或停止本轮。单独的权限请求只允许授予本轮所请求的权限。一次最多回答三个问题，允许补充时可输入文字 |
| [Claude Code](https://code.claude.com/docs/en/agent-sdk/user-input) | stream-json 的 `can_use_tool` 和 `AskUserQuestion` | 允许一次或拒绝工具调用。一次最多四个问题，支持单选、多选、其他回答和跳过 |
| Pi | RPC 扩展的 `confirm`、`select`、`input`、`editor` | 确认、选择、输入或编辑预填文本。扩展可指定超时，输入类对话框可跳过 |
| [Grok 与 Antigravity](https://agentclientprotocol.com/protocol/v1/tool-calls) | ACP 的 `session/request_permission` | 仅映射原生的一次性选项。没有一次性拒绝选项时返回取消。缺少 ACP 支持时终止交互式启动，避免退回免审批执行 |

只有持有当前轮次的 oneAgent worker 能提交决定。导入历史、只读采集、外部 CLI 持有的会话和普通聊天文字都不会生成可执行按钮。长期授权和标记为敏感的提问不通过卡片处理。普通回答通过控制命令传输，原生 CLI 也可能在自己的工具结果里保存回答，请勿输入密码或令牌。

Codex 桌面版把异步问答结果记成一条用户消息。oneAgent 桌面版按原顺序引用每个问题并显示对应回答。历史记录和实时消息共用驱动解码，原始会话保持不变。只有完整、独立的 `<send_user_message_question_reply>` 消息会被展开，正文中引用的示例和未收全的消息保留原文。已回答的问题不会再次弹出待处理卡片。

## 传输与兼容

- 桌面通过本机 daemon 的 `POST /fleet/new/interactive` 启动交互会话，跨机器时经 Gateway 的 `POST /v1/sessions/interactive` 发送第 16 版运行命令。客户端、网关和执行机都需要支持相应入口。旧版会拒绝新版交互启动请求。既有会话无需迁移。
- 驱动只把公开展示字段、oneAgent 请求 ID 和轮次写进 `agent_action` 事件。原始请求 ID 和回填规则留在驱动内。回答带会话、轮次和请求 ID，经过权限校验后映射回原生控制通道，不额外发送聊天消息。
- `answers` 按问题 ID 携带单选或文字。多选使用 `choices` 中的标签数组，同一问题在 `answers` 中保留补充文字或空字符串。每题合计最多 4096 字节。
- Codex 等待 `serverRequest/resolved`。其他驱动在控制响应写入成功、请求取消或超时时结束卡片，轮次私有目录中只保存已处理请求的标记。过期、重复、越权和选项不匹配的回复不执行。
