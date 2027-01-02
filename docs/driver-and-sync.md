# 驱动与同步：下一版设计

状态：设计稿，实现中。日期：2026-11-05。本文补充 `design.md`，实现后合并回去。

目标：oneAgent 是所有 agent CLI 的唯一驱动。独立使用和被 Senate 嵌入走同一份代码，数据只有一条链路。

## 1. 三条规则

1. **一个驱动。** 启动 CLI、解析输出、列模型、读原生会话的代码只在 `oneAgent/engine` 里。Senate 删掉自己的同类代码，通过 import 使用。
2. **一条数据链路。** 原生会话文件 → 本地库 → 一个 Sink。独立使用时 Sink 是 Postgres，Senate 里是 Senate server。一台机器不会同时写两个 Sink。
3. **一个权限来源。** oneAgent 不做鉴权。独立使用时，权限等于数据库账号和 `accept_commands`。嵌入时，所有操作都由宿主授权后才调用 oneAgent：Senate 不链接 `store/postgres`，也不实现命令队列，所以不存在绕过 Senate 的路径。

## 2. 分层

`cli` 只是入口：解析参数、调用库、打印结果，不含业务逻辑。其他程序（Senate、以后的 dashboard 和 HTTP API）调用的是和 `cli` 完全相同的库。

```text
入口     cmd/oneagent → cli         以后：api（HTTP）、dashboard、Senate
           │ 只调用下面的库，自己不实现能力
能力     session    托管 session：Run、List、Get、Read、Send、Set、Stop、Compact；worker
         daemon     后台任务：collector、uploader、跨机器命令
         fleet      跨机器查询和下发（--remote、--machine）
         clis       CLI 管理：List、Install、Upgrade、Models、Usage
           │
数据     store      Sink 等接口和共用类型；store/local（SQLite）；store/postgres
           │
驱动     engine     Driver、注册表、解析、模型、原生会话读取；不依赖数据库
```

依赖只能向下。规则：

- `engine/driver/message` 只依赖标准库，定义消息和会话链接的双向转换契约。`engine/driver/codex` 和 `engine/driver/pi` 的仓库内依赖仅限这个契约。驱动在 `engine` 中注册。

- 能力层的函数接收 `context` 和参数结构，返回带 JSON 标签的结构和 `error`。不读 `os.Args`、不用 `flag`、不向 stdout/stderr 打印、不调用 `os.Exit`。需要输出进度时接收 `io.Writer` 或回调。这些结构同时是 `--json` 的输出和以后 API 的响应。
- `turnreview` 以标准库实现工作树检查点，`turnresult` 定义客户端共用的结果和附件契约，`turnview` 定义客户端共用的轮次折叠与摘要投影（只依赖 `engine` 和 `pricing`）。SQLite、PostgreSQL 和 API 共用这些类型。
- 错误用可判断的类型（`errors.Is`，比如 `session.ErrNotFound`、`session.ErrStopped`），入口决定怎么显示，API 决定状态码。
- worker 是 `session` 的一部分。它要重新执行当前程序（宿主自己的二进制），所以宿主在 `main` 第一行调用 `session.ServeWorkerIfRequested()`，由它把进程交给 `session.ServeWorker`；`session/serve.go` 是库里唯一不遵守"不读 `os.Args`、不 `os.Exit`"这一条的文件，分层测试对它单独放行。`daemon` 直接调用 `session.Manager` 执行跨机器命令，不再执行自身二进制。
- `cli` 是唯一 import 能力层全部包的地方，能力层不 import `cli`。用一个测试检查这些依赖方向，违反时测试失败。

嵌入方式：

| 使用者 | import |
|---|---|
| Senate runner | `engine` |
| Senate machine host | `daemon` |
| `senate session ...` | `cli.Main`，或直接用 `session` |
| 以后的 API、dashboard | `session`、`clis`、`fleet` |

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
    SteerImages  bool        // 允许把图片随文字一起加入当前轮
    Fork         bool
    ForkAt       bool        // 能从 Resume 的某条原生消息分叉
    SystemPrompt bool
    NoTools      bool
    Images       bool
    Efforts      []string    // 这个 CLI 接受的思考强度
    ModelSwitch  bool        // 同一 session 的下一轮可以换模型
}

