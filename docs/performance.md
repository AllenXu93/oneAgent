# 性能与功耗

daemon 常驻运行，性能问题直接表现为耗电。本文记录测量方法、已定位的热点和已经做过的优化，避免同类问题反复出现。

## 先说结论

1. **用本机架构构建。** oneAgent 是纯 Go 项目，不依赖 cgo，没有理由让 daemon 跑在 Rosetta 下。x86_64 二进制在 Apple Silicon 上每个系统调用都要翻译；本机的 Go 工具链本身就是 x86_64，不带 `GOARCH=arm64` 的构建默认就落到 Rosetta 下。
2. **列表构建是常驻热点，所以只重建变了的行。** 打开桌面窗口时 daemon 会持续推送列表。全量构建要列出全部会话、校正活动时间、解析工作区，会话数越多越贵；现在通知里带上发生变化的 key，feed 只读这些 session（`scopeFrom` → `localRowsFor`）。只有没有 key 的列表通知（`PublishList`）才全量重建。
3. **没有 key 的列表通知最贵，发之前先问“本机的列表真的变了吗”。** 远端网关推送列表时曾经也发本机列表通知，网关每几秒推一次，桌面窗口就一直全量重建；这条通知删掉后，同样的负载从 27% CPU 降到 5%。
4. **单次构建的频率要有上限。** 持续输出时 CLI 每写一行都会触发一次变更通知，合并通知必须同时有“安静期”和“最长等待”两个边界，否则要么推送过密，要么一直等不到安静期而饥饿。
5. **桌面 App 是本机剩下的最大耗电项，先确认它跑在本机架构上。** 跟随一个持续输出的会话时，App 的 CPU 是 daemon 的十倍以上；如果它还是 x86_64 构建，每一帧绘制都还要经过 Rosetta，这部分开销和 daemon 无关，优化 daemon 也降不下来。

## 测量方法

### CPU 时间

```bash
# 采样一段时间内进程消耗的 CPU 时间，比看瞬时 %CPU 稳定
ps -o time= -p <daemon pid>
```

空闲基线：原生 daemon 在 3000+ 会话、没有窗口连接时约 **0.18% CPU**（45 秒 0.08 秒 CPU 时间）。

### pprof

daemon 内置 pprof，只有显式设置环境变量时才监听，而且只接受回环地址：

```bash
ONEAGENT_PPROF=127.0.0.1:6060 oneagent daemon ...

go tool pprof -top -cum /path/to/oneagent http://127.0.0.1:6060/debug/pprof/profile?seconds=20
```

不要在生产环境的公网地址上开启；地址不是回环会直接拒绝启动监听。

### 受控负载

用一个隔离的 state 目录和伪造的会话目录启动 daemon，制造 300 个会话，让其中一个以 40 行/秒持续追加，同时用 `curl` 挂上 `/fleet/follow` 和 `/conversation/follow`。比较“空闲”和“持续输出”两个窗口的 CPU 时间差。这样测出来的数字可以复现，也不会碰真实历史。

### 日志

daemon 写出的日志行都带 `2006-01-02 15:04:05` 前缀，长耗时任务会打印 `took`。没有时间戳时无法从历史日志推断频率，排查性能问题前先看时间戳。

## 已经做过的优化

