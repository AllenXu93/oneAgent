# oneAgent 使用说明

下面的输出都来自真实运行：这台机器装了 Claude Code，没装 Codex、pi、agy，模型是 haiku。ID、时间和版本在你的机器上会不同。

想自己跑一遍，用 `scripts/try.sh`，见最后一节。

选项可以写在位置参数之前或之后；`new` 在第一个位置参数处停止解析，任务文本以 `-` 开头时写在 `--` 之后；`send` 的选项要写在 S 之前，S 之后的内容都是消息，`--` 可写可不写。选项一律用双横线（`--engine`），单横线长选项如 `-engine` 不再支持。每个命令都接受 `--json`（结构化输出）、`--state-dir DIR`、`--config PATH`。

## 项目记忆

在桌面 App 的 **设置 → 记忆设置** 中全局开启，或关闭全局后勾选工作空间。所有空间共用一套规则。可同时启用原 Agent 空闲分叉复盘和每日定时整理，自动归档只作用于复盘分支。启动时只注入核心记忆，续聊按需检索。勾选「向 Agent 注入记忆 Skill」即可复用当前 Agent。「对话记忆提取」可选每日分批复盘或每轮提取，自动跳过简单问候和用量查询。在 **记忆管理** 中搜索、修改、置顶和删除记录。注入内容会交给当前模型，独立 CLI 还会收到用户消息中的候选原句。详见[本机项目记忆](project-memory.md)。

## 管理 CLI

### 看装了哪些

```console
$ oneagent cli list
CLI     VERSION                PATH
claude  2.1.318 (Claude Code)  /home/ubuntu/.local/bin/claude
```

`--all` 列出所有支持的 CLI，没装的会显示安装命令：

```console
$ oneagent cli list --all
CLI     VERSION        PATH                            INSTALL
agy     not installed  -                               bash https://antigravity.google/cli/install.sh (downloaded, sha256 recorded)
claude  2.1.318 (Claude Code)  /home/ubuntu/.local/bin/claude  
codex   not installed  -                               npm install -g @openai/codex
pi      not installed  -                               npm install -g @earendil-works/pi-coding-agent
```

`--check` 再查一次最新版本，需要联网：

```console
$ oneagent cli list --all --check
CLI     VERSION                PATH                            LATEST   INSTALL
agy     not installed          -                               1.2.3    bash https://antigravity.google/cli/install.sh (downloaded, sha256 recorded)
claude  2.1.318 (Claude Code)  /home/ubuntu/.local/bin/claude  2.1.318  
codex   not installed          -                               ?        npm install -g @openai/codex
pi      not installed          -                               0.9.4    npm install -g @earendil-works/pi-coding-agent
```

### 安装和升级

先打印要执行的命令，再执行，输出直接显示在终端。`--dry-run` 只打印：

```console
$ oneagent cli install --dry-run pi
run: npm install -g @earendil-works/pi-coding-agent
```

```console
$ oneagent cli upgrade --dry-run claude
run: /home/ubuntu/.local/bin/claude update
```

升级用的是引擎解析出的二进制（显式覆盖、`[bin]` 配置、`ONEAGENT_BIN_<ENGINE>` 环境变量或默认命令），不走 PATH 里碰巧排在前面的另一份。

Claude 和 agy 的安装脚本不会从网络直接管道给 shell：脚本必须来自 https（跳转到非 https 会被拒绝），先下载到临时文件、算出 SHA-256 并写进 `Action`（`--json` 里是 `url` 和 `sha256`），再用固定的解释器运行这个文件。Windows 上优先用 PowerShell 7（`pwsh`），没有就退回自带的 `powershell`，并以 `-NoProfile -ExecutionPolicy Bypass -File` 运行。注意哈希只是记录下来供审计，并不和期望值比对；要真正校验，由宿主自己检查 `Action.SHA256` 后再决定是否信任。`Action.Command` 里的临时脚本路径在调用返回后已经删除，只用于展示。

`--dry-run` 也会下载脚本（否则算不出哈希），所以它不是完全离线操作。

同一个 CLI 的安装和升级按 CLI 加跨进程文件锁，两个进程同时装同一个 CLI 时只有一个真正执行。锁文件在用户缓存目录下（Linux 是 `~/.cache/oneagent/locks`，macOS 是 `~/Library/Caches/oneagent/locks`），不同用户同时装同一个包不会互相等待。持有锁的进程每 30 秒刷新一次锁；持有者崩溃后约 2 分钟，锁会被等待者接管。

不带名字的 `cli upgrade` 升级所有已安装的 CLI。安装和升级命令的默认环境是 `engine.AgentEnv()`，它会去掉 oneAgent 和 Senate 自己的服务凭证（`ONEAGENT_*`、`SENATE_*`、`SENTA_*`）。用私有 npm 源的机器由宿主通过 `RunParams.Env` 显式传入所需变量（比如 `NPM_TOKEN`），oneAgent 不读宿主的凭证。没有 npm 时，`cli install pi` 会报错说明需要先装 Node.js，不会替你装。Codex 统一用安装它的 npm 包升级，不依赖各渠道不一定可用的 `codex update`。

### 模型

```console
$ oneagent cli models claude
source: builtin
MODEL   NAME    EFFORTS  IMAGES
opus    Opus             yes
sonnet  Sonnet           yes
haiku   Haiku            yes
fable   Fable            yes
```

来源有四种：`cli`（CLI 自己列出）、`config`（来自配置）、`builtin`（内置别名，没有实际核对）、`unavailable`。

### 额度

```console
$ oneagent cli usage
claude: subscription
  Current session: 33% used, resets 11-05 16:40
  Current week (all models): 4% used, resets 11-12 10:00
```

Claude、Codex 和 Antigravity CLI（agy）支持。agy 报告按模型组共享的周额度和五小时额度。Grok 订阅在原生 CLI 的 `/usage` 或 Grok 网页的设置中查看，Pi 取决于所选供应商。

桌面端点底栏「已用」可查看本机订阅额度和重置时间。「设置 → Agent」可切换到其他机器。「使用详情与历史」打开消耗统计，按所选时间范围汇总 token 和估算费用。

## 运行 session

### 启动

```console
$ oneagent new --engine claude --cwd /tmp/demo --model haiku --effort low --name demo 创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
5b3bfe0b974a78a5b1ded047
```

`new` 只负责启动，文本输出只有 Session ID，可以直接 `id=$(oneagent new ...)`。进度用 `session follow` 跟到结束，结果用 `session wait` 等，详情用 `session show`。

```console
$ oneagent session follow 5b3bfe0b974a78a5b1ded047
11-05 12:07 user  创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
11-05 12:07 tool  Bash  printf 'hi' > hello.txt && cat hello.txt     ok  2 B
11-05 12:07 assistant  我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
11-05 12:07 notice  model: claude-haiku-5-5, effort: low
-- status=completed next_cursor=1004
```

`follow` 默认从最后一条用户消息开始，`--all` 从头。`--timeout 5m` 超时退出码 124。`session wait` 不打印过程，只输出最后一条回复：

```console
$ oneagent session wait 5b3bfe0b974a78a5b1ded047
我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
```

`--model` 和 `--effort` 可选，不写就用 CLI 的默认值。`--effort` 的档位是 `off minimal low medium high xhigh max`，CLI 不支持的档位就近映射；只有 `off` 不支持时直接报错。