func Register(d Driver)
func Lookup(id string) (Driver, error)
func All() []Driver
type DetectParams struct {
    Override string
    Env      []string // 空 = AgentEnv()，不把宿主自己的凭据交给 CLI
}
func Detect(d Driver, p DetectParams) (Detection, error)  // 路径，版本取输出里第一个 x.y.z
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
    ForkAt       string   // 从 Resume 的这条原生消息分叉；隐含 Fork，需要 Capabilities.ForkAt
}

type Result struct {
    Err      error    // ErrSessionInvalid：CLI 拒绝续聊的 ID；ErrSessionBusy：另一个 writer 持有会话
    Output   string   // 最终回复。没有终态就是空，不拼接过程文本
    NativeID string
    Model    string   // 实际使用的模型，未知时为空
    Effort   string   // 映射后的强度
}
```

**统一的占用错误**：CLI 报"会话已被另一个进程占用"时，驱动必须用 `engine.BusyError(err)` 包装，保留 CLI 原文，但让 `errors.Is(err, engine.ErrSessionBusy)` 成立。这样 session 层记 `busy`、宿主退回消息等处理都不必识别具体是哪个引擎或哪种措辞。驱动的 `TypeError` 事件如果已经是这种文案，写入 transcript 时也会被统一标上 `error_kind: busy`。

`Event` 增加 `Raw json.RawMessage`（`json:"-"`），只在实时回调里给宿主，不写入 transcript。

### 附着模式

`Dir` 为空时，CLI 走普通管道，随宿主退出，不写进程文件，不能接管。用途：

- Senate 的路由判定这类一次性调用。
- Windows。Senate daemon 支持 Windows，而 FIFO 和 flock 不支持。`engine` 必须能在 Windows 上编译并以附着模式运行；`cli`（托管 session）仍然只支持 macOS 和 Linux。

### 能力对齐

| 能力 | claude | codex | pi | agy |
|---|---|---|---|---|
| 运行中追加 | native：`--input-format stream-json`，stdin 走 FIFO | native：`turn/steer` | native：RPC `steer` | queued |
| 分叉 | `--fork-session`；`--resume-session-at M` 可在某条消息处分叉 | CLI ≥ 0.170.0：`thread/fork`，`lastTurnId` 保留该轮及之前上下文 | `--fork` | 无 |
| 系统提示词 | `--system-prompt` | 实现时核实 | `--system-prompt` | 无原生参数，写入 prompt 不算支持 |
| 无工具 | 实现时核实 Senate 现有参数 | Senate 的 judge 机制 | `--no-tools` 系列 | `--agent` 机制 |
| 下一轮换模型 | `--model` | `turn/start` 参数 | `--model`、`--thinking` | `--model`、`--effort` |

Senate 的 `SteerCapability` 已用真实 CLI 验证过 Claude 的 stream-json 追加（2026-10-21）。

Codex 的精确分叉点使用 `codex-turn:<原生 turn_id>`，不能把 oneAgent 托管轮次 ID 当成原生 ID。`thread/fork` 返回独立 thread ID 后才向新会话发送消息；失败时不回退为源会话的 `thread/resume`。桌面仅在已完成轮次的最终回复显示分支入口，因为原生接口的截止位置是整轮，无法精确截在同轮过程消息中间。稳定协议字段见 [Codex App Server](https://learn.chatgpt.com/docs/app-server#api-overview)，最低版本依据 0.170.0 的稳定 schema。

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

映射结果写进 `notice` 事件和 session 记录，所以看得到实际生效的档位。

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
| claude | 本机回环网关的 `/v1/models`，其次 `ANTHROPIC_DEFAULT_*_MODEL`，否则已知名称快照加别名 |

不猜模型 ID。CLI 接受别名和模糊匹配，所以运行时不校验，交给 CLI 报错。Claude 没有枚举接口：本机网关的列表优先，其次是 `ANTHROPIC_DEFAULT_*_MODEL` 指向的真实模型，都没有时用已知名称快照加别名。快照来自 multica（经 Senate），保留署名，宿主用它校验固定的完整模型 ID，不代表账号一定能用。

命令：

```sh
oneagent cli models pi [--json]
```

daemon 定期（10 分钟）刷新 CLI 列表和模型目录，写入本地库并上传，所以可以用 `oneagent cli list --remote --machine M` 查看其他机器。

### 采集 session 用的模型

| CLI | 模型 | 强度 |
|---|---|---|
| claude | assistant 消息的 `message.model` | 文件里没有 |
| codex | `turn_context.model` | `turn_context.effort` |
| pi | `model_change`、assistant 的 `model` | `thinking_level_change`、assistant 的 `thinkingLevel` |
| agy | 文件里没有 | 文件里没有 |

记录最新值，变化时写一条 `notice` 事件，这样切换历史也在 transcript 里。

### 切换

```sh
oneagent session send --model M --effort E S TEXT   # 这条消息起生效
oneagent session set --model M --effort E S         # 不发消息，下一轮起生效
oneagent session set --name N S                     # 改 oneagent 里的 session 名
```

- 切换写入 session 的 `meta.json`，之后每一轮都用新值，也会写入 `notice` 事件。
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
- **实现与上面的差别：** `events.offset` 列叫 `file_offset`（`offset` 是 SQL 关键字）；`sessions` 多一列 `excluded`，被排除的 session 只留路径和 stat，用来在文件变化前跳过它；`row_dirty` 是计数，uploader 只在计数没变时才清零，所以上传期间的改动不会丢；`cwd` 为空的行是占位（`SetOwner` 或托管状态先于文件被采集到），列表和上传都跳过它。`events` 多存 `output_bytes`、`is_error`、`summary`，Postgres 同样新增这三列，否则远程的默认视图分不出失败的工具调用。
- **旧状态：** 以前存下的 `idle`、`done` 读出来是 `completed`，`working`、`starting` 是 `in_progress`，`stopped` 是 `cancelled`，`waiting`、`interrupted`、`blocked` 是 `incomplete`（`store.NormalizeStatus`）。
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
daemon.Run(ctx, daemon.Options{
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
oneagent session list            # 托管 + 本地库采集到的运行中会话，最多 20 条；没有 daemon 时先增量采集
oneagent session list --all      # 所有状态，含已完成的（最多 100 条，--limit 调整）
oneagent session read claude:ID  # 读本地库里采集到的 session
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

## 9. 命令结构

```sh
oneagent new --engine E [--cwd DIR] [--model M] [--effort X] [--resume ID [--fork] [--fork-at MESSAGE|N] [--force]] [--name N] (TEXT | --prompt-file PATH)

