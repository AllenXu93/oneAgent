# store 模块指引

`store` 定义存储接口和跨实现共享的类型；`store/local` 是本机 SQLite；`store/postgres`
是共享数据库。上层只依赖接口，不依赖具体实现。

## 文件组织

| 位置 | 内容 |
| --- | --- |
| `store/store.go` | `Sink`、`Reader`、`Store` 等接口，会话/事件/机器类型 |
| `store/*.go` | 按能力拆分的窄接口：completion、schedule、share、turn result、stream |
| `store/local/` | SQLite 实现、schema、增量读写、outbox、进度、用量 |
| `store/postgres/` | PostgreSQL 实现：ingest、sessions、events、queue、usage |
| `store/httpsink/` | 把采集结果上传到 gateway 的 Sink |
| `store/coordinator/` | 多进程写入协调 |
| `internal/memstore`、`internal/storetest` | 测试替身与实现一致性测试 |

## 必须遵守

- **接口在消费方需要的地方保持窄。** 新增查询时先加小接口（例如 `EventWindowReader`），
  再让实现断言它；不要把所有方法塞进 `Store`。
- **类型只定义一次。** `store.Session`、`store.Event`、`store.Transcript` 是唯一表示；
  实现包不复制同名字段。
- **schema 变更必须兼容旧库。** 新列用 `ensureColumn` 或 `CREATE ... IF NOT EXISTS`；
  不删除、不改名已有列。启动时的迁移要能在并发打开下重试。
- **事务边界清晰。** 一批事件和读取进度在同一事务里提交；失败可重放，靠唯一键去重。
- **实现不写业务规则。** 状态机、重试策略、权限判断在能力层；存储只负责持久化。
- **SQL 只出现在实现包。** 接口包不 import `database/sql`。
- **错误可判断。** 未找到返回 `store.ErrNotFound` 一类哨兵，不用字符串比较。

## 测试

- 两个实现跑同一组行为测试（`internal/storetest` / `memstore`），保证语义一致。
- SQLite 测试用 `t.TempDir()`；PostgreSQL 测试在未配置数据库时跳过，不静默通过。
- 迁移测试要覆盖“旧库缺列”的路径。
- 并发测试至少覆盖一次“两个连接同时写”的场景。
