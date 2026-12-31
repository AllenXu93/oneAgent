# CLI 命令面调整：`run` → `new`

状态：已实现。命令名、`new`/`send` 的语义、`follow`/`wait`、标准事件与三种视图都已落地。日期：2026-11-05。分支：`feature/driver-sync`。实现后合并回 `design.md`。

## 1. 已定

- `run` 改名为 `new`，**不保留 `run` 别名**。旧命令直接报未知命令。
- `new` 只负责**拉起**：创建 Session、下发第一条任务、打印 id、立即返回。不看消息、不跟随。
- `send` 只负责**下发**：打印回执（`started` / `queued` / `steered`），立即返回。
- 跟随和等待是独立命令，不挂在 `new` / `send` 上。因此不需要 `-d`。
- 不做 Alma `herdr follow` 那套：不接收“完成标准”描述，不向 personal agent 反向通知。oneagent 的 Session 状态是确定的（`completed` / `failed` / `cancelled`），跟随直接读 transcript，等待直接看终态。
- 输出分工：stdout 放数据/内容，stderr 只放错误。
- `new` 的 stdout 是一行 id；`send` 是一行回执。`--json` 时输出完整对象（`new` → Session，`send` → `{id, mode}`）。
- daemon 内部的 `store.Command.Kind` 仍是 `"run"`：那是跨机器协议，不是命令名。

```sh
id=$(oneagent new --engine claude --cwd /repo "修复失败的测试")
oneagent session follow "$id"          # 看过程
oneagent session wait "$id"            # 等结果
oneagent session send "$id" "顺便更新 README"
```

## 2. `session follow` 与 `session wait`

### `session follow S`

- 流式打印事件，直到 Session 进入终态；行格式和 `read` 共用。
- 默认从**最后一条用户消息**开始打印，避免 `send` 之后重放整段历史；`--all` 从头发送；`--after CURSOR` 显式指定起点。
- 退出码：`0` = completed，`1` = failed / incomplete，`130` = cancelled，`124` = 超时。
- Ctrl-C 只是停止观看，不杀 Session；停止仍用 `session stop`。
- `--timeout 5m`：最多看这么久，超时退出（不改 Session 状态）。

### `session wait S`

- 不打印中间过程，等到终态后把结果写到 stdout。
- 输出：最后一条 `assistant` 事件（最后一条助手回复）。
- 退出码同上；`--timeout 5m` 同样适用。
- 给脚本用：`oneagent session wait "$id" > answer.md`。

### 暂不做

- 远程（`--machine` / `--remote`）的 `follow` / `wait` 放到第二版：需要轮询数据库里的 transcript。

## 3. 标准事件与标准视图

所有 CLI 的原始输出先在**驱动**里转成标准事件；展示层只认标准事件和标准视图，不再关心是哪家 CLI。

### 3.1 标准事件（驱动输出、存储）

| type | 字段 | 含义 |
|---|---|---|
| `user` | text | 用户输入 |
| `assistant` | text | 助手回复（旧名 `text`） |
| `thinking` | text | 思考过程 |
| `tool_use` | tool, call_id, input, summary | 工具调用 |
| `tool_result` | call_id, output, output_bytes, is_error | 工具结果 |
| `notice` | text | 系统消息：模型切换、压缩、中断（旧名 `status`） |
| `error` | text | 这一轮失败 |

- 改名只在标准层；`engine.NormalizeType` 在读取旧 transcript 时把 `text` 当 `assistant`、`status` 当 `notice`，文件本身不重写。
- `turn` / `seq` / `ts` 保留，用于多轮和游标。

### 3.2 标准视图（渲染层）

视图把事件合并成“人看到的一条消息”：

| kind | 字段 |
|---|---|
| `user` | ts, turn, text |
| `assistant` | ts, turn, text |
| `thinking` | ts, turn, text |
| `tool` | ts, turn, tool, summary, state（`pending` / `ok` / `failed`）, output_bytes, output（仅失败时） |
| `notice` | ts, turn, text |
| `error` | ts, turn, text |

`tool` 是 `tool_use` + `tool_result` 按 `call_id` 合并的结果；没有 `call_id` 的 CLI（agy）按顺序配对。合并只在视图层做，驱动不合并。

### 3.3 read 的三种模式（互斥）

`read` 只留三种互斥模式，默认是 `--chat`：

