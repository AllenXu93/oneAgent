# oneAgent SDK 接入指南（Go）

这份文档面向把 agent CLI 托管进自己程序的宿主（Senate 等），介绍 `session` 包的公开方法、参数模型、结果读取和 finalizer 对账。命令行用法见 [usage.md](usage.md)，跨机器协议见 [protocol.md](protocol.md)，设计取舍见 [design.md](design.md)。

## 1. 能做什么，边界在哪

`session.Manager` 提供：

- 创建、继续、取消、停止托管会话；
- 按 session 或按轮次打标签，按标签检索；
- 每轮的执行上限（deadline）、结果持久化与重启后回读；
- finalizer：一轮结束后把 CLI 留住，由宿主决定压缩或放行；
- 事件流读取（对话 / 全量两种视图、游标分页）；
- 机器报告：本机装了哪些 CLI、模型、技能。

边界：

- 只在 **darwin / linux** 上编译（`session` 包带 build tag）。
- 状态目录属于**单台机器**，不能放在多台机器共享的 NFS 上。
- worker 是**宿主自己的二进制**重新执行出来的子进程，所以宿主必须保留 `session.ServeWorkerIfRequested()` 入口，见第 3 节。
- 跨机器执行走 `daemon`/`store`（命令里不带 `env`、`labels`、二进制路径），SDK 本身不做网络传输。

仓库是私有的，引用方需要：

```sh
export GOPRIVATE=github.com/AllenXu93/oneAgent
go get github.com/AllenXu93/oneAgent
```

当前 `go.mod` 要求 Go 1.26。

## 2. 概念

| 概念 | 含义 |
|---|---|
| Machine | 一台运行 agent CLI 的机器，名字来自 `config.Config.Machine`（`config.Load` 默认取 hostname） |
| Session | 一段对话。`Session` 是元数据，也是 API 的主要返回值 |
| Turn | 一条消息对应的一轮执行。轮次可以单独取消、单独读结果、带自己的标签 |
| Job | 队列里的一条待执行项，`Kind` 说明是普通消息还是压缩 |
| Worker | 只在有轮次要跑时存在的短生命周期进程；一轮结束、会话空闲后退出 |
| Finalizer | 一轮结束后宿主必须处理的事情（例如压缩），处理前 CLI 不回收 |
| Transcript | `events.jsonl`，会话的全部事件；`turns.jsonl` 只保留最近 200 轮结果 |

每个 session 在状态目录下的文件：

```
<state>/<session-id>/
  metadata.json   会话元数据（含 queue、active、env、labels 等）
  turns.jsonl     最近 200 轮的结果
  events.jsonl    完整事件流
  worker.lock     worker 进程锁
  worker.log      worker 自己的日志，排查时先看它
```

## 3. 最小可用宿主

```go
package main

import (
	"context"
	"log"
	"os"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/session"
)

func main() {
	// 必须是 main 的第一行：worker 会以宿主二进制的形式重新执行，
	// 靠这个入口回到 session 的 worker 循环。它自己处理完就退出。
	session.ServeWorkerIfRequested()

	cfg, err := config.Load("") // ~/.config/oneagent/config.toml
	if err != nil {
		log.Fatal(err)
	}
	manager, err := session.NewManager(session.Options{
		StateDir: "", // 空 = ~/.local/state/oneagent
		Config:   cfg,
	})
	if err != nil {
		log.Fatal(err)
	}

	sess, err := manager.Run(context.Background(), session.RunParams{
		Engine: "claude",
		CWD:    "/repo",
		Turn:   session.TurnSpec{Prompt: "修复失败的测试"},
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("session %s, first turn %s", sess.ID, sess.TurnID)
}
```

要点：

- `ServeWorkerIfRequested()` 必须早于宿主自己的参数解析；否则 worker 会按宿主的命令行参数跑。
- worker 通过 `os.Executable()` 拉起，所以二进制路径要稳定（部署时别在被占用时原地替换）。
- `StateDir` 会以 `0700` 创建；里面存着 prompt、环境变量和会话内容，按敏感数据对待。
- `Manager` 不持有必须关闭的资源：一个进程建一个、长期复用即可，方法可以并发调用；`manager.Root()` 是解析后的状态目录。
- 同一个 `StateDir` 可以被多个进程（例如 CLI 与 daemon）同时使用，它们靠文件锁和 worker 锁协调。
- 测试里同样需要在 `TestMain` 调用 `session.ServeWorkerIfRequested()`，否则 `Run` 起不来 worker（本仓库的测试就是这么做的）。

