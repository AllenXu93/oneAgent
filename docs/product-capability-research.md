# Agents Anywhere、T3 Code 与 oneAgent 的产品功能对照

调研 · 2026-11-20 · oneAgent `1dad9ab`、Agents Anywhere `b364f42`、T3 Code `66235c7`

按固定提交的代码和产品文档核对桌面、手机和服务端接口。「部分」表示 oneAgent 有相关入口或底层能力。「未发现」表示在本次覆盖的 oneAgent 版本中未找到产品入口或对应服务。参考项目的能力说明来自实现和官方文档，未跑真机或全套产品流程。消息、导入与流式处理另见 [实现调研](reference-projects-research.md)。

## 工作结果与跨设备接手

| 功能 | 对照项目 | oneAgent 现状及可用做法 |
| --- | --- | --- |
| 逐轮代码改动、分支与 PR 审阅 | T3 Code 在手机和桌面提供轮次 diff，另有分支比较和 PR 详情、评论与审阅。 [源代码管理](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/source-control.md#L6-L21) · [PR 审阅](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/source-control.md#L193-L230) | **部分。** 已有 worktree 和会话文件引用，有条件先做本轮只读审阅。PR 的目标分支、评论和提交是独立产品能力，可等用户有在手机审阅的需求时再扩。 [逐轮审阅设计](session-results.md#按文件查看逐轮改动) |
| 手机打开工作机上的文件和运行产物 | Agents Anywhere 可经 Connector 浏览目录及文件。T3 Code 能把 Agent 生成的 HTML 图表、报告和本地图片作为会话里的可查看产物。 [文件 API](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/connector_files.py#L57-L94) · [可视回复](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/html-renders.md#L3-L17) | **部分。** 桌面可以从当前转录提取文件引用，本机可打开，远端提示路径所在机器。图片附件设计可以作为基础，优先做会话产物的只读预览及下载，例如截图、日志片段、报告。实际打开 HTML 时需要隔离执行环境。 [现有文件入口](../app/desktop/internal/view/files.go#L214) · [只读产物设计](session-results.md#只读产物) |
| 手机上预览正在运行的网页 | T3 Code 有工作机端口发现和会话里的手机预览页面。这适用于 Agent 启动开发服务后在手机验收页面。 [端口发现](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/server/src/preview/PortScanner.ts#L31-L59) · [手机预览入口](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/apps/mobile/src/features/threads/thread-preview-route.tsx) | **未发现。** 第一阶段可先支持已生成截图和静态产物。动态预览需要按工作环境授权、用户选择具体服务及关闭预览后的资源回收，适合有移动端验收需求时再加。 |
| 原地终端 | Agents Anywhere 的 Connector 提供终端输入、快照和流。T3 Code 在环境端保留有上限的终端回看，手机重连继续看。 [终端接口](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/connector_terminal.py#L440-L505) · [终端回看](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/terminal.md#L30-L50) | **部分。** oneAgent `attach` 能在归属机器把本地终端交给原生 CLI。App 内的跨设备交互终端和可恢复终端输出仍是缺口。附带任务查看优先使用现有会话工具日志，终端输入应独立授权。 [现有 attach](usage.md#接管会话attach) |
| 待审批、补充信息与手机后台通知 | Agents Anywhere 用带请求版本和操作 ID 的交互卡片收集决定。T3 Code 在后台提醒完成、失败、待批准和待输入，点开回到目标会话。 [交互卡片](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/web-next/src/components/session/session-approval-card.tsx#L57-L83) · [移动通知](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/mobile-notifications.md#L1-L15) | **部分。** oneAgent 有会话状态和 agent 之间的完成通知，手机锁屏推送仍在规划，现行驱动采用免审批。可以先做关注会话的完成或失败提醒，再接有原生交互能力的驱动。 [会话间通知](../daemon/session_watch.go#L97) · [审批现状](design.md#6-审批) · [推送规划](mobile-app-design.md#8-通知与后台) |
| 换引擎继续同一任务 | T3 Code 按预算选择关键历史，保留引用，并给新指令留空间。 [便携式交接](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/portable-handoffs.md#L3-L27) | **部分。** oneAgent 已有 `new --from`。适合优化长历史保留策略，并在桌面和手机提供从当前轮「换引擎继续」的入口。 [现有迁移](usage.md#换引擎接着聊) |

## 自动化、协作和交互

| 功能 | 对照项目 | oneAgent 现状及可用做法 |
| --- | --- | --- |
| 一次性、周期任务和 Webhook | T3 Code 可从手机选机器、项目、时区和触发条件，指定每次新会话或在同一会话运行，并查看、暂停或删除任务。Webhook 可配置验签。Agents Anywhere 另有 Claude 原生定时任务的进程保活和恢复。 [T3 调度](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/project-settings.md#L81-L137) · [AA 原生调度](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/docs/claude-scheduled-tasks.md#L1-L35) | **未发现。** 现有发送队列可等待上一轮、会话可注册完成回调，但没有独立的计划、触发历史或暂停入口。先提供一次性或周期任务，显示归属机器、下次运行和最近结果。机器离线后的补跑策略应明确；Webhook 后续按实际 CI 需求加入。 |
| 多轮目标 | Agents Anywhere 用统一目标栏显示目标状态和执行状态，依赖各 Runtime 的原生续跑，支持暂停、恢复和回执核对。 [目标模式](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/docs/api/goals.md#L3-L41) | **未发现。** 现有跨会话完成通知和 finalizer 是宿主控制接口。原生目标可作为独立会话状态，先对支持原生目标的引擎验证，预算或失败原因按原生能力展示。 [现有 finalizer](design.md#一轮结束后等宿主处理finalizer) |
| 分享结果与访客协作 | Agents Anywhere 可以将选中的助手消息或会话存为分享快照。T3 Code 的访客链接能跟看会话，访客提交的消息须由所有者确认后才执行。 [AA 分享接口](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/shares.py#L32-L104) · [T3 访客](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/guest-links.md#L3-L33) | **未发现。** 现有设备读或控制令牌覆盖 Gateway 访问。协作有需求时先做单轮只读分享，创建者预览并选择正文和附件，支持过期和撤销；访客输入可后续评估。 [现有鉴权](../gateway/gateway.go#L245) |
| 手机扫码接入 | Agents Anywhere 使用限时配对码，由登录方认领，设备端随后领取结果。 [AA 配对](https://github.com/anywhere-labs/Agents-Anywhere/blob/b364f42d2f3fa19797f633ea05d3d43b2d6f6e4a/server/agent_server/api/pairing.py#L21-L60) | **部分。** 已有手填 Gateway 和令牌。若新设备接入是痛点，可以用短期配对码兑换可撤销的设备凭据。 [现有登录](../app/mobile/src/lib/auth.tsx#L39) |
| 语音输入 | T3 Code 手机默认在设备上转写，也可选指定环境转写。 [语音输入](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/voice-input.md#L3-L35) | **未发现专用入口。** 现有文本输入可继续使用系统键盘听写。只有需要免手操作、专用术语或可选转写模型时，才值得独立做录音与转写流程。 |
| 项目与机器级默认值 | T3 Code 单独显示设备偏好、环境默认值和项目覆盖，能看到某个设置的来源。 [配置继承](https://github.com/pingdotgg/t3code/blob/66235c7f2a92677b8356a61ecaca6e5a7a96ebb8/docs/user/project-settings.md#L3-L38) | **部分。** oneAgent 有 workspace、会话模型与桌面默认配置。跨端按项目和机器复用启动参数时，可以显式显示继承来源和回退规则。 [桌面默认配置](../app/desktop/internal/source/prefs.go#L11) · [会话配置](../session/manager.go#L92) |

## 建议顺序

1. **先补手机上看结果的能力。** 逐轮 diff、生成产物预览和关注会话的完成／失败提醒共用会话身份、访问权限和缓存。点击提醒后可回到对应轮次查看结果。 [本轮结果入口](session-results.md#通知回到原轮次)
2. **再补手机上接手的能力。** 先做结构化待办与原生审批，再评估远程终端。定时任务是独立入口，可从最常用的周期执行与运行记录起步。
3. **有协作需求再做分享。** 只读结果快照能覆盖复盘和交接，访客控制、PR 写入及自动发布有各自的权限模型，适合单独评估。
