# oneAgent 使用说明

下面的输出都来自真实运行：这台机器装了 Claude Code，没装 Codex、pi、agy，模型是 haiku。ID、时间和版本在你的机器上会不同。

想自己跑一遍，用 `scripts/try.sh`，见最后一节。

选项可以写在位置参数之前或之后；`new` 在第一个位置参数处停止解析，任务文本以 `-` 开头时写在 `--` 之后；`send` 的选项要写在 S 之前，S 之后的内容都是消息，`--` 可写可不写。选项一律用双横线（`--engine`），单横线长选项如 `-engine` 不再支持。每个命令都接受 `--json`（结构化输出）、`--state-dir DIR`、`--config PATH`。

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

桌面端「设置 → 用量 → 订阅额度」可以查看各台机器上已安装 CLI 的账户额度。下方的 token 和花费统计仍按所选日期范围汇总。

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

引擎可以是 `agy`、`claude`、`codex`、`pi`。所有 session 都免审批运行。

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

想从列表里收起来又不想删的，用 `session archive`。归档只改可见性：默认列表和 `--all` 都不再显示它，`session list --archived` 可以再看到，`session unarchive` 放回列表；会话文件、事件和状态都不动，也不会停止正在跑的会话。S 可以是托管 ID，也可以是 `engine:native_id`：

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
| `queued` | 排到下一轮（CLI 无法接收本轮追加，或消息带了 `--model`、`--effort`、`--env`、`--image`、`--system-prompt`） |

`session send --env NAME=VALUE` 只给这条消息开始的那一轮，覆盖 session 上同名的值，之后的消息回到 session 的值。已经跑起来的进程换不了环境，所以带 `--env` 的消息不会 `steered`，而是 `queued`。

`session send --image PATH` 给这一轮附图片（可重复），带图片的消息同样单独成一轮。`session send --system-prompt TEXT` 替换 session 的系统提示词，从这条消息起生效，之后的消息也用它；只想给新 session 设，用 `new --system-prompt`。

```console
$ oneagent session read --chat --limit 2 5b3bfe0b974a78a5b1ded047
11-05 12:07 user  用一句话回答：hello.txt 里是什么
11-05 12:07 assistant  hello.txt 里的内容是 `hi`。
-- status=completed next_cursor=1234
```

### 切换模型和思考强度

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

`--fork` 只在 claude（`--fork-session`）和 pi（`--fork`）上可用，新 session 的 `forked_from` 记录来源，原会话不被修改。分叉会一直持续到 CLI 报出新的原生 ID（通常是第一轮）；在那之前就算某轮失败，下一轮也会重新从原会话分叉，不会写回原会话。重新分叉用的是原会话当时的最新内容，不是第一次 fork 时的内容。分叉只读原会话，所以原会话正在被使用时也能分叉，包括这一轮还没跑完；不带 `--fork` 的续聊才会报 busy。codex 和 agy 没有 `--fork` 可用的原生分叉参数（agy 的 `/fork` 只在交互式 TUI 里，print 模式会拒绝），要复制对话请改用 `new --from`。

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

开启 `accept_commands` 后，能写这个数据库的人就能在这台机器上免审批运行 agent，默认关闭。数据库里存的是裁剪后的会话内容，可能含代码和密钥。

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

## 跨机器交接代码审查

在已注册 Git 工作区的对话里选「交接」，可以让另一台机器上的 Grok、AGY 等 CLI 审查选中的改动。任务总览和单个 CLI 对话共享同一棵工作区任务树。截图、两端配置与只转发原话的命令见[工作区交接指南](工作区交接指南.md)。
