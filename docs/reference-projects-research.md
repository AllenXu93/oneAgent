# Agents Anywhere 与 T3 Code 的其他实现参考

调研 · 2026-11-20 · Agents Anywhere `b364f42`、T3 Code `66235c7`

本次核对两个项目的固定提交。各 CLI 的消息解析、原生导入和图片已有 [专题调研](cli-message-import-research.md)。其他产品入口及 oneAgent 支持程度见 [产品功能对照](product-capability-research.md)。

## 会话消息之外的功能

| 方向 | 参考做法 | oneAgent 可以怎么用 |
| --- | --- | --- |
| 跨引擎接力 | T3 Code 在预算内保留原始诉求、最近问答和必要的执行结果，保留入选消息的角色与顺序。省略的历史留引用，新请求单独传入。 [上下文交接](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/portable-handoffs.md#L3-L27) | 当前 `new --from` 的历史超出 200 条或 32 KiB 时会整体退化。优先改为按目标引擎预算选取部分历史，并告诉用户省略了什么。需要回看时仍可按来源会话和轮次定位。 [当前导入策略](usage.md#换引擎接着聊) |
| 代码变更审阅 | T3 Code 区分轮次实际改动、分支整体 diff 和 PR diff。轮次视图排除 pull 或 merge 带进来的无关改动，同时保留该轮解决冲突的修改。 [轮次差异](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/source-control.md#L6-L21) | 已有 workspace 和 worktree，可先让归属 daemon 记录可验证的轮次基线与最终变更，桌面和手机按文件只读查看。工作树有并发修改或无法准确归因时，明确显示基线区间。Git 回退需另行核对原生会话上下文。 [worktree 实现](../pkg/workspace/worktree.go#L32) |
| 跨设备审批与补充输入 | Agents Anywhere 把工具审批、选择与表单映射成会话里的交互卡片。回复带请求版本、执行方代际和操作 ID。 [交互卡片](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/web-next/src/components/session/session-approval-card.tsx#L57-L83) | oneAgent 现有驱动以免审批运行。支持原生交互的引擎可以先增加显式启用的交互模式，由归属 daemon 核对请求仍有效，再将用户决定转给驱动。两台设备看到同一条待处理项，任一端处理后同步状态。 [现有审批模式](design.md#6-审批) |
| 手机后台通知 | T3 Code 的通知覆盖完成、失败、待审批和待输入，点击进入对应会话。后台投递独立于手机连接工作环境的 WebSocket。 [移动通知](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/mobile-notifications.md#L1-L15) | oneAgent 的移动端已有推送规划，可先按已关注会话发送终态通知，再接待处理请求。Gateway 根据已持久化的轮次或请求事件去重，手机从深链接打开后先核对最新状态。 [移动端现有规划](mobile-app-design.md#8-通知与后台) |
| 设备接入 | Agents Anywhere 将限时配对码和登录后认领拆成两步，连接端等待配对结果。 [配对 API](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/pairing.py#L21-L60) | oneAgent 可将手机手填 Gateway 地址与令牌的流程扩展为扫码接入。短期凭据兑换成可按设备撤销的窄权限凭据。兑换与撤销需要 Gateway 有对应的设备授权能力。 [现有移动鉴权](../app/mobile/src/lib/auth.tsx#L39) |

优先做跨引擎接力和轮次变更查看，两项都能沿用已有入口。审批与后台推送共享待处理状态，可以在消息身份与回执落地后衔接。Agents Anywhere 的统一目标模式也有可用设计，例如区分目标状态与执行状态、恢复前对账原生能力。oneAgent 的目标功能尚无对应入口，可在需要跨多轮任务时单独评估。 [目标模式](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/docs/api/goals.md#L3-L41)

## 同步和运行恢复

| 参考 | 实现与 oneAgent 的用法 |
| --- | --- |
| Agents Anywhere 的单会话同步与恢复 | `RuntimeSyncRunner` 把后台同步放在 WebSocket 主循环之外。会话元数据可独立推送。重连分批补历史，被拒收的时间线按会话退避，期间仍可更新摘要。oneAgent 可让首扫、重建、正式同步和实时草稿有独立队列与预算。打开会话先给尾页并接通实时流，大文件或坏会话的退避局限在该来源。 [后台同步](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/server/runtime_sync.py#L348-L429) |
| Agents Anywhere 的 Codex 原生索引 | 可选只读索引以 rollout 文件信息验证投影，新索引不可用时已有历史读取路径仍可工作。oneAgent 已读取原生标题库，可等首扫瓶颈被量化后，再评估把只读索引用于来源定位与历史分页。文件进度和分支仍由驱动掌握。 [原生索引](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/connector/runtimes/codex/sessions/history_index.py#L199-L228) · [Connector 文档](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/connector/README.md) |
| T3 Code 的实时流合并与有界重连 | T3 对可覆盖的整块实时更新开短窗口，保留幸存更新的原顺序，遇到完结等不可覆盖事件或同步标记立即刷新。详情重连按事件数和编码字节数决定重放或发送新快照。oneAgent 的增量是追加语义，适合把连续片段拼成一个带序号区间的帧，积压时用当前块快照修复。正式消息和终态到达前先排出已有草稿更新。 [实时合并](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/ThreadLiveEventCoalescer.ts#L18-L76) · [重连策略](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/orchestration-v2/ThreadStream.ts#L82-L114) |
| 两个项目的发送恢复 | Agents Anywhere 以会话为单位唤醒队列，用数据库认领防并发取走，扫描补上丢失唤醒并处理悬挂发送。T3 把命令回执、事件、投影和待执行副作用一并提交，实际调用 provider 后才记录运转结果。oneAgent 可以沿用现有发送路由和队列，在归属 daemon 带上稳定请求 ID、已接受与实际执行结果。响应丢失时先查回执，无法确定时保留「结果未知」。 [AA 队列](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/services/session_message_queue.py#L324-L430) · [T3 执行边界](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/internals/overview.md#durable-intent-and-side-effects) |
| T3 Code 的大文件读取 | 将目录发现和详细历史读取分开，JSON 逐段解析并选择字段，对扫描字节数、历史内存与消息条数设置不同上限。oneAgent 可用单次时间片、正文窗口和独立图片字节预算，分别约束首扫与附件导入，并在剩余源上继续推进。T3 的可见历史条数是其导入策略，oneAgent 按自己的完整归档与分页需求决定。 [导入上限](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionScanner.ts#L79-L95) · [选择性读取](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/project/AgentSessionScanner.ts#L1271-L1398) |

## 后续可单独评估

- **既有 Codex 进程接管。** Agents Anywhere 的 IDE／桌面 IPC 先发现 thread owner，再以 follower 身份收快照与补丁，必要时由 owner 启动轮次。它也记录了各入口的可见范围。若 oneAgent 要让用户从原生 Codex 桌面或 IDE 继续操作，可单独验证受支持版本与入口；监听原生落盘可继续服务其他来源。 [接管记录](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/docs/codex-ipc-takeover.md)
- **代码改动与会话协同。** T3 把 provider 轮次结束与 Git checkpoint 的后续结算拆开。oneAgent 的快照、跨机查询和界面状态见 [逐轮审阅设计](session-results.md#按文件查看逐轮改动)。

这轮比对以源码与项目文档为依据。上述产品功能未做两端真机验证。真实 CLI 原生文件探针及其限制见 [历史和图片验证](cli-message-import-research.md#5-验证与验收)。
