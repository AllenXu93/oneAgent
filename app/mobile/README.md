# oneAgent mobile

Expo (React Native) client for the gateway. The phone reads sessions and sends
messages; every agent keeps running on its own machine.

## Run

```bash
npm install
npx expo start --ios     # Expo Go in the simulator
```

## 会话、工作空间与看板

首页底部可切换会话、工作空间和看板，右侧是设置。再次点击当前标签可回到顶部。
搜索默认查找会话、项目和 Agent。切到「消息内容」后，可在已同步的历史里搜索自己和 Agent 的正文。
结果按入库顺序倒序排列，点开可预览命中片段和前文，不会标为已读。点「进入对话」打开正常会话。
可组合使用机器、时间、工作空间和 Agent 筛选，时间筛选按会话最近更新时间计算。
正文搜索需要[支持消息搜索的网关](../../docs/mobile-gateway.md#消息搜索)，旧网关仍可搜索会话。

看板顶部可直接多选工作空间和选择最近更新时间，与通用筛选共用条件。看板中的置顶会话同样受时间限制，命中的子会话仍保留父级作为上下文。
看板按待回答、运行中、失败和其他会话排列，同一主会话及其子 Agent 只归入一个分组。
分组数字按主会话家族计数，顶部快捷筛选数字按匹配项计数。看板默认展开有待回答子任务的分支，
可以手动折叠。折叠时仍能看到待回答提示。普通子 Agent 不计入未读，独立分叉不受影响。

点按看板中的会话，才会读取最近的对话片段。预览仅显示最多三条用户或助手消息，图片以文字标识，
不加载附件、不标记已读。预览可手动刷新。点击「进入对话」打开完整记录。
「设置 → 外观」的主题、列表密度和对话字号保存在本设备，切换网关时仍然生效。

## 用量与价格

在「设置 → 用量与价格」选择今天、昨天、近 3 天、近 7 天或近 30 天。使用手机本地日期，单日按小时展示，跨日按天展示。点费用、Token 或调用次数切换趋势和排行，点柱形查看对应时段。切换模型、Agent、工作空间或机器后可点一行缩小范围，点顶部条件移除。

Token 包含输入、输出、缓存读和缓存写。预估费用使用网关返回的美元金额，部分已定价时显示已知下限，未定价时仍显示调用和 Token。会话中的「用量与费用」仅统计该会话的模型汇总。

底部弹窗使用渐变遮罩和上浮淡入。会话菜单内的重命名、用量和终端共用同一弹窗，从轮次结果查看原图时可直接返回。弹窗与应用内完成通知横幅跟随系统减少动态效果设置。系统确认框和系统选择器保留原生动效。

## 新建会话

在手机上预览图片时，单指下拉一段距离或快速下甩即可返回。短拖松手会回弹。图片放大后，单指拖动用于查看细节，缩回初始比例后再下拉退出。

点首页右上角的加号进入空白对话。在输入框上方选择 Agent、机器和目录。输入框底部可选模型、思考等级，支持 Fast 的模型还会显示闪电按钮。支持首条消息带图或只发图片。先选目录或先输入均可，缺少目录时发送箭头会打开选择器，确认目录后再次点发送。

点最近使用的项目可直接选中。点输入区上方的工作目录可搜索工作空间、项目和路径，也可粘贴或填写完整路径。
点「浏览远端目录」逐级进入文件夹，向上箭头返回上级，点「选择此目录」确认。切换机器会清空目录，切换 Agent 会保留目录。

远端浏览需要网关和目标机器均支持命令版本 15，需要控制权限和目标机器开启 `accept_commands`。默认浏览 daemon 用户主目录，可在目标机的 [remote] 下配置 `browse_roots`，详见[网关约定](../../docs/mobile-gateway.md#远端目录浏览)。旧版仍可从已知路径选择或手动输入。

## 会话层级与项目归属

子 Agent 根据机器、引擎和原生线程 ID 归到主会话下面，会话与工作空间视图默认折叠。
点击箭头展开子 Agent，点击会话正文进入对话，两种操作互不影响。
普通分叉会话独立显示；父会话尚未同步或关系异常时，会话仍可访问。

原生项目按 Codex 提供的项目身份与根目录分组，并保留目录层级；
worktree 会话跟随原项目显示，实际会话操作继续使用它自己的执行目录。
会话列表右上显示运行或异常状态，右下显示更新时间。子 Agent 展开按钮独立于时间和状态。
长按或左滑可置顶和取消置顶。置顶会话第二行显示图钉，点列表顶部的「置顶」即可筛选。旧版已关注的会话也会显示为置顶。

会话、目录、工作空间视图均保留父子关系。搜索会话或只看活跃、未读时，
会临时展开命中会话的祖先，清除筛选后恢复原来的折叠状态。
旧网关缺少这些字段时，仍按原有目录和工作空间显示。

```bash
npm test                # Node 内置测试，建议使用 Node 24
npm run typecheck
npm run lint
```

`npm run web` 使用 Expo SDK 对应的 `react-native-web` 预览这些交互。
`npx expo export --platform all` 可检查 iOS、Android 和 Web 导出；
原生导出产物是 Hermes 字节码，不等于已签名安装包，真机运行仍需原生构建。

## 登录与切换连接

首次连接时填入 HTTPS 网关地址和网关令牌。地址可带端口，省略协议时默认使用 HTTPS，不接受路径、查询参数和内嵌凭据。需要发送命令时，使用 `[gateway.tokens]` 中具有 `control = true` 权限的令牌。
登录时验证会话读取权限，发送命令的权限仍由网关判断。

在「设置 → 连接与机器」更换地址时，需要重新输入目标网关的令牌。验证失败会保留原连接。
手机端保存新地址前先清空旧令牌，再按地址、令牌的顺序写入。如果保存中断，下次启动可能需要重新登录。
切换连接后，首页搜索条件和新建会话草稿会重置。已读、旧版关注记录和本地标题按网关和令牌隔离。旧版本未标明连接的本地记录不会自动迁移。

## 弱网与离线恢复

原生端在上传前保存待确认请求。回到新建页或原会话时先查询回执，继续原请求会复用请求 ID 和已上传的图片。放弃本机记录不会撤销远端任务。如果旧网关不支持[新建回执](../../docs/mobile-gateway.md)，请先在会话列表核实是否已创建。排队列表在打开、重连和操作后从归属机器刷新。

待确认记录有效期为 24 小时，未发送的续聊草稿仅在本次登录的内存中短期保留。图片临时文件被系统回收后需要重新选择。详见[会话缓存](../../docs/app-session-cache.md)。

Node 24.2 prints engine warnings from React Native's package metadata (it asks
for 24.3). The bundle builds and runs; upgrade Node only if Metro complains.

## 完成提醒

登录后，手机前台从网关接收完成和失败提醒。点击横幅或系统通知可查看对应轮次。
「设置 → 通知 → 系统通知」开启后，前台轮次完成会立即弹出系统横幅；权限未开启时自动退回 App 内横幅。
「预览会话标题」默认关闭，需为每个连接单独开启，不沿用旧版本的全局设置。旧通知超出最近 1600 条事件时，支持分页的网关可以继续向前查找本轮。
锁屏与后台推送还需要在构建时提供
`extra.eas.projectId` 或 `EAS_PROJECT_ID`、配置对应平台的 APNs／FCM 凭据，并在网关启用 Expo 推送。
iOS 真机后台推送需要具备推送能力的 Apple Developer 团队、带 aps-environment 的签名及该应用对应的 APNs 凭据。应在构建时设置项目 ID，再安装新包。仅在网关打开开关无法改变旧包的签名。
「测试本机通知」只检查系统展示权限。「已向网关注册推送」表示设备绑定成功。验收时请把 App 切到后台，等待主会话实际结束，核对助理汇报、系统通知及点击后的目标助理。首次注册只记录当前进度，不补发过去的通知。

Android 构建还需通过 `android.googleServicesFile` 指向项目的 Firebase 配置文件。
缺少项目标识的构建仍可用本地系统通知覆盖前台轮次；Expo Go 使用 App 内横幅和已有未读入口。
[Expo SDK 58 Notifications](https://docs.expo.dev/versions/v58.0.0/sdk/notifications/)

## Trusting the gateway certificate

The gateway uses a self-signed CA. React Native validates certificates like
Safari and has no "continue anyway" button.

Simulator:

```bash
xcrun simctl keychain booted add-root-cert ~/.config/oneagent/gateway.pem
```

iPhone: AirDrop or serve `gateway.pem`, install the profile, then enable full
trust under 设置 → 通用 → VPN 与设备管理 → 证书信任设置.

For TestFlight or App Store distribution, replace the self-signed certificate
with a publicly trusted one (domain + Let's Encrypt, or Tailscale `ts.net`).
Installing a private CA is acceptable for a personal build, not for strangers.

## Layout

```
src/app/_layout.tsx     Stack, theme, auth provider
src/app/index.tsx       session list, recent/workspace views, search, machines
src/app/session.tsx     transcript, chat/full views, composer with model/effort
src/app/new.tsx         new session on a chosen machine
src/app/settings.tsx    login, gateway, token, sign out
src/lib/api.ts          gateway JSON types and fetch wrapper
src/lib/auth.tsx        connection lifecycle and sign out
src/lib/connection.ts   gateway validation and paired credential storage
src/lib/theme.ts        light and dark palettes with mobile status colors
src/lib/turns.ts        groups events into turns and picks what the fold holds
src/components/         turn rendering, markdown, composer, sheets
```

The transcript reads one turn at a time, as the desktop does: the prompts and
the answer stay visible, and the thinking, tool calls and intermediate replies
fold into one line ("用时 …" / "运行步骤") that opens into an activity log, with
a 收起 button at its foot. Near the top of the list the client requests an
earlier page using the gateway cursor. A refresh preserves loaded pages when
the new window overlaps the previous one with consistent message identities.

The token lives in the iOS Keychain via `expo-secure-store`, never in plain
storage. Agent markdown is rendered to native Text nodes, so no HTML sanitizer
is involved. The UI follows the desktop: same information architecture, same
palette (light and dark), no extra tabs.

## Known gaps

- List loads the newest 200 sessions; keyset pagination and server-side search
  are designed but not in the gateway yet.
- The list filters titles, agent paths, native projects, working directories and
  workspaces on the device.
- Native Codex projects take precedence; other sessions in the workspace view
  group by `workspace_id`. A machine only reports that ID
  after its daemon has updated its workspace registry; older rows fall back to
  the local workspace name until the next collection.
- Commands are still synchronous behind the gateway's 30-second window; long
  turns show a timeout even though they keep running.
- No offline cache, Face ID, or Android CA bootstrap yet.
- Expo Go cannot verify push or a custom dev build; those need EAS.