| 改动 | 原因 |
| --- | --- |
| 原生 arm64 构建 | 消除 Rosetta 翻译开销，daemon 和桌面 App 都适用 |
| `feedListMax` 上限 | 列表合并原本只等 150ms 安静期；持续输出时通知不断，安静期永远等不到，推送被无限推迟。现在最多等 1 秒就发一次 |
| 一次 `ListMerged` | 列表构建原本分“活跃 + 归档”两次读取，每次都要扫全表并解析工作区；改为一次读回全部，由窗口自己隐藏归档行 |
| session 元数据缓存 | 每个受管会话的 `metadata.json` 原本每秒重新读取、解析一遍；现在用文件 stat 判断是否变化，只有活跃/排队中的会话不走缓存 |
| `LastEvents` 单个只读事务 | 列表要给每个近期会话查一次最新事件时间。逐条查询每次都要重新拿 WAL 共享锁；改成一个只读事务后同一批查询只加一次锁 |
| `sessions_list` 部分索引 | `ListSessions` 的 `WHERE ... ORDER BY updated DESC` 原本要全表扫描再排序；部分索引直接按顺序给出要展示的行 |
| 带时间戳的日志 | 让“多久发生一次”可以从日志里读出来 |
| 内置 pprof | 用 `sample` 无法符号化 Rosetta 下的二进制，纯 Go 的 pprof 不受影响 |
| 增量列表构建 | 收集一次提交只改变一行，却要重列 3000+ 行。`scopeFrom` 把通知里的 key 映射到 session ref，只读这些行；未知 key 只有在它确实会出现在列表里时才退回全量 |
| 网关列表回声不再发布本机列表通知 | `applyGatewayList` 每收到一条远端列表就 `PublishList()`；网关每几秒推一次，桌面窗口因此每几秒全量重建一次。远端行本来走 `remoteFeed` 自己的唤醒 |
| 网关兜底刷新只在分组变化时重建本机列表 | 网关不能推送时每 15 秒轮询一次列表，`refreshRemote` 每次都 `PublishList()`；远端行有自己的唤醒，只有工作空间分组变了才会改变本机行的分组 |
| 会话 ID 也参与通知映射 | 托管会话的列表 key 是会话 ID（第一次 run 的 ID），而运行中 `notifyConversation` 发布的是同一个会话 ID；feed 原先只认 `engine:native` 和当前 run ID，认不出就退回全量，结果每 2 秒重建一次整张列表 |
| 旧 run 的 ID 也解析到会话行 | 一个会话可以有多条 run，列表行跟的是最新一条，而 `recordManaged` 每轮都会替旧 run 再发布一次它自己的 ID。feed 认不出这个 ID 就退回全量，真实库上滚出过每 2 秒一次。现在没命中的 key 先经 manager 解析成 session，再按 `engine:native` 找回已经发送过的行；`recordManaged` 本身也只记录、发布每个会话最新的 run |
| fsnotify 只 watch 计划内的目录 | macOS 上 `Add(dir)` 会为目录里每个文件再开一个 vnode watch。agy 的 `brain` 有 8000+ 目录、7000+ 文件，启动时先挂满 watch 才开始采集，看起来像“采集卡住”。`SessionWatchPlan.Relevant` 按目录前缀裁掉不可能有会话的子树 |
| codex 元数据刷新节流 | `state_*.sqlite` 和 `sqlite/*.db` 在 app-server 运行时持续写 WAL，每次写都重读元数据。现在每个 root 最多 5 秒刷新一次标题和项目 |
| 回收快照节流 | 托管会话每追加一次都触发一次 `snapshot` 对账；现在只有原生 tip 变了且距上次超过 10 秒才重建 |
| 实时增量按 33ms 合并 | 每次重绘都会重建整个窗口（包括 2856 行的侧栏），x86_64 下实测 7.4ms/帧，按 60fps 重绘就是 45% CPU；现在流式文本最多每 33ms 合并成一帧，仍然读作实时 |

同一套受控负载（300 会话、单会话 40 行/秒，含 pprof 采样开销）下，40 秒窗口的 CPU 时间从 **2.41 秒降到 2.15 秒**，那是第一轮优化的数字。真实库（2856 行、桌面窗口跟随本地 feed、一个会话持续输出）60 秒窗口：**27.24% → 4.2%**（2.53 秒样本 / 60 秒）；同一窗口里桌面 App 是 43.4%，所以剩下的最大项已经不在 daemon 里。翻历史时的 `ReadEarlier`（SQLite 读页）只在用户滚动时发生。

排查方法上有一条经验：在 `scopeFrom` 的每个全量分支打印原因（key 数量、未知 key 的具体值、空 key），同时给 `Bus.PublishList` 打印调用方文件行号。`followLocalRows` 里 `localRowsFor` 只有 0.02 秒、`localRows` 有 5.8 秒，就是这个办法定位到“全量重建每几秒被远端列表回声触发”的；之后剩下的全量重建全是同一个 `unknown listable key <run ID>`，顺着这个 ID 才发现列表 key、当前 run ID 和会话 ID 是三套名字，而一个会话又可以有多条 run 轮流发布。

