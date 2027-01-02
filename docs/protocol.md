# oneAgent 内部协议（OAP v1）

状态：目标规范。**语义与 [UHP 2026-10-19](https://github.com/HarnessRouter/harnessrouter/tree/main/protocol/versions/2026-10-19) 完全对齐**；oneAgent 的扩展都显式标 `x-oa-` / `oa_` 前缀。实现进度见 §11。

日期：2026-11-05。CLI 只是本协议的一种投影（§9）。与 UHP 的逐项一致性见 [uhp-alignment.md](uhp-alignment.md)。

## 0. 范围

协议定义**资源、操作、不变量**，不定义传输。当前实现有两条传输：

- 本机：进程内调用 + session 目录（`metadata.json`、`events.jsonl`、worker socket）；
- 跨机器：共享库（`store.Sink` / `store.CommandSource`）。

将来若加 HTTP，应当是本文的另一种编码，不改语义。CLI、JSON 输出、`follow` 的渲染都是投影。

### 本机桌面会话读取

桌面调用本机 daemon 的 `POST /conversation/read` 时，`view=summary` 可选传 `include_replies=true`。开启后，`turns[].blocks` 按原顺序返回完整输入、插话、回复、通知和执行分组。工具日志与思考内容只在请求 `view=turn` 时返回。每页最多 20 轮，从新到旧按序列化行大小合计 512 KiB 装页，超大单轮独占一页。下一次请求用最早返回轮次的 `previous_cursor` 继续上翻。省略该选项时沿用紧凑摘要。

旧版摘要的 `reply_truncated=true` 表示回复只是预览。客户端可用同一会话的 `view=turn` 和 `turn_key` 补读全文。

## 1. 资源

### 1.1 Machine（扩展）

| 字段 | 语义 |
|---|---|
| `machine` | 机器名，`Ref` 的一部分 |
| `clis[]` | `{cli, name, installed, path, version, capabilities, error}` |
| `clis[].capabilities` | 这个 CLI 的驱动能力：steer、fork、能否从某条消息分叉（`fork_at`）、系统提示词、无工具、图片、effort 列表、能否换模型、能否压缩 |
| `clis[].capabilities.prompt_suggestions` | 可选布尔值。驱动支持在当前轮结束后提供一条临时草稿，取决于本机 CLI 版本。ACP 在用户开启后声明 `clientCapabilities.session.promptSuggestions`，仅读取当前会话的纯文本 `prompt_suggestions_update` |
| `clis[].capabilities.native_file_order` | 可选布尔值。为 `true` 时，按原生会话文件顺序合并原生事件。省略时默认为 `false`（`omitempty`） |
| `clis[].capabilities.native_tool_call_id_missing` | 可选布尔值。为 `true` 时，原生工具事件缺少调用 ID，合并时按工具签名或输出关联。省略时默认为 `false`（`omitempty`） |
| `clis[].error` | 这个 CLI 采集失败的原因；其他 CLI 照常上报 |
| `models{}` | 每个 engine 的 `Catalog`：`{models, default, source}`；模型的 `reasoning` 是 `supported` / `unsupported` / `unknown`，`unknown` 时使用方退回 `capabilities.efforts` |
| `skills{}` | 每个 engine 的技能，`{name, description, body, path}`；只在请求技能时上报 |
| `updated_at` | 最近心跳；超过 1 分钟算离线 |

### 1.2 Session

与 UHP Session 对齐。

| 字段 | 语义 |
|---|---|
| `id` | 托管 ID（24 hex）；采集 session 用 `x-oa-ref = machine:engine:native_id` |
| `object` | 固定 `"session"` |
| `harness_id` | 驱动 ID：`claude` / `codex` / `pi` / `agy`（创建后不可变） |
| `title` | 标题；`x-oa-name` 是显式名字 |
| `status` | §3.1，UHP 词表 |
| `created_at` / `updated_at` | |
| `x-oa-machine` / `x-oa-cwd` | 执行环境 |
| `x-oa-model` / `x-oa-effort` | 请求值，逐轮可变 |
| `x-oa-model-used` / `x-oa-effort-used` | 实际生效值（CLI 报告） |
| `x-oa-native-id` | CLI 原生会话 ID |
| `x-oa-resumed-from` | 从哪个 native session 续出 |
| `x-oa-forked-from` | 从哪个 native session 分叉（原会话不受影响） |
| `x-oa-fork-at` | 分叉从哪条原生消息开始；缺省表示分到原会话末尾 |
| `x-oa-origin` | `managed` / collected |
| `x-oa-error` | 失败原因（仅 `failed`） |
| `x-oa-next-cursor` | 最近一次读取的续读位置（列表用） |
| `x-oa-archived` | 已归档：默认列表不含它，`session list --archived` 才显示；内容保留 |

### 1.3 Turn（UHP Response）

一轮任务，可被引用、可回读。**这是与 UHP 对齐的核心资源，当前实现缺失。**

| 字段 | 语义 |
|---|---|
| `id` | `turn_…`（UHP 叫 `resp_…`；前缀不同，语义相同） |
| `object` | `"turn"` |
| `session_id` | 所属 session |
| `index` | 第几轮，从 1 开始 |
| `status` | §3.2 |
| `input` | 本轮输入（文本、图片、文件引用） |
| `previous_turn_id` | 上一轮，等价于 UHP 的 `previous_response_id` |
| `model` / `effort` | 本轮实际使用 |
| `usage` | token 用量；CLI 不报告时为 `null`，不得伪造 0 |
| `error` | 仅 `failed` |
| `incomplete_details.reason` | 仅 `incomplete`：`input_required` / `timeout` / `max_steps` / `interrupted` |
| `created_at` / `completed_at` | `completed_at` 在运行中或未知时为 `null` |

事件从属于 Turn，带 `turn_id`。Turn 的全量状态可由 transcript 推导；`metadata.json` 只保存最近 N 轮的摘要（`x-oa-turns`），transcript 是真相。

### 1.4 Event（UHP output item）

| UHP item | 我们 | 字段 |
|---|---|---|
| `message`（role=user） | `user` | `text` |
| `message`（role=assistant） | `assistant` | `text` |
| `reasoning`（summary） | `thinking` | `text` |
| `function_call` | `tool_use` | `tool`、`call_id`、`input` |
| `function_call_output` | `tool_result` | `call_id`、`output`、`output_bytes`、`is_error` |
| `input_request` | `input_request`（新增） | `request_id`、`kind`、`prompt`、`options`、`expires_at` |
| — | `notice`（扩展） | `text` |
| — | `error`（扩展） | `text`（失败的轮次）、`error_kind`（`busy` 等可动作分类，见 `engine.ErrorKindOf`） |
| — | `usage`（扩展） | `usage`（一次模型调用的 token 计数） |

`usage` 字段（`type=usage` 事件的负载，或挂在 `assistant` 事件上）：`model`（本次调用的模型，可与 session 的不同）、`input`（未命中缓存的输入）、`output`、`cache_read`、`cache_write`（其他 CLI 叫 cache creation），单位 token，缺省 0。Claude 的 assistant 消息自带计数，挂在该消息的第一个事件上；Codex 的计数在 `token_count` 行里，单独成事件。没有计数的引擎（agy 的 transcript）不产生 `usage`。

统一字段：`ts`、`turn`（序号）、`turn_id`、`seq`（本轮内解析序号）、`type`、`imported`。

- `tool_use` / `tool_result` 在协议层是两条独立事件，按 `call_id` 关联；合并为一条 `tool` 是投影（`session.Project`）。
- 存储前按 `engine.Trim` 裁剪；`output_bytes` 记录裁剪前大小，`output_bytes > len(output)` 表示不完整。**裁剪是协议行为。**
- 客户端必须忽略不认识的 `type` 和字段（UHP 同样要求）。
- 导入的历史消息带 `imported: true`、`turn: 0`，排在第 1 轮之前，不跑模型。

### 1.5 Page

| 字段 | 语义 |
|---|---|
| `session` | session ID 或 `Ref` |
| `status` | 读取时刻的 session 状态 |
| `turn_id` | 最近一轮的 ID |
| `events[]` | 本页事件 |
| `next_cursor` | 不透明续读值 |
| `pending[]` | 本页尚未等到结果的 `tool_use`，传回下一次读以跨页配对 |

游标不承诺是字节偏移、不承诺跨版本稳定（当前实现是 `events.jsonl` 的偏移，会校验越界）。

### 1.6 Command（跨机器，扩展）

机器可在已鉴权的 `/v1/ingest/stream` 上用 `commands=1` 订阅本机的 `{"op":"commands_ready"}`。通知只表示队列可能有新命令，可以合并或丢失。daemon 仍通过原有的领取、执行和回传流程处理命令，定时轮询继续生效。

| 字段 | 语义 |
|---|---|
| `kind` | `run` / `send` / `compact` / `stop` / `browse_dirs` |
| `path`、`after` | 命令版本 15 的 `browse_dirs` 按目录和上一页末项读取一层目录，见[范围与分页约定](mobile-gateway.md#远端目录浏览) |
| `version` | 命令格式版本 |
| `idempotency_key` | 重试去重 |
| `engine` `cwd` `model` `effort` `resume` `fork` `fork_at` `force` `name` `prompt` `id` `text` | 按 kind 取用；`fork` 自命令版本 2 起生效，`fork_at` 自版本 4 起生效 |
| `task_context` | 可选字符串。网关为已有会话的远程发送或续聊下发的任务组上下文。daemon 将其用于该轮 `RuntimeContext` |

不含二进制路径和自由参数：能写库不等于能执行任意程序。

## 2. 操作

操作属于协议，名字属于 CLI。

| 操作 | 输入 | 输出 | 不变量 |
|---|---|---|---|
| `CreateSession` | harness_id, cwd, input, model?, effort?, name?, resume?, input_history?, idempotency_key? | Session | 立即返回；第 1 轮在后台执行 |
| `ContinueSession` | session_id, input, model?, effort?, previous_turn_id?, idempotency_key? | Turn + receipt（`started` / `steered` / `queued`） | 同 session 同时最多一轮 |
| `Read` | session_id, after?, limit?, turn_id?, view?, raw? | Page | `pending` 可跨页传递 |
| `Get` | session_id | Session + 最近 Turn | |
| `ListTurns` | session_id, limit?, after? | Turn[] | 按 `index` 升序 |
| `List` | filter, limit, after? | Session[] + next_cursor | `updated_at` 倒序 |
| `Search`（扩展） | query, filter?, limit? | Session[] | 不区分大小写的子串；标题、消息正文、工具输出 |
| `Set` | session_id, model?, effort? | Session | 只影响之后的轮次 |
| `Compact` | session_id | receipt | 排在当前轮之后 |
| `CancelTurn` | turn_id | Turn | 终态；保留输出；session 仍可继续 |
| `CancelSession` | session_id | Session | 取消在跑的那一轮；等同于 `CancelTurn` |
| `Delete` | session_id | — | 先取消，再删 transcript/workspace；之后 `Get` 报 not found |
| `Watch` | session_id, after | 事件流 | 语义是 `Read` 轮询；推送是可选优化 |

- `ContinueSession` 对应 UHP 的 `POST /responses` + `previous_response_id`：给了 `previous_turn_id` 就是从该轮之后继续（当前只能是最新一轮）；没给就是从 session 尾部继续。
- 远端与本地是同一套操作，`machine` 是编码参数而非语义差别：写操作进命令队列，读操作直接查共享库。
- `Search` 是扩展：UHP 的 `List` 只能按元数据过滤，不搜内容。实现了 `store.Searcher` 的后端在库里匹配；其他 `Reader` 退化为逐条读事件，结果一致但更慢。
- `Watch` 不是独立语义：`follow` / `wait` 是 `Read` + 退避的客户端组合。

### 本机侧聊

桌面端通过本机 daemon 的 `POST /fleet/btw/turn` 发送 `key`（主会话）、`question` 和可选的 `branch_id`。首次省略分支 ID，从主会话原生历史末尾分叉。成功返回 `branch_id`（本机托管会话 ID）和本轮 `answer`。续聊时校验引擎、原生父子关系、侧聊标签及可用状态，只在该分支提交新轮次。取消仅针对本次请求的轮次。

可选 `stream: true` 请求 NDJSON 流。每个 `event` 帧仅传本轮助手正文的类型、文字、流 ID 和草稿快照标识。增量按流 ID 合并，快照和已完成文本替换对应草稿。最后一个无 `event` 的帧包含 `branch_id` 和 `answer` 或 `error`。未收到结尾帧就断开时不自动重试。不传 `stream` 仍返回单个 JSON 结果。

旧的 `POST /fleet/btw` 仍提供单次提问。只有新路由缺失时，桌面端才改用本机 worker 执行相同操作。超时不自动重发。此接口不经过网关。

## 3. 状态

### 3.1 Session

UHP 词表，**终态不可再迁移**：

```
in_progress ──► completed
            ├──► failed
            ├──► incomplete（input_required / timeout / max_steps / interrupted）
            └──► cancelled
```

- `in_progress`：已接受、正在跑。内部实现把“worker 还没接手”记在 `phase: starting`，协议层仍是 `in_progress`。
- `incomplete`：没跑完但可以继续；`waiting`（等回答）和采集推断的 `interrupted` 都归到这里，由 `incomplete_details.reason` 区分。
- `cancelled`：被取消。**session 仍可继续**（UHP 要求）；续聊创建新的一轮。
- 采集 session 的状态是从文件推断的标签（`store.CollectedStatus`），**不是状态机**，必须标成 inference。

### 3.2 Turn

| 状态 | 终止 | 含义 |
|---|---|---|
| `in_progress` | 否 | 已接受、正在跑 |
| `completed` | 是 | 正常完成 |
| `failed` | 是 | 失败，`error` 说明 |
| `incomplete` | 是 | 预算、超时、等输入或被重启打断；`incomplete_details.reason` 说明 |
| `cancelled` | 是 | 客户端取消；已有输出保留 |

`status` 字段权威，不看事件名。

## 4. 事件流语义

- transcript **append-only**，不重写。
- 每轮内 `seq` 单调；跨轮靠 `turn` / `turn_id`。
- 一次 `Read` 不保证拿到完整一轮；跨页工具配对必须传 `pending`。
- 游标不透明，客户端原样回传；不消费末尾不完整的半行。
- 断开读取不影响执行；重连用游标续读。
- 空闲时至少每 30 秒一个心跳（投影层输出 `: keep-alive` 等空事件），服务端不得缓冲。
- 存储是真相，流是优化。

## 5. 错误

信封：

```json
{"error": {"type": "invalid_request_error", "code": "session_not_found",
           "message": "no session with id …", "param": null, "detail": null}}
```

`type`：`invalid_request_error` / `authentication_error` / `permission_error` / `rate_limit_error` / `harness_error` / `server_error`。自定义码以 `oa_` 开头。

| 场景 | type | code |
|---|---|---|
| session 不存在 | `invalid_request_error` | `session_not_found` |
| turn 不存在 | `invalid_request_error` | `oa_turn_not_found` |
| 参数不合法 | `invalid_request_error` | `invalid_input` |
| 换 harness | `invalid_request_error` | `harness_mismatch` |
| 模型不可用 | `invalid_request_error` | `model_unavailable` |
| 同 session 不能并发且不能排队 | `invalid_request_error` | `session_busy` |
| 幂等键复用但内容不同 | `invalid_request_error` | `idempotency_key_reused` |
| 无待答问题 | `invalid_request_error` | `input_not_pending` |
| 问题已过期 | `invalid_request_error` | `input_request_expired` |
| 版本过高 | `invalid_request_error` | `oa_unsupported_version` |
| 驱动不支持该能力 | `invalid_request_error` | `oa_unsupported_capability` |
| 内部错误 | `server_error` | `oa_internal` |

- 消息面向人，不含路径、主机名、凭据、堆栈。
- **任务失败 ≠ 请求失败**：失败的轮次是 `status: failed` + `error` 资源，不是错误返回。
- 不要重试：`quota_exhausted`、`input_request_expired`、其它 `invalid_request_error`。

## 6. 版本与兼容

- 轮次结果的单文件请求使用 `review.version` 和 `review.file_id`。对于可预览的二进制图片，响应在 `review.patch.file_id` 之外复用可选的 `content` 返回文件名、MIME、内容摘要和 Base64 字节。客户端先核对轮次版本与文件 ID。旧服务端或不可预览的文件可能没有 `content`，清单和摘要请求均不含图片字节。
- 会话列表、搜索和详情中的 `store.Session` 可带 `is_worktree: true`，表示来源机器识别到当前工作目录位于 Git 的独立工作树。缺省时客户端不展示标记。此字段只用于展示，不作为工作空间身份或执行路径，仍使用原有的 `workspace_id` 和 `cwd`。
- 持久化实体带 `version`（整数，从 1 开始）：`metadata.json`、`store.Command`。transcript 的版本由 `metadata.json` 决定。
- 读到**高于**本机的版本：拒绝（`oa_unsupported_version`），不得猜字段。**低于**：按已知规则升级（`NormalizeType` / `NormalizeStatus` 是这类规则）。
- 加字段兼容；改语义、单位、枚举值是破坏性变更，必须升版本。`store.Command` 版本 2 增加 `fork`：旧 daemon 必须拒绝这条命令，否则会把分叉当成普通续聊、写进原会话。版本 4 增加 `fork_at`：旧 daemon 不认识它，会退化成整段分叉，把分支必须丢掉的后续消息留下，所以同样必须拒绝。只有带这些字段的命令才标记对应版本，其余仍是 1，所以滚动升级期间旧 daemon 还能执行 `stop` 等命令。
- 关联对话沿用 `use_workspace=true`。操作端持有 `control` 权限且网关找不到来源工作区时，扫描只返回来源机器及会话目录，`workspace` 与目标 `key` 为空。发布只允许同机共用该目录，记录的 `target_workspace` 为空。daemon 在启动前按来源会话核对目录。旧网关或旧 daemon 会拒绝未登记目录的请求，已登记工作区的交接格式不变。
- `store.Command.TaskContext` 和 `handoff.Delivery.TaskContext` 均编码为可选的 `task_context`（空值以 `omitempty` 省略）。`handoff-start` 通过 `Delivery` 为关联子会话首轮携带该字段。旧 daemon 忽略该字段，继续用原有的本机查询流程组装上下文。新 daemon 收到缺字段或空值时也在本机组装。两个可选 capability 字段可由旧客户端忽略。上述字段沿用现有 `version`。
- 若将来有 HTTP 传输，协议版本与数据版本分开编号，并在每条响应里回显。

## 7. 幂等与并发

- 同一 session 同时最多一轮。`ContinueSession` 在轮次进行中返回 `steered`（加入当前轮，扩展）或 `queued`（排到之后），或 `session_busy`。
- `CreateSession` / `ContinueSession` 接受 `idempotency_key`：同一键 24 小时内返回第一次的结果，不重复执行；同键不同内容 → `idempotency_key_reused`。
- 跨机器命令的键随 `Command` 传递，daemon 按 key 去重。
- 没有键的重试可能重复执行——这是调用方的责任，协议文档必须写明。

## 8. 输入请求

agent 需要人回答时：

- 轮次以 `incomplete` 结束，`incomplete_details.reason = input_required`；
- 最后一条是 `input_request`：`request_id`（`inreq_` 后缀风格）、`kind`（`choice` / `confirm` / `free_text` / `secret`）、`prompt`、可选 `options`、可选 `expires_at`；
- 回答用 `ContinueSession` 的 `input_response`（带 `request_id`）；
- `secret` 类回答不得出现在事件、存储和读取结果里；
- 无待答问题 → `input_not_pending`；过期 → `input_request_expired`；不合 kind → `invalid_input`，问题保持待答。

### 8.1 导入历史（input_history）

换 harness 时不可能续用原生会话，所以是**新 session + 导入历史**，对应 UHP 的 `input_history`：

- `CreateSession` 带 `input_history`（`user` / `assistant` 消息，按时间顺序）时，服务端必须把它作为上下文交给 harness，只把本次 `input` 当作任务；
- 历史消息保存为 session 的开头事件，标 `imported: true`，状态视为 `completed`，不跑模型、不计费；
- 服务端可以设上限；超过上限时**一条都不导入**，也不拒绝任务，并写一条 `notice` 说明（当前实现：200 条消息或 32 KiB）；
- 客户端通过第一条导入事件是否 `imported: true` 判断是否生效；`session` 资源的 `imported_from` 记录来源；
- 导入是纯文本的 user/assistant 对话：工具调用、thinking 不导入，因为另一个 harness 无法重放它们；
- 与 `previous_response_id` / `resume` 互斥：导入就是开一个新的原生会话。

## 9. CLI 是投影

| 协议操作 | CLI | CLI 专有 |
|---|---|---|
| `CreateSession` | `new …` | 只打印 ID |
| `ContinueSession` | `session send …` | 回执一词 |
| `Read` | `session read …` | 行格式、preview 裁剪 |
| `Get` | `session show` | 键值布局 |
| `ListTurns` | `session turns`（待加） | |
| `List` | `session list` | 表格、默认 20 条、`--cwd` / `--engine` 过滤 |
| `Search` | `session search` | 子串匹配、表格 |
| `Set` | `session set` | |
| `Compact` | `session compact` | |
| `CancelTurn` / `CancelSession` | `session stop` | |
| `Delete` | `session rm`（待加） | |
| `Watch` | `session follow` / `wait` | 退出码、`--timeout` |
| 采集 | `sync` / `daemon` | 调度策略 |

preview 裁剪、`--limit`、列宽都是投影，不改变协议数据；`--raw` 是协议事件的原样编码。`attach` 不属于协议：它把终端交给引擎自己的交互程序（Claude Code 的活后台 job 用 `claude attach`，其余用各 CLI 的交互式续聊），oneagent 退出，之后的轮次由 CLI 自己写文件，采集照常看见。

### 桌面自动评审

本机 Unix socket 的 `POST /fleet/review` 接受 `loop-start`、`loop-status`、`loop-stop` 和 `loop-resume`。请求的 `key` 指定本机托管会话，启动时用实现会话的 `key`，通过 `request.instruction` 提供本次需求。用 `request.engine`、`request.model`、`request.effort` 指定评审配置。省略引擎时沿用实现会话的配置。可选的 `reviewer_key` 指定要复用的已有会话，复用时遵循该会话自己的模型与推理强度。新任务被接受后返回 `loop_started: true`，桌面据此保存上次选择，重复启动只返回当前进度。响应的 `loop_status` 和两侧 `FleetRow.review_status` 供桌面显示。控制请求不经 Gateway。

启动时，`source_target` 和 `reviewer_target` 分别记录用户选中的实现会话和已有评审会话。两个对象均可省略，可含 `managed_id`、`native_id` 和 `cwd`。daemon 用托管记录核对已知身份和执行目录。原生 ID 刚分配时可重新核实，已知身份或目录变化时拒绝启动。旧客户端省略这些字段时，daemon 沿用已有路由信息。

主会话的 `FleetRow.review_revision` 标记时间线版本。桌面展开时和展开期间版本变化时通过 `loop-status` 按需读取 `timeline`。事件按调度顺序排列，包含 `at`、`kind`、`managed_id`、`turn_id` 和可选的 `reason`。`reply: true` 指向最终回复，省略时指向本轮指令。事件不复制消息正文。

daemon 在状态目录的 `review-loops.json` 记录双方会话、轮次、阶段、修复计数和本次评审的时间线。仅接受指定轮次成功完成的输出，要求正文非空且末行单独给出唯一判定。评审方使用 `[REVIEW_PASS]`、`[REVIEW_FIX]` 或 `[REVIEW_BLOCKED]`，实现方使用 `[FIX_READY]` 或 `[FIX_BLOCKED]`。无效结论暂停调度。首次创建复用交接记录，之后的发送按任务、恢复次数、目标阶段及双方轮次查询发送回执，避免重启后重复发起。

### 本地事项扩展

本机 daemon 的 Unix socket 提供以下接口。共享类型见 [store/work.go](../store/work.go)。Gateway、远程命令和 UHP 均不转发这些请求。[历史事项检索](usage.md#找回历史事项)直接只读访问本地库，无新增 socket 接口。

| 操作 | 请求 | 响应 |
| --- | --- | --- |
| `POST /work/report` | `WorkRequest` 含 CLI 生成的 `request_id`、当前目录 `cwd`、来源线索 `engine`、`native_id`、可选 `managed_id` 和 `report` | `WorkReceipt` 含 `state=received` 和随机 `receipt`，表示暂存成功 |
| `POST /work/register` | `WorkFileRequest` 含当前目录 `cwd` 和 `report`，至少一条文件交付 | `WorkItem` 包含 `origin=file`，由解析后的首个交付文件路径确定 ID |
| `POST /work/list` | 空对象 | `WorkItem[]`，按最近进展倒序，含 `id`、`goal`、`progress`、`updated_at`，可选字段包括 `primary`、`outputs`、`local_outputs`、`original_outputs`、`references` 和 `sources` |
| `POST /work/prepare` | `selector` 指向现有事项。提供绝对 `root` 时，`selector` 是新事项的稳定目录名 | 事项 `id`、实际 `directory` 和 `primary` |
| `POST /work/attach` | `selector`、本机交付或参考文件的绝对 `path`、`kind` 为 `output` 或 `reference` | 更新关联后的 `WorkItem` |

同一请求 ID 和相同内容返回原回执。来源线索不决定轮次，daemon 从采集到的工具结果核对回执和调用，按合并后的对话与轮次去重。回执没有读取历史或改变工作区的权限。未匹配的暂存记录在后台运行期间按 24 小时有效期清理。命令行只接收 [report 正文](usage.md#本地事项管理)。

## 10. 与 UHP 的交换

我们的资源在语义上是 UHP 的子集 + 扩展。若将来需要接入 UHP 客户端或服务端：

- 资源映射：Session ↔ Session，Turn ↔ Response，Event ↔ output item；
- 需要适配的只有传输（HTTP/SSE）和身份（UHP API key vs 本机用户）；
- 本协议不引入 UHP 的 harness 沙箱、API key、share、memories、plugins——它们属于执行环境和产品层，不属于会话协议。

## 11. 实现进度

| 项 | 状态 |
|---|---|
| 事件标准化、工具配对、三种视图 | 已完成 |
| Session 状态机与终态不变量 | 已完成：终态不再被 `stop` 改写；`incomplete` 已定义（等回答与 `input_request` 尚未实现） |
| Turn 资源 / `turn_id` | 部分：每轮有 `turn_…` ID，事件与 `Page` 携带，旧轮次读取时补发；`ListTurns`、按轮过滤、`previous_turn_id` 未做 |
| 状态词表改成 UHP 词 | 已完成；旧数据 `idle/done/working/starting/stopped/waiting/interrupted/blocked` 读取时归一 |
| 错误信封与码表 | 未开始 |
| `version` | 已完成：`metadata.json` 与 `store.Command` 带版本，读到更高版本直接拒绝 |
| `idempotency_key` | 未开始 |
| `input_request` / `input_response` | 未开始 |
| 导入历史（`input_history`） | 已完成：`new --from`，上限与退化规则同 UHP，导入事件带 `imported`，session 带 `imported_from` |
| `Delete` | 未开始 |
| `ListTurns` / 按轮读 | 未开始 |
| `List` 过滤 / `Search` | 已完成：`session list --cwd`（含子目录）/ `--engine`，`session search` 在 SQLite、Postgres 和内存 store 上实现 |
| `usage`、模型回退字段 | 部分（`model_used` / `effort_used` 已有） |
| 心跳 | 未开始 |
| 预算（timeout / max_step） | 未开始 |
