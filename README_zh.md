# oneAgent

<p align="center">
  <strong>面向主流 AI Coding Agent 的统一编排调度、跨 CLI 协同与多端可观测中枢</strong>
</p>

<p align="center">
  <a href="README.md">English</a> | <strong>简体中文</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go" alt="Go Version" />
  <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-brightgreen?style=flat" alt="Platforms" />
  <img src="https://img.shields.io/badge/Engines-Claude%20%7C%20Codex%20%7C%20Antigravity%20%7C%20Pi%20%7C%20Grok-blueviolet?style=flat" alt="Engines" />
  <img src="https://img.shields.io/badge/Desktop-Native%20Go%20UI%20(mygo)-orange?style=flat" alt="Desktop UI" />
  <img src="https://img.shields.io/badge/Mobile-Expo%20%2F%20React%20Native-61DAFB?style=flat&logo=react" alt="Mobile App" />
  <img src="https://img.shields.io/badge/Web-Svelte%20PWA%20(Embedded)-FF3E00?style=flat&logo=svelte" alt="Web PWA" />
  <img src="https://img.shields.io/badge/License-MIT-blue?style=flat" alt="License" />
</p>

---

> **首次使用**　请先在本机运行。会话可能包含源码和密钥。远程连接请使用 HTTPS，并用 `oneagent serve token` 为每台设备分别生成令牌。仅在信任所有控制端时开启远程命令。详见[安全与执行权限](SECURITY.md)和[贡献指南](CONTRIBUTING.md)。

## 📌 项目价值与核心定位

随着 **Claude Code**、**OpenAI Codex CLI**、**Google Antigravity (agy)**、**Pi** 和 **xAI Grok** 等自主 AI 编码工具的快速爆发，开发者和技术团队在日常工程实践中面临前所未有的**碎片化割裂与失控感**：

* **工具链语法孤岛**：每个 CLI 采用各自特有的命令格式、参数开关、状态机与输出协议，无法实现跨引擎统一调度、脚本批处理或灵活切换。
* **会话数据分散与黑盒**：各家 CLI 会话散落在不同本地目录（`~/.claude/`、`~/.codex/`、`brain/`），既无法跨机器全局搜索与追溯决策链条，也无法建立团队级的会话沉淀。
* **多 CLI 协作与审查断层**：在同一工程中，让一个 Agent（如 Claude 或 Codex）负责功能实现，再换另一个 Agent（如 Grok）进行对抗性代码审查（Code Review），过去需要繁琐的手动拷贝 Diff、重复投喂上下文或手工切分支。
* **脆弱的长任务生命周期**：长时间运行的代码重构或评估任务受制于终端或 SSH 会话，网络抖动或误关窗口即导致任务失联；后台运行的任务缺乏随时无缝接管（Attach）或动态并入新指令（Steer）的能力。
* **算力与设备的物理割裂**：重型任务运行在高性能远端开发机或 GPU 集群上，而开发者常在本地轻薄本工作或移动出行，缺乏轻巧安全的跨设备协同中枢。
* **Token 消耗与成本黑盒**：CLI 的实时 Token 用量和费用不可见，难以量化单轮对话、单一工程或团队整体的真实模型开销。

---

### 🌟 oneAgent 核心解决方案

**oneAgent** 是专为解决上述痛点打造的**开源 AI Agent 统一编排调度引擎与多端协同可观测枢纽**：

1. **五大主流引擎统一控制平面 (Unified Control Plane)**  
   用统一的 CLI 与 REST API 全面接管 **Claude Code**、**OpenAI Codex**、**Google Antigravity**、**Pi** 和 **Grok**。标准化启动、续聊、模型切换、思考强度调节（Effort）与生命周期管理。
2. **“非侵入采集 + 托管编排”双轨并行 (Dual-Track Telemetry)**  
   * **托管模式**：由 oneAgent 直接调度与监控自主 Agent 执行。  
   * **无感采集模式**：开发者继续在原生终端里随手敲击各家 CLI，后台守护进程实时无感捕获转录日志、命令动作与文件改动，一张大网集中聚合。