## 仍然存在的热点

- **跟随输出时，桌面 App 比 daemon 贵一个数量级。** 2026-11-28 实测：App 看着一个持续输出的会话，40 分钟累计 16 分钟 CPU（平均约 39%），60 秒窗口 43%；同一时间 daemon 是 4.2%。原因是**一帧就是整窗重建**：`internal/view/frame_bench_test.go` 的基准里，2856 行的侧栏在 x86_64 下 7.4ms/帧、arm64 4.4ms/帧（50 行 1.4ms），按显示帧 60fps 重绘正好是 40%～45%。现在实时增量最多每 33ms 合并成一帧（30fps），按 arm64 计算约 13%。侧栏每帧还会重建整棵树（`tree.BuildWithWorkspaces` 约 2.3ms，另加过滤和 GC），缓存它可以再降一截，但要覆盖所有影响树的输入，暂未做。窗口被其他窗口遮住时 AppKit 会跳过绘制，测 App 的功耗要让窗口可见；列表里只要有一个运行中的会话就会画 spinner，spinner 每 75 毫秒请求一次重绘（只重绘、不重建视图）。
- **本机的 Go 工具链本身是 x86_64。** `go env GOHOSTARCH` 是 `amd64`（工具链二进制在 Rosetta 下运行），所以不带 `GOARCH` 的构建产物一律是 x86_64——此前 daemon 和 App 都因此跑在 Rosetta 下。构建时必须显式给 `GOARCH=arm64`，或者装一份 arm64 的 Go。
- **全量构建仍然是每分钟一次的对齐成本。** 增量构建覆盖了逐条变更，但一分钟的兜底对齐（以及没有 key 的列表通知）仍会重列全部会话；真实库 3000+ 会话时每次约几十毫秒。减少 `sessionColumns` 里的 `json_extract`（把项目字段固化成列）还能继续降低单行成本。
- **首次连接的全量快照。** 每个新窗口的第一帧包含所有行（真实库约 2 MB）。这是协议的一部分，重连频繁时值得注意。
- **`machine info` 每 10 分钟跑一次。** 它会探测所有 CLI、列出模型并扫描 skills，受控环境里墙钟时间 4.6 秒（真实机器上更长）。CPU 占用不高，但会周期性拉起子进程。模型和 skills 变化很慢，周期可以调大。
- **启动时的 store open。** 平时约 0.3 秒；如果上次退出不干净、WAL 需要恢复，1.6 GB 的库会涨到十几秒。这段时间 daemon 还要追赶采集，会明显拉高开机后一分钟的平均功耗。
- **持续输出时的 SQLite 写入。** modernc 的纯 Go SQLite 每次提交都要走一遍 VDBE 和 WAL 锁，40 行/秒的追加约消耗 2 秒 CPU/40 秒。这是采集通路的固有成本，只有批量更大或减少提交次数才能继续下降。

## 构建时注意

```bash
# daemon / CLI：本机架构
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -o oneagent ./cmd/oneagent

# 确认没有落到 Rosetta
file ./oneagent        # 期望：Mach-O 64-bit executable arm64
```

`GOARCH=arm64` 不能省：本机的 Go 工具链是 x86_64 的（`go env GOHOSTARCH` 返回 `amd64`），不带它的构建产物默认就是 x86_64。也可以装一份 arm64 的 Go 从根上解决。

桌面 App 在 `app/desktop` 下是独立 module，有自己的工具链要求，构建时要带同样的架构：

```bash
cd app/desktop
GOTOOLCHAIN=auto GOARCH=arm64 go tool mygo build   # 产物在 build/darwin-arm64
```

构建产物目录名（如 `build/darwin-arm64`）要和 `file` 的结果一致。装好后可以用 `sysctl -n sysctl.proc_translated` 或活动监视器的“种类”列确认进程没有被翻译。