oneagent attach [--terminal] [--bin PATH] S
oneagent session list [--all] [--managed] [--archived] [--cwd DIR] [--engine E] [--limit N] [--remote --machine M]
oneagent session archive|unarchive S
oneagent session search [--cwd DIR] [--engine E] [--limit N] [--remote --machine M] QUERY
oneagent session show S
oneagent session read [--after CURSOR] [--chat|--full|--raw] [--limit N] S
oneagent session follow [--all|--after CURSOR] [--chat|--full] [--json [--raw]] [--timeout 5m] S
oneagent session wait [--timeout 5m] S
oneagent session send [--model M] [--effort X] S TEXT
oneagent session set [--name N] [--model M] [--effort X] S
oneagent session stop S
oneagent session compact S

oneagent cli list [--all] [--check] [--remote --machine M]
oneagent cli install [--dry-run] NAME
oneagent cli upgrade [--dry-run] [NAME]
oneagent cli models NAME
oneagent cli usage [NAME]

oneagent daemon
oneagent sync
```

旧的顶层 `list`、`show`、`read`、`send`、`stop` 去掉，不留别名。`--machine` 的 `new` 和 `session send|stop|compact` 行为不变。宿主嵌入时把 `session` 当作普通子命令传给 `cli.Main`。

## 10. Session 状态

`session list` 始终显示工作目录和状态。托管和采集的 session 用同一套词：

| 状态 | 含义 | 托管 session | 采集的 session |
|---|---|---|---|
| `in_progress` | 执行中 | 这一轮在运行 | 最后是用户消息或未结束的工具调用，文件 10 分钟内有更新 |
| `incomplete` | 没跑完，可以继续 | 在等回答（`input_required`） | 等回答，或文件超过 10 分钟没有更新（`interrupted`） |
| `completed` | 这一轮完成 | 可以继续 `send` | 最后是这一轮的终态 |
| `failed` | 失败 | 有 | 文件里有失败终态 |
| `cancelled` | 已取消 | 有 | 无 |

采集的状态由驱动的 `ParseLine` 写入 `SessionMeta.State`（`open`、`asking`、`done`、`failed`），查询时结合文件时间得出。手动 session 只能从文件推断，所以 `in_progress` 和 `incomplete` 是推断结果，不是事实；`incomplete_reason` 说明是等回答还是被打断。

Codex 驱动将电脑操作工具的 `title` 用作步骤标题，把助手单独发送的 `::browser-complete` 解析为 `computer_complete` 通知。会话摘要把结束通知并入相邻的操作步骤，保留原始区间供展开查看，工具次数只统计实际调用。旧采集记录按需重放，用户消息中的示例保留原文。

## 11. CLI 管理

可选接口，驱动实现后 `cli install` 和 `cli upgrade` 才可用：

```go
type Installer interface {
    InstallCommand() []string  // argv
    UpgradeCommand() []string
    LatestVersion(ctx) (string, error)  // 查不到时返回错误，只影响 --check
}
```

| CLI | 安装 | 升级 | 最新版本 |
|---|---|---|---|
| claude | `curl -fsSL https://claude.ai/install.sh \| bash` | `claude update` | npm `@anthropic-ai/claude-code` |
| codex | `npm install -g @openai/codex` | `codex update` | npm `@openai/codex` |
| pi | `npm install -g @earendil-works/pi-coding-agent` | `pi update` | npm 同名包 |
| agy | `curl -fsSL https://antigravity.google/cli/install.sh \| bash` | 重新运行安装命令 | 无 |