3. **跨 CLI 工作区交接与协同审查 (Cross-CLI Workspace Handoff)**  
   支持在同一 Git 工作区一键切换接手 CLI（例如 Codex 写代码 → Grok 审查边界条件）；共享网关 `AGENTS.md` 规则与按 CLI 补充规则；任务总览树自动将「实现对话」与多段「审查对话」深度关联。
4. **高韧性零丢失架构 (Worker Fault Tolerance)**  
   Worker 进程与 CLI 进程组物理解耦，基于内核文件锁与确定性输出回放保障执行稳固。即使 Worker 崩溃或被强杀，任意后续读取透明恢复接管，绝不丢失事件、绝不重复扣费。
5. **逐轮改动结算与产物审查 (Turn Results & Git Checkpoints)**  
   对托管会话在轮次开始和结束自动记录 Git 检查点（Checkpoints），单轮回复旁边直接查看**文件变动清单**、**精确代码 Diff**、**Markdown 报告产物**与**原生图片预览**。
6. **全平台客户端矩阵与系统级完成提醒 (App Ecosystem & Notifications)**  
   * **Desktop App**：纯 Go 原生桌面端（基于 `mygo`），无需 Node/Electron/WebView，数十毫秒极速启动，内存占用极低；支持 `/` 快捷唤起 Skill 菜单、文本引用、排队并入（Steer）与原生终端 Attach。
   * **Mobile App**：基于 Expo (React Native)，集成 iOS Keychain 硬件级安全凭据，采用 Cursor WebSocket 增量长连，支持手势收藏归档与移动端实时干预。
   * **Web PWA**：基于 Svelte 构建，直接内嵌于单个 Go 二进制，结合 Tailscale 即可实现零运维的安全私网穿透。
   * **完成提醒**：macOS 系统通知中心与移动端推送通知（Expo Push / APNs / FCM），长任务结束后无论设备在前台还是锁屏均能精准回跳对应轮次。
7. **全链路成本精算与价格看板 (Token Economics & Pricing)**  
   精准解析厂商 Usage 事件（覆盖 Claude、Codex、Pi 及 Antigravity SQLite 转换），内置阶梯定价模型表（`oneagent pricing`），支持单会话全量穿透计费（`oneagent cost --session`）与多维度图表分析。

---

## 🏗️ 整体系统架构图

oneAgent 采用分层解耦的高弹性架构，客户端、调度网关、边缘采集守护进程与隔离 Worker 互不阻塞：

