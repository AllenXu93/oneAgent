# oneAgent

用一套命令启动 Claude、Codex、pi、agy，查看它们的状态和内容。支持 macOS 和 Linux。

完整的命令和实际输出见 [docs/usage.md](docs/usage.md)，`scripts/try.sh` 可以把它们全部跑一遍。

```sh
go build -o oneagent ./cmd/oneagent

./oneagent new --engine codex --cwd /repo "修复失败的测试"   # 拉起，打印 Session ID
./oneagent new --engine codex --from S "接着修剩下的"       # 用另一个引擎接着 S 的对话
./oneagent new --engine claude --resume N --fork "换个思路"  # 从原生会话 N 分叉，原会话不动
./oneagent new --engine claude --resume N --fork-at 2 "换个思路"  # 从第 2 轮处分叉，之后的内容不要
./oneagent session list                                   # 运行中的：托管的 + 采集到的
./oneagent session list --all                             # 所有状态，含已完成的历史
./oneagent session list --cwd ~/work --engine claude     # 按目录（含子目录）和引擎筛选
./oneagent session archive S                              # 归档：从列表里收起来，内容保留
./oneagent session list --archived                        # 只看归档过的
./oneagent session search "flaky test"                    # 按标题、消息和工具输出搜索
./oneagent attach S                                       # 把终端交给会话的 CLI；--terminal 新开窗口
./oneagent session follow S                               # 跟随到结束；默认从最后一条用户消息开始
./oneagent session wait S                                 # 只等结果，输出最后一条回复
./oneagent session read --limit 20 S
./oneagent session read --chat S                          # 只看对话；--full 看全部已存内容
./oneagent session send S "顺便更新 README"
./oneagent session send --env SENATE_BOT=kf-1 S "处理下一条工单"   # 只给这一轮的环境
./oneagent session set --name "登录修复" S                 # 改名字
./oneagent session set --model gpt-5.5 --effort high S   # 下一轮起换模型和思考强度
./oneagent session compact S                              # 排在这一轮之后压缩上下文
./oneagent cli models pi                                 # 这个 CLI 能用的模型
./oneagent cli list --all --check                        # 装了哪些 CLI、版本、有没有新版本
./oneagent cli install --dry-run pi                      # 只打印要执行的命令
./oneagent cli upgrade                                   # 升级所有已安装的
./oneagent cli usage                                     # 各家的额度窗口
./oneagent session stop S
```

`session read` 默认是 chat，只看对话，每条消息截到 12 行或 800 字符；`--full` 显示所有已存内容，含 thinking 和工具的输入输出；`--raw` 输出原始事件的 JSON。三者都受 `--limit` 约束（默认 50 条，`--limit 0` 为全部）。`session follow` 默认显示对话和每个工具调用的一行摘要，`--chat` / `--full` 切换视图。存下来的内容已按固定规则裁剪：工具输出超过 4 KiB 只留开头和结尾各 2 KiB，失败的超过 8 KiB 留 2 KiB 加 6 KiB，识别到的图片内容块保存为本机附件引用，其他 base64 换成 `[image, N KB]`，被裁剪的完整文本仍在 CLI 自己的文件里。CLI 记录了一次模型调用的 token 用量（Claude 挂在 assistant 消息上，Codex 是独立的 usage 事件），页脚按模型汇总并给出美元估价（价格表是厂商列表价，不含订阅窗口等计费策略；没有价格行的模型记为 unpriced）。`oneagent pricing` 查价格表，`oneagent cost [--week|--month] [--from --to]` 按天、周、月汇总 token 用量和估价，`session show` 在正文后给出整个 transcript 的用量块。

`session list` 默认把托管和采集到的 session 合在一起，第一列是 name（没传 `--name` 时用第一段任务生成 title；`--name` 在 claude/pi 上也会写进 CLI 自己的会话名），然后是状态和引擎；默认只看运行中或在等回答的，最多 20 行，`--all` 看所有状态（默认 100 行，可用 `--limit` 调整），`--managed` 只看我们拉起的，`--archived` 只看归档过的；`session archive S` / `session unarchive S` 把 session 收起或放回列表，只改可见性，不停止也不删除；`--cwd DIR` 只看这个目录及其子目录（相对路径按当前目录展开），`--engine NAME` 只看一个引擎。`session search QUERY` 在标题、消息正文和工具输出里做不区分大小写的子串匹配，托管和采集到的 session 都会搜，也接受同样的 `--cwd` / `--engine` 过滤；`--remote` 版本直接查共享数据库。托管 session 的状态是 `in_progress completed failed incomplete cancelled`；daemon 采集的、不是我们启动的 session 由文件推断：`in_progress`（文件 10 分钟内有更新）、`incomplete`（没有正常结束且超过 10 分钟没更新，或在等回答，原因记在 `incomplete_reason`）、`completed`、`failed`。推断出来的 `in_progress` 和 `incomplete` 不是事实。