引擎可以是 `agy`、`claude`、`codex`、`grok`、`pi`。默认不要求 CLI 跳过审批。Codex 非交互模式使用工作区写入沙箱，不能批准越界操作。其他引擎仍受原生权限和本机配置控制。桌面新建对话时可开启[审批与问答](session-agent-actions.md)。

`--env NAME=VALUE` 给这个 session 的每一轮设置一个环境变量，可重复。它和进程自己的环境合并，同名时以它为准；`ONEAGENT_*`、`SENATE_*`、`SENTA_*` 和 `CLAUDECODE` 不会从本进程继承。值保存在 session 的元数据文件里，不出现在 `session show` 的 JSON 输出中：

```sh
oneagent new --engine claude --env SENATE_BOT=kf-1 --cwd /repo "处理这个工单"
```

`--machine` 不能和 `--env` 一起用：环境变量只在本机生效，不经过数据库。

`--system-prompt TEXT` 给每一轮一个系统提示词（claude、codex、pi；agy 只在配合 `--no-tools` 时支持），`--no-tools` 只回答、不执行工具。CLI 不支持的能力在 `new` 时就报错，不会等到第一轮跑起来。宿主不传 CLI 专用参数：需要的话由驱动收进对应的字段（例如 pi 的工具超时）。

```sh
oneagent new --engine claude --system-prompt "回答尽量短" --cwd /repo "处理这个工单"
```

`--image PATH` 给第一轮附一张图片，可重复。Claude、Codex、Pi 和支持 ACP 图片输入的 Grok、Antigravity CLI 可以接收图片。带图片的消息在 `send` 上会排到下一轮。

`--label NAME=VALUE` 给 session 打标签，可重复，全部匹配才列出来。标签是给调用方用的，例如宿主记下自己的智能体 ID、用途；`session set --label` 和 `--unlabel` 修改，已结束的 session 也能改：

```sh
oneagent new --engine claude --label host=senate --label purpose=chat --cwd /repo "处理这个工单"
oneagent session list --label host=senate
oneagent session set --label purpose=route --unlabel host 5b3bfe0b974a78a5b1ded047
```

`--image`、`--system-prompt`、`--no-tools` 和 `--label` 都只在本机生效，不能和 `--machine` 一起用。

### 查看列表

```console
$ oneagent session list
NAME  STATUS  ENGINE  UPDATED      ID                        CWD
demo  completed  claude  11-05 12:07  5b3bfe0b974a78a5b1ded047  /tmp/demo
```

第一列是名称：`--name` 指定的值；没指定时用第一段任务的第一行（`title`）。`--name` 在 claude 和 pi 上还会传给 CLI 自己（claude 的 `--name`、pi 的 `--name`），所以 CLI 的 resume 列表和终端标题也一致；codex/agy 没有对应的启动参数，名字只存在 oneagent 里。第二、三列是状态和引擎。

默认把两类 session 合在一起，只显示运行中或在等回答的（放弃的旧会话不算），按更新时间倒序，最多 20 行；更多时末尾会提示。`--all` 显示所有状态，最多 100 行（`--limit N` 自己定），`--managed` 只看 oneagent 拉起的，`--archived` 只看归档过的。`--cwd DIR` 只看这个目录和它的子目录（相对路径先展开成绝对路径），`--engine NAME` 只看一个引擎，`--label NAME=VALUE` 只看带这个标签的（可重复，全部匹配）。有标签时表格多一列 `LABELS`：

```sh
oneagent session list --cwd ~/work --engine claude
```

`session search QUERY` 在标题、消息正文和工具输出里做不区分大小写的子串匹配，托管和采集到的 session 都搜；同样接受 `--cwd`、`--engine` 和 `--limit`，默认 20 行：

```sh
oneagent session search "flaky test"
oneagent session search --cwd ~/work --engine codex "panic"
```

采集到的 session 在本地库上用 SQL 完成子串匹配（`--remote` 时是 Postgres 的 `strpos`）；oneagent 托管的 session 直接读它自己的事件文件。没有 daemon 在跑时，`list` 会先做一次增量采集；有本地库时这一步通常只要几毫秒。

状态的含义：

| 状态 | 含义 |
|---|---|
| `in_progress` | 执行中 |
| `incomplete` | 没跑完，可以继续；等回答或被打断 |
| `completed` | 这一轮完成，可以继续 `send` |
| `failed` | 失败 |
| `cancelled` | 已取消，不能再 `send`；续聊用 `new --resume` |

`stop` 对已经结束的 session 是 no-op：终态不会被改写。

用 `session archive` 收起会话。默认列表和 `--all` 隐藏已归档的会话，`session list --archived` 可以查看，`session unarchive` 可以恢复。S 可以是托管 ID 或 `engine:native_id`。

请先结束当前轮次，并关闭仍在写入该会话的原生终端。恢复后可以继续发送。归档不会删除对话。