```mermaid
flowchart TB
    subgraph Clients["客户端层 (Client Ecosystem)"]
        CLI["CLI 命令行工具<br/>(oneagent)"]
        Desktop["桌面端客户端<br/>(Go Native / mygo)"]
        Mobile["移动端 App<br/>(Expo / React Native)"]
        WebPWA["网页端 PWA<br/>(Svelte Embedded)"]
    end

    subgraph NotificationLayer["智能提醒与推送 (Push & Notifications)"]
        DesktopNotify["桌面系统通知<br/>(Notification Center)"]
        MobilePush["移动端远程推送<br/>(Expo Push / APNs / FCM)"]
    end

    subgraph GatewayLayer["服务与接入层 (Gateway & Control API)"]
        Gateway["oneAgent Gateway (HTTP/2 TLS / WebSocket)<br/><code>oneagent serve</code>"]
        Tokens["设备令牌鉴权<br/>(Bearer Token / Keychain)"]
        HandoffMgr["工作区交接与规则中枢<br/>(Handoff / AGENTS.md / Task Tree)"]
        PWAStatic["内嵌 PWA 静态服务<br/>(<code>/app/</code>)"]
    end

    subgraph CentralDB["集中存储层 (Fleet Storage)"]
        Postgres[("PostgreSQL 共享数据库<br/>(多机聚合、历史检索、命令队列、交接记录)")]
    end

    subgraph EdgeMachine["计算节点 / 开发机 (Edge Machine / GPU Rig)"]
        Daemon["边缘守护进程 (oneagent daemon)<br/>• 会话同步 • 原生日志采集 • 命令领取"]
        LocalDB[("本地存储<br/>SQLite / State Dir")]
        Checkpoints["Git 检查点引擎<br/>(逐轮 Diff / 快照生成)"]

        subgraph SessionWorkers["会话隔离运行时 (Worker Processes)"]
            Worker1["Worker #1 (Claude/Codex)<br/>内核文件锁 / 事件解析 / 状态机"]
            Worker2["Worker #2 (Agy/Pi/Grok)<br/>故障透明恢复 / 输出确定性重放"]
        end

        subgraph AgentEngines["受控 AI Coding Agents"]
            Claude["Claude Code<br/>(Stream-JSON / Attach)"]
            Codex["OpenAI Codex CLI<br/>(AppServer / FIFO)"]
            Agy["Google Antigravity<br/>(Transcript Logs / Sidecar DB)"]
            Pi["Pi CLI<br/>(RPC / Extension)"]
            Grok["xAI Grok CLI<br/>(ACP / Native Mode)"]
        end
    end

    %% 连接关系
    Desktop -- "Unix Domain Socket" --> Daemon
    Desktop -. "可选网关连接" .-> Gateway
    Mobile -- "HTTPS / WebSocket" --> Gateway
    WebPWA -- "HTTPS / TLS" --> Gateway
    CLI -- "本地调用" --> Daemon
    CLI -. "跨机调度 (--remote)" .-> Gateway

    Gateway --> Tokens
    Gateway --> HandoffMgr
    Gateway --> PWAStatic
    Gateway --> MobilePush
    Gateway <--> Postgres

    Daemon --> DesktopNotify
    Daemon <--> LocalDB
    Daemon <--> Checkpoints
    Daemon -- "主动外连 (POST /v1/ingest)" --> Gateway
    Daemon -. "或直连 DB" .-> Postgres

    Daemon --> SessionWorkers
    Worker1 --> Claude
    Worker1 --> Codex
    Worker2 --> Agy
    Worker2 --> Pi
    Worker2 --> Grok
```

---

## 🔄 核心特性深潜

### 1. 跨 CLI 工作区交接与协同审查 (Workspace Handoff)

在复杂的研发场景下，单个模型可能存在盲区。oneAgent 允许开发者在同一个 Git 工作区内轻松串联不同 CLI 的长处：

```
[ 用户初始需求 ] ──> 【Codex】编写业务代码与实现 
                           │
                           ▼ (一键发起交接 · 提取变更基线与 Diff)
                     【Grok】对抗性代码审查 (边界条件、并发安全)
                           │
                           ▼ (任务总览树聚合 · 发起定向追问)
                     【Claude】修复审查指出的潜在漏洞
```

* **原话与变更自动打包**：在原会话选择接手 CLI（如 Grok），输入审查要点并发送。oneAgent 自动抓取当前未提交文件与代码 Diff 基线，作为接手任务的上下文。
* **共享 `AGENTS.md` 规则**：在网关统一维护工作区级别的 `AGENTS.md`，并支持为各 CLI 独立配置「补充规则」，启动或交接时自动注入对应 Agent。
* **任务总览树 (Task Overview Tree)**：父任务与多段审查子任务层级清晰，在桌面端和网页端支持通过「发给」单选框精准定向追问，告别混乱。

### 2. 逐轮改动结算与产物审查 (Turn Results)

* **Git 检查点与 Diff 预览**：在托管轮次启动时采集基线快照，轮次收口时对比最终状态。在回复气泡旁点击 **「本轮结果」**，即可即时弹出改动文件清单和彩色 Git Diff。
* **Markdown 报告与产物提取**：工具生成的研究报告、测试日志片段等只读产物结构化提取展示，避免大段文本刷屏干扰正文。
* **跨端原生图片查看**：深度适配 Claude、Codex、Pi 原生生成的图片与图表，桌面端与移动端均可流畅查看原图与缩略图。

### 3. 系统级完成提醒 (Completion Notifications)

