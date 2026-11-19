# oneAgent

<p align="center">
  <strong>面向主流 AI Coding Agent 的统一编排调度与多端可观测性中枢</strong>
</p>

<p align="center">
  <a href="README.md">English</a> | <strong>简体中文</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go" alt="Go Version" />
  <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-brightgreen?style=flat" alt="Platforms" />
  <img src="https://img.shields.io/badge/Engines-Claude%20%7C%20Codex%20%7C%20Antigravity%20%7C%20Pi-blueviolet?style=flat" alt="Engines" />
  <img src="https://img.shields.io/badge/Desktop-Native%20Go%20UI%20(mygo)-orange?style=flat" alt="Desktop UI" />
  <img src="https://img.shields.io/badge/Mobile-Expo%20%2F%20React%20Native-61DAFB?style=flat&logo=react" alt="Mobile App" />
  <img src="https://img.shields.io/badge/Web-Svelte%20PWA%20(Embedded)-FF3E00?style=flat&logo=svelte" alt="Web PWA" />
</p>

---

## 📌 项目价值与核心定位

随着 **Claude Code**、**OpenAI Codex CLI**、**Google Antigravity (agy)** 和 **Pi** 等自主 AI 编码工具的快速普及，开发者和研发团队面临前所未有的**碎片化与失控感**：

* **碎片化工具链与工作流**：每个 CLI 拥有完全不同的命令语法、状态格式和配置方式，难以统一调度与批处理。
* **孤岛化的会话数据**：各家 CLI 会话散落在不同目录（`~/.claude/`、`~/.codex/`、`brain/`），无法全局检索、难以追溯历史决策，更无法跨机器查看与接管。
* **脆弱的长任务生命周期**：SSH 断连或终端误关容易导致正在运行的任务失联；后台运行的任务无法方便地 attach 终端或动态并入新指令（steer）。
* **算力与设备的物理割裂**：开发者通常在本地轻薄本（如 MacBook）工作，而重型任务运行在远端开发机或 GPU 集群上，缺乏优雅的轻量化移动端/桌面端控制中枢。
* **Token 与成本黑盒**：CLI 的 Token 消耗与费用不可见，难以评估每一轮思考与工具执行的实际开销。

### 🌟 oneAgent 带来的核心价值

**oneAgent** 是为解决上述痛点而打造的**统一 AI Agent 编排引擎与多端协同枢纽**：

1. **统一控制平面 (Unified Control Plane)**：用一套标准 CLI/API 统一拉起、交互、归档和管理 Claude、Codex、agy、pi。
2. **“非侵入采集 + 托管编排”双轨并行**：既支持由 oneAgent 直接托管任务，也能在后台无感采集开发者在系统终端里直接运行的各家原生 CLI 会话，会话一张网汇总。
3. **高韧性零丢失架构 (Worker Fault Tolerance)**：Worker 进程与 CLI 进程组物理隔离，利用内核文件锁与确定的输出回放机制；Worker 崩溃或被杀后，任意读取操作自动透明接管，绝不丢失事件、绝不重复扣费。
4. **跨引擎上下文迁移与分叉 (Cross-Engine Fork & Handoff)**：支持从任意轮次分叉对话（`--fork-at 2`），甚至将 Claude 的上下文无缝导入 Codex 继续执行（`--from`）。
5. **多机集群与反向网关 (Fleet & NAT Traversal)**：内网/家里的开发机无需公网 IP 和开放端口，通过主动外连反向通道即可上报会话并领取执行命令。
6. **全平台客户端矩阵 (App Ecosystem)**：
   * **Desktop App**：纯 Go 原生 UI（基于 `mygo`），无需 Node/Electron/WebView，单二进制秒级启动，极低资源占用。
   * **Mobile App**：基于 Expo (React Native)，集成 iOS Keychain 硬件级凭证安全，随时随地在手机上查看进度与续聊。
   * **Web PWA**：基于 Svelte 构建，内嵌于单个 Go 二进制，零额外运维开箱即用。
