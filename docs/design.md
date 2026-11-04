# oneAgent 设计

状态：阶段 1 已写完，等待运行验证。日期：2026-11-04。

一个二进制同时负责管理和采集：用一套命令启动 Claude、Codex、agy，采集本机 session，由 daemon 写入远程数据库，CLI 查询本机或远程。它是独立工具，代码不依赖 Senate；Senate 通过它的命令或 API 使用它。

原则：这里没有创新点，能复制就不重写。不 fork 整个项目，也不依赖 AgentsView 或 herdr 的运行时。

## 1. 结构

```text
oneagent run/list/show/read/send/stop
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
| 解析原生会话（阶段 4） | AgentsView `internal/parser`（MIT） | 复制 `claude.go`、`codex.go`、`antigravity_cli.go` 及必需的辅助代码，保留许可声明，记录来源提交 |

herdr 没有需要复制的代码。它的屏幕识别和 hook 都不采用。

### 复制解析器的限制

- 这三个文件共约 8700 行，和 `parser` 包内其他代码有耦合，需要用桩函数切断定价、导出等依赖。
- 上游使用 `encoding/json/v2`，要求 Go 1.27.3。需要升级 Go，或把这部分改回 `encoding/json`。
- 设上限：如果某个解析器切不干净，就只为这个引擎手写最小读取器（元数据、消息、工具调用），并复用上游测试样本。

### 不复制 multica

multica 不是纯 Apache-2.0，附加条款限制托管服务和商业嵌入，并要求保留署名。Senate 里标注来自 multica 的文件都没有复制过来。

## 3. Session 模型

- 本地 ID：24 位十六进制。跨机器地址是 `machine:id`。
- `native_id`：CLI 自己的会话 ID，续聊时使用。
- `origin`：`managed`、`manual`、`bot`。目前只有 `managed`。
- `status`：
  - 托管 session：`starting`、`working`、`idle`、`failed`、`stopped`，以及预留的 `blocked`。`stopped` 不能再 `send`。
  - 非托管 session（阶段 4）：`active`（归档 10 分钟内有更新）、`quiet`，不声称它正在工作。
- `resumed_from`：接管时记录来源 session。接管就是新开一个托管 session。

判断 worker 是否存活靠它持有的文件锁：进程一死，内核就释放锁，不会被残留的 PID 或 socket 误导。

## 4. 采集与过滤（阶段 4）

```toml
[collect]
bot_dirs = ["~/.senta/agents"]     # 标记为 origin=bot
exclude_dirs = ["~/private"]       # 不索引、不上报

[report]
origins = ["managed"]              # 默认只上报托管 session
```

- `list` 默认只显示 `managed`，其他来源用 `--origin manual,bot` 或 `--all` 查看。
- 判定优先级：本工具启动记录 > `exclude_dirs` > `bot_dirs` > `manual`。
- 按 realpath 和目录边界匹配 `cwd`。`cwd` 缺失时不上报。
- 第一版用 JSON 文件做本地索引，不引入 SQLite。

## 5. 命令

```sh
run --engine claude|codex|agy [--cwd DIR] [--model M] [--resume ID] [--name NAME]
    [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)
list
show S
read [--tail N] [--after CURSOR] S
send S TEXT
stop S
```

全部支持 `--json` 和 `--state-dir`，选项写在位置参数之前。

- `read` 返回 `next_cursor`，下次传给 `--after` 只取新内容。
- `send` 的回执说明实际发生了什么：`steered`（注入当前这一轮，只有 Codex 支持）、`queued`（当前这一轮结束后执行）、`started`（session 原本空闲，开始新一轮）。
- `--resume` 遇到本工具正在运行的同一原生 session 时拒绝。可能仍在运行的手动 session 到阶段 4 才能判断。

## 6. 审批

第一版全程免审批（Claude `bypassPermissions`，Codex `approvalPolicy: never`，agy `--dangerously-skip-permissions`）。

留的口子：

- `run --approval` 目前只接受 `bypass`。
- `status` 预留 `blocked`。
- 审批以可选能力接入引擎，和 `Turn.Steer` 一样，不改 `Engine` 接口。Codex 发来的未处理请求已经会写入 transcript 并回错误，不会静默卡住。

## 7. 待处理

1. **阶段 1 未运行验证：** 代码和测试都还没有编译运行过，也没有对真实的三个 CLI 跑过。
2. **agy 运行中追加输入：** Senate 的 agy 有输入流模式，目前没有带过来，`send` 排队到下一轮。
3. **接管的边界：** worker 恰好死在 CLI 启动后、PID 落盘前，这个 CLI 无法被找到，这一轮会重跑。Codex 如果在发出 `turn/start` 之前被杀，这一轮失败，需要重新 `send`。
4. **Codex 结束方式：** 由于 stdin 不会 EOF，这一轮完成 1 秒后用 SIGTERM 结束 app-server，需要用真实 CLI 确认会话已完整落盘，下一轮能续上。
5. **运行中的手动 session（阶段 4）：** 进程存活判断的准确度待验证，判断不了就按仍在运行处理。
6. **开源前：** 确认从 Senate 复制的 Codex、agy 代码没有未标注的 multica 来源，并选定许可证。

## 8. 分期

一期范围：Codex、Claude、agy 三个引擎；session 管理；多机；采集到远程数据库。

以下做法待确认：

- 每台机器跑 `oneagent daemon`，直连同一个 Postgres，不单独做服务端，也不开入站端口。
- 查询：`list`、`show`、`read` 加 `--remote` 直接查数据库。
- 跨机器操作：`run`、`send`、`stop` 加 `--machine M`，把命令写进数据库，由目标机器的 daemon 取走并在本机执行。
- 数据按机器隔离：主键带 `machine`，事件按 `(machine, session, turn, seq)` 幂等写入，断网重连后重传不会重复。

| 阶段 | 内容 | 验收 |
|---|---|---|
| 1 | 本机六个命令、三个引擎、worker 接管 | 三个引擎都能启动、查状态、读内容、续聊；杀掉 worker 后能接管 |
| 2 | daemon 把托管 session 同步到 Postgres，`--remote` 查询 | 两台真实机器都能查到；断网重连后不丢不重 |
| 3 | `--machine` 跨机器 `run`、`send`、`stop` | 从 A 机在 B 机启动、追加、停止 session |
| 4 | 采集手动和 bot session：复制解析器、标记、目录排除 | 默认不列出；被排除的不进数据库 |

一期之后：Senate 接入、权限、客户端查看和接管。