- `cli list` 显示已安装的 CLI、版本、路径，不访问网络。`--all` 加上没安装的，并显示安装命令。`--check` 查最新版本。
- `install`、`upgrade` 先打印要执行的命令，`--dry-run` 只打印。输出直接接到终端。
- 缺少 npm 时报错并说明需要先装 Node，不替用户装。
- 升级不影响运行中的 session，下一轮才用新版本。
- Windows 上这组命令不可用，和 `cli` 包的平台范围一致。

## 12. Usage

可选接口，`Usage(ctx, bin, env) (Usage, error)`，返回套餐、若干额度窗口（名称、已用百分比、重置时间）和 CLI 的原文。

| CLI | 来源 |
|---|---|
| Claude Code | 通过 stream-json 发送 `get_usage` 控制请求，`skip_behaviors` 跳过本地会话扫描。读取 `rate_limits` 下的 5 小时、周和分模型窗口。仅在 CLI 明确不支持该请求时回退到本地 `/usage` 命令 |
| Codex | app-server 的 `account/rateLimits/read`，按实际窗口时长读取已用比例和重置时间 |
| Antigravity | 通过 `--help` 检测独立子命令，再用 `agy usage --output-format json` 读取模型组共享的额度。按 `(1 - remaining_fraction) × 100` 换算已用百分比。缺少独立子命令时提示升级，避免把斜杠命令发送给模型 |
| Pi、Grok | 当前驱动不提供订阅额度 |

`cli usage` 不带名字时列出所有已安装 CLI，某一家失败不影响其他家。

## 13. 压缩

可选接口，`Capabilities.Compact` 声明：

```go
type Compactor interface {
    Compact(ctx context.Context, req Request, sink Sink) (*Turn, error)  // Resume 必填
}
```

| CLI | 做法 |
|---|---|
| claude | `--resume ID`，prompt 是 `/compact`；确认 `compact_boundary` 和成功终态 |
| codex | `thread/resume` 后 `thread/compact/start` |
| pi | `--session ID --mode rpc`，发 `{"type":"compact"}` |
| agy | CLI 有 `/compact`，headless 未验证，先不声明支持 |

`session compact S` 是队列里的一种工作：这一轮在运行时排到它之后，不和用户消息并发。结果写入 `notice` 事件，能拿到时带上压缩前后的 token 数。没有原生 ID 时报错。

Senate 里的自动压缩策略（何时触发、journal、安全判断）留在 Senate，执行部分改为调用 `Compactor`。这部分代码刚在 `feature/agent-voice` 上改过（默认开启），迁移时以那个分支为准。

## 14. 只看有用的内容：采集和 read

实测：一个真实 Claude session 的 65 条事件共 250 KB，其中工具输出 71%、工具输入 24%，用户消息和回复只占 3%。一个 28 MB 的原生文件里，用户实际写的文字只有 95 KB。

### 采集时丢弃

这些不是对话内容，不进 transcript 和数据库。写在各驱动的 `ParseLine` 里，判断规则参考 AgentsView：

| CLI | 丢弃 |
|---|---|
| claude | `api-request*`、`attachment`、`file-history-snapshot`、`queue-operation`、`last-prompt`、`permission-mode`、`isMeta`；开头的 `<system-reminder>` 块；纯 `<command-*>`、`<local-command-*>` 包裹（`<command-name>` 还原成 `/name`） |
| codex | `<environment_context>`、`# AGENTS.md`、`<INSTRUCTIONS>`、`<skill>` 开头的注入消息；加密 reasoning |
| pi | `role: system` 的消息、`usage`、`custom`、`label` 条目 |
| agy | 只保留用户、模型文本和工具步骤 |

