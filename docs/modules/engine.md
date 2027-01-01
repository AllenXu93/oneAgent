# engine 模块指引

`engine` 是驱动层：把每个 agent CLI 的启动、恢复、输出解析、压缩和配额查询封装成统一接口。
它不依赖数据库、配置目录或 UI。

## 文件组织

| 文件 | 内容 |
| --- | --- |
| `engine.go` | `Driver`、`Request`、`Sink`、`Turn`、能力矩阵、公共校验 |
| `proc.go` | 进程启动、进程组、输出跟随、超时与清理 |
| `registry.go` | 驱动注册与按 ID 查找 |
| `messages.go`、`driver/message` | 可选的 `MessageDriver` 提供提示词、附件及会话链接的双向转换 |
| `driver/<cli>/message.go` | 特定 CLI 的文件清单和内嵌文件格式 |
| `actions.go`、`interactive.go`、`driver/action` | 托管轮次内的请求、回复校验、过期与处理状态 |
| `driver/{codex,claude,pi,acp}/actions.go` | 原生审批与问答请求解析及回复编码 |
| `<cli>.go` | 该 CLI 的驱动实现 |
| `<cli>_acp.go` / `<cli>_stream.go` / `<cli>_rpc.go` | 该 CLI 的长连接/RPC 传输 |
| `codex_archive.go` / `file_archive*.go` | 可选的 `SessionArchiver` 实现。Codex 使用 app-server，Claude、Pi、Grok 对主记录文件进行可恢复的独占改名，保留附属文件 |
| `<cli>_compact.go` | 该 CLI 的上下文压缩 |
| `<cli>_sessions.go` | 原生会话文件的发现和解析 |
| `<cli>_hold.go` | 轮次结束后保留进程（finalizer） |
| `canonical.go`、`message_parts.go`、`tool_kind.go` | 跨驱动的事件规范化 |
| `models.go`、`effort.go`、`usage.go`、`version.go` | 模型、思考强度、配额、版本 |

新增一个 CLI 时，先加 `<cli>.go` 实现 `Driver`，再在 `registry.go` 注册；可选能力用
`Compactor`、`SkillLister` 等小接口断言，不要往 `Driver` 里加空实现的方法。驱动自身超过
800 行时按角色拆：`<cli>.go`（元数据与入口）、`<cli>_rpc.go`（传输与事件解析）、
`<cli>_compact.go`（压缩）、`<cli>_sessions.go`（原生会话文件）。

## 消息格式

内置驱动通过 `MessageCodec()` 声明文件编码、解码及会话链接规则。通用路径引用、旧版附件列表和图片说明在 `driver/message` 处理。Codex 和 Pi 分别扩展文件清单与原生文件块的处理。新增 CLI 格式时在对应驱动提供规则，并用原生样本和发送后回读的测试验证。

- 发送时用 `engine.EncodePrompt` 生成提示词，图片继续走 `Request.Images`。实际传输的图片块由各驱动构造。回读时 `engine.DecodePrompt` 结合有序图片块和独立附件事件生成展示数据，保留原始事件用于重放。
- 会话链接由 `engine.ParseSessionLink` 解析，对应驱动的 `FormatLink` 生成。应用层负责在已索引的会话中定位目标机器、会话和轮次。

## 拆分计划（包约 19k 行）

`engine` 保持在 10k 行以上时，新增能力不再写入本包，按下面的顺序迁移，每一步都可独立合并：

1. **`engine/event`：跨驱动的事件规范化。** 迁 `canonical.go`、`message_parts.go`、
   `tool_kind.go`、`trim.go` 与 `Event`/`Turn` 等纯数据类型；只依赖标准库。`engine` 保留
   别名，驱动逐步改 import。
2. **`engine/proc`：进程生命周期。** 迁 `proc.go` 与 `startRPC`/`rpcConn` 等传输无关部分，
   通过 `Options` 接收路径、环境和日志 writer；不读配置、不打印。
3. **`engine/driver/<cli>`：逐个驱动迁出。** 每个驱动只依赖 `engine` 的公开契约
   （`Driver`、`Request`、`Sink`、`Capabilities`）与 `engine/event`、`engine/proc`。迁移一个
   就删一个本包实现，`registry.go` 只在驱动包 init 时注册。
4. `engine` 最终只留契约、注册表和兼容别名；新增 CLI 直接建 `engine/driver/<cli>`。

顺序不能反：驱动依赖规范化与进程层，先迁驱动会复制这两层。`TestContract` 始终在本包运行，
确保所有注册驱动仍满足同一套行为。

## 必须遵守

- **驱动只处理一个 CLI。** 跨 CLI 的规则放 `canonical.go`，不要在每个驱动里复制。
- **不打印、不读配置。** 需要的信息从 `Request` 来；诊断写进错误或 `Sink.Event`。
- **每个事件经过 `deliver`。** 它负责填 `Raw`，漏掉会让 transcript 丢失原始行。
- **进程必须可接管。** 有 `Dir` 时输出落文件、进程独立成组；无 `Dir` 时是 attached 模式，
  不能假装可接管。
- **耐心值可缩短。** 为真实 CLI 保留的等待（`finishGrace`、`adoptedPoll`、`pipeGrace`）
  统一用 `internal/testwait.Period` 包一层，测试里自动变短；不要为测试在生产代码里加开关。
- **错误带哨兵。** 会话被占用用 `ErrSessionBusy`，不支持用 `ErrUnsupported`，便于上层判断。

## 测试

- 用 `internal/fakecli` 生成假 CLI，测试真实启动/解析路径；不依赖开发机上装了哪个 CLI。
- 解析类测试用表驱动，输入是 CLI 的原始行，输出是 `engine.Event`。
- RPC 驱动测试用内存管道或假 app-server，不要监听固定端口。
- 新增 wait 时同时给出测试里如何立即满足它；否则 `TestContract` 会变慢。
