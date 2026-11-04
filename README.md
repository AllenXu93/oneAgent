# oneAgent

用一套命令启动 Claude、Codex、agy，查看它们的状态和内容。支持 macOS 和 Linux。

```sh
go build -o oneagent ./cmd/oneagent

./oneagent run --engine codex --cwd /repo "修复失败的测试"
./oneagent list
./oneagent read --tail 20 S
./oneagent send S "顺便更新 README"
./oneagent stop S
```

所有 Session 都免审批运行：引擎可以不经确认就执行命令和修改文件。

## 多机

每台机器写好 `~/.config/oneagent/config.toml`，然后运行 `oneagent daemon`：

```toml
machine = "gpu-1"                  # 默认是主机名

[database]
url = "postgres://user:pass@db.example.com/oneagent"

[collect]
exclude_dirs = ["~/private"]       # 这些目录下的 session 不入库

[remote]
accept_commands = true             # 允许其他机器在这里启动 session，默认关闭
```

```sh
./oneagent list --remote
./oneagent read --remote gpu-1:codex:019a...
./oneagent run --machine gpu-1 --engine claude --cwd /repo "修复失败的测试"
./oneagent send --machine gpu-1 MANAGED_ID "顺便更新 README"
```

开启 `accept_commands` 后，能写数据库的人就能在这台机器上免审批运行 agent。

## 嵌入其他 Go 程序

```go
// myhost session ...
cli.SelfArgs = []string{"session"}
os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

// 在常驻进程里采集；backend 可以是 *store.Store，也可以自己实现 cli.Backend
err := cli.RunDaemon(ctx, cfg, "", backend, os.Stderr)
```

仓库是私有的，引用方需要设置 `GOPRIVATE=github.com/AllenXu93/oneAgent`。

设计和分期见 [docs/design.md](docs/design.md)。