7. **精准到每一轮的成本精算 (Token & Cost Observability)**：实时解析厂商 Usage 事件，内置模型阶梯定价表，支持按轮次、按会话、按日/周/月进行精确估价。

---

## 🏗️ 整体系统架构图

oneAgent 采用分层解耦架构，客户端、调度网关、边缘采集守护进程与会话 Worker 互不阻塞：

```mermaid
flowchart TB
    subgraph Clients["客户端层 (Client Ecosystem)"]
        CLI["CLI 终端工具<br/>(oneagent)"]
        Desktop["桌面端客户端<br/>(Go Native / mygo)"]
        Mobile["移动端 App<br/>(Expo / React Native)"]
        WebPWA["网页端 PWA<br/>(Svelte Embedded)"]
    end

    subgraph GatewayLayer["服务与接入层 (Gateway & Control API)"]
        Gateway["oneAgent Gateway (HTTP/2 TLS / WebSocket)<br/><code>oneagent serve</code>"]
        Tokens["设备令牌鉴权<br/>(Bearer Token / Keychain)"]
        PWAStatic["内嵌 PWA 静态服务<br/>(<code>/app/</code>)"]
    end

    subgraph EdgeMachine["计算节点 / 开发机 (Edge Machine / GPU Rig)"]
        Daemon["边缘守护进程 (oneagent daemon)<br/>• 会话同步 • 原生日志采集 • 命令领取"]
        LocalDB[("本地存储<br/>SQLite / State Dir")]
        
        subgraph SessionWorkers["会话隔离运行时 (Worker Processes)"]
            Worker1["Worker #1<br/>内核文件锁 / 事件解析"]
            Worker2["Worker #2<br/>故障自动恢复 / 重建"]
        end

        subgraph AgentEngines["受控 AI Coding Agents"]
            Claude["Claude Code<br/>(Stream-JSON / Attach)"]
            Codex["OpenAI Codex CLI<br/>(AppServer / FIFO)"]
            Agy["Google Antigravity<br/>(Transcript Logs)"]
            Pi["Pi CLI<br/>(RPC / Extension)"]
        end
    end

    subgraph CentralDB["集中存储层 (Fleet Database)"]
        Postgres[("PostgreSQL 共享数据库<br/>(多机聚合、历史检索、命令队列)")]
    end

    %% 连接关系
    Desktop -- "Unix Domain Socket" --> Daemon
    Desktop -. "可选网关连接" .-> Gateway
    Mobile -- "HTTPS / WebSocket" --> Gateway
    WebPWA -- "HTTPS / TLS" --> Gateway
    CLI -- "本地调用" --> Daemon
    CLI -. "跨机查询 (--remote)" .-> Postgres

    Gateway --> Tokens
    Gateway --> PWAStatic
    Gateway <--> Postgres

    Daemon <--> LocalDB
    Daemon -- "主动外连 (POST /v1/ingest)" --> Gateway
    Daemon -. "或直连 DB" .-> Postgres

    Daemon --> SessionWorkers
    Worker1 --> Claude
    Worker1 --> Codex
    Worker2 --> Agy
    Worker2 --> Pi
```

---

## 📱 客户端生态 (App Ecosystem)

### 1. 桌面端应用 (`app/desktop`)

