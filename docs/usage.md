# oneAgent 使用说明

下面的输出都来自真实运行：这台机器装了 Claude Code，没装 Codex、pi、agy，模型是 haiku。ID、时间和版本在你的机器上会不同。

想自己跑一遍，用 `scripts/try.sh`，见最后一节。

选项写在位置参数之前。每个命令都接受 `--json`（结构化输出）、`--state-dir DIR`、`--config PATH`。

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
CLI     VERSION                PATH                            INSTALL
agy     -                      -                               curl -fsSL https://antigravity.google/cli/install.sh | bash
claude  2.1.318 (Claude Code)  /home/ubuntu/.local/bin/claude  
codex   -                      -                               npm install -g @openai/codex
pi      -                      -                               npm install -g @earendil-works/pi-coding-agent
```

`--check` 再查一次最新版本，需要联网：

```console
$ oneagent cli list --all --check
CLI     VERSION                PATH                            LATEST   INSTALL
agy     -                      -                                        curl -fsSL https://antigravity.google/cli/install.sh | bash
claude  2.1.318 (Claude Code)  /home/ubuntu/.local/bin/claude  2.1.318  
codex   -                      -                                        npm install -g @openai/codex
pi      -                      -                                        npm install -g @earendil-works/pi-coding-agent
```

### 安装和升级

先打印要执行的命令，再执行，输出直接显示在终端。`--dry-run` 只打印：

```console
$ oneagent cli install --dry-run pi
运行: npm install -g @earendil-works/pi-coding-agent
```

```console
$ oneagent cli upgrade --dry-run claude
运行: claude update
```

不带名字的 `cli upgrade` 升级所有已安装的 CLI。没有 npm 时，`cli install pi` 会报错说明需要先装 Node.js，不会替你装。

### 模型

```console
$ oneagent cli models claude
来源: builtin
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
  Current session: 已用 33%  重置 11-05 16:40
  Current week (all models): 已用 4%  重置 11-12 10:00
