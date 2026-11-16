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

[gateway.tokens]                 # 每个设备一个令牌；control 才能改状态
phone = { secret = "...", control = true }
desktop = { secret = "...", control = true }
```

`public` 模式启动时校验 TLS 或 `trust_proxy`，避免误把无鉴权/明文端口暴露到公网。

## 2. 数据流

```text
手机 PWA / 原生壳
   │ Bearer token，HTTPS（public）或 tailnet（tailnet）
   ▼
oneagent serve
   │ 复用 fleet / store，不做业务逻辑
   ▼
Postgres ──────► 各机器的 daemon（主动外连）
                     │ commands 表：send / run / cancel / archive
                     ▼
                  session.Manager → CLI
```

网关本身不跑 agent，也不需要和 agent 机器在同一网络。`public` 模式下放 VPS；`tailnet` 模式下放任意一台常开机器。

## 3. API（Phase 0）

所有接口都要求 `Authorization: Bearer <token>`（`/healthz` 除外）。

| 方法与路径 | 作用 | 权限 |
|---|---|---|
| `GET /healthz` | 存活与模式 | 无 |
| `GET /v1/sessions` | 列表，支持 `machine/engine/cwd/workspace/active/managed/archived/limit` | read |
| `GET /v1/sessions/{ref}` | 单会话 | read |
| `GET /v1/sessions/{ref}/events` | transcript，`view=chat|full|raw`，`after`/`tail` 游标 | read |
| `GET /v1/machines/{machine}` | 该机器的 CLI、模型、技能 | read |
| `POST /v1/sessions` | 新建会话 | control |
| `POST /v1/sessions/{ref}/messages` | 发送、steer 或 queue | control |
| `POST /v1/sessions/{ref}/cancel` | 取消当前轮 | control |
| `POST /v1/sessions/{ref}/stop` | 停止会话 | control |
| `POST /v1/sessions/{ref}/archive` | 归档/取消归档 | control |
| `GET /app/` | 内嵌的手机 PWA（静态文件，无 token） | 无 |
| `GET /` | 302 到 `/app/` | 无 |

`{ref}` 是 `machine:engine:native_id`，与 `store.Ref` 一致。托管会话也用它，不另设 ID 路由。PWA 本身不含数据，登录后的每个 API 请求仍要 Bearer token。

写操作返回 `202 Accepted` 和命令结果；当前复用 `fleet.Dispatch`（最长 `fleet.Timeout`），后续改成“入队即返回 + 结果流”。

### 3.1 明确不在 Phase 0

- 图片/附件上传：`Images` 仍是目标机的本地路径。手机端需要对象存储和 daemon 下载，放 Phase 1。
- `Idempotency-Key`：弱网重试可能重复发送，Phase 1 再补。
- SSE/WebSocket：Phase 0 用轮询 `events?after=`；Phase 1 加增量变更流。
- 多用户、设备配对、OIDC：Phase 0 是静态 token。
- 已读/置顶同步：仍在桌面端本地，Phase 2 上移服务端。

### 3.2 手机界面：PWA

`web/` 是 Svelte + Vite 的单页应用，构建产物写到 `gateway/webdist/`，由 `gateway/web.go` 用 `//go:embed` 打进二进制。一个 `oneagent serve` 同时提供 API 和界面，不需要单独的 web 服务器。

```bash
npm --prefix web install
npm --prefix web run build     # 生成 gateway/webdist/，再编译 Go 即可内嵌
go build ./...

# 开发时：Vite 代理 /v1 到本地网关
oneagent serve --listen 127.0.0.1:8787
npm --prefix web run dev       # http://localhost:5173/app/
```

- 首次打开输入 `[gateway.tokens]` 里的令牌，存在 `localStorage`；退出即清除。
- 会话列表每 8 秒刷新，会话详情每 4 秒拉一次 `events?tail=200`；切到后台暂停。
- 对话/工具两个视图；agent 的 Markdown 先经 DOMPurify 再渲染，不信任模型输出。
- PWA 安装和 Web Push 需要安全上下文：用 `tailscale serve --bg https / http://127.0.0.1:8787`（或公网 TLS），不要直接用 `http://100.x`。
- 未构建 `web/` 时 `/app/` 返回 503 并提示构建命令，API 不受影响。

## 4. 鉴权与授权

Phase 0：

- 每个设备一个随机 token（至少 32 字节），`Authorization: Bearer`。
- `control` 令牌才能调用写接口；只读令牌调用返回 `403`。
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
3. **每用户状态**：`read_at`、置顶、草稿上移到服务端，按 `(user, session)` 存储。
4. **附件**：`POST /v1/uploads` + 对象存储，`store.Command` 携带附件 ID 和签名 URL，daemon 执行前落盘，跑完清理；命令版本升到 4。
5. **幂等键**：`store.Command.IdempotencyKey` + `commands` 表唯一索引。

## 6. 代码结构与分层

```text
cli/serve.go            命令入口：读配置、开 store、起 http.Server、优雅退出
gateway/                HTTP 传输：路由、鉴权、JSON 编解码、错误映射
  gateway.go
  web.go                内嵌并服务 /app/ 下的 PWA
web/                    手机客户端源码（Svelte + Vite）
  src/lib/api.ts        唯一 API 入口，负责 Bearer 和错误解析
gateway/webdist/        npm run build 的产物，构建时内嵌
fleet/                  继续负责跨机读取和命令下发
store/                  不变；gateway 只依赖 store.Store
```

约束：

- `gateway` 只调用 `fleet` 和 `store`，不读 `os.Args`、不打印、不 `os.Exit`。
- 不修改 `store` 接口；Phase 1 的变更流作为可选接口追加。
- 手机端和 CLI/桌面看到同一份事实，不新增第二种协议。
- `tailnet` 与 `public` 的差异只在配置和启动校验，不在 handler 里分支。

## 7. 分期

| 阶段 | 内容 | 验收 |
|---|---|---|
| Phase 0 | `oneagent serve` + 静态 token + list/get/events/send/create/cancel/archive + 内嵌 PWA | 手机浏览器通过 tailnet 读取并发送消息 |
| Phase 1 | 附件上传、幂等键、SSE 流、推送、`changes` 变更流 | 手机断网重连不丢消息、不重复发送 |
| Phase 2 | 设备配对、服务端已读状态、审计、桌面端改用同一 API | 手机和桌面已读/置顶一致 |
| Phase 3 | 公网多用户、配额、限流、对象存储运维 | 可对外开放 |

## 8. 安全底线

- 永不把 Postgres 暴露给手机；网关是唯一入口。
- `accept_commands` 保持默认关闭；开启的机器必须显式列入 `allow_machines`。
- `public` 模式不允许无 token 启动；启动日志只打印令牌数量，不打印 secret。
- 网关只绑定配置的地址，不要默认 `0.0.0.0`。
- 传输层由 TLS 或 tailnet 保证；应用层 token 始终保留，作为第二道门。
