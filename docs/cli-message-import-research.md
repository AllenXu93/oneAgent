# 原生 CLI 会话导入与图片保序

调研与设计补充 · 2026-11-19 · oneAgent `55b5b41`、Agents Anywhere `b364f42`、T3 Code `66235c7`

**建议让源机 daemon 按原生消息记录保存有序内容块，图片字节独立保存。** 历史导入、实时同步和图片补传使用同一条正式消息的身份。原生记录有图片字节就直接缓存，有可读路径就从源机取回，只有占位就把占位保留在原消息里。桌面与手机使用同一份消息顺序和图片位置。两条订阅和发送回执的整体设计见 [App 与 daemon 的会话订阅设计](app-daemon-stream-design.md)。

后续设计集中在 [统一消息与驱动](messages/README.md) 和 [原生图片与预览](session-results.md#原生图片与预览)。同步调度、重连和发送回执另见 [其他实现调研](reference-projects-research.md)。

## 1. Agents Anywhere

Agents Anywhere 用各 CLI 的适配器生成统一的 `TimelineItem`。实时更新用 `timeline.itemUpsert`，历史用 `timeline.sync`。条目包含平台 ID、来源、类型、角色、状态、内容和 `orderSeq`。服务端按 `(sessionId, id)` 写入 PostgreSQL 时间线，`contentHash` 用于识别同一条目的内容变化，`updatedSeq` 用于同步。完整快照有替换边界，避免延迟的旧更新复活已移除条目。它的文档举了一个实际重复案例，同一个 Codex 搜索在实时和回读里用了不同的工具类别，导致生成两个 ID。修复是在投影器里统一身份。 [时间线身份设计][aa-identity] · [条目模型][aa-model] · [时间线存储][aa-store]

| CLI | 解析与组织 | 原生 CLI 用户图片 |
| --- | --- | --- |
| Codex | App Server 实时通知和 `thread/read` 历史进入同一时间线投影。部分条目按原生回合、条目类别和类别内位置推导稳定身份，并保留原生来源。 | 检查到的历史投影把 `localImage` 路径、文件 mention 和特定附件备注映射为用户条目的附件数组。Web 对符合条件的路径引用会经 Connector 读取源机文件，源机须可访问且文件仍可读。该历史投影的路径分支没有把内嵌图片或外链转成持久附件，同一条目里还会按推导的 `fileId` 去重。同名路径产生相同 `fileId` 时有合并风险。 [历史读取][aa-codex-reader] · [图片投影][aa-codex-images] · [Web 源机读取][aa-web-image] |
| Claude Code | 实时读取 Agent SDK 消息和流事件，历史用 SDK `get_session_messages`。`ClaudeMessageProjector` 用会话内的原生消息 UUID 和 `tool_use_id` 生成稳定条目，工具结果可以回查原调用。 | 历史用户消息主要提取文本，附件来自已匹配的 AA 客户端发送绑定。原生图片与文本混发时，这条路径保留文本。纯图片且没有平台附件绑定时，用户条目会被跳过。工具结果里的内嵌 Base64 则被替换为带类型和大小的占位。 [SDK 历史][aa-claude-sdk] · [历史投影][aa-claude-history] · [工具图片占位][aa-claude-inline] |
| Pi | 原生历史读取后按 entry 和块索引展成时间线条目，能区分文本、思考和工具事件。 | 原生 `image` 内容块会投影成 `[图片]` 条目。AA 发出的消息可从 `aaAttachments` 恢复附件。该投影分支没有从原生 `image.data` 还原图片。 [Pi 历史投影][aa-pi] |
| agy | 通过 CLI 的 ACP 入口运行，接入通用 ACP 生命周期与消息处理。 | 本次未验证原生 agy 历史中的用户图片能否回读。 [agy 适配定义][aa-agy] |

从 AA 客户端发送的图片有独立链路。服务器保存上传内容及元数据，Connector 下载后交给 CLI，客户端可按会话和 `fileId` 取原件或缩略图。Codex 的源机路径读取也是可借鉴的取件方式，但能否取到取决于 Connector 和源文件，后续可以补成受会话权限约束的持久附件。 [附件服务][aa-attachments] · [缩略图接口][aa-thumbs]

## 2. T3 Code

**实时运行。** Codex 适配器监听 App Server 的 `item/agentMessage/delta` 和 `item/completed`。Claude 使用 Agent SDK `query` 和 `stream_event`，按消息和内容块的位置关联实时事件与完成消息。Pi 使用 SDK 会话，把消息、工具状态和工具结果映射为统一事件。agy 有独立 ACP 适配器，宣告支持应用内图片输入。本次追踪的批量 JSONL 扫描入口覆盖 Codex、Claude 和 Pi。服务端组织为消息、回合条目及运行状态。SQLite 事件和读模型分开，事件有 `sequence`、唯一 `event_id` 和 JSON payload，消息投影独立持久化。 [Codex 适配器][t3-codex] · [Claude 适配器][t3-claude] · [Pi 适配器][t3-pi] · [agy 适配器][t3-agy] · [SQLite 模式][t3-db]

**历史导入。** `AgentSessionScanner` 直接扫描 Codex、Claude Code 和 Pi 的转录文件，并保留各自的解析规则。Codex 识别 `event_msg/user_message` 和 `response_item/message`，在有回合信息时对齐同一回合的两类用户记录，并有文本兜底。Claude 去掉 sidechain、元数据和压缩摘要等记录。Pi 从文件末端的 entry 沿 `parentId` 回溯活跃分支。扫描器按结果顺序保留消息，有长度预算，裁剪时保留首条用户消息和最近历史。导入器用 provider 实例与原生会话确定 thread，按本次保留记录的索引生成稳定 ID 和 `ordinal`，保护已经出现非导入活动的 thread。适配器 `readThreadSnapshot` 的补导也检查是否已有本平台的运行，并在锁内提交导入结果和完成标记。 [扫描器][t3-scanner] · [Pi 分支][t3-pi-branch] · [导入消息][t3-import-message] · [导入检查][t3-import-guard] · [补导][t3-snapshot-import]

**图片。** 扫描器的 `extractText` 只保留 `text`、`input_text`、`output_text`。`messageEvents` 把导入后的 `attachments` 写成空数组，补导也只选择非空文本和时间。原生 CLI 文图混传会留下文字，只有图片且没有可见文字时整条可能被跳过。应用内发送支持单独上传到服务端文件目录，发送时认领已上传文件，消息记录附件元数据。那条链路也支持展示由运行时生成的附件，不能据此推定历史导入能恢复原生输入图片。 [文字提取][t3-text] · [导入消息][t3-import-message] · [附件上传][t3-upload] · [附件认领][t3-claim]

## 3. oneAgent 现状与差距

| 环节 | 已有 | 要补的能力 |
| --- | --- | --- |
| 原生采集 | 原生 JSONL 逐行解析，底层事件按引擎、原生会话、文件偏移和行内索引去重。Codex、Claude、Pi 已能从支持的用户图片块生成 Markdown。Base64 在源机按内容缓存。 | 保留消息内的原始块索引，并把已提取的 Claude UUID 等原生标识用于正式会话，其他引擎补齐可用的消息／回合标识。只留路径时尽早在源机保存可读字节。Pi 当前按文件顺序读入，仍需按 `id` 和 `parentId` 投影活跃分支，否则切分支后的文本和图片会同屏混入。 [采集](../pkg/collect/collect.go#L120) · [消息去重](../store/local/local.go#L63) · [图片缓存](../engine/media.go#L23) · [Pi 采集](../engine/pi_sessions.go#L11) · [Claude UUID](../engine/claude_sessions.go#L109) |
| 正式历史与 worker | daemon 已有统一会话和持久游标。历史补图用原始偏移和行内索引定位。worker 和 native 之间会按标准化文本、时间窗口和匹配顺序对齐，再按事件时间稳定排序。 | 统一消息身份应独立于可变正文和附件。当前 native alias 含 payload 哈希，worker 匹配会去掉图片，纯图片还共用 `[images]`。同文异图或两条纯图在同一窗口内可能串接。保留可信原生顺序和分支，限制启发式匹配的用途。 [来源身份](../daemon/conversation_snapshot.go#L133) · [worker 对齐](../daemon/conversation_merge.go#L20) · [匹配文本](../daemon/conversation_merge.go#L218) · [旧记录补图](../daemon/conversation_media.go#L25) |
| 跨端 | Gateway 同步采集事件里的引用，源机桌面能显示可读本地图片。 | 持久化图片与消息的关联，上传图片字节，按所属会话权限供桌面和手机取回。图片引用可先同步，图片到达后更新已有位置。 [上传采集事件](../daemon/uploader.go#L193) · [桌面远程文件处理](../app/desktop/internal/view/files.go#L178) |

## 4. 导入后如何保持顺序和归属

1. **每条原生用户消息保留一个气泡。** 原生 `text → image A → text → image B` 导入后保留这个内容块顺序。同一张图在两条消息中出现两次，就显示两次。纯图片也是正常消息。工具图片留在自己的工具结果条目里，用原生调用 ID 关联工具调用。
2. **分别保存消息身份、顺序和图片身份。** 消息优先用源机器、CLI、原生会话以及有效的原生消息 ID。只有部分记录带 ID 时，由适配器明确两种记录如何对应。没有可用 ID 时，同一份日志用文件代际、字节偏移和行内事件索引标识来源。展示顺序用原生回合／活跃分支内的位置，单文件没有更强顺序时用记录顺序。沿用现有持久游标同步变更。每个图片位置用消息身份加块索引区分，文件字节可继续用 SHA-256 复用。
3. **让采集先提交消息和附件位置。** 图片内嵌时先解码到源机缓存，路径型输入在源机按 CLI 语义解析，文件可读时缓存当时的字节。只剩视觉标记、文件已删、文件不可读或原始路径已无法解析时，原气泡原位显示图片状态。文件后来被覆盖且缺少原始字节或摘要时，无法验证当前路径中的文件是否为当时发送的图片。已有缓存可重试上传，完成后只更新对应图片块。远端详情和手机按需获取缩略图或原图，基础信息流只发摘要。原生记录中从未保存过的图片位置或字节无法事后重建。
4. **明确导入和实时记录的交界。** 导入固定一个源文件快照边界，提交消息和游标后从边界继续追尾。实时订阅已显示的条目通过可信来源别名归到同一个 ID。重导相同边界幂等。文件截断、重写或 Pi 分支切换时重算受影响的原生投影，保留可证明相同的消息 ID，并用现有重置语义通知客户端。没有可信映射时保留来源记录，避免把旧偏移上不同的消息合并。
5. **把临时气泡和正式历史的合并分开。** App 发出的临时气泡仍放内存，由发送目标的结果更新发送状态。采集到边界之后的新 `user` 消息时，文本可以帮助确认临时气泡。图片消息在两侧都有内容摘要时也校验图片顺序。相同文本、多次纯图、原生 CLI 并发且缺少可靠来源时，保留歧义，需要时以正式记录刷新页面。两份持久记录只在有原生 ID、明确来源映射或受控写入边界能证明同一消息时合并。接管前已经采集的外部输入保持原样。

## 5. 验证与验收

- **真实 CLI 样本。** 用两张合成 PNG 分别测试 Codex `0.166.0`（`exec -i`）、Claude Code `2.1.318`（CLI 的 `stream-json` 输入）、Pi `1.5.0`（`@文件`）。Codex 写下两个 `input_image` data URL，Claude 和 Pi 写下两个 Base64 图片块。把三条真实记录分别交给 oneAgent 现有解析器，裁剪后每条仍是一条用户消息，包含两张可读图片。图片顺序和字节摘要都与原图一致。Claude 后续请求遇到鉴权错误，Codex 和 Pi 未在探针时限内完成回复。本次实测覆盖 CLI 写入本地历史和 oneAgent 解析，agy 未做图片试验。
- 本次通过 oneAgent 六项现有 Go 测试，覆盖 Codex、Claude、Pi 图片解析和裁剪、工具媒体、旧记录补图、worker/native 合并和重启后的游标。直接执行了 Agents Anywhere 四个 Claude 内嵌媒体单测，确认工具结果占位逻辑。T3 Code 以源码和测试定义核对，未启动服务或 Web。没有运行桌面和手机端的端到端导入。
- 实施后应使用同一份原生记录分别做一次性导入、增量采集、断线重放、同文件重导，比较消息 ID、顺序、块位置和图片字节摘要。样本至少包含文图交错、纯图、连续同文异图、不同路径同名、同图重复出现、损坏图、图片晚到、日志重写及 Pi 切分支。
- 跨端验收以源机 CLI 发出的图片为起点。源机在线时导入，在另一台桌面和手机回看。字节同步后源机离线仍可看。字节缺失时原位显示状态。未授权客户端无法下载。手动 CLI 与 oneAgent 同文并发时，两条正式用户记录仍按来源完整显示。

[aa-identity]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/docs/runtime-protocol/timeline-identity.md
[aa-model]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/core/models.py#L1044-L1064
[aa-store]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/infra/timeline_store.py#L47-L91
[aa-codex-reader]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/codex/sessions/reader.py#L531-L594
[aa-codex-images]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/codex/timeline/projection.py#L681-L794
[aa-web-image]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/web-next/src/components/session/message-attachments.tsx#L269-L310
[aa-claude-sdk]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/claude/sdk/history.py#L47-L66
[aa-claude-history]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/claude/sessions/reader.py#L319-L399
[aa-claude-inline]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/claude/timeline/inline_media.py#L1-L70
[aa-pi]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/acp/profiles/pi/history.py#L230-L316
[aa-agy]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/acp/profiles/antigravity/definition.py
[aa-attachments]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/services/attachments.py#L226-L273
[aa-thumbs]: https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/sessions_fs.py#L102-L135
[t3-codex]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/Adapters/CodexAdapterV2.ts#L4834-L4850
[t3-claude]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/Adapters/ClaudeAdapterV2.ts#L10715-L10815
[t3-pi]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/packages/provider-pi/src/server/adapter.ts
[t3-agy]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/Adapters/AntigravityAdapterV2.ts
[t3-db]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/persistence/Migrations/055_OrchestrationV2.ts
[t3-scanner]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionScanner.ts#L538-L737
[t3-pi-branch]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionScanner.ts#L460-L490
[t3-import-message]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionImporter.ts#L112-L195
[t3-import-guard]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionImporter.ts#L270-L370
[t3-snapshot-import]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionImporter.ts#L507-L596
[t3-text]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionScanner.ts#L308-L321
[t3-upload]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/assets/AttachmentUpload.ts#L150-L262
[t3-claim]: https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/AttachmentClaims.ts
