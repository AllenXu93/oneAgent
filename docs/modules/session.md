# session 模块指引

`session` 管理本机托管会话：创建、排队、发送、取消、压缩、结果持久化和 worker 进程。
它不采集其他 CLI 写下的原生文件（那是 `collect`/`daemon` 的事）。

## 文件组织

| 文件 | 内容 |
| --- | --- |
| `manager.go` | `Manager` 的构造、状态目录、公共辅助 |
| `run.go` / `send.go` / `lifecycle.go` / `compact.go` | 会话命令的编排 |
| `list.go` / `all.go` / `search.go` / `conversation.go` | 查询、合并原生会话、事件读取 |
| `worker.go` | worker 主循环与状态 |
| `worker_run.go` | 一轮的执行、结果、finalizer |
| `worker_conn.go` / `worker_hold.go` / `worker_log.go` | 与 manager 的连接、保留进程、事件日志 |
| `finalizer.go` / `completion.go` | 轮次结果与完成回执 |
| `serve.go` | worker 自举入口，唯一允许读 `os.Args`/`os.Exit` 的文件 |
| `state.go` | 会话文件的读写与锁 |

## 必须遵守

- **会话状态只通过 `update` 修改。** 读-改-写要能在多进程（manager 与 worker）之间安全进行；
  不要直接 `os.WriteFile` metadata。
- **锁的获取顺序固定。** `queueSteer` → `w.mu` → 文件锁；不要在持锁时调用可能阻塞的回调。
- **事件先写日志，再改状态。** 读者看到状态变化后必须能读到对应的事件。
- **取消不是失败。** `StatusCancelled`、超时、`ErrSessionBusy` 不应写成会话错误。
- **worker 是短生命周期进程。** 没有排队的轮次就退出；不要在 worker 里起常驻 goroutine
  而不随 context 结束。
- **库不打印。** 诊断写 `worker.log`（通过传入的 writer），面向用户的事件走 `events.jsonl`。
- **平台构建标签。** 会话执行只在 darwin/linux 可用；公共类型不要依赖平台文件。

## 测试

- 用 `internal/fakecli` 驱动完整路径，测试里把状态目录放在 `t.TempDir()`。
- 等待轮次结束用 `Manager.Notify`/`Follow` 或轮询 `Get`，不要固定 sleep。
- 进程相关测试结束前检查没有遗留子进程；daemon/worker 测试尤其容易留下孤儿进程。
- 并发测试不要共享状态目录；需要模拟多进程时显式启动第二个 manager。
