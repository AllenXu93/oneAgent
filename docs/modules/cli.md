# 入口与能力包指引

命令入口位于 `app/cli`。本指引也覆盖 `pkg/` 下的 `clis`、`collect`、`workspace`、`workitem`、`workinstruction`、`fleet`、`gatewayclient` 这些围绕入口的包。

## cli

- `cli` 只做四件事：解析 flag、调用能力包、格式化输出、决定退出码。
- 每个命令一个文件；命令之间不互相调用，公共参数解析放 `options` 一类的小结构。
- 需要结构化输出时，输出能力包返回的类型，不在 `cli` 里另建 DTO。
- 不在 `cli` 里访问数据库、拼接 SQL、启动进程；这些都通过 `session`/`daemon`/`fleet`。
- 错误文案面向用户，可以中文；退出码区分“用法错误”和“执行失败”。

## clis

- 负责 CLI 的发现、安装、升级、模型列表和用量；每个 CLI 的差异来自 `engine` 的驱动声明。
- 安装/升级要有可重入的步骤和明确的错误；不要假设网络或包管理器一定存在。
- 输出既有给人看的文本，也有 `--json` 的结构；两者来自同一份数据。

## collect

- 只负责“发现文件 + 解析成 `store.Event` + 报告读取进度”，不写数据库、不发通知。
- 一个文件失败不影响其他文件；错误按文件聚合返回。
- 解析基于字节偏移，必须能从中断处继续；新增格式时补一个真实的片段样例。
- 不认识的事件保留为原始事件，不丢弃。

## workspace

- 注册表是唯一事实来源；路径解析、worktree 创建都走 `Registry`/`Resolver`。
- 不假设目录存在；所有文件操作返回可判断的错误。
- 跨机器身份（workspace ID）与本机路径分开，不要把绝对路径写进共享数据。

## memory

`memory` 管理[项目记忆](../project-memory.md)的本地文件、写入与召回。项目边界由 `workspace.ProjectRoot` 确定，CLI 只解析和展示，session worker 在启动普通轮次前附加运行上下文，成功结束后发布可选的异步提取任务。memory 负责筛选、队列、离线分类和每日整理。set 和 learn 可用 --type 指定事实或偏好，以 --ttl 或 --until 设置临时有效期。list 展示两层，search 和 recall 只匹配当前有效值。

## workitem / workinstruction

- `workitem` 负责内容校验、去重、事项归属和检索。读写走 `store.WorkRepository`，由 `store/local` 维护独立的 `work.db`。检索由 `session` 组合只读存储与事项服务，复用已确认事项的汇总规则。只有 daemon 能提交已核对的会话和轮次。
- `workinstruction` 负责生成和维护个人指令。安装与移除都先生成变更计划，显式应用时再校验文件内容。不得顺带更改 Hook 或工具权限。
- `work status` 复用只读事项库入口，以聚合查询统计回执，不读取上报内容。`work storage` 独立读取本机目录和进程占用，跳过受保护路径，不连接 daemon。
- 命令与参数见[使用指南](../usage.md#本地事项管理)，本机 socket 契约见[协议](../protocol.md#本地事项扩展)。

## fleet / gatewayclient

- `fleet` 通过共享数据库访问其他机器，负责在线判断、命令下发和读取；不启动本机 daemon。
- `gatewayclient` 是 HTTP 客户端，不接触数据库；超时、重试、TLS 配置通过 `Options` 传入。
- 两者都返回可判断的错误（离线、鉴权失败、网关错误），由入口决定文案。
- 新增远端命令时，先加协议文档和两端测试，再改客户端。
