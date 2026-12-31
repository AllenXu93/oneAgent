# oneAgent

[English](README.md) · **简体中文**　｜　[使用指南](docs/usage.md) · [桌面端](app/desktop/README.md) · [手机端](mobile/README.md)

**照常用你熟悉的编程 Agent，随时换个入口继续同一段对话。**

oneAgent 无侵入接入 **Codex、Claude Code、Grok、Pi 和 Antigravity**。无需改造原有 CLI，也不必从 oneAgent 启动每个任务。

![同一个会话，两个入口。在原生 CLI 中开始，在 oneAgent 中接着聊，也能回到原来的终端工具。](docs/images/oneagent-workflow-zh.webp)

## 为什么用 oneAgent

- **同一会话，双向接续。** 在终端用 Codex 开始工作，离开电脑后用手机查看进度、追加要求。回到工位，还能用原生 Codex 接着做，省去复制上下文的步骤。
- **多个 Agent，共用一个工作区。** 让 Codex 写代码，交给 Claude Code 审查。实现和审查各有独立会话，在同一任务下就能对照意见与改动。
- **多台机器，一处掌握进度。** 集中查看笔记本和远端开发机上的任务，找到等待你确认的请求，按轮次核对代码改动和结果。

## 桌面与手机

同一条「修复重试逻辑」会话。桌面端同时展示项目列表和代码，手机端可以查看测试结果、继续追问。

<p align="center">
  <img src="docs/images/oneagent-desktop.png" width="74%" alt="桌面端展示多个 Agent 的会话，以及 Codex 的代码和测试结果">
  <img src="docs/images/oneagent-mobile.png" width="24%" alt="手机端打开同一条 Codex 会话，显示代码、测试结果和输入框">
</p>

*使用演示数据渲染。手机图来自移动客户端的 Web 预览。*

## 架构

Agent 在代码所在的机器上运行。本机服务读取原生会话记录，通过各 CLI 的续聊能力接手任务。会话空闲时可以切换操作入口，避免两个进程同时写入。

```mermaid
flowchart LR
    T["原生终端"] <--> C["Agent CLI"]
    C <--> D["本机服务 · daemon"]
    D <--> A["桌面端"]
    D <--> G["自托管网关"]
    G <--> P["手机端 · Web"]
    G <--> R["其他开发机的 daemon"]
```

单机使用无需网关。需要跨设备访问时，再配置[自托管网关](docs/mobile-gateway.md)和设备权限。

[架构设计](docs/architecture.md) · [文档索引](docs/INDEX.md) · [安全说明](SECURITY.md) · [参与贡献](CONTRIBUTING.md) · [MIT 许可证](LICENSE)