| 用法 | 显示 | 内容 |
|---|---|---|
| 默认（`--chat`） | user/assistant/error | preview |
| `--full` | 全部，含 thinking、工具输入输出 | 不裁剪 |
| `--raw` | 存储的原始事件 JSON，忽略视图过滤 | 不裁剪 |
| `--json` | 当前视图 JSON（默认 chat，可配 `--full`） | 不裁剪 |

`--limit N` 对三种模式都生效，默认 50 条，`--limit 0` 显示全部。带 `--after` 时默认不限条数，且不能再传 `--limit N`：`next_cursor` 总是指向末尾，裁掉的内容再也读不到。`--chat`、`--full`、`--raw` 不能同时用。

`follow` 仍用默认预览视图（user/assistant/error + 工具一行 + notice），可配 `--chat` / `--full`。

### 3.4 preview 裁剪规则

preview 是**每条消息**的上限，不是整段输出的上限：

- 单条文本：保留前 800 字符或 12 行（取先到者），尾部提示 `… (N chars omitted, use --full)`。
- 工具成功：只显示一行 `tool summary ok size`，不显示输出。
- 工具失败：显示尾部 15 行，超出时加省略提示。
- thinking：preview 下不显示。
- 提示必须说明“还剩多少、怎么看”。存储层的 `[... N bytes omitted ...]` 保持（旧版的中文标记也认）。

### 3.5 JSON

- `--json`：输出当前视图（默认 chat），**不做 preview 裁剪**。信封沿用 `{session, status, events, next_cursor}`；有工具调用还没拿到结果时多一个 `pending`，把它传回下一次 `--after` 请求即可跨页合并。
- `--raw`：输出存储的原始事件（`tool_use` / `tool_result` 分开，含 thinking），忽略视图过滤；它自己就是 JSON，不需要再加 `--json`。
- `follow --json`：JSONL，每行一个视图项；`--raw` 时每行一个原始事件；最后一行是 `{"session","status","next_cursor"}` 摘要。

用参数而不是两个命令：查询逻辑、分页/跟随、`--after` 都一样，两个命令会让帮助面和实现翻倍；`--json` 已经存在，加一个 `--raw` 即可组合。

### 3.6 存储上限与“JSON 不截断”

`engine.Trim` 在写 transcript 前执行（`session/worker.go:406`）：工具输出 4 KiB（失败 8 KiB）、单条消息 64 KiB、工具输入字符串 1 KiB、base64 变 `[image, N KB]`，并写 `output_bytes`。

“JSON 不截断”建议定义为：**不做 preview 裁剪**；存储硬上限仍然生效，并用 `output_bytes` 和省略标记说明。若要求真正无上限，需要去掉/配置 `Trim`，代价是状态目录和数据库会存下完整工具输出和图片；作为交换，可以只在本地保留原始文件、上传时裁剪。这一点需要确认。

### 3.7 驱动职责

- 每个驱动只做“原始 CLI 输出 → 标准事件”，不含展示逻辑：`engine/claude.go`、`codex.go`、`pi.go`、`agy.go`。
- 由驱动过滤各自来源的系统噪声：Claude 的 `isSidechain` / `isMeta` / `isVisibleInTranscriptOnly`，Codex 的 AGENTS.md / `<environment_context>` / `<INSTRUCTIONS>`，Pi 的 custom 消息。
- 工具摘要统一走 `engine.Summary`（`engine/trim.go:223`）。
- 视图合并、类型过滤、preview 裁剪在 `session.Project` / 渲染层完成。

已知差距与处理：

1. **Claude 的 sidechain。** 采集原生会话时已经过滤 `isSidechain` / `isMeta`（`engine/claude_sessions.go:60`）。实时流（`claudeParser.Feed`）里的 subagent 流量目前不会出现，等真实场景确认后再加同样判断。
2. **跨页工具匹配。** 已解决：`ReadParams.Pending` / `Transcript.Pending` 携带未完成的调用，`session.ProjectWith` 让下一页的结果并回原调用；`follow` 每轮把 pending 传回去。限制：独立两次 `read --after` 之间没有地方保存 pending，第二次会把上一页开始的工具结果渲染成单独一条；需要连续跟随时用 `follow`。
3. **跨引擎一致性测试仍偏窄。** `engine/contract_test.go` 覆盖了四家的普通对话和工具场景；压缩、中断、sidechain 还需要更多用例。

