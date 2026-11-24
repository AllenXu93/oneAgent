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
  - 托管 session：`in_progress`、`held`、`completed`、`failed`、`incomplete`、`cancelled`。内部用 `phase: starting` 区分“worker 还没接手”，对协议仍是 `in_progress`；`held` 表示一轮结果已出、CLI 在等宿主 finalizer，处理完回到 `completed`。`cancelled` 不能再 `send`。终态不会再被 `stop` 改写。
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

## 4.1 用量与计价

转录里带 token 用量（协议见 [protocol.md](protocol.md) 1.4）：Claude 的每条 assistant 消息自带一次 API 调用的计数，挂在该消息的第一个事件上（托管 session 的 stream-json 同样）；Codex 的计数在 `token_count` 行里（`last_token_usage` 是单次调用、`total_token_usage` 是累计取差分），单独成 `usage` 事件，同一快照重复上报只记一次，跨轮询续读靠 `SessionMeta.UsageLast` 去重；累计总量用 `UsageTotalLast` 记基线，`UsagePending` 记上个总量之后已按单次计入的用量（下一个总量里包含它，取差分时减掉），所以同一个文件先报单次、后报累计也不会重复计数。Codex 的 `input_tokens` 包含缓存命中，解析时减出未缓存部分记 `input`、缓存部分记 `cache_read`，与 multica 一致。agy 的 transcript 没有计数，不产生 `usage`。远端事件的用量存在 events 表新增的 `model`、`input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens` 列里。

计价在 `pricing` 包：一张静态价格表（每模型 input / cache_read / cache_write / output 的每百万 token 美元标价，来自厂商价格页）+ 模型名归一化（小写、去 provider 前缀和日期快照后缀、Codex 的下划线拼写）+ 别名正则。参考 multica 的静态表做法；AgentsView 把价格目录同步进数据库并支持分档计价，更准但需要一个库，我们没有采纳。成本在读取时按事件求和，不写入数据库——价格表更新对存量数据追溯生效。`session read` 页脚按模型汇总 token 并给出估价；没有价格行的模型记为 unpriced，tokens 照算、不猜价。

已知边界：这是列表价估计，不含厂商的计费策略（优先级档、长上下文加阶、订阅窗口）；Codex 的 cache-write token 按 input 价计（OpenAI 新 SKU 的 1.25x 未单独算，与 multica 相同）；turn_context 的 `"summary":"auto"` 字符串曾导致整行解析失败、丢掉 model 和 cwd，已按两种形态兼容解码。

## 4.2 托管 session 的转录

托管 session 有两条互不相交的记录通路，它们不是同一份数据的两次采集：

| 通路 | 写什么 | 谁来写 |
|---|---|---|
| worker | `$STATE_DIR/<id>/events.jsonl` | 每个正在跑的 session 一个 worker，解析 CLI 的 stdout 实时追加 |
| collector | `$STATE_DIR/oneagent.db`，再由 daemon 上传 | 每台机器一个 daemon，读 CLI 自己写的会话文件 |

worker 写 `events.jsonl`，collector 从 CLI 的原生文件写 SQLite。daemon 的会话服务读取两者，将可确认的重复事件映射到同一个 SQLite 续读位置。本机 CLI 和桌面端通过 daemon 读取该会话视图。共享库仍由 uploader 从采集表同步。

采集完成后，daemon 在 worker 退出时回收日志中连续的已完成轮次。回收要求每条事件已进入统一记录，并且每条用户消息和助手回复都有原生采集对应项。原字节压缩写入 SQLite 后，daemon 才原子替换文件前缀。旧字节游标通过归档继续读取，统一游标沿用原事件序号。worker 接管只检查未回收的文件尾部。

worker 这份不能由 collector 替代，因为它记录的是采集拿不到的东西：

- 实时事件流：`follow` / `wait` 不必等 5 秒轮询和 CLI 落盘。
- turn 语义：`turn_id`、`seq`、队列；worker 被杀后靠确定性的 `seq` 跳过已写事件来接管。
- 合成事件：模型 / effort 切换、导入标记、被丢弃的队列、turn 错误，原生文件里没有。
- CLI 的终态：最终回复、退出错误、会话 ID 无效等，来自进程状态而不是文件内容。
- 不依赖 daemon，也不依赖 CLI 的文件格式：只用 CLI 时托管会话仍然可读。