* 针对耗时较长的重构、测试或多轮思考任务，无需死守屏幕。
* **桌面端**：前台展示轻量横幅，后台运行或最小化时触发 macOS 系统通知中心弹窗，点击直接激活窗口并定位到对应轮次。
* **移动端**：支持 Expo Push 服务，打通苹果 APNs 与安卓 FCM。手机锁屏或切换应用时同样能收到任务完成或失败提醒。

---

## 📱 客户端生态 (App Ecosystem)

### 1. 桌面端应用 (`app/desktop`)

基于 [mygo](https://github.com/egoist/mygo) 原生渲染框架开发，**彻底摒弃 Electron 与 Chromium WebView**。单二进制文件启动仅需数十毫秒，内存占用保持在超轻水准。

* **会话导航** 支持在「会话」「工作空间」「看板」间切换，可按时间筛选。会话列表和看板按父子关系分组，收起后仍显示子会话的待回答提醒。
* **智能输入栏 (Composer)**：
  - 输入 `/` 弹出 **Skill 指令快捷菜单**，快速注入技能约束。
  - 支持**文本引用高亮**，引文置于命令之后，阅读体验流畅。
  - **排队消息介入 (Steer)**：任务运行期间允许输入下一条指令排队，支持随时编辑、删除或一键**并入当前轮次 (Steer)**。
* **原生 Token 与费用可视化看板**：设置页内嵌原生矢量图表（`mygo/ui/chart`），支持供应商模型映射与日/周/月费用分布筛选。
* **一键终端接管 (Terminal Attach)**：需要进入各 CLI 原生交互界面时，一键唤出系统终端窗口（`attach S`）进行全保真互动。

#### 🖥️ 桌面端界面示意图 (Desktop UI Schematic)

```text
+-----------------------------------------------------------------------------------------------------------------------+
| oneAgent Desktop  [工作空间: backend-core]                              [ 搜索会话 / 目录 / 工作区... ]     [-] [o] [x] |
+------------------------------------+----------------------------------------------------------------------------------+
| 视图: [会话]  (工作空间)  (看板)     | ⚡ backend-core / fix-auth-deadlock                                 [Claude 3.7 Sonnet] |
| 筛选: [全部引擎 v] [近 1 天 v]     | CWD: /Users/alexx/work/auth-service  ·  Tokens: 42.5k  ·  Cost: $0.18            |
+------------------------------------+----------------------------------------------------------------------------------+
|  ▼ 📂 /Users/alexx/work/auth       | 👤 用户 (15:20):                                                                 |
|    [C] fix-auth-deadlock     2m前  |    并发登录时锁竞争偶发死锁，查看 auth_service.go 并修复。                        |
|    [G] review-auth-logic    10m前  |                                                                                  |
|    [X] refactor-token-cache  1h前  | ⚙️ 运行状态 (用时 1m 24s · 本轮消耗: 8.2k tokens · $0.035)                      [展开 ▲] |
|                                    | ┌──────────────────────────────────────────────────────────────────────────────┐ |
|  ▼ 📂 /Users/alexx/work/oneAgent   | │ ✔ [已运行命令]  go test -race -run TestConcurrentLogin ./...                  │ |
|    [C] update-mobile-gateway 3h前  | │ ✔ [已读取文件]  internal/auth/auth_service.go                                 │ |
|    [P] sync-sqlite-events    1d前  | │ ✔ [已编辑文件]  internal/auth/auth_service.go                                 │ |
|                                    | └──────────────────────────────────────────────────────────────────────────────┘ |
|  ▼ 🌐 远端机器: gpu-cluster-1       | 🤖 助手:                                                                         |
|    [G] audit-distributed-lock 30m前|    已调整锁粒度，并发测试 `go test -race` 全部通过。                             |
|                                    |    [📄 本轮结果: 2 个文件修改 · 1 个测试产物]                                   |
+------------------------------------+----------------------------------------------------------------------------------+
| 📌 未读消息 (2):                    | ⏳ 排队中的消息 (1):                                                              |
|   • [G] review-auth-logic (x2)     |   ↳ "检查 context 超时传递是否正确"                                [编辑][删除][Steer] |
|   • [X] refactor-token-cache       +----------------------------------------------------------------------------------+
|                                    | [ 📎 附件 ] [/ 快捷指令]  输入下一条指令... (Enter 发送, Shift+Enter 换行)        |
| [状态: 守护进程已连接 · 3 台机器]  | CLI: [Grok v]  模型: [grok-4.7]  思考强度: [High v]       [ 终端 Attach ] [ 发送 🚀 ]|
+------------------------------------+----------------------------------------------------------------------------------+
```

---

### 2. 移动端应用 (`mobile/`)

基于 **Expo (React Native)** 构建，专为移动办公、远程监控与随身干预设计。支持 iOS 与 Android 原生系统。

* **WebSocket 双向游标增量流 (`/v1/stream`)**：通过 Cursor 游标仅拉取增量事件（Delta），秒级响应，极大节省移动端流量与电量。
* **硬件级密钥安全**：访问凭证存放在 iOS Keychain（通过 `expo-secure-store`），拒绝明文泄露。
* **左滑快捷手势**：支持列表项手势左滑进行快速**收藏置顶**或**归档**操作。
* **常驻重点会话关注 (Follows)**：将长周期核心任务常驻保存于关注列表，跨越活跃时间窗口持续追踪。
* **随身掌控远端算力**：在手机上查看家中 Mac 或 GPU 云主机上的运行进度，随时中止、追问或发起新任务。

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
 │ [G] review-auth-logic     │         ├───────────────────────────┤
 │ 代码审查发现 1 处边界异常 │         │ ⚙️ 正在执行工具...        │
 │ 状态: completed   · $0.22 │         │ ↳ git diff (2 files)      │
 ├───────────────────────────┤         │                           │
 │ 🔴 dev-box · 1h前         │         │ 🤖 助手:                  │
 │ [A] docker-build-pipeline │         │ 单元测试已全部通过。      │
 │ 状态: failed      · $0.05 │         │ [📄 本轮结果: 2 文件变动] │
 ├───────────────────────────┤         ├───────────────────────────┤
 │  📥 会话    📁 目录    ➕ 新建 │         │ [💬 输入指令 / 追问...]   │
 └───────────────────────────┘         └───────────────────────────┘
```

---

### 3. 网页端 PWA (`web/`)

基于 **Svelte** 与 **Vite** 构建，构建产物直接嵌入在 `oneagent` Go 二进制内：
* 执行 `oneagent serve` 即可在本地或云端提供 HTTP API 与 Web 访问入口。
* 结合 **Tailscale Serve**，可在任意设备上直接通过安全的 HTTPS 链接打开 Web PWA 控制台，无需复杂的反向代理或域名解析。
* 完整支持**工作区交接发起**、**多 CLI 任务总览树**与**Markdown 产物渲染**。

---

## ⚡ 核心能力对照

| 能力维度 | oneAgent 表现 | 传统单引擎 CLI 痛点 |
|---|---|---|
| **引擎覆盖面** | 统一接管 Claude Code、Codex、Antigravity、Pi、Grok | 各工具命令语法迥异，配置不通，无法脚本化联动 |
| **会话捕获机制** | **双轨制**：一键托管启动 + 原生终端活动后台非侵入采集 | 必须通过专用入口启动，终端随手敲击的会话无法沉淀 |
| **跨 CLI 协同** | 同一工作区一键交接切换 CLI，共享 `AGENTS.md` 规则 | 会话与上下文被单一厂商格式死锁，难以进行多模型协同审查 |
| **任务结果呈现** | 逐轮记录 Git 检查点，提供代码 Diff 清单与产物预览 | 只能翻找冗长文字流，无法快速掌握实际代码改动 |
| **长任务容灾** | Worker 进程基于内核文件锁独立运行，查询时自动无损接管 | 随 SSH 断开或终端窗口误关而直接夭折 |
| **多机集群穿透** | 守护进程主动向网关反向长连，无需公网 IP 与开端口 | 跨机器必须通过 SSH 跳板手工排查，无法统一多端管控 |
| **任务完成通知** | 桌面 macOS 系统通知 + 手机 APNs / FCM 远程推送 | 开发者只能死守终端等待执行完成 |
| **计费与成本分析** | 统一解析多厂商 Token 用量，支持单会话与周期费用核算 | 盲盒调用，只能等到月末官方账单出账才知消耗 |

---

## 🚀 快速上手 (Quick Start)

### 1. 编译安装

要求 **Go 1.26** 或更高版本，以及至少一个已安装登录的 Agent CLI（如 `claude`、`codex` 或 `grok`）：

```bash
# 1. 克隆代码仓库
git clone https://github.com/allenXu93/oneAgent.git
cd oneAgent

# 2. 编译核心二进制（在要运行它的机器上编译；Apple Silicon 上跑 x86_64
#    二进制会走 Rosetta，白白多耗电）
go build -o oneagent ./cmd/oneagent

# 3. 检查本机已安装的 Agent CLI 状态与版本
./oneagent cli list --all --check
```

`Makefile` 封装了同样的构建，按本机架构编译并用 `git describe` 写入版本号：`make build`、`make test`、`make race`、`make desktop`。打 tag 后的发布包由 `goreleaser release` 按 `.goreleaser.yaml` 产出 darwin/linux 的 amd64/arm64 归档。

### 2. 常用操作精选

```bash
# 启动由 oneAgent 托管的会话（返回 Session ID，例如 019a3b...）
./oneagent new --engine codex --cwd /path/to/repo "排查并修复单元测试"

# 指定模型、思考强度和图片启动 Grok 会话
./oneagent new --engine grok --model grok-4.7 --effort high --image ./arch.png "分析架构图"

# 从已有会话 S 中继承上下文，改用 Claude 引擎接着做
./oneagent new --engine claude --from S "根据前面的结论重构代码"

# 从原生 Claude 会话的第 2 轮分叉出新分支，换一个思路推进
./oneagent new --engine claude --resume N --fork-at 2 "换用事件驱动方式实现"

# 查看所有正在运行或等待回复的会话（汇总托管与采集的原生会话）
./oneagent session list

# 查看指定会话的内容（--chat 仅对话，--full 含工具调用详情）
./oneagent session read --chat S

# 实时跟随追踪输出（Ctrl+C 退出不影响后台继续运行）
./oneagent session follow S

# 向运行中的会话追加指令（若正在执行则进入排队）
./oneagent session send S "顺便补齐相关的集成测试用例"

# 动态调整下一轮的模型和思考强度
./oneagent session set --model gpt-5.5 --effort high S

# 一键唤出原生终端窗口，进行全保真交互
./oneagent attach S --terminal

# 计算单一会话（含 Subagent 与侧边栏 DB）的完整 Token 与美元消耗
./oneagent cost --session S

# 查看本周所有会话的消耗明细与费用估算
./oneagent cost --week

# 查看内置模型定价表
./oneagent pricing
```

> [!TIP]
> 托管会话在执行时会自动注入 `ONEAGENT_SESSION_ID` 和 `ONEAGENT_STATE_DIR` 环境变量。使用 `oneagent session listen S`（别名 `watch`）可以在当前 Agent 内部注册异步监听，当目标任务完成或报错时，Daemon 会自动将完成通知投递给当前会话。

### 3. 多机集群配置 (Multi-Machine Fleet)

在需要运行 Agent 的机器上配置 `~/.config/oneagent/config.toml`（参考 [config.example.toml](config.example.toml)），然后启动后台守护进程：

```bash
# 启动后台守护进程（持久化采集本地事件、上报网关并领取任务）
./oneagent daemon

# 跨机器发起任务调度（直接在远端计算节点 gpu-1 上拉起任务）
./oneagent new --machine gpu-1 --engine grok --cwd /repo "运行并发压测"

# 查看集群中所有节点的会话列表
./oneagent session list --remote
```

不想每次手动拉起，可以安装成登录服务：登录即启动、异常退出自动重启，macOS 日志在 `~/Library/Logs/oneagent/daemon.log`，Linux 用 `journalctl --user -u oneagent-daemon` 查看：

```bash
# macOS 安装为 launchd agent，Linux 安装为 systemd 用户单元
./oneagent daemon install

# 停止并移除服务
./oneagent daemon uninstall
```

服务运行的就是安装时这个二进制，并带上安装命令的 `--config` 与 `--state-dir`。Linux 主机若没有常驻登录会话，执行一次 `loginctl enable-linger $USER`，退出登录后用户单元也会继续运行。

### 4. 启动网关与多端体验 (Gateway & Web/Mobile)

```bash
# 启动网关服务（提供 REST API、WebSocket 流与内嵌 Web PWA）
./oneagent serve --listen 127.0.0.1:8787

# 结合 Tailscale 暴露给私有网络设备安全访问
tailscale serve --bg https / http://127.0.0.1:8787
```

* **桌面端启动**：`cd app/desktop && go run .`
* **移动端启动**：`cd mobile && npx expo start --ios`

> [!NOTE]
> 若需开启移动端后台推送提醒，请在网关配置文件 `[gateway]` 下设置 `expo_push = true`，并在环境变量中提供 `ONEAGENT_EXPO_ACCESS_TOKEN`。

---

## 📋 CLI 命令全景速查 (Cheatsheet)

| 顶层命令 | 子命令 / 核心参数 | 功能说明 |
|---|---|---|
| **`oneagent new`** | `[TEXT] --engine <claude\|codex\|agy\|pi\|grok>` | 启动托管会话（支持 `--from` 跨引擎继承、`--fork-at` 分叉、`--machine` 跨机调度） |
| **`oneagent session`** | `list [--all] [--remote]` | 列出所有活跃或已归档会话（支持跨机聚合） |
| | `read <S> [--chat] [--full] [--limit N]` | 查看会话转录日志 |
| | `follow <S>` | 实时追踪会话输出流 |
| | `send <S> [TEXT]` | 追加发送新指令（自动排队） |
| | `set <S> [--model M] [--effort E] [--name N]` | 动态修改下一轮的模型、思考强度或标题 |
| | `listen <S>` / `watch <S>` | 注册异步完成通知，目标结束时通知当前会话 |
| | `compact <S>` | 在当前轮次结束后压缩上下文上下文 |
| | `stop <S>` | 立即中止正在执行的任务 |
| | `archive <S>` / `unarchive <S>` | 归档或恢复会话 |
| **`oneagent handoff`** | `scan MACHINE:ENGINE:NATIVE_ID` | 扫描工作区变更、基础基线与候选目标 |
| | `publish MACHINE:ENGINE:NATIVE_ID [MSG]` | 发布选定修改与审查请求快照 |
| | `start <ID>` | 还原快照并在接手机器上启动审查 CLI |
| | `list` | 列出网关上的工作区审查交接任务 |
| **`oneagent workspace`**| `create <NAME> --cwd <DIR>` | 在本机注册指定工作区（自动关联 Git 仓库） |
| | `list` / `show <NAME>` / `remove <NAME>` | 列出、查看或注销本地工作空间 |
| **`oneagent cost`** | `--session <ID>` | 穿透统计指定会话的全量 Token 细项与估算费用 |
| | `--day` / `--week` / `--month` | 按时间周期分组汇总所有模型消耗 |
| **`oneagent pricing`** | `[MODEL]` | 打印内置的模型 Token 阶梯单价表 |
| **`oneagent attach`** | `<S> [--terminal]` | 唤出原生终端窗口，无缝移交回原生 CLI 交互 |
| **`oneagent cli`** | `list [--all] [--check]` | 检查本机各 Agent CLI 的安装与更新状态 |
| | `upgrade [NAME]` / `install <NAME>` | 升级或安装指定的 Agent CLI |
| | `usage [NAME]` | 查询指定 CLI 的官方订阅/配额使用情况 |
| **`oneagent daemon`** | `--config <PATH>` | 启动边缘常驻守护进程（采集、上报、执行调度） |
| | `install` / `uninstall` | 安装为 launchd agent 或 systemd 用户单元，或移除 |
| | `stop` | 停止该状态目录下运行的守护进程 |
| **`oneagent serve`** | `--listen <ADDR>` | 启动网关服务（提供 API、WebSocket 与 PWA） |

---

## 🛠️ 支持的 Agent 引擎矩阵

| 引擎代号 | 对应 CLI / 工具 | 交互模式 | 实时流式 | 续聊 / 分叉 | 思考强度档位 (Effort) | 成本精算 |
|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| **`claude`** | Claude Code | Stream-JSON | ✅ 支持 | 原生续聊 + 指定轮次分叉 (`--fork-at`) | `minimal` ~ `max` | ✅ 精确按事件计价 |
| **`codex`** | OpenAI Codex CLI | AppServer (FIFO) | ✅ 支持 | 原生续聊 + 按轮次分叉（CLI ≥ 0.170.0）+ 对话继承 (`--from`) | `low` ~ `xhigh` | ✅ 支持缓存差分计算 |
| **`agy`** | Google Antigravity | Transcript Watch | ✅ 支持 | 原生续聊 + 对话继承 (`--from`) | 自动继承 | ✅ 侧边栏 DB 自动转换 |
| **`pi`** | Pi CLI | RPC / Extension | ✅ 支持 | 原生续聊 + 原生分叉 | 含 `off` 档位 | ✅ 价格表换算去重 |
| **`grok`** | xAI Grok CLI | ACP / Native Mode | ✅ 支持 | 原生续聊 + 末尾分叉 + 模型动态切换 | `off` ~ `max` | ✅ 价格表匹配计算 |

---

## 📦 嵌入其他 Go 程序 (Go SDK)

oneAgent 核心被模块化解耦，可直接作为 Go 依赖包嵌入私有运维平台或工程守护进程：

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
    // 1. Worker 进程自执行调度（必须在命令行参数解析前调用）
    session.ServeWorkerIfRequested()

    // 2. 作为子命令直接嵌入宿主 CLI (例如: host-cli agent run ...)
    // os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

    // 3. 在宿主常驻服务中启动采集与同步守护进程
    // err := daemon.Run(ctx, daemon.Options{Config: cfg, Sink: customSink, Log: os.Stderr})
}
```

更详细的 Go SDK 接口说明与生命周期规范请参阅 [docs/sdk.md](docs/sdk.md)。

---

## 📚 延伸文档指南

| 专题分类 | 文档入口 | 核心内容 |
|---|---|---|
| **使用指南** | [使用手册与命令全景 (docs/usage.md)](docs/usage.md) | 包含每个子命令的完整参数说明与高级用法 |
| **跨 CLI 协作** | [工作区交接指南 (docs/工作区交接指南.md)](docs/工作区交接指南.md) | 在同一工作区切换 CLI 审查、共享 `AGENTS.md` 与任务总览 |
| **架构与协议** | [核心架构与状态机设计 (docs/design.md)](docs/design.md) | Worker 容错、内核文件锁与状态机生命周期 |
| | [数据通信协议与事件规约 (docs/protocol.md)](docs/protocol.md) | 标准化 Event Stream 与 JSON 契约 |
| **客户端生态** | [桌面端设计与选型 (docs/client.md)](docs/client.md) | 纯 Go 原生 UI 选型、渲染树与交互机制 |
| | [移动端网关与跨端同步 (docs/mobile-gateway.md)](docs/mobile-gateway.md) | Cursor 增量流、Keychain 安全与 Tailscale 组网 |
| | [会话完成提醒设计 (docs/turn-completion-notifications.md)](docs/turn-completion-notifications.md) | 系统横幅与 Expo 远程推送事件契约 |
| | [逐轮结果与改动审查 (docs/session-results.md)](docs/session-results.md) | Git 检查点、文件 Diff、Markdown 产物与图片采集 |
| **SDK 开发** | [Go SDK 接入指引 (docs/sdk.md)](docs/sdk.md) | 将 oneAgent 嵌入宿主进程的接口规范 |

---

## 📄 开源许可证

本项目基于 [MIT 许可证](LICENSE) 开源。欢迎提交 Issue 与 Pull Request 共同完善！
