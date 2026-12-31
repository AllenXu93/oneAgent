# oneAgent 助理接口与联调

## 机器托管助理

1. 安装正式桌面 App，进入「助理」，选择本机。首次使用在「配置本机模型」中启用助理，填写模型服务和密钥。没有密钥也可使用本地命令。若机器原先由独立 CLI 提供服务，点「启用常驻」交给随包 daemon。它复用现有登录项，会重启当前服务。关闭窗口不影响 daemon，关机、休眠或注销期间无法运行。
2. 在需要远程访问的机器连接 Gateway，点「共享到手机和其他桌面」。共享默认关闭，范围是该机的全部助理。宿主和设备需要同一 `assistant_owner` 下的 `control` 凭据。仅上传凭据和只读凭据不能控制机器助理。更换 Gateway 地址、令牌或 CA 后要重新授权。只在可信的加密网络中启用。
3. 手机上首次选择在线机器，桌面默认本机。可从列表或创建表单切换。每台机器单独列出助理。创建时选目标目录、头像、名称和角色。使用目标机默认模型，密钥只能在目标机设置。切换机器清空之前的目录选择。目录创建后固定，改名和编辑角色不会改变目录、历史和监听归属。
4. 目录选择复用目标机 `browse_roots`、排除项和防符号链接规则。工作区助理只能只读查询这台机器上该目录及子目录的会话。专用目录默认无法读取项目会话。要跟进所有已连接机器，在宿主本机创建时另行勾选全局只读范围。模型和聊天命令不能提升权限。工作目录仅用作查询边界和上下文，未开放任意命令、文件写入或第三方 MCP。

### 本机模型选择

在本机模型设置填写 HTTPS API 根地址和 API Key，点击「检查模型」。列表支持搜索，选中后仍可手动编辑，点击「保存设置」才生效。服务未提供模型列表时可直接填写模型 ID。检查仅获取目录，不调用聊天接口，也不验证每个模型的对话权限。

本机通过 `POST /fleet/assistant` 提交 `op=models`、本机 `host_id` 和草稿 `config.url`、`config.api_key`。助理请求根地址下的 `GET /models`，按返回顺序从 `data[].id` 取出可选项并去重，仅返回 `models` 列表和常规状态。相同根地址留空密钥时沿用已保存值。更换地址要重填密钥，检查不跟随重定向，不经 Gateway 转发。

### 数据与路由

- `<state-dir>/assistant/identity` 是安装私有标识，公开 host_id 由它派生。不要把同一份安装身份复制到多台在线机器。模型配置和助理数据在本机的 `assistant/data/assistant/`，备份按敏感数据处理。未迁移旧版数据，旧助理仍从「原共享助理」进入。
- 本机经 Unix socket 调用 `POST /fleet/assistant`。daemon 托管一个私有的 Node + Pi 子进程，按需启动，在已有库的情况下自动恢复。退出后退避重启。子进程通过 `/fleet/assistant-read` 读会话，通过 `/fleet/turn-completions` 获取通知增量，无需 Gateway 令牌。每轮查询按助理绑定加载工作目录，主对话、分身和监听共用同一限制。
- 远端使用 `POST /v1/assistant/hosts`。用 `{"op":"hosts"}` 发现在线机器，后续操作都带 `host_id`。用 `directories` 加 `cwd`、`cursor` 浏览目标机，创建时 `cwd` 留空代表专用目录。创建和消息使用稳定的 `id` 重试，重复提交不得改变内容。角色编辑版本包含名称和头像。新接口独立于旧的 `/v1/assistant`，旧服务不得接收机器定向写入。
- 宿主主动连接 `/v1/assistant/connect`。单 Gateway 进程内按授权域和安装标识转发，不把请求写入普通命令队列。最多 12 个在途请求。断线后主机自动重连，客户端不切换到别的机器。连续多副本部署需要额外的连接路由。
- 通知携带宿主、提醒流、助理和事件编号。手机推送游标在 `notification_devices.assistant_hosts` 按宿主分开。Gateway 不保存助理正文和模型设置。手机后台通知仍要求 PostgreSQL、Expo 注册与系统通知权限。