## 4. 改动前的 `run` 输出（已改）

`app/cli/session.go` 曾经直接 `output(started, opts, stdout)`，`app/cli/cli.go` 永远做 JSON 编码：

- 不带 `--json`：缩进 2 格的 Session JSON；带 `--json`：单行 JSON。**内容相同，`--json` 只改缩进。**
- 输出的是启动回执，不是运行结果：`status=working`，`active.proc` 是 `{}`，`native_id` 通常还没有。
- 退出码只代表“启动成功”。实测 `--bin /usr/bin/false`：Session 最后 `failed`，`run` 仍是 exit 0。
- `--machine` 返回 daemon 自己序列化的紧凑 JSON（`daemon/daemon.go:333`），和本地格式不一致。
- 想拿 id 只能 `| jq -r .id`。

现在 `new` 默认只打印一行 id（`--json` 仍是完整 Session），拿 id 直接 `id=$(oneagent new ...)`。

## 5. 改名波及面

- 入口：`app/cli/cli.go:26`（帮助文本）、`app/cli/cli.go:109`（switch）、`app/cli/session.go:47`、`app/cli/session.go:83`。
- 测试：`app/cli/cli_test.go`（约 8 处）、`app/cli/remote_test.go`（4 处）。
- 脚本：`scripts/smoke.sh:56`、`scripts/smoke.sh:103`。
- 文档：`README.md:8`、`README.md:51`、`docs/design.md` 第 5、8 节的命令列表、`docs/driver-and-sync.md:330`。
- 不改：`daemon/daemon.go:311` 的 `case "run"`、`store.Command.Kind`、`session.RunParams` / `Manager.Run`（库内动词仍是 run）。

## 6. 其他 CLI 改进（已发现，尚未实现）

1. **`cli usage claude` 输出空白。** 文本渲染只看 `Plan` 和 `Windows`（`app/cli/clis.go:192-207`），claude 两者都空，只剩 `claude: `。建议 windows 为空时回退打 `raw` 摘要（cost、duration、tokens）。
2. **`stop` 静默丢弃排队消息。** `session/manager.go:478` 直接 `s.Queue = nil`；`send` 曾经回过 `queued`，但 transcript 无记录。建议 stop 返回丢弃条数，或写一条 `notice` 事件。
3. **~~`stop` 把 `done` 改写成 `stopped`。~~ 已改：`stop` 对终态是 no-op，丢弃的排队消息数写进 `notice`。
4. **`--resume` 后同一对话在列表里出现两条。** 新旧 Session 共享 `native_id`，`session list` 无关联提示，新 Session 的 `read` 也只有续聊后的内容。建议列表标出 `resumed_from` 或按 native_id 分组。
5. **~~帮助体系。~~ 已改：** 命令树改用 cobra（`app/cli/root.go`）。根帮助只列命令，`session` / `cli` 只列子命令，叶子的 flag 说明和默认值由 pflag 从声明处生成，不会再和实现漂移。`oneagent help session list` 等价于 `oneagent session list --help`。注意 pflag 允许选项写在位置参数之后，单横线长选项（`-engine`）不再被接受。
6. **输出契约不一致。** `show/set/stop` 仍是默认 JSON；建议统一成“默认文本、`--json` 给机器”。
7. **`session list` 的 NAME 默认为空。** 已改：没传 `--name` 时用首条 prompt 生成 `title`，列表第一列显示 name，其次 title。
8. **没有删除/清理命令。** `~/.local/state/oneagent` 只增不减。建议加 `session rm`（或 `prune --older`）。
9. **`cli models claude` 的 EFFORTS 整列为空。** 该来源没有 effort 数据，建议整列省略。
10. 默认使用 `--approval default`。只有本机显式选择 `--approval bypass` 才请求跳过权限。
11. **时间格式不一致。** `read`/`list` 本地时间不带年份，`show` 用 UTC ISO。建议统一到本地时间（或在 `--json` 里保留 ISO）。

## 7. 已确认

- 标准事件改名：`text` → `assistant`、`status` → `notice`；读取旧 transcript 时做别名。
- preview 是每条消息的上限：800 字符 / 12 行。
- JSON 不做 preview 裁剪；存储层的 `Trim` 上限保留。
- JSON 用 `--json`（视图）+ `--raw`（原始事件），不拆成两个命令。
- 三种互斥视图：默认 / `--chat` / `--full`。
