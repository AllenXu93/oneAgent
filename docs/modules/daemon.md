# daemon 模块指引

`daemon` 是本机后台服务：Unix socket 上的 HTTP/WebSocket API、原生会话采集、上传、
跨机器命令、终端/工作区/结果接口。它是编排层，不解析具体 CLI 的输出。

## 文件组织

| 文件 | 内容 |
| --- | --- |
| `daemon.go` | 进程生命周期、socket、锁、服务启动 |
| `../pkg/daemonapi` | 线上契约（请求/响应类型）；`daemon` 通过别名再导出 |
| `fleet*.go` | `Fleet` 服务：请求路由到本机或远端，行缓存与订阅 |
| `conversation*.go` | 统一会话读取/跟随、合并 worker 与采集事件 |
| `collector*.go` / `uploader.go` | 采集循环、文件监听、增量上传 |
| `work.go` | 本地事项的可见范围、回执核对、补记和 socket 入口。调用 `engine` 识别工具结果，调用 `workitem` 关联事项 |
| `journal_watch.go` | worker 事件日志监听 |
| `turn_results.go` / `result_upload.go` / `completion.go` | 轮次结果、附件、完成回执 |
| `handoff.go` / `task_context.go` / `workspace_rules.go` | 工作区交接与运行上下文 |
| `terminal.go` | 终端接管 |
| `conversation_client.go` | 兼容别名：客户端本体在 `../pkg/daemonclient` |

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

## 拆分计划（包约 19k 行）

`daemon` 是编排层，拆包的目标是让每个后台生命周期有自己的输入输出。按顺序推进，每一步
都能独立编译、测试和合并：

1. **`daemon/conversation`：会话读取与跟随。** 迁 `conversation*.go`、`turn_results.go` 的
   服务端部分；依赖 `store`、`session.Manager`、`turnview`，对上层只暴露 `daemonapi` 里的
   请求/响应类型。`fleet` 和 HTTP handler 通过窄接口调用它。
2. **`daemon/collector`：采集与上传。** 迁 `collector*.go`、`uploader.go`、`journal_watch.go`、
   `native_stamp.go`。输入是会话目录与 `collect`，输出是 `store` 写入和变更通知；通知用
   回调注入，不 import `daemon`。
3. **`daemon/fleet`：本机/远端路由与订阅。** 迁 `fleet*.go` 的缓存和订阅部分，依赖
   `daemon/conversation` 的接口与 `gatewayclient`；HTTP 层只做参数校验和编码。
4. **`daemon/terminal`：终端接管。** 迁 `terminal.go`，依赖 `store`/`handoff`，生命周期独立。
5. `daemon` 最终留下进程生命周期（`daemon.go`）、socket/HTTP 路由和以上子包的装配。

约束：子包不 import `daemon`；需要宿主能力时由 `daemon` 注入接口。`daemonapi` 是唯一
线上契约，子包不新增跨进程类型。先迁 conversation（调用面最清晰），再迁 collector；
fleet 依赖前两者，放后面。

## 测试

- 用临时状态目录和真实 SQLite（`store/local`），不要 mock 掉存储。
- 端到端用例走 `ConversationClient`，这样同时覆盖 socket、编码和路由。
- 涉及时间的循环（feed 合并、采集轮询）在测试里注入短间隔；不要靠 sleep 等一轮循环。
- 测试结束确认 daemon 已停止、socket 已删除、没有遗留子进程。