`<task-notification>`、“session continued from a summary”、`[Request interrupted` 这类不是用户写的，但影响理解过程，记为 `notice`。

### 采集时裁剪

由 `engine.Trim(Event)` 统一执行，规则对所有 CLI 相同。它是确定性的，接管时重放结果不变。托管 session 的 transcript 和本地库写入前都调用它。`Sink.Event` 的实时回调不裁剪，宿主自己决定。

| 内容 | 规则 |
|---|---|
| 工具输出，成功 | 超过 4 KiB 时，保留开头 2 KiB + 结尾 2 KiB |
| 工具输出，失败 | 超过 8 KiB 时，保留开头 2 KiB + 结尾 6 KiB，因为报错通常在最后 |
| 工具输入 | JSON 里超过 1 KiB 的字符串值，保留开头 512 字节 + 结尾 512 字节；键和结构不变，JSON 保持合法 |
| 图片和其他 base64 | 替换成 `[image, 123 KB]`，不保留内容 |
| 用户消息、回复、thinking | 超过 64 KiB 才裁剪，保留开头 48 KiB + 结尾 16 KiB |

- 中间替换成 `[... 7,343 bytes omitted ...]`（同时识别旧版的中文标记，避免重复裁剪）。切点落在 UTF-8 字符边界上，并尽量落在换行处。
- `OutputBytes` 记录裁剪前的大小，`IsError` 记录是否失败，`Summary` 是工具的一行摘要。
- 完整内容只留在 CLI 自己的文件里。本地库和数据库只存裁剪后的内容，CLI 清理旧文件后就找不回来。
- 规则以后调整时，只影响之后采集的内容，已入库的不重新处理。

### Summary

工具调用的一行摘要，由 `engine` 统一生成，新工具不认识时取第一个字符串参数：

| 工具 | Summary |
|---|---|
| Bash、shell | 命令第一行 |
| Read、Write、Edit | 文件路径 |
| Grep、Glob | 搜索内容和路径 |
| 其他 | 工具名 + 第一个字符串参数 |

### read 的三个视图

```sh
oneagent session read S            # 默认：对话和工具摘要
oneagent session read --chat S     # 只有对话
oneagent session read --full S     # 所有已存内容，含 thinking 和工具输入输出
```

默认视图把工具调用和结果合并成一行，失败才显示输出：

```text
11-05 01:48 user  实现阶段 A ...
11-05 01:48 tool  Bash  git log --oneline | head -10            ok  1.2 KB
11-05 01:48 tool  Read  docs/driver-and-sync.md                 ok  12 KB
11-05 01:50 tool  Bash  go test ./...                           failed  3.1 KB
                  --- FAIL: TestContract/codex ...
11-05 02:10 assistant  阶段 A 已完成并提交 ...
-- status=completed next_cursor=325121
```

`--json` 输出结构化事件，`--chat`、`--full` 同样生效，默认不含 `input`、`output` 和 `thinking`。这和以后 API 的响应一致。

### 不做

- 不按内容判断工具输出是否有用。
- 不做摘要，不调用模型。

## 15. 只记录，暂不实现

**harness 和模型解耦。** 参考 HarnessRouter：把“用哪个 CLI”和“用哪个模型、哪家供应商”分开配置，比如 `[models.fast]` 指定供应商、地址和模型 ID，由驱动转成各 CLI 的环境变量或参数（Claude 的 `ANTHROPIC_BASE_URL`、pi 的 `models.json`、Codex 的 `model_providers`）。这样同一个 CLI 可以换后端。优先级低，等这版用下来再说。

## 16. 分期

| 阶段 | 内容 | 验收 |
|---|---|---|
| A | Driver 接口、注册表、公共部件、契约测试；会话读取移入驱动；Request 和 Result 扩展；附着模式；Windows 能编译 | 现有测试和 smoke 通过；CI 加上 Windows 编译 |
| B | pi 驱动和会话读取 | 真实 pi 配本地假模型服务通过 smoke |
| C | 统一强度、模型目录、session 的模型记录、切换命令 | 换模型后下一轮生效，transcript 里能看到 |
| D | 本地库、collector、uploader、Sink、`sync`、`list --all`、`owner` | 断开 Postgres 后采集继续，恢复后补传，无重复 |
| E | Claude 的 stream-json 追加 | 真实 Claude 运行中 `send` 回执 `steered`；杀 worker 后接管仍通过 |
| H | 采集和 read 精简（第 14 节） | 真实 28 MB session 的存储量和默认 read 输出明显减少，对话内容不丢 |
| G | 命令分层（第 9 节）、状态（第 10 节）、CLI 管理（第 11 节）、Usage（第 12 节）、压缩（第 13 节） | 每个命令有测试；真实 Claude 上 `usage`、`compact` 可用 |
| F | Senate：Sink 和后台同步、驱动替换、原生压缩迁移 | 另行编译和测试，本机不构建 Senate |

