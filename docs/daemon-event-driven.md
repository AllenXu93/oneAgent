# daemon 事件驱动与变更通知设计

2026-11-25

本文只讨论 daemon 的数据通路：如何在不轮询的前提下发现变化、唤醒订阅者，并把同一份变化送到本机 App、远端 Gateway 和上传任务。桌面怎么渲染是另一件事，见 [桌面会话渲染与交互设计](desktop-conversation-rendering.md)。

## 1. 目标

- 空闲的 daemon 不轮询。启动时对齐一次，之后由写侧通知驱动。`followInspect` 的 1s 检查只面对已订阅的会话（[follow.go](../session/follow.go#L39)），不扫库，订阅结束就停止。会话完成回执由状态目录收件箱的 fsnotify 唤醒（[journal_watch.go](../daemon/journal_watch.go)、[daemon.go](../daemon/daemon.go)）；网关回执在没有远端连接时等设置变更的唤醒，不空转。
- 本地写入到本机订阅者可见的延迟目标 < 50ms；到远端存储 P95 < 1s，最坏 5s。
- 一份变更总线同时驱动会话列表、会话详情和上传，不再各自定时扫描。
- 订阅协议按「投影」统一：本机 App、手机、CLI 用同一套语义，只在投影和发送节奏上不同。
- 保留慢速兜底。任何通知机制都会漏事件，兜底是正确性的一部分，不是过渡方案。

非目标：本文不改变会话执行模型（worker 仍独立进程），也不承诺删除托管会话的 `events.jsonl`（见第 9 节）。

## 2. 改造前的现状（2026-11-25）

这一节记录改造开始时各数据通路的样子，用来解释下面的设计取舍；当前实现见第 3–6 节，列表订阅的最终形态见 4.1。

| 数据源 | 当时怎么发现变化 | 位置 |
| --- | --- | --- |
| 原生 agent 目录 | **已经是事件驱动**：fsnotify + 50ms 合并；1 分钟重 stat 已知文件，5 分钟全量发现；启动时 `sync(repair=true)` 全量对齐 | [collector_watch.go](../daemon/collector_watch.go) |
| 托管会话 `events.jsonl` | 每 50ms 读一次文件尾 | [follow.go](../session/follow.go) |
| 本地 SQLite 正式记录 | 每 75ms（活动）/500ms（终态）重读，另有 1s 的 reconcile 节流 | [conversation.go](../daemon/conversation_snapshot.go) |
| 会话列表 | 每 1s 全量 list 并做 diff | [fleet_feed.go](../daemon/fleet_feed.go) |
| 会话完成回调 | 每 1s 扫描 `session-watches.json`，目标轮次结束时给 listener 入队一条通知 | [daemon.go](../daemon/daemon.go)、[session_watch.go](../daemon/session_watch.go) |
| 远端 Gateway | 推送连接，daemon 是 gateway 的客户端 | [fleet_gateway.go](../daemon/fleet_gateway.go) |
| 上传 | 每 5s 定时批量推 | [daemon.go](../daemon/daemon.go)、[uploader.go](../daemon/uploader.go) |

结论：轮询不是设计选择，而是**缺少写侧通知**的补丁。前端并不轮询，网关链路也已经是推送；需要补的只有本机三个生产者的「写完了」信号。另外有两处定时器驱动的消费者（会话列表、会话完成回调），应改为由同一个总线唤醒，而不是各自按秒扫描。

## 3. 目标架构

```text
原生 agent 目录 ──fsnotify──┐
托管 worker journal ──fsnotify──┤
本机写入（采集/驱动/删除）──直接发布──┤
                                ├── 变更总线（revision + 唤醒）
远端 Gateway 推送 ──┘            │
                                ├── 会话列表订阅
                                ├── 会话详情订阅（本机 App）
                                └── 上传（合并后推 Gateway）

每 1 分钟：重 stat 已知文件；每 5 分钟：全量发现（兜底）
```

四条原则：

1. **总线只传失效，不传数据。** 消息是 `(key, revision)`，订阅者被唤醒后自己从 SQLite 读。避免「总线里的数据」和「库里的数据」两份状态不一致。
2. **提交之后发布。** 事务成功才发布，保证订阅者按 revision 读到的状态不旧于通知。
3. **同一 key 合并。** 多次写入只保留最后一次 revision；订阅者醒来看到的是当前状态，不是历史序列。
4. **兜底永久保留。** fsnotify 会丢事件（队列满、目录被替换、网络盘、进程暂停）。已知文件的写入由每分钟一次 stat 修复；丢失的创建/删除和驱动元数据由每 5 分钟一次全量发现修复；fsnotify 报错或队列溢出时立即全量。三者都是正确性的一部分。

## 4. 变更总线

```text
Bus
  rev        uint64                 // 全局单调
  dirty      map[Key]uint64         // key → 最近一次变更的全局 revision
  listDirty  bool
  overflow   bool                   // dirty 超上限，订阅者做全量对齐
  subs       map[id]chan struct{}   // 容量 1，非阻塞发送
```

对外只有三个操作：

- `Publish(keys ...Key)`：递增 `rev`，更新 `dirty`，非阻塞唤醒所有订阅者。
- `Subscribe() (cursor uint64, wake <-chan struct{})`：新订阅者从当前 `rev` 开始。
- `ChangesSince(cursor uint64) (keys []Key, listDirty bool, next uint64, overflow bool)`：返回该游标之后变化过的 key。

性质：

- 订阅者 channel 容量为 1，发送失败直接忽略。因为 `dirty` 保存的是每个 key 的最新 revision，醒来一次就能看到全部未处理的变化；丢掉中间唤醒不会丢状态。
- `dirty` 有上限（先取 8192 个 key）。超出时置 `overflow`，所有订阅者做一次全量对齐，然后清空 `dirty`。
- 总线是内存结构，不持久化。daemon 重启后订阅者重连，cursor 归零并重新取窗口；启动对齐负责把库补到最新。
- 现有的 `conversation_revisions`（[conversation.go](../store/local/conversation.go#L29)）只在「重解析导致可见内容变化」时递增（[conversation.go](../store/local/conversation.go#L278)），不能直接当总线 revision 用。追加事件、状态变化也要让订阅者知道，所以总线自己维护计数；需要跨进程判断时仍读 `ConversationRevision` 作为补充。

发布点：

| 时机 | 发布内容 |
| --- | --- |
| 采集提交完成 | 该 conversation + listDirty |
| 托管会话完整事件落盘后 | 该 conversation |
| turn 开始、结束、队列前进、接管 | 该 conversation + listDirty |
| 会话删除或撤销可见性 | 该 conversation + listDirty |
| 远端推送合并进本地缓存 | 该 conversation + listDirty |

会话完成回调（`session-watches.json`）不再单独按秒扫描：turn 进入终态、会话被删除或 worker 消失时，总线唤醒检查一次；新注册 watch 时也立刻检查一次。1 分钟兜底仍然保留。

**delta 不走总线。** worker 的增量仍然走现有内存路径：worker `publish` → `session.Manager.Follow` → `Conversations.Follow` 转发。总线只承载「持久记录变了」，否则同一份文本会有两条通路，顺序和去重都会变复杂。

### 4.1 列表订阅只重建变了的行

列表订阅（`followLocalRows`，[fleet_feed.go](../daemon/fleet_feed.go#L104)）的第一条消息永远是全量快照；之后由总线唤醒，按通知里的 key 做增量：

- `scopeFrom` 把 key 解析成窗口当前持有的行。key 可能是列表行 key（托管会话 ID 或 `engine:native`）、当前 run ID，也可能是同一会话更早 run 的 ID：后两种先经 `session.Manager` 或 store 解析成会话，再按 `engine:native` 找回已经发送过的行。
- 命名行全部解析成功时，`localRowsFor` 只读这些 session（[fleet_list.go](../daemon/fleet_list.go#L99)），`mergeScopedRows` 替换同名行、追加新行、删掉消失的行。
- 任何一个 key 无法映射到已发送的行（新会话、还没有 native ID 的托管会话），或单批命名超过 `maxScopedKeys`（32 个会话，按会话去重而不是按通知条数），就退回全量构建。
- 没有 key 的列表通知（`PublishList`）和每分钟的对齐 ticker 走全量。
- 一次 burst 内的多条列表通知按 150ms 安静期合并，最多等 1s（`feedListMerge` / `feedListMax`）；持续输出的会话不会给安静期，没有上限就会一直等到 turn 结束才推送。

## 5. 生产端通知

| 生产者 | 通知方式 | 兜底 |
| --- | --- | --- |
| 原生目录 | fsnotify（已有） | 1 分钟 stat、5 分钟全量发现 |
| 托管 worker 写 `events.jsonl` | fsnotify 监听会话目录 | 活动 1s、空闲 1 分钟 |
| daemon 自身写 SQLite | 提交后直接 `Publish` | — |
| 远端 Gateway | 现有推送流 | 重连退避 |
| 上传 | 总线触发 + 合并 | 30s 重试 |

托管会话的细节：

- 监听**目录**而不是文件本身。worker 可能重建文件或原子替换，监听 inode 会失效；目录级的 Create/Write/Rename 都能看到。
- 只有活动会话需要登记 watch。空闲会话从 watch 集合移除，靠 1 分钟兜底；这与 `maxCollectionPaths = 4096` 的预算一致（[collector_watch.go](../daemon/collector_watch.go#L32)）。
- 唤醒后仍然走 `readTail`，按已读 offset 判断有没有新行；没有就跳过。fsnotify 只负责「可能变了」，不负责「变了多少」。
- journal 监视共用一个 fsnotify 实例（[journalwatch](../pkg/journalwatch/journalwatch.go)）。daemon 的 journal 监视和每个 `session.Follow` 按目录引用计数订阅同一份 watch，所以一个会话目录只占一个 fd，与读者数量无关。macOS 的 kqueue 是每路径一个 fd，这一点直接决定 fd 预算。
- 可选增强：worker 在写完后向 daemon socket 发一个 `dirty` 信号，比 fsnotify 精确且不占 fd。但 worker 不能因此依赖 daemon 存活，所以默认仍是 fsnotify。
- `followPoll` 从 50ms 降到 1s 作为兜底，`followInspect` 保持 1s；这样 100 个活动会话的读放大量下降两个数量级。

## 6. 启动、恢复与兜底

- 启动时按数据源逐个读 checkpoint，stat `(size, mtime)`，只读 checkpoint 之后的部分。**不能只比 mtime**：同一秒内多次写、大小相同的内容变化都会漏；判据是 `(size, mtime, 已处理 offset/seq)`。本地 store 的 `CollectedTip` 已经是这个形状。
- 全量对齐分两步：先扫描并记录「本轮看到的集合」，扫描完成后才把消失的源标记为 missing。避免会话正在被重写时被误删。
- 扫描在后台进行，socket 先可用。现有 `serveConversations` 已经在首次采集完成前开始服务（[daemon.go](../daemon/daemon.go#L138)），列表订阅等 `firstCollect`；保持这个顺序，不要为了「数据完整」把监听推迟到扫描结束。
- 采集兜底分两层：每分钟只 stat 已知文件（内容没变就不读），每 5 分钟才 `Discover` + `register` 全量发现。丢失的创建事件由后者修复，丢失的写入由前者修复；秒级变化仍由 fsnotify 立即送达。
- 列表订阅的兜底是每分钟一次的全量对齐，上传重试是 30 秒（[daemon.go](../daemon/daemon.go#L48)）。它们与采集兜底可以错开相位，避免同一秒争锁。`watchLoop` 的 `minEvery`（[daemon.go](../daemon/daemon.go#L317)）同样限制总线通知的最快执行频率，通知再密也不会把 pass 叠加成忙等。
- 进程内锁：`snapshot` 目前拿全局 flock（[conversation_snapshot.go](../daemon/conversation_snapshot.go#L34)）。通知变密之后，读路径要避免在持锁时做重活；按 conversation 分锁，或把合并视图缓存在内存并按 revision 失效。

## 7. 订阅协议统一

统一的是语义，不是连接方向：

```text
subscribe(target, projection, cursor)
  → snapshot | append | update | status | done

projection:
  list     会话列表摘要
  summary  最近窗口的轮次摘要
  turn     单个轮次的详情（展开时请求）
  full     完整事件窗口（兼容现有行为）
```

- 本机：Unix socket 上的长连接 NDJSON，现有 `POST /conversation/follow`、`/fleet/follow` 已经是这个形状（[conversation_socket.go](../daemon/conversation_socket.go#L65)）。
- 远端：Gateway 的 WebSocket 推送，`streamproto` 已有 `list` / `watch` / `unwatch` 和 `View`（[streamproto.go](../pkg/streamproto/streamproto.go#L21)）；`View` 已从 `chat|full` 扩展为 `chat|full|summary|turn`。
- 同一套投影代码要能被 daemon 和 Gateway 共用。`present` 目前在 `app/desktop/internal` 下，daemon 不能 import；轮次折叠、watch/compact 解析、计价和摘要投影（`TurnView` / `SessionView`、`Summarize`）都在共享包 [turnview](../pkg/turnview)，desktop 的 `model` 用类型别名消费折叠结果。daemon 的 `Read` 现在接受 `view=summary`（返回 `turns`）和 `view=turn` + `turn_key`（返回单个 turn 的 blocks）；网关的 `streamproto` 也支持同名视图，摘要走 `Message.Turns`，单轮走 `Message.Turn`。desktop 的渲染层改成只读摘要属于桌面 P2，不再是这里的协议前置。
- 摘要是限界窗口，历史要按 `Before` 往前翻页；`view=turn` 的按键读取不受窗口限制：`id:<TurnID>`（或裸 TurnID）会按需从本地 `conversation_events` / 网关存储里只读该轮，因此摘要页或通知里已经滚出窗口的轮次仍能展开。`n:<序号>` 只是某个窗口内的位置，没有持久身份，窗口外无法解析。本地用 `json_extract(event, '$.turn_id')` 表达式索引按轮查询；远端从存储向前分页直到收集齐该轮事件，跨页的轮次会拼接完整。
- **拓扑约束**：远端不能反过来「让 server 订阅内网 daemon」。daemon 必须主动 push 到 Gateway（现有 ingest），Gateway 落库，客户端再从 Gateway 订阅。所谓「App 和 server 对 daemon 的订阅是同一性质」，在 API 语义上成立，在连接方向上不成立。
- 节奏是服务端策略，不是协议分支：本机逐条或 16ms 合并；远端 100–200ms 合并、慢客户端跳过中间草稿只收下一份快照。

## 8. 远端同步

- Codex 原生会话在上次托管执行结束后又有更新时，上传沿用桌面端的状态判断，清除过期的托管状态，由 Gateway 根据原生状态与活跃时间判断。等待输入和超时仍保留原有语义。
- 缺图检查按轮次和附件 ID 使用现有索引。常驻 daemon 每检查 8 条就查看是否有新上传等待处理，有则记下下一条会话和轮次，下一轮从这里继续。单次同步和空闲检查仍遍历全量。
- 上传从「每 5s 扫一遍」改为「总线唤醒 + 200ms 合并 + 5s 上限」。200 条/批和 8MB 请求上限保持不变（[ingest.go](../gateway/ingest.go#L17)）。
- 失败保留在本地 outbox（已有 `outbox`、`result_outbox` 表），按现有退避重试；上传标记只在 Sink 接受后推进。
- 心跳 15s 不变（[uploader.go](../daemon/uploader.go#L111)）。机器信息、远端库存仍用现有周期，它们不是会话数据。
- 远端会话的读取仍是 Gateway 从存储读，不经过本机 daemon。本机 daemon 只负责把远端摘要和窗口缓存到本地，供桌面离线读取。

## 9. 托管会话是否继续写 `events.jsonl`

这是**独立决策**，不做也不影响第 4–8 节。

约束：

- worker 是独立进程，可以比 daemon 活得久。
- CLI、`SyncOnce`、`Local` 可以没有 daemon 运行（[daemon.go](../daemon/daemon.go#L179)）。
- `session` 包目前不依赖 SQLite；`Follow` 用字节 offset 游标。
- journal 是 append-only 的真相源、崩溃恢复源和重放源。

两条替代路径：

| 方案 | 形态 | 代价 |
| --- | --- | --- |
| worker 直写 SQLite | session → store/local 依赖倒置 | 多进程写同一库；schema、迁移、锁耦合；改 session 全包 |
| worker → daemon → SQLite | daemon 单写者 | daemon 崩溃时当前 turn 无落盘，需要 durable outbox + ack + 重放；本质是把 journal 换成另一种日志 |

**决定（2026-11-26）：保留 journal。** 三条理由：

1. 这次要解决的「50ms 轮询」已经由第 5 节的 fsnotify 解决，journal 不再是延迟的来源。去掉它换不来用户能感知的改进。
2. journal 是崩溃恢复和重放的唯一完整顺序源。daemon 单写者方案必须重新实现 durable outbox、ack 和重放，等于把 journal 换个名字，同时引入多进程写库或 daemon 成为单点的问题。
3. session 包目前不依赖 SQLite，CLI、`SyncOnce` 和 `Local` 能在没有 daemon 时工作；改存储会把这层依赖倒置扩散到整个包。

这条决策不阻塞 D1–D4，也不再作为待办保留。如果将来出现「journal 本身的 fsync/体积成为瓶颈」的实测数据，再按第 9 节的第二条路径单独立项，先双写和校验再切换。

## 10. 分期

| 阶段 | 内容 | 依赖 | 状态 |
| --- | --- | --- | --- |
| D1 | 变更总线 + 列表订阅 + 本机详情订阅；取消 75/500ms、列表 1s 与 `session watches` 1s 定时 | 无 | 已完成 |
| D2 | 托管 journal fsnotify；`followPoll` 降为 1s 兜底 | 无 | 已完成 |
| D3 | 上传由总线触发 + 合并；保留 30s 重试 | D1 | 已完成 |
| D4 | `turnview` 共享包（折叠规则、delta 合并、计价、摘要）；`summary` / `turn` 投影与 `streamproto.View` 扩展 | 无 | 已完成 |
| D5 | journal 取舍：保留（见第 9 节） | D2 的观测数据 | 已完成 |

D1–D3 均已完成，各自可以独立上线，也可以和桌面 P0 并行。D1 的列表订阅最终是「首条全量快照 + 按 key 增量 + 每分钟对齐」，而不是每次通知都重列全部会话；具体规则见 4.1，实测收益见 [性能与功耗](performance.md)。D4 已完成：`present.Detail`、`present.ApplyEvent`、窗口 delta 合并和计价都走 `turnview`；摘要投影（`TurnView` / `SessionView` / `Summarize`）已在同一包；daemon 的 `Read` 和网关的 `streamproto` 都支持 `summary` / `turn` 视图，wire 上的键与客户端自己折叠同一窗口得到的 `Turn.Key` 一致。D5 的结论是不动 journal，原因见第 9 节。

## 11. 风险

| 风险 | 处理 |
| --- | --- |
| 漏通知 | 1 分钟 stat 已知文件、5 分钟全量发现；fsnotify 错误/溢出立即全量；空转的 sync 必须便宜 |
| 惊群（一次写入唤醒所有订阅者） | 合并窗口 + 只发失效；订阅者按 key 过滤 |
| 慢订阅者内存增长 | channel 容量 1；dirty 有上限；溢出转全量 |
| fsnotify fd 上限 | journal 共用一个 watcher，按目录引用计数，只 watch 活动会话；采集器另有一个 watcher，每个目录只注册一次；daemon 启动时把 soft nofile 提到 65536（不超过 hard） |
| 发布早于提交导致读到旧状态 | 只在事务成功后发布；读路径按 revision 校验 |
| 锁竞争 | 按 conversation 分锁；快照缓存按 revision 失效 |
| revision 溢出 | uint64 足够；无需回绕处理 |
| 远端 NAT | 拓扑不变，daemon 始终是发起方 |

## 12. 验收

- 空闲 10 分钟：除每分钟的已知文件 stat 和每 5 分钟的全量发现外，daemon 没有周期性全量读；用计数器验证各轮询函数调用次数，并确认空转的 stat 不打开文件内容。
- 本机写入到订阅者收到 < 50ms（P95）；远端 < 1s（P95）。
- 在 turn 进行中 `kill -9` daemon 并重启：无丢失、无重复；订阅者重连后窗口正确。
- 100 个活动会话 + 4096 个被 watch 的路径：CPU 和 fd 在预算内。
- 慢客户端、断线重连、cursor 失效、目录被整体替换、文件被原子重写各走一遍。
- 远端 Gateway 断线 5 分钟后恢复：outbox 补齐，不重复上传。

## 13. 与桌面设计的关系

- 桌面 P0（跳动、终态漏推、队列抖动、发送状态）全部在客户端完成，不依赖本文。
- 桌面 P1 的轮次摘要和按 turn 分页依赖 D4 的共享投影；两者的数据结构在桌面文档第 2 节已经定下。
- D1/D2 上线后，桌面可以删掉「发送后 500ms 回读」这类补丁：写入即推送，客户端不需要靠轮询确认。
