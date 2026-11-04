# 驱动与同步：下一版设计

状态：设计稿，实现中。日期：2026-11-05。本文补充 `design.md`，实现后合并回去。

目标：oneAgent 是所有 agent CLI 的唯一驱动。独立使用和被 Senate 嵌入走同一份代码，数据只有一条链路。

## 1. 三条规则

1. **一个驱动。** 启动 CLI、解析输出、列模型、读原生会话的代码只在 `oneAgent/engine` 里。Senate 删掉自己的同类代码，通过 import 使用。
2. **一条数据链路。** 原生会话文件 → 本地库 → 一个 Sink。独立使用时 Sink 是 Postgres，Senate 里是 Senate server。一台机器不会同时写两个 Sink。
3. **一个权限来源。** oneAgent 不做鉴权。独立使用时，权限等于数据库账号和 `accept_commands`。嵌入时，所有操作都由宿主授权后才调用 oneAgent：Senate 不链接 `store/postgres`，也不实现命令队列，所以不存在绕过 Senate 的路径。

## 2. 分层

```text
oneagent 命令 / Senate
   │
cli        托管 session、worker、接管、daemon        依赖 store/local
   │
store      Sink 接口；local（SQLite）；postgres       只有 oneagent 命令链接 postgres
   │
engine     Driver、注册表、解析、模型、原生会话读取    不依赖数据库
```

Senate 的 runner 只 import `engine`。Senate 的 machine host 额外 import `cli`，用来跑后台同步。

## 3. Driver

加一个 CLI 只需要一个驱动文件、一个会话读取文件和测试样本，其他地方不再出现 `switch engine`。

```go
type Driver interface {
    ID() string                   // "claude"
    DisplayName() string
    Command() string              // 默认二进制名
    Capabilities() Capabilities
    Start(ctx context.Context, req Request, sink Sink) (*Turn, error)
    Models(ctx context.Context, bin string, env []string) Catalog
    Sessions() SessionFiles       // 没有原生会话文件时返回 nil
}

type Capabilities struct {
    Steer        SteerMode   // native、queued、none
    Fork         bool
    SystemPrompt bool
    NoTools      bool
    Images       bool
    Efforts      []string    // 这个 CLI 接受的思考强度
    ModelSwitch  bool        // 同一 session 的下一轮可以换模型
}

func Register(d Driver)
func Lookup(id string) (Driver, error)
func All() []Driver
func Detect(d Driver, override string) (Detection, error)  // 路径和版本
```

`Register` 是公开的，宿主可以注册自己的驱动。

公共部件：

- `oneShot`：一轮一个进程的 JSONL CLI，驱动只提供参数和 `LineParser`。Claude、agy 用它。
- `rpcConn`：stdin 是 FIFO、stdout 写文件的长连接 CLI，已有的接管方式不变。Codex、pi 用它。
- 契约测试：对每个注册的驱动跑同一组用例（启动、续聊、失败、接管、无终态时 Output 为空），每家只提供样本。

### Request 和 Result

为了能替换 Senate 的驱动，增加这些字段：

```go
type Request struct {
    Bin, CWD, Model, Effort, Resume, Prompt string
    Env          []string
    Dir          string   // 空 = 附着模式，见下
    Adopt        *Proc
    SystemPrompt string
    Images       []string
    NoTools      bool     // 不支持的驱动必须在启动 CLI 前报错
    Fork         bool     // 从 Resume 分叉；不支持的驱动报错
}

type Result struct {
    Err      error    // ErrSessionInvalid 表示 CLI 明确拒绝了续聊的 ID
    Output   string   // 最终回复。没有终态就是空，不拼接过程文本
    NativeID string
    Model    string   // 实际使用的模型，未知时为空
    Effort   string   // 映射后的强度
}
```

`Event` 增加 `Raw json.RawMessage`（`json:"-"`），只在实时回调里给宿主，不写入 transcript。

### 附着模式

`Dir` 为空时，CLI 走普通管道，随宿主退出，不写进程文件，不能接管。用途：

