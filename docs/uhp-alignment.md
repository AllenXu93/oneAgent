# 与 UHP 的一致性

比较对象：

- 我们：[protocol.md](protocol.md)（OAP v1，目标规范）
- 对方：[UHP 2026-10-19](https://github.com/HarnessRouter/harnessrouter/tree/main/protocol/versions/2026-10-19)

方针：**共享语义完全对齐 UHP，oneAgent 自己的特性和多机能力作为显式扩展保留。** 不是 UHP 子集，是“UHP 兼容的超集”：去掉扩展就是 UHP 语义，保留扩展仍然能映射回 UHP。

日期：2026-11-05。

## 1. 资源一致性

| UHP | 我们 | 一致性 | 说明 |
|---|---|---|---|
| `Session` | `Session` | 一致 | 字段用 `x-oa-` 前缀扩展 |
| `Response`（一轮） | `Turn` | 一致 | 前缀 `turn_` vs `resp_`；`previous_turn_id` ↔ `previous_response_id` |
| `Harness` | `harness_id`（= engine） | 一致 | 固定 4 个内建驱动；UHP 可配置 30+，这是实现差异 |
| `Environment` | `x-oa-machine` + `x-oa-cwd` | 扩展 | 我们不建模可复用的环境资源 |
| `message`（user/assistant） | `user` / `assistant` | 一致 | 同一件事，编码不同 |
| `reasoning` | `thinking` | 一致 | UHP 是摘要，我们也是 |
| `function_call` / `function_call_output` | `tool_use` / `tool_result` | 一致 | 按 `call_id` 配对；合并是投影 |
| `input_request` | `input_request` | 一致 | 待实现 |
| `input_history` / `imported` 轮次 | `CreateSession.import_history` / `imported` 事件 / `imported_from` | 一致 | 已实现（`new --from`） |
| — | `notice` / `error` | 扩展 | 客户端忽略未知类型即可 |
| `usage` | `usage` | 一致 | 待实现 |
| `files` / artifacts | `x-oa-images`；产物在 cwd | 扩展 | 不建模文件资源 |
| `Share` / `Memories` / `Plugins` | 无 | 不适用 | 产品层 |

## 2. 操作一致性

| UHP | 我们 | 一致性 | 说明 |
|---|---|---|---|
| `POST /v1/responses`（新建，含 `input_history`） | `CreateSession`（含 `Import`） | 一致 | 上限 200 条 / 32 KiB，超限不导入、不拒绝 |
| `POST /v1/responses` + `previous_response_id` | `ContinueSession` + `previous_turn_id` | 一致 | 另外保留 session 级续聊（不给 `previous_turn_id`） |
| `GET /v1/responses/{id}` | `GetTurn` / `ListTurns` | 一致 | 待实现 |
| `GET /v1/sessions/{id}/turns` | `ListTurns` | 一致 | |
| `GET /v1/sessions`（cursor） | `List`（`after` 游标） | 一致 | 待实现 |
| `POST …/cancel` | `CancelTurn` / `CancelSession` | 一致 | 取消后 session 仍可继续 |
| `DELETE /v1/sessions/{id}` | `Delete` | 一致 | 待实现 |
| `Idempotency-Key` | `idempotency_key` | 一致 | 待实现 |
| `UHP-Version` | `version`（持久化 + 命令） | 一致 | 无 HTTP 时不需要请求头 |
| SSE 流 | `Watch` = `Read` 轮询 | 语义一致 | 推送是可选优化 |
| `max_step` / `timeout_seconds` | 同名字段 | 一致 | 待实现 |
| 无 | 多机：`machine` 参数、`Command` 队列、`--remote` 查询 | 扩展 | UHP 没有对等物 |
| 无 | 采集：发现并导入本机 CLI 已有会话 | 扩展 | UHP 不读外部会话历史 |

## 3. 不变量一致性

| 不变量 | UHP | 我们 | 状态 |
|---|---|---|---|
| 终态不可迁移 | 要求 | 一致 | `stop` 对终态是 no-op |
| 取消保留已有输出 | 要求 | 一致 | |
| 取消已终态任务 = 成功无变化 | 要求 | 一致 | |
| 取消后 session 可继续 | 要求 | 有意不同 | `cancelled` 后不能 `send`，续聊用 `new --resume` |
| 恰好一个终态 | 要求 | 一致 | |
| 事件有序、游标续读 | `sequence_number` | `(turn, seq)` + 不透明游标 | 一致（编码不同） |
| 未知字段/类型忽略 | 要求 | 一致 | `--raw` 原样透出 |
| 流是优化，存储是真相 | 要求 | 一致 | |
| 空闲心跳 | ≥30s | 待实现 | |
| 同 session 单轮并发 | `409 session_busy` | 不变量一致；冲突时 steer/queue | **扩展**：不报错而是接受并排期 |
| 请求失败 ≠ 任务失败 | 要求 | 一致 | 退出码反映任务结果 |

## 4. 保留的扩展（不是差异，是多出来的）

这些不改变 UHP 语义，只是 UHP 没有：

1. **多机**：`machine`、`store.Command` 队列、`--remote`、daemon 心跳、离线判定。
2. **采集**：导入 CLI 自己目录里的历史会话，用 `Ref` 寻址；状态是推断，不是状态机。
3. **Session 级续聊**：不给 `previous_turn_id` 时从尾部继续。UHP 只能通过 response 链。
4. **steer / queue**：轮次进行中的输入加入当前轮或排队，而不是一律 `session_busy`。
5. **本地执行环境**：用户自己的 cwd、凭据、dotfiles；不是沙箱。
6. **订阅 CLI**：复用已登录的 Claude/Codex，不需要 provider API key。
7. **notice / error 事件**：系统消息与轮次失败的一等表示。

## 5. 代码差距与顺序

| 顺序 | 改动 | 涉及 | 验收 |
|---|---|---|---|
| 1 | `Turn` 资源：`turn_id` 进事件、`metadata.json`、`Page`；`ListTurns`；按轮读 | `engine/engine.go`、`session/worker.go`、`session/manager.go`、`store/store.go` | 两轮有两个 ID；`read --turn` 只回该轮；跨机器同样 |
| 2 | ~~状态词表~~ 已完成：`in_progress` / `completed` / `failed` / `incomplete` / `cancelled`，`stop` 对终态 no-op，丢弃排队写 `notice`；取消后仍不可 `send`（有意保留） | | 旧数据归一后可读；`stop` 不改终态 |
| 3 | 错误信封与码表 | `session/errors.go`、`app/cli/cli.go`、`daemon/commands.go` | `--json` 有 `type/code/message`；文本不变 |
| 4 | ~~`version`~~ 已完成：`metadata.json`、`Command` | | 高版本明确拒绝 |
| 5 | `idempotency_key`：`CreateSession` / `ContinueSession` / `Command` | `session/manager.go`、`daemon`、`cli` | 重试两次只执行一次 |
| 6 | `Delete` | `session`、`cli` | 删除后 404 语义 |
| 7 | `input_request` / `input_response` | `engine` 驱动、`session` | 等回答时 `incomplete`，回答后可续 |
| ✓ | 导入历史（`input_history`）：`new --from`，`imported` 事件、`imported_from`、上限退化 | `session/import.go`、`app/cli/session.go` | 已实现 |
| 8 | 心跳、`List` 游标、`usage`、预算 | 投影 / 协议字段 | |

## 6. 验收

- 一个只实现 UHP 语义的客户端（去掉 `x-oa-` 字段）读我们的数据，得到正确的 Session/Turn/Event；
- 我们的多机与采集功能不改变上述语义，只增加资源与操作；
- 旧版本数据（`done`、`working`、`idle`）能被新版本读成 `completed` / `in_progress`；
- 新版本启动后，`stop` 到终态不再改状态，取消后的 session 可以继续。