采用 [mygo](https://github.com/egoist/mygo) 原生渲染，**彻底摒弃 Electron 与 Chromium WebView**。单二进制文件启动仅需数十毫秒，内存占用极低。

* **多维度会话导航**：支持「活跃对话」、「目录树」、「工作空间 (Workspace)」三大视图模式；自动展示 1 小时/1 天/1 周活跃过滤与未读红点。
* **原生 Token 与费用可视化看板**：设置页内嵌原生图表（`mygo/ui/chart`），直观呈现各机器、各模型的历史 Token 消耗趋势与日/周/月费用分布。
* **跨机工作区智能聚合 (Workspace Merging)**：自动识别不同开发机上相同 Git 仓库的工作空间，支持在服务端将其合并为统一工程视图。
* **实时流式与折叠式设计**：执行状态行展示计时器与动作摘要；展开可深入查看每一个命令执行、文件 Diff 变更、网络搜索与思考过程（Thinking）。
* **轮次级计价看板**：会话头部实时计算累计 Token 与总花费，每一轮次（Turn）后直接显示单轮美元估算与单价。
* **平滑交互与队列介入 (Steer)**：支持在任务运行期间输入下一轮排队消息，支持一键将排队消息合并到当前轮次（Steer）；断电或崩溃时保留未发送草稿。
* **原生终端无缝接管 (Attach)**：对需要人工交互的场景，一键唤出原生终端窗口（`attach S`），直接进入 CLI 原生续聊界面。

#### 🖥️ 桌面端界面示意图 (Desktop UI Schematic)

```text
+---------------------------------------------------------------------------------------------------------------+
| oneAgent Desktop  [工作空间: backend-core]                      [ 搜索会话 / 目录 / 工作区... ]     [-] [o] [x] |
+------------------------------------+--------------------------------------------------------------------------+
| 视图: [活跃会话]  (目录)  (工作区)   | ⚡ backend-core / fix-auth-deadlock                         [Claude 3.7 Sonnet] |
| 筛选: [全部引擎 v] [近 1 天 v]     | CWD: /Users/alexx/work/auth-service  ·  Tokens: 42.5k  ·  Cost: $0.18    |
+------------------------------------+--------------------------------------------------------------------------+
|  ▼ 📂 /Users/alexx/work/auth       | 👤 用户 (15:20):                                                         |
|    [C] fix-auth-deadlock     2m前  |    并发登录时锁竞争偶发死锁，查看 auth_service.go 并修复。                |
|    [X] refactor-token-cache 10m前  |                                                                          |
|    [A] benchmark-jwt-crypto  1h前  | ⚙️ 运行状态 (用时 1m 24s · 本轮消耗: 8.2k tokens · $0.035)              [展开 ▲] |
|                                    | ┌──────────────────────────────────────────────────────────────────────┐ |
|  ▼ 📂 /Users/alexx/work/oneAgent   | │ ✔ [已运行命令]  go test -race -run TestConcurrentLogin ./...          │ |
|    [C] update-mobile-gateway 3h前  | │ ✔ [已读取文件]  internal/auth/auth_service.go                         │ |
|    [P] sync-sqlite-events    1d前  | │ ✔ [已编辑文件]  internal/auth/auth_service.go (查看 Diff 对比)         │ |
|                                    | └──────────────────────────────────────────────────────────────────────┘ |
|  ▼ 🌐 远端机器: gpu-cluster-1       | 🤖 助手:                                                                 |
|    [X] fine-tune-lora-v2     30m前 |    死锁原因是互斥锁加锁顺序颠倒导致。我已调整锁粒度，补充了并发测试，     |
|                                    |    目前 `go test -race` 已全部通过。                                     |
+------------------------------------+--------------------------------------------------------------------------+
| 📌 未读消息 (2):                    | ⏳ 排队中的消息 (1):                                                      |
|   • [X] refactor-token-cache (x3)  |   ↳ "顺便给这段逻辑加上 OpenTelemetry tracing"            [编辑] [删除] [Steer]  |
|   • [A] benchmark-jwt-crypto       +--------------------------------------------------------------------------+
|                                    | [ 📎 拖拽添加附件 ]  输入下一条指令... (Enter 发送, Shift+Enter 换行)     |
| [状态: 守护进程已连接 · 3 台机器]  | 模型: [默认 (claude-3-7-sonnet)]  思考强度: [High v]   [ 终端 Attach ] [ 发送 ]|
+------------------------------------+--------------------------------------------------------------------------+
```

---

### 2. 移动端应用 (`mobile/`)

基于 **Expo (React Native)** 构建，专为随身监控与移动端干预设计。支持 iOS 与 Android 原生平台。

* **WebSocket 双向游标增量流 (`/v1/stream`)**：与网关建立轻量持久长连接，通过 Cursor 仅拉取增量事件（Delta），告别轮询开销，实现毫秒级响应并大幅降低手机流量与耗电。
* **硬件级密钥安全**：访问凭证存放在 iOS Keychain（通过 `expo-secure-store`），拒绝明文配置暴露。
* **常驻重点会话关注 (Follows)**：即使会话超出近期活跃窗口，一键「关注」后仍将常驻保存于 Keychain 关注列表中，长期追踪超长生命周期任务。
* **原生文本渲染与零开销**：Markdown 渲染直接映射为原生 Text 节点，兼顾排版表现与流畅滑动。
* **多机器穿透控制**：即便离开电脑，也能在移动端查看家中 Mac 或数据中心 GPU 集群上正在跑的会话，随时追问、终止或下发新任务。

#### 📱 移动端界面示意图 (Mobile UI Schematic)

```text
 ┌───────────────────────────┐         ┌───────────────────────────┐
 │ oneAgent Fleet       🔍 ⚙️ │         │ ‹ 会话详情            ··· │
 ├───────────────────────────┤         ├───────────────────────────┤
 │ [全部]  [活跃中]  [工作空间] │         │ ⚡ fix-auth-deadlock      │
 ├───────────────────────────┤         │ 机器: macbook · Claude    │
 │ 🟢 macbook · 2m前          │         │ 状态: 运行中 (42s) · $0.18│
 │ [C] fix-auth-deadlock     │         ├───────────────────────────┤
 │ 并发登录锁竞争偶发死锁... │         │ 👤 用户:                  │
 │ 状态: in_progress · $0.18 │         │ 并发登录锁竞争偶发死锁，  │
 ├───────────────────────────┤         │ 查看 auth_service.go 并修 │
 │ ⚪ gpu-cluster-1 · 15m前   │         │ 复。                      │
 │ [X] train-lora-checkpoint │         │                           │
 │ Epoch 4/10 完成，测试指标 │         │ ⚙️ 正在执行工具...        │
 │ 状态: completed   · $1.42 │         │ ↳ git diff (3 files)      │
 ├───────────────────────────┤         │                           │
 │ 🔴 dev-box · 1h前         │         │ 🤖 助手:                  │
 │ [A] docker-build-pipeline │         │ 正在运行单元测试排查 race │
 │ 编译报错: exit status 1   │         ├───────────────────────────┤
 │ 状态: failed      · $0.05 │         │ [💬 输入新消息 / 指令...]  │
 ├───────────────────────────┤         │ 模型: Sonnet  Effort: High│
 │  📥 会话    📁 目录    ➕ 新建 │         │ [ ⏹ 停止 ]     [ 🚀 发送 ] │
 └───────────────────────────┘         └───────────────────────────┘
```

---

### 3. 网页端 PWA (`web/`)

基于 **Svelte** 与 **Vite** 构建，构建产物直接嵌入在 `oneagent` Go 二进制内：
* 执行 `oneagent serve` 即可在本地或云端提供 HTTP API 与 Web 访问入口。
* 结合 **Tailscale Serve**，可在任意设备上直接通过安全的 HTTPS 链接打开 Web PWA 控制台，无需复杂的反向代理或域名解析。

---

## ⚡ 核心能力一览

| 能力维度 | oneAgent 表现 | 传统单引擎 CLI 痛点 |
|---|---|---|
| **引擎统一性** | 统一管理 Claude、Codex、agy、pi，参数与行为归一化 | 语法各异，参数不通，难以批量脚本化 |
| **会话捕获机制** | **双轨制**：托管启动 + 原生终端活动后台非侵入采集 | 必须使用专用入口，日常在终端随手启动的会话丢失追溯 |
| **异常恢复** | Worker 进程崩溃后，查询时自动无损接管，零丢事件 | CLI 随终端窗口关闭而异常中断，工作流受损 |
| **跨引擎分叉** | 支持按轮次分叉（`--fork-at`），跨引擎转移上下文（`--from`） | 会话死锁在单个厂商体系内，无法互通迁移 |
| **多机协同** | 守护进程主动反向长连网关，穿透 NAT，开箱支持多机调度 | 跨机器必须通过 SSH 手工跳板，没有统一管理界面 |
| **计费与成本** | 自动提取 Token 细项（输入/输出/缓存读写），多维度核算成本 | 盲盒调用，账单出账后才知消耗多少 |

---

## 🚀 快速上手 (Quick Start)

### 1. 编译安装

要求 **Go 1.26** 或更高版本，以及至少一个已安装登录的 Agent CLI（如 `claude` 或 `codex`）：

```bash
# 克隆仓库
git clone https://github.com/allenXu93/oneAgent.git
cd oneAgent

# 编译核心二进制
go build -o oneagent ./cmd/oneagent

# 验证安装与环境
./oneagent cli list --all --check
```

### 2. 常用操作速览

```bash
# 启动一个由 oneAgent 托管的会话（自动返回 Session ID，例如 019a3b...）
./oneagent new --engine codex --cwd /path/to/repo "排查并修复单元测试"

# 从已有会话 S 中导入上下文，改用 Claude 引擎接着做
./oneagent new --engine claude --from S "根据前面的结论重构代码"

# 从原生 Claude 会话的第 2 轮分叉出新分支，换一个思路推进
./oneagent new --engine claude --resume N --fork-at 2 "尝试换用事件驱动方式实现"

# 查看所有正在运行或等待回复的会话（同时汇总托管与被采集的原生会话）
./oneagent session list

# 查看指定会话的对话内容（支持 --chat 仅对话，--full 含工具调用，--limit 限制条数）
./oneagent session read --chat S

# 实时跟随追踪输出（默认展示对话与工具摘要，随时 Ctrl+C 退出不影响后台运行）
./oneagent session follow S

# 在 oneAgent 托管的 Agent 内注册异步监听，S 完成后通知当前会话
./oneagent session listen S       # watch 是 listen 的别名

# 向运行中的会话追加指令（可单轮覆盖环境变量或调整参数）
./oneagent session send S "顺便补齐相关的集成测试用例"

# 动态调整下一轮的模型和思考强度
./oneagent session set --model gpt-5.5 --effort high S

# 唤出独立终端窗口，将控制权交还给原生 CLI 进行互动
./oneagent attach S --terminal

# 统计分析 Token 消耗与费用估算
./oneagent cost --week
```

托管 Agent 的每一轮都会注入 `ONEAGENT_SESSION_ID` 和 `ONEAGENT_STATE_DIR`。
`session listen S` 从环境变量识别接收通知的会话，并立即返回；daemon 持久化监听，重启后继续处理。
监听范围为同一台机器、同一 state 目录内的托管会话，绑定注册时的当前任务（有排队消息时绑定队尾）。
任务成功、失败、取消或提前结束时，daemon 向当前会话排入一条包含目标 session、turn 和状态的消息；
正在运行的接收会话会在后续轮次处理通知。已结束的任务也会通知，同一次任务的重复注册不会重复投递。

桌面设置的「Agent」页可按机器与 Agent 保存默认模型和思考强度，新建对话或切换 Agent 时自动选中；
选择「CLI 默认」可恢复原生默认行为。「Agent」页还可展开已采集的 Skill；独立的「Skill」页按名称汇总，
列出使用它的机器、Agent、文件路径及内容版本。远端机器需要更新 daemon 后上报 Skill（通常十分钟内刷新）。

### 3. 多机集群与后台守护进程 (Multi-Machine Fleet)

在需要托管或被采集的机器上创建配置文件 `~/.config/oneagent/config.toml`（参考 [config.example.toml](config.example.toml)），然后启动守护进程：

```bash
# 启动后台守护进程（持久化采集本地事件并上报）
./oneagent daemon

# 跨机器发起任务调度（指定远端计算节点 gpu-1）
./oneagent new --machine gpu-1 --engine claude --cwd /repo "运行模型微调评估"

# 查看集群中所有节点的会话列表
./oneagent session list --remote
```

### 4. 启动网关与多端服务 (Gateway & Web/Mobile)

```bash
# 启动网关服务（提供 REST API 与内嵌 Web PWA）
./oneagent serve --listen 127.0.0.1:8787

# 结合 Tailscale 暴露给私有网络设备安全访问
tailscale serve --bg https / http://127.0.0.1:8787
```

* **桌面端**：进入 `app/desktop` 目录执行 `go run .` 启动原生客户端。
* **移动端**：进入 `mobile` 目录执行 `npx expo start --ios` 体验移动 App。

手机后台轮次提醒需要升级来源机器的 worker／daemon 和 Gateway。默认开启 App 内事件读取，后台推送需在网关配置的 `[gateway]` 下设置 `expo_push = true`。Expo 项目开启推送访问令牌校验时，在 `oneagent serve` 的环境变量中设置 `ONEAGENT_EXPO_ACCESS_TOKEN`。手机使用配置了 EAS 项目 ID 与对应 APNs／FCM 凭据的原生构建。

---

## 🛠️ 支持的 Agent 引擎矩阵

| 引擎代号 | 对应 CLI / 工具 | 交互模式 | 实时流式 | 原生续聊 / 分叉 | 思考强度档位 (Effort) | 成本精算 |
|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| **`claude`** | Claude Code | Stream-JSON | 支持 | 续聊 + 指定轮次分叉 (`--fork-at`) | `minimal` ~ `max` | ✅ 精确按事件计价 |
| **`codex`** | OpenAI Codex CLI | AppServer (FIFO) | 支持 | 续聊 + 对话复制 (`--from`) | `low` ~ `xhigh` | ✅ 支持缓存差分计算 |
| **`agy`** | Google Antigravity | Transcript Watch | 支持 | 续聊 + 对话复制 (`--from`) | 自动继承 | ⚠️ 依赖厂商日志 |
| **`pi`** | Pi CLI | RPC / Extension | 支持 | 续聊 + 原生分叉 | 含 `off` 档位 | ✅ 支持价格表换算 |

---

## 📦 嵌入其他 Go 程序 (Go SDK)

oneAgent 核心被拆解为可复用的 Go 模块，支持被直接嵌入至私有部署平台或内部管控系统：

```go
package main

import (
    "context"
    "os"
    "github.com/allenXu93/oneAgent/cli"
    "github.com/allenXu93/oneAgent/daemon"
    "github.com/allenXu93/oneAgent/session"
)

func main() {
    // 1. Worker 进程自执行调度（必须在参数解析前执行）
    session.ServeWorkerIfRequested()

    // 2. 作为 CLI 子命令调用 (如: myhost agent run ...)
    // os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

    // 3. 在宿主常驻服务中启动采集守护进程
    // err := daemon.Run(ctx, daemon.Options{Config: cfg, Sink: customSink, Log: os.Stderr})
}
```

详细 SDK 规范与高级接入模式请参阅 [docs/sdk.md](docs/sdk.md)。

---

## 📚 延伸文档指南

* [使用手册与命令全景 (Usage)](docs/usage.md)
* [核心架构与状态机设计 (Architecture Design)](docs/design.md)
* [桌面端客户端设计与选型思考 (Desktop Client Design)](docs/client.md)
* [移动端与跨端网关设计 (Mobile Gateway)](docs/mobile-gateway.md)
* [数据通信协议与事件规约 (Protocol)](docs/protocol.md)
* [Go SDK 接入指引 (SDK Guide)](docs/sdk.md)

---

## 📄 开源许可证

本项目基于 [MIT 许可证](LICENSE) 开源。欢迎提交 Pull Request 与 Issue！