```

Claude 和 Codex 支持。`claude -p /usage` 不调用模型，不消耗额度。pi 和 agy 显示“不支持”。

## 运行 session

### 启动

```console
$ oneagent run --engine claude --cwd /tmp/demo --model haiku --effort low --name demo 创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
id      5b3bfe0b974a78a5b1ded047
name    demo
engine  claude
status  working
cwd     /tmp/demo
model   haiku
effort  low
turns   1
```

`--model` 和 `--effort` 可选，不写就用 CLI 的默认值。`--effort` 的档位是 `off minimal low medium high xhigh max`，CLI 不支持的档位就近映射；只有 `off` 不支持时直接报错。

引擎可以是 `agy`、`claude`、`codex`、`pi`。所有 session 都免审批运行。

### 查看列表

```console
$ oneagent session list --all --limit 5
SESSION                                      STATUS       UPDATED      MODEL              CWD                              TITLE
claude:c46c56bc-17e0-4c9c-8ed0-2e66c9dee1c4  working      11-05 12:07  claude-opus-5-5    /home/ubuntu/workspace/senate    https://github.com/herdrdev 调研下
claude:76e5bafe-5b68-4ab9-8c90-d9e863563e2d  working      11-05 12:06  claude-haiku-5-5   /tmp/oneagent-try.JplAhy/work    创建文件 hello.txt，内容是 hi
claude:20a096a4-a909-49ce-a324-d10b05d71f65  done         11-05 12:02                     /home/ubuntu/workspace/oneagent  /usage
claude:bf4509bf-d603-4385-bbc0-61f4a5a8af76  done         11-05 12:01  claude-sonnet-5-5  /home/ubuntu/workspace/oneagent  Implement in this repository (oneAgen
claude:9427b385-44a8-4184-b40b-d164a0ed0fa4  interrupted  11-05 11:57  claude-haiku-5-5   /tmp/oa.dRbXFT/work              Run the shell command: sleep 60. Then
```

状态的含义：

| 状态 | 含义 |
|---|---|
| `starting` | 启动中 |
| `working` | 执行中 |
| `waiting` | 等待用户输入 |
| `done` | 这一轮完成，可以继续 `send` |
| `interrupted` | 没有正常结束（只出现在采集到的 session） |
| `failed` | 失败 |
| `stopped` | 已停止，不能再 `send` |

### 查看详情

```console
$ oneagent session show 5b3bfe0b974a78a5b1ded047
id         5b3bfe0b974a78a5b1ded047
name       demo
engine     claude
status     done
cwd        /tmp/demo
model      claude-haiku-5-5
effort     low
model_set  haiku
native_id  c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
turns      1
```

### 读内容

默认显示对话和每个工具一行，失败的工具才带输出：

```console
$ oneagent session read 5b3bfe0b974a78a5b1ded047
11-05 12:07 用户  创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
11-05 12:07 工具  Bash   printf 'hi' > hello.txt && cat hello.txt     ok  2 B
11-05 12:07 助手  我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
11-05 12:07 状态  模型: claude-haiku-5-5，思考强度: low
-- status=done next_cursor=1004
```

`--chat` 只有对话：

```console
$ oneagent session read --chat 5b3bfe0b974a78a5b1ded047
11-05 12:07 用户  创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
11-05 12:07 助手  我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
-- status=done next_cursor=1004
```

`--full` 是所有已存内容，含 thinking 和工具输入输出：

```console
$ oneagent session read --full 5b3bfe0b974a78a5b1ded047
[user] 创建文件 hello.txt，内容是 hi，然后用一句话说明你做了什么
[tool_use] Bash {"command":"printf 'hi' \u003e hello.txt \u0026\u0026 cat hello.txt","description":"Create hello.txt with content hi in work directory"}
[tool_result] hi
[text] 我在工作目录 `/tmp/demo` 下创建了 `hello.txt`，写入了内容 `hi`（无换行），并用 `cat` 确认文件内容正确。
[status] 模型: claude-haiku-5-5，思考强度: low
-- status=done next_cursor=1004
```

`--tail N` 只看最后 N 条。输出最后一行的 `next_cursor` 传给 `--after`，下次只取新内容。

工具输出存储时会裁剪：超过 4 KiB 只留开头和结尾各 2 KiB，失败的超过 8 KiB 时留开头 2 KiB 和结尾 6 KiB。完整内容在 CLI 自己的文件里。

### 继续对话

```console
$ oneagent session send 5b3bfe0b974a78a5b1ded047 用一句话回答：hello.txt 里是什么
5b3bfe0b974a78a5b1ded047 started
```

回执的最后一个词说明发生了什么：

| 回执 | 含义 |
|---|---|
| `started` | session 原本空闲，开始新一轮 |
| `steered` | 注入到正在运行的这一轮（Claude、Codex、pi） |
| `queued` | 排到这一轮之后（agy，或者带了 `--model`、`--effort`） |

```console
$ oneagent session read --chat --tail 2 5b3bfe0b974a78a5b1ded047
11-05 12:07 用户  用一句话回答：hello.txt 里是什么
11-05 12:07 助手  hello.txt 里的内容是 `hi`。
-- status=done next_cursor=1234
```

### 切换模型和思考强度

`session set` 从下一轮起生效，不发消息。`session send --model M --effort E` 从这条消息起生效。

```console
$ oneagent session set --effort medium 5b3bfe0b974a78a5b1ded047
id           5b3bfe0b974a78a5b1ded047
name         demo
engine       claude
status       done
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
$ oneagent session read --full --tail 4 5b3bfe0b974a78a5b1ded047
[text] hello.txt 里的内容是 `hi`。
[user] 只回答 OK
[text] OK
[status] 模型: claude-haiku-5-5，思考强度: medium
-- status=done next_cursor=1524
```

换引擎（比如 Claude 换 Codex）没有原生续聊的办法，不支持。

### 压缩

```console
$ oneagent session compact 5b3bfe0b974a78a5b1ded047
5b3bfe0b974a78a5b1ded047 started
```

压缩排在当前这一轮之后，结果写在 transcript 里：

```console
$ oneagent session read --full --tail 3 5b3bfe0b974a78a5b1ded047
[text] OK
[status] 模型: claude-haiku-5-5，思考强度: medium
[status] 压缩完成: 20992 → 5210 tokens
-- status=done next_cursor=1642
```

Claude、Codex、pi 支持。Codex 拿不到压缩前后的 token 数。

### 停止

```console
$ oneagent session stop 5b3bfe0b974a78a5b1ded047
id         5b3bfe0b974a78a5b1ded047
name       demo
engine     claude
status     stopped
cwd        /tmp/demo
model      claude-haiku-5-5
effort     medium
model_set  haiku
native_id  c85cd6d2-2479-4dca-a5d7-c1b69aa62cdf
turns      4
```

停止后不能再发消息：

```console
$ oneagent session send 5b3bfe0b974a78a5b1ded047 不应该成功
错误: Session 已停止；用 run --resume 开新 Session 继续这段对话
```

## 采集所有 session

采集读 CLI 自己的会话文件，所以手动启动的 session 也能看到。

```sh
oneagent daemon    # 常驻：持续采集到本地库；配了 [database] 再上传
oneagent sync      # 跑一次采集和上传后退出
```

```console
$ oneagent sync
已采集到本地库
```

`session list --all` 把托管和采集到的 session 放在一起。没有 daemon 在运行时，它会先采集一次：

```console
$ oneagent session list --all --limit 5
SESSION                                      STATUS       UPDATED      MODEL              CWD                              TITLE
claude:76e5bafe-5b68-4ab9-8c90-d9e863563e2d  working      11-05 12:06  claude-haiku-5-5   /tmp/oneagent-try.JplAhy/work    创建文件 hello.txt，内容是 hi
claude:9427b385-44a8-4184-b40b-d164a0ed0fa4  interrupted  11-05 11:57  claude-haiku-5-5   /tmp/oa.dRbXFT/work              Run the shell command: sleep 60. Then
```

读采集到的 session，把 S 写成 `引擎:原生ID`：

```sh
oneagent session read claude:9427b385-44a8-4184-b40b-d164a0ed0fa4
```

只有采集到的 session 的 `working`、`interrupted` 是从文件推断的，不是事实：最后一条是未完成的工作时，10 分钟内有更新算 `working`，否则算 `interrupted`。

本地库在 `~/.local/state/oneagent/oneagent.db`。在这台机器上，124 MB 的原生文件首次采集用 3.5 秒，库 15.8 MB；文件没变化时再跑一次用 8 毫秒。

## 多台机器

配置文件 `~/.config/oneagent/config.toml`，完整示例见 `config.example.toml`：

```toml
[database]
url = "postgres://..."

[collect]
exclude_dirs = ["~/private"]   # 不采集、不入库

[remote]
accept_commands = true         # 接受其他机器发来的 run、send、stop
```

```sh
oneagent session list --remote [--machine M] [--limit N]
oneagent session read --remote machine:claude:NATIVE_ID
oneagent run --machine M --engine claude --cwd /repo "任务"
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

这些包不打印、不读 `os.Args`、不退出，返回带 JSON 标签的结构，所以以后的 API 和 dashboard 可以直接用。设计见 `docs/driver-and-sync.md`。
