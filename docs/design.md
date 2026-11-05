# oneAgent 设计

状态：阶段 1 到 3 已写完。Claude Code 已用真实 CLI 和本地 Postgres 验证；Codex、agy 只用假 CLI 测过，真实多机尚未验证。验证方法见 README。日期：2026-11-04。

一个二进制同时负责管理和采集：用一套命令启动 Claude、Codex、agy，采集本机 session，由 daemon 写入远程数据库，CLI 查询本机或远程。它是独立工具，代码不依赖 Senate；Senate 通过它的命令或 API 使用它。

原则：这里没有创新点，能复制就不重写。不 fork 整个项目，也不依赖 AgentsView 或 herdr 的运行时。

## 1. 结构

```text
oneagent new / session list|show|read|follow|wait|send|stop
    │ 读写状态目录，运行中的 session 走 unix socket
    ▼
worker（每个运行中的 session 一个进程）   一轮接一轮地跑 CLI，队列空了就退出

oneagent daemon（每台机器一个）           同步 session、采集原生会话、执行跨机器命令
    │ 机器主动连接
    ▼
Postgres                                 多机共享的数据库；CLI 用 --remote 直接查询
```

托管 session 不放在 daemon 里，这样 daemon 重启或升级不影响运行中的任务，只用 CLI 时也不需要先启动 daemon。空闲 session 没有进程，只有磁盘上的文件。

### worker 被杀后的接管

CLI 和 worker 之间没有会随 worker 消失的管道：CLI 在独立进程组里运行，stdout、stderr 写到文件，Claude 的 prompt 也来自文件。Codex 的 stdin 是一个 CLI 自己也持有写端的 FIFO，所以 worker 消失不会造成 EOF，新 worker 打开 FIFO 就能继续通信。

- 任何查看 session 的命令（`list`、`show`、`read`）发现 worker 已死、还有未完成的工作，就启动新 worker。文件锁保证只有一个 worker 生效。
- 新 worker 从头重读这一轮的 CLI 输出，重建解析状态，并跳过 transcript 里已有的事件。解析是确定的，所以事件序号对得上，不重复也不丢。
- CLI 已经结束时同样处理：把剩下的输出读完，得出这一轮的结果。接管的进程拿不到退出码，只看输出里的终态。
- `stop` 在没有 worker 时直接结束记录的进程组。用启动时间核对进程身份，避免 PID 被复用后误杀。
- worker 收到任何信号都不会停止 CLI。结束任务只能用 `stop`。

## 2. 代码来源

| 部分 | 来源 | 方式 |
|---|---|---|
| 状态目录、socket 路径 | Senate `runner/state.go` | 复制 |
| Codex | Senate `daemon/engine/codex_appserver.go` | 复制并精简 |
| agy | Senate `daemon/engine/external_stream.go` | 复制并精简 |
| Claude | 无 | 按 stream-json 格式新写，不带 multica 代码 |
| 进程管理、stderr 尾部、行读取 | 无 | 新写，理由同上 |
| 读取原生会话 | 无 | 每家一个小读取器，格式对照 AgentsView `internal/parser`（MIT）及其测试样本，没有复制代码 |

herdr 没有需要复制的代码。它的屏幕识别和 hook 都不采用。

### 为什么没有复制 AgentsView 的解析器

它的解析器和 provider、定价、导出、SQLite 耦合很深，还要处理分叉、压缩等我们用不到的情况。我们只需要元数据和逐条内容，三家又都是只追加的 JSONL，所以手写更小，也更容易维护。代价是 CLI 改格式时要自己跟进。

### 不复制 multica

multica 不是纯 Apache-2.0，附加条款限制托管服务和商业嵌入，并要求保留署名。Senate 里标注来自 multica 的文件都没有复制过来。

## 3. Session 模型

- 本地 ID：24 位十六进制。跨机器地址是 `machine:id`。
- `native_id`：CLI 自己的会话 ID，续聊时使用。
- `status`：
  - 托管 session：`in_progress`、`completed`、`failed`、`incomplete`、`cancelled`。内部用 `phase: starting` 区分“worker 还没接手”，对协议仍是 `in_progress`。`cancelled` 不能再 `send`。终态不会再被 `stop` 改写。
  - 非托管 session（阶段 2）：`active`（归档 10 分钟内有更新）、`quiet`，不声称它正在工作。
