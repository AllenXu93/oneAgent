# 桌面模块指引

`app/desktop` 是独立 Go module，用 mygo 渲染原生窗口。它通过 `internal/source` 访问本机
daemon 或远端 gateway，不直接读数据库、不直接启动 CLI。

## 文件组织

| 位置 | 职责 |
| --- | --- |
| `main.go` | 程序入口、窗口创建、source 选择 |
| `internal/source/` | 数据源：本机 daemon 客户端、gateway 客户端、偏好、结果读取 |
| `internal/view/app.go` | `App` 状态与窗口装配 |
| `view/frame.go` / `sidebar.go` / `reading.go` | 主框架、侧边栏、阅读区 |
| `view/detail.go` / `transcript.go` / `composer.go` / `images.go` | 会话详情、事件渲染、输入框、图片 |
| `source/summary.go` / `present/summary.go` / `view/summary_feed.go` | 摘要视图读取、折叠行合并、按需加载与计价 |
| `view/settings*.go` / `usage.go` | 设置页与本机用量 |
| `view/settings_schedules.go` | 任务与派发记录经 `POST /fleet/schedules` 访问同一网关，不在桌面另起调度器 |
| `view/send.go` / `newchat.go` / `projects.go` | 发送、新建会话、项目 |

### 本机记忆

`view/settings_memory.go` 通过 `source.MemorySource` 访问本机 daemon 的 `POST /settings/memory`。请求使用 `memory.Action`，以 `kind` 区分 read、rules、save、convert、forget、pin 和 tidy。rules 将统一策略、全局开关和工作空间列表原子保存在全局库。笔记写操作显式指定全局库、工作空间标识或本机目录，修改已有笔记要携带旧的更新时间。响应 `memory.Snapshot` 包含工作空间列表、默认策略、核心索引路径、全局笔记、当前策略和队列状态。此接口只挂在本机 Unix socket 上，不通过网关。桌面启动参数 `--memory` 可直达设置。

## 必须遵守

- **UI 不阻塞。** 新写的一次性网络、数据库、文件读取用 `a.background` 放到 goroutine，
  结果经 `a.onMain` 回到 UI 线程再改状态；不要在主循环里同步等待 daemon。没有窗口时
  `a.background` 内联执行，测试因此在调用返回时就能看到结果。长期运行的监视循环仍直接
  `go`，它们不能内联。已有代码可逐步迁移。
- **数据源通过接口。** `view` 只依赖 `source.Source`/`Conversations` 等窄接口；测试用假实现。
- **状态变化要合并。** feed 更新、窗口尺寸变化、列表刷新都可能每帧触发；缓存过滤结果和
  布局（见 `sidebarTreeCache`），只让真正变化的输入使缓存失效。
- **渲染是纯函数优先。** 计算行、样式、可见范围的函数不修改 `App`；修改状态集中在事件处理。
- **不要每帧重建大对象。** 长 transcript、树、图片解码结果要么缓存，要么按视口增量构建。
- **文案与数据分开。** 面向用户的文案可以中文；`source` 返回的模型/引擎标识保持原样。
- **独立 module。** 改 `app/desktop` 后在 `app/desktop` 目录里构建/测试，使用仓库约定的
  Go 版本（见 `app/desktop/go.mod`）。

## 测试

- 渲染逻辑用表驱动测试输入状态与期望行/文本，不启动窗口。
- `view` 测试里用假 source，不连真实 daemon；动画用 `ui.Tester.Advance` 推进。
- **不要在 `view` 测试里用 `testing/synctest`。** mygo 的 raster 线程池是包级状态，
  跨 bubble 使用会让 `sync.WaitGroup` 直接 panic。没有窗口时请求/响应类工作已经内联，
  测试在调用返回后断言即可。
- 列表状态用 `setSessions` 之类的正式入口更新，不要直接给 `app.sessions` 赋值：
  侧边栏缓存靠 `sessionsRev` 失效，绕过它会让界面停留在旧的运行状态。
- 集成测试（真实 daemon/socket）放在 `source`，并保证结束后关闭连接。
