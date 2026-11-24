# oneAgent mobile

Expo (React Native) client for the gateway. The phone reads sessions and sends
messages; every agent keeps running on its own machine.

## Run

```bash
npm install
npx expo start --ios     # Expo Go in the simulator
```

## 会话层级与项目归属

子 Agent 根据机器、引擎和原生线程 ID 归到主会话下面，默认折叠。
点击箭头展开子 Agent，点击会话正文进入对话，两种操作互不影响。
普通分叉会话独立显示；父会话尚未同步或关系异常时，会话仍可访问。

原生项目按 Codex 提供的项目身份与根目录分组，并保留目录层级；
worktree 会话跟随原项目显示，实际会话操作继续使用它自己的执行目录。
关注、目录、工作空间视图均保留父子关系；搜索或只看活跃、未读时，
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

The app opens on Settings until a gateway address and token are entered. The
default address is `https://gateway.example.invalid:8443`; the token is one of the
`[gateway.tokens]` secrets with `control = true`.

Node 24.2 prints engine warnings from React Native's package metadata (it asks
for 24.3). The bundle builds and runs; upgrade Node only if Metro complains.

## 完成提醒

登录后，手机前台从网关接收完成和失败提醒。点击横幅或系统通知可查看对应轮次。
「设置 → 通用 → 系统通知」开启后，前台轮次完成会立即弹出系统横幅；权限未开启时自动退回 App 内横幅。
「预览会话标题」默认关闭，锁屏与后台推送还需要在构建时提供
`extra.eas.projectId` 或 `EAS_PROJECT_ID`、配置对应平台的 APNs／FCM 凭据，并在网关启用 Expo 推送。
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
src/app/index.tsx       session list, active/all/workspace views, search, machines
src/app/session.tsx     transcript, chat/full views, composer with model/effort
src/app/new.tsx         new session on a chosen machine
src/app/settings.tsx    login, gateway, token, sign out
src/lib/api.ts          gateway JSON types and fetch wrapper
src/lib/auth.tsx        auth state; token in SecureStore
src/lib/theme.ts        desktop enconvo palette
src/lib/turns.ts        groups events into turns and picks what the fold holds
src/components/         turn rendering, markdown, composer, sheets
```

The transcript reads one turn at a time, as the desktop does: the prompts and
the answer stay visible, and the thinking, tool calls and intermediate replies
fold into one line ("用时 …" / "运行步骤") that opens into an activity log, with
a 收起 button at its foot. Opening the list near its top asks the gateway for a
larger window (200 → 400 → … → 4000 stored events), so scrolling back reaches
older turns without losing the position on screen.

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
