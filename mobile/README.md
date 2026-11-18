# oneAgent mobile

Expo (React Native) client for the gateway. The phone reads sessions and sends
messages; every agent keeps running on its own machine.

## Run

```bash
npm install
npx expo start --ios     # Expo Go in the simulator
```

The app opens on Settings until a gateway address and token are entered. The
default address is `https://gateway.example.invalid:8443`; the token is one of the
`[gateway.tokens]` secrets with `control = true`.

Node 24.2 prints engine warnings from React Native's package metadata (it asks
for 24.3). The bundle builds and runs; upgrade Node only if Metro complains.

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
- The list filters titles, working directories and workspaces on the device.
- The workspace view groups by `workspace_id`. A machine only reports that ID
  after its daemon has updated its workspace registry; older rows fall back to
  the local workspace name until the next collection.
- Commands are still synchronous behind the gateway's 30-second window; long
  turns show a timeout even though they keep running.
- No push notifications, offline cache, Face ID, or Android CA bootstrap yet.
- Expo Go cannot verify push or a custom dev build; those need EAS.