## 独立助理

产品里每位助理对应一个长期会话。名称可以修改，目录按服务生成的稳定 ID 命名。旧会话沿用原 ID、历史、记忆、待办、任务、闹钟、监听和分身，不按名称合并，也不会在改名时移动目录。

旧版独立服务的数据根目录为 `~/.local/state/oneagent-assistant/<连接标识>/data/assistant/`。每位助理的 `assistants/<ID>/agent.md` 是角色，`memory.md` 是长期背景。显式保存的编号记忆和任务仍按会话 ID 保存在 SQLite。备份时应保留整个数据目录。助理目录不授予文件执行或 Shell 权限。

- 点击「创建助理」设置头像、名称和系统提示词。右上角菜单的「编辑助理」可修改头像、名称和 agent.md，「编辑长期记忆」可修改 memory.md，保存后下一轮生效。也可以直接要求助理修改自己的角色。只有主对话允许提出变更，后台任务不会获得文件写入工具。
- 编辑通过 `profile` 和 `save_profile` 读写选定文件。保存需带读取时的版本，文件上限为 16 KiB。共享网关的文件编辑接口要求控制权限。目录由服务端选择，不接受用户提供的路径。
- 角色和长期记忆将用于模型请求。请勿保存口令、令牌或 API 密钥。手机和桌面只有连接同一宿主时才共享数据。

### 创建时选择角色模板

桌面端和手机端共用 [角色模板](../shared/assistantprompts/templates.json)。自定义默认留空。选择模板会填入建议名称和可编辑的系统提示词，切换时保留手写名称、头像及本次各模板的草稿。仅保存当前选中的提示词到 agent.md。模板更新不影响已创建的助理。

| 模板 | 适用场景 |
| --- | --- |
| 会话跟进 | 订阅重要进展、卡点和结果 |
| 完成提醒 | 忽略中间进度，只汇报新完成 |
| 每日复盘 | 根据真实消息时间整理成果和待跟进事项 |
| 项目巡检 | 按工作区梳理交付、依赖与风险 |
| 待办管家 | 按任务拆分行动项，追踪负责人和截止时间 |

创建不会自动注册监听、闹钟或派发任务。创建后在对话中说明要关注的会话、工作区和提醒条件。

## 切换与系统通知

桌面切换菜单按助理 ID 区分同名项，显示头像和更新时间。手机底栏依次为会话、助理、工作空间、更多，更多中保留看板和设置。两端使用相同的头像编号，1 到 36 依次对应六种颜色各六个造型。create 和 save_profile 可一起提交 avatar、text 和 agent.md，编辑已有文件要带 version。菜单不会发送聊天指令。

- 服务把监听、分身、闹钟产生的有效回报写入事件表，按消息去重。无变化的静默检查、用户发言和普通问答不弹提醒。客户端首次调用 notifications 取得静默基线，以后用返回的 scope 和 next 作为 scope 和 after，按页读取 report、alarm 和 attention。点击提醒用相同 scope 和 thread_id 调用 open，防止跨实例误跳转。
- 桌面窗口进程存活时可显示系统通知，退出后常驻程序继续处理任务，重新打开时从缓存游标追赶。手机前台无推送绑定时轮询，有绑定时由 Gateway 推送。已在查看的助理在前台静默。需允许系统通知。
- 旧共享服务需要 Gateway 的 assistant_socket 指向该主机可访问的私有 Unix socket，并给对应设备凭据设置匹配的 assistant_owner。编辑角色和设置需要 control 权限。后台通知另需 PostgreSQL、expo_push 和可注册推送的手机构建。默认隐藏标题。Gateway 先占用设备游标再投递，避免多个工作进程重复发送，推送链路失败时系统横幅可能漏发，对话内仍保留记录。旧 Gateway 返回 404 时仅客户端升级无法开启助理。