代价与已知边界：

- 双份存储，可能分叉：远端转录没有合成事件。`--remote` 读到的托管 session 内容来自原生文件，不是 worker 那份。
- 列表和搜索按 `(engine, native_id)` 关联托管运行和采集行。`conversation_id` 跟随对话，`managed_id` 标识当前托管运行。正文服务按会话 ID 读取历史和实时事件，兼容旧托管 ID。
- fork 在新原生 ID 落盘前 `native_id` 为空，列表可能短暂同时出现托管行和采集行，ID 记录后自动合并。
- 两个托管 session 先后 `--resume` 同一个原生 ID 时，列表只剩一行（较新的托管行覆盖较旧的），旧 session 仍可按 ID 读取。
- `exclude_dirs` 只删除采集副本；`events.jsonl` 保留，所以本地仍可读，远端不可见。

两边的工具输出都按同一规则裁剪，完整内容留在 CLI 自己的文件里。`turns/<n>/` 每轮用完即删，socket 存在 runtime 目录，二者都不是转录的一部分。

轮次结果另写在 `$STATE_DIR/<id>/turns.jsonl`，只保留最近 200 轮。它不是转录：collector 不采集，也不上传，只供宿主按轮次 ID 读取最终回复、实际模型和错误种类。

## 4.3 安全

- 开启 `[remote] accept_commands` 后，能写数据库的人就能在这台机器上免审批运行 agent。默认关闭。跨机器命令只接受结构化字段，不能指定二进制或任意参数。
- 数据库里是完整的会话内容，可能含代码和密钥。
- 配置文件里的数据库账号，同一用户下运行的 agent 也读得到。环境变量 `ONEAGENT_*` 不会传给 agent，文件做不到这一点。
- `--env` 的值写在 session 的 `metadata.json` 里（目录 0700、文件 0600），和消费者同一用户即可读；CLI 的输出和 `--json` 不回显这些值。

## 5. 命令

`new` 只拉起并打印 ID；看过程和等结果是独立的 `session follow` / `session wait`。讨论过程见 [cli-redesign.md](cli-redesign.md)。

```sh
new --engine claude|codex|agy [--cwd DIR] [--model M] [--effort E] [--env K=V]... [--resume ID [--force]]
    [--name NAME] [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)
session list
session show S
session read [--after CURSOR] [--chat|--full|--raw] [--limit N] S
session follow [--all|--after CURSOR] [--chat|--full] [--json [--raw]] [--timeout 5m] S
session wait [--timeout 5m] S
session send [--model M] [--effort E] [--env K=V]... S TEXT
session stop S
daemon
```

跨机器：`session list`、`show`、`read` 加 `--remote` 查数据库，S 写成 `machine:engine:native_id`；`new`、`session send`、`session stop` 加 `--machine M` 由对方 daemon 执行，S 是 `managed_id`。手动启动的 session 要接管，用 `new --machine M --resume NATIVE_ID`。

全部支持 `--json` 和 `--state-dir`。选项可写在位置参数之前或之后；`new` 在第一个位置参数处停止解析，文本以 `-` 开头时放在 `--` 之后；`send` 的选项写在 S 之前，S 之后都是消息。

- `read` 返回 `next_cursor`，下次传给 `--after` 只取新内容。
- `send` 的回执说明实际发生了什么：`steered`（注入当前这一轮）、`queued`（当前这一轮结束后执行，例如带了 `--model`、`--effort` 或 `--env`）、`started`（session 原本空闲，开始新一轮）、`done`（重试的消息，这一轮已经跑完，没有再排队）。`SendResult.Mode` 只有这四个值。
- `--resume` 遇到本工具正在运行的同一原生 session 时拒绝。手动启动的 session 只能靠猜：它的会话文件 2 分钟内有写入就拒绝，确认后加 `--force`。

`--effort` 是统一的思考强度：`low`、`medium`、`high`、`xhigh`、`max`，不写就用 CLI 的默认值，整个 session 的每一轮都生效。Codex 没有 `max`，按 `xhigh` 运行。