## 4. 参数模型：session 的设置 vs 一轮的输入

`RunParams` 和 `SendParams` 都分成两部分，加字段时只动一边。

### 4.1 `SessionSettings`：整段会话的设置

| 字段 | 说明 |
|---|---|
| `Model` / `Effort` | 模型与统一思考强度（`low`/`medium`/`high`/`xhigh`/`max`） |
| `SystemPrompt` | 系统提示词，CLI 支持时直接传 |
| `NoTools` | 不给工具 |
| `ToolTimeout` | CLI 自带工具的默认超时（目前由 pi 驱动落成扩展），零值用 CLI 自己的默认 |
| `Degrade` | 驱动不支持系统提示词或图片时，把它们塞进 prompt，而不是拒绝 |
| `Env` | 这段会话每一轮的基准环境变量 |
| `Labels` | 宿主的元数据，如 agent ID、用途；可修改、可检索 |

`RunParams.Settings` 给初值；`SendParams.Change` 用指针表达“改这个字段 / 不改”：

```go
model := "sonnet"
twoMinutes := 2 * time.Minute
yes := true
change := &session.SettingsChange{
	Model:       &model,      // 换成别的模型
	ToolTimeout: &twoMinutes, // 改工具超时
	Degrade:     &yes,        // 打开降级
	// 没设置的字段保持原值；指向空字符串 / false 表示清掉
}
```

### 4.2 `TurnSpec`：只属于这一轮

| 字段 | 说明 |
|---|---|
| `Prompt` | 消息正文，最长 1 MiB |
| `Images` | 本轮的图片路径 |
| `Env` | 覆盖 session 同名变量，只对本轮生效 |
| `Labels` | 本轮标签（如 dispatch ID），随 `TurnResult` 持久化 |
| `Deadline` | 本轮必须结束的时间点；到点记为 `incomplete` + `timeout`，会话仍可用 |
| `Finalizer` / `FinalizerTTL` | 这一轮结束后等宿主处理，见第 9 节 |

### 4.3 什么时候单独成轮

`TurnSpec.Steerable()` 在未知驱动能力、使用默认速度时做保守判断。运行中的轮次以 `Manager.Queued` 返回的 `Steerable` 为准。`ExternalWriter` 表示原窗口持有写入权。`HasImages` 表示队列有图片，快照不暴露文件路径。支持 `SteerImages` 的 Codex 和 Claude Code 驱动可以将图片随文字一起加入本轮。单轮环境、标签、截止时间、终结器以及会改变当前进程设置的消息仍需排队。

### 4.4 环境变量

worker 和 CLI 继承的不是宿主的全部环境，而是会话创建时筛出来的变量。默认规则 `engine.AgentEnv()` 去掉 `SENATE_*`、`SENTA_*`、`ONEAGENT_*` 和 `CLAUDECODE`，避免把服务凭证交给 CLI 和 worker；`Options.EnvFilter` 在这之后可以再收紧。

会话只保存筛出来的**变量名**，不保存值。之后任何进程（包括通过 `oneagent session get` 触发的接管）启动 worker 时，都按这份名单从自己的环境里取同名变量，因此 worker 的行为不取决于“碰巧是谁来看了一眼”。

每一轮 CLI 进程的环境按以下顺序合并，后者覆盖前者：

```
worker 的过滤后环境 → session.Env → turn.Env
```

`EnvFilter` 在默认规则之后运行，只能删不能加（服务凭证永远会被去掉），适合更严格的要求，例如去掉所有 `*_SECRET`。过滤结果会与输入取交集：`EnvFilter` 自己拼出来的变量不会进入 worker 环境。需要传给 CLI 的变量显式放进 `session.Env` 或 `turn.Env`，它们不经过过滤。如果过滤后一个变量都不剩，`Run` 返回 `ErrInvalid`，因为缺少 `PATH`、`HOME` 的 CLI 无法正常运行。worker 本身的配置（状态目录、二进制路径）通过参数和会话文件传递，不依赖环境变量。

### 4.5 能力检查只有一处

