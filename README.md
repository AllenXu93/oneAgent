# oneAgent

用一套命令启动 Claude、Codex、pi、agy，查看它们的状态和内容。支持 macOS 和 Linux。

```sh
go build -o oneagent ./cmd/oneagent

./oneagent run --engine codex --cwd /repo "修复失败的测试"
./oneagent session list
./oneagent session read --tail 20 S
./oneagent session send S "顺便更新 README"
./oneagent session set --model gpt-5.5 --effort high S   # 下一轮起换模型和思考强度
./oneagent cli models pi                                 # 这个 CLI 能用的模型
./oneagent session stop S
```

`--effort` 用统一的档位 `off minimal low medium high xhigh max`，各 CLI 不支持的档位向下取最近的，实际生效的档位记在 transcript 的 `status` 事件里；`off` 不支持就报错。

所有 Session 都免审批运行：引擎可以不经确认就执行命令和修改文件。

## 在新机器上验证

需要 Go 1.26 以上和至少一个已登录的 CLI。脚本会让每个引擎跑几轮很短的任务，会消耗少量模型额度：

```sh
go build -o oneagent ./cmd/oneagent
scripts/smoke.sh claude codex agy        # 只写这台机器装了的
scripts/smoke-pi.sh                      # pi 用本地假模型服务，不消耗额度，也不碰 ~/.pi
MODEL=haiku scripts/smoke.sh claude      # 指定模型
```

它会检查启动、读内容、`send` 续聊、杀掉 worker 后接管、事件不重复、`stop`。设置了 `ONEAGENT_DATABASE_URL` 时，还会把这台机器上的**全部** CLI session 采集进这个数据库，机器名是 `smoke-<主机名>`。出错时把输出和脚本最后打印的目录里的 `worker.log` 发出来。

## 多机

每台机器参照 [config.example.toml](config.example.toml) 写好 `~/.config/oneagent/config.toml`，然后运行 `oneagent daemon`。

```sh
./oneagent session list --remote
./oneagent session read --remote gpu-1:codex:019a...
./oneagent run --machine gpu-1 --engine claude --cwd /repo "修复失败的测试"
./oneagent session send --machine gpu-1 MANAGED_ID "顺便更新 README"
```

daemon 需要一直运行。Linux 上可以用 systemd 用户服务：

```ini
# ~/.config/systemd/user/oneagent.service
[Service]
ExecStart=%h/bin/oneagent daemon
Restart=always

[Install]
WantedBy=default.target
```

然后运行 `systemctl --user enable --now oneagent`。如果希望退出登录后也继续运行，再执行一次 `loginctl enable-linger`。

开启 `accept_commands` 后，能写数据库的人就能在这台机器上免审批运行 agent。

## 嵌入其他 Go 程序

```go
// myhost agent ...，Main 收到的是 run、session ... 这些命令
cli.SelfArgs = []string{"agent"}
os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

// 在常驻进程里采集；Sink 实现 store.Sink，比如发给自己的服务端；不带数据库驱动
err := daemon.Run(ctx, daemon.Options{Config: cfg, WorkerArgs: []string{"agent", "__worker"}, Sink: sink, Log: os.Stderr})
```

仓库是私有的，引用方需要设置 `GOPRIVATE=github.com/AllenXu93/oneAgent`。

设计和分期见 [docs/design.md](docs/design.md)。