## 17. 当前状态和待办（2026-11-05）

阶段 A 到 E、G、H 已完成，已在 `main`。阶段 F 进行中：Senate 的 `feature/agent-sessions` 接入了后台同步和归属标记，claude、codex、pi、agy 都切到了 oneAgent 驱动，模型目录除 agy 外仍用 Senate 自己的。

### 已验证

- 真实 Claude：`scripts/try.sh` 35 项全部通过，`scripts/smoke.sh`、运行中追加（包括杀掉 worker 后）、`compact`、`usage` 都通过。
- 真实 pi 1.5.0 配本地假模型：smoke 8 项全部通过。
- CI 在 `bae37d3` 上通过：ubuntu、macOS、Postgres。

### 留住连接做压缩（Hold）

`Request.Hold` 让 CLI 在这一轮的结果发出后继续活着，`Turn.Held` 提供 `Boundary`、`Compact`、`Close`。这样宿主可以在同一个连接上压缩，而不是另起一轮 `--resume`。声明了 `Compact` 的驱动可用（附着和托管模式都一样），`NoTools` 和 `Fork` 都拒绝。托管 session 用 finalizer 暴露它；见 design.md 第 5 节。

- 分工：要不要压缩（阈值、冷却、记忆门禁、账本）是宿主的；怎么压缩、怎么确认生命周期在 `engine/*_hold.go`，从 Senate 的 `*_compact.go` 迁来。
- 结果发出之后的输出不再进 `Sink`。
- `Request.ExtraArgs` 给驱动在内部使用（Claude 的 `--system-prompt-snapshot`、pi 的 `--extension`），`RunParams`/`SendParams` 不开放，也不进跨机器命令。

### 待决定

Senate 的 `docs/design/oneagent-driver.md`（#73）基于旧版 oneAgent，有三处和本文不同，还没有定：

| 问题 | #73 | 本文 | 建议 |
|---|---|---|---|
| 请求了不支持的思考强度 | 报错，不降级 | 就近映射，只有 `off` 不支持时报错 | 保持映射；Senate 想严格时先查 `Capabilities` 再拒绝 |
| 先切哪个引擎 | claude + worker，run events 逐字段对比验收 | 先切 agy，claude 最后切 | 先切 agy；切 claude 时用 #73 的对比验收 |
| Senate 模式下的采集 | 关闭或只留本地缓存，run events 是唯一账本 | 开启，Senate 驱动的 session 只传元数据 | 按本文，这样手动 session 也能看到 |

另外还要决定：

- Senate 的路由判定 session 是否标记归属。现在开启采集后，它们会当作普通 session 上传。

### 没有验证

- 真实 Codex（这台机器没有登录）和真实 agy（没有安装），都只用假 CLI 测过。
- 真实模型下的 pi。
- 真实 Windows（只编译过）和两台真实机器。
- 真正执行 `cli install` 和 `cli upgrade`（只跑过 `--dry-run`）。

### 待办

1. 用真实 CLI 验证 Hold 下的压缩：只用假 CLI 测过。
2. 把本文合回 `docs/design.md`。

### 只记录，暂不做

- harness 和模型解耦（第 15 节）。
- #73 里的 `Request.MCP`：把 Senate 的工具面通过 MCP 传给 CLI，取代 shim 和 IPC。改动大，驱动切完后单独做。
- #73 里的切换语义：换模型不能沿用原会话时，封存旧会话再另起一个。驱动通过 `Capabilities` 暴露，封存逻辑在 Senate 实现。
- `session search --remote` 的查询下推：`searchRemote` 不带 limit 调 `SearchSessions`，取回全部结果再截断，而且 SQL 要逐条扫描事件正文和工具输出。数据量大时再改成在 SQL 里加 `LIMIT` 并单独计数，等开始考虑 remote 时一起看。
