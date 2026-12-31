# 工作区、关联会话与运行上下文设计

日期：2026-11-26  
基线：`codex/local-preview-20261125`（`f06b7b4`，已合入 `origin/main` `3fe5940` 与 `workspace` v3 多目录）

本文覆盖三块相互关联的改造：任务总览与「新建关联会话」、Harness 运行层上下文注入（任务组会话引用与共享规则）、工作区多目录及 Worktree 隔离。桌面基础渲染与 daemon 事件总线分别见 [桌面会话渲染与交互设计](desktop-conversation-rendering.md) 和 [daemon 事件驱动与变更通知](daemon-event-driven.md)。

---

## 1. 目标与边界

1. **把「交接」和「旁路」统一为「新建关联会话」**：在主会话运行中可以直接并行拉起同 CLI/同模型或跨 CLI 的新会话，不打断原会话，也不切换总览头部和内容
2. **上下文注入收拢到 Harness**：前端只负责选人和发用户原话；同任务组其他会话的定位信息（Session ID、CLI、模型、状态、最近完成轮次）由运行层在每轮启动前动态生成并注入，不放全量对话正文
3. **共享规则去重且不阻断离线运行**：同机 CLI 已原生读取相同 `AGENTS.md` 时不再重复注入；规则每轮刷新并保留本地缓存，网关离线不阻断本地建会话
4. **打通多目录工作区与 Worktree 全链路**：多目录不仅用于本机侧栏分组，还要同步到网关上报、CLI 启动参数、桌面文件栏；并行写代码场景支持一键起隔离 Worktree
5. **收口侧栏分组体验**：支持把 Codex 原生多目录 Project 一键转为 oneAgent 工作空间、支持工作空间置顶排序与单会话显式归属

非目标：

- 不把历史对话全文自动拼接进新会话 prompt，只提供可读会话引用，由模型按需调用 `oneagent session read` 读取
- 不引入任意层级自定义分区（Section），继续沿用「关注 / 本地 / 远程 / 工作空间」四视图结构

---

## 2. 模块一：任务总览与「新建关联会话」

### 2.1 现状问题