`Run`/`Send` 会用 `engine.Check(driver, req)` 提前拒绝 CLI 做不到的组合（例如某个 CLI 不支持系统提示词或分叉），和驱动启动时的检查是同一个函数。宿主不需要自己判断某个 CLI 的特性；需要预检时调用 `RunParams.Validate()` 或直接 `engine.Check`。

## 5. 发起会话：`Run`

```go
sess, err := manager.Run(ctx, session.RunParams{
	Engine: "claude",     // agy / claude / codex / pi
	CWD:    "/repo",
	Bin:    "",           // 空 = PATH 上的 CLI
	Name:   "修测试",      // 展示名，CLI 支持时会传过去
	Settings: session.SessionSettings{
		Model:  "opus",
		Effort: "high",
		Labels: map[string]string{"agent": "senate-1"},
	},
	Turn: session.TurnSpec{
		Prompt:   "修复失败的测试",
		Labels:   map[string]string{"dispatch_id": "d-123"},
		Deadline: time.Now().Add(30 * time.Minute),
	},
})
```

- `Run` 在 worker 接手第一轮后返回（最多等 8 秒）。返回值里的 `sess.TurnID` 就是第一轮的 ID。
- 第一轮在后台继续跑；要等结果用第 7 节的 `WaitTurn`。
- `Engine` 或能力不匹配返回 `ErrInvalid`；CLI 不存在返回普通错误。
- `Resume` 续用一个 CLI 原生 session；`Fork: true` 从它分叉（原会话不动，需要驱动支持）；`ForkAt` 指定从哪条消息分叉，取原生消息 ID 或 `N`/`turn:N`（隐含 `Fork`，需要 `Capabilities.ForkAt`）；`Force` 跳过“原生 session 最近 2 分钟被写过”的保护；`Import` 把另一段对话作为新会话的开场（跨引擎续聊）。
- 面向会话界面的分支使用 `engine.ForkTarget`，支持末尾、指定消息之前或之后。源机器调用 `engine.PlanFork`；普通原生驱动沿用 `Capabilities.Fork/ForkAt`，需要自定义边界的驱动实现 `engine.ForkPlanner`。驱动返回原生位置或待复制的历史消息 ID，会话和附件仍由宿主管理。
- `Workspace` / `CreateWorkspace` / `Worktree` 用于命名工作区和 git worktree。
- `Validate()` 不碰本机文件，可以在真正 `Run` 之前先做参数校验。

## 6. 继续会话：`Send`、`Set`

```go
sent, err := manager.Send(ctx, session.SendParams{
	ID:   sess.ID,
	Turn: session.TurnSpec{Prompt: "顺便更新 README"},
})
```

`SendResult`：

| 字段 | 含义 |
|---|---|
| `ID` | 会话 ID |
| `TurnID` | 这条消息所属的轮次，用于 `Turn` / `WaitTurn` / `Cancel` |
| `Mode` | `steered`：并进了正在跑的轮次<br>`queued`：排在当前轮之后<br>`started`：会话空闲，已启动新一轮<br>`done`：这个轮次已经跑完（重试时返回，不会再跑） |

关于重试：`TurnID` 由 `Send` 内部生成，宿主无法指定幂等键。同一次 `Send` 调用内部的重投递（manager 与 worker 之间丢回执、压缩轮重复排队）不会跑两轮；但**跨调用的重试**如果上一次已经入队而调用方没拿到回执，可能多排一轮。需要严格去重的宿主应在 `TurnSpec.Labels` 放自己的 dispatch ID，重试前用 `Get` 读 `Session.Queue` / `Session.Active` 判断该轮是否已经在队里。

其它方法：

| 方法 | 作用 |
|---|---|
| `Set(ctx, SetParams{ID, Name, Model, Effort, Labels})` | 改名字、模型、强度、标签，不发消息 |
| `Compact(ctx, id)` | 排一轮压缩（不带消息），返回 `SendResult` |
| `Cancel(ctx, id, turnID)` | 只结束一轮，会话可继续；返回该轮结果 |
| `Stop(ctx, id)` | 结束整个会话，队列清空，之后不能 `Send` |
| `Archive(ctx, id, archived)` | 归档/取消归档，只是不再出现在默认列表里 |