## 部署边界

正式版构建通过 `app/desktop/build-cli.sh` 调用 `bundle-assistant.sh`。构建机需要 Node、npm 和 Go，按锁文件构建 JS 包并校验目标架构的 Node 发行包。只复制运行时、JS 包、技能和 CLI，安装目标无需安装 Node。无界面主机可执行 `sh app/desktop/bundle-assistant.sh linux amd64 /absolute/release`，将对应 CLI 放入同级 `bin/oneagent`。运行时由同一 daemon 管理。暂未自动化 Linux 发行与无界面凭据配置。

## 兼容约定

旧共享助理使用 `POST /v1/assistant`，内部使用 Unix socket 的 `POST /assistant`。Gateway 按设备凭据确定 X-Assistant-Owner，禁止采集身份访问。客户端请求不得指定 owner。读取或保存设置要求控制权限。模型密钥仅能通过 save 写入，返回 key_set。内置本机连接使用 desktop owner 和私有目录。

请求保留 list、create、open、send、rename、archive、restore、settings、save。create 和 send 由客户端指定稳定 id，网络失败重试保持同一 id 和内容。send 接收后异步执行，客户端通过 open 轮询，始终按消息 id 匹配回复，异步通知可能比回复更晚入库。before 为上一页首条消息的 seq，向前翻页。字段均采用 JSON 名称。

| 层级 | 字段 | 说明 |
| --- | --- | --- |
| threads[] | pending | 本对话是否有未答消息 |
| threads[] | active_runs、waiting_runs | 未结束且排队或运行中的分身数量、等待答复的分身数量。与 pending 独立 |
| messages[] | kind | user、agent、watch、timer、goal。agent 直接显示为分身回报，隐藏内部唤醒指令 |
| messages[] | status | queued、running、completed、failed。描述本次消息处理状态，不代表外部任务已验收 |
| messages[] | pending、stage、ahead | 未完成时显示阶段和前面未答消息数。等待期间仍可提交新输入 |
| messages[] | reply | 旧客户端可直接展示。处理中提供进度，结束后返回正文或安全错误说明 |
| messages[] | operations | 实际工具步骤及状态。一次查找可能同时触发读取，分两步展示 |
| messages[] | sources | 工具核实的会话引用和标题。按机器、引擎和原始 ID 一起定位，最多八条 |
| messages[] | reading | 精简阅读版 Markdown。原回复保存在 reply，可随时查看 |

桌面端的正文复用普通会话的 Markdown 主题、消息容器和输入面板。点来源卡片或正文中与来源唯一对应的完整标题，在右侧只读预览。点卡片可收起。重名时请通过卡片选择机器。标题来自工具确认的来源与本地会话列表，无需模型编写跳转地址。切到主区可操作原会话，返回助理可继续原草稿。手机点击来源进入会话页。文件预览仅在来源明确且本机可访问时打开。

旧服务缺少新字段时，客户端按 pending 和 reply 展示，基于保留前缀 agent/、watch:goal:、watch:、timer: 识别事件。禁止根据用户消息内容推断来源。活动页面在 pending 或 active_runs 非零时加快刷新，空闲仍定期检查新通知。手机浏览较早分页时返回最新页后再恢复轮询。

## 对话内的小提示

选中对话的 open、create、send 响应可携带顶层 `overview`，只包含该会话的事项。list 和 settings 不带此字段。桌面与手机只展示非空组，点击在本地展开或收起，切换会话后折叠。未提供概览的旧服务仍可用聊天命令。每组 `count` 是总数，`items` 最多五条，每条包含 `id`、`label`、`state` 和可选的 `due`（Unix 毫秒，按设备本地时区显示）。标签仅作展示，缩写的 ID 不能用于派单。

