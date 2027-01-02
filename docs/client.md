# oneAgent 桌面客户端设计

状态：设计稿。日期：2026-11-09。范围是 `docs/design.md` 第一阶段之后提到的「客户端查看和接管」。

目标是用 [mygo](https://github.com/egoist/mygo) 做一个本地桌面客户端，把现有的 session、价格和续聊能力从命令行投影成可浏览、可操作的界面。本文只定设计，不写实现。

## 1. 结论

- 客户端是**独立 Go module**（`app/desktop/`），用 `replace` 引用仓库根模块。核心模块继续停在 Go 1.26，不被 mygo 拖到 Go 1.27。
- 不改核心 `store` 接口。价格只在会话打开后计算并缓存；列表不预计算。
- 默认走 mygo 的**原生 UI**（`github.com/egoist/mygo/ui`），单二进制、无 Node/Bun、无 WebView。mygo 恰好有本项目需要的全部控件：`Tree`/`Outline`、`List`、`Split`、`Segmented`、`SearchField`、`TextInput`、流式 `Markdown`、`DiffViewer`、`CodeEditor`、`Collapsible`、`Toast`。
- 后端不解析 CLI 的文本输出，直接调用现有 Go 包：`session.Manager`（托管 session）、`store/local`（本机采集）、`store/postgres`（多机）、`fleet`（跨机命令）、`pricing`。这样客户端和 CLI 看到的是同一份事实，不新增第二种协议。
- 所有后端服务做成与界面无关的一层（§10）。如果最终改用 WebView + React/Svelte，这一层和下面的 presenter 原样复用，只换渲染层。
- 结构化展示以 **turn → block** 为骨架，对齐 Codex app 的 thread/turn/item 模型：一条用户消息、一段思考、每个工具调用、每条助手回复都是独立块；工具调用按 `call_id` 合并成一张卡片，按 `engine.Kind` 选渲染器。

## 2. 需求与验收

| # | 需求 | 设计回答 | 验收 |
|---|---|---|---|
| 1 | 看 session，按目录层级；也能按 workspace | 左侧导航树，两种模式：目录树 / 工作区树；树的叶子是 session | 切换模式不丢选中；目录树能把 `~/work` 下的会话逐级展开；工作区含 worktree |
| 2 | 按活跃 / 引擎筛选 | 顶部「活跃」开关 + 引擎多选；筛选先于建树，空分支剪掉 | 「活跃」只留 `IsActive()`；引擎筛选与 `session list --engine` 结果一致 |
| 3 | 看到价格 | 打开会话后：详情汇总、turn 头、全局用量页；本次运行内缓存到列表行 | 与 `oneagent cost` / `session show` 的金额一致（同一计价函数） |
| 4 | 继续发起对话 | 底部输入框；托管会话 `Send`，采集会话「接管」后 `Send`，远端走命令队列 | 回执正确显示 `started`/`queued`/`steered`；运行中会话能收到流式回复 |
| 5 | 结构化内容，参考 Codex app | turn 分组 + 类型化 block；工具卡片、diff、命令输出、思考折叠、活动视图 | 默认视图不是一坨对话文本；每个工具调用都能展开输入/输出；失败可见 |

终端渲染交给 mygo Terminal 插件。本机会话在底部面板打开工作目录的 Shell，远端会话复用已有的终端接管协议。

非目标（一期）：

- 新建对话可在输入框左下角选择[交互审批](session-agent-actions.md)，在输入区处理智能体的原生请求。
- 不修改 transcript；只读展示。
- 不做 Windows。`session` 包本身是 `darwin || linux`，客户端一期也只做 macOS/Linux。

## 3. 技术选型

### 3.1 为什么是 mygo 原生 UI

| 维度 | 原生 UI（选定） | WebView + 前端 |
|---|---|---|
| 工具链 | 只要 Go 1.27.3 | 还要 Bun/Node、Vite |
| 启动/内存 | 启动即开，约几十 MB | WebView 进程，内存更高 |
| 列表/树 | `ui.List` 只构建可见行；`ui.Outline` 适合大目录树 | 需要自己接虚拟列表 |
| Markdown 流式 | `ui/markdown.Stream` 专为 LLM 逐字回复设计 | 生态成熟，但要自己处理增量 |
| diff / 代码 | `ui.DiffViewer`、`ui.CodeEditor` 内置 | 需要引入库 |
| 样式自由度 | Go 布局，主题跟随桌面 | HTML/CSS 最自由 |
| 风险 | mygo 仍年轻，复杂交互要自己搭 | 技术栈更重，但迭代快 |

这个应用是开发者工具，原生 UI 的取舍更合适；mygo 文档也把这类应用列为原生 UI 的目标场景。真正需要 HTML 的只有富文档类内容，本需求没有。

**后端与渲染层解耦**：即使以后换 WebView，§10 的服务层不变。不要把业务逻辑写进 view 函数。

### 3.2 模块与工具链

```text
app/desktop/                新 module: github.com/AllenXu93/oneAgent/app/desktop
  go.mod / go.sum           go 1.27.3; require mygo v0.8.x; replace oneAgent => ../..
  mygo.json                 应用名、identifier
  main.go                   mygo.App.WhenReady + 窗口
  README.md                 运行、构建与已知限制
  internal/model/           界面消费的数据类型
  internal/cost/            token 汇总、usage_id 去重、按时间计价
  internal/present/         engine.Event -> Turn/Block/Tool
  internal/tree/            session 行 -> 目录树 / 工作区树
  internal/source/          真实数据：Manager、local store、共享库与命令队列
  internal/view/            mygo 界面、筛选、详情、发送与轮询
```

- 根模块的 `go.mod` 不动。`app/desktop/go.mod` 使用 `replace github.com/AllenXu93/oneAgent => ../..`，所以 `cmd/oneagent` 仍然用 Go 1.26 构建。
- 本机 `GOTOOLCHAIN=go1.26.1` 会拒绝 1.27.3 的依赖；`app/desktop/README.md` 写明 `GOTOOLCHAIN=auto go tool mygo dev`。Go 1.27.3 工具链可以自动下载（已在本机验证）。
- mygo 用 `go tool mygo` 或 `go install` 的方式跑，不引入 npm。
- 应用打包产物在 `app/desktop/build/`，不要提交。

### 3.3 进程模型

```text
┌──────────── app/desktop 进程（mygo） ────────────────┐
│ UI 主线程（view 每帧执行）                           │
│   │ mygo.Bind 方法并发执行                            │
│   ▼                                                  │
│ api.Services                                         │
│   ├─ session.Manager ── 读写 $STATE_DIR/<id>/*        │
│   │                    运行中的 worker 由现有机制拉起  │
│   ├─ store/local ────── $STATE_DIR/oneagent.db        │
│   ├─ store/postgres ─── 可选的共享库（--remote 等价）  │
│   └─ fleet ──────────── 跨机读与命令队列              │
└──────────────────────────────────────────────────────┘
```

- 不 exec `oneagent` CLI，不解析它的表格输出。
- 不把 daemon 塞进客户端：持续采集仍由 `oneagent daemon` 负责。客户端启动时调用一次 `daemon.Local`，若没有 daemon 就做一次采集，保证首屏不是旧数据；窗口打开期间每 2 秒重查本地库并采集一次（采集本身按 1 秒节流），列表和当前会话的变化自动出现。底部「刷新」只是立即触发一次，不是唯一入口。
- 托管会话的 worker 机制完全不变；客户端只是又一个调用 `Manager` 的宿主。

## 4. 统一会话标识与路由

列表里一行可能来自托管、采集、远端，三种读法不同。用不透明 `SessionKey` 隔离，JS 不解析：

```text
m:<managed_id>                         本地托管
c:<engine>:<native_id>                 本机采集
r:<machine>:<engine>:<native_id>       远端采集（ManagedID 非空时也走这里）
```

| 行的来源 | 列表来源 | 读内容 | 续聊 | 实时 |
|---|---|---|---|---|
| 本机托管 | `Manager.ListMerged` 合并后的行（`ManagedID != ""`） | `Manager.Read(Raw:true)` | `Manager.Send` | `Manager.Follow(Deltas:true)` |
| 本机采集 | `store/local` 行 | `fleet.Read(local, Raw:true)` | `Manager.Run{Resume:native, CWD, Engine}` | 轮询本地库 / 选中后 1s |
| 远端 | `store/postgres` 行（`Address`） | `fleet.Read(pg, Raw:true)` | `fleet.Dispatch{Kind:"send"}` 或 `Kind:"run", Resume` | 轮询共享库 / 2–5s |

合并规则不重写：直接使用 `session.ListMerged`，它已经处理了 `(engine, native_id)` 合并、托管行覆盖状态、archived 取 OR、标题优先级（显式 Name 最高，其次是采集到的原生标题，托管 Title 只是发起时的 prompt，不能覆盖原生标题，否则接管会把行改成新消息）。客户端只在它返回的 `store.Session` 上补展示字段。

**状态就是最近一次同步看到的状态**：托管和采集都一样显示，不再加「推断」标记。`completed` 就是已完成，`in_progress` 就是当时仍在运行；不要给用户制造第二套语义。`failed` 只留给会话本身不可用/不可续的情况：CLI 明确拒绝原生 ID（`ErrorKindSessionInvalid`）、worker 启动或写盘出错、以及一轮开始之后引擎报错。消息没能发出去但会话仍可继续的情况记为 `incomplete` 并带原因：`busy`（另一个进程持有原生 writer，例如 Codex 应用）、`timeout`（超过 deadline）、`interrupted`（引擎报告被中断）；这些都不是 session 失败。

## 5. 界面

### 5.1 主窗口

```text
┌──────────────────────────────────────────────────────────────────────────────┐
│  oneAgent   [会话|目录|工作空间]  [机器▾] [全部引擎]               ⌘K  刷新 │
├──────────────────────┬───────────────────────────────────────────────────────┤
│ ▾ ~/gowork/src       │ 登录修复                         claude · opus-5.5  ●   │
│   ▾ oneAgent         │ ~/gowork/src/.../oneAgent        $1.24 · 87K tok · 12m  │
│     ● 修复登录测试 2m│ ─────────────────────────────────────────────────────  │
│     ○ 重构采集器  3h │ ┌ 你 ────────────────────────────────────────────────┐ │
│   ▾ api              │ │ 修复失败的测试，不要改断言                          │ │
│     ○ 修 flaky    1d │ └────────────────────────────────────────────────────┘ │
│ ▸ ~/work             │ 用时 42 秒 ⌄                                          │
│ ▾ oneAgent           │ 已修复。原因是 ……                                     │
│                      │ ▾ 运行了命令、修改了文件                              │
│                      │ ┌──────────────────────────────────────────────────┐ │
│                      │ │ ▢ 已运行  go test ./...                          │ │
│                      │ │ ✎ 已编辑  internal/auth/login.go      +18 −4     │ │
│                      │ │ …（限高 260，内部滚动）                           │ │
│                      │ ├──────────────────────────────────────────────────┤ │
│                      │ │ ⌃ 收起                                           │ │
│                      │ └──────────────────────────────────────────────────┘ │
├──────────────────────┴───────────────────────────────────────────────────────┤
│ ╭──────────────────────────────────────────────────────────────────────╮ │
│ │ 输入消息…  Enter 发送，Shift+Enter 换行                              │ │
│ │ ＋                          ⚡ claude-opus-5.5 · 高 ⌄            (↑) │ │
│ ╰──────────────────────────────────────────────────────────────────────╯ │
└──────────────────────────────────────────────────────────────────────────────┘
```

主窗口由全局导航和当前会话内容区组成。各功能在内容区内决定分栏。详情里的用量/元数据放一个可展开的右侧「详情」抽屉（`Split`），默认收起。

会话工具箱默认悬浮在消息区右上角。展开后点「−」收进标题栏，点重叠窗口图标恢复悬浮。点击面板外只关闭面板，保留入口位置。可在「设置 → 对话 → 会话工具箱」切换，两处共用同一个本机外观偏好。

#### 桌面布局与交互约束

适用于会话内的审阅、文件、终端和产物预览。设计新增或调整的子视图时，约定它占用哪一块空间、管理哪些状态，以及用户如何返回。

1. **全局导航由主窗口管理。** 会话侧栏的显隐、宽度和展开入口属于窗口。进出会话内的子视图时保留用户的选择。用户收放侧栏时，继续保留当前会话和子视图已选的对象。
2. **按内容区的可用空间布局。** 在嵌套分栏里以父容器分到的宽度为准。空间不足时先调整该功能自己的分栏、滚动或展开方式。若某项功能需要临时收起其他区域或进入专注模式，其设计需说明触发条件、恢复入口和退出后的状态。临时布局与用户手动选择分别处理。
3. **保留正在处理的上下文。** 在同一会话内翻页、切文件、刷新或收到流式更新时，保留草稿以及其他区域的选择和阅读位置。需要定位某条回复时，按会话和轮次定位，并提供回到该回复的路径。已知的结果暂不可用时，在当前入口或视图说明原因和可用操作，权限失效按对应功能的访问规则处理。

验收布局变更时，用应用支持的最小窗宽和宽窗分别检查下面的操作。断言界面上能看到和操作对应控件，并核对进出前后的状态值。

| 操作 | 验收 |
| --- | --- |
| 分别从侧栏展开和收起的状态进入、退出子视图 | 侧栏保持预先选择的状态，展开时保留原宽度，收起时展开入口仍可用。 |
| 在子视图中手动收放侧栏、拖动分隔线或调整窗宽 | 内容区重新布局，当前会话和所选对象保留，主要操作仍可到达。 |
| 在子视图中翻页、切换对象或收到异步结果 | 只更新相应内容，其他区域的选择和阅读位置保持。暂时不可用时，用户能识别原因并返回原会话。 |

逐轮 Diff 是一个实例。左侧是全局会话侧栏，右侧内容区安排对话、文件清单和补丁。现有回归覆盖两种窗宽、进出 Diff、收放侧栏及跨页切换文件。 [逐轮审阅设计](session-results.md#桌面和手机的浏览与缓存) · [桌面回归测试](../app/desktop/internal/view/results_test.go)

### 5.2 左侧树

时间轴下方独立排列「会话」「工作空间」「看板」三个标签。Cmd/Ctrl + 1 或 2 切换前两种列表，Cmd/Ctrl + J 打开看板。鼠标移到「工作空间」时显示新建按钮。切换视图保留右侧会话和草稿，两种视图各自记住滚动位置。机器、工作空间、Agent、状态、时间窗口和搜索条件由两种视图共享。

冷启动时，窗口显示本机服务连接、会话列表加载或最近对话读取状态。五个图标表示支持的 Agent，与当前机器的安装和在线状态无关。首次加载显示「正在导入历史会话…」，日常启动显示「正在加载本地会话…」。远端缓存先到时暂存，直到本机完整列表或本地订阅的首个完整快照读取成功。空列表也算成功。等待满 8 秒或列表读取失败后，可重试或继续进入主界面。列表就绪后最多再等 1.2 秒打开最近对话，工作空间等信息在后台加载。助理、设置和通知跳转优先，迟到的结果不能覆盖已经打开的页面。启动后刷新不再显示启动画面。系统开启减少动态效果时，连线和加载条保持静止。

「设置 → 工作空间」可以指定下次启动时显示的视图，默认打开「会话」。侧栏默认开启「显示子 Agent」。关闭后，「会话」和「工作空间」列表、侧栏搜索和计数都会略过子 Agent，保留 BTW 侧聊。仍可从主会话或看板查看子 Agent。开启「显示空工作空间」后，未搜索、未筛选时也能在工作空间视图找到尚无会话的本机工作空间。初次使用可以从空白页直接新建对话或创建工作空间。

工作空间下的一级会话缩进半级，子会话和关联任务成员再缩进一级。点标题旁的子 Agent 数量可展开或收起子会话。

在侧栏的工作空间名称旁点三栏图标，或右键选择「打开看板」，直接查看该工作空间。点最近更新、卡片或「预览首条」可先预览会话。已关联本机目录时，顶部显示本机新对话默认值，并在打开时异步读取默认目录的 Git 分支。分支只代表该目录，不代表其他工作树或远端环境。

从工作空间看板点「对话偏好」，或在「设置 → 工作空间」点对应行的齿轮，可单独指定本机新对话的 Agent、模型和思考强度。选「恢复通用设置」后点「保存偏好」可移除覆盖。设置按本机工作空间 ID 存在 `workspace_defaults` 中，不以路径或名称匹配远端配置。切换项目不会清空草稿。当前会话、分支、从会话同目录新建和远端会话保持原有规则。模型或思考强度已不在本机可选列表时会回到 CLI 默认值，缺少所选 Agent 时需手动更换。

「设置 → 对话」提供正文和输入框字体、文字大小、Markdown 代码大小、正文行高与内容宽度。示例使用本地固定文本。代码字号默认随正文缩放，舒适和宽分别将内容限制在 900 和 1160 个逻辑像素，全宽使用可用空间。专注阅读仍保留独立的行宽。重置仅恢复这组排版设置。

「设置 → 对话 → 发送与阅读 → 推荐下一句」默认关闭。开启后，从当前窗口发送的本机 Codex、Claude Code、agy 和 Grok 主会话在成功回复后，可能在空输入框里显示一条灰色建议。Tab 填入草稿，可继续编辑，按 Enter 才会发送。Esc 忽略，直接打字或切换会话也会清除建议。历史消息、远端会话、子 Agent 和后台任务不会触发推荐。

Codex 由 oneAgent 直接运行时会在原线程上额外采样一次。如果原会话由 Codex Desktop 等其他进程控制，经 oneAgent 发送的消息进入原生队列，回复后会用原模型和服务商在无工具的临时线程生成建议。只发送本轮提问和最终回复各自末尾最多 2400 个字符，不另附文件、图片或工具日志。临时线程不会出现在会话列表中。Claude Code 使用支持该功能的 CLI 自带建议。agy 和 Grok 在 ACP 模式下接收当前 agent 的原生建议，只有 CLI 发出 `prompt_suggestions_update` 时才显示，不调用其他服务或 MLX。原生建议和额外采样都可能增加模型用量。没有合适的建议、CLI 不支持或请求超时，输入框照常可用。未采纳的建议不写入 oneAgent 的聊天记录。

在「发送与阅读」中可分别关闭后续消息默认排队、发送时跳到最新消息、方向键浏览历史输入。关闭默认排队后，发送普通消息时会尝试加入正在运行的轮次，Ctrl+Enter 临时反选。oneAgent 控制的 Codex 和 Claude Code 轮次可以中途接收图片。更改模型或推理强度的消息仍然排队。以上三组偏好分别保存在本机桌面状态的 `workspace_display`、`chat_appearance`、`chat_behavior` 中。

点击左侧栏右上角的按钮收起侧栏，点击窗口左上角的按钮重新展开。

在会话页点侧栏「搜索」或按 Cmd/Ctrl + K 打开「搜索」弹窗。会话在当前筛选范围内按最近活动排序，输入标题、Agent 或目录可进一步缩小范围。每次显示前 30 个匹配项，打开期间列表顺序固定。搜索结果右侧沿用侧栏的运行、未读、待回答等状态标记，并显示时间，悬停可查看完整日期和时间。上下方向键选择，Esc 退出。点击结果或按 Enter 会在新标签页打开会话，并保留原标签和草稿。已有标签页会直接切换过去。当前页面不支持标签页时在主区打开。侧栏「搜索」整行只有一个点击目标，快捷键仅作提示。需要原地缩小列表范围时，在「筛选」菜单选择「筛选当前列表」。

「新建对话」右侧的「远端」菜单用于指定另一台机器和工作区。没有可选的远端目标时隐藏该菜单。

勾选「同时搜索消息内容」后，弹窗会在会话匹配项下方追加提问和回复中的匹配片段。取消勾选会停止读取消息并保留关键词。Cmd/Ctrl + K 打开时默认不勾选，Cmd/Ctrl + Shift + F 打开时自动勾选。正文匹配忽略大小写，默认只查本机。可先在侧栏选定远端机器再搜索该机消息。优先检索各会话的最近消息，点「继续搜索」可分批查看其他会话及更早的历史。命中结果显示片段和发送时间，缺少发送时间时用会话时间。选择消息后，在对应的会话标签页定位到匹配轮次，需要时自动加载更早的历史。缺少轮次 ID 时只打开会话。关闭搜索后不保存搜索历史。

在会话标题栏选择「轨迹」，可以按轮次检查已记录的输入、模型回复和工具调用。顶部色块按事件先后排列，宽度不代表耗时。点击色块可展开对应事件，红色表示失败。展开后能复制内容，有轮次 ID 的事件还可「定位到对话」。时间跨度包含轮次之间的间隔，工具耗时只在能配对调用和结果且两者都有时间戳时显示。

轨迹按需读取最近 512 条事件。「加载更早」向前翻页，搜索和统计只覆盖已加载的记录。查看期间收到新记录，可点「刷新轨迹」重新读取最近一页。切回「对话」保留草稿，发送消息后自动回到对话。各 Agent 提供的事件不同，未记录的系统提示、上下文、用量和已裁剪的输出无法还原。

在本机会话上右键或点「···」，展开「移入工作空间」选择目标。子菜单不列出当前工作空间，没有可选目标时隐藏。「移出工作空间」和「恢复自动归属」仍在一级菜单。

右键另一个会话，选择「在新标签页打开」或「在右侧分屏打开」。也可以按 Cmd/Ctrl + T 或 Cmd/Ctrl + D，在当前筛选范围内选择会话。直接点侧栏里已打开的会话会切到对应标签，点其他会话会替换当前标签。关闭标签会保留会话和草稿。标签和分屏布局只在本次运行中保留。

打开分屏时会收起右侧的文件、Diff 或 `/btw` 面板。分屏时只有左侧主区能发送。右侧可独立滚动查看最近的对话文本，预览不会标记已读。点击右侧对应的标签或「切换到主区」可交换两边，草稿跟随会话。查看完整历史、图片和工具调用时，请先切到主区。拖动中间的分隔线可调节宽度。打开文件、Diff 等侧栏或会话区域不足 740 像素时，右侧预览会暂停，空间恢复后自动继续。点右侧标题旁的关闭按钮可退出分屏，保留标签。

在本机支持分叉的会话里，输入 `/btw` 并回车可在右侧打开独立的文字对话，也可以用 `/btw 问题` 直接提问。第一条消息从主会话末尾分叉，随后在同一分支继续，不加入主会话队列。支持流式输出的引擎会逐步显示回答，完成后以该轮最终回复为准。单独停止侧聊可保留已经显示的文字。收起保留侧聊和草稿，关闭或切换主会话会取消当前侧聊请求，已创建的分支仍保留。分支和主会话共用工作目录，文件改动会互相影响。

「看板」按待处理、运行中、已完成分列。同组会话只占一张主卡片，按上述顺序优先归入最需要关注的一列。每列按整组最近活动排序并独立滚动。待处理包括等待回答的会话和最近 48 小时内需要处理的异常停止。已取消和已归档的会话不进入看板。可单独调整时间范围和工作空间，或在看板内搜索。唯一匹配时按 Enter 可预览。

预览按需读取最近消息，不会标记已读。点刷新图标可重新读取。宽窗口在右侧预览，窄窗口用返回箭头或 Esc 回到原来的卡片列表。点「进入对话」才切换主会话。有关联任务时，可从预览打开「任务总览」。主会话标题下的待回答计数可直接跳到最近等待回答的子会话。

在「设置 → 通用」开启「Agent 灵动岛」，可以在主屏幕顶部查看全部机器的任务状态。带刘海的 Mac 会把状态分列在摄像头两侧，其余屏幕显示在工作区顶部。它是独立的桌面悬浮窗，默认关闭，使用已有的会话列表更新，不受侧栏当前筛选条件影响。收起时只显示待处理、运行中和已完成未读的会话数，展开后按这三个分组显示标题并可滚动。点击会话会切回主窗口，Esc 或失焦收起浮窗。若新对话有未发送的内容，先回到这份草稿。默认允许截屏。「灵动岛截屏保护」会请求系统在截屏和录屏时隐藏窗口，实际效果取决于系统和捕获工具。分享敏感内容前建议直接关闭灵动岛。该开关独立于系统通知，保存在桌面偏好 `agent_island` 中。

「会话」和「看板」按同一机器、同一引擎提供的父子关系分组，子 Agent 和 BTW 分支可逐级展开。筛选后找不到父会话时，子会话单独显示。收起时仍显示所有下级会话的待回答总数。点击计数，在「会话」中展开到最近待回答的子会话并打开，在「看板」中先预览。

工作空间和内部目录、活跃树模式使用同一种节点。

```go
type Node struct {
    ID       string  // 稳定 key，用于记住展开状态
    Label    string
    Path     string
    Kind     string  // machine | dir | workspace | session | ungrouped
    Count    int
    Active   int
    Children []*Node
    Session  *SessionRow
    Open     bool
}
```

**目录模式**：

- 按 `CWD` 的路径段建 trie；单子节点且无 session 的链压成一行（`~/work/api/internal`）。
- 多个机器可见时，顶层是机器；否则直接从用户主目录开始。
- 同一目录下 session 在前（活跃优先，再按 `Updated` 倒序），子目录在后。
- `CWD` 为空 → 「未知目录」。
- 远端路径按字符串处理，不做本地 `filepath.Clean`，避免把远端路径改写成本机风格。

**工作空间模式**：

- 顶层展示有匹配会话的工作空间，独立工作树归到同一个工作空间。
- 同一工作空间的主目录、普通子目录和独立工作树会话按更新时间倒序混排，保留子 Agent 层级。独立工作树用分支图标标识，完整路径在对话详情查看。
- 无工作空间归属的会话在「未归组」下展示，独立工作树不额外展开执行路径。
- 远端行带机器自己的 workspace 名，不重新解析。

**活跃模式**：

- 按筛选里的时间窗口（1 小时 / 3 小时 / 1 天 / 1 周 / 1 个月，默认 1 天）列出窗口内有活动的 session，按 workspace/目录层级建树。
- 窗口语义是「窗口内活跃过」，不是「此刻活跃」，所以该模式忽略「仅活跃」开关；置顶的 session 不受窗口限制。
- handoff 任务分组行只在这个模式和 workspace 模式出现。

**会话（home）**

- 「已置顶」在会话列表顶部，显示数量，可以展开或收起。再次点击当前的「会话」会回到列表顶部。已置顶的会话按最近活动倒序排列，不受活跃时间限制，仍遵守机器、工作空间、Agent、状态和关键词筛选。已置顶的子会话独立显示在「已置顶」，不在父会话下重复展示。
- 其余会话默认不限时间，按整组最近活动倒序排列，依次分为今天、昨天、过去 7 天、过去 30 天。更早的会话在列表底部展开。取消置顶后会话回到原来的分组。工作空间列表和看板仍使用各自的时间范围。
- 第一行展示 Agent、标题和状态。第二行展示位置和时间，悬停时在时间的位置显示操作。独立工作树只显示图标，完整路径在会话详情中查看。
- 未读会话在底部单列。子 Agent 不显示未读标记，不计入未读面板和灵动岛的未读数。「全部标为已读」只处理面板内的会话和逐轮提醒。子 Agent 的待回答提醒和用户发起的 BTW 侧聊未读照常显示。

**筛选**

- 机器选择提供全部机器、本机和各远端机器。机器列表来自 `Source.Machines`，缺少的远端机器从会话行补充。
- 「运行中」「待回答」「失败」的计数遵守机器、工作空间、Agent、时间和搜索条件。计数忽略状态选项，也不计入为展示树结构补入的祖先。点击某一项替换状态筛选，再点同一项清除状态筛选。
- 「筛选」菜单可组合选择工作空间、Agent 和状态，也可限制最近更新时间。归档会话默认隐藏。只看已归档时隐藏快捷状态栏。
- 搜索在当前会话列表中匹配标题、路径、Agent、机器等字段。清空搜索保留其他筛选条件。

**目录行操作**：

- 目录行右侧固定两个图标按钮：「…」打开与右键相同的菜单，「＋」在该目录新建对话。远端机器上的目录只显示「…」，因为它不能在当前机器上启动进程。
- 目录菜单：新对话、设为 / 重命名 / 取消 workspace、复制路径（`mygo.Clipboard.WriteText`）、在 Finder 中显示（macOS `open <path>`，其他平台 `xdg-open <path>`）、归档此目录的 N 个会话。
- 「复制路径」和「在 Finder 中显示」只对真实本地目录出现；`Path` 为空的合成节点不显示。

**新对话窗口**：

- 点「＋」或菜单「新对话」后，右侧不再显示 session，而是新对话表单；表单状态在 `App.newChat`，不写任何 store，session 在第一条消息发送成功时才存在。
- 目录和 workspace 都是 `ui.Combobox`：输入即过滤候选，候选是当前列表里的本机 `CWD` 加上已注册 workspace 的路径 / 名称，也可以直接填一个不在列表里的路径。
- 选择 workspace 会把目录改成它的 `Path`（`Manager.runDir` 里 workspace 优先于 `CWD`）；之后再改目录会释放 workspace，避免运行目录和界面显示不一致。
- agent 列表来自 `Source.Engines`：`engine.All()` 里 `engine.Binary` 能找到的 CLI，并行探测 `clis.Models`，单个 CLI 超时（8 秒）只丢它的模型列表，不影响其他 CLI；模型和推理强度的「默认」分别显示该 CLI 的 `Catalog.Default` 和留空（由 CLI 决定）。
- 第一条消息调用 `Source.NewSession`（`Manager.Run`，`Settings{Model,Effort}` + 首轮 `TurnSpec`）。成功后关闭表单、刷新列表、选中 `m:<id>`、读取事件并开始 watch；失败时关闭 `sending` 并把错误留在表单里，草稿不丢。

**展开状态**存在应用自己的配置目录（mygo 的 preferences），不要写进 session 状态目录。

### 5.3 会话行

```text
● 登录修复                  claude   opus-5.5   2m
│ │                         │         │          └ 相对时间
│ │                         │         └ 实际模型（ModelUsed 优先）
│ │                         └ 引擎
│ └ 标题：Name > 原生对话标题 > 托管 Title（Title 只是发起时的 prompt）
└ 状态点：运行中/待回答/失败/完成，颜色与文字一致
```

- 状态颜色只做辅助，文字/图标也要能区分，照顾色弱。
- 列表不预计算价格。会话打开后，本次运行内该行显示缓存的估价（等宽字体，`~` 前缀）；没打开过的行不显示。缓存重启即失效。
- 桌面端通过本机 daemon 读写 `oneagent.db` 的 `desktop_state` 表。每个会话属性、每条未读提醒和每项设备偏好各占一行，批量修改在同一事务内提交。主题、气泡、通知开关、模型缓存、按机器保存的 Agent 默认值和阅读标记保留在本机。未读提醒按会话和轮次分别确认，独立于会话的已读时间。
- 升级后首次启动会导入用户配置目录的 `oneagent/desktop.json`。导入记录和旧文件摘要一起提交，成功且原文件未发生变化才删除旧文件。重复启动不会恢复已清除的提醒。文件损坏、内容变化或 daemon 版本不兼容时会保留原文件并报告错误。升级时应一并更新并重启本机 daemon。
- 置顶状态通过网关同步。手机和桌面端都将旧版已关注的会话视为置顶。置顶或取消置顶时，客户端同时更新 `pin` 并清除旧 `follow` 标记，两者使用同一时间戳。
- 归档走 CLI 的存储。托管 key 调 `session.Manager.Archive`（同时同步该 session 的本地采集行），本机采集 key 调 `local.Store.SetArchived`，远端 key 发 `store.Command{Kind:"archive", ID 或 Engine+NativeID, Archived}` 给它的 daemon；成功后清掉迁移到本地数据库的旧归档标记。只有 store 都不认识的 key 才退回本地偏好。为此列表同时查询未归档和已归档两组行（本机 `ListMerged` 两次，远端 `fleet.List` 两次），归档行由窗口自己决定是否显示。
- 目录/workspace 行的右键菜单有「归档此目录的 N 个会话」：`archivableKeys` 收集该行子树里的 session（含子目录、跳过已归档），`archiveSessions` 逐个调用与单行菜单相同的 `SetArchived`，再刷新列表。N 与目录行显示的计数来自同一批可见行。
- 未读：CLI 没有已读状态，窗口通过 daemon 在 SQLite 中按会话记录最后看到的 `Updated`，并与网关的 `read_at` 取较新值。比较时留 2 秒 `readSlack`：采集器可能在窗口刚标记已读之后才写入这一轮的最后几条事件，时间戳只差几毫秒，那是同一轮而不是新消息；没有这点余量，这类 session 会永远显示未读。首次启动把现有行全标为已读。之后在一轮结束时判断：只有已结束（`IsActive` 为假）、且 `Updated` 比记录新，才算未读——运行中收到的流式消息不会让圆点先亮。判断用的 `Updated` 优先是采集库里最新事件的时间，不是文件 mtime：CLI 会在对话结束后改写元数据/摘要，mtime 变新不代表有新消息。`correctActivity` 只回看 32 天，更老的行如果仍被判为未读，`correctUnread` 会再查一次该 session 的最新事件，事件没越过 `read_at` 就清掉圆点并把行时间改成事件时间；没有采集事件的行仍以 mtime 为准。打开会话、或 app 发起的那一轮跑完（watch 结束）时标为已读；未读行显示圆点，会话列表底部单列未读面板。未读面板按 `(引擎, 目录, 标题)` 合并同一段对话的多个 session（例如 fork 出来的 Codex rollout 共用标题），显示 `×N` 并打开最新的一条；空标题不合并。
- 每一轮（包括运行中）默认折叠中间步骤。状态行（结束后的「用时 …」、运行中的 spinner +「正在执行…」+ 当前工具）就是折叠标题：展开框紧贴在它下面、助手回复之上，底部左侧固定「收起」。标题、列表内的「收起」和状态行本身都切换同一个 `Turn.Open`，不存在上下两个互相独立的折叠。
- 打开会话时列表滚到最底部（`ScrollToEnd`），不是最后一轮的顶部；向上滚动后 FollowEnd 自动关闭，此时显示「↓ 回到底部」。
- 右侧可固定显示「活跃」标记和未读（如果后续做已读）。

### 5.4 键盘

| 键 | 动作 |
|---|---|
| `⌘K` | 搜索会话和消息 |
| `⌘T` / `⌘D` | 选择会话，在新标签页 / 右侧分屏打开 |
| `Ctrl Tab` / `Ctrl Shift Tab` | 下一个 / 上一个会话标签 |
| `⌘J` | 打开看板 |
| `⌘⇧F` | 搜索消息内容 |
| `↑` `↓` | 树内移动；`←` `→` 收起/展开 |
| `Enter` | 打开会话 |
| `⌘⏎` | 发送消息 |
| `⌘F` | 会话内查找（`ui.FindBar`） |
| `⌘1` / `⌘2` | 会话 / 工作空间 |
| `⌘R` | 刷新列表 |
| `Esc` | 关闭弹层 / 停止生成中的输入焦点 |

## 6. 结构化会话视图

### 6.1 Turn 模型

事件按 `turn_id`（旧数据退回 `turn` 序号）分组；`imported: true`、`turn: 0` 的消息放在第 1 轮之前，显示导入提示。每轮：

```text
用户消息（Markdown）
用时 1 分钟 54 秒 ⌄          ← 运行中：◌ 正在执行… · 当前命令 用时 12 秒 ⌄
助手回复（Markdown，流式）
▸ 运行了命令、已搜索网页      ← 默认折叠
  ┌────────────────────────────────────────────┐
  │ ▢ 已运行  git ls-remote origin …           │
  │ ◎ 已搜索网页  SGLang token budget …        │
  │ …（限高 260，内部滚动）                     │
  ├────────────────────────────────────────────┤
  │ ⌃ 收起                                      │
  └────────────────────────────────────────────┘
错误（始终显示）
```

- 每轮默认只显示用户输入、顶部状态行和 agent 的最后一条助手消息，对齐 Codex app；中间步骤（thinking、工具卡、非最终 assistant 文本、notice）收进一个按动作命名的折叠。折叠状态随详情刷新保留。
- 运行中的轮次使用同一个状态行（spinner、「正在执行…」、当前工具、已用时间），结束后变成「用时 …」；轮次不会因为状态是 running 而变形。
- 展开后的活动列表是紧凑单行（图标 + 动作 + 命令/路径，过长省略），点击一行展开命令、输出、diff 或思考全文；列表限高 260px 内部滚动，左下角固定「收起」按钮，长列表不必滚回标题。顶部状态行的箭头也能切换折叠。
- 状态行悬浮提示里是第 N 轮、模型、推理强度、状态和该轮估价，不再单独占一行。
- `error` 块不受折叠影响，失败必须一眼可见。

- 轮次字段来源：时间取该轮第一个事件；模型/effort 优先 `session.ModelUsed`/`EffortUsed` 或该轮 `usage` 事件；价格由该轮 `usage` 事件汇总；时长用 `started/finished`（托管有 `TurnResult`，采集用最后一条事件时间）。
- 托管会话的 `TurnResult` 只保留最近 200 轮；更早的轮次仍从 transcript 推导，缺的字段留空，不猜。

### 6.2 Block 类型

| 事件 | 渲染 |
|---|---|
| `user` | 用户气泡，Markdown，右上角时间 |
| `assistant` | Markdown；流式中用 `markdown.Stream`，完成后 `View`；复制按钮 |
| `thinking` | 默认折叠为「思考 Ns」，展开后灰色 Markdown；流式可展开查看 |
| `tool_use` + `tool_result` | 按 `call_id` 合并成一张工具卡；结果未到时显示 pending |
| `notice` | 行内 chip（模型切换、上下文压缩、中断、导入上限等） |
| `error` | 轮级红色错误块，带 `error_kind`；`busy` 显示为「未发送」并退回输入框 |
| `usage` | 不单独显示，计入轮头/页脚 |
| 未知 type | 忽略（协议要求），调试视图可见 |

**工具卡片**按 `engine.Kind` 选渲染器，`Tool` 名只做标题：

| Kind | 展示 |
|---|---|
| `shell` | `$ command` 行；退出码/耗时；输出用等宽块，默认 12 行，可展开；失败显示尾部 |
| `edit` | 文件路径、`+N −M`；有 `old_string`/`new_string` 时用 `DiffViewer` 统一 diff；否则显示输入 JSON |
| `write` | 文件路径、新建/覆盖、内容预览（折叠） |
| `read` | 文件路径、行范围；结果折叠 |
| `search` | pattern + path；命中数；结果折叠 |
| `web` | URL/查询；抓取结果摘要 |
| `task` | 子 agent 名称/描述；若有 `Parent` 关联的 session，可跳转 |
| `other`（含 MCP） | 工具名 + 参数 JSON 查看器 + 输出 |

- **配对**：先按 `call_id`；没有 ID 的引擎（agy）按出现顺序配对（与 `session.ProjectWith` 的规则一致）。跨页未配对的调用用 `Transcript.Pending` 传递。
- **裁剪**：存储时已按 `engine.Trim` 裁剪，工具输出最多 4 KiB（失败 8 KiB），`OutputBytes` 是裁剪前大小。UI 显示「已截断，原大小 N KB」，**不提供假的全量按钮**；完整内容只在 CLI 自己的文件里。这是一期明确接受的限制。
- **长输出**：默认折叠，避免一屏全是日志；用户展开后保留滚动位置。
- **连续工具**：一轮的工具调用收进一个折叠，标题按动作命名（如「运行了命令、已搜索网页」），展开是单行活动列表，点一行看详情。这是参考 Codex app 的关键降噪手段，不是隐藏信息。

### 6.3 三种视图

顶部用 `Segmented` 切换：

1. **对话**（默认）：用户/助手/思考/工具卡片，按上面的规则。
2. **活动**：只留工具调用和通知，按轮分组，适合看 agent 做了什么。
3. **原始**：一行一个协议事件的 JSON，只读，便于排障。

`raw` 事件从 `Manager.Read(Raw:true)` / `fleet.Read(Raw:true)` 拿；不要在 Go 侧先 `session.Project`，否则 `tool_use` 和 `tool_result` 被合并，结构化渲染就少了信息。

### 6.4 流式

- 托管本机：`Manager.Follow{ID, After, Deltas:true}`。`assistant_delta`/`thinking_delta` 带 `StreamID`；按 ID 维护缓冲，收到同 ID 的完整事件后替换。订阅结束（ctx 结束或 turn 结束）时丢弃没有完整事件的 delta。
- 采集本机 / 远端：没有 delta。选中会话时每 1–5 秒 `Read(after=cursor)`，新事件追加；如果 `Updated` 没变就跳过。
- 自动滚动只在用户位于底部时发生；用户上滚后显示「跳到最新」按钮。`ui.List` 的 `FollowAnimation` 和 `AtEnd` 正好覆盖这个行为。
- 流式 Markdown 用 `markdown.Stream`；完成后切 `View`，位置不变，避免重排跳动。

## 7. 价格

### 7.1 展示位置

1. **会话详情头部**：打开时计算总价、按模型 token 拆分、unpriced 列表，并在模型名旁显示当前模型的输入/输出单价（`rateLabel`，来自 `pricing.RatesAt`）。
2. **Turn 头**：该轮估价，随详情一起算出；有金额时直接显示在「用时 …」后面，`unpriced` 时显示「未定价」，不用悬浮。
3. **用量页**（侧栏底部入口）：今日/本周/本月，按模型、引擎、机器聚合，复用 `oneagent cost` 的口径。
4. **列表行（可选）**：只显示本次运行内打开过、且缓存仍有效的会话估价；没打开过的行留空。

### 7.2 计算

- 单一计价函数：`pricing.RatesAt(model, ts)` / `pricing.CostAt`，与 CLI 完全一致。
- 上下文容量优先使用引擎上报的窗口值。缺失时按已识别的模型显示参考上限（≈），不依据累计用量猜测占用百分比。Antigravity 部分模型使用同系列的 512K 估值，实际可用容量可能更低。
- DeepSeek 分时计价按请求时间判断，节假日表目前覆盖分时规则生效后至 2027 年底。
- 同一调用的 `usage_id`（Claude 的 `message.id`）在 fork/resume 复制出的文件里只算一次；`store.Usage` 的 SQL 已经这样做了，客户端自己汇总事件时必须做同样的去重，不能直接用 `pricing.Sum`（它不去重）。
- 长上下文：单次调用的 `input+cache_read+cache_write > 272000` 时整次按 `LongContextRates` 计价。
- 没有价格行的模型：tokens 照算，金额显示「—」，并在汇总里列 `unpriced`；不要显示 `$0`。

### 7.3 打开时计算与缓存

价格不进列表查询，也不新增 store 接口。`Open(key)` 本来就要读整段 transcript，顺手算一次：

```text
Open(key)
  → Read(Raw, Tail) 拿事件
  → cost.FromEvents(events)
      按 usage_id 去重（空 ID 不去重）
      每个 usage 事件用 pricing.CostAt(model, ts) 计价
      按 turn_id / turn 分桶，得到 per-turn cost
      按 model 汇总 token 和金额，收集 unpriced
  → 返回 Detail{Cost, Turns[].CostUSD}
  → 写入进程内缓存 map[key]{updatedAt, Cost}
```

- 缓存键是 `(key, Updated)`：session 有更新时重新计算；切换回已打开的会话直接命中。
- 托管但还没被采集到的 session 也走同一条路：`Manager.Read(Raw:true)` 读的是 worker 的 `events.jsonl`。
- 采集/远端走 `fleet.Read(Raw:true)`，读库里的 usage 列。
- 列表刷新时只查缓存，不回算；用户点开某行才触发计算，避免打开应用时扫全部历史。
- 用量页不读 transcript，直接走已有的 `store.UsageQuerier`（本地 SQLite / Postgres），与 `oneagent cost` 同源。

这样核心代码不用改，代价是：没点开过的会话不显示价格。这是明确接受的取舍。

### 7.4 口径声明

界面上始终标注「估价 · 厂商列表价」，与 README 一致。不含订阅窗口、优先级档、厂商侧折扣；不要把它包装成账单。

## 8. 继续对话

### 8.1 三种情况

```text
选中会话
  ├─ 本机托管（ManagedID 非空）
  │    Manager.Send{ID, Turn:{Prompt, Images?}, Change?}
  │    → started / queued / steered / done
  ├─ 本机采集
  │    Manager.Run{Engine, CWD, Resume:native, Force?, Turn:{Prompt}}
  │    → 新托管 session，native_id 与原会话相同，列表随后合并成一行
  └─ 远端采集
       fleet.Dispatch(machine, Command{Kind:"send", ID:managed}) 或
       fleet.Dispatch(machine, Command{Kind:"run", Engine, CWD, Resume, Prompt})
```

- 采集会话若 `IsActive()`（推断正在运行），先弹确认：「它可能仍在另一个进程里运行，继续会共享同一份原生会话」。默认取消；强制继续时带 `Force`，并说明风险。
- 托管会话的原生对话也可能被 Codex 应用或原 CLI 继续写。`managedEvents` 对已结算（completed / failed / incomplete / cancelled）的会话会读取原生采集，把托管 transcript 尚未包含的事件（按 `type+text`、`CallID`、`UsageID` 匹配去重）追加进来并按时间排序，所以原生侧的新消息、工具调用和回复会继续显示。失败 turn 的 user 事件不参与去重：同样的 prompt 在原应用里重发是一次新的用户操作。正在运行时不重读原生文件，复用上次读到的缓存，避免每 500ms 扫整个原生 transcript。列表状态同理：托管行是 failed、或 incomplete 且原因是 busy（发送被拒绝，一轮从未开始），但采集事件里有晚于托管 `updated_at` 的事件时，`followNativeAfterFailure` 用 `CollectedStatus` 覆盖显示状态（通常是 completed）——托管失败只说明 oneAgent 那次发送失败，原生对话继续后不该一直显示失败。没有采集事件、事件都早于失败时间、以及 timeout/等待回答等未完成原因的行保持原状态。
- Codex 会话可写时直接发送。`thread/resume` 明确返回写入冲突时，oneAgent 用 `thread/queue/add` 将文字和图片提交给原会话，由持有写入权的 Codex 执行。桌面在等待时显示「Codex 排队中…」，随后以原会话中的消息 ID 确认开始和结束，运行中同步原生历史已保存的中间步骤。发送和采集两端保存同一个客户端消息 ID，由会话视图按 ID 合并队列提问。排队时可以取消，已由原会话开始的轮次需要在 Codex 中停止。原会话执行时沿用它的模型、权限和上下文，审批也在原会话处理。
- 若 Codex 版本不支持投递接口，或本轮要求 OneAgent 控制执行（例如禁用工具、指定系统提示词或由 finalizer 接手），沿用写入冲突后最多等待 60 秒的方式。期间释放写入权就发送，超时标为未发送（`busy`）。遇到无法确认的队列回执时，oneAgent 按消息 ID 读回确认，避免自动重复发送。
- 远端 `run` 要求 `cwd` 或 `workspace`；从行里取 `CWD`，为空则禁用续聊并提示。
- 远端只接受结构化命令（`store.Command`），不能指定二进制或任意参数；客户端不绕过这条。

### 8.2 输入框

```text
╭─────────────────────────────────────────────────────────────────────╮
│ 已排队 …                                      ✎   🗑   [steer]       │
│ 输入消息…  Enter 发送，Shift+Enter 换行，↑/↓ 历史                    │
│ ＋  原生权限 ⌄  交接 ⌄  ⚡ claude-opus-5.5 ⌄  推理强度 · 高 ⌄  (■ / ↑) │
╰─────────────────────────────────────────────────────────────────────╯
```

- 直接输入 Markdown。行首输入 `* `、`- ` 或 `+ ` 显示列表圆点。Shift+Enter 续写列表、任务框和引用，空项再按一次退出。Tab 和 Shift+Tab 调整列表缩进。macOS 支持 ⌘B 和 ⌘I。发送和复制保留原始 Markdown。
- 输入框左下角依次为「＋」、当前权限和「交接」。点击「＋」选择图片和文件，拖入或粘贴也可添加。空闲时点击权限切换策略，执行机本地的 Full access 需要再次确认。交接菜单包含交接任务、续聊关联对话和发到其他工作区。
- 一个圆角框包住文字和操作行：输入框本身无边框/背景，边框属于外框。左下角「＋」选附件；右下角是模型菜单（闪电图标 + 当前模型 + 箭头）、推理强度菜单和圆形发送按钮。发送按钮只在一个请求在途或内容为空时禁用，输入框始终可打字。
- 模型和推理强度是两个独立菜单。强度菜单只列当前引擎 `Capabilities().Efforts` 支持的档位（Codex: low/medium/high/xhigh；Claude: low..max；Pi: 含 off），显示中文（低/中/高/极高等），协议里仍发送 `low`/`high` 等原值。
- 输入框为空且一轮正在运行时，发送按钮变成方形停止按钮。停止调用 `Manager.Cancel(ctx, id, turnID)`（远端为 `Command{Kind:"cancel", ID, TurnID}`），只结束当前 turn：`Session.Queue` 保留，队列里的消息继续发送，需要时 worker 会被重新拉起；会话本身不关闭，下一次发送照常走原生会话或 `Run{Resume, Force:true}`。`turnID` 取自 transcript 最后一轮的 ID，还没读到 ID 时提示稍后再试，不猜。停止不把排队消息取回输入框——它们已经交给引擎，会接着跑；需要修改就点那一行的铅笔。
- 默认情况下，Ctrl+Enter 发送后会立即尝试将刚排队的消息加入本轮。打开优先加入本轮后，Ctrl+Enter 改为排队。当前轮已结束或驱动拒绝时，消息保留原有顺序。
- ↑/↓ 翻阅本 session 的历史输入：`promptList` 先取 `a.details[key]` 各轮的 user prompt（`userPrompt` 已剥掉图片元数据），所以 CLI 里发的、之前启动 app 时发的都在；再接上本窗口刚发出、transcript 还没轮询到的 `history` 条目（按文本去重）。↑ 从最新一条往回走，走过头停在最旧一条；↓ 往回走，越过最新一条时恢复开始翻阅前输入框里的草稿。transcript 是持久化的，所以重开 app 后历史仍在。
- 输入框有两种状态：未编辑（`promptHistory.editing == false`，刚打开且为空，或发送后清空）和编辑（输入过文字、粘贴过内容，或光标移动过）。只有未编辑时 ↑ 才开始翻阅（`canBrowseHistory` 还要求草稿为空且没有附件）；编辑模式下 ↑/↓ 只移动光标，任何位置都不会替换草稿。
- 进入编辑模式不需要按键回调：每帧的 `settleHistory` 比较绑定草稿与上次记录的 `shown`（打字/粘贴），以及 `TextArea.TextSelection()` 的 `to` 与上次记录的 `caret`（鼠标点击、方向键）；任一变化都置 `editing = true`。`rememberPrompt`（发送清空输入框）和打开无草稿的 session 会调用 `resetComposer` 回到未编辑；打开带草稿的 session 调用 `markEditing`。
- 收到 ↑ 后 `promptHistory.at >= 0`，进入翻阅状态：此后的 ↑/↓ 始终切换历史，多行消息也不会把方向键让回给光标。←/→/Home/End/PageUp/PageDown 会调用 `endHistory`（同时置编辑模式）并照常移动光标；直接打字由 `settleHistory` 退出翻阅。↓ 越过最新一条恢复 `saved` 草稿；恢复的是空草稿时重新算未编辑。
- 排队消息（`Send` 返回 `queued`）在输入框上方各占一行，一轮后面可以排多条，行尾是铅笔（`RemoveQueued` 后把文字和附件放回输入框/该 session 的草稿）、垃圾桶（只 `RemoveQueued`）和「steer」按钮（`Steer` 并移除该行）。每行只操作自己的 `TurnID`；消息开始运行时，transcript 里出现同 `TurnID` 的 user 事件，该行自动消失。`RemoveQueued` 只移除仍在 `Session.Queue` 里的消息；已经开始运行的会返回错误。
- 「加入本轮」取决于运行中的轮次、驱动能力和消息设置。原 Codex 窗口持有写入权时，只有原窗口能插话。本机纯文本消息可点「取回并复制」，确认移出队列后会保留草稿、复制文字并打开 Codex 原对话，粘贴发送即可。消息已开始执行时不会复制或跳转。切换模型、推理强度或速度的消息需要单独执行。

- 模型/effort 目录：本机用 `clis.Models(ctx, {Name})`（`cli models` 同源）；远端用 `store.MachineInfo.Models`。没有目录时退回 `engine.Catalog` 的 builtin 值。
- 发送时带 `Change` 只在用户显式改过时；提示「下一轮起生效」。运行中带 `Change` 的消息会排队而不是 steer（`Send` 的既有语义），界面上它的 steer 按钮置灰。
- 按钮状态：`in_progress` 时显示「发送会加入当前轮 / 排队」的提示；收到 `queued` 显示排队 chip；`steered` 直接把消息插入当前轮。
- 发送失败按 `session` 的错误种类显示，不自动重试（协议要求不重试 `invalid_request_error`）。
- 不做本地重复消息乐观插入的「假成功」：先插入 pending，收到回执后替换；回执失败则移除并保留草稿。
- 对话中的本机文件链接和附件支持右键「打开文件」「复制路径」「在 Finder 中显示」。复制和定位使用解析后的文件路径，不带跳转行号。macOS 应用包、PDF、常用办公文档、音视频和网页由系统打开。源码和 Markdown 在文件栏查看，图片保留原有预览。远端文件链接可以复制路径，不会调用本机应用打开同名文件。
- 附件：`＋ 附件` 用 `mygo.Dialog.Open` 多选；拖进窗口走 `Window.OnFileDrop`，拖进输入区走 composer 的 `DroppedFiles()`；粘贴走 `TextArea.OnPaste`（`Clipboard.ReadFiles` 取文件，`Clipboard.ReadFormat(transfer.PNG)` 把截图写成临时 PNG）。图片扩展名进 `TurnSpec.Images`；其他文件把绝对路径作为「附件文件」列表写进 prompt，任何引擎都能读。发送失败时附件和草稿一起恢复。发送请求在途时输入框仍可继续打字。
- 图片回显：CLI 会把图片输入记成正文加一段 `Local image files, to read with the Read tool:` 和 `- /abs/path` 列表。渲染用户消息时 `splitImageFiles` 剥掉这段元数据，用 `ui.DecodeImage` 解码后在气泡里显示缩略图（按 200×140 等比缩放，缓存于 `App.images`）；文件已不存在或解码失败时显示文件名 chip。复制该消息只复制用户实际输入的文字；空正文的纯图片消息只显示图片。
- 消息操作：消息下方固定显示时间、评论、复制和可用的「分支到新聊天」图标。点击分支先打开输入框，发送后才创建独立会话，保留原来的目录、引擎、模型和思考强度，原会话不变。Codex 0.170.0 起使用原生 `thread/fork` 的 `lastTurnId`，只在已完成轮次的最终回复提供入口，复制该轮及之前的完整上下文，不带入后续轮次；过程消息、运行中的回复和无法确认原生轮次的旧记录不提供入口。历史记录打开详情时按源文件位置补齐轮次标识，无需全量重导。Antigravity 的「复制到新 Antigravity 聊天」会把截至所选回复的消息、已记录的思考、工具调用和结果带入独立会话，同时把已保存的图片作为图片输入交给 Antigravity。Agy 从会话末尾执行 `/fork` 或 `/btw` 时使用 ACP 的 `session/fork`。在指定消息处分支仍使用历史复制，选择提问时复制到前一条回复，选择回复时复制到该回复。没有可复制的回复时（例如会话只有一条提问）不提供入口。过去的工具调用仅作为历史记录。原记录已截断的输出保留截断标记。旧记录缺失的图片会显示占位，普通文件链接保留原引用。Claude 保留按原生消息分叉；Pi 和 Grok 从会话末尾分叉，并在输入框说明会保留整段对话。桌面提交稳定消息 ID 和分支位置（消息之前、之后或会话末尾）。远端由网关通过 `POST /v1/sessions/fork` 投递版本 10 的 `fork` 命令，在源机器校验位置并启动新会话。旧客户端的 `run + fork_at` 请求仍由兼容入口处理。
- 运行提示：轮次顶部状态行显示 spinner、「正在执行…」、当前工具和已用时间；结束后同一行变成「用时 …」。展开的步骤列表在左下角固定「收起」。

### 8.3 新会话

`New` 弹层：

1. 位置：工作区（下拉）或目录（`Dialog.OpenDirectory`，最近目录）。
2. 引擎：只列本机已安装的（`store.MachineInfo.CLIs`），显示版本。
3. 模型 / effort：来自目录。
4. 名称（可选）。
5. 第一段任务（必填）。
6. 在输入框左下角选择默认权限或交互审批。未开启时，智能体可能直接执行命令或改文件。

提交后 `Manager.Run`（远端 `Command{Kind:"run"}`），立即创建并打开新会话；第一轮在后台跑，详情页流式显示。

## 9. 刷新与状态

| 数据 | 触发 | 频率 / 机制 |
|---|---|---|
| 列表 | 启动、`⌘R`、窗口打开期间的定时读取 | 本机 2s；共享库随同一次读取（10s 超时） |
| 选中会话的 transcript | 打开、窗口打开期间的定时读取、发送后跟进 | 2s 轮询；发送后 500ms，直到轮次结束 |
| 会话元数据（状态/队列） | 列表读取时 | `Manager.ListMerged` / `store.GetSession` |
| 全局用量 | 进入用量页 | 按需查询 |
| CLI/模型目录 | 启动、设置页 | 10 分钟缓存，可手动刷新 |

- 没有 daemon 时，2 秒读取顺带触发一次 `daemon.Local` 采集（源层按 1 秒节流），所以其他终端新写入的对话也会出现，不需要手点刷新。
- 列表变化按内容签名判断，transcript 变化按事件签名判断；没变就不重绘，也不打断展开状态和选中项。
- 列表刷新不能重置展开状态、滚动位置和选中项；详情刷新时按位置保留 turn/block 的展开状态。
- 所有后台结果通过 `Window.Update`/`RunOnMain` 回主线程，再 `Invalidate`；不要从 goroutine 直接碰 UI 状态。

## 10. 绑定 API 草案

`mygo.Bind(&Sessions{...})` 生成 TypeScript 客户端；原生 UI 直接调用，不生成。方法都要并发安全，所有调用可能来自多个 goroutine。

```go
type Sessions struct{ /* manager, local, remote, cfg, cache */ }

// List returns the session tree for one mode and the current filters.
func (s *Sessions) List(ctx context.Context, q ListQuery) (Tree, error)

// Open returns a session's detail: row, turns and cost.
func (s *Sessions) Open(ctx context.Context, key string) (Detail, error)

// Watch streams events for a managed session until ctx ends or the turn ends.
// Collected and remote sessions poll internally and emit the same items.
func (s *Sessions) Watch(ctx context.Context, key string, after int64, ch *mygo.Channel[WatchItem]) error

// Send continues a session. For a collected session it adopts the native session
// first and returns the managed ID the UI should switch to.
func (s *Sessions) Send(ctx context.Context, req SendRequest) (SendResult, error)

// New starts a session and returns the first turn.
func (s *Sessions) New(ctx context.Context, req NewRequest) (SessionRow, error)

// Set/Archive/Stop/Compact mirror the CLI commands.
func (s *Sessions) Set(ctx context.Context, req SetRequest) (SessionRow, error)
func (s *Sessions) Archive(ctx context.Context, key string, archived bool) (SessionRow, error)
func (s *Sessions) Stop(ctx context.Context, key string) (SessionRow, error)

// Usage reports token totals and cost by period, model, engine and machine.
func (s *Sessions) Usage(ctx context.Context, q UsageQuery) (UsageReport, error)

// Catalog lists engines, models, efforts and machines for the composer.
func (s *Sessions) Catalog(ctx context.Context) (Catalog, error)

// Workspaces lists the named workspaces on this machine.
func (s *Sessions) Workspaces(ctx context.Context) ([]Workspace, error)
```

关键类型：

```go
type TreeMode string // "directory" | "workspace"

type ListQuery struct {
    Mode            TreeMode
    Active          bool
    Engines         []string
    Statuses        []string
    Machine         string
    IncludeArchived bool
    Search          string
    Limit           int
}

type SessionRow struct {
    Key              string `json:"key"`
    ManagedID        string `json:"managed_id,omitempty"`
    Address          string `json:"address,omitempty"`
    Engine           string `json:"engine"`
    Title            string `json:"title"`
    CWD              string `json:"cwd"`
    Workspace        string `json:"workspace,omitempty"`
    Machine          string `json:"machine,omitempty"`
    Status           string `json:"status"`
    StatusInferred   bool   `json:"status_inferred,omitempty"`
    IncompleteReason string `json:"incomplete_reason,omitempty"`
    Model            string `json:"model,omitempty"`
    Effort           string `json:"effort,omitempty"`
    Updated          time.Time `json:"updated_at"`
    Active           bool   `json:"active"`
    Archived         bool   `json:"archived,omitempty"`
    CostUSD          float64 `json:"cost_usd"`
    Unpriced         bool   `json:"unpriced,omitempty"`
}

type Detail struct {
    Row        SessionRow `json:"row"`
    Turns      []Turn     `json:"turns"`
    NextCursor int64      `json:"next_cursor"`
    Cost       CostSummary `json:"cost"`
}

type Turn struct {
    ID       string `json:"id,omitempty"`
    Index    int    `json:"index"`
    Status   string `json:"status"`
    Model    string `json:"model,omitempty"`
    Effort   string `json:"effort,omitempty"`
    Started  time.Time `json:"started_at,omitzero"`
    Finished time.Time `json:"finished_at,omitzero"`
    CostUSD  float64 `json:"cost_usd"`
    Blocks   []Block `json:"blocks"`
}

type Block struct {
    Kind      string    `json:"kind"` // user | assistant | thinking | tool | notice | error
    Time      time.Time `json:"ts"`
    Text      string    `json:"text,omitempty"`
    Streaming bool      `json:"streaming,omitempty"`
    Tool      *Tool     `json:"tool,omitempty"`
    Error     string    `json:"error,omitempty"`
}

type Tool struct {
    CallID      string `json:"call_id"`
    Name        string `json:"name"`
    Kind        string `json:"kind"` // shell | read | write | edit | search | web | task | other
    Summary     string `json:"summary"`
    Status      string `json:"status"` // pending | ok | failed
    Input       string `json:"input,omitempty"`       // 原始 JSON 文本，前端按需解析
    Command     string `json:"command,omitempty"`     // kind=shell
    Path        string `json:"path,omitempty"`        // file tools
    Diff        string `json:"diff,omitempty"`        // 能推导时
    Output      string `json:"output,omitempty"`
    OutputBytes int    `json:"output_bytes,omitempty"`
    IsError     bool   `json:"is_error,omitempty"`
}

type WatchItem struct {
    Kind   string `json:"kind"` // event | delta | status | turn_end
    Event  *Block `json:"event,omitempty"`
    StreamID string `json:"stream_id,omitempty"`
    Cursor int64  `json:"cursor,omitempty"`
    Status string `json:"status,omitempty"`
    Err    string `json:"err,omitempty"`
}

type SendResult struct {
    Key       string `json:"key"`        // 可能变成新的 managed key
    ManagedID string `json:"managed_id,omitempty"`
    TurnID    string `json:"turn_id,omitempty"`
    Mode      string `json:"mode"`       // started | queued | steered | done
}
```

- `time.Time` 跨绑定是 RFC 3339 字符串；`int64` 只要不超过 2^53 就安全，token/字节数都在范围内。
- `Input` 用字符串传原始 JSON，避免绑定层把任意 `any` 变成 `unknown` 后再序列化一次。
- `Watch` 的 channel 是 mygo 的 `*mygo.Channel[T]`；ctx 结束时必须关闭并停止 goroutine。

## 11. 安全与隐私

- 不显示 `Env`/`EnvNames` 的值。`session` 的 JSON 投影已经去掉它们（`withoutEnv`），客户端也不自己读 `metadata.json`。
- 数据库里有完整会话内容，可能含代码和密钥。客户端只读本机状态目录和配置里的库；不把内容发到任何外部服务。
- 远端命令只能由 `store.Command` 表达；客户端不提供任意命令执行入口。
- 交互会话遵循原生权限规则。审批只对卡片所示的请求或轮次生效。
- 打开外部链接走 `mygo.Shell.OpenExternal`，不要在内嵌页面里导航。

## 12. 边界与失败

| 情况 | 行为 |
|---|---|
| CLI 未安装 | 新会话里该引擎禁用并显示安装命令；已有会话仍可读 |
| 远端库连不上 | 顶部显示「离线」，本机功能照常；远端操作禁用 |
| 机器离线 | 远端行标记「离线」；`fleet.Dispatch` 的 `ErrOffline` 转成提示 |
| session 文件被删 | 行从列表消失；已打开详情显示「会话不存在」，不清空导航 |
| 工具输出被裁剪 | 显示截断标记和原始大小；不伪造全文 |
| 未知事件类型 / 工具名 | 忽略或通用 JSON 卡片；不报错 |
| 超大 transcript | 首屏只渲染最近 N 轮，向上滚动时分批构建；`Read(Tail:)` 取尾部，再按 cursor 向前补 |
| 采集中断 | 状态是推断，显示「可能已中断」；不自动改写成 failed |
| 发送时 session 已结束 | `Send` 返回 `session_busy` / `invalid`，保留草稿并显示错误 |
| worker 被杀 | 现有接管机制负责；UI 只看到状态短暂停顿，不重发消息 |

## 13. 分期

| 阶段 | 内容 | 验收 |
|---|---|---|
| 0 | mygo 原生 UI 冒烟：`Tree`、`List`、`markdown.Stream`、`DiffViewer`、`TextInput`、`Split` 在 macOS 上跑通；确认 Go 1.27.3 工具链 | `go tool mygo dev` 能启动；五个控件各有最小示例 |
| 1 | 只读：统一列表/树、筛选、会话结构化详情、turn 价格、本机托管 + 本机采集 | 与 `session list` / `session read --raw` 内容一致；树模式和筛选组合正确 |
| 2 | 续聊：发送、接管采集会话、新会话、流式、回执、模型/effort | 本机托管与采集会话都能续；`started/queued/steered` 正确显示 |
| 3 | 价格与多机：打开时计价与缓存、全局用量页、远端列表/详情/续聊、离线处理 | 与 `oneagent cost --remote` 汇总一致；跨机发送可用 |
| 4 | 打磨：搜索、归档/停止/重命名、快捷键、菜单/托盘、深链、通知、图片 | 日常使用不需要回 CLI |

一期只读版本就足够验证「结构化展示」这个核心；续聊放在二期，避免一开始同时改 UI 和执行路径。

阶段 0 已落地：`app/desktop` 的会话/目录/工作区视图、活跃与引擎筛选、结构化
turn（默认折叠中间步骤）、工具卡与 diff、打开后计价、续聊链路都已跑通。随后接入了
真实数据：`internal/source` 用 `Manager.ListMerged` 读本机托管与采集 session，用
`fleet.Read` 读本机库或共享库，续聊分别走 `Manager.Send`、`Manager.Run{Resume}`
和 `fleet.Dispatch`。采集事件的 turn 信息由 `present` 在用户消息处推断。窗口打开
期间每 2s 自动读取列表和当前 transcript，发送后 500ms 跟进；`Follow(Deltas:)`、
新建 session、归档/停止、用量页和图片仍在后续阶段。

## 14. 测试

- 纯函数单测：`internal/tree`（目录/工作区、压缩链、空分支、跨机）、`internal/present`（配对、pending、截断、未知类型）、`internal/cost`（usage_id 去重、长上下文、峰谷价、unpriced）。
- mygo view test（`ui.Render` 离屏渲染）：空列表、树展开、turn 折叠、工具卡失败态、发送中/排队态。
- 集成：用 `internal/fakecli` 和 `scripts/fakemodel` 跑一个不消耗额度的会话，验证启动、流式、续聊。
- 与 CLI 对账：同一 session 的 `session read --raw` 和客户端结构化视图的事件数、工具配对数、价格一致。
- 手工清单：无 daemon 时的首屏采集、daemon 运行时的实时性、远端离线、窗口失焦恢复。

## 15. 待定

1. **原生 UI 还是 WebView**：本文默认原生。如果实现阶段发现 `DiffViewer`/`Markdown` 的交互不够（例如代码块复制、跨块选择），再切 WebView；§10 的服务层不变。
2. **采集会话的实时性**：选中的采集会话轮询本地库即可（daemon 5 秒采集一次）；是否要做文件级 watch 提前到 1 秒内。
3. **子 agent**：Claude 的 `subagents/` 目前不采集。客户端是否要把 `task` 工具调用与父会话关联展示，还是等采集支持。
4. **Windows**：`session` 包目前不支持，客户端一期跟随。

## 16. 参考

- Codex app / app-server：thread → turn → typed item（`agentMessage`、`reasoning`、`commandExecution`、`fileChange`、`mcpToolCall`），以及 diff 审阅界面。本设计的事件模型与它几乎一一对应。
- AgentsView：按 project/agent 过滤、消息查看器（工具调用与 thinking）、成本报表、虚拟渲染。本项目的 `store.Usage` 与它的按时间计价思路一致。
- herdr：侧栏聚合状态、chat/terminal/diff 多视图、agent 状态词表。可借鉴它的状态聚合和「块级折叠」。
- mygo 文档：`docs/ui/README.md`（控件总览）、`docs/bindings.md`（服务、Channel、事件）、`docs/ui/markdown.md`（流式回复）、`docs/ui/diff-viewer.md`、`docs/ui/tree.md`、`docs/ui/outline.md`。
- 仓库内：`docs/design.md`（session/worker/采集模型）、`docs/protocol.md`（事件与状态词表）、`docs/sdk.md`（嵌入方式）、`app/cli/session.go`（现有 JSON 投影）。
