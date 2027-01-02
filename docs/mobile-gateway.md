# 手机端与多端同步：网关优先

状态：Phase 0 已实现（网关 API + PWA）。日期：2026-11-16。补充 `design.md` 和 `driver-and-sync.md`。

目标：手机不运行 agent CLI，而是通过 HTTP 网关读取会话、发送消息、接收通知。网关是现有 `fleet` / `session` / `store` 的另一种传输，不新增同步链路。

## 1. 两种部署模式，一套代码

`oneagent serve` 同时支持两种接入方式，业务代码完全相同，只改配置：

| 模式 | 监听 | 传输安全 | 适用 |
|---|---|---|---|
| `tailnet` | `100.x.y.z:8787` 或 `127.0.0.1` + `tailscale serve` | Tailscale 自身加密，HTTP 即可；装 PWA 用后者拿 HTTPS | 个人自用、先跑通 |
| `public` | `:8787` 或反向代理后面 | 必须 `tls_cert`/`tls_key`，或明确 `trust_proxy = true` | 公网网关 |

切换空间放在 `[gateway]` 配置里，不在代码分支里：

```toml
[gateway]
listen = "127.0.0.1:8787"
mode = "tailnet"                 # tailnet | public
allow_machines = ["gpu-1"]       # 空 = 所有已上传的机器
tls_cert = ""                    # public 模式必需，或 trust_proxy = true
tls_key = ""
trust_proxy = false

[gateway.tokens]
# 每台设备单独执行 oneagent serve token，把输出填入对应的 secret。只读设备请去掉 control = true。
phone = { secret = "", control = true }
desktop = { secret = "", control = true }
macbook = { secret = "", ingest = true, machine = "macbook" }
```

`public` 模式启动时校验 TLS 或 `trust_proxy`，避免误把无鉴权/明文端口暴露到公网。

## 2. 数据流

```text
手机 PWA / 原生壳 / 桌面端
   │ Bearer token，HTTPS（public）或 tailnet（tailnet）
   ▼
oneagent serve ──────► Postgres
   ▲                       │ commands 表：send / run / cancel / archive
   │ HTTPS /v1/ingest      ▼
各机器 daemon（主动外连） ──► session.Manager → CLI
```

机器不需要数据库凭据，也不需要入站端口：daemon 配 `[upload]` 后把采集结果 POST 给网关，并从同一通道领取命令、回传结果。网关本身不跑 agent，也不需要和 agent 机器在同一网络。`public` 模式下放 VPS；`tailnet` 模式下放任意一台常开机器。

### 传输配置

Go 客户端的 `[upload]`、`[remote]` 和独立的 `[live_drafts]` 可分别设置以下选项。没有单独配置草稿地址时，草稿沿用上传连接的设置。

- `require_tls = true` 要求 `https://` 地址，实时连接使用 WSS。默认关闭以兼容已有的 HTTP 内网地址。使用 HTTPS 地址时始终走 TLS，自签证书可用 `ca` 指定。配置最终网关地址，客户端拒绝跨源重定向。
- `disable_compression = true` 关闭 HTTP 和 WebSocket 的字节压缩，保留历史续传和草稿增量。默认自动协商，不需要单独分发字典。

**历史续传。** Go daemon 重新连接或打开缓存中的会话时，在 `full` 订阅的 `resume` 中发送游标、首条消息 ID、条数和窗口摘要。网关在最近的有界窗口内核对游标和历史内容，匹配就返回 `resumed_from` 和缺失的事件。窗口超过 4,000 条、发生修订、游标失效或无法验证时，网关返回新的完整窗口。旧网关忽略 `resume` 后仍会发送初始页。摘要计算只用于一致性检查。