| 组 | 范围 | 查询 |
| --- | --- | --- |
| tasks 任务 | 未验收且未取消的跟进任务，优先显示阻塞、待核对、失败和待验收 | `/tasks`、`/task G1` |
| todos 待办 | 当前会话及所属任务的未完成待办，任务待办标注 G 编号 | `/todo`、`/task G1` |
| watches 监听 | 有效的会话或指定轮次订阅 | `/events`、`/unwatch W1` |
| alarms 闹钟 | 单次、周期查询以及监听触发后等待回查的任务，按触发时间升序 | `/events`、`/cancel E1` |

可直接说“把核对发布结果记到待办里”“盯住刚才那个会话，结束后总结”“半小时后提醒我看结果”或“取消刚才的提醒”。管理工具只接受本轮用户授权，遇到多个可能的目标时先澄清。上表中的命令是可选入口。

## 查询会话进展

助理在用户询问进展时会尝试查找并读取唯一目标。近似标题只命中一个关键词时，先用正文交叉核对其余关键词。未指定日期的具体进度问题，如果回退搜索命中多条历史记录，会再筛选今天更新的候选。仅有一条且正文提供独立佐证时，按该范围回答并显示范围提示。只看列表时不需要读正文。运行结束不代表需求已验收。

```sh
oneagent fleet sessions --query=01a2c631 --json
oneagent fleet read "$ref" --chars=600 --json
oneagent fleet read "$ref" --query=设计稿 --chars=1200 --limit=6 --json
oneagent fleet read "$ref" --turn="$turn" --offset=0 --limit=8 --json
```

短 UUID 至少 8 位，读取时只用列表返回的完整 ref。默认取前两条和最后六条。传入 query、turn 或 offset 后按时间顺序取匹配页。query 为不区分大小写的连续子串，长消息保留命中位置。index 为从零开始的原始可见消息序号，total 为筛选后总数，next 为匹配页的下次 offset。partial 或 clipped 表示节选，不能据此推断未显示内容。筛选和裁剪发生在客户端，网关到客户端仍可能传输完整聊天记录。

## 双向接口与 CLI

当前版本已经支持会话内的监听、定时查询和结果回写。`/onfinish REF 总结这轮进展和遗留问题` 触发一次回查，`/after 10m 检查待回答的会话` 注册单次查询，`/every 2h 检查哪些机器离线` 注册周期查询。定时查询会调用模型。注册操作由用户在对话中明确发出。共享服务仍通过 Gateway 适配器拉取完成记录、核对回执；CLI 为其他宿主提供相同的只读能力，沿用当前 Gateway 凭据和可见范围。

```sh
oneagent fleet completions --after 0 --json
oneagent fleet completions --after "$cursor" --limit 100 --json
oneagent fleet receipt "$ref" --request-id "$id" --json
oneagent fleet receipt --machine "$machine" --engine "$engine" --request-id "$id" --json
```

- 先取基线再查目标，避免在建立监听时漏掉很快结束的轮次。0 只取当前游标；之后按返回的 next 续读，每页 1–500 条。游标按来源和凭据范围保存。items 仅表示轮次完成或失败。进度和待回答要结合 `fleet sessions`、`fleet read` 和目标 turn_id 核对，不从更新时间推断。
- 向既有会话发送后用 REF 查回执，新建会话后用机器和引擎查。pending 或 unknown 不能作为重新提交的依据，accepted 仅表示接单。通过 `fleet run`、`fleet send` 执行时保留预览、确认和稳定 request_id。
- 完成记录与回执来自同一 Gateway 的不同接口。查询失败时保留原游标，不能用空结果代替错误，也不能把重试变成新派单。

### 下一阶段设计（尚未启用）

核心只保留每个会话的收件箱、任务树、触发器和投递队列。oneAgent 适配器负责解析 REF、调用 CLI 或 Gateway、识别轮次和生成引用。多个会话可订阅同一信号，单个会话内可有不同任务分别处理它。