`Cancel` 与 `Stop` 的区别：`Cancel` 之后 session 仍可 `Send`，`Stop` 之后是终态（`ErrStopped`）。

宿主如果要把原生会话交给 CLI 自己打开（attach），先用 `manager.NativeInUse(engine, nativeID)` 检查它没有被一个正在运行的 oneAgent 会话占用；不带 `Fork` 的 `RunParams.Resume` 也会做同样的检查。分叉只读原会话，所以原会话在跑也能分叉，不做这个检查。

## 7. 读结果：`Turn` 与 `WaitTurn`

```go
result, err := manager.WaitTurn(ctx, sess.ID, sent.TurnID)
if err != nil {
	// ctx 结束只停止等待，轮次照常运行
}
switch result.Status {
case session.StatusCompleted:
	fmt.Println(result.Output)
case session.StatusIncomplete:
	fmt.Println("stopped short:", result.ErrorKind, result.Error)
case session.StatusFailed, session.StatusCancelled:
	fmt.Println(result.Error)
}
```

`Turn(ctx, id, turnID)` 立即返回当前状态；`WaitTurn` 阻塞到终态（每 100ms 读一次会话文件，并顺手接管死掉的 worker）。`ctx` 结束只结束等待。

`TurnResult` 主要字段：

| 字段 | 说明 |
|---|---|
| `ID` / `N` | 轮次 ID 与序号 |
| `Status` | `queued`、`in_progress`，或终态 `completed`/`failed`/`incomplete`/`cancelled` |
| `Output` | CLI 的最终回复（可能为空） |
| `Error` / `ErrorKind` | 失败原因；`ErrorKind` 是宿主能据此动作的分类 |
| `NativeID` / `Model` / `Effort` | 这一轮实际使用的原生会话、模型、强度 |
| `Labels` | 发送时给的轮次标签 |
| `Finalizer` | finalizer 名称、状态、关联的压缩轮 ID |
| `Compact` | 这一轮 finalizer 的压缩记录（如果做过） |

`ErrorKind` 取值：`session_invalid`（CLI 拒绝续用的原生 session，宿主应丢弃该 ID）、`interrupted`（被中断）、`timeout`（到达 `Deadline`）、`busy`（另一个进程持有会话 writer，消息未开始执行，会话仍可继续；宿主可退回消息让用户重发）。其它失败是普通错误。所有引擎的驱动都把占用报成同一个 `engine.ErrSessionBusy`，宿主不需要识别具体 CLI。

`session.Terminal(status)` 判断状态是否不会再变。`session.StatusHeld` 是**会话**状态，不是轮次状态：这一轮的 `TurnResult.Status` 已经是 `completed` 或 `incomplete`，只是 CLI 还在等宿主处理 finalizer。此时再发消息会先结束这个 hold（finalizer 记成 `expired`），消息排到后面执行。

## 8. 读事件：`Read` 与视图

```go
page, err := manager.Read(ctx, session.ReadParams{
	ID:   sess.ID,
	After: cursor,          // 上一页的 Transcript.Next
	View: session.ViewChat, // "" 默认视图；chat 只留对话；full 全量
})
for _, event := range page.Events {
	fmt.Println(event.Type, event.Text)
}
cursor = page.Next
```

- `After` 是字节游标，只返回游标之后的完整事件；没有新内容时返回空数组。
- `Tail` 取最后 N 条（`After` 与 `Tail` 不能同时用）。
- `ViewDefault`（空值）把工具调用与结果合成一个 `tool` 事件，失败的调用保留输出尾部；`ViewChat` 只保留用户、助手和错误；`ViewFull` 返回全部事件（含 thinking、工具输入输出）。
- 分页时把上一页的 `Transcript.Pending` 传回 `ReadParams.Pending`，跨页的工具结果仍能对上它的调用。
- `Raw: true` 跳过视图，原样返回存储事件。
- 事件类型：`user`、`assistant`、`thinking`、`tool_use`、`tool_result`、`notice`、`error`、`usage`，统一由驱动转换，宿主不需要知道是哪个 CLI 产生的。带 `usage` 的事件（或挂在其他事件上的 `Usage` 字段）是一次模型调用的 token 计数。

直接调用 `engine.Start` 的宿主看实时回调时：