Web 和 Expo 客户端在 `watch` 中带 `checkpoint: true`，支持 `chat`、`full` 和默认视图。网关在正式历史帧中返回基于原始事件的 `checkpoint`。客户端把它和对应视图的历史一起保存，重连时作为 `resume` 发送。只缓存经过筛选的聊天消息也能续传。工具调用在断线期间结束时，默认视图用 `updates` 原位更新调用状态。订阅变更、清空或裁剪窗口后不能复用旧凭据。

Web 在当前登录期间最多保留 8 个未打开的历史窗口，刷新页面或退出后清除。移动端按连接、会话和视图隔离 SQLite 缓存，超过 200 条时只保留最后 200 条，丢弃对应的续传凭据。实时草稿只保存在内存中。

**实时草稿。** 源机与网关、网关与 Go、Web、Expo 客户端分别协商 `oneagent.session.zstd.v1` 或无字节压缩的 `oneagent.session.delta.v1`。每个订阅第一帧及之后每 32 帧发送带 `draft_seq` 的完整快照。追加帧用 `draft_base` 引用上一帧，`appends` 按之前的流顺序给出各自的新增文本。改写、换轮、增删流和清空均发送快照。基准失配时断开重订。网关保留可重建的完整草稿，后加入的设备可直接接收。未协商子协议的旧客户端继续使用 JSON 快照，可协商 permessage-deflate。终端数据流保持原样。

**字典压缩。** Go 客户端的 HTTP 请求和响应使用私有编码 `x-oneagent-zstd-v1`。客户端通过 `Accept-Encoding` 声明可接收的响应格式，收到网关的同名响应头后才压缩后续请求。上传前的心跳完成协商。仅支持 gzip 的网关沿用 gzip，没有声明的网关收到普通 JSON。WebSocket 使用二进制帧传输字典压缩结果，未压缩的消息仍为 JSON 文本。Zstd 只处理至少 256 B 且压缩后更小的载荷，限制编码前后的大小并校验帧校验和。每帧独立，窗口上限 1 MiB。[v1 字典](../pkg/gatewayhttp/session-v1.dict) 固定使用 ID 1，内容只含公开字段示例。更改字典必须使用新的协议版本和 ID。

Web 和移动端通过 `Accept: application/vnd.oneagent.session.zstd.v1, application/json` 协商会话 GET 响应。网关用同名媒体类型标记压缩体，避免浏览器自动处理私有的 `Content-Encoding`。旧网关返回普通 JSON 或由 Fetch 处理的 gzip。发送消息、控制命令和订阅请求继续使用 JSON。两个客户端共用[解码和合并逻辑](../shared/session-wire.ts)，检查帧大小、字典 ID、窗口和校验和。字典帧解码失败后，后续连接使用 JSON 增量，HTTP 改用普通 JSON。

TLS 保护到连接终止点的传输，网关可以读取正文。会话级加密仍处于[方案调研](session-sync-codecs.md)阶段。

## 3. API（Phase 0）

手机和 Web 的对话模式用 `view=summary&ordered=true&include_replies=true&tail=20` 读取首页和历史。响应中的 `ordered: true` 表明 `turns[].blocks` 按原顺序保留每次输入、插话、中间回复、最终回复、图片引用和通知。连续的工具调用和思考合为一个 `steps` 块，包含数量、类型、执行状态和可计算的耗时。展开时按 `turn_key` 请求 `view=turn`，只显示 `[from, to)` 对应的执行块，保留原来的正文和阅读位置。

历史翻页使用 `previous_cursor`，独立于实时订阅的 `next_cursor`。执行中用实时事件补齐最新消息，结束后刷新摘要。旧网关未返回 `ordered: true` 时客户端继续使用事件记录，避免用旧摘要中的预览替换正文。工具模式仍能读取完整事件。

常规 API 和原生客户端的 WebSocket 使用 `Authorization: Bearer <token>`。`/healthz` 可匿名访问。浏览器使用同源的 `/v1/stream/browser`，网关检查 Origin 和子协议，在 5 秒内只接收一条不超过 8 KiB 的认证文本帧 `{"token":"…"}`。认证通过后才允许订阅。URL 和子协议中均不包含令牌。反向代理须转发 WebSocket 升级头，并保留原始 Host。

