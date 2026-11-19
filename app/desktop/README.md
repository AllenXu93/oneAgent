# oneAgent desktop

oneAgent 的本地桌面客户端，用 [mygo](https://github.com/egoist/mygo) 原生 UI
构建：单二进制、不依赖 Node/Bun、不需要 WebView。设计与取舍见
[`docs/client.md`](../../docs/client.md)。

读取的是真实数据：本机的托管 session、本机 collector 采集的 session，以及其他
机器的 session。窗口只和本机 daemon 的 unix socket 交互，不直接打开 SQLite 或
Postgres：daemon 用本机 SQLite 回答本地 session，需要访问其他机器时再由 daemon
通过网关（`[remote] url`，和手机同一条 API）取回。CLI 和 app 因此共用同一层数据
入口，`[database]` 不需要暴露给客户端。

## 运行

mygo v0.8 要求 Go 1.27.3，而仓库根模块停在 Go 1.26。本目录是独立 module，
用 `replace` 引用根模块，运行和构建时让 Go 自动取版本：

```sh
cd app/desktop
GOTOOLCHAIN=auto go tool mygo dev     # 开发模式，改代码自动重启
GOTOOLCHAIN=auto go run .             # 直接跑
GOTOOLCHAIN=auto go tool mygo build   # 打包到 build/
GOTOOLCHAIN=auto go test ./...
```

如果本机已安装 Go 1.27.3，可以省略 `GOTOOLCHAIN=auto`。

启动时连接默认状态目录（`~/.local/state/oneagent`）下 daemon 的 unix socket；daemon
负责读取本机 SQLite 和状态目录。配置里的 `[remote] url/token/ca` 存在时，daemon
通过网关读取远端 session（与手机相同的 control token，不需要数据库凭据），远端机器的
CLI 和模型从 `/v1/machines/{machine}` 读取，远端新对话通过命令队列派发。远端列表在
后台刷新并缓存，网关慢或连不上时不会拖住本机列表；连不上只影响远端行。

## 界面

- **侧栏**：三种模式——活跃对话、目录、工作空间。活跃对话是默认视图，
  展示最近 1 天内活跃过的 session（窗口可切 1 小时 / 3 小时 / 1 天 / 1 周 /
  1 个月）。属于已注册工作空间的 session 按工作空间分组，其余按目录分组。
  工作空间模式展示所有已注册工作空间，包括还没有 session 的；「仅活跃」只过滤
  session，不会藏掉工作空间；不属于任何工作空间的 session 不在这个模式里出现。
  支持搜索标题、目录、工作空间；目录/工作空间模式有“仅活跃”开关，
  所有模式都可按引擎筛选。目录行带文件夹图标、展开/收起箭头，字号比 session 行大；
  已注册为工作空间的目录显示工作空间图标和名称，而不是目录名。目录行右侧有「…」和
  「＋」两个按钮：「…」打开与右键相同的菜单，「＋」在该目录新建对话；
  远端机器上的目录同样有「＋」，会在那台机器上新建对话。
  子 Agent 按原生父会话 ID 挂在父会话下，默认折叠，跨目录或工作空间也归父会话；
  展开后可独立阅读子 Agent，普通 fork 仍是独立会话。目录数字仍含全部子会话，父行另列子 Agent 数。
  具有原生项目 ID 的会话优先按原生项目归组，同一项目的不同 worktree 不再按执行目录拆散；
  项目名称不受 oneAgent workspace 别名影响，子 Agent 仍随父会话归组。项目目录用于打开新对话
  表单或 Finder，已有会话的续聊、分支和终端接管仍使用各自的实际执行目录。
  目录右键（或「…」）可「新对话」「设为 workspace…」「重命名 workspace…」
  「取消 workspace」「复制路径」「在 Finder 中显示」，在侧栏顶部的小表单里填写名称。
  远端目录没有 workspace 和 Finder 项，只有「在 <machine> 新对话」「复制路径」和归档。
  session 右键可重命名、置顶、归档；
  归档的行默认隐藏，底部「已归档 N」可以再显示。归档调用的是 CLI 自己的存储：
  托管 session 写 session 文件（`Manager.Archive`），本机采集写本地采集库
  （`local.Store.SetArchived`），远端通过命令队列（`Command{Kind:"archive"}`），
  所以 `oneagent ls` 也会同样隐藏，取消归档也走同一条路；只有 CLI 存储都不认识的
  session 才退回窗口本地标记。目录行的右键菜单还可以「归档此目录的 N 个会话」，
  一次收起整个目录（含子目录，已归档的不重复处理），每个 session 走同样的归档路径。
  每个 session 行带按引擎着色的圆形头像（首字母 + 悬浮提示），底部是数据来源和刷新按钮。
- **新对话**：目录行的「＋」或右键「新对话」把右侧换成新对话窗口，而不是打开某个
  session。窗口里目录和 workspace 是可输入过滤的组合框（选择 workspace 会把目录切到
  它的路径；之后改目录则释放 workspace），agent 菜单列出本机装好的 CLI（`Engines`
  并行探测 `clis.Models`，探测失败仍保留该 CLI 的默认模型），模型和推理强度都默认
  「默认」，并显示该 CLI 的默认模型。第一条消息发送时调用 `NewSession`
  （`Manager.Run`），创建成功后关闭窗口、刷新列表、选中新 session 并开始 watch；
  失败则保留表单和已输入的消息。对远端目录，窗口标记「远端 · <machine>」，agent、
  模型和推理强度来自该机器上报的 catalog，不填 workspace；第一条消息派发
  `Command{Kind:"run"}`，目标机器上的 daemon 启动引擎，窗口等新 session 出现在列表
  后选中它并开始 watch。
- **未读**：agent CLI 没有已读状态，由窗口自己记录。session 在一轮结束时判断：
  只有已结束、且更新晚于上次读过，才显示未读圆点，运行中的流式更新不会先亮；
  打开它、或通过窗口发送的消息跑完，就标记为已读。首次启动把已有 session 全部
  记为已读。判断用的“更新”优先取采集库里最新事件的时间：CLI 会在对话结束后改写
  元数据或摘要，文件 mtime 变新不代表有新消息；列表的时间窗口只回看 32 天，更老的
  行也会在判定未读时单独查一次事件，避免旧的 mtime 让圆点一直不消失。
  活跃对话左下方单独列出未读 session（最多 5 条，可点击打开）。
  未读列表按对话合并：同引擎、同目录、同标题的多个 session（Codex fork 会把
  整段历史复制进新的 rollout 文件）只占一行并标出 `×N`，点开其中最新的一条；
  没有标题的 session 无法判断是否同一段对话，仍各自成行。
- **自动刷新**：窗口打开期间每 2 秒读一次列表和当前 session 的 transcript；
  别的终端或 daemon 写入的新消息会自动出现，不需要手点刷新。没变化时不重绘。
- **详情**：标题左侧是引擎头像（与侧栏一致）。运行中和结束后的轮次是同一个形状：
  用户消息 → 一行状态 →（展开时）步骤框 → 助手回复。状态行是唯一的折叠标题，
  结束后是「用时 1 分钟 54 秒」，运行时是 spinner、「正在执行…」、当前工具和
  已用时间；有中间步骤时行尾多一个箭头。展开框紧跟在状态行下面，标题按实际动作
  命名（「运行了命令、已搜索网页」），内容是单行活动列表（图标 + 已运行/已搜索
  网页 + 命令或路径，过长省略），限高 240px、内部滚动；点一行看详情（命令、输出、
  diff、思考全文）。展开后列表左下角固定一个「收起」按钮，长列表不用滚回顶部；
  点状态行本身也能收起，所以上下两个入口控制同一个状态，不会一个开一个关。
  打开 session 或收到新消息时列表停在最新一条；往上翻之后下方出现「↓ 回到底部」按钮。
  每条用户/助手消息下方固定显示时间和两个图标按钮（悬浮提示「复制」和
  「分支到新对话」）；固定显示所以悬浮不会让消息跳动。分支会用该轮的用户输入
  新建一个托管会话，原会话不变。
  每轮状态行的悬浮提示里有轮次、模型、推理强度、状态和该轮估价。工具按
  `call_id` 配对；编辑类工具用 diff 视图；“活动”页只列工具调用，“原始”页是事件日志。
  “文件”页汇总用户附件、回复中的文件链接/文件名，以及 Write、Edit、apply_patch
  等工具创建或修改的文件；同一路径只列一次。图片显示可点击的缩略图，文件可以
  复制路径或用系统默认程序打开。回复中的本地路径链接也能直接打开，支持相对
  工作目录的路径、`file:`/`sandbox:` 链接，以及文件名后的行号。远端文件标出机器名，
  仅提供复制路径，避免误开本机同名文件；文件已删除时仍保留条目并提示不可访问。
- **价格**：只在本次运行内打开过某个 session 后，才在详情和该 session 的
  列表行显示估算；列表行不预计算价格。详情头部在总价和 token 数旁显示当前
  模型的单价（「输入 $4/M · 输出 $20/M」）；每轮状态行在「用时」后显示该轮
  估价，不用悬浮也能看到。
- **续聊**：底部是一个圆角输入框，文字在上、操作在下：左侧「＋」选择附件，
  右侧是模型菜单、推理强度菜单和圆形发送按钮。Enter 发送、Shift+Enter 换行；模型和
  effort 默认沿用 session 当前值，改了才发送变更。推理强度菜单只列当前引擎支持的
  档位（Codex 是 low..xhigh，Claude 到 max，Pi 含 off）。托管 session 走
  `Manager.Send`；采集 session 先用 `Manager.Run{Resume}` 接管；远端 session 走
  命令队列。发送后每 500ms 轮询新事件，直到 session 不再活跃。上一轮还在运行也可以
  继续发送，由引擎排队或加入当前 turn，回执里会说明。输入框为空且一轮正在运行时，
  发送按钮变成方形停止按钮：停止只结束当前 turn（`Manager.Cancel`，远端
  `Command{Kind:"cancel"}`），会话不关闭，排队消息也不会丢，会接着发送；下一次
  发送照常继续同一段对话。空输入时按 ↑/↓ 翻阅本 session 的历史输入：来源是这个
  session 的 transcript（包括在 CLI 里发的、以及之前启动 app 时发的），本窗口刚发出、
  transcript 还没读到的消息接在后面；↓ 越过最新一条会恢复翻阅前正在打的草稿。
  ↑ 只在输入框「未编辑」时才开始翻阅：刚打开且为空，或刚发送后清空。只要输入过
  文字、粘贴过内容或移动过光标（鼠标点击、键盘方向键都算），输入框就进入编辑模式，
  ↑/↓ 只归光标，不会替换正在写的草稿——哪怕光标在第一行。发送后输入框清空，
  重新回到未编辑状态。开始翻阅后进入「翻阅历史」状态：此后 ↑/↓ 只切换历史，
  多行消息也不会把方向键让回给光标；按 ←/→/Home/End 等移动光标、或直接打字，
  才退出该状态，方向键恢复正常的行内移动（并保持编辑模式）。
  一轮后面可以排多条消息，各自显示一行，行尾是铅笔/垃圾桶图标和「steer」按钮：
  铅笔把消息（含附件）取回输入框修改，垃圾桶删除，steer 把它并入正在运行的 turn。
  带图片或改了模型/推理强度的排队消息不能 steer——运行中的进程没有这些参数，
  按钮会置灰并提示需要单独一轮；消息开始运行时该行自动消失。发送请求在途时
  按 Enter 不会清空已输入的内容；Ctrl+Enter 发送后立刻把这条消息 steer 进正在
  运行的 turn（带图片或改了模型/强度的消息不能并入，会提示并留在队列）。
  输入框里未发送的草稿按 session 保存，切换会话再回来不会丢。「＋」、把文件拖进
  窗口或输入框、以及直接粘贴
  文件/剪贴板图片都可以附带文件：图片作为 engine 的 image 输入，其他文件把
  绝对路径写进消息；发送失败时附件和草稿一起保留。发送过程中输入框仍可继续打字。
  transcript 里 CLI 会把图片写成「Local image files, to read with the Read tool:」
  加路径列表；窗口把这段元数据剥掉，在原位置显示缩略图（点击复制时也只复制用户
  实际输入的文字）。图片文件后来不在了就退化成文件名 chip，不会把路径当正文显示。
  原生 Codex、Claude、Pi 会话中的嵌入图片和工具返回的图片也会保留为文件引用，
  粘贴图片与嵌入图片持久保存在 `~/.local/share/oneagent/attachments`，不会把 base64
  塞进 transcript。打开本机会话时按需重读原始文件，恢复旧采集记录丢失的图片；
  原始文件已不存在的旧图片无法恢复。Codex 实时生成图片的 `savedPath`、文件编辑
  和 MCP/动态工具的图片返回也会进入展示链路。
- **状态**：显示 session 当前（最近一次同步）的状态，已完成就是已完成，
  不再区分状态来源。失败只表示会话本身出了问题（CLI 明确拒绝原生 ID、worker
  启动/写盘出错，或一轮开始后引擎报错）；消息没能发出去但会话仍然可用的情况
  （Codex 的 writer 被别的进程占用、超时、被中断）记为未完成，原因分别写在
  `busy`/`timeout` 等字段里。托管 session 显示失败或 `busy` 未完成后，如果原生
  对话又被原 CLI/Codex 应用继续（采集库里有比托管更新时间更晚的事件），状态改用
  原生侧的状态（通常是已完成）：失败只描述 oneAgent 的那次发送，不描述整段对话。
  `timeout`/等待回答等其他未完成原因不会被原生更新覆盖。
- **活跃时间**：本机 session 取最后一条事件的时间，而不是文件 mtime——CLI
  会在对话结束后改写元数据/摘要，mtime 变新不代表有新对话。
- **在原 CLI / Codex 应用里继续**：托管 session 的原生对话可能被另一个进程继续写。
  窗口会把原生采集里托管 transcript 尚未包含的事件补进来（按文本、CallID、
  UsageID 去重后按时间合并），所以原生侧的新消息、工具调用和回复会继续显示；
  一轮正在运行时 worker 持有原生 writer，这一段用缓存，不会反复读整个原生文件。
  Codex app-server 同一 thread 只允许一个 writer，因此在 Codex 应用里打开该会话时，
  从 oneAgent 发送会被拒绝；错误块会说明要先在 Codex 里关闭该会话（关闭后重发即可），
  失败消息本身不会被自动重发，以免重复。这只是这一条消息没发出去，session 记为
  未完成（`busy`）而不是失败，下一条消息仍可继续。如果拒绝发生后原生对话又继续
  产生了事件，session 显示的是原生侧的状态而不是失败——一次发送失败不该盖住
  整段仍在进行的对话。

## 代码结构

```text
app/desktop/
  main.go                 mygo.App.WhenReady + 窗口
  internal/model/         界面消费的数据类型（不含存储/UI 依赖）
  internal/source/        真实数据：Manager、local store、共享库与命令队列
  internal/cost/          usage → 金额，按 usage_id 去重
  internal/present/       原始 engine.Event → turn/block/tool 结构
  internal/tree/          目录树与 workspace 树
  internal/view/          mygo 界面、筛选、详情、发送与轮询
```

`internal/source.Source` 是 UI 与存储之间唯一的接缝：

```go
List(ctx)                // 侧栏行
Events(ctx, key)         // 一个 session 的原始事件
Engines(ctx)             // 本机 CLI、模型与推理强度
EnginesFor(ctx, machine) // 指定机器的 CLI、模型与推理强度
NewSession(ctx, req)     // 新对话的第一条消息（req.Machine 指定远端机器）
Send(ctx, req)           // 续聊，返回 turn 所在的 key
Refresh(ctx)             // 采集本机 CLI 文件
```

session key 对 UI 不透明：`m:…` 是本机托管，`c:engine:native` 是本机采集，
`r:machine:engine:native` 是远端。接管采集 session 后 key 会变成新的 `m:`。

## 已知限制

- 不做 token 级流式：托管 session 的持久化事件按消息落地，客户端用 500ms
  轮询呈现；`Follow(Deltas:)` 可以后续补上。
- 远端事件依赖对方 daemon 上传，详情和完成状态有几秒延迟。
- 推荐下一步（follow-up 建议）只存在于 ChatGPT/Codex 客户端的服务端 UI，本地
  transcript 里没有这个字段，所以读不到；agent 把建议写进回复文本时照常显示。
  暂不支持新建 session 和全局用量页。
- Windows 不在支持范围内（`session` 等包只在 darwin/linux 构建）。