- `Request.Deltas` 打开增量事件：`assistant_delta` / `thinking_delta` 只走 `Sink`，不进转录、也不占 `Seq`。托管 session 的 worker 对每一轮都请求增量，通过 `Follow` 推给订阅者，但仍然不会写进转录。`Capabilities.Deltas` 声明驱动是否支持。压缩会强制关闭增量。
- `StreamID` 的契约：一个 ID 只对应**一种类型**（assistant 或 thinking）的一段连续文本，完整事件带同一个 ID，完整事件之后这个 ID 不再使用；同一消息里的 thinking 和 text 是两个不同的 ID，一条消息里有多个 thinking block 时每个 block 也各有一个 ID（pi 按 `contentIndex` 区分）。驱动优先使用 CLI 原生的消息/条目/步骤 ID（Claude 的 `message.id`、Codex 的 item ID、pi 的消息时间戳、agy 的 conversation+step），所以不同轮次不会重复。宿主用完整事件替换增量；轮次结束时（取消、中断、或 CLI 只上报摘要）没有被替换的增量由宿主丢弃。
- 实时 `tool_use` 已带 `Summary`（一行摘要）和 `Kind`（`shell`、`read`、`write`、`edit`、`search`、`web`、`task`、`other`），宿主不用维护各 CLI 的工具名对照表。`Kind` 由各驱动按自己 CLI 的工具名映射（可选接口 `engine.ToolKinder`），公共的 `engine.ToolKind` 只处理在各 CLI 里含义相同的名字；`run`、`create`、`find` 这类歧义名由知道自身 CLI 含义的驱动映射（例如 agy 的 `run`/`run_command` 是 shell，pi 的 `find` 是 search），公共表不猜。`tool_result` 不带 `Kind`，宿主用 `CallID` 关联到对应的 `tool_use`。
- `Event.Raw` 只用于调试。多行合成的事件（例如 agy 拼接的回复）没有唯一的来源行，`Raw` 为空；宿主不应解析它。

宿主需要读取整段会话（含原生历史和托管实时事件）时，调用 `daemon.OpenConversations`，并使用返回对象的 `Read` 和 `Follow`。它们接受同一个会话 ID 和 `next_cursor`，并复用本机 SQLite。用完后调用 `Close`。下文的 `Manager.Follow` 仍可按托管轮次追踪执行，用于已有的 worker 恢复流程。

### 8.1 实时订阅：`Follow`

轮询 `Read` 适合对账，不适合“正在输入”。`Follow` 先补发 `After` 之后的持久化事件，再持续推送新事件；通道在 `ctx` 结束时关闭，指定 `TurnID` 时在这一轮结束（结果已保存）后关闭。

```go
ch, err := manager.Follow(ctx, session.FollowParams{
	ID: sess.ID, After: cursor, TurnID: turnID, Deltas: true,
})
for item := range ch {
	if item.Cursor > cursor {
		cursor = item.Cursor // 增量事件不推进游标
	}
	host.OnEvent(item.Event)
}
result, _ := manager.WaitTurn(ctx, sess.ID, turnID)
```

- 持久化事件的 `TurnID`、`Seq` 和转录一致，可以直接做幂等上报的键；`Cursor` 可以原样喂回 `Follow` 或 `Read`，宿主重启后从上次的位置继续，不缺不重。
- `Deltas` 只推送订阅期间产生的 `assistant_delta` / `thinking_delta`：它们不写转录、不推进 `Cursor`，断开后不能补读。完整事件带同一个 `StreamID`，宿主用它替换之前的增量；没等到完整事件就被取消或中断的增量直接丢弃。
- worker 退出或被接管时订阅不断：持久化事件继续从转录文件读；增量会重连到新 worker（连接失败时退避到 2 秒），不会少持久化事件。
- 转录文件读不出来时（例如被写坏），最后一条 item 的 `Err` 说明原因，通道随后关闭；`ctx` 结束和轮次结束都是正常关闭，`Err` 为空。
- worker 每一轮都请求增量，因为订阅者可能在任何时刻出现；代价是不订阅时 CLI 也按流式模式运行。增量本身仍不会写进转录。
- 不指定 `TurnID` 时通道一直开着，宿主必须结束 `ctx` 才能释放订阅。

### 8.2 用量与估价

`pricing` 包把 `usage` 事件算成钱，宿主可以直接复用（CLI 的 `session read` 页脚和 `oneagent pricing` 都是它的投影）：