- `resumed_from`：接管时记录来源 session。接管就是新开一个托管 session。

判断 worker 是否存活靠它持有的文件锁：进程一死，内核就释放锁，不会被残留的 PID 或 socket 误导。

## 4. 采集与过滤（阶段 2）

```toml
[database]
url = "postgres://..."

[collect]
exclude_dirs = ["~/private"]       # 不索引、不入库
```

- 采集读 CLI 自己的会话文件，不区分 session 由谁启动：Claude 的 `projects/*/*.jsonl`，Codex 的 `sessions`、`archived_sessions`（含 `.jsonl.zst`），agy 的 `brain/<id>/.system_generated/logs/transcript.jsonl`。
- 按 realpath 和目录边界匹配 `cwd`。`cwd` 未知时不入库。排除规则后加的，下次文件变化时删除已入库的数据。
- 进度按文件字节偏移记录，提交成功后才前进；事件以（机器、引擎、原生 ID、偏移、序号）为键，重传不重复。

## 4.1 安全

- 开启 `[remote] accept_commands` 后，能写数据库的人就能在这台机器上免审批运行 agent。默认关闭。跨机器命令只接受结构化字段，不能指定二进制或任意参数。
- 数据库里是完整的会话内容，可能含代码和密钥。
- 配置文件里的数据库账号，同一用户下运行的 agent 也读得到。环境变量 `ONEAGENT_*` 不会传给 agent，文件做不到这一点。

## 5. 命令

`new` 只拉起并打印 ID；看过程和等结果是独立的 `session follow` / `session wait`。讨论过程见 [cli-redesign.md](cli-redesign.md)。

```sh
new --engine claude|codex|agy [--cwd DIR] [--model M] [--effort E] [--resume ID [--force]] [--name NAME]
    [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)
session list
session show S
session read [--after CURSOR] [--chat|--full|--raw] [--limit N] S
session follow [--all|--after CURSOR] [--chat|--full] [--json [--raw]] [--timeout 5m] S
session wait [--timeout 5m] S
session send S TEXT
session stop S
daemon
```

跨机器：`session list`、`show`、`read` 加 `--remote` 查数据库，S 写成 `machine:engine:native_id`；`new`、`session send`、`session stop` 加 `--machine M` 由对方 daemon 执行，S 是 `managed_id`。手动启动的 session 要接管，用 `new --machine M --resume NATIVE_ID`。

全部支持 `--json` 和 `--state-dir`。选项可写在位置参数之前或之后；`new` 在第一个位置参数处停止解析，文本以 `-` 开头时放在 `--` 之后；`send` 的选项写在 S 之前，S 之后都是消息。

- `read` 返回 `next_cursor`，下次传给 `--after` 只取新内容。
- `send` 的回执说明实际发生了什么：`steered`（注入当前这一轮，只有 Codex 支持）、`queued`（当前这一轮结束后执行）、`started`（session 原本空闲，开始新一轮）。
- `--resume` 遇到本工具正在运行的同一原生 session 时拒绝。手动启动的 session 只能靠猜：它的会话文件 2 分钟内有写入就拒绝，确认后加 `--force`。

`--effort` 是统一的思考强度：`low`、`medium`、`high`、`xhigh`、`max`，不写就用 CLI 的默认值，整个 session 的每一轮都生效。Codex 没有 `max`，按 `xhigh` 运行。

## 5.1 嵌入其他程序

oneAgent 也是一个 Go 库，模块是 `github.com/AllenXu93/oneAgent`：