- Senate 的路由判定这类一次性调用。
- Windows。Senate daemon 支持 Windows，而 FIFO 和 flock 不支持。`engine` 必须能在 Windows 上编译并以附着模式运行；`cli`（托管 session）仍然只支持 macOS 和 Linux。

### 能力对齐

| 能力 | claude | codex | pi | agy |
|---|---|---|---|---|
| 运行中追加 | native：`--input-format stream-json`，stdin 走 FIFO | native：`turn/steer` | native：RPC `steer` | queued |
| 分叉 | `--fork-session` | 无 | `--fork` | 无 |
| 系统提示词 | `--system-prompt` | 实现时核实 | `--system-prompt` | 无原生参数，写入 prompt 不算支持 |
| 无工具 | 实现时核实 Senate 现有参数 | Senate 的 judge 机制 | `--no-tools` 系列 | `--agent` 机制 |
| 下一轮换模型 | `--model` | `turn/start` 参数 | `--model`、`--thinking` | `--model`、`--effort` |

Senate 的 `SteerCapability` 已用真实 CLI 验证过 Claude 的 stream-json 追加（2026-10-21）。

## 4. pi 驱动

依据 pi 1.5.0 的文档（`docs/rpc.md`、`rpc-commands.md`、`session-format.md`、`cli.md`），实现时用真实 pi 核对。

- **运行：** `pi --mode rpc`，走 `rpcConn`。启动后先 `get_state` 拿 `sessionId`，再发 `prompt`。一轮以 `agent_settled` 结束，不能用 `agent_end`：之后还可能重试、压缩、继续执行。
- **续聊：** 用 `--session <id>`。`--session-id` 在 ID 不存在时会静默新建，不能用于续聊。
- **`prompt` 的响应：** `data.disposition` 是 `handled` 时不会有运行，不要等 `agent_settled`。
- **思考强度：** `--thinking off|minimal|low|medium|high|xhigh|max`，pi 自己按模型能力收敛。
- **模型：** `--list-models`，表格可能在 stdout 或 stderr。选择器写成 `provider/model`。
- **原生会话：** `~/.pi/agent/sessions/--<path>--/<timestamp>_<id>.jsonl`。首行 `{"type":"session","id","cwd","timestamp"}`；`message` 条目里 role 是 user、assistant、toolResult、system；`model_change` 和 `thinking_level_change` 记录切换。
- **树结构：** 一个文件里可能有分支（`id`、`parentId`）。按文件顺序读取，`/tree` 产生的分支也会读到。这和“忠实记录文件内容”一致。system 消息不进 transcript。

## 5. 思考强度和模型

### 统一的强度

```text
off < minimal < low < medium < high < xhigh < max
```

每个驱动在 `Capabilities.Efforts` 里声明自己接受的档位，`engine.MapEffort(driver, effort)` 统一映射：

- 档位支持，原样使用。
- 不支持，向下取最近的支持档位；没有更低的，向上取最近的（比如 Claude 的 `minimal` 取 `low`）。
- `off` 例外：驱动不支持就报错。用户明确要关闭思考时，不能悄悄打开。

映射结果写进 `status` 事件和 session 记录，所以看得到实际生效的档位。

### 模型目录

```go
type Model struct {
    ID      string
    Name    string
    Efforts []string  // 这个模型支持的档位，未知时为空
    Images  bool
}
type Catalog struct {
    Models  []Model
    Default string
    Source  string    // cli、config、builtin、unavailable
}
```

| CLI | 来源 |
|---|---|
| codex | `codex debug models`，含 `supported_reasoning_levels`、`input_modalities` |
| pi | `--list-models` |
| agy | `agy models` |
| claude | `~/.claude/settings.json`，本机回环网关的 `/v1/models`，否则别名 `opus`、`sonnet`、`haiku`、`fable` |

不猜模型 ID。CLI 接受别名和模糊匹配，所以运行时不校验，交给 CLI 报错。Senate 的 `model_presets.go` 和 `model_catalog.go` 标注了 multica 来源，不复制，按上表的格式新写。