```go
totals := pricing.Sum(page.Events) // ByModel 按模型归并 token；CostUSD 是估价
for model, tokens := range totals.ByModel {
	fmt.Println(model, tokens.Input, tokens.Output, tokens.CacheRead, tokens.CacheWrite)
}
fmt.Println("~$", totals.CostUSD, "unpriced:", totals.Unpriced)
```

- 价格是静态列表价表（`pricing.List()` 查看全部，`pricing.PriceForModel(id)` 按 CLI 报告的模型名归一化查找），成本在读取时计算，不落库；改表即对存量数据追溯生效。
- 改价和峰谷时段在 `pricing.Bands(id)` 里：每条 band 带生效日期区间或 UTC 时刻窗口，`pricing.RatesAt(id, at)` 取某次调用实际适用的费率（没有 band 覆盖时退回静态行），`pricing.CostAt(usage, at)` 按调用时间计价。`pricing.Sum(events)` 也逐条事件按它自己的时间计价。
- OpenAI 的长上下文档：单次调用的 prompt（输入加缓存）超过 272,000 token 时整次请求重定价（输入和缓存 2×、输出 1.5×），`pricing.LongContextRates(id, at)` 给出这档费率；`CostAt` 按调用自身的 token 数自动套用。聚合报表由存储层把跨档的调用分到 `store.UsageRow.LongContext` 行，再由调用方用 `RatesAt`/`LongContextRates` 分别计价。
- 估价只含 token 单价（input / cache read / cache write / output 四个口径分开计），不含厂商的计费策略（优先级档、长上下文加阶、订阅窗口）；没有价格行的模型出现在 `Unpriced`，tokens 照算、不猜价。
- 采集侧把每个 CLI 的调用用量挂到事件上：Claude 在 assistant 行（按 `message.id` 去重）、Codex 在 `token_count` 事件、pi 在 assistant message 的 `usage`（`responseId` 作 `usage_id`）；agy 的 transcript 没有 token 数，驱动把 `conversations/*.db` 的 protobuf step 渲染成挂在原 session 下的隐藏 usage 源（`NativeID=<session>/usage`，`Parent` 指向原 session），采集器对带 `Parent` 的源即使宿主目录未知也会保存事件。

按时间维度聚合不用读事件：实现了 `store.UsageQuerier` 的库（本地库和 Postgres 都实现）提供 `Usage(ctx, store.UsageOptions{From: ..., To: ..., Engine: ...})`，返回按 **UTC 小时**和模型汇总好的 `store.UsageRow`（token 列已经是 SQL 聚合结果）——小时粒度是为了让按日期改价和峰谷价能落到正确的调用上；调用方再用 `pricing.CostAt` 逐行计价，最后按本地时区折成日/周/月——`oneagent cost` 命令就是这么做的。同一个 `usage_id`（Claude 的 `message.id`）在 fork/resume 复制出的多个文件里出现时只计一次。

## 9. Finalizer：一轮结束后等宿主处理

场景是“结果已经给用户了，但上下文需要压缩，而且压缩必须在 CLI 退出前做”。带 finalizer 的消息：

```go
Turn: session.TurnSpec{
	Prompt:       "总结这次故障",
	Finalizer:    "senate/compact",
	FinalizerTTL: 10 * time.Minute, // 零值 = session.DefaultFinalizerTTL
	Labels:       map[string]string{"dispatch_id": "d-123"},
}
```

规则和 Kubernetes 的 finalizer 一样：不靠通知保证，靠状态对账。

| 状态 | 含义 | 宿主怎么做 |
|---|---|---|
| `held` | 结果已出，CLI 在等宿主 | `Boundary` 看上下文、`Compact` 压缩、`Release` 放行 |
| `expired` | TTL 到了 / 来了新消息 / CLI 没能留住 | CLI 已不在；`Compact` 会排一轮新的压缩轮并等它完成，`Release` 只记完成 |
| `compacting` | 某个宿主已经排了压缩轮 | 等同一轮（`Compact` 会等待 `Finalizer.CompactTurn`），不会再排 |
| `done` | 已经处理完 | 不用管，重复调用返回已保存的记录 |

标准对账循环：

