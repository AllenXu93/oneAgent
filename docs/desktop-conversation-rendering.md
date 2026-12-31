# 桌面会话渲染与交互设计

2026-11-25

范围是 `app/desktop` 的会话列表、会话详情、输入区和发送状态。daemon 侧的变更通知与订阅协议是另一件事，见 [daemon 事件驱动](daemon-event-driven.md)。两者可以并行推进：本文 P0 全部在客户端完成，不依赖 daemon 改造；P1 的轮次摘要需要 daemon 提供投影，但接口形状在本文先定下来。

## 1. 症状与根因

| 症状 | 直接原因 | 位置 |
| --- | --- | --- |
| 工作中的会话每来一个 delta 就整体重绘，文字跳动、滚动不稳 | 每次推送都 `Clone` 全窗口并 `SortStableFunc` 重排，再 `CanonicalizeWindow` 全量复制，再由 `present.Detail` 重建整棵轮次树，最后 `Invalidate` | [window.go](../app/desktop/internal/source/window.go#L93)、[app.go](../app/desktop/internal/view/reading.go#L23)、[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L283) |
| 向上翻页经常一直显示「正在加载更早的消息」 | 分页按事件数切页，一页可能不足一屏，也可能整页都属于同一个 turn；`loading` 只在非 cached 页清除；`feed.loaded` 用事件数判断有没有新内容 | [conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L14)、[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L259)、[detail.go](../app/desktop/internal/view/detail.go#L238) |
| 运行中的 turn 在工具调用之间来回折叠、展开 | `turnRunning` 依据列表行的 `Status == "in_progress"`；列表状态比详情早到或晚到，边界帧就翻转 | [detail.go](../app/desktop/internal/view/detail.go#L344) |
| 发送的消息先出现在会话里，再「退回」队列 | `sendWith` 先写 `echo`，收到 `Mode == "queued"` 后再删除并插入 `pendingSend` | [send.go](../app/desktop/internal/view/send.go#L240) |
| 新建会话发送后长时间卡顿 | `NewSession` → `List` → `Events` 三步都完成才切屏 | [newchat.go](../app/desktop/internal/view/newchat.go#L822) |
| 已完成的会话最新消息不出现，队列不自动前进 | 终态后 Follow 不结束；`applyFeed` 对带流来源直接关掉一次性补读；cached 分支按事件数提前返回 | [conversation.go](../daemon/conversation.go#L539)、[follow.go](../app/desktop/internal/view/follow.go#L75) |
| 「发送中」滞留或闪烁 | `echoLanded` 要求 Accepted + TurnID + 文本/图片完全一致；采集延迟、文本规范化差异都会让它一直不落地 | [send.go](../app/desktop/internal/view/send.go#L297) |

共同点：**界面的内容单位是「事件窗口」，而不是「轮次」**。窗口里任何一个 delta 都会让整棵树重算，分页也按事件数切，于是所有边界问题都落在同一处。

## 2. 渲染状态模型

> 状态（P0/P1/P2 已落地）：桌面用 `model.Turn` / `model.Block` 承载详情，类型来自共享包 [turnview](../pkg/turnview)，折叠规则与 daemon 同一份。下面的 `SessionView` / `TurnView` 摘要由 `turnview` 实现，daemon 的 `Read` 和网关的 `summary` / `turn` 视图直接给出。桌面打开会话时读一页 `summary`：不展开的行用 `SummaryTurn`（prompt、最终回复或预览、计数的折叠行），展开时再 `ReadTurn` 取该 turn 的 blocks；follow 的 live tail 仍由本地事件折叠，并按 turn key 合并进摘要行。价格由摘要页的后台 sweep 汇总，窗口不再为了计价读取整条 transcript。

把会话拆成三种状态，界面上只有第一种会随 delta 变化：

| 状态 | 内容 | 何时变化 |
| --- | --- | --- |
| shell | 只有列表摘要，正文未绑定 | 新建会话、列表首次出现 |
| live | 打开的会话中最新一个进行中的 turn | 每个 delta、每次工具状态变化 |
| frozen | 其余已结束的 turn | 翻页、reset、重新打开 |

```text
SessionView
  key
  status            // 列表行状态
  liveTurnID        // daemon 给出；空表示没有进行中的 turn
  turns []TurnView  // 有序摘要，渲染折叠视图只读这里
  live  *TurnDetail // 只对应 liveTurnID
  open  map[string]*TurnDetail // 用户展开的 turn，按需加载

TurnView            // 摘要：折叠视图的完整副本
  id, index, status // queued | running | done | failed | incomplete
  user              // 文本、图片、引用
  replyPreview      // 最后一条助手回复的开头
  notices []string  // watch | compact | error | writer_wait，带各自参数
  counts            // 工具数、思考块数
  started, finished
  cost
```

三条不变量：

1. 一次推送最多重建一个 turn 的详情；摘要以 turn 为单位整体替换。
2. 一个 turn 的 key 在它的整个生命周期内不变。
3. 屏幕上的行集合只在新增、删除 turn 时变化；块级变化不改变行数。

第 3 条决定了折叠视图必须只依赖 `TurnView`。否则「工具结果合并进调用」这类变化会改变块的数量，行高随之变化，列表就会跳。

## 3. 轮次键

- 优先用真实的 `engine.Event.TurnID`。
- 窗口展示会先走 `CanonicalizeWindow`：合成的 `c<ordinal>` 会被换成 `history_<首条消息 MessageID>`（[canonical.go](../engine/canonical.go)），所以带 MessageID 的旧记录已经有「首条事件身份」的稳定 key，`turnview.Key` 直接用它。
- 没有 MessageID 的旧记录现在也有稳定 key：本地存储读窗口时用行的持久 seq 补一个 MessageID（[conversation.go](../store/local/conversation.go)），`CanonicalizeWindow` 于是同样给出 `history_<id>`，不再退回随窗口组成变化的 `c<ordinal>` / `n:<Turn>`。补齐只发生在读取时，不改写已存的行。
- 列表行的 key 用 `model.Turn.Key`（[detail.go](../app/desktop/internal/view/detail.go)），不随翻页改变；摘要层用同一个 key（`TurnView.Key`），所以「行」和「该行的详情」能对上。
- `model.Turn.ID` 保持「真实 ID」，合成 key 只在 `Turn.Key`。turn 视图按 `Key`、真实 `ID` 或去掉前缀的 id 都能查到，客户端不需要理解前缀。

## 4. 增量更新与帧合并

delta 路径只做三件事：定位 live turn、把文本追加到对应的 assistant/thinking 缓冲、标记 dirty。帧末统一 `Invalidate` 一次，由窗口的帧循环合并；不允许每个 delta 直接触发重绘。

只在以下时刻做全量 `CanonicalizeWindow` + `present.Detail`：

1. 打开会话的第一个窗口；
2. 收到 `Reset`，或 revision 变化；
3. turn 边界（TurnID 变化，或收到 `Done`）；
4. 用户翻页后合并 `earlier` 与 `recent`。

turn 边界之后，旧 live turn 冻结为 frozen，新 turn 接替 live。预算目标是单帧成本与窗口大小无关，只与 live turn 的块数相关。单个 turn 的事件数超过阈值（先取 2000）时，该 turn 降级为「展开时加载」，折叠视图只用摘要。

帧合并的语义要明确：合并的是**重绘**，不是**数据**。delta 必须按到达顺序进入缓冲，否则文本会乱序；只有 `Invalidate` 可以丢。

## 5. 折叠与运行状态

- `turnRunning` 改为判断 `SessionView.liveTurnID == t.ID`，`Status` 只作为兜底。
- 需要 daemon 把 `Session.TurnID`（[session.go](../session/session.go#L186)）透出到 `store.Session`、`FleetRow` 和 `model.Session`。目前 `store.Session` 没有这个字段（[store.go](../store/store.go#L144)），列表只带 `Status`。
- P0 可以先在客户端做过渡：最后一个 turn 且 `Status == "in_progress"` 时视为运行中，并加 300ms 迟滞——进入运行立刻生效，退出运行延迟生效。这样边界帧不会来回翻转，代价是结束后折叠晚 300ms。
- 折叠的唯一条件是 turn 已结束。运行中的 turn 永不折叠中间步骤，即使最后一个块是已完成的回复。

## 6. 分页与懒加载

- 分页落到实处的是「一次上翻至少覆盖若干 turn」：桌面连续读取事件页，直到新增内容覆盖 `firstConversationTurns`（8）个 turn 或历史读完（[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go) 的 `readEarlierTurns`）。一页事件可能只属于一个长 turn，那样列表不增加可滚动的新行；读够多个 turn 就不会让一次上翻停住。代价是客户端多读 1–7 次小页，换来不依赖服务端新接口。
- 服务端的 turn 语义由 `summary` / `turn` 视图承担：`Read` 接受 `view=summary`（返回 `turns`）和 `view=turn` + `turn_key`（返回单个 turn 的 blocks），游标仍是 `before` / `tail`。没有单独的 `ReadTurns(beforeTurnID)` 接口：游标本来就按事件推进，按 turn 对齐会在服务端多读一遍才能定位，客户端累积更便宜。
- `loading` 只在初始窗口未到时为真，由首帧、空页、错误或超时清除；`paging` 由请求完成清除，空页也推进游标，不会留下永久 loading。
- `cached` 早退按 revision 判断：`page.Cached && feed.revision != 0 && page.Revision == feed.revision` 才可能返回；没有 revision 时禁止走这个分支。
- `hasEarlier` 由游标决定；游标不再前进（空页）时同时结束 `paging`。
- 首屏和翻页都走 `view=summary`（`source.ReadSummary`），一页最多 4000 事件，客户端只收 `turns`。展开一行时用它的 `Key` 请求 `view=turn`（`source.ReadTurn`），行保持展开，读回的 blocks 按 key 替换折叠行；失败时行头显示重试。live tail 仍在本地折叠，与摘要行按 key 合并，因此打开会话和补读都不会为了渲染传输整条 transcript。
- 首屏和上翻请求 `include_replies=true`，随摘要取回最终回复。超过[每页正文预算](protocol.md#本机桌面会话读取)或使用旧 daemon 时，桌面根据 `reply_truncated` 补读可见行。按上一次布局的会话和行 key 判断可见性，其他轮次持续刷新时也能补读。预览下方显示加载进度或重试入口，全文到达后恢复复制等操作。
- 摘要页同时提供每个 turn 的 `cost`：后台 sweep 只翻摘要页、按 turn key 去重累加，读完后才把总价写进侧边栏；未读完时详情头显示「起」，侧边栏保留上一次的完整价。`loadSessionCost` 的整条 transcript 读取只在没有 summary 视图的数据源上使用。
- `preserveOpen` 按 turn key（没有 key 时退回位置）迁移展开状态，向前翻页插入旧行不会把某个 turn 的展开状态错给另一行。
- 布局帧承担 `settle` / `chain` 的衔接已经保留：读够多个 turn 后，绝大多数页会直接增加行，`chain` 只在「整页都属于已显示的 turn」时兜底一次。

## 7. 发送与队列

一个条目只能有一个所有者，位置变化是状态迁移，不是删除再插入：

```text
draft --submit--> sending
sending --Mode=queued--> queued
sending --accepted 且已在采集结果中找到--> landed
queued --turn 开始--> running
queued --steer 成功--> running(steered)
sending --拒绝--> failed
sending --超时且无法核实--> unknown
```

规则：

- 提交时先判断目标会话是否正在工作（`row.Active && liveTurnID != ""`，或本地已知该会话有待执行的消息）。是则**消息直接进入队列区**，不写进 transcript 的临时气泡。
- 队列区固定在输入框上方，独立于虚拟列表，出现和消失不改变列表的滚动锚点。当前 `composer()` 里队列行和错误行会挤动布局（[detail.go](../app/desktop/internal/view/transcript.go#L716)），需要预留高度或使用浮层。
- 「发送中」只在采集结果里找不到这条消息时显示。匹配优先用 `RequestID`（回执里带），其次用规范化文本 + 附件数量。找到即删除临时条目，不再等 Accepted + TurnID + 全文完全一致。
- `pending` 的移除由 turn 开始（依据 `TurnID`）或用户删除触发，不由列表轮询驱动。
- 新会话和老会话共用同一状态机，差别只在会话 key 何时存在。

## 8. 新建会话

1. 点击发送后立即关闭新建面板，插入一条 shell 行（临时 key，标题取首行文本），把消息放进队列区，输入区照常可用。
2. 后台 `NewSession` 返回真实 key 后，把 shell 行的 key 和队列条目一起迁移，订阅详情。
3. 收到第一个窗口后删除 shell 标记。`List()` 不再阻塞切屏；行信息由 `NewSession` 的返回值和后续推送补齐。
4. 失败时 shell 行标记失败，消息留在输入区可重试，不丢文本。
5. shell 行与普通行同高，避免列表在绑定 key 的瞬间跳动。

## 9. 终态与漏推

- 客户端收到 `Done` 后不立刻关闭流：先做一次最终读取，合并后关闭；失败则重试有限次。当前 daemon 的 Follow 在终态不会自己结束（[conversation.go](../daemon/conversation.go#L539) 的 `done` 只在 `UntilIdle` 或指定 `TurnID` 时为真），所以客户端必须自己收尾。
- `applyFeed` 的 `needsRead` 改为状态判定：会话 key 变化、`feed == nil`、`feed.idle`、或该行 `Updated` 变化时补读；不再按 `src` 的类型一刀切（[follow.go](../app/desktop/internal/view/follow.go#L75)）。
- 队列自动前进以 turn 状态和回执为准：`Done` 或新 turn 出现时重新拉一次队列，不等列表的下一次刷新。
- 上述三条一起覆盖「完成的会话看不到最新消息」。如果仍有漏推，用 instrumentation 区分是 daemon 没发还是客户端丢了：在 daemon 的 `send` 处和客户端的 `update` 处各记一条带 `(conversation, next, revision)` 的日志，按同一 key 对齐。

## 10. 分期

| 阶段 | 内容 | 风险 |
| --- | --- | --- |
| P0 | 帧合并；只重建 live turn；TurnID 折叠 + 迟滞；cached 早退修复；`needsRead` 状态化；`Done` 后最终读；队列区位置固定；echo 状态机；折叠规则收敛到共享 `turnview`、行 key 改用 `Turn.Key` | 低，纯客户端 |
| P1（已完成） | `SessionView` / `TurnView` 摘要（`turnview`）、缺 MessageID 记录的 store-seq 稳定 key、按 turn 覆盖的翻页累积；daemon `Read` 与网关 `streamproto` 的 `summary` / `turn` 视图 | 中，需要 daemon 投影 |
| P2 | 渲染层改用摘要行、展开时请求 `turn` 视图 + 骨架行、frozen turn 高度缓存持久化、桌面协议并入 `streamproto` | 中 |

## 11. 验收

- 在 500 个 turn、单 turn 2000 条事件的会话里，实时 delta 期间界面无可感知跳动；单帧不随窗口大小变慢。
- 从底部连续上翻 20 页，不出现永久 loading；每页至少包含一个完整 turn；中途切换会话再回来，位置和展开状态保持。
- 运行中的 turn 在工具调用之间不折叠；结束后按配置折叠，且只折叠一次。
- 向工作中的会话发送消息，消息只出现在队列区，从不进入正文后再消失。
- 新建会话点击发送后 100ms 内窗口可交互；失败时可重试且文本不丢。
- 结束一个 turn 后 1s 内，最新消息出现在详情，队列中的下一条自动开始。
- 断网、daemon 重启、`reset`、会话删除（revoked）各走一遍，界面状态自洽。

## 12. 明确不做

- 不为渲染在客户端再建一份消息数据库。持久缓存已由 daemon SQLite 和手机端缓存负责。
- P0 不改 daemon 协议；P1 只新增投影接口，不改现有窗口语义。
- 不引入新的 UI 框架，继续用 `mygo` 的虚拟列表和测量高度缓存。