- 桌面总览 [review.go](../app/desktop/internal/view/review.go#L298-L308) 切换「发给…」时直接调用 `a.openSession(key)`，而 [app.go](../app/desktop/internal/view/app.go) 的 `a.header(c)` 读的是 `a.detail.Session`，导致切换接收者时整个页面标题和状态跟着跳变
- [review.go](../app/desktop/internal/view/review.go#L107) 在 `id == s.Engine` 时退出交接流程，导致无法从总览用**同一个 CLI、同一个模型**并行再开一条关联会话
- 同任务组下若有两条同 CLI 会话，下拉选项按 `Engine · Machine` 拼装，无法区分哪条是哪条

### 2.2 交互与状态设计

参考已确认原型 `linked-conversation.html`：

```text
┌────────────────────────────────────────────────────────────────────┐
│ 启动演示服务                         [● 1 个会话运行中]    │  <- 固定显示主任务头部
│ demo-server · ~/go/src/demo-server · main                          │
├────────────────────────────────────────────────────────────────────┤
│ 任务总览   [发给 Agy · Velero 代码审查 ▾]      [＋ 新建关联会话]     │  <- 「发给」只切底部输入框
├────────────────────────────────────────────────────────────────────┤
│  ── Codex · 启动演示服务 ───────────────────────────────  │
│  ...（各成员按顺序聚合展示，点击侧栏子项可单独打开单聊）             │
│  ── Agy · Velero 代码审查与修复 ──────────────────────────────────  │
│  ...                                                               │
├────────────────────────────────────────────────────────────────────┤
│  向 Agy 提问…                                                      │
│  [CLI · Agy ▾]  gemini-4-neon-high                         [发送]  │
└────────────────────────────────────────────────────────────────────┘
```

关键改动点：

1. **总览状态独立于当前打开的单聊**：
   - `reviewState` 新增 `recipient string`（当前总览输入框的发送目标 key）与 `createForm *linkedCreateForm`
   - 当 `a.reviews.overview.NativeID != ""` 时，`a.header(c)` 改调 `reviewOverviewHeader(c, group)`，固定展示主任务标题、任务组运行态统计和工作区路径/分支
   - 切换「发给…」只更新 `a.reviews.recipient`，切换对应会话的草稿、模型与推理强度，不调用 `a.openSession`，不重置总览滚动位置
2. **「＋ 新建关联会话」弹层**：
   - 位于任务总览工具栏右侧；底部输入框「CLI · …」切到其他 CLI 时也复用同一套创建逻辑
   - 字段：
     - `来源会话`：从总览按钮点开时默认主会话；从底部切 CLI 触发时默认当前接收者
     - `CLI / 模型 / 推理强度 / 目标机器`：默认沿用来源会话，允许选择相同 CLI 和相同模型
     - `目录模式`：同机默认「共用工作区目录」；目标为 Git 仓库时可选「新建独立 Worktree」（可空自动命名或手填分支名）
     - `任务或问题`：提供「带入这轮任务」按钮，一键填入来源会话最近一条用户消息
   - 提交后复用 `origin/main` 已合入的 `shellSession` 占位机制，在总览中立刻显示新成员行并保持主会话继续运行
3. **接收者与侧栏命名区分**：
   - 当同一任务组中同一 `(engine, machine)` 出现多个会话时，「发给…」下拉框显示 `CLI · 标题前缀`（约 16 字截断），单会话仍保持简短的 `CLI · 机器`

### 2.3 后端与协议补充

- `handoff.Request`（[pkg/handoff/record.go](../pkg/handoff/record.go#L40-L52)）新增两个可选字段：
  - `SourceTurnID string`（`json:"source_turn_id,omitempty"`）：记录派生自来源会话的哪一轮
  - `Worktree string`（`json:"worktree,omitempty"`）：要求目标机在独立托管 Worktree 中启动新会话
- [gateway/handoff.go](../gateway/handoff.go) 与 [daemon/handoff.go](../daemon/handoff.go) 本身已不限制同引擎创建，`DispatchID` 已保证同机同 CLI 多次创建不发生摘要冲突
- 同机无网关或网关离线时，允许将关联边写入本地 `store/local` 的 `linked_sessions` 表，桌面 `reviewGroups()` 合并网关任务与本地关联边，网关恢复后再补同步

---

## 3. 模块二：Harness 上下文注入与共享规则修复

### 3.1 现状问题

1. **同任务组会话 ID 未自动注入**：给组内 AGY 发送“看 GPT 最新建议”时，AGY 不知道对应 Codex 会话的 ID，无法定位原文
2. **共享 `AGENTS.md` 同机重复注入**：打开「设置 → 工作空间 → 规则」后，网关会把本机仓库根目录的 `AGENTS.md`（例如 19.5 KB）整份存为共享规则。同机启动 Codex 或 AGY 时，CLI 本身会读取仓库根目录 `AGENTS.md`，oneAgent 又把同一份文本通过 `developerInstructions`（Codex）或 `--add-dir <turnDir>/workspace-rules`（AGY）再注入一次，导致同内容双份占用上下文
3. **规则固化且离线阻断**：
   - 规则只在会话首次创建时读取并固化到 `SessionSettings.WorkspaceRules`（[session/manager.go](../session/run.go#L239-L255)），既有会话续聊不会同步新规则
   - 网关未监听或超时会导致 `Manager.Run` 直接返回错误，阻断本地新建会话

### 3.2 分层注入模型

在 [engine/engine.go](../engine/engine.go#L137-L163) 的 `engine.Request` 中，将静态规则与动态运行上下文拆分：

```go
type Request struct {
    // ...
    SystemPrompt   string   // 调用方显式系统提示词
    WorkspaceRules string   // 静态层：工作空间共享规则 + CLI 补充规则（已去重）
    RuntimeContext string   // 动态层：本轮任务组关联会话引用 + 多目录清单
    AdditionalDirs []string // 多目录工作空间的附加目录（除当前 CWD 外）
}
```

#### 静态层：`WorkspaceRules` 的去重、刷新与离线缓存

1. **同机哈希去重**：
   - 在 `daemon` 组装某轮规则时，分别拿到网关存储的 `Shared` 和 `CLI[engine]` 补充文本
   - 对原生会自动读取目录 `AGENTS.md` 的 CLI（Codex、AGY），检查当前 `CWD` 对应仓库/工作区根目录的本地 `AGENTS.md`：若本地文件存在且规范化空白后的 SHA-256 与 `Shared` 一致，跳过注入 `Shared`，只注入 `CLI[engine]` 补充
   - 对跨机（远端本地无此文件或内容不一致）以及原生不读 `AGENTS.md` 的 CLI（如 Claude Code），完整注入 `Shared + CLI[engine]`
2. **每轮刷新**：
   - 除会话首次创建外，[session/worker.go](../session/worker_run.go#L99) 在每轮 `runTurn` 开始前通过可选回调获取该工作空间的最新规则，不再终身冻结在首次创建时的空值或旧版本
3. **本地缓存与离线降级**：
   - `daemon` 每次成功从网关拉取规则后写入本机 `store/local` 缓存表（按 `workspace_group_id` 与 `revision` 键存）
   - 创建会话或开新一轮时若网关不可达，回退到本机缓存规则（无缓存则按空处理），并写入一条 `TypeNotice` 说明“网关离线，使用本地缓存工作区规则”，绝不阻断本地启动

#### 动态层：`RuntimeContext`（任务组关联会话引用）

远程发送或续聊时，网关通过 `store.Command.task_context` 下发目标会话的任务组上下文。启动关联子会话时，网关通过 `handoff.Delivery.task_context` 下发首轮上下文。上下文含同组会话引用，并在来源会话有可用文本时附带 `source_summary`，摘录最新提问及其后的回复。

daemon 优先采用网关下发的非空上下文。本机操作或旧网关省略字段时，daemon 查询任务组并以可用的本机和远端会话数据组装上下文。任务组或来源摘要不可用时，可以继续执行该轮。`worker.runTurn` 将收到的结构化文本交给 CLI 驱动。

```text
[oneAgent Task Group]
workspace: demo-server (/Users/alexx/go/src/demo-server)
additional_dirs: /Users/alexx/go/src/demo-client
current_session: demo-laptop:agy:demo-001
peers:
- id=demo-laptop:codex:demo-002 cli=codex model=gpt-6.2-sol status=completed last_turn=5 title="启动演示服务"
- id=demo-laptop:claude:demo-003 cli=claude model=opus-4.6 status=in_progress last_turn=2 title="核对回滚边界"
hint: 当用户提到其他 Agent 的分析或建议时，可用 `oneagent session read --chat <id>` 按需读取对应会话原文。
```

各 CLI 驱动的承载通道：

| 驱动 | `WorkspaceRules` + `RuntimeContext` 传入方式 | 续聊刷新确认点 |
| --- | --- | --- |
| Codex (`engine/codex.go`) | 合并写入 `thread/start` 与 `thread/resume` 的 `developerInstructions` | 每轮都会走 `thread/resume`，天然刷新 |
| Claude (`engine/claude.go`) | 合并传给 `--append-system-prompt` | 每轮进程重启，天然刷新 |
| Pi (`engine/pi.go`) | 合并传给 `--append-system-prompt` | 每轮进程重启，天然刷新 |
| Grok (`engine/grok.go`, `grok_acp.go`) | ACP 写 `meta["rules"]`，CLI 传 `--rules=` | 需确认 ACP `session/resume` 是否采纳新 `meta["rules"]` |
| AGY (`engine/agy.go`, `agy_acp.go`) | 写入 `<turnDir>/workspace-rules/AGENTS.md` 并传 `--add-dir` | 实现前用真实 `agy acp` 实测 `session/resume` 是否重读 `--add-dir` 下的 `AGENTS.md`；若仅首轮生效，则续聊轮次的 `RuntimeContext` 改为前置到本轮 `acpPrompt` 文本块 |

说明：运行中通过 `Steer` 插入的消息不会重启 CLI，无法刷新 system prompt。若当前轮运行期间任务组新加入了成员，等下一轮自动带入即可；必要时可在 `Steer` 文本头部附加单行新增成员 ID

---

## 4. 模块三：工作区（Workspace）全链路设计

### 4.1 多目录工作区全链路打通

`f06b7b4` 已完成本机 `workspaces.json` v3（`Path` + `AdditionalDirectories`）、设置页多目录编辑和本机分组，但以下四处尚未打通：

1. **跨机上报（`store.WorkspaceRef.Paths`）**
   - 现状：[daemon/daemon.go](../daemon/daemon.go#L294-L300) 上报本机工作空间给网关时只传单个 `Path`（主目录）。如果本机一个工作空间绑定了 `kubevirt` 和 `virt-proxy` 两个目录，网关和其他设备只知道 `kubevirt`，不知道 `virt-proxy` 也属于它，导致手机/其他机器查看或按路径兜底分组时漏掉辅助目录
   - 改动：[store/store.go](../store/store.go#L286-L291) 的 `WorkspaceRef` 新增 `Paths []string`（`json:"paths,omitempty"`），保留 `Path` 为 `Paths[0]` 保持向后兼容；`daemon.refreshMachine` 上报全部 `w.Directories()`；[daemon/fleet.go](../daemon/fleet.go#L450-L468) 的 `workspacePaths()` 索引 `member.Paths` 里的每一条目录
2. **CLI 运行态透传（`engine.Request.AdditionalDirs`）**
   - 现状：在包含 `kubevirt` + `virt-proxy` 的多目录工作空间里新建对话，oneAgent 只把主目录 `kubevirt` 作为 `CWD` 交给 CLI，模型不知道还有辅助目录，受沙箱约束的 CLI 也没有辅助目录的访问权限
   - 改动：`session.Manager` 在构建 `engine.Request` 时，若会话属于多目录工作空间，把除当前 `CWD` 外的其余根目录填入 `req.AdditionalDirs`：
     - **Claude**：逐项拼 `--add-dir <dir>`
     - **AGY**：逐项拼 `--add-dir <dir>`（与 `workspace-rules` 临时目录并存）
     - **Codex**：interactive / `workspace-write` 模式下将 `AdditionalDirs` 加入 `sandboxPolicy.writableRoots`；同时通过 `RuntimeContext` 的 `additional_dirs` 告知模型
     - **Grok / Pi**：通过 `RuntimeContext` 告知模型全部目录路径
3. **桌面文件栏与 CLI 补齐**
   - [filepanel.go](../app/desktop/internal/view/filepanel.go#L67-L88)：当当前会话所属工作空间包含多个目录时，文件栏顶部展示根目录切换器（在 `s.CWD` 与工作空间其他根目录间切换），不需要切会话就能同时浏览多仓文件
   - [app/cli/workspace.go](../app/cli/workspace.go#L67-L88)：补齐 `oneagent workspace create NAME --cwd DIR [--add-dir DIR]...` 与 `oneagent workspace dirs NAME [--add DIR]... [--rm DIR]...`
4. **解除同工作区关联会话对 Git 仓库的硬限制**
   - `UseWorkspace: true` 的关联会话不再在 [gateway/handoff.go](../gateway/handoff.go#L49-L51) 和 [daemon/handoff.go](../daemon/handoff.go#L147-L149) 强校验 `KindGit`：纯目录工作区和多目录工作区均可直接建立关联会话
   - 跨机同工作区关联时，按来源 `SourceDir` 在来源工作区中的目录序号（或 git remote）匹配目标机工作区中的对应目录，而不是一律落到目标机的第 0 个目录
   - 仅「文件快照补丁交接（`UseWorkspace: false`）」与「新建 Worktree」保留 Git 仓库校验

### 4.2 并行修改代码时的 Worktree 隔离

- **修正目录路径键**：[pkg/workspace/workspace.go](../pkg/workspace/worktree.go#L28) 当前用 `filepath.Join(root, w.Name, name)` 建 worktree；重命名工作空间后，已有 worktree 目录名会与新 `w.Name` 失配。改为按 `filepath.Join(root, shortHash(w.ID), name)` 创建，查找复用时兼容检查旧 `w.Name` 路径
- **全链路透传 `Worktree` 参数**：`source.NewSessionRequest`、`daemon.FleetNewSession`、`handoff.Request`、`store.Command` 补齐 `Worktree string`；桌面「新建对话」和「新建关联会话」在目标目录是 Git 仓库时提供 Worktree 开关
- **安全清理**：提供 `workspace.ListWorktrees` 与 `RemoveWorktree`（先查 `git status --porcelain`，有未提交改动默认拒绝并提示，无脏改动时可随归档或手动清理）

### 4.3 侧栏组织与 Codex 原生 Project 融合（可选收口项）

针对日常使用中侧栏的三个具体痛点：

1. **Codex 原生 Project 一键转为 oneAgent 工作空间**
   - 问题：在 Codex Desktop 里配好的多目录项目（存放在 `~/.codex/state_5.sqlite` 的 `projects` + `project_roots`）会被 oneAgent 读出来显示为原生 Project 分组；但如果在 oneAgent 里建了工作空间（为了跨 CLI 共享规则、让 Claude/AGY/Codex 会话聚在同一组），两边互不认识，侧栏会出现两个重复分组
   - 做法：在 [workspace.go](../pkg/workspace/workspace.go) 的 `Workspace` 新增可选字段 `SourceProject string`（如 `codex:<project_id>`）；在侧栏原生 Project 右键菜单（[view/projects.go](../app/desktop/internal/view/projects.go#L41-L65)）提供「转为 oneAgent 工作空间」，一键带入该 Project 的全部 `project_roots` 创建 Workspace 并记下 `SourceProject`；建树时若某个原生 `ProjectID` 已映射到本机 Workspace，自动合并到该 Workspace 下不再重复显示
2. **工作空间置顶与手动排序**
   - 问题：[tree.go](../app/desktop/internal/tree/tree.go#L566-L570) 目前仅按字母序排工作空间，高频仓库常被排在中间
   - 做法：`Workspace` 新增 `Pinned bool` 与 `Position int`，侧栏按 `Pinned > Position > Name` 排序，工作空间右键支持置顶/取消置顶，设置页支持上下调整顺序
3. **单会话显式移入/移出工作空间**
   - 问题：目前会话归属完全按 `CWD` 路径前缀推断；在 `~/Documents/agent-work` 或临时目录里开的排查会话进不了目标工作空间，仓库里随手问的闲聊也移不出去
   - 做法：在 `store/local` 记录会话级 `workspace_override`（三态：未覆盖 / 显式工作空间 ID / `none` 表示显式移出），解析优先级固定为：`显式覆盖 > Workspace 目录与仓库匹配 > 原生 Project 映射 > 未归属`

---

## 5. 分期落地与验收

| 阶段 | 范围 | 主要文件 | 验收标准 |
| --- | --- | --- | --- |
| **Phase 1：任务总览与新建关联会话** | 总览固定头部与 `overviewRecipient` 解耦；「＋ 新建关联会话」弹层；放开同 CLI/同模型并行创建；放开非 Git 工作区同机关联与本地关联边存储 | `app/desktop/internal/view/{review,review_tree,app,detail}.go`、`pkg/handoff/record.go`、`gateway/handoff.go`、`daemon/handoff.go`、`store/local/` | 切换「发给…」不跳总览标题和内容；主会话运行中可直接起同 CLI/同模型或跨 CLI 关联会话并留在同一任务组；纯目录工作区也可建关联会话 |
| **Phase 2：Harness 上下文注入与规则修复** | `worker.runTurn` 每轮动态生成并注入 `RuntimeContext`；共享规则同机哈希去重、每轮刷新与本地缓存离线降级；实测 `agy acp` 续聊规则生效 | `session/{worker,manager}.go`、`engine/{engine,codex,claude,agy,agy_acp,grok,grok_acp,pi}.go`、`daemon/`、`store/local/` | 给组内 AGY 发送“看 GPT 最新建议”，AGY 通过注入的 Session ID 直接定位并读取 Codex 原文；同机 Codex/AGY 不再双份注入相同 `AGENTS.md`；网关停服不阻断本地新建会话 |
| **Phase 3：工作区多目录与 Worktree 全链路** | `WorkspaceRef.Paths` 上报与远端匹配；`AdditionalDirs` 透传到 Claude/AGY/Codex；文件栏根目录切换；CLI 多目录命令；Worktree 改按 ID 哈希并接入新建会话/关联会话 | `store/store.go`、`daemon/{daemon,fleet}.go`、`pkg/workspace/workspace.go`、`app/cli/workspace.go`、`engine/`、`app/desktop/internal/view/{filepanel,newchat,review}.go` | 远端和手机能按多目录工作空间正确归组；Claude/AGY/Codex 会话可访问附加目录；文件栏可切工作区目录；重命名工作空间不影响已有 Worktree；并行改代码可一键开独立 Worktree |
| **Phase 4：Project 融合与工作区组织** | Codex 原生 Project 一键转为 Workspace；工作空间置顶与排序；单会话显式移入/移出工作空间 | `pkg/workspace/workspace.go`、`session/all.go`、`app/desktop/internal/tree/`、`app/desktop/internal/view/{projects,settings}.go`、`app/mobile/src/lib/tree.ts` | 原生 Project 转工作空间后侧栏不再重复；常用工作空间可置顶；任意会话可手动移入或移出工作空间且刷新不回弹 |