- 拉起：宿主把子命令的参数交给 `cli.Main(args, stdout, stderr)`，并设置 `cli.SelfArgs`，让 worker 能回到宿主的这个子命令。
- 采集：宿主在常驻进程里调用 `daemon.Run(ctx, daemon.Options{...})`。`Sink` 是宿主对 `store.Sink` 的实现，比如把数据发给自己的服务端，这样机器不用直连数据库；只有同时实现 `store.CommandSource`，才能开启 `accept_commands`。`WorkerArgs` 是宿主回到自己这个子命令的参数，和 `cli.SelfArgs` 加 `__worker` 一致。库不依赖数据库驱动：Postgres 在 `store/postgres`，由 `oneagent` 命令接入。
- 分层：命令的逻辑在 `session`（托管 session 和 worker）、`fleet`（`--remote`、`--machine`）、`daemon`，`cli` 只解析参数和打印。`internal/layers` 的测试检查依赖方向。

## 6. 审批

第一版全程免审批（Claude `bypassPermissions`，Codex `approvalPolicy: never`，agy `--dangerously-skip-permissions`）。

留的口子：

- `new --approval` 目前只接受 `bypass`。
- `status` 预留 `blocked`。
- 审批以可选能力接入引擎，和 `Turn.Steer` 一样，不改 `Driver` 接口。Codex 发来的未处理请求已经会写入 transcript 并回错误，不会静默卡住。

## 7. 待处理

1. **阶段 1 未运行验证：** 代码和测试都还没有编译运行过，也没有对真实的三个 CLI 跑过。
2. **agy 运行中追加输入：** Senate 的 agy 有输入流模式，目前没有带过来，`send` 排队到下一轮。
3. **接管的边界：** worker 恰好死在 CLI 启动后、PID 落盘前，这个 CLI 无法被找到，这一轮会重跑。Codex 如果在发出 `turn/start` 之前被杀，这一轮失败，需要重新 `send`。
4. **Codex 结束方式：** 由于 stdin 不会 EOF，这一轮完成 1 秒后用 SIGTERM 结束 app-server，需要用真实 CLI 确认会话已完整落盘，下一轮能续上。
5. **运行中的手动 session：** `--resume` 靠文件写入时间判断，长时间思考、没有写入的 session 判断不出来，同时写入可能造成冲突。
6. **agy 覆盖范围：** 只采集有 brain transcript 的会话；只有加密流或 SQLite 的会话采集不到。
7. **Claude 子 agent：** `subagents/` 下的文件没有采集。
8. **许可：** oneAgent 不开源。参考或复制的 multica 代码保留其许可要求的署名；如果用途变成托管服务或商业嵌入，要重新确认它的限制。
9. **内部协议：** 资源、操作、不变量见 [protocol.md](protocol.md)；CLI 是它的投影。与 UHP 的一致性、保留的扩展和实施顺序见 [uhp-alignment.md](uhp-alignment.md)。`turn_id` 已落地（每轮一个 ID，事件与读取结果都带）；状态词表、错误码、版本号、幂等键尚未实现。

## 8. 分期

一期范围：Codex、Claude、agy 三个引擎；session 管理；多机；采集到远程数据库。

已确认的做法：

- 每台机器跑 `oneagent daemon`，直连同一个 Postgres，不单独做服务端，也不开入站端口。
- 采集不区分 session 由谁启动：只要是这台机器上 agent CLI 的 session 都入库，只有 `exclude_dirs` 里的目录除外。
- 查询：`list`、`show`、`read` 加 `--remote` 直接查数据库。
- 跨机器操作：`new`、`send`、`stop` 加 `--machine M`，把命令写进数据库，由目标机器的 daemon 取走并在本机执行。
- 数据按机器隔离：主键带 `machine`，事件幂等写入，断网重连后重传不会重复。

| 阶段 | 内容 | 验收 |
|---|---|---|
| 1 | 本机六个命令、三个引擎、worker 接管 | 三个引擎都能启动、查状态、读内容、续聊；杀掉 worker 后能接管 |
| 2 | 采集三家 CLI 的原生 session，daemon 写入 Postgres，`--remote` 查询 | 手动和 `oneagent` 启动的 session 都能从两台真实机器查到；被排除的不进数据库；断网重连后不丢不重 |
| 3 | `--machine` 跨机器 `new`、`send`、`stop` | 从 A 机在 B 机启动、追加、停止 session |

一期之后：Senate 接入、权限、客户端查看和接管。
