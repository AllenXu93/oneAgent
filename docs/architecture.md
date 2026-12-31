# 架构与模块规范

这份文档说明仓库的分层、包的职责、接口和类型放在哪里，以及每个模块的代码规范。
协议细节见 [protocol.md](protocol.md)，驱动与同步的取舍见 [driver-and-sync.md](driver-and-sync.md)，
各模块的具体指引见 [modules/](modules/README.md)。

## 仓库目录

| 路径 | 放什么 |
| --- | --- |
| `cmd/oneagent/` | Go 可执行入口，运行 `make build` 即可编译 |
| `app/` | `cli` 命令和输出、`desktop` 桌面端、`mobile` 手机端、`web` 网页端和 `agent-bot` 助手 |
| `engine/`、`session/`、`daemon/` | Agent 驱动、会话 SDK、本机服务 |
| `config/`、`store/`、`gateway/` | 配置、持久化、远程网关和内嵌网页产物 |
| `pkg/` | 可复用的 Go 包，如 `daemonclient`、`turnview`、`workspace`。每个包按职责命名，保持独立导入 |
| `internal/`、`shared/` | 仓库内部实现和测试辅助工具，以及 Go、Web、手机端共用的协议样本和模板 |
| `docs/`、`scripts/` | 项目文档、构建检查和开发脚本 |

从发布前的源码迁移到 v0.0.1 时，直接引用辅助包的 Go 项目需在模块路径后加 `pkg/`，例如 `github.com/AllenXu93/oneAgent/pkg/daemonclient`。命令解析包移至 `app/cli`。上表六个根级 Go 包和 `cmd/oneagent` 的导入路径保持不变。下文用包名指代模块。

## 1. 不变量

以下几条在任何改动中都不能破坏：

1. **依赖只能向下。** 入口 → 能力 → 数据 → 驱动。低层不 import 高层，能力层不 import `cli`。
2. **库不接管进程。** 不读 `os.Args`、不用 `flag`、不打印到 stdout/stderr、不调用 `os.Exit`。
   需要输出时接收 `io.Writer` 或回调。唯一例外是 `session/serve.go` 的 worker 自举。
3. **能力放在可 import 的包。** 外部项目（Senate 等）直接 import `session`、`daemon`、`engine`。
   能力不放进 `internal/`；`internal/` 只放测试替身、测试夹具、测试等待缩放和进程入口胶水。
4. **一个事实只有一个归属。** 会话内容归 store，会话执行归 session，CLI 差异归 engine。
   跨包传递用共享类型，不在两边各定义一份。
5. **公开类型是契约。** 带 JSON 标签的结构就是 CLI `--json`、daemon socket、gateway API 的响应。
   改字段等于改协议，要同时更新文档和客户端。

### 改动范围与收敛

开发和评审共用以下判断。小改动用需求和已有测试说明即可。涉及多个模块、持久化或协议变更时，在对应设计文档中维护行为约定，区分目标与已验证的现状。

1. **先定验收范围。** 从用户能观察到的结果出发，明确触发条件、预期结果、必须保留的既有行为和本次不处理的情况。逐项区分需求、保障这些行为所需的防护、可独立交付的改进。最后一类单独记录。
2. **用证据决定是否修。** 缺陷应能指出可达的调用路径、违反的约定和具体影响。优先用失败用例复现。权限、数据丢失和并发风险也可用完整的代码路径或事件顺序证明。只有假设时，说明如何验证，避免先加永久分支。
3. **遇到重复修补，先检查模型。** 同一问题反复出现、多个入口都在裁决同一状态，或每加一个分支就要同步修改多套后端时，先列出最小冲突场景，再按下表选择改动位置。

| 观察到的现象 | 优先检查与处理 |
| --- | --- |
| 两个应同时存在的结果互相覆盖 | 检查主键能否区分对象、版本和引用。分别说明谁可以更新引用、谁可以删除内容。 |
| 重放、乱序或补传会改变无关结果 | 指定每个事实的写入方和版本比较范围。让重试幂等，区分缺失、暂不可用和明确撤销。 |
| 多个后端和测试替身各自推断业务状态 | 让能力层统一决定业务行为。存储层负责约束、事务和并发写入，共用同一组行为用例验证各实现。 |
| 为旧数据增加新的在线兼容路径 | 核对已发布协议、存量数据和混跑需求。能一次迁移的集中迁移。持续兼容要说明适用版本和退出条件。开发轮次本身不能证明已部署。 |
| 只能凭相似度猜测归属、版本或授权 | 保留可验证的数据，给出缺失、冲突或不可用状态。不得猜测授权或覆盖已有可靠结果。 |