```go
func reconcile(ctx context.Context, manager *session.Manager) {
	changed := manager.Notify(ctx) // 只是加速，丢了信号不影响正确性
	for {
		pending, err := manager.Pending(ctx, session.PendingOptions{
			Finalizer:      "senate/compact",
			Labels:         map[string]string{"agent": "senate-1"},
			IncludeExpired: true, // 重启后补做过期轮次的压缩
		})
		if err != nil {
			log.Println("pending:", err)
		}
		for _, held := range pending {
			go finish(ctx, held)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func finish(ctx context.Context, held *session.HeldTurn) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	result := held.Result()
	if result.Finalizer == nil {
		return
	}
	switch result.Finalizer.State {
	case session.FinalizerStateHeld:
		boundary, err := held.Boundary(ctx)
		if err == nil && shouldCompact(boundary) {
			if _, err := held.Compact(ctx); err == nil {
				return
			}
		}
		_ = held.Release(ctx) // 不压缩也要放走 CLI
	case session.FinalizerStateExpired, session.FinalizerStateCompacting:
		record, err := held.Compact(ctx)
		if err != nil {
			log.Printf("compact turn %s: %v", held.TurnID(), err)
		} else if record.Failure != "" {
			log.Printf("compact failed: %s", record.Failure)
		}
	}
}
```

示例里的 `shouldCompact` 是宿主自己的判断，例如 `boundary.Usage` 接近上下文窗口上限，或 `boundary.Busy` 为 false 且这一轮确实需要整理上下文。

语义保证：

- **幂等**：`Pending` 是唯一依据，宿主重启、错过通知、两个对账进程同时跑，拿到的都是同一批；`Compact`/`Release` 重复调用不报错。
- **只做一次**：过期轮次的压缩在 `turns.jsonl` 的文件锁里先记状态和压缩轮 ID，再排队。第二个宿主、或等到一半重启的宿主等的是同一轮；排之前崩溃时，下一个宿主用同一个 ID 重排，队列和 worker 都按轮次 ID 去重。
- **有界**：`HeldTurn.Compact` 的等待受调用方 `ctx` 限制；CLI 自身的压缩受 `max(剩余 TTL, 5 分钟)` 限制，超时记 `CompactRecord.Failure`，finalizer 回到 `expired`，宿主可以下一轮再补。
- **不会卡死会话**：给 held 的会话发新消息，会先把 finalizer 记成 `expired` 并放走 CLI，消息照常执行；宿主用 `IncludeExpired` 继续补压缩。
- `Boundary` 只在 CLI 还 held 时可用；`expired` / `compacting` 的轮次要读 `Compact` 记录，不要调 `Boundary`。
- 不关心压缩时可以只用 `Release`，或者根本不给 `Finalizer`。

## 10. 列表与检索

```go
sessions, err := manager.List(ctx, session.ListOptions{
	Active: true,
	Labels: map[string]string{"agent": "senate-1"},
	Limit:  50,
})

rows, total, err := manager.ListMerged(ctx, reader, session.ListOptions{...})
rows, total, err = manager.Search(ctx, reader, session.SearchOptions{Query: "flaky", Limit: 20})
```

- `List` 只返回本机托管会话，不读数据库；空 `ListOptions` 返回全部（含归档）。
- `ListMerged` 把托管会话和 `store.Reader`（采集库）里的会话合并，按原生 session 去重；只要托管会话时用 `List`。
- `Search` 在名字、标题、消息和工具输出里找；`reader` 为 `nil` 时只搜本机托管会话。
- `ListOptions.Labels` 要求全部匹配。轮次标签用 `Turn` / `Pending` 取，不在列表里。

## 11. 机器报告（可选）

宿主想展示“这台机器有哪些 CLI / 模型 / 技能”时：

```go
info, err := clis.Machine(ctx, clis.MachineParams{
	Timeout: 20 * time.Second, // 每个 CLI 各自限时，互不影响
	Skills:  true,
})
// info.CLIs、info.Models[engineID]、info.Skills[engineID]
```