命令：

```sh
oneagent engines [--json]                  # 已安装的 CLI、版本、能力
oneagent models --engine pi [--json]
```

daemon 定期（10 分钟）刷新这份信息，写入本地库并上传，所以可以用 `oneagent engines --remote --machine M` 查看其他机器。

### 采集 session 用的模型

| CLI | 模型 | 强度 |
|---|---|---|
| claude | assistant 消息的 `message.model` | 文件里没有 |
| codex | `turn_context.model` | `turn_context.effort` |
| pi | `model_change`、assistant 的 `model` | `thinking_level_change`、assistant 的 `thinkingLevel` |
| agy | 文件里没有 | 文件里没有 |

记录最新值，变化时写一条 `status` 事件，这样切换历史也在 transcript 里。

### 切换

```sh
oneagent send --model M --effort E S TEXT   # 这条消息起生效
oneagent set --model M --effort E S         # 不发消息，下一轮起生效
```

- 切换写入 session 的 `meta.json`，之后每一轮都用新值，也会写入 `status` 事件。
- `send` 带切换参数时，即使这一轮在运行也不注入，而是排队到下一轮，回执是 `queued`。
- 换引擎（Claude 换成 Codex）没有原生续聊的办法，这版不做，直接报错。

## 6. 同步：先本地，再远程

```text
原生会话文件 ──collector──> 本地库 ──uploader──> Sink
托管 session 状态 ───────────┘     (可选)
engines、models ─────────────┘
```

两个循环互相独立。网络断开时采集照常，恢复后补传。

### 本地库

`<state>/oneagent.db`，SQLite（`modernc.org/sqlite`，纯 Go，不需要 cgo），WAL 模式，所以 daemon 写入时 CLI 可以读。

```sql
sessions(engine, native_id,                     -- 主键
         path, size, mtime, read_offset, meta,  -- 采集进度
         cwd, title, model, effort, started, updated,
         managed_id, status,
         owner,                                 -- 见第 7 节
         uploaded_seq, row_dirty)               -- 上传进度
events(seq INTEGER PRIMARY KEY AUTOINCREMENT,
       engine, native_id, offset, idx, ts, type, text, tool, call_id, input, output,
       UNIQUE(engine, native_id, offset, idx))
outbox(id, kind, engine, native_id)             -- 待执行的远程删除
machine(key, value, dirty)                      -- engines 和 models
```

- **collector：** 读新增内容，把事件和 `read_offset` 放在同一个事务里提交。替代现在的 `collect.json`，旧文件启动时删除。重新采集不会造成重复，因为事件键不变。
- **uploader：** 对每个有新内容的 session，取 `seq > uploaded_seq` 的事件发给 Sink，成功后才前进。重传由 Sink 按（机器、引擎、原生 ID、偏移、序号）去重。
- **文件被替换或目录被排除：** 同一个事务里删除本地事件、写一条 `outbox`，uploader 按顺序执行远程删除。
- **保留：** CLI 清理自己的旧文件后，本地库和远程的内容都保留。只有文件被替换（变短）才算删除，文件消失不算。

### Sink

```go
type Sink interface {
    Heartbeat(ctx, machine string) error
    WriteBatch(ctx, row store.Session, events []store.Event) error
    DeleteSession(ctx, ref store.Ref) error
    WriteMachine(ctx, machine string, info store.MachineInfo) error
}

// 可选。只有独立模式的 Postgres 实现它，开启 accept_commands 才会用到。
type CommandSource interface {
    Claim(ctx, machine string) (int64, []byte, error)
    Finish(ctx, id int64, output, failure string) error
}
```

`SetManaged` 去掉：`managed_id` 和 `status` 成为 `store.Session` 的字段，随 `row` 一起上传。

### 嵌入 API