`attach S` 把当前终端交给会话自己的 CLI，并切到会话的工作目录：托管 session 用记录的二进制和 native ID，采集到的 session 用 `engine:native_id`。Claude Code 的会话如果还在 `claude agents` 里以后台 job 运行，就跑 `claude attach`，把正在跑的 job 交出来；其余情况走各 CLI 的交互式续聊（`claude --resume`、`codex resume`、`pi --session`、`agy --conversation`）。默认直接 exec，替换掉 oneagent 进程；加 `--terminal`（或当前进程没有终端）时新开一个终端窗口。还在跑的托管 session 会被拒绝，先 `session stop` 或等它结束；跨机器的 session 要在那台机器上 attach。

`--effort` 用统一的档位 `off minimal low medium high xhigh max`，各 CLI 不支持的档位向下取最近的，实际生效的档位记在 transcript 的 `notice` 事件里；`off` 不支持就报错。

`new --resume N` 续用 CLI 自己的原生会话：新 session 和原 session 共享同一份原生对话，写进去的内容两边都能看到。`new --resume N --fork` 则是分叉：claude 和 pi 会新开一份原生会话，原会话保持不变，新 session 的 `forked_from` 记录来源。claude 上再加 `--fork-at` 可以从对话中间分叉：值可以是原生消息 ID，或 `N`/`turn:N` 表示原会话的第 N 轮（从记录下来的 transcript 里解析），新 session 只保留到那条消息为止的内容，`fork_at` 记下分叉点。分叉只读原会话，所以原会话正在跑、甚至这一轮还没结束也能分叉；不带 `--fork` 的续聊仍然会报 busy。codex 和 agy 没有原生分叉，要用 `--from` 复制对话。

`new --from S` 把 S 的对话作为新 session 的开头，交给另一个引擎接着做。只复制 user/assistant 文本，不复制工具调用；上限 200 条或 32 KiB，超过就一条都不导入并在 transcript 里写一条 `notice`，不会拒绝任务（与 UHP 的 `input_history` 一致）。导入的消息带 `imported: true`，`session show` 的 `imported_from` 记录来源。不能和 `--resume` 同时用：前者是新的原生会话，后者是续用旧的。

`--env NAME=VALUE`（可重复）给 CLI 进程加环境变量，和进程自己的环境合并，同名时以它为准。`new --env` 是 session 上每一轮的基准，`session send --env` 只覆盖这条消息那一轮；已经跑起来的进程换不了环境，所以带 `--env` 的消息会排队而不是 steer。`--machine` 不能和 `--env` 一起用。值存在本地元数据里，`--json` 输出里不会重复打印。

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
./oneagent session search --remote "flaky test"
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

### 手机

`oneagent serve` 在共享数据库前提供 HTTP API，并内嵌一个手机 PWA（`/app/`）。手机不直连 Postgres，也不需要跑 agent。

```sh
./oneagent serve --listen 127.0.0.1:8787
tailscale serve --bg https / http://127.0.0.1:8787   # 手机通过 HTTPS 打开
```

令牌写在 `[gateway.tokens]`，`control = true` 才能发送消息。发送和新建最终由目标机器的 daemon 执行，因此那台机器要运行 daemon 并开启 `accept_commands`。

不需要数据库权限的机器可以在自己的配置里用 `[upload]` 指向网关，daemon 会通过 `/v1/ingest` 上传会话并领取命令；网关侧给它一个 `ingest = true`、可选 `machine` 绑定的令牌。设计、API 和后续同步计划见 [docs/mobile-gateway.md](docs/mobile-gateway.md)。

PWA 源码在 `web/`，构建产物内嵌进二进制；改前端后执行 `npm --prefix web install && npm --prefix web run build` 再编译 Go。

## 嵌入其他 Go 程序

```go
// worker 重新执行的就是这个二进制；必须在解析自己的参数之前
session.ServeWorkerIfRequested()

// myhost agent ...，Main 收到的是 run、session ... 这些命令
os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

// 在常驻进程里采集；Sink 实现 store.Sink，比如发给自己的服务端；不带数据库驱动
err := daemon.Run(ctx, daemon.Options{Config: cfg, Sink: sink, Log: os.Stderr})
```

仓库是私有的，引用方需要设置 `GOPRIVATE=github.com/AllenXu93/oneAgent`。

SDK 的完整接入方式（参数模型、轮次结果、finalizer 对账、并发约束）见 [docs/sdk.md](docs/sdk.md)，设计和分期见 [docs/design.md](docs/design.md)。
