# oneAgent

[English](README.md) · **简体中文**　｜　[快速开始](#快速开始) · [使用指南](docs/usage.md) · [桌面端](app/desktop/README.md) · [手机端](app/mobile/README.md) · [文档索引](docs/INDEX.md)

**市面上的编程 Agent 工具这么多，你只需要这一个工作台。**

oneAgent 运行在你自己的 macOS 或 Linux 机器上，无侵入连接本机已安装并登录的 **Codex、Claude Code、Grok、Pi 和 Antigravity**。无需改造原有 CLI，也不必把所有任务都搬进新的入口——你可以继续按习惯使用各个原生工具，同时在桌面、手机、Web 或统一的 CLI 里集中管理多机任务。

![同一个会话，两个入口。在原生 CLI 中开始，在 oneAgent 中接着聊，也能回到原来的终端工具。](docs/images/oneagent-workflow-zh.webp)

## 与市面三方 Agent 工具有何不同

市面上的三方客户端大多试图替代原生 CLI，或者把你锁在单一引擎和单台本机里。oneAgent 选择站在各家原生 CLI 之上，把分散的 Agent、机器、工作区与记忆收拢成一套开放的工作台：

1. **无侵入连接各个 Agent。** 不改造原有 CLI，也不要求从 oneAgent 启动每个任务。你在终端或原生应用里照常使用 Codex、Claude Code、Grok、Pi、Antigravity，oneAgent 在旁无侵入接入，需要时随时接手或交回原生工具。
2. **多机统一管理，Session 采集统一。** 把笔记本、开发机和远端服务器上的托管会话与原生历史统一采集和索引。不管任务在哪台机器运行、由哪个 CLI 发起，都能在一处集中查看、检索、管理与跨设备续聊。
3. **协议分层，统一 CLI 入口。** 从底层引擎驱动、统一会话与事件协议，到本机守护进程、自托管网关与多端客户端清晰分层。除了图形界面，你也可以直接用一套统一的 `oneagent` CLI（或嵌入 Go SDK）编排不同引擎，方便自动化与二次开发。
4. **Workspace 共用，跨 Agent 协作。** 同一个项目工作区在多个 Agent 之间共用目录边界、项目规范与记忆上下文。你可以让 Codex 写实现、交给 Claude Code 或 Grok 做审查，或者从任意节点分叉尝试新思路，不必来回搬运上下文。
5. **跨 Agent 的记忆能力。** 沉淀项目事实、开发偏好、已验证的修复经验以及带有效期的临时约束，按工作区与全局分层维护，并在不同引擎之间共享和按需加载，让各个 Agent 都能记住你的项目约定。
6. **轻量 SuperAgent 助理。** 内置常驻轻量助理，帮你跨机器、跨会话盯盘和跟进——随时问进度、盘点当日工作、监听未完成任务并记录待办，不用自己在不同窗口和机器之间反复切换排查。

![多个 Agent，一条任务线。Codex 实现，Claude Code 审查，在手机上确认测试，在工作区查看每轮改动。](docs/images/oneagent-overview-zh.webp)

## 桌面、手机与 Web

### 手机 App

在手机上找到「修复重试逻辑」这条会话，打开后就能查看代码、核对测试结果，接着追问。

<table align="center">
  <tr>
    <th align="center">多机会话列表</th>
    <th align="center">会话详情</th>
  </tr>
  <tr>
    <td align="center"><a href="docs/images/oneagent-mobile-sessions.png"><img src="docs/images/oneagent-mobile-sessions.png" width="232" alt="手机端汇总 MacBook 和开发机上的会话，标出运行中和待回答的任务"></a></td>
    <td align="center"><a href="docs/images/oneagent-mobile.png"><img src="docs/images/oneagent-mobile.png" width="232" alt="手机端显示 Codex 修改的重试逻辑、三个测试结果和输入框"></a></td>
  </tr>
</table>

### 桌面端

<p align="center">
  <a href="docs/images/oneagent-desktop.png"><img src="docs/images/oneagent-desktop.png" width="680" alt="桌面端打开同一条会话，左侧是多个 Agent 的会话列表，右侧是代码和测试结果"></a>
</p>

*点击图片可查看原图。截图使用演示数据，手机图来自移动客户端的 Web 预览。*

- **桌面端**（[app/desktop](app/desktop/README.md)）：基于 `mygo` 的纯 Go 原生应用，不依赖 Electron 或 WebView，启动快、占用低。集成多机会话管理、工作区与记忆管理、内置终端、文件预览、用量与额度看板以及内置助理。
- **手机端**（[app/mobile](app/mobile/README.md)）：基于 Expo (React Native) 的 iOS / Android 客户端，经由自托管网关实时同步进展，支持跨机新建任务、续聊追问与完成推送。
- **网页端**（`app/web/`）：基于 Svelte 构建并内嵌在 `oneagent serve` 二进制中，搭配 HTTPS 或 Tailscale Serve 即可在浏览器中使用。

## 快速开始

可从 [Releases](https://github.com/AllenXu93/oneAgent/releases/latest) 下载 macOS 或 Linux 版本，也可用 **Go 1.26+** 从源码编译。请先安装并登录至少一个受支持的原生 Agent CLI。

```sh
git clone https://github.com/AllenXu93/oneAgent.git
cd oneAgent

# 按本机架构编译（Apple Silicon 请直接在本机编译，避免走 Rosetta）
make build

# 查看本机已安装的 CLI、可用模型和订阅额度
./oneagent cli list --all --check
./oneagent cli models codex
./oneagent cli usage claude
```

要使用内嵌网页端，请安装 Node.js 24 和 npm，改用 `make build-web`。默认沿用原生权限设置。会话可能包含代码和工具输出，开启跨机同步前请阅读[安全说明](SECURITY.md)。

### 常用命令

```sh
# 用统一 CLI 启动托管会话，返回 Session ID
./oneagent new --engine codex --cwd /path/to/repo "修复 retry.go 的边界问题"

# 在同一工作区请另一个引擎接力，或从已有会话指定轮次分叉
./oneagent new --engine claude --from S "只做审查，列出边界风险"
./oneagent new --engine claude --resume N --fork-at 2 "换用事件驱动方式实现"

# 列出、检索、阅读与实时跟随会话
./oneagent session list --all
./oneagent session search "retry.go"
./oneagent session read --chat S
./oneagent session follow S

# 发送后续指令、切换模型/强度，或交回原生终端
./oneagent session send S "补充单元测试覆盖边界输入"
./oneagent session set --model claude-sonnet-4-6 --effort high S
./oneagent attach S --terminal

# 跨机检索与花费统计
./oneagent fleet sessions --day today --basis overlap --brief
./oneagent cost --session S
```

> 托管轮次会自动注入 `ONEAGENT_SESSION_ID` 与 `ONEAGENT_STATE_DIR`。在 Agent 内部执行 `oneagent session listen S`（别名 `watch`）可注册异步完成提醒；使用 `oneagent session watch S --turn T` 可锁定托管会话 `S` 的指定轮次 `T`，不受后续排队消息影响。外部程序可用 `oneagent session watch S --turn T --snapshot --json` 读取一次本机状态，无需监听会话，也不会投递消息。

### 后台采集、多机与客户端

- **后台采集**：运行 `./oneagent daemon` 自动采集原生 CLI 会话；执行 `./oneagent daemon install` 安装为登录服务（macOS 为 launchd，Linux 为 systemd 用户单元；无常驻登录会话的 Linux 主机执行一次 `loginctl enable-linger $USER`），移除用 `./oneagent daemon uninstall`。
- **桌面端与手机端**：桌面端在 `app/desktop` 下执行 `GOTOOLCHAIN=auto go run .`；手机端在 `app/mobile` 下执行 `npm install && npx expo start --ios`。
- **自托管网关**：用 `./oneagent serve token` 为每台设备分别生成令牌，参考[配置样例](config.example.toml)设置后运行 `./oneagent serve --listen 127.0.0.1:8787`。此地址仅限本机，手机和其他机器请使用[自己的 HTTPS 网关](docs/mobile-gateway.md)。

完整命令、参数与跨机工作区交接说明见 [docs/usage.md](docs/usage.md) 和 [docs/工作区交接指南.md](docs/工作区交接指南.md)。

## 支持的引擎

| CLI | `--engine` | 原生续聊与分叉 | 思考强度 | 额度与成本 |
| --- | --- | --- | --- | --- |
| OpenAI Codex | `codex` | 原生续聊 · 轮次分叉 · 原生队列与审批 | `low` ~ `xhigh` | 订阅额度 · Token 计价 |
| Claude Code | `claude` | 原生续聊 · 指定轮次分叉 (`--fork-at`) | `minimal` ~ `max` | 订阅额度 · Token 计价 |
| Google Antigravity | `agy` | 原生续聊 · 保留图片与结果的复制分支 | 自动继承 | 订阅额度 · Token 计价 |
| Pi | `pi` | 原生续聊 · 原生分叉 | 含 `off` | Token 计价 |
| xAI Grok | `grok` | 原生续聊 · 末尾分叉 · 动态切模型 | `off` ~ `max` | Token 计价 |

所有引擎均支持 `--from` 跨引擎继承对话文本。实际可用能力取决于本机安装的 CLI 版本与对应模型。

## 架构

Agent 始终运行在代码所在的机器上。oneAgent 按「驱动与协议 → 本机服务（daemon）→ 网关与客户端」清晰分层：本机 `daemon` 统一采集原生会话并通过各 CLI 的原生能力接管续聊；会话空闲时可自由切换操作入口，避免并发写入冲突。

```mermaid
flowchart LR
    T["原生终端"] <--> C["Agent CLI"]
    C <--> D["本机服务 · daemon"]
    D <--> A["桌面端"]
    D <--> G["自托管网关"]
    G <--> P["手机端 · Web"]
    G <--> R["其他开发机的 daemon"]
```

- **单机零网关**：本机运行 CLI 或桌面端即可完成统一采集、搜索、记忆与内置助理。
- **多机统一管理**：配置[自托管网关](docs/mobile-gateway.md)和设备令牌后，内网或 NAT 后的开发机通过外连同步会话与领取指令，手机和网页端无需直连数据库。
- **Go SDK 嵌入**：核心能力位于独立分层的 Go 包中，可在宿主程序解析参数前调用 `session.ServeWorkerIfRequested()` 并按需使用 `session.Manager`、`cli.Main` 或 `daemon.Run`，详见 [Go SDK](docs/sdk.md)。

---

[使用指南](docs/usage.md) · [工作区交接](docs/工作区交接指南.md) · [项目记忆](docs/project-memory.md) · [SuperAgent 助理](docs/assistant-runtime.md) · [网关配置](docs/mobile-gateway.md) · [架构设计](docs/architecture.md) · [Go SDK](docs/sdk.md) · [文档索引](docs/INDEX.md) · [安全说明](SECURITY.md) · [参与贡献](CONTRIBUTING.md) · [MIT 许可证](LICENSE)
