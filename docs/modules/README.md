# 模块代码规范与指引

每个模块一份指引，说明该模块的边界、文件组织、必须遵守的写法和测试方式。
总体的分层与接口原则见 [../architecture.md](../architecture.md)。

命令行、桌面、手机和网页入口在 `app/`。下表按 Go 包名列出职责，可在[仓库目录](../architecture.md#仓库目录)查找实际路径。

| 模块 | 指引 | 主要职责 |
| --- | --- | --- |
| engine | [engine.md](engine.md) | CLI 驱动、解析、原生会话读取 |
| session | [session.md](session.md) | 托管会话、worker、队列、结果 |
| daemon | [daemon.md](daemon.md) | 本机服务、采集、上传、跨机器命令；客户端 `daemonclient`、`daemonctl` |
| store | [store.md](store.md) | 存储接口与 SQLite/PostgreSQL 实现 |
| 入口与能力包 | [cli.md](cli.md) | `cli`、`clis`、`collect`、`workspace`、`workitem`、`workinstruction`、`fleet`、`gatewayclient` |
| 桌面 | [desktop.md](desktop.md) | `app/desktop` 的状态、渲染与交互 |

写代码前先回答三个问题：

1. 这段逻辑属于哪一层？如果它同时涉及两层，接口放在下面那层，编排放在上面那层。
2. 这个类型是契约还是实现？契约带 JSON 标签、可被外部 import；实现不导出字段。
3. 这个文件再过半年由别人改，文件名能不能说明里面是什么？

模块指引与代码不一致时，以代码为准并在同一个 PR 里更新指引；不要留下两份互相矛盾的说明。