`--env K=V` 给 CLI 进程加环境变量，可重复。`new` 上的是 session 每一轮的基准（`session.env`），`send` 上的只作用于这一条消息开始的那一轮（`job.env`），同名时它覆盖 session 的值，下一轮又回到 session 的值。worker 每轮按 `进程环境 → session.env → job.env` 合并后交给 CLI（`engine.MergeEnv`）。`send --env` 不会 steer：running 的进程改不了环境，所以它排队，回执是 `queued`。环境不经过数据库，`--machine` 拒绝 `--env`。turn 一旦开始，它的 env 记在 `active.env` 里，接管的 worker 沿用它。session 的完整环境只在本机，`--json` 输出会去掉这些值。

### 轮次、取消和标签

一条消息是一轮。`Manager.Run` 和 `Manager.Send` 都返回这条消息对应的轮次 ID：`Run` 在返回的 `Session.TurnID` 上，`Send` 在 `SendResult.TurnID` 上。消息被注入正在跑的一轮（`steered`）时，返回的就是那一轮，宿主据此知道自己的消息落在哪。

`Manager.Turn(ctx, id, turnID)` 读一轮的结果：状态（`in_progress`、`held`、`completed`、`failed`、`incomplete`、`cancelled`）、最终回复（`engine.Result.Output`）、原生 session ID、实际模型和 effort、错误种类（`session_invalid`、`interrupted`、`timeout` 和其他）。结果由 worker 在报告这一轮结束之前写入 `<state>/<id>/turns.jsonl`，宿主重启后仍能读到，只保留最近 200 轮。worker 被杀时由接管的 worker 写入，轮次 ID 不变。

`Manager.WaitTurn(ctx, id, turnID)` 阻塞到这一轮写完结果再返回，省得每个宿主自己写轮询循环。ctx 结束时只停止等待，这一轮照常运行。

`Manager.Cancel(ctx, id, turnID)` 只结束一轮：结束这一轮的进程，结果记为 `cancelled`，session 回到能接消息的状态，队列里后面的轮次照常执行。这和 `Stop` 不同：`Stop` 把整个 session 标成 `cancelled`，之后不能 `send`。取消的是队列里的轮次时，它被移出队列、不再运行。没有 worker 时直接结束记录在 `active.proc` 里的进程组，再按队列拉起 worker。

每轮可以带 `Deadline`（`RunParams.Turn` 给第一轮，`SendParams.Turn` 给这条消息的轮次）。到点后由 worker 自己中断这一轮，宿主不在也一样；结果记为 `incomplete`、错误种类 `timeout`，session 状态也是 `incomplete`、原因 `timeout`，仍可继续 `send`。截止时间存在队列的 job 里，排队的轮次从发送时刻算起，接管 worker 沿用它。

标签（`Labels`）是宿主自己的键值对，oneagent 不解释：`RunParams.Settings.Labels` 创建时设置，`SetParams.Labels` 修改（空值删除），`ListOptions.Labels` 全部匹配才返回。标签随 session 元数据保存在本机，不经过数据库，`--machine` 拒绝。`session list` 显示 `LABELS` 列并接受 `--label`。

轮次也有自己的标签（`RunParams.Turn.Labels`、`SendParams.Turn.Labels`），只属于这条消息的那一轮：存进 `Job`、`ActiveTurn` 和 `TurnResult`，`Turn`/`WaitTurn` 返回时带上。长期 session 跨多个宿主 dispatch 时，宿主靠它从 oneAgent 的状态找回"哪一轮属于哪个 dispatch"，接管后也在。带轮次标签的消息不改写正在跑的进程，所以它单独成轮（`queued`），和带图片、带环境变量的消息一样。

参数按"属于 session"还是"属于这一轮"分成两个类型，再加字段时只改一个：

- `SessionSettings`：`Model`、`Effort`、`SystemPrompt`、`NoTools`、`ToolTimeout`、`Degrade`、`Env`、`Labels`。`RunParams.Settings` 给出初值；`SendParams.Change` 是一个指针字段的 `SettingsChange`（字段是 `nil` 表示不改变，指向空字符串表示清空），从这条消息起生效，`Send` 之后消息单独成轮。`ToolTimeout` 是 CLI 自带工具的默认超时（目前由 pi 的驱动落成扩展），`Degrade` 让不支持系统提示词或图片的驱动改成把它们放进 prompt，而不是拒绝。
- `TurnSpec`：`Prompt`、`Images`、`Env`（覆盖 session 的同名变量）、`Labels`（轮次标签）、`Deadline`、`Finalizer`、`FinalizerTTL`。`RunParams.Turn` 是第一条消息，`SendParams.Turn` 是这一条。`TurnSpec.Steerable()` 判断它能否并进正在跑的一轮，`Manager.Send` 和 `worker.input` 用的是同一个判断。