| 方法与路径 | 作用 | 权限 |
|---|---|---|
| `GET /healthz` | 存活与模式 | 无 |
| `GET /v1/stream` | 原生客户端 WebSocket，使用 Bearer 认证 | read |
| `GET /v1/stream/browser` | 浏览器 WebSocket，使用首帧认证 | read |
| `GET /v1/sessions` | 列表，支持 `machine/engine/cwd/workspace/workspace_id/active/managed/archived/limit`；`limit=0` 表示全部 | read |
| `GET /v1/sessions/{ref}` | 单会话 | read |
| `GET /v1/sessions/{ref}/cost` | 该会话按网关注价表汇总的调用、token、缓存命中与费用 | read |
| `GET /v1/sessions/{ref}/events?view=summary` | `tail` 默认 20，最大可请求 50。开启 `ordered=true` 后每页最多 20 个完整轮次，从最新一轮向前按 512 KiB 的序列化行预算装页。单轮超出预算时单独返回，不截断正文。用 `previous_cursor` 作为下一次的 `before`，失效返回 409。仅传 `include_replies=true` 时额外保留旧客户端字段。两者都省略时使用旧版紧凑摘要 | read |
| `GET /v1/sessions/{ref}/events?view=turn&turn_key=…` | 按轮次的 `key` 返回单轮 `turn` 和完整消息块 | read |
| `GET /v1/sessions/{ref}/events` | transcript，`view=chat|full|raw`，`after`/`tail` 游标；`all=true` 忽略默认的 200 条上限 | read |
| `GET /v1/sessions/{ref}/file?path=…` | 只读预览会话工作目录内的一个文件；路径由源机器按会话 CWD 校验，文本最多 256 KiB，图片（png/jpeg/gif/webp）最多 8 MiB | read |
| `POST /v1/sessions/{ref}/turns/{turn_id}/result` | 读取轮次摘要、分页改动、单文件补丁、图片快照或已发布产物 | read |
| `GET /v1/sessions/{ref}/attachments/{id}` | 查看一条消息中的图片，支持 `thumbnail=true` | read |
| `POST /v1/attachments` | 为指定目标机上传图片，取得有时限的附件 ID | control |
| `POST /v1/machines/{machine}/directories` | 按层浏览目标机器允许的工作目录 | control |
| `GET /v1/machines/{machine}` | 该机器的 CLI、模型、技能 | read |
| `POST /v1/sessions/interactive` | 开启审批与问答，新建请求体与普通入口一致 | control |
| `POST /v1/sessions/{ref}/turns/{turn}/actions/{action}` | 响应当前托管轮次的审批或问题 | control |
| `POST /v1/sessions` | 新建会话（支持 `resume/fork/fork_at/name/workspace/worktree`） | control |
| `GET /v1/machines/{machine}/runs/{request_id}?engine=…` | 查询新建会话的接收结果 | control |
| `POST /v1/sessions/{ref}/messages` | 默认尝试并入当前轮。`queue=true` 或当前引擎无法接收时排队。`request_id` 只用于识别重试和查询回执 | control |
| `GET /v1/sessions/{ref}/messages/{request_id}` | 查询续聊的接收结果 | control |
| `GET /v1/sessions/{ref}/queue` | 读取排队顺序与可并入状态。加 `?controls=1` 时新版执行机返回 `{items, approval, active_turn?, approval_options?}`，旧版仍返回数组 | control |
| `POST /v1/sessions/{ref}/approval` | 执行机命令 v17。提交 `{managed_id, expected, mode}`，使用当前托管 ID 和已读策略。仅允许空闲会话切换到 `interactive` 或 `default`，不能解除禁用工具。返回 `{result: 实际策略}` | control |
| `POST /v1/sessions/{ref}/steer` | 并入正在运行的 turn | control |
| `POST /v1/sessions/{ref}/remove` | 删除排队消息 | control |
| `POST /v1/sessions/{ref}/cancel` | 取消当前轮 | control |
| `POST /v1/sessions/{ref}/stop` | 停止会话 | control |
| `POST /v1/sessions/{ref}/archive` | 归档/取消归档 | control |
| `POST /v1/sessions/{ref}/read` | 上报已读时间 `{"at": "..."}`；列表的 `read_at` 由它更新 | control |
| `POST /v1/sessions/read` | 批量上报 `{"marks": {"machine:engine:native_id": "..."}}`，桌面经 daemon 使用 | control |
| `POST /v1/ingest/heartbeat` | daemon 心跳 | ingest |
| `POST /v1/ingest/sessions` | 上传会话行和一批事件 | ingest |
| `POST /v1/ingest/sessions/delete` | 删除已消失的会话 | ingest |
| `POST /v1/ingest/machine` | 上传机器 CLI/模型信息 | ingest |
| `POST /v1/ingest/commands/claim` | 领取一条待执行命令 | ingest |
| `POST /v1/ingest/commands/{id}/finish` | 回传命令结果 | ingest |
| `GET /app/` | 内嵌的手机 PWA（静态文件，无 token） | 无 |
| `GET /` | 302 到 `/app/` | 无 |