- `clis.Machine` 会真正执行 CLI，比较慢；按 daemon 的心跳/低频周期调用，不要每个请求都调。
- 某个 CLI 超时或失败只影响它自己的条目（`store.CLI.Error`），其它照常返回。
- 单个 CLI 用 `clis.Models` / `engine.Detect`；探测使用的环境默认是 `engine.AgentEnv()`，不会把服务凭证交给 CLI。
- `store.CLI.Capabilities.FirstReplySeconds` 是驱动给出的首次响应建议值，单位是整数秒（例如 codex、agy 是 45），宿主拿它定路由超时，不要按引擎名写死。`ModelFirstReplySeconds` 按模型覆盖引擎值，用 `FirstReplySecondsFor(model)` 查询：先模型、再引擎，都没有返回 0 时用宿主默认值。Claude 的本地代理模型 `openai/gpt-5.6-luna` 声明为 45 秒。
- `engine.Preferred()` 按 `Capabilities.Priority` 返回推荐顺序（claude、codex、agy、pi），自动选引擎时用它，不要在宿主里写死名字列表。
- 二进制由 oneAgent 解析：`config.Config.Bin`（`[bin]` 表）或 `ONEAGENT_BIN_<ENGINE>`，`Start`、`Compact`、`Detect`、`clis.*` 和 `session.Manager` 都使用它，宿主不用传 `Request.Bin`。`config.Load` 只读文件；`session.NewManager` 只在 `Config.Bin` 非 nil 时把它交给引擎，所以创建不带配置的 Manager 不会清掉宿主已经设置的路径。只用 `engine` / `clis` 包的宿主，启动时自己调用一次 `engine.SetBinOverrides(cfg.Bin)`。`[bin]` 的值必须是绝对路径、`~` 路径或裸命令名，相对路径在加载时报错。
- Manager 创建 session 时就把解析好的二进制存进 `Session.Binary`，worker 一直用它。之后修改 `[bin]` 只影响新创建的 session；已有 session 要换二进制需要重新创建（或由宿主在创建时通过 `RunParams.Bin` 指定）。
- 这些结果只是报告，不影响 `Run`/`Send` 能力判断。

## 12. 错误与并发

用 `errors.Is` 判断错误种类：

| 错误 | 含义 |
|---|---|
| `session.ErrNotFound` | 会话或轮次不存在 |
| `session.ErrInvalid` | 参数、标签、TTL、能力不匹配 |
| `session.ErrStopped` | 会话已 `Stop`，不能再发消息 |
| `session.ErrBusy` | 原生会话正在被使用（续用前检查；分叉只读，不检查） |

并发语义：

- 多个进程可以共用同一 `StateDir`；`metadata.json` 和 `turns.jsonl` 的读改写都有文件锁。
- 每段会话同一时间只跑一个 worker；worker 被杀后，后续 `Get`/`List`/`Pending`/`WaitTurn` 会触发接管，能接上 CLI 就继续，接不上就按 `expired` 收尾。
- `Manager` 的方法可以并发调用；`Notify(ctx)` 建议每个宿主进程只起一个对账循环，`ctx` 结束时监视 goroutine 退出。
- 一条消息最大 1 MiB（`session.MaxText`）；`turns.jsonl` 只保留最近 200 轮结果，完整内容在 `events.jsonl`。
- JSON 结构都带稳定标签，读取方应忽略不认识的字段；元数据有版本号，高于本程序的版本会被拒绝。

## 13. 部署清单

- 状态目录：默认 `~/.local/state/oneagent`，权限 `0700`；每台机器独立，不要共享。
- 进程：宿主长驻时 worker 按需拉起、空闲退出；带 finalizer 的轮次会最多多留住一个 worker 和 CLI 到 TTL 结束（默认 10 分钟），TTL 末段开始的压缩最多再延长 5 分钟。
- 环境：CLI 每轮拿到 `AgentEnv`（去掉 `SENATE_*`/`SENTA_*`/`ONEAGENT_*`/`CLAUDECODE`）再叠加 `session.Env`/`turn.Env`；不要把服务凭证写进 `session.Env`，它会落到 `metadata.json`。
- 磁盘：`events.jsonl` 是全量事件，长期会话需要监控大小；`turns.jsonl` 自带截断。
- 升级：公开结构只做增量字段；会改变行为的改动在 release notes 里标明。读取 `metadata.json`/`turns.jsonl` 时请按“未知字段忽略、缺字段取零值”处理。
- 测试：在 `TestMain` 里调用 `session.ServeWorkerIfRequested()`，测试二进制就能充当 worker；本仓库的 `session` 测试就是这个模式。