`Job` 和 `ActiveTurn` 直接内嵌 `TurnSpec`，JSON 字段不变。`Run` 和 `Send` 把 settings 和 turn 拼成 `engine.Request` 后调用 `engine.Check`，和驱动的 `Start` 用的是同一个检查函数，所以"Manager 接受、Start 拒绝"不会出现；Manager 自己只检查标签格式、TTL、路径这类 session 层的东西。

### 一轮结束后等宿主处理（Finalizer）

有些事要在一轮结束后、CLI 还在的时候做，比如压缩上下文。`RunParams`/`SendParams` 的 `Finalizer` 给这件事起个名字（如 `senate/compact`），`FinalizerTTL` 是等宿主的上限，默认 `DefaultFinalizerTTL`（10 分钟）。带 finalizer 的消息单独成轮。

规则和 Kubernetes 的 finalizer 一样：不通知宿主发生了什么，而是把没做完的事记在状态里。

- 结果出来后 worker 不回收 CLI：session 状态是 `held`，`TurnResult.Finalizer` 记为 `{Name, State: "held"}`，CLI 在同一个连接上等宿主。
- 对账：`Manager.Pending(ctx, PendingOptions{Finalizer, Labels})` 列出所有等宿主处理的轮次，可以按 finalizer 名和轮次标签过滤。`IncludeExpired` 还把已经过期的轮次一起返回。它以状态为准：宿主重启、错过通知、同时跑两个进程，拿到的都是同一批；谁先处理都行。
- 处理：`HeldTurn.Boundary` 读 CLI 的边界，`Compact` 在同一连接上压缩并把记录存进这一轮的 `TurnResult.Compact`，`Release` 直接放走 CLI。两者都会摘掉 finalizer，`State` 变成 `done`；重复调用不报错，返回已保存的记录。
- 到期兜底：TTL 到了宿主还没处理，worker 自己结束 CLI，把 `TurnResult.Finalizer.State` 记为 `expired`。宿主用 `IncludeExpired` 对账拿到这一轮：CLI 已经不在了，`Compact` 改成给 session 排一轮压缩（和 `Manager.Compact` 一样），完成后把状态改成 `done` 并写上这次的 `Compact` 记录；`Release` 只把状态改成 `done`。宿主对账循环对 `held` 和 `expired` 只有一种写法：`Pending` 拿到就处理，处理完它就不再出现。托管会话结束后也查得到，因为依据是 `turns.jsonl` 里的结果，不是 session 的 `Active`。
- 过期后的压缩也只生效一次：`Compact` 先在这条结果的文件锁里把状态改成 `compacting`，并把排出的压缩轮 ID 写进 `Finalizer.CompactTurn`，锁外再排压缩轮（排压缩轮可能要走 worker 的 socket，不能占着 `turns.lock`）。第二个宿主、或者等到一半重启的宿主看到这个 ID，等的是同一轮，不会再排；排之前崩溃的话，下一个宿主发现 `compacting` 的 ID 既不在队列也没有结果，就用同一个 ID 重排，`enqueue` 和 worker 都按轮次 ID 去重。ctx 在等待期间结束时状态保留，下次 `Compact` 接着等。`Pending(IncludeExpired)` 同样返回 `compacting` 的轮次。
- 接管：worker 被杀时，接管的 worker 如果还能接上 CLI，就继续 hold 到原来的 `HeldUntil`；接不上就记为 `expired`。
- `Notify(ctx)` 返回一个 channel，有待处理轮次变化时收到信号，只是让对账循环不用一直轮询；信号丢了不影响正确性。ctx 结束时监视 goroutine 退出，之后再用时传新的 ctx 会重新启动。
- oneAgent 不知道 finalizer 要做什么，只负责"宿主没摘掉之前不回收"。以后写记忆、上传产物等，换一个名字即可。