```go
// sink 为 nil 表示只同步到本地。open 失败会重试，不影响本地采集。
cli.RunDaemon(ctx, cli.DaemonOptions{
    Config:   cfg,
    StateDir: "",
    Open:     func(ctx context.Context) (store.Sink, error) { ... },
    Log:      w,
})
```

### 独立使用

```sh
oneagent daemon          # 没有 [database]：只同步到本地
                         # 有 [database]：再上传到 Postgres，连不上时持续重试
oneagent sync            # 不想常驻时，跑一次采集和上传后退出
oneagent list            # 托管 session
oneagent list --all      # 再加上本地库里采集到的 session
oneagent read claude:ID  # 读本地库里采集到的 session
```

`--remote` 和 `--machine` 的行为不变。

## 7. 不双写：Session 的内容只有一个归属

Senate 驱动的 session 同时会出现在两条路径上：runner 把事件写进 `agent_run_events`，collector 又从原生文件读到同样的内容。解决办法是给 session 一个 `owner`：

- 宿主在拿到原生 ID 后调用 `store/local` 的 `SetOwner(engine, native_id, "senate")`。这是一次本地写入，用于标记归属。
- uploader 遇到有 `owner` 的 session，只上传元数据（带 `owner`），不上传事件。之前已经传过的事件先通过 `outbox` 删除，覆盖 CLI 刚启动、归属还没标记的短暂窗口。
- 独立使用时 `owner` 永远为空，所有 session 都上传，这和“不区分谁启动”一致。

Senate 里各张表的职责：

| 表 | 内容 |
|---|---|
| `agent_cli_sessions` | 逻辑映射：智能体和会话范围 → 原生 ID。不是 session 内容 |
| `agent_run_events` | Senate 驱动的 session 的内容 |
| `collected_agent_sessions`、`collected_agent_session_events` | 所有 session 的索引，以及手动 session 的内容 |

这样 Senate 的智能体记录不用改 Agent Center，也不再写两份。

## 8. Senate 接入

替换后的结构：

```text
runner.processDispatch
   └─ daemon/engine/oneagent.go    把 Senate 的 ExecRequest、Session 接到 oneAgent 的 Request、Turn
        └─ oneAgent/engine         唯一的 CLI 驱动

machine host
   └─ cli.RunDaemon + Senate Sink   后台同步到 Senate server
```

- 保留在 Senate：prompt 拼装、模型策略、dispatch、`ShimEnv`（传给 `Request.Env`）、事件上报、脱敏。
- 删除：`claude_stream`、`codex_stream`、`codex_appserver`、`external_stream`、`input_stream`、`pi_rpc`、`pi_events`、`model_catalog`、`model_presets` 等。
- 原生压缩（`*_compact*`，约 1000 行）和所在连接绑定，是替换前必须解决的部分。做法是在 `Turn` 上加可选的 `AfterTurn`，把 Senate 的实现迁过来。这部分代码没有 multica 标注，可以直接迁移。
- 切换顺序：一次一个引擎，先 agy，再 pi、codex，最后 claude。每个引擎切换时删掉它的旧代码，不保留两条路径。

## 9. 分期

| 阶段 | 内容 | 验收 |
|---|---|---|
| A | Driver 接口、注册表、公共部件、契约测试；会话读取移入驱动；Request 和 Result 扩展；附着模式；Windows 能编译 | 现有测试和 smoke 通过；CI 加上 Windows 编译 |
| B | pi 驱动和会话读取 | 真实 pi 配本地假模型服务通过 smoke |
| C | 统一强度、模型目录、session 的模型记录、切换命令 | 换模型后下一轮生效，transcript 里能看到 |
| D | 本地库、collector、uploader、Sink、`sync`、`list --all`、`owner` | 断开 Postgres 后采集继续，恢复后补传，无重复 |
| E | Claude 的 stream-json 追加 | 真实 Claude 运行中 `send` 回执 `steered`；杀 worker 后接管仍通过 |
| F | Senate：Sink 和后台同步、驱动替换、原生压缩迁移 | 另行编译和测试，本机不构建 Senate |