1. 输入携带来源、稳定事件 ID、发生时间和结构化数据。由授权绑定确定 owner、会话和可选任务。每个订阅用来源、会话、轮次和事件类型去重，进展事件再加版本。将命中订阅的事件持久化后才提交游标。外部正文不能自行改变路由或授予写权限。
2. 触发器统一描述监听、定时和脚本唤醒。保留归属、条件、时区、下次触发、错过时的处理策略、最近结果及暂停和取消入口。脚本只产出有界事件，脚本注册与运行权限需单独控制。定时派单按触发器、计划时间和目标生成稳定请求标识。
3. 对话内先保存结果，再为每个已授权端点独立记录待投递、接收回执和重试状态。失败只重试该端点，不能重新执行原任务。默认回到原对话，外部渠道按用户指定开启。运行中进展合并、去重，必须回答或结束时优先送达。

## 验收

正式版在 `app/desktop` 运行 `go tool mygo build -platform darwin/arm64 -skip-dmg -o /absolute/output`，然后在仓库根运行下列测试。它使用隔离状态目录和临时 Gateway，覆盖双机器、权限、目录、重试、双端同时保存、撤销和重启。未传资源目录时跳过安装包测试。

```sh
ONEAGENT_TEST_ASSISTANT=/absolute/output/darwin-arm64/oneAgent.app/Contents/Resources/assistant \
  go test ./daemon ./gateway -run Assistant -count=1
```

### 旧独立版兼容验收

1. 先运行 `npm ci --prefix app/agent-bot`，再使用 `sh app/desktop/build-assistant.sh app/agent-bot /absolute/output` 构建，设置 ESBUILD 指向 esbuild 可执行文件。macOS 需要 Node.js 22.19+，Go 版本遵从各 go.mod。
2. `node app/desktop/test-assistant.mjs /path/to/oneAgent.app` 使用临时 HOME 和回环模拟网关，校验真实常驻程序、技能资源、包内 CLI、状态快照、服务重启与消息重试去重。不会读取已有助理对话或使用真实模型。
3. 在仓库根运行 `go test ./gateway ./daemon ./app/cli -run 'Assistant|Fleet'`，在 app/desktop 运行 `go test ./internal/view ./internal/localassistant -run Assistant`。在 mobile 运行 `npm run typecheck`、`npm run lint` 和 `npm test`。
4. 同一对话下用 `/check REF1 REF2` 核对两个会话，再用 `/track` 监听选中组。用 `/workspace /绝对路径` 固定范围，`/activity today` 核对带消息时间的当天工作，`/workspace clear` 解除。分身用 `/runs`、`/tell R1 回答内容` 和 `/cancel R1`。本地取消分身不会关闭已有的外部 Codex 会话。

### 查会话和设置提醒

```sh
oneagent fleet sessions --scope main --status unfinished --brief
oneagent fleet sessions --scope main --day yesterday --brief --limit 5 --json
oneagent fleet search --scope main --role user --project dynamo -- 原地升级
oneagent fleet read "$ref" --day yesterday --brief --json
```

终端默认展示可读摘要。自动化调用请用 `--json`，先看 `gaps`、`partial` 和下一页，再决定是否按轮次补读。`sessions --brief` 默认每页 5 个会话，最多 12 个。范围可选 `main`、`subagents`、`all`。按消息时间查证日报，请同时覆盖跨天活跃的会话。

- 单个会话用 `watch_manage`。持续订阅会保留到取消，可复用相同的 refs 更改通知模式。`progress` 会报新进展、卡点和结果，`results` 报卡点与结束状态，`completed` 只报成功完成。限定某一轮或一次回查时才在该轮结束后退出。
- 扫描全部机器或工作区用 `alarm_manage` 的 `completions` 模式。每五分钟检查一次时，没有新完成就静默。默认排除子会话。订阅和定时检查各自去重，跨对话保留各自的投递。
- 通知卡片只使用工具返回的会话身份。已知轮次时按来源定位，缺少轮次时打开会话。通知时间是本地收件时间，可能晚于实际完成时间。