`{ref}` 是 `machine:engine:native_id`，与 `store.Ref` 一致。托管会话也用它，不另设 ID 路由。PWA 本身不含数据，登录后仍需通过网关令牌认证。

`/v1/` 的 JSON 响应在客户端声明 `Accept-Encoding: gzip` 时压缩；完整 session 列表从约 1.3 MB 降到约 200 KB。Go 的 HTTP 客户端会自动协商并解压，其他客户端按常规处理即可。

写操作返回 `202 Accepted` 和命令结果；当前复用 `fleet.Dispatch`（最长 `fleet.Timeout`），后续改成“入队即返回 + 结果流”。

发消息的 body 是 `{"text": "...", "queue": false, "model": "...", "effort": "..."}`。`model`/`effort` 可省略；只有和会话当前值不同时才有必要带上，daemon 会把它们作为下一轮的设置变更。

手机为每次新建或续聊生成一个 `request_id`。查询回执时须使用提交时的控制令牌和目标机器。新建还需匹配引擎，仅适用于新会话，排除恢复与分叉。续聊还需匹配完整会话标识。两条查询均只读取已保存的命令结果，返回 `Cache-Control: no-store`。

回执中的 `state` 为 `pending`（仍在处理）、`accepted`（新建仅返回会话及轮次标识，续聊返回原始 `result`）、`rejected`（附 `failure`）或 `unknown`（无法确认）。接收结果和任务执行结果分开判断。`unknown` 不能证明请求未送达。手机只在用户明确选择继续时沿用原 ID、原参数和原附件顺序重试。旧网关没有对应接口、回执异常或暂时断网时，保留记录供稍后核对。

默认视图、聊天视图、折叠历史及轮次详情可在用户消息上附带 `user_display`，包括驱动解析的 `text`、有序 `parts` 和 `files`。折叠历史中的 `steers` 也沿用此字段。原始消息和游标保持不变，图片仍按会话和附件 ID 取回。旧网关省略该字段时，手机只对完整的 Codex 问答信封做兼容处理。

### 3.1 机器上传（`[upload]`）

没有数据库权限的机器（比如家里的 Mac）用网关上传。客户端实现在 `store/httpsink`，实现 `store.Sink` 和 `store.CommandSource`，daemon 的其他逻辑不变。

```toml
[upload]
url = "https://gateway.example.com:8443"   # 设了就优先于 [database]
token = "..."                               # 网关的 ingest 令牌
ca = "/path/to/gateway.pem"                 # 可选：自签证书
```

网关侧给每台机器单独发令牌，并绑定机器名：

