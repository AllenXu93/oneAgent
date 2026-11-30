# daemon 模块指引

`daemon` 是本机后台服务：Unix socket 上的 HTTP/WebSocket API、原生会话采集、上传、
跨机器命令、终端/工作区/结果接口。它是编排层，不解析具体 CLI 的输出。

## 文件组织

| 文件 | 内容 |
| --- | --- |
| `daemon.go` | 进程生命周期、socket、锁、服务启动 |
| `../daemonapi` | 线上契约（请求/响应类型）；`daemon` 通过别名再导出 |
| `fleet*.go` | `Fleet` 服务：请求路由到本机或远端，行缓存与订阅 |
| `conversation*.go` | 统一会话读取/跟随、合并 worker 与采集事件 |
| `collector*.go` / `uploader.go` | 采集循环、文件监听、增量上传 |
| `journal_watch.go` | worker 事件日志监听 |
| `turn_results.go` / `result_upload.go` / `completion.go` | 轮次结果、附件、完成回执 |
| `handoff.go` / `task_context.go` / `workspace_rules.go` | 工作区交接与运行上下文 |
| `terminal.go` | 终端接管 |
| `conversation_client.go` | 兼容别名：客户端本体在 `../daemonclient` |

客户端代码（`ConversationClient`、`ConnectConversations`、`TerminalArg`）在
`daemonclient`；状态目录锁和分离启动在 `daemonctl`。`daemon` 只保留类型/常量别名和
`ConnectConversations` 包装函数，供已发布的调用方过渡。新增客户端方法写进
`daemonclient`，不要写回 `daemon`，否则调用方又会被拖进服务端的编译单元。

## 必须遵守

- **API 结构是契约。** 导出的 `Fleet*`、`Conversation*`、`RemoteSettings*` 带 JSON 标签，
  改动要同步 `docs/protocol.md` 和桌面/手机客户端。
- **不解析 CLI。** 采集走 `collect` + `engine`，执行走 `session.Manager`，远端走
  `gatewayclient`/`fleet`。
- **后台循环接收 context。** 采集、上传、监听、feed 都必须随 `ctx.Done()` 退出，并在退出前
  关闭自己的 channel。
- **通知要合并。** 高频变化（采集写入、feed）先合并再发布；不要每次写入都唤醒所有连接。
- **一条路径只走一次。** `Fleet` 负责判断本地/远端，具体读取复用 `Conversations` 或
  `session.Manager`，不要在 handler 里再写一套。
- **锁不跨 I/O。** 持有 `Fleet`/`daemon` 的锁时不做网络或数据库调用；先取出快照再释放。
- **客户端与服务端分离。** 新代码不要把 UI 逻辑放进 handler；handler 只做参数校验、
  路由和编码。
- `//go:build darwin || linux`：daemon 只在类 Unix 上构建。

## 测试

- 用临时状态目录和真实 SQLite（`store/local`），不要 mock 掉存储。
- 端到端用例走 `ConversationClient`，这样同时覆盖 socket、编码和路由。
- 涉及时间的循环（feed 合并、采集轮询）在测试里注入短间隔；不要靠 sleep 等一轮循环。
- 测试结束确认 daemon 已停止、socket 已删除、没有遗留子进程。