`Options.OnTurnEnd` 那样的事件式 hook 不做：事件只发生一次，宿主当时不在就永远错过。

## 5.1 嵌入其他程序

oneAgent 也是一个 Go 库，模块是 `github.com/AllenXu93/oneAgent`：

- 拉起：宿主在 `main` 的第一行调用 `session.ServeWorkerIfRequested()`，然后才解析自己的参数；worker 重新执行的是宿主自己的二进制，靠这个入口回到 `session.ServeWorker`。它处理完直接退出进程。这是 `session` 唯一读 `os.Args`、调用 `os.Exit` 的文件。
- 采集：宿主在常驻进程里调用 `daemon.Run(ctx, daemon.Options{...})`。`Sink` 是宿主对 `store.Sink` 的实现，比如把数据发给自己的服务端，这样机器不用直连数据库；只有同时实现 `store.CommandSource`，才能开启 `accept_commands`。库不依赖数据库驱动：Postgres 在 `store/postgres`，由 `oneagent` 命令接入。
- 分层：命令的逻辑在 `session`（托管 session 和 worker）、`fleet`（`--remote`、`--machine`）、`daemon`，`cli` 只解析参数和打印。`internal/layers` 的测试检查依赖方向。

## 6. 审批

第一版全程免审批（Claude `bypassPermissions`，Codex `approvalPolicy: never`，agy `--dangerously-skip-permissions`）。

留的口子：

- `new --approval` 目前只接受 `bypass`。
- `status` 预留 `blocked`。
- 审批以可选能力接入引擎，和 `Turn.Steer` 一样，不改 `Driver` 接口。Codex 发来的未处理请求已经会写入 transcript 并回错误，不会静默卡住。

## 7. 待处理

1. **阶段 1 未运行验证：** 代码和测试都还没有编译运行过，也没有对真实的三个 CLI 跑过。
2. **agy 运行中追加输入：** 普通会话通过 `agy acp` 向运行中的轮次追加消息。无工具模式和 ACP 无法配置的请求使用 `agy --print`，补充消息排队到下一轮。
3. **接管的边界：** worker 恰好死在 CLI 启动后、PID 落盘前，这个 CLI 无法被找到，这一轮会重跑。Codex 如果在发出 `turn/start` 之前被杀，这一轮失败，需要重新 `send`。
4. **Codex 结束方式：** 由于 stdin 不会 EOF，这一轮完成 1 秒后用 SIGTERM 结束 app-server，需要用真实 CLI 确认会话已完整落盘，下一轮能续上。
5. **运行中的手动 session：** `--resume` 靠文件写入时间判断，长时间思考、没有写入的 session 判断不出来，同时写入可能造成冲突。
6. **agy 覆盖范围：** 只采集有 brain transcript 的会话；只有加密流或 SQLite 的会话采集不到。
7. **Claude 子 agent：** `subagents/` 下的文件没有采集。
8. **许可：** oneAgent 不开源。参考或复制的 multica 代码保留其许可要求的署名；如果用途变成托管服务或商业嵌入，要重新确认它的限制。
9. **内部协议：** 资源、操作、不变量见 [protocol.md](protocol.md)；CLI 是它的投影。与 UHP 的一致性、保留的扩展和实施顺序见 [uhp-alignment.md](uhp-alignment.md)。`turn_id` 已落地（每轮一个 ID，事件与读取结果都带）；状态词表、错误码、版本号、幂等键尚未实现。
10. **计价只有当前价：** 成本按读取时的价格表现算，改价对全部历史追溯生效。后续若成本要落库做汇总（fleet 用量报表），按 multica 的做法在入库时算、改价后用带**水位线**的 backfill 只重算水位之后的桶，而不是全量重算；要复现历史账单则需要价格行带生效时间段（AgentsView 按用量的 `ts` 选价，只有 Google 的价格文档带生效日期）。
11. **厂商权威成本未接：** 用量事件只存 token 数。xAI 已在 usage 里上报 `costUsdTicks`（1e-10 美元），multica 把它存下来优先于 token×rate——request 级计费规则（长上下文加阶）靠 token 推不出来。Claude/Codex 目前不报，等它们报了在 `usage` 上加字段即可。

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