```toml
[gateway.tokens]
macbook = { secret = "", ingest = true, machine = "macbook" }
```

- `ingest` 令牌只能调用上表的 `/v1/ingest/*`，不能读会话或发消息；`control` 令牌不能上传。
- `machine` 绑定后，令牌写入其他机器名会被 `403` 拒绝；`allow_machines` 同样生效。
- 上传按 `(machine, engine, native_id, file_offset, idx)` 幂等，断线重连可安全重试。
- 开启 `accept_commands` 后，daemon 用同一个令牌领取命令并 `finish`，不需要额外入站端口。
- 使用上传网关的机器连接会订阅[命令就绪通知](protocol.md#16-command跨机器扩展)。网关在命令入队后通知归属机器立即查队列。旧版本、断线、网关副本不同或单独配置 `live_drafts` 时仍可通过原来的两秒轮询领取。
- 手机将排队消息转入当前回合时，以命令回执为准，随后在后台刷新会话。

### 3.2 明确不在 Phase 0

- 图片/附件上传：`Images` 仍是目标机的本地路径。手机端需要对象存储和 daemon 下载，放 Phase 1。
- `Idempotency-Key`：弱网重试可能重复发送，Phase 1 再补。
- 多用户、设备配对、OIDC：Phase 0 是静态 token。
- 已读状态按会话存在网关（`session_reads`），同一网关下的设备共享；按用户隔离和置顶同步仍留到 Phase 2。

### 3.3 手机界面：PWA

`app/web/` 是 Svelte + Vite 的单页应用，构建产物写到 `gateway/webdist/`，由 `gateway/web.go` 用 `//go:embed` 打进二进制。一个 `oneagent serve` 同时提供 API 和界面，不需要单独的 web 服务器。

```bash
make build-web                # 使用 Node.js 24 和 npm 构建前端，再将它嵌入 ./oneagent

# 开发时：Vite 代理 /v1 到本地网关
./oneagent serve --listen 127.0.0.1:8787
npm --prefix app/web run dev       # http://localhost:5173/app/
```

- 网页端的令牌只保存在页面内存中，刷新、关闭页面或退出后需要重新登录。
- 列表、详情和任务总览共用一个 WebSocket。后台暂停，回到前台自动重连。旧网关或连接不可用时，列表每 8 秒、详情每 4 秒通过 HTTP 刷新。超过 8 个会话的任务总览沿用 HTTP 刷新。
- 对话/工具两个视图；agent 的 Markdown 先经 DOMPurify 再渲染，不信任模型输出。
- PWA 安装和 Web Push 需要安全上下文：用 `tailscale serve --bg https / http://127.0.0.1:8787`（或公网 TLS），不要直接用 `http://100.x`。
- 未构建 `app/web/` 时 `/app/` 返回 503 并提示构建命令，API 不受影响。

### 3.4 桌面端经本机 daemon 使用网关（`[remote]`）

桌面窗口不直连 Postgres，也不直接访问网关：它只连本机 daemon 的 unix socket
（`/fleet/*` 和已有的 `/conversation/*`）。daemon 对本地 session 直接读本机 SQLite，
对其他机器的 session 才通过网关取回，因此 CLI 和 app 共用同一个数据入口：

```toml
[remote]
accept_commands = true             # 本机是否接受命令；与网关客户端无关
url = "https://gateway.example.com:8443"
token = "..."                      # 网关的 control 令牌
ca = "/path/to/gateway.pem"        # 可选：自签证书
```

`daemon.Fleet` 使用 `gatewayclient`（`List`/`Read`/`Dispatch`）访问其他机器：

- 本地行立即返回；远端行来自后台刷新的缓存，网关慢或连不上时不会阻塞本地列表，
  首次列表的状态显示“网关同步中”，失败后显示“网关读取失败”并保留上次缓存。
- 发送、steer、删除排队消息、取消、停止、归档都复用手机的路由；daemon 知道
  `managed_id` 时直接带上，避免列表行过期后操作落到别的会话。
- 令牌只存在本机配置里；`[remote]` 不改变网关的鉴权模型，`control` 令牌仍然
  同时能读和写。

### 会话回调与跳转

桌面与网关通过 `engine.WatchNotice` 识别监听消息。实时消息保留原文并提供 `user_display.watch`。历史摘要的 `steers[].watch` 和详情的 `blocks[].watch` 携带目标会话、轮次、状态及多行错误，`after_reply` 保留回调与最终回复的先后关系。手机在正文里展示可点击的卡片。手机默认会话从事件的 `user_display.watch` 读取回调，旧网关可从原始通知文本识别。

`GET /v1/sessions/{ref}/resolve` 需要读取权限，返回一个可访问的会话。查询参数二选一。

- `watch` 只匹配来源机器上的托管会话 ID。手机可直接使用当前列表里唯一匹配的会话。
- `link` 由 driver 解析原生会话链接。桌面和网关共用定位规则，优先完整引用，再优先来源机器。目标不可见或有歧义时返回 404，不执行链接中的命令。

手机在服务确认撤回后把排队消息放回输入框，已有内容可切换回来。草稿和本机图片引用按登录隔离，使用 20 分钟内存缓存，不写入持久偏好。队列接口仅通过 `has_images` 标记附件，缺少本机图片时必须先提示再撤回。

### 消息搜索

手机默认通过 `GET /v1/sessions/search` 搜索会话信息。选中「消息内容」后使用只读权限调用
`POST /v1/messages/search`，JSON 请求体包含 `q`（去除首尾空白后 1–512 字节），可选 `machine`、`engine` 和 `after`。
关键词按字面匹配，放在请求体中。响应标记为 `no-store`。

网关只搜索允许机器上已同步、未归档、未移交且在会话列表范围内的用户与助手正文，剔除用户消息前的任务上下文。
按事件入库 ID 倒序，每页最多 30 条。每条 `hits` 元素包含 `session`、`role`、`ts`、字符串 `id` 和
`before`、`match`、`after` 三段纯文本，保留首次命中及前后最多 160、320 个字符。
将非空 `next_cursor` 传入下一次查询的 `after`。预览用命中事件的 `id` 作为该会话历史的 `before`，
只取前文，不写已读。移动端不持久化命中片段。

### 远端目录浏览

`POST /v1/machines/{machine}/directories` 只接受控制令牌和允许的机器，目标 daemon 需开启 `[remote].accept_commands`。请求体为 `{"path":"","after":""}`。空路径返回允许的绝对根目录列表，其他路径返回该层的子目录名。响应为 `{path, parent, entries, next?}`，根目录的 parent 为空。按名称排序，每页最多 64 条，下一页将 next 原样作为 after。路径走请求体，响应标记 no-store，命令结果在请求结束后按临时结果清理。

默认只浏览运行 daemon 的用户主目录。在目标机器的 `[remote]` 中设置 `browse_roots = ["~/code", "/data/projects"]` 可替换默认范围，空数组关闭浏览，修改后重启 daemon。目录必须已存在，配置的根目录在加载时解析为物理路径，运行中替换为符号链接不会扩大权限，不允许文件系统根目录。隐藏目录、符号链接子目录、`[collect].exclude_dirs` 中的目录不会列出。工作空间注册不会增加浏览权限。此范围仅控制目录枚举，原有手动指定运行目录规则不变。

## 4. 鉴权与授权

Phase 0：

- 每个设备一个随机 token（至少 32 字节），`Authorization: Bearer`。
- `control` 令牌才能调用写接口；只读令牌调用返回 `403`。
- `ingest` 令牌只能上传和领取命令，可选 `machine` 绑定到一台机器。
- `allow_machines` 同时约束读和写；为空表示所有机器。
- 比较用 `crypto/subtle.ConstantTimeCompare`，不记录 token 明文。
- `public` 模式必须 TLS（网关自己终止，或明确声明反向代理已终止）。

Phase 1 之后：

- 桌面/CLI 展示二维码配对，手机换短期 access token + 长期 refresh token。
- 设备级吊销、按机器 scope、命令审计（谁、哪台设备、哪台机器、什么操作）。
- 推送内容只带 `session_id` 和原因，不带对话正文。

## 5. 多端同步的后续步骤

现有数据链路已经够用：事件按 `(machine, engine, native_id, file_offset, idx)` 幂等，`sessions` 行由 daemon 上传。手机端需要的增量能力：

1. **变更流**：给 `sessions` 增加统一 `changes(seq bigserial, ...)`，或给会话行加 `seq`，让手机保存 `last_seq` 后增量拉取；不要依赖 `updated_at` 比较。
2. **客户端缓存**：手机本地保存会话行 + 事件游标，断线重连按游标补齐后再渲染。
3. **每用户状态**：`read_at` 已上移到网关（一张 `session_reads` 表，同一网关的设备共享，尚无用户维度）；置顶、草稿仍需按 `(user, session)` 存储。
4. **附件**：`POST /v1/uploads` + 对象存储，`store.Command` 携带附件 ID 和签名 URL，daemon 执行前落盘，跑完清理；命令版本升到 4。
5. **幂等键**：`store.Command.IdempotencyKey` + `commands` 表唯一索引。

## 6. 代码结构与分层

```text
app/cli/serve.go            命令入口：读配置、开 store、起 http.Server、优雅退出
gateway/                HTTP 传输：路由、鉴权、JSON 编解码、错误映射
  gateway.go
  ingest.go             机器上传、命令领取/回传
  web.go                内嵌并服务 /app/ 下的 PWA
app/web/                    手机客户端源码（Svelte + Vite）
  src/lib/api.ts        唯一 API 入口，负责 Bearer 和错误解析
gateway/webdist/        npm run build 的产物，构建时内嵌
pkg/fleet/                  继续负责跨机读取和命令下发
store/                  不变；gateway 只依赖 store.Store
store/httpsink/         daemon 侧的 HTTP Sink，实现 store.Sink + CommandSource
pkg/gatewayclient/          daemon 侧的网关客户端，实现 fleet.List/Read/Dispatch 的等价操作
```

约束：

- `gateway` 只调用 `fleet` 和 `store`，不读 `os.Args`、不打印、不 `os.Exit`。
- 不修改 `store` 接口；Phase 1 的变更流作为可选接口追加。
- 手机端和 CLI/桌面看到同一份事实，不新增第二种协议。
- `tailnet` 与 `public` 的差异只在配置和启动校验，不在 handler 里分支。

## 7. 分期

| 阶段 | 内容 | 验收 |
|---|---|---|
| Phase 0 | `oneagent serve` + 静态 token + list/get/events/send/create/cancel/archive + `/v1/ingest` + 内嵌 PWA + 桌面端 `[remote]` 客户端 | 手机浏览器通过 tailnet 读取并发送消息；无数据库权限的机器经网关上传；桌面无数据库凭据也能看异机 session |
| Phase 1 | 附件上传、幂等键、SSE 流、推送、`changes` 变更流 | 手机断网重连不丢消息、不重复发送 |
| Phase 2 | 设备配对、服务端已读状态、审计 | 手机和桌面已读/置顶一致 |
| Phase 3 | 公网多用户、配额、限流、对象存储运维 | 可对外开放 |

## 8. 安全底线

- 永不把 Postgres 暴露给手机；网关是唯一入口。
- `accept_commands` 保持默认关闭；开启的机器必须显式列入 `allow_machines`。
- `public` 模式不允许无 token 启动；启动日志只打印令牌数量，不打印 secret。
- 网关只绑定配置的地址，不要默认 `0.0.0.0`。
- 传输层由 TLS 或 tailnet 保证；应用层 token 始终保留，作为第二道门。