| 引擎 | 归档和恢复范围 |
| --- | --- |
| Codex | 调用原生 `thread/archive` 和 `thread/unarchive`。原生操作失败时保留原标记 |
| Claude Code、Pi、Grok | 对本地会话主记录文件追加 `.oneagent-archived` 后缀，恢复时原位改回。若发现多份记录或恢复目标已存在，操作会失败。未发现原生文件时只标记 oneAgent 记录。这不会修改云端会话或第三方索引 |
| AGY | oneAgent 内归档。原生界面另见 [Agent View](https://antigravity.google/docs/cli/agent-view/) 的 F3 归档和恢复操作 |

```sh
oneagent session archive 5b3bfe0b974a78a5b1ded047
oneagent session archive claude:c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
oneagent session list --archived
oneagent session unarchive 5b3bfe0b974a78a5b1ded047
```

归档标记会随会话行同步到共享库（有 uploader 时），所以 `session list --remote --archived` 看到的结果一致。

### 查看详情

```console
$ oneagent session show 5b3bfe0b974a78a5b1ded047
id         5b3bfe0b974a78a5b1ded047
name       demo
title      创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
engine     claude
status     completed
cwd        /tmp/demo
model      claude-haiku-5-5
effort     low
model_set  haiku
native_id  c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
turns      1
```

有标签时每个标签一行，`label:NAME`，`--json` 里在 `labels` 下。

### 读内容

三种模式：默认是 chat（只看对话，每条仍做 12 行 / 800 字符预览），`--full` 看全部已存内容，`--raw` 输出原始事件的 JSON。

```console
$ oneagent session read 5b3bfe0b974a78a5b1ded047
11-05 12:07 user  创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
11-05 12:07 assistant  我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
-- status=completed next_cursor=1004
```

`--full` 是所有已存内容，含 thinking 和工具输入输出：

```console
$ oneagent session read --full 5b3bfe0b974a78a5b1ded047
[user] 创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
[tool_use] Bash {"command":"printf 'hi' \u003e hello.txt \u0026\u0026 cat hello.txt","description":"Create hello.txt with content hi in work directory"}
[tool_result] hi
[assistant] 我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
[notice] model: claude-haiku-5-5, effort: low
-- status=completed next_cursor=1004
```

`--raw` 把存储的事件原样输出成 JSON（工具调用和结果分开，含 thinking）：

```console
$ oneagent session read --raw 5b3bfe0b974a78a5b1ded047
{"session":"5b3bfe0b974a78a5b1ded047","status":"completed","events":[{"type":"user","text":"创建文件 hello.txt，..."},...],"next":1004}
```

`--limit N` 对三种模式都生效，默认 50 条，超过时取最近的 N 条，`--limit 0` 显示全部。输出最后一行的 `next_cursor` 传给 `--after`，下次取到游标之后的全部新内容；`--after` 不能和 `--limit N` 同时用，否则被裁掉的内容再也读不到。

本机 `read` 和 `follow` 通过 oneAgent daemon 读取同一段会话。首次调用会按需启动 daemon。使用 `session list` 的 `ID`（JSON 中的 `conversation_id`）。oneAgent 创建的对话沿用首次生成的 ID，已有原生对话沿用 `engine:native_id`，接管后 ID 保持一致。旧托管 ID 也能用于读取这段对话。

`read` 返回 SQLite 历史和 worker 最新事件。把它的 `next_cursor` 交给 `follow --after` 即可接着看。JSON 跟随输出在每批最后一条事件带 `next_cursor`。纯原生对话等 collector 写入新事件，直到退出或 `--timeout` 到期。托管对话默认在轮次结束时退出，加 `--keep-open` 可跨轮继续等。`--json --raw --deltas` 也可以看 worker 的逐字增量。

工具输出存储时会裁剪：超过 4 KiB 只留开头和结尾各 2 KiB，失败的超过 8 KiB 时留开头 2 KiB 和结尾 6 KiB。完整内容在 CLI 自己的文件里。

### 等待其他会话结束（listen）

`oneagent session listen S`（别名 `oneagent session watch S`）在另一个会话的一轮结束时通知当前这个 agent 会话。它注册完立即返回，不阻塞终端：

```console
$ oneagent session listen 5b3bfe0b974a78a5b1ded047
listening: 5b3bfe0b974a78a5b1ded047 (turn turn_93f22cf5721442c8a368403f) -> 6af1b7ff7c7cf2bb3e3b5fca
```

它只能在 oneAgent 启动的 agent 里运行：`ONEAGENT_SESSION_ID` 是接收通知的会话，没设置时会报错；会话不能监听自己，已取消的会话也不能作为接收方。

注册的目标轮次按这个顺序取：目标有排队时取最后排队的一轮，否则取正在跑的一轮，都没有就取它最后一轮。所以目标当时已经结束的话，下一次检查就会直接通知。

目标进入 `completed`、`failed`、`incomplete` 或 `cancelled` 后，daemon 往接收方入队一条消息：

```text
[oneAgent session notification]
session: 5b3bfe0b974a78a5b1ded047
turn: turn_93f22cf5721442c8a368403f
status: completed
```

失败时多一行 `error:`。同一条 `target + listener + turn` 只通知一次，发出后记录即删除；重复注册同一个目标是幂等的。`--json` 输出 `{target, listener, turn_id}`。

和 `session wait` 的区别：`wait` 阻塞当前终端直到结束；`listen` 立即返回，把结果作为一条新消息交给接收方会话，接收方可以继续做别的事，结束时被唤醒。记录写在状态目录的 `session-watches.json`，daemon 在会话 journal 有写入时检查，空闲时不轮询（监听机制见 [daemon 事件驱动](daemon-event-driven.md)）。

### 接管会话（attach）

`oneagent attach S` 把终端交给会话自己的 CLI：oneagent 直接 exec 掉，终端变成这个 CLI 的交互界面，工作目录是会话的 CWD。S 可以是托管 ID，也可以是采集到的 `engine:native_id`。

```sh
oneagent attach 5b3bfe0b974a78a5b1ded047
oneagent attach --terminal claude:c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
```

按引擎选命令：

- Claude Code 的会话如果还在 `claude agents` 里作为后台 job 运行，跑 `claude attach <job>`，把这个 job 交给当前终端，job 继续在 Claude Code 里跑；
- 其余情况走各 CLI 的交互式续聊：`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`。

默认替换当前进程；加 `--terminal` 新开一个终端窗口，当前进程没有终端（stdin/stdout 不是 TTY）时也会自动开窗口。托管 session 还在 `in_progress` 时会被拒绝，避免两个进程同时写同一个原生 session，先 `stop` 或等它结束。跨机器的 session 不在这台机器上，需要在拥有它的机器上执行。

### 继续对话

```console
$ oneagent session send 5b3bfe0b974a78a5b1ded047 用一句话回答：hello.txt 里是什么
5b3bfe0b974a78a5b1ded047 started
```

回执的最后一个词说明发生了什么：

| 回执 | 含义 |
|---|---|
| `started` | session 原本空闲，开始新一轮 |
| `steered` | 加入正在运行的这一轮（agy ACP、Claude、Codex、Grok、pi） |
| `queued` | 排到下一轮（CLI 无法接收本轮追加，或消息带了 `--model`、`--effort`、`--env`、`--system-prompt`） |

`session send --env NAME=VALUE` 只给这条消息开始的那一轮，覆盖 session 上同名的值，之后的消息回到 session 的值。已经跑起来的进程换不了环境，所以带 `--env` 的消息不会 `steered`，而是 `queued`。

`session send --image PATH` 给这一轮附图片（可重复）。oneAgent 正在执行的 Codex 和 Claude Code 轮次支持带图插话，原 Codex 窗口控制的轮次只能排队。`session send --system-prompt TEXT` 替换 session 的系统提示词，从这条消息起生效，之后的消息也用它；只想给新 session 设，用 `new --system-prompt`。

```console
$ oneagent session read --chat --limit 2 5b3bfe0b974a78a5b1ded047
11-05 12:07 user  用一句话回答：hello.txt 里是什么
11-05 12:07 assistant  hello.txt 里的内容是 `hi`。
-- status=completed next_cursor=1234
```

### 切换模型和思考强度

`oneagent new --engine codex --approval interactive "检查改动"` 创建可交互审批的会话。`oneagent session set --approval interactive S` 修改本机空闲托管会话。可选值为 `default`、`interactive`、`no-tools`、`bypass`。`default` 清除显式覆盖，原生续聊沿用引擎策略。`bypass` 请求跳过权限检查，仅限可信的本机任务。桌面端点输入框左下角「＋」旁的当前权限，手机端点会话标题 → 权限 → 修改。开启 Full 仅限执行机桌面或本机 CLI。详见[会话权限](session-agent-actions.md)。

`session set` 从下一轮起生效，不发消息。`session send --model M --effort E` 从这条消息起生效。

`session set --name N` 给 session 改名（折叠空白、截到 300 字节），只改 oneagent 自己列表和搜索里的名字，已停止的 session 也能改；CLI 自己的会话名不会变（claude/pi 只在 `new` 时通过 `--name` 写入，codex/agy 没有对应参数）。

`session set --label NAME=VALUE` 设置或替换标签，`--unlabel NAME` 删除，可重复。标签和名称一样只属于 oneagent，不传给 CLI。

```console
$ oneagent session set --name "登录修复" 5b3bfe0b974a78a5b1ded047
$ oneagent session set --effort medium 5b3bfe0b974a78a5b1ded047
id           5b3bfe0b974a78a5b1ded047
name         demo
engine       claude
status       completed
cwd          /tmp/demo
model        claude-haiku-5-5
effort       low
model_set    haiku
effort_next  medium
native_id    c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
turns        2
```

下一轮之后，transcript 里能看到实际生效的值：

```console
$ oneagent session read --full --limit 4 5b3bfe0b974a78a5b1ded047
[assistant] hello.txt 里的内容是 `hi`。
[user] 只回答 OK
[assistant] OK
[notice] model: claude-haiku-5-5, effort: medium
-- status=completed next_cursor=1524
```

### 续用与分叉原生会话

被 `stop` 取消的 session 不能再 `send`，但可以接着聊。`new --resume N` 用 CLI 自己的原生会话 ID 续聊：

```sh
oneagent new --engine claude --cwd /repo --resume c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf "接着做"
```

这**不是分叉**：新旧两个 session 指向同一份原生对话，任何一边写进去的内容另一边都看得到。要保留原对话、从它分出一条新线，加 `--fork`：

```sh
oneagent new --engine claude --cwd /repo --resume c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf --fork "换一种思路"
```

`--fork` 从当前会话末尾分叉。新 session 的 `forked_from` 记录来源，原会话保持不变。分叉会一直持续到 CLI 报出新的原生 ID（通常是第一轮）；在那之前就算某轮失败，下一轮也会重新从原会话分叉，不会写回原会话。重新分叉用的是原会话当时的最新内容，不是第一次 fork 时的内容。分叉只读原会话，所以原会话正在被使用时也能分叉，包括这一轮还没跑完；不带 `--fork` 的续聊才会报 busy。Codex 使用 `thread/fork`，Agy 使用 ACP 的 `session/fork`。如果 Agy 没有声明分叉能力或没有返回独立会话 ID，oneAgent 会停止发送。

claude 还能从对话中间的某条消息分叉，用 `--fork-at`（隐含 `--fork`）：

```sh
oneagent new --engine claude --cwd /repo --resume c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf --fork-at 2 "换一种思路"
```

值可以是原生消息 ID（Claude transcript 里的 `uuid`），或 `N` / `turn:N` 表示原会话的第 N 轮——oneAgent 从自己记录的事件里找到那一轮的消息 ID。新会话保留到那条消息为止，后面的内容全部丢掉，所以源会话即使还在往下跑也没关系。`session show` 多一行 `fork_at`：

```console
$ oneagent session show 7779b5f5daa5473a7de6fc50
id           7779b5f5daa5473a7de6fc50
title        What is the codeword? Answer with just the word.
engine       claude
...
forked_from  ae4c0cc2-5e47-46a3-944e-6fa96cc1d148
fork_at      22b0adeb-2707-4fe1-8b89-24ec8b4e377b
```

turn 号只能解析到这一轮里带原生 ID 的消息（Claude 的 assistant 和工具结果；重新播放的 user 消息不带），超出已记录范围会报错并给出记录的最后一轮。pi 没有这个能力，带上 `--fork-at` 会被拒绝；跨机器时命令版本 4 起才支持，旧 daemon 会直接拒绝而不是退化成整段分叉。

换引擎（比如 Claude 换 Codex）没有原生续聊的办法，要用 `new --from` 导入历史，见下一节。

### 换引擎接着聊

工具调用没法跨 CLI 重放，所以换引擎是**新开一个 session**，把旧对话作为上下文导入：

```sh
oneagent new --engine codex --cwd /repo --from 5b3bfe0b974a78a5b1ded047 "接着把剩下的测试修完"
```

只复制旧 session 的 user/assistant 文本（chat 视图），作为新 CLI 的第一条消息；导入的消息在 transcript 开头标 `imported: true`，`session show` 会多一行：

```console
$ oneagent session show <新 ID>
...
imported_from  5b3bfe0b974a78a5b1ded047
turns          1
```

上限是 200 条消息或 32 KiB。超过时不导入任何历史（任务照常执行），transcript 里会有一条 `notice` 说明原因；这是 UHP `input_history` 的退化规则。`--from` 不能和 `--resume` 同时用，也不能和 `--machine` 同时用。

### 压缩

```console
$ oneagent session compact 5b3bfe0b974a78a5b1ded047
5b3bfe0b974a78a5b1ded047 started
```

压缩排在当前这一轮之后，结果写在 transcript 里：

```console
$ oneagent session read --full --limit 3 5b3bfe0b974a78a5b1ded047
[assistant] OK
[notice] model: claude-haiku-5-5, effort: medium
[notice] compacted: 20992 → 5210 tokens
-- status=completed next_cursor=1642
```

Claude、Codex、pi 支持。Codex 拿不到压缩前后的 token 数。

### 停止

```console
$ oneagent session stop 5b3bfe0b974a78a5b1ded047
id         5b3bfe0b974a78a5b1ded047
name       demo
title      创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
engine     claude
status     completed
cwd        /tmp/demo
model      claude-haiku-5-5
effort     medium
model_set  haiku
native_id  c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
turns      4
```

示例里 session 已经完成，所以 `stop` 不会改它的状态。取消一个正在运行的 session 会把它变成 `cancelled`；取消后不能再发消息：

```console
$ oneagent session send 5b3bfe0b974a78a5b1ded047 不应该成功
error: session is cancelled; start a new one with new --resume to continue this conversation
```

## 采集所有 session

采集读 CLI 自己的会话文件，所以手动启动的 session 也能看到。

```sh
oneagent daemon    # 常驻：持续采集到本地库；配了 [database] 再上传
oneagent sync      # 跑一次采集和上传后退出
oneagent sync --reparse   # 所有会话文件从头重读，替换已存内容
```

`--reparse` 用于"解释方式变了"的升级：增量采集按文件大小和 mtime 跳过没变化的文件，所以解析器修了 bug、或者新增了此前没提取的字段（比如 token 用量）时，旧会话不会自动补上。升级到带用量采集的版本后跑一次，历史 session 才有用量和价格（2700 个会话约 97 秒）。它替换已存事件，配了 `[database]` 时也会先把删除同步上去再重传，所以只在需要时跑。

```console
$ oneagent sync
collected into the local database
```

想让 daemon 随登录启动、退出后自动拉起，装成登录服务：

```sh
oneagent daemon install     # macOS: launchd agent；Linux: systemd 用户单元
oneagent daemon uninstall   # 停止并移除
oneagent daemon stop        # 停止当前状态目录下的 daemon（装成服务后会被自动拉起）
```

服务运行安装时这个二进制，并带上安装命令的 `--config`、`--state-dir`。安装前会先停掉手动启动的 daemon，否则它占着状态目录锁，服务会反复重启。macOS 日志在 `~/Library/Logs/oneagent/daemon.log`；Linux 用 `journalctl --user -u oneagent-daemon`，没有常驻登录会话的主机需要 `loginctl enable-linger $USER`。

`session list` 默认把托管和采集到的 session 合在一起。没有 daemon 在运行时，它会先做一次增量采集：

```console
$ oneagent session list --limit 5
NAME                               STATUS       ENGINE  UPDATED      ID                                           CWD
创建文件 hello.txt，内容是 hi       in_progress  claude  11-05 12:06  claude:76e5bafe-5b68-4ab9-8c90-d9e863563e2d         /tmp/oneagent-try.JplAhy/work
Run the shell command: sleep 60...  incomplete   claude  11-05 11:57  claude:9427b385-44a8-4184-b40b-d164a0ed0fa4         /tmp/oa.dRbXFT/work
```

读采集到的 session，把 S 写成 `引擎:原生ID`：

```sh
oneagent session read claude:9427b385-44a8-4184-b40b-d164a0ed0fa4
```

页脚的 `-- usage of shown events:` 按模型汇总这一页的 token 用量并给出美元估价（列表价，读取时计算）。价格表本身可以查：

```sh
oneagent pricing                  # 全部价格行
oneagent pricing gpt_5.1-codex    # 按 CLI 报告的模型名解析（含别名）；--json 给结构化结果
```

价格行是厂商自己的列表价（`pricing.Rates.Provider` 记着是哪家）。模型 id 前面的命名空间（`tokenhub/`、`moonshotai/`、`funcloud/`、`anthropic/` 等）在解析时去掉，按模型本身的行计价，和 agentsview 的做法一致；表里还没有 GLM 的行，所以带 `muses/`、`bailian/`、`zhipu/` 前缀的 GLM 和裸 `glm-5.2` 一样算未定价（agentsview 只给裸 `glm-5.2` 定价）。Kimi 的 `kimi-for-coding` 是 Kimi For Coding 订阅套餐的报告名（套餐按月计费，本身没有 token 单价），这里按它当前提供的 `kimi-k2.8-preview` 的 API 列表价折算，高速版 `kimi-for-coding-highspeed` 按 `kimi-k2.7-code` 折算；直接报告 `kimi-k3` 或 `kimi-k2.8-preview` 的调用各按自己那一行。Gemini 3.8 Flash 按 0.75/3.75、缓存 0.075 计价（`agy` 的会话）。

按天、周或月汇总 token 用量和估价（默认按天；`--remote` 汇总库里所有机器）：

```sh
oneagent cost [--week|--month] [--from 2026-11-01] [--to 2026-11-07] [--engine codex] [--remote]
```

```console
$ oneagent cost --week
PERIOD    MODEL           CALLS  IN      OUT     CACHE    COST
2026-W45  gpt-5.6-sol     210    16.3M   1.2M    666.6M   $451.6
2026-W45  deepseek-flash  417    450.2K  214.3K  51.0M    $1.063
-- total ~$452.7
```

单个会话的总费用（整个 transcript，不只当前页）：`oneagent cost --session ID`。ID 可以用列表里的 `engine:native_id`，也可以直接用托管会话 ID；该会话下挂的 subagent transcript 和 agy 的隐藏 usage 子源一并计入。`--remote` 时 ID 写成 `machine:engine:native_id`。`--session` 不能和 `--week`、`--month`、`--from`、`--to`、`--engine` 同时用。

```console
$ oneagent cost --session claude:eedea14b-db3a-42ff-924f-c193323d514c
MODEL                CALLS  IN      OUT     CACHE   COST
openai/gpt-5.6-luna  1721   408.5K  1.0M    108.0M  $26.82
bailian/glm-5.2      1318   2.3M    371.2K  69.9M   -
-- claude:eedea14b-db3a-42ff-924f-c193323d514c total ~$26.82; unpriced: bailian/glm-5.2
```

加 `--json` 输出 `{"session", "models": [{model, calls, input, output, cache_read, cache_write, cost_usd}], "cost_usd", "unpriced"}`，方便脚本读取。

周期按本机时区划分（`--from`/`--to` 也是本地日期，`--to` 当天含在内）。计价按每次调用发生的时间取当时的费率：改过价的模型（如 2026-07-30 的 GPT-5.6 Luna/Terra、2026-08-21 的 GPT-5.6 Sol）历史部分按旧价，DeepSeek 的峰谷价按 UTC 时段（01:00-04:00、06:00-10:00）区分，`oneagent pricing MODEL` 会列出这些 band。OpenAI 的 GPT-5.4/5.5/5.6/6.x 有长上下文档：单次请求的 prompt（输入加缓存）超过 272,000 token 时，整次请求按输入和缓存 2 倍、输出 1.5 倍计价（`pricing.LongContextRates`）；Claude 的 1M 上下文在窗口内是统一价，没有这一档。同一个 API 调用被 fork/resume 复制进多个 session 文件时（Claude 的 `message.id` 相同）只计一次；Codex 的 fork 文件第一个累计总量是父会话的计数，只当基线，不重复计入。`session show`（托管和采集两种）在正文之后还会给出一个 `usage:` 块，按模型列出整个 transcript 的 token 汇总和估价。没有价格行的模型照样计入 token 列并在末尾点名，所以总价是下限而不是精确值。Claude subagent 的 transcript（`subagents/agent-*.jsonl`）也采集并计入用量，它们不单独出现在 session 列表里。pi 的用量取自每条 assistant message 上的 `usage`（一次调用一行，`responseId` 用作去重 id）；agy 的 transcript 里没有 token 数，用量在 `conversations/*.db` 的 protobuf step 里，以一个挂在原 session 下的隐藏 usage 源采集，宿主目录未知时也照样保留，因为它确实是已经发生的调用。这两个来源都和 subagent 一样不出现在 session 列表里。

采集到的 session 的 `in_progress`、`incomplete` 是从文件推断的，不是事实：最后一条是未完成的工作时，10 分钟内有更新算 `in_progress`，否则算 `incomplete`（原因是 `interrupted`）；在等回答时是 `incomplete`（原因是 `input_required`）。

本地库在 `~/.local/state/oneagent/oneagent.db`。一台有 2435 个原生 session 的机器首次采集约 80 秒，本地库约 460 MB；之后文件没变化时每次约 1 秒（主要花在检查文件 mtime）。常驻 `oneagent daemon` 可以让 `session list` 直接读库，不再现采。

## 本地事项管理

OneAgent 可以把本机 Agent 的进展与已有工作记录整理到独立的 `work.db`。默认关闭。启用后，已有的 daemon 负责核对会话和轮次，后台按规则补记文件交付，无需再运行模型或独立服务。

### 选定目录

在 `~/.config/oneagent/config.toml` 中加入允许记录的项目目录，使用项目的实际路径。原有 `[collect].exclude_dirs` 继续生效。建议从一个项目开始。

```toml
[work]
roots = ["/absolute/path/to/project"]
```

配置由 daemon 启动时读取。确保 CLI 和正在运行的 daemon 都支持 `work`，并且两者使用同一个状态目录。现有 daemon 若由桌面托管，需同步更新宿主。只更新命令行程序不会给旧 daemon 增加接口。没有运行中的 daemon 时可用 `oneagent daemon` 在前台启动。用 `oneagent work list --json` 检查，空列表为 `[]`。命令不会自行启动或替换服务。

### 让原生 Agent 主动记录

只需要自动补记时可跳过本节。下面的命令预览实际的可执行文件路径、个人指令文件和改动。选用哪个入口就安装哪一个。

```sh
oneagent work instructions install codex
oneagent work instructions install claude
oneagent work instructions install gemini
```

加 `--apply` 才写入。Codex 优先选择 `$CODEX_HOME/AGENTS.override.md` 中已有的非空规则，否则使用 `AGENTS.md`，默认目录为 `~/.codex`。Claude Code 使用 `$CLAUDE_CONFIG_DIR/CLAUDE.md`，默认目录为 `~/.claude`。工具只管理带标记和校验值的一段内容，手改该段会停止自动替换。模板绑定当前程序的绝对路径和安装时的项目目录范围。变更程序路径或配置后，重新预览并应用。

| 入口 | 归属方式 |
| --- | --- |
| Codex、Claude Code | 采集匹配的调用与回执，核对合并后的会话与轮次。无有效上报时，部分单文件写入可补记 |
| Gemini CLI | 在本机对应项目的近期 JSONL 中查找唯一有效回执，关联原生会话、用户消息及工具调用。指令文件为 `~/.gemini/GEMINI.md` |
| AGY、Pi、Grok、OpenCode | 用 `agy`、`pi`、`grok`、`opencode` 管理各入口。无可靠会话标识时仅登记本轮实际交付文件。AGY 与 Gemini 在默认路径共用一个受管段，移除该段会同时影响两者 |

个人指令在其他目录也可能被加载。目录限制由 daemon 执行。若只希望指定项目能看到指令，可用 `oneagent work instructions generate codex` 或 `generate claude` 取出模板，按项目的指令管理方式启用。安装器不会修改工具权限、Hook 或项目文件。

新会话里，Agent 可以在最终答复前用 `oneagent work report --stdin` 提交进展。仅限能运行本机命令、可访问当前 daemon 的 Unix socket 的入口。受限环境可能禁止连接，例如 macOS 上 Codex 的 `workspace-write`。可按 [Codex 权限文档](https://developers.openai.com/codex/permissions)核对特定 socket 的许可。允许该 socket 意味着可访问同一 daemon 的其他本机接口。无需为记录事项放开全部网络或关闭沙箱。工具不可用时继续原任务。指令不保证每轮都会触发调用。判断是否主动记录，应核对原生工具调用和已关联回执，单看列表可能包含后台补记。

Claude Code 的指令使用固定路径和 `--stdin --format lines`。如果客户端提示需要许可，可按[Claude Code 命令权限说明](https://code.claude.com/docs/en/permissions#wildcard-patterns)核对具体命令。不要为上报放行整个 Shell。

| 输入 | 字段 |
| --- | --- |
| 默认 JSON | 单个对象，必填 `goal` 和 `progress`。按需填写 `next`、字符串数组 `outputs` 和 `references` |
| `--format lines` | 每行一个 `字段: 值`。必填 `goal` 和 `progress`，可选 `next`。可多行填写 `output` 和 `reference`。Claude 模板使用这种格式 |

两种格式均为 UTF-8，最多 4096 字节。内容先脱敏，只写简短的事实和可定位的产物。不要提交原始对话、凭据或授权。CLI 与 daemon 会校验常见敏感模式，无法识别所有私密信息。命令正文仍可能进入原生工具历史，随原有会话同步。事项库独立保存在状态目录，默认是 `~/.local/state/oneagent/work.db`，文件权限为 `0600`，不加入会话上传队列。

如果用户要求只读或不留档，指令要求 Agent 跳过调用。daemon 也会检查已采集的请求。新会话的采集可能晚于上报，若 Agent 仍然调用，脱敏正文可能短暂写入事项库。后台一旦核对到该轮禁止留档，会删除暂存报告。未能核对的暂存记录在 daemon 运行时按 24 小时有效期清理。对必须保证不写入事项库的目录，请直接排除该目录或保持功能关闭。

显式登记或无会话标识时的文件登记只核对本地路径，无法回查用户的原始请求。只读和不留档要求由调用方在执行前落实。

### 登记已有文件

在允许目录内运行下列命令。第一条产物路径是长期入口。daemon 要求所有产物均为当前目录或其子目录内可核对的普通文件，检查符号链接的实际目标和目录排除项。文件正文不进入事项库。

```sh
oneagent work register --stdin <<'JSON'
{"goal":"项目 / 交接验收","progress":"已登记现有工作记录","outputs":["工作记录.md"]}
JSON
```

再次登记同一主文件会更新同一条目，时间取文件修改时间。返回 `registered` 和条目 ID，列表 JSON 的 `origin` 为 `file`。这类条目不产生会话、轮次或用量。原生指令中的 `work report --stdin --format lines --file-fallback` 仅在没有会话标识时进入这条路径，身份冲突、接口失败或单纯缺少回执均不触发降级。

### 找回历史事项

在任意目录给出一个到几个关键词，可用项目名、问题特征、产物名或事项 ID。

```sh
oneagent work search LXCFS /proc
oneagent work search "工作区 交接" --limit 3 --json
```

空格分隔的词须全部命中同一事项，顺序不限，忽略大小写。默认返回前 5 条，`--limit` 可选 1 到 50。搜索在已确认事项的目标、进展、下一步、产物、参考资料与 ID 中匹配关键词，优先展示 ID、目标或交付路径命中的结果，分数相同的按最近进展排列。没有命中时，JSON 输出为 `[]`。可减少关键词重试，或回到项目索引查找。

搜索只查事项元数据，不扫描文件正文或原始聊天。只传关键词，不要把对话、凭据等私密内容写入命令行。个人指令会引导 Agent 在找回旧资料或复用旧事项时先检索。用户明确要求不查历史时跳过。

收件时按 CLI 实际工作目录核对已经存在的普通文件。回执归属确认后，列表和检索可用绝对路径打开产物，原始拼写仍可搜索。同一来源的后续会话沿用相同 `goal`，且产物的已核对绝对路径唯一命中既有会话事项时，复用该事项。会话事项与登记主报告唯一匹配时，合并展示登记 ID、会话进展与来源，原会话事项 ID 仍可查询。不同目标争用同一路径、或有多个会话事项匹配时，保留各自入口。历史上报已明确保存的规范绝对输出可直接定位。历史相对路径仍保留原样，需要回原项目资料核对。使用 `--json` 获取与 `work list --json` 相同的事项字段。

搜索直接以只读模式打开已有的 `work.db`，无需启动后台、访问 socket 或连接模型。指定状态目录的优先级为 `--state-dir`、`ONEAGENT_STATE_DIR`、`~/.local/state/oneagent`。只读沙箱需要能读取该库。关闭记录或收窄目录后，能读取该库的本机用户仍可搜索历史事项。

状态目录和库文件应归当前用户私有。命令只读取受支持的 SQLite 回滚日志格式。为避免生成共享内存文件，遇到 WAL 格式会退出。无法打开时命令返回非零状态，不初始化、迁移或修复数据库。

### 定位事项与复用目录

```sh
oneagent work search "项目 交接"
oneagent work resolve '/绝对路径/项目/工作记录.md'
oneagent work show '<事项ID>' --json
oneagent work prepare '<事项ID>' --json
```

`resolve` 接受完整事项 ID、已核对的绝对交付路径，或完整的 HTTPS MR、PR、Issue 链接。多条匹配时返回冲突和候选 ID。使用 `show` 查看主报告位置、来源、进展、交付物和参考。会话目标与登记标题不同时，文本输出会显示来源中的 `Goal`，续做时沿用该值。文件移走后，仍可使用保存的绝对路径检索，含符号链接的目录前缀按仍存在的祖先解析。两个命令与 `search` 共用只读事项库，可离线运行，主报告正文仍在原文件中。`prepare <事项ID>` 经本机 daemon 核对主报告仍在启用范围后返回原目录。`prepare --new` 以指定父目录和稳定目录名确定位置，可重复调用，已有报告内容和事项进展均保留。`prepare` 分别提示事项缺少唯一主报告、主报告缺失或超出允许范围。

```sh
oneagent work prepare --new --root '/授权的项目事项目录' '2026-12-14-交接验收' --json
oneagent work attach '<事项ID>' '/授权范围内/验证报告.md' --kind output
oneagent work attach '<事项ID>' '/授权范围内/背景设计.md' --kind reference
```

`attach` 校验实际文件和允许范围，保存关联，原文件始终留在原处。同一关联可以重复提交，切换既有附件角色时会返回冲突。事项原本没有主报告时，唯一的本地交付物会成为主报告。显式关联为参考的文件之后即使出现在会话的交付声明里，仍按参考展示，也无从按该文件路径解析到该事项。准备目录和关联附件需要本机 daemon 已启用事项功能。只读和不留档场景可使用已有入口查看。

### 核对上报状态

`oneagent work status` 只读统计本机仍保留的回执，按入口、状态、主动上报或后台补记分组。加 `--json` 可得到 `engine`、`state`、`supplement`、`count`，不返回回执、会话标识或正文。文件登记不产生回执。数量不能用来统计独立事项或未发起的上报。

| 状态 | 含义 |
| --- | --- |
| `received` | 已暂存，等待关联。缺少可靠证据时仍会暂存，后台按 24 小时有效期清理 |
| `matched` | 已核验轮次。能否进入事项列表还取决于交付和进展条件 |
| `duplicate` / `superseded` | 同轮重复，或补记被主动上报替代 |
| `conflicted` | 同轮归属有冲突，不能作为已确认的进展 |

Codex 的原生调用和 OneAgent 托管执行有时使用不同调用 ID。合并会话只有托管工具事件时，后台会对照原生用户轮次、实际执行命令以及同一随机回执，证据一致才补齐归属。

Code Mode 单次上报可以只返回标准输出，也可以返回完整的工具结果。完整结果须有明确的成功退出码和有效回执。若指定正整数 `max_output_tokens`，还会对照完整结果中的原始输出长度。回执被截断、调用不唯一或找不到轮次时，暂存记录会继续等待核验。用户明确要求只读或不记录时仍跳过。

遇到 `received` 时先等后台核验，再用 `work search` 确认进展。出现 `conflicted` 表示同一轮上报了不同目标，后台会隔离冲突记录。已过期且被清除的暂存记录不再进入统计。

### 盘点本机存储

```sh
oneagent work storage
oneagent work storage ~/ai ~/.codex/worktrees --json
oneagent work storage ~/go/src/example --verify-duplicates --json
```

不传路径时检查当前用户的常用开发目录和工具缓存。指定路径时只检查提供的目录。按需运行，无需后台、模型或网络。命令只给出盘点结果，不会根据分类执行清理、移动、上传或修改配置。检查大目录可能需要几分钟。

默认每个根目录最多检查 1,000,000 个条目。达到上限时只报告已走访的部分。可缩小检查范围或用 `--max-entries 0` 解除数量限制，受保护路径仍然跳过。Go 默认模块库与 GVM 版本库单列为 `dependency_cache`，其中可能包含私有依赖，不参与普通重复文件核对。

- 优先看 `roots`、`categories` 和按分配量排序的 `locations`。三者是同一批文件的不同视图，不相加。逻辑字节与文件分配块分开计算，硬链接只计一次。APFS 共享块、打开中的文件和快照会影响实际回收量。
- 结合 `open_files_checked`、`observed_open_files`、`skipped` 和分类依据判断覆盖。检查进程只反映当时可见的活动。未观察到使用也不能据此删除工作树、唯一依赖或交付物。目录中可能有未提交改动和发布包。
- 默认按大小列出至少 1 MiB 的候选。加 `--verify-duplicates` 后在预算内读取文件，仅 `sha256_verified` 表示实际内容核对一致。受保护、正在使用、近期变化、超限或读取失败的文件不能据此推断重复。同内容文件也可能承担不同用途。明细可能含本机路径，分享前先脱敏。

### 预览清理、按清单回收与恢复

预览只检查明确给出的普通文件。根目录必须在所用配置的 `[work].roots` 内，路径应使用绝对路径，每次最多 32 项。配置和状态目录使用与 daemon 相同的值。直接运行 `work cleanup` 返回空预览，也可以显式传 `--dry-run`。

```sh
oneagent --config ./oneagent.toml --state-dir /绝对路径/state work cleanup --dry-run \
  --root '/允许的工作目录/临时资料' '/允许的工作目录/临时资料/过期预览.html' > cleanup.json
shasum -a 256 cleanup.json
# 核对清单后，将上面的 SHA-256 填到 --approve。
oneagent --config ./oneagent.toml --state-dir /绝对路径/state work cleanup --apply \
  --manifest cleanup.json --approve '<核准的SHA-256>'
```

执行前绑定事项库、根目录和清单字节，复查保护范围、可见的打开文件和工作目录，以及文件的身份、时间和内容。已登记文件、已知主报告目录、活动或排队的托管会话目录、当前可见进程正在使用的文件、链接、跨文件系统项和排除路径均会阻断对应清单。使用本机 `lsof` 核对当前用户可见的占用；无法完成核对时命令退出。

回收将文件移到根目录下的私有 `.oneagent-recovery/<清单SHA-256>/`。命令把保存的 `manifest.json` 路径写到标准错误。清单里的 `original_path` 可用于找回原文件，第 1 项对应同目录的 `0001`，其余依次编号。恢复可用这份保存的清单，原路径被占用时会退出，原文件名和清单始终可核对。

```sh
oneagent --config ./oneagent.toml --state-dir /绝对路径/state work cleanup --restore \
  --manifest '/允许的工作目录/临时资料/.oneagent-recovery/<清单SHA-256>/manifest.json' \
  --approve '<核准的SHA-256>'
```

回收区与原文件位于同一文件系统，移动后磁盘占用仍保留。复查反映执行时可见状态，外部进程仍可能在复查与移动间使用文件。批次部分完成时可以按保留的清单恢复已回收的文件。恢复跳过回收区里没有备份的条目，原路径即使已变化或消失，也不影响其他条目的恢复。

#### 永久清理已过期的回收文件

回收满 30 × 24 小时后，可用同一份核准清单显式执行 `--purge`。删除成功的文件无法再用 `--restore` 找回。命令仅处理该回收目录下与清单匹配的编号文件，并保留 `manifest.json` 供核对。

```sh
oneagent --config ./oneagent.toml --state-dir /绝对路径/state work cleanup --purge \
  --manifest '/允许的工作目录/临时资料/.oneagent-recovery/<清单SHA-256>/manifest.json' \
  --approve '<核准的SHA-256>'
```

保留期按每个文件的 inode 变更时间（`ctime`）检查。支持 macOS APFS 和 Linux ext 系列文件系统。文件移入回收区会更新 `ctime`，之后的元数据变化可能延长等待。为覆盖时间戳向下取整，检查额外留一秒。文件原有修改时间和批次时间不计入保留期。文件系统或时间无法核实时，命令退出。

命令先检查整个批次，再逐项复核文件身份、内容和可见占用。任何尚未到期、被替换、有保护项或无法核实的现存备份都会阻断整批预检。执行中出错可能已删掉部分已核实的文件。重新执行同一命令会跳过缺失的编号文件。批次锁协调 OneAgent 的回收、恢复和清理。应避免其他进程同时改动该私有回收目录，目录项检查和永久删除之间仍有短暂窗口。

### 查看和停用

`oneagent work list` 按最近进展显示事项，`--json` 同时返回产物和参考资料。收到 `received` 只表示已暂存。后台核对来源、工具调用和轮次后，有产物或同一目标有两轮不同进展才会显示。记录的进展来自 Agent 或工具事件，不能代替验收。跨会话关联要求同一来源、同一目标，以及唯一匹配的完整交付链接或已定位本地输出。详见[归属规则](本地事项管理设计.md#本次实现范围)。

停用指令时运行 `oneagent work instructions remove codex` 或 `oneagent work instructions remove claude` 预览，加 `--apply` 删除受管段。要同时停止主动接收和后台补记，将 `[work]` 下的 `roots` 改为 `[]` 并重启对应 daemon。既有记录会保留。缩小允许目录只限制后续采集，已存事项仍可在功能启用时查看。

## 多台机器

配置文件 `~/.config/oneagent/config.toml`，完整示例见 `config.example.toml`：

```toml
[database]
url = "postgres://..."

[bin]
claude = "/opt/claude/bin/claude"   # 非标准安装位置，按引擎 ID 配

[collect]
exclude_dirs = ["~/private"]   # 不采集、不入库

[remote]
accept_commands = true         # 接受其他机器发来的 new、send、stop
```

`[bin]` 的路径由 oneAgent 自己解析，`Start`、`Compact`、`Detect`、`clis.*`、`cli list/install/upgrade/models/usage` 和托管的 session 都使用它，宿主不用再找二进制、传覆盖路径。值必须是绝对路径、`~` 路径或裸命令名（交给 PATH 解析），相对路径在加载时报错。环境变量 `ONEAGENT_BIN_<ENGINE>`（引擎 ID 大写、`-` 换成 `_`，例如 `ONEAGENT_BIN_CLAUDE`）优先于配置文件。修改 `[bin]` 只影响之后创建的 session，已有 session 使用创建时存下的路径。

```sh
oneagent session list --remote [--machine M] [--limit N] [--cwd DIR] [--engine NAME]
oneagent session search --remote [--machine M] QUERY
oneagent session read --remote machine:claude:NATIVE_ID
oneagent new --machine M --engine claude --cwd /repo "任务"
oneagent session send --machine M S "继续"
oneagent cli list --remote --machine M
```

开启 `accept_commands` 后，能写这个数据库的人就能在这台机器上启动 agent 并操作工作区，默认关闭。数据库里存的是裁剪后的会话内容，可能含代码和密钥。

这一节没有贴输出：两台真实机器还没有验证过。Postgres 部分由 CI 覆盖。

## 自己测试

```sh
scripts/try.sh               # 上面所有命令，会跑几轮很短的真实任务
scripts/try.sh --no-model    # 只跑不调用模型的部分
ENGINE=codex MODEL= scripts/try.sh   # 换一个 CLI，用它的默认模型
ONEAGENT_BIN=./oneagent scripts/try.sh   # 指定二进制
```

它用临时的状态目录和工作目录，不碰你自己的 session，不安装任何东西。真实任务会消耗少量额度，并在 CLI 自己的目录里留下很短的会话文件。结尾显示通过和失败的数量，失败时退出码非 0。

更底层的检查：

```sh
scripts/smoke.sh claude     # 真实 CLI：续聊、杀 worker 后接管、无重复事件、stop
scripts/smoke-pi.sh         # 真实 pi 配本地假模型服务，不消耗额度
go test ./...
```

## 作为库使用

`cli` 只是入口，能力都在可以 import 的包里：

| 包 | 内容 |
|---|---|
| `engine` | 驱动：启动 CLI、解析输出、模型、原生会话读取 |
| `session` | 托管 session：`Manager` 的 `Run`、`List`、`Read`、`Send`、`Set`、`Stop`、`Compact` |
| `daemon` | 后台任务：`daemon.Run`，上传目标是 `store.Sink` 接口 |
| `clis` | CLI 管理：列表、安装、升级、模型、额度 |
| `fleet` | 跨机器查询 |
| `store/local`、`store/postgres` | 本地库和 Postgres |

这些包不打印、不读 `os.Args`、不退出，返回带 JSON 标签的结构，所以以后的 API 和 dashboard 可以直接用。接入说明见 [sdk.md](sdk.md)，设计见 `docs/driver-and-sync.md`。

## 桌面自动评审

在 OneAgent 本机托管的实现会话里输入 `/review`，第一次回车打开选择栏，第二次回车确认，Esc 取消。首次默认选中实现会话的 Agent、模型和推理强度。之后默认选中本机上次启动评审时的设置，重启桌面仍然保留。可以点开 Agent 切换 CLI，再选择模型和推理强度。

默认新建独立评审会话。要接着之前的讨论评审，在 Agent 菜单的「复用当前任务的会话」下选择同一目录中已完成且空闲的本机托管会话。只记住 Agent 设置，每次复用已有会话都需要明确选择。

**启动即允许原会话按评审意见自动改代码。** OneAgent 等当前实现轮结束后，要求评审方只读检查同一目录下的累计改动。评审会话需要给出问题及证据。实现会话核实、修复并验证后，由同一个评审会话复验。两个会话都能在输入框上方看到进度，无需手动注册 `watch`。

| 命令 | 用途 |
| --- | --- |
| `/review agy`、`/review claude`、`/review codex` | 用指定 Agent 直接启动，默认使用最近一条用户消息作为需求 |
| `/review agy 检查缓存失效逻辑` | 指定 Agent 和评审范围并直接启动 |
| `/review start 检查缓存失效逻辑` | 沿用上次评审设置，指定范围并直接启动 |
| `/review status` | 查看评审 Agent、阶段、累计修复轮数和暂停原因 |
| `/review stop` | 停止调度，取消当前自动发起的轮次。保留已写入的改动，等待实现时不打断原任务 |
| `/review resume` | 处理暂停原因后，在两边空闲时用原评审范围重新核对当前实现，再允许最多 3 轮修复 |

其他参数如 `/review main` 仍发送给当前 Agent。评审通过后结束。连续修复 3 轮后仍有问题、会话中途插入其他轮次、结论不明确、执行失败或需用户判断时暂停。重复启动不会叠加运行中的评审。需要更换范围时，先停止，再从实现会话发起新评审。本机 daemon 重启后会读回进度。

主会话输入框上方的「自动评审」默认收起。点「展开过程」查看最近一次评审的时间、Agent、修复轮次、暂停原因和最终结果。点「开始评审」「开始修复」「开始复验」定位到对应指令，点修改意见、修复完成或通过记录定位到那一轮的最终回复。跳到评审会话后，点「返回评审过程」回到主会话，原草稿会保留。停止和恢复沿用同一条时间线，发起新评审会替换面板中的记录。旧版本没有记录的步骤不会自动补齐。

## 跨机器交接代码审查

在已注册 Git 工作区的对话里选「交接」，可以让另一台机器上的 Grok、AGY 等 CLI 审查选中的改动。任务总览和单个 CLI 对话共享同一棵工作区任务树。截图、两端配置与只转发原话的命令见[工作区交接指南](工作区交接指南.md)。
