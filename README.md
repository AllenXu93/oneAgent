# oneAgent

用一套命令启动 Claude、Codex、pi、agy，查看它们的状态和内容。支持 macOS 和 Linux。

完整的命令和实际输出见 [docs/usage.md](docs/usage.md)，`scripts/try.sh` 可以把它们全部跑一遍。

```sh
go build -o oneagent ./cmd/oneagent

./oneagent new --engine codex --cwd /repo "修复失败的测试"   # 拉起，打印 Session ID
./oneagent session list
./oneagent session follow S                               # 跟随到结束；默认从最后一条用户消息开始
./oneagent session wait S                                 # 只等结果，输出最后一条回复
./oneagent session read --tail 20 S
./oneagent session read --chat S                          # 只看对话；--full 看全部已存内容
./oneagent session send S "顺便更新 README"
./oneagent session set --model gpt-5.5 --effort high S   # 下一轮起换模型和思考强度
./oneagent session compact S                              # 排在这一轮之后压缩上下文
./oneagent cli models pi                                 # 这个 CLI 能用的模型
./oneagent cli list --all --check                        # 装了哪些 CLI、版本、有没有新版本
./oneagent cli install --dry-run pi                      # 只打印要执行的命令
./oneagent cli upgrade                                   # 升级所有已安装的
./oneagent cli usage                                     # 各家的额度窗口
./oneagent session stop S
```

`session read` 和 `session follow` 默认只显示对话和每个工具调用的一行摘要（失败的才带输出），并且每条消息截到 12 行或 800 字符；`--chat` 只显示对话，`--full` 显示所有已存内容，含 thinking 和工具的输入输出，不做预览裁剪。`--json` 输出视图 JSON，`--json --raw` 输出原始事件。存下来的内容已按固定规则裁剪：工具输出超过 4 KiB 只留开头和结尾各 2 KiB，失败的超过 8 KiB 留 2 KiB 加 6 KiB，图片和 base64 换成 `[image, N KB]`，完整内容只在 CLI 自己的文件里。

`session list` 显示工作目录和状态。托管 session 的状态是 `starting working done failed stopped`；daemon 采集的、不是我们启动的 session 由文件推断：`working`（文件 10 分钟内有更新）、`interrupted`（没有正常结束且超过 10 分钟没更新）、`waiting`（在等回答）、`done`、`failed`。`working` 和 `interrupted` 是推断，不是事实。

`--effort` 用统一的档位 `off minimal low medium high xhigh max`，各 CLI 不支持的档位向下取最近的，实际生效的档位记在 transcript 的 `notice` 事件里；`off` 不支持就报错。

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
./oneagent new --machine gpu-1 --engine claude --cwd /repo "修复失败的测试"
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
