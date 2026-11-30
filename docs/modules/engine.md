# engine 模块指引

`engine` 是驱动层：把每个 agent CLI 的启动、恢复、输出解析、压缩和配额查询封装成统一接口。
它不依赖数据库、配置目录或 UI。

## 文件组织

| 文件 | 内容 |
| --- | --- |
| `engine.go` | `Driver`、`Request`、`Sink`、`Turn`、能力矩阵、公共校验 |
| `proc.go` | 进程启动、进程组、输出跟随、超时与清理 |
| `registry.go` | 驱动注册与按 ID 查找 |
| `<cli>.go` | 该 CLI 的驱动实现 |
| `<cli>_acp.go` / `<cli>_stream.go` | 该 CLI 的长连接/RPC 传输 |
| `<cli>_sessions.go` | 原生会话文件的发现和解析 |
| `<cli>_hold.go` | 轮次结束后保留进程（finalizer） |
| `canonical.go`、`message_parts.go`、`tool_kind.go` | 跨驱动的事件规范化 |
| `models.go`、`effort.go`、`usage.go`、`version.go` | 模型、思考强度、配额、版本 |

新增一个 CLI 时，先加 `<cli>.go` 实现 `Driver`，再在 `registry.go` 注册；可选能力用
`Compactor`、`SkillLister` 等小接口断言，不要往 `Driver` 里加空实现的方法。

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