**交付前看累计差异。** 对照任务基线检查新增的表、状态、兼容分支和跨模块改动。每项应能对应到验收行为或有证据的风险。移除本次引入且已被替代的路径，保留独立的行为断言。测试层次见 [测试规范](#6-测试规范)。

**何时结束复审。** 约定场景已验证、已知回归已处理且没有新的范围内风险时结束。发现同一根因的新例子，优先补充原有用例。额外设想单列，避免把每轮评审建议自动变成新的产品承诺。

## 2. 分层与包清单

```text
入口     cmd/oneagent, app/cli, app/desktop       只解析参数/事件，调用下面的包
           │
能力     session     托管会话、worker、队列、结果
         daemon      本机后台服务：采集、上传、会话查询与命令
         daemonclient  本机 daemon 的客户端；不依赖服务端
         daemonctl   daemon 的状态目录锁与分离启动
         fleet       经共享数据库访问其他机器
         gateway     手机/远端 HTTP 与 WebSocket 网关
         gatewayclient  gateway 的 Go 客户端
         clis        CLI 安装、升级、模型、用量
         workspace   工作区注册表、worktree
         memory      本机项目记忆的管理、提取与检索
         workitem    本地事项的上报校验、归属、去重、汇总与检索
         workinstruction  个人指令的生成、预览与受管段更新
         collect     原生会话文件发现与解析
           │
数据     store       接口与共享类型；store/local（SQLite）；store/postgres
         turnresult, turnview, turnreview, handoff, journalwatch
           │
驱动     engine      Driver 注册表、消息解析、模型与原生会话读取
         pricing, streamproto, terminal
```

| 包 | 职责 | 不该做的事 |
| --- | --- | --- |
| `cli` | 命令行入口：解析 flag、调用能力包、格式化输出 | 业务规则、直接读写数据库 |
| `session` | 托管会话生命周期、worker 进程、队列、事件日志、结果持久化 | 采集别人的原生文件 |
| `daemon` | 本机服务：socket、采集器、上传器、会话/工作区/终端 API | 解析具体 CLI 的输出格式 |
| `daemonapi` | daemon 的线上契约：请求/响应类型和 JSON 标签 | 实现、I/O、业务规则 |
| `daemonclient` | 调用本机 daemon 的客户端、连接与启动逻辑 | import `daemon` 服务端、业务规则 |
| `daemonctl` | 状态目录锁、daemon 参数与分离启动 | 业务状态、网络 |
| `engine` | 每个 CLI 的驱动：启动、恢复、解析、压缩、配额 | 依赖数据库、读配置目录 |
| `store` | `Sink`/`Reader` 等接口与跨实现类型 | 具体 SQL、驱动细节 |
| `store/local` / `store/postgres` | 两个 `store` 实现 | 业务编排 |
| `fleet` | 跨机器列表、读取、下发命令 | 启动本机 daemon |
| `gatewayhttp` | 网关客户端和上传器共用的 HTTP 传输、TLS 策略和压缩协商 | 依赖业务类型、读取业务配置 |
| `gateway` / `gatewayclient` | 远端协议的服务端与客户端 | 直接访问 SQLite |
| `collect` | 发现并增量解析原生会话文件 | 写数据库、发通知 |
| `memory` | 本机项目与全局记忆、上下文预算、异步分类与整理 | 历史采集、跨机同步 |
| `workspace` | 工作区注册、路径解析、worktree | 渲染、网络 |
| `workitem` | 基于 `store.WorkRepository` 核对回执、关联与检索事项 | 直接访问 SQLite、解析原生文件 |
| `workinstruction` | Codex、Claude 个人指令管理 | 调用模型、改动工具权限 |
| `turnresult` / `turnview` / `turnreview` | 客户端共用的结果、轮次投影、改动检查点契约 | 依赖上层编排 |

`app/desktop/internal/view` 是桌面 UI 的内部实现，不对外提供能力；桌面通过
`app/desktop/internal/source` 消费 `daemonapi` 的契约和 `daemonclient` 的客户端。
桌面自己也能成为 daemon 宿主（`internal/daemonentry` 让同一个二进制以 daemon 身份运行），
所以桌面二进制仍然包含服务端；不需要托管 daemon 的客户端只 import `daemonclient`。

依赖方向由 `internal/layers` 的测试检查：`go test ./internal/layers`。新增下层包时，
把允许的 import 写进 `TestLowerLayersImportNothingAbove` 的 allowlist。

## 3. 类型和接口放在哪里

- **接口定义在消费方。** `store.Reader`、`fleetBackend`、`reviewBackend` 都只包含调用方真正用到的方法。
  不要为了“以后可能扩展”预先造大接口；实现方只声明自己满足它。
- **跨实现共享的类型放在最下层能共用的包。** 例如 `store.Transcript`、`engine.Event`、
  `turnview.Turn`。上层不要复制一份再转换。
- **线上契约与实现分开。** 请求/响应结构带 JSON 标签、不依赖实现状态；实现结构（`daemon`、
  `Fleet`、`worker`）不导出字段。
- **具体实现用构造函数注入。** 需要数据库、时钟、CLI 路径、日志的地方接收参数或窄接口，
  不在包级变量里藏全局状态。
- **兼容优先。** 已发布的导出类型改名时，在旧包保留 `type Old = newpkg.New` 别名并标注释，
  至少跨一个 minor 版本再删除。

## 4. 文件与包的体积

- 单个文件超过 **800 行**必须按职责拆分。拆分的依据是“这一段负责什么”，不是行数平均切。
  文件名用角色命名（`worker_run.go`、`settings_workspace.go`），不用 `part2.go`。
- 单个包超过 **10k 行**时，新增功能优先放进新的子包；该包必须在
  [modules/](modules/README.md) 里写明拆分计划和边界。当前需要关注的是 `daemon`（约 19k）、
  `engine`（约 19k）、`session`（约 12k）。
- 不为了拆包而拆包：一个包只有在有独立生命周期、独立依赖集合或独立测试面时才值得成为包。
  仅按文件角色拆分就能解决的问题，不新建包。

## 5. 错误、context、日志

- 错误用 `%w` 包装，保留可用 `errors.Is`/`errors.As` 判断的哨兵错误
  （`session.ErrNotFound`、`engine.ErrSessionBusy`、`store.ErrOffline`）。
- 库返回错误，入口决定文案和退出码。面向用户的错误可以是中文；驱动和协议错误用英文，
  便于日志检索和上游比对。
- 每个可能阻塞的调用都接收 `context.Context`，并把它作为第一个参数。不要存 context。
- 日志只在进程边界（`cli`、`daemon`、worker 的 `worker.log`）写。库接收 `io.Writer`，
  或用回调上报进度。
- 不忽略错误。确实可以忽略的（关闭文件、清理临时目录）写成 `_ =` 并加一行原因。

## 6. 测试规范

目标：单个包单独运行 **不超过 90 秒**，全仓 `go test ./...` 在 10 核开发机上约 2 分钟。
测试慢通常是等待策略造成的，不是覆盖多造成的。

- **用假 CLI，不用真 CLI。** `internal/fakecli` 提供脚本化的 agent；测试通过它驱动完整的
  driver/worker 路径。
- **不要用固定 sleep 等结果。** 用 channel、`sync.Cond`、轮询加超时，或者 `testing/synctest`。
  桌面 `view` 是例外：mygo 的渲染线程池是包级状态，跨 bubble 会 panic，见
  [modules/desktop.md](modules/desktop.md)。
- **生产里的耐心间隔用 `internal/testwait.Period` 缩短。** 轮询、重试、退避在测试进程里
  封顶到 5ms，生产值不变；新增的等待常量走这个函数，不要只改测试里的超时。
- **假 CLI 脚本按内容共享。** 用 `sharedCLI`（session 包）一类夹具，一个测试进程写一次；
  每写一个新脚本，操作系统第一次执行它都要做一次检查，这笔开销比测试本身还大。
- **并发测试要能单独跑。** 共享临时目录、共享端口的测试不要 `t.Parallel()`；需要并行的测试
  各自建目录。
- **表驱动 + 子测试**用于解析、投影、参数校验；集成测试只覆盖一条主路径和已知的失败路径。
- **测试不得依赖执行顺序、网络和用户目录。** 需要数据库时用 `internal/memstore` 或临时 SQLite。
- **回归测试跟随缺陷。** 修 bug 时先加一个能失败的用例；纯机械改动不强制新增测试。

## 7. 目标拆分路线

大包不一次性重写，按下面的顺序做，每一步都能独立编译、测试和合并：

1. **契约先行。** 已完成：客户端共用的请求/响应类型在 `daemonapi`，`daemon` 保留别名。
   外部 import 不受影响，新客户端只依赖契约。
2. **客户端与服务端分开。** 已完成：`ConversationClient`、`ConnectConversations` 及其扩展方法
   在 `daemonclient`，进程锁与分离启动在 `daemonctl`；`daemon` 保留别名和包装函数。
   只调用本机 daemon 的程序不再编译服务端。桌面同时是 daemon 宿主，仍会通过
   `internal/daemonentry` 链入服务端，这是它的职责，不是回归。
3. **按生命周期拆服务。** `daemon` 内的采集、会话、终端、结果各自有独立的输入输出；
   用窄接口注入 `store`、`session.Manager`、`Fleet`，再迁移为 `daemon/collector`、
   `daemon/conversation` 等子包。拆分顺序和边界见 [modules/daemon.md](modules/daemon.md)。
4. **桌面视图按区域拆。** `app/desktop/internal/view` 已按 frame/sidebar/transcript/settings
   分文件；下一步是把无状态渲染与 App 状态解耦，再考虑子包。

每一步的前置条件：`go build ./...`、相关包测试、`go test ./internal/layers` 全绿。
