# oneAgent

[English](README.md) · **简体中文**　｜　[快速开始](#快速开始) · [桌面端](app/desktop/README.md) · [手机端](mobile/README.md) · [文档索引](docs/INDEX.md)

**把多个编程 Agent 的工作串成一条可以追溯的任务线。** 用 Codex 实现功能，让 Claude Code 在同一个工作区审查，离开电脑后在手机上处理审批。回到桌面，点开那轮回复就能核对改了哪些文件。

![oneAgent 手绘工作流。Codex 修改 retry.go，Claude Code 审查补丁，用户在手机审批、在桌面验收。支持会话搜索、多机协作、逐轮 Diff 和用量统计。](docs/images/oneagent-workflow-zh.webp)

oneAgent 运行在你自己的 macOS 或 Linux 机器上，调用本机已安装并登录的 **Codex、Claude Code、Antigravity、Pi 和 Grok**。只用一台电脑就能开始。需要跨设备协作时，再接入自托管网关。

## 一次改动，三种视角

假设你让 Agent 修复一个重试逻辑。它回复“测试通过”，但你想知道它是否把**首次请求**也算成了一次重试。

| 你想确认什么 | 在 oneAgent 里怎么做 |
| --- | --- |
| 当时怎么定的规则？ | 搜索 `retry.go`，找到原始需求、后续追问和工具输出。由 daemon 采集的原生 CLI 会话也可以检索。 |
| 换一个 Agent 会怎么看？ | 在原对话里选择接手 CLI，发出审查要求。两段对话关联在同一任务下，在总览用「发给」指定下一条消息的接收者。 |
| 这一轮究竟改了什么？ | 打开回复旁的「本轮结果」，按文件查看可用的 Git Diff、图片和已发布的报告。点完成通知还能回到对应轮次。 |

## 快速开始

在仓库根目录执行。构建 CLI 需要 Go 1.26+ 和 Make。下面的第一轮使用 Codex，第二轮可选，需要 Claude Code。请先在各自的原生 CLI 中完成登录。运行真实任务会使用相应账号的模型额度。

```sh
make build
./oneagent cli list --all
```

以上命令不会启动模型任务。在输出里找到已安装 CLI 的路径，就可以继续。如果只装了一个 Agent，就把第一步的 `--engine codex` 换成对应的[引擎代号](#引擎与开发接口)，然后跳到第三步。

### 1. 给 Codex 一个可验证的小任务

在临时目录中创建一个有边界问题的 Go 函数。后面的命令请在同一个终端中执行，保留 `demo` 和 `sid`。

```sh
demo=$(mktemp -d)
git init -q "$demo"
printf 'package retry\n\nfunc attempts(retries int) int { return retries }\n' > "$demo/retry.go"

sid=$(./oneagent new --engine codex --cwd "$demo" \
  "修复 retry.go。首次请求必须执行，负数重试次数按 0 算。只修改这个文件。")
./oneagent session wait "$sid"
cat "$demo/retry.go"
```

`new` 返回会话 ID，`wait` 等待本轮完成并打印最后的回复。验收时可以先看三个输入，`-1`、`0`、`2` 应分别得到 `1`、`1`、`3` 次请求。

### 2. 请 Claude Code 独立审查

```sh
review=$(./oneagent new --engine claude --cwd "$demo" --from "$sid" \
  "只审查，不修改文件。针对 -1、0、2 三个输入，逐项写出预期值、实际值和判断依据。")
./oneagent session wait "$review"
./oneagent session read --chat "$review"
```

这里有两个独立选择。`--cwd` 让两个 Agent 看到同一份文件。`--from` 把原会话中的用户和助手文本带入新会话，工具调用不会重放。想要盲审，可以去掉 `--from "$sid"`，在审查要求里直接写明规则。

> 导入上限为 200 条消息或 32,768 个字符。超限时新任务照常执行，记录里会提示未导入历史。若希望保留任务树和定向追问，请用桌面或网页的[工作区交接](docs/工作区交接指南.md)。

### 3. 回到实现会话

```sh
./oneagent session send "$sid" "补充一个表驱动测试，覆盖重试次数为 -1、0、2 的情况。"
./oneagent session follow "$sid"
./oneagent cost --session "$sid"
```

`follow` 只负责显示输出，按 Ctrl+C 可以停止跟随。需要终止任务时用 `./oneagent session stop "$sid"`。费用由可用的用量记录和价格表估算，实际账单以服务商为准。

## 日常工作流

### 继续使用熟悉的终端

直接从 `oneagent new` 启动的会话由后台 worker 执行。也可以照常在终端使用原生 CLI，运行 `./oneagent daemon` 后，oneAgent 会从支持的会话文件中建立本地索引。仅采集历史不会让 oneAgent 获得对外部进程的控制权。

| 想做的事 | 命令 |
| --- | --- |
| 查看最近的会话，包含已经结束的任务 | `./oneagent session list --all --limit 10` |
| 搜索标题、正文和工具输出 | `./oneagent session search retry.go` |
| 只读对话，或核对已保存的工具输入输出 | `./oneagent session read --chat "$sid"` 或 `./oneagent session read --full "$sid"` |
| 为下一轮调整思考强度 | `./oneagent session set --effort high "$sid"` |
| 在原生 CLI 中接手空闲会话 | `./oneagent attach "$sid"` |
| 统计本周用量，查看模型价格 | `./oneagent cost --week`、`./oneagent pricing` |

<details>
<summary>什么时候用续聊、分叉、交接或快照？</summary>

| 目的 | 做法 | 保留的内容 |
| --- | --- | --- |
| 让原 Agent 继续做 | `session send` | 同一个托管会话的后续轮次 |
| 从某个决定前重新尝试 | `new --resume <原生ID> --fork-at 2`，同时指定支持该操作的引擎和原目录 | 原生历史分支。文件仍在当前工作区，需要隔离改动时另建 Git worktree |
| 让另一个 Agent 理解来龙去脉 | `new --from` | 导入用户与助手文本，新旧会话分别继续 |
| 把实现和审查放在一个任务里 | 桌面或网页的工作区交接 | 来源、交接要求和关联会话，可选择收件人 |
| 把未提交的补丁带到另一台机器 | `handoff scan` → `publish --path` → `start` | 选定的文件改动，需要兼容的 Git 基线。[查看示例](docs/工作区交接指南.md#用命令行分开发布和接手) |

</details>

### 在桌面上组织任务

[桌面端](app/desktop/README.md)可以按会话、工作空间或看板浏览任务。原始对话与子 Agent 分组显示，运行中可以排队追加消息。支持轮中插话的引擎还可以把新要求并入当前轮次。

- **审查与修复**　在对话里输入 `/review claude 检查重试边界` 发起[自动评审](docs/usage.md#桌面自动评审)，用 `/review status` 查看进度。自动评审可能触发修复轮次。只想听取意见时，请使用上面的独立审查。
- **跨会话复用**　按工作空间开启[项目记忆](docs/project-memory.md)，保留构建命令、测试约定和项目决策。启用注入后，选中的记忆会随上下文发送给模型。
- **用量与额度**　区分单次任务的 Token 费用估算与账号的订阅剩余额度。不同 CLI 提供的额度字段有所不同。

<details>
<summary>查看桌面端额度面板示例</summary>

![桌面会话旁的额度面板，按 CLI 显示可用的订阅窗口和重置时间。](docs/images/oneagent-quota.png)

</details>

### 离开电脑后继续处理

在支持的托管会话中开启[审批与问答](docs/session-agent-actions.md)。当 Agent 需要确认命令、文件操作或补充信息时，可在桌面或手机查看请求并作答。任务结束后，通过[完成提醒](docs/turn-completion-notifications.md)回到原轮次，检查[文件改动与产物](docs/session-results.md)。

还可以在手机上[安排定时任务、审阅 GitHub PR 或分享某轮结果](docs/automation-and-sharing.md)。分享前核对正文、附件和有效期，持有链接的人可以读取所选内容。

## 怎样选择部署方式

| 使用场景 | 需要什么 | 从哪里开始 |
| --- | --- | --- |
| 本机运行和检索 | CLI、已登录的 Agent，采集原生历史时运行 daemon | [命令手册](docs/usage.md) |
| macOS 桌面端 | 独立 Go 模块，Go 1.27.3；打包时还需 Node 和 npm | [运行与打包](app/desktop/README.md#运行) |
| 手机或浏览器远程访问 | 自托管 Gateway、HTTPS 和设备令牌。完整多机部署使用 PostgreSQL | [网关配置](docs/mobile-gateway.md) · [手机客户端](mobile/README.md) |
| 另一台机器接手 | 目标机运行 daemon，并配置权限及对应的工作区目录 | [多机设置](docs/usage.md#多台机器) · [工作区映射](docs/工作区交接指南.md#映射各环境的目录) |

Agent 在工作目录所在的机器上运行。手机和浏览器通过网关读取会话并发送请求。同机交接可以读到当前目录的未提交改动，跨机目录映射只决定去哪里工作。需要传递改动时，请先同步代码或使用[文件快照交接](docs/usage.md#跨机器交接代码审查)。

<details>
<summary>构建内嵌网页并启动网关</summary>

参考 [config.example.toml](config.example.toml) 和[网关指南](docs/mobile-gateway.md)配置 `~/.config/oneagent/config.toml`。先构建 Web，再编译 Go，生成的二进制才会包含 `/app/` 页面。

```sh
(cd web && npm ci && npm run build)
make build
./oneagent serve token
```

为每台设备单独生成令牌，妥善保存输出并填入 `[gateway.tokens]`。配置好存储和访问范围后启动本机监听。

```sh
./oneagent serve --listen 127.0.0.1:8787
```

本机访问 `http://127.0.0.1:8787/app/`。其他设备请通过受信任的 HTTPS 入口连接。手机首次登录需手动填写网关地址，网页版刷新后需要重新输入令牌。

</details>

<details>
<summary>查看其他机器上还没结束的工作</summary>

先用 `[collect].exclude_dirs` 排除不希望采集的目录，然后在工作机上启动 `./oneagent daemon`。需要随登录启动时使用 `./oneagent daemon install`，移除服务时使用 `./oneagent daemon uninstall`。

在控制端配置好 `[remote]` 的 URL 和设备令牌后，通过网关查看机器心跳、未完成的主会话和用户发出的请求。

```sh
./oneagent fleet machines
./oneagent fleet sessions --scope main --status unfinished --brief
./oneagent fleet search --role user -- retry.go
```

</details>

> [!IMPORTANT]
> 会话可能包含源码、密钥和工具输出。同步前请核对采集范围。仅在信任控制端和数据库写入者时开启 `accept_commands`。本地 `--approval bypass` 会请求跳过权限检查，设置会影响后续轮次。详见[安全说明](SECURITY.md)。

## 引擎与开发接口

| CLI | `--engine` | 指定历史位置分叉 | `--no-tools` | 压缩上下文 |
| --- | --- | --- | --- | --- |
| OpenAI Codex | `codex` | 支持 | 支持 | 支持 |
| Claude Code | `claude` | 支持 | 支持 | 支持 |
| Antigravity | `agy` | — | 支持 | — |
| Pi | `pi` | — | 支持 | 支持 |
| Grok | `grok` | — | — | — |

表中是 oneAgent 驱动声明的能力。具体操作也取决于已安装的 CLI 版本和模型。详见[原生续聊与分叉](docs/usage.md#续用与分叉原生会话)和[各引擎的消息格式](docs/messages/README.md)。

要在自己的 Go 程序里管理会话，可从 [Go SDK](docs/sdk.md) 的 `session.Manager` 开始。宿主需要在解析参数前调用 `session.ServeWorkerIfRequested()`。完整入口见 [cmd/oneagent/main.go](cmd/oneagent/main.go)。

[架构](docs/architecture.md) · [事件协议](docs/protocol.md) · [贡献指南](CONTRIBUTING.md) · [安全报告](SECURITY.md) · [MIT 许可证](LICENSE)
