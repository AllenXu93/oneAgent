# 桌面会话渲染与交互设计

2026-11-25

范围是 `app/desktop` 的会话列表、会话详情、输入区和发送状态。daemon 侧的变更通知与订阅协议是另一件事，见 [daemon 事件驱动](daemon-event-driven.md)。两者可以并行推进：本文 P0 全部在客户端完成，不依赖 daemon 改造；P1 的轮次摘要需要 daemon 提供投影，但接口形状在本文先定下来。

## 1. 症状与根因

| 症状 | 直接原因 | 位置 |
| --- | --- | --- |
| 工作中的会话每来一个 delta 就整体重绘，文字跳动、滚动不稳 | 每次推送都 `Clone` 全窗口并 `SortStableFunc` 重排，再 `CanonicalizeWindow` 全量复制，再由 `present.Detail` 重建整棵轮次树，最后 `Invalidate` | [window.go](../app/desktop/internal/source/window.go#L93)、[app.go](../app/desktop/internal/view/app.go#L1328)、[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L283) |
| 向上翻页经常一直显示「正在加载更早的消息」 | 分页按事件数切页，一页可能不足一屏，也可能整页都属于同一个 turn；`loading` 只在非 cached 页清除；`feed.loaded` 用事件数判断有没有新内容 | [conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L14)、[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L259)、[detail.go](../app/desktop/internal/view/detail.go#L243) |
| 运行中的 turn 在工具调用之间来回折叠、展开 | `turnRunning` 依据列表行的 `Status == "in_progress"`；列表状态比详情早到或晚到，边界帧就翻转 | [detail.go](../app/desktop/internal/view/detail.go#L772) |
| 发送的消息先出现在会话里，再「退回」队列 | `sendWith` 先写 `echo`，收到 `Mode == "queued"` 后再删除并插入 `pendingSend` | [send.go](../app/desktop/internal/view/send.go#L240) |
| 新建会话发送后长时间卡顿 | `NewSession` → `List` → `Events` 三步都完成才切屏 | [newchat.go](../app/desktop/internal/view/newchat.go#L822) |
| 已完成的会话最新消息不出现，队列不自动前进 | 终态后 Follow 不结束；`applyFeed` 对带流来源直接关掉一次性补读；cached 分支按事件数提前返回 | [conversation.go](../daemon/conversation.go#L812)、[follow.go](../app/desktop/internal/view/follow.go#L75) |
| 「发送中」滞留或闪烁 | `echoLanded` 要求 Accepted + TurnID + 文本/图片完全一致；采集延迟、文本规范化差异都会让它一直不落地 | [send.go](../app/desktop/internal/view/send.go#L297) |

共同点：**界面的内容单位是「事件窗口」，而不是「轮次」**。窗口里任何一个 delta 都会让整棵树重算，分页也按事件数切，于是所有边界问题都落在同一处。

## 2. 渲染状态模型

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
- 旧记录没有 TurnID 时，`CanonicalizeWindow` 会清掉合成的 `c<ordinal>`（[canonical.go](../engine/canonical.go#L47)），`present.TurnKey` 退化为 `n:<Turn>`（[present.go](../app/desktop/internal/present/present.go#L267)），视图层再退化为数组下标（[detail.go](../app/desktop/internal/view/detail.go#L201)）。向上翻页会在头部插入，下标整体漂移，key 指向错误的 turn，展开状态和测量高度会串位。
- 这类 turn 的 key 改为它**首条事件的稳定身份**（事件 identity 或 store seq），不再用下标。合成 ordinal 只用于显示顺序，不用于标识。
- `model.Turn.ID` 需要区分「真实 ID」和「合成 key」，避免把 `id:` / `n:` 前缀泄漏给 daemon。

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

- 分页单位从事件改为 turn：`ReadTurns(beforeTurnID, limit)`，服务端按 turn 边界取，保证一页至少有一个完整 turn。首屏固定加载最近若干个 turn 的摘要，live turn 的详情随首屏一起给。
- `loading` 只在确实有请求在飞时为真，由请求的完成（成功、空页、错误、超时）清除，不由事件数推断。`feed.loaded` 改为 `(cursor, requestSeq)`。
- `cached` 早退改为比较 revision：`page.Cached && page.Revision == feed.revision` 才返回；没有 revision 时禁止走这个分支。当前用 `len(page.Events) <= feed.loaded`（[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L259)）会把「长度相同但内容更新」的页误判为旧页。
- `hasEarlier` 由 turn 游标决定；空页也要推进游标并结束 loading，不能留下 `paging=true`。
- 展开 frozen turn 时才请求 `ReadTurn(turnID)`。加载中显示固定高度的骨架行，不能让列表高度先塌再涨。
- 布局帧不再承担分页状态机。当前 `pageAbove` 依赖「页后一帧」来确认读者位置（`settle` / `chain`，[conversation_feed.go](../app/desktop/internal/view/conversation_feed.go#L95)），页内没有新 turn 时没有新帧，状态就停住。改为请求完成即判定：拿到了非空页就继续，拿到空页或 `hasEarlier=false` 就停。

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
- 队列区固定在输入框上方，独立于虚拟列表，出现和消失不改变列表的滚动锚点。当前 `composer()` 里队列行和错误行会挤动布局（[detail.go](../app/desktop/internal/view/detail.go#L1230)），需要预留高度或使用浮层。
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

- 客户端收到 `Done` 后不立刻关闭流：先做一次最终读取，合并后关闭；失败则重试有限次。当前 daemon 的 Follow 在终态不会自己结束（[conversation.go](../daemon/conversation.go#L812) 的 `done` 只在 `UntilIdle` 或指定 `TurnID` 时为真），所以客户端必须自己收尾。
- `applyFeed` 的 `needsRead` 改为状态判定：会话 key 变化、`feed == nil`、`feed.idle`、或该行 `Updated` 变化时补读；不再按 `src` 的类型一刀切（[follow.go](../app/desktop/internal/view/follow.go#L75)）。
- 队列自动前进以 turn 状态和回执为准：`Done` 或新 turn 出现时重新拉一次队列，不等列表的下一次刷新。
- 上述三条一起覆盖「完成的会话看不到最新消息」。如果仍有漏推，用 instrumentation 区分是 daemon 没发还是客户端丢了：在 daemon 的 `send` 处和客户端的 `update` 处各记一条带 `(conversation, next, revision)` 的日志，按同一 key 对齐。

## 10. 分期

| 阶段 | 内容 | 风险 |
| --- | --- | --- |
| P0 | 帧合并；只重建 live turn；TurnID 折叠 + 迟滞；cached 早退修复；`needsRead` 状态化；`Done` 后最终读；队列区位置固定；echo 状态机 | 低，纯客户端 |
| P1 | 轮次摘要、按 turn 分页、`ReadTurn`、展开骨架 | 中，需要 daemon 投影 |
| P2 | frozen turn 高度缓存持久化、跨窗口共享摘要、桌面协议并入 `streamproto` | 中 |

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
