# oneAgent

**English** · [简体中文](README_zh.md)　｜　[Quick start](#quick-start) · [User guide](docs/usage.md) · [Desktop](app/desktop/README.md) · [Mobile](app/mobile/README.md) · [Docs](docs/INDEX.md)

**With so many coding agents out there, you only need one workbench.**

oneAgent runs on your own macOS and Linux machines and connects non-intrusively to the **Codex, Claude Code, Grok, Pi and Antigravity** CLIs you already have installed and signed in. You do not need to modify your existing CLIs or move every workflow into a new tool—keep using each native CLI as you like, while managing sessions across machines from desktop, mobile, web or one unified CLI.

![One session, two ways in. Start in the native CLI, continue in oneAgent and return to the original CLI.](docs/images/oneagent-workflow-en.webp)

## How oneAgent differs from other agent tools

Most third-party agent tools try to replace native CLIs or lock you into a single engine on a single machine. oneAgent sits cleanly above the CLIs you already use and brings agents, machines, workspaces and memory into one open workbench:

1. **Non-intrusive integration with every agent.** Keep your existing CLIs untouched and start sessions wherever you want. Use Codex, Claude Code, Grok, Pi or Antigravity in your terminal or native app as usual—oneAgent attaches alongside them so you can take over or switch back at any time.
2. **Unified multi-machine management and session collection.** Managed sessions and native CLI histories from your laptop, workstations and remote servers are collected and indexed into one place. No matter which machine or CLI started a task, you can browse, search, manage and continue it from any device.
3. **Layered protocols and one unified CLI.** Engine drivers, normalized session/event protocols, the local daemon, the self-hosted gateway and the clients are cleanly layered. Beyond desktop, mobile and web, you can drive every engine through one consistent `oneagent` CLI (or embed the Go SDK) for scripting and automation.
4. **Shared workspaces across agents.** Multiple agents share the same project boundaries, rules and memory inside a workspace. Have Codex implement a feature and hand it to Claude Code or Grok for review—or branch from any turn to try another approach—without manually copying context back and forth.
5. **Cross-agent memory.** Capture project facts, personal preferences, verified fixes and time-bounded overrides across workspace and global scopes, then share and load them across different engines so every agent remembers your project conventions.
6. **Lightweight SuperAgent assistant.** A built-in always-on assistant watches sessions across machines and follows up for you—ask what progressed today, track unfinished runs, monitor specific sessions and manage todos without hopping across windows and hosts.

![Many agents, one task. Codex implements the fix, Claude Code reviews it, and you can approve tests on your phone and inspect each diff in the workspace.](docs/images/oneagent-overview-en.webp)

## Desktop, mobile and web

### Mobile app

Open the retry fix from your session list to review the code, check the test results and ask a follow-up question.

<table align="center">
  <tr>
    <th align="center">Sessions across machines</th>
    <th align="center">Conversation</th>
  </tr>
  <tr>
    <td align="center"><a href="docs/images/oneagent-mobile-sessions.png"><img src="docs/images/oneagent-mobile-sessions.png" width="232" alt="Mobile list showing running sessions and requests waiting for input on a MacBook and a development server"></a></td>
    <td align="center"><a href="docs/images/oneagent-mobile.png"><img src="docs/images/oneagent-mobile.png" width="232" alt="Mobile view of the Codex retry fix, three test results and the message composer"></a></td>
  </tr>
</table>

### Desktop app

<p align="center">
  <a href="docs/images/oneagent-desktop.png"><img src="docs/images/oneagent-desktop.png" width="680" alt="The same retry fix on desktop, with the session list on the left and code and test results on the right"></a>
</p>

*Select an image to see it at full size. Screenshots use demo data. The mobile images come from the mobile app’s web preview.*

- **Desktop** ([app/desktop](app/desktop/README.md)): A native Go app built with `mygo`—no Electron or WebView—with fast startup and low footprint. Brings together multi-machine sessions, workspaces, memory management, file preview, an embedded terminal, usage/quota views and the built-in assistant.
- **Mobile** ([app/mobile](app/mobile/README.md)): An Expo (React Native) client for iOS and Android connected via your self-hosted gateway for remote session creation, live follow-ups and push notifications.
- **Web** (`app/web/`): A Svelte app embedded inside the `oneagent serve` binary, ready for browser access over HTTPS or Tailscale Serve.

## Quick start

[Download a release](https://github.com/AllenXu93/oneAgent/releases/latest) for macOS or Linux, or build from source with **Go 1.26+**. Install and sign in to at least one supported agent CLI.

```sh
git clone https://github.com/AllenXu93/oneAgent.git
cd oneAgent

# Build for the host architecture (build natively on Apple Silicon to avoid Rosetta)
make build

# Inspect installed CLIs, available models and live subscription quotas
./oneagent cli list --all --check
./oneagent cli models codex
./oneagent cli usage claude
```

For the embedded web client, install Node.js 24 and npm and use `make build-web`. Native permission settings apply by default. Sessions can contain code and tool output. Read the [security guide](SECURITY.md) before enabling remote sync.

### Everyday commands

```sh
# Start a managed session through the unified CLI (prints Session ID)
./oneagent new --engine codex --cwd /path/to/repo "Fix edge cases in retry.go"

# Continue in another engine within the same workspace, or fork a native session at turn 2
./oneagent new --engine claude --from S "Review only; list edge-case risks"
./oneagent new --engine claude --resume N --fork-at 2 "Try an event-driven approach"

# List, search, read and follow sessions
./oneagent session list --all
./oneagent session search "retry.go"
./oneagent session read --chat S
./oneagent session follow S

# Send follow-ups, switch model/effort, or hand control back to the native terminal
./oneagent session send S "Add unit tests covering boundary inputs"
./oneagent session set --model claude-sonnet-4-6 --effort high S
./oneagent attach S --terminal

# Query sessions across machines and inspect token spend
./oneagent fleet sessions --day today --basis overlap --brief
./oneagent cost --session S
```

> Managed turns automatically receive `ONEAGENT_SESSION_ID` and `ONEAGENT_STATE_DIR`. Run `oneagent session listen S` (alias `watch`) inside an agent to register an asynchronous completion notification; use `oneagent session watch S --turn T` to pin a specific turn in managed session `S`, even if later turns are queued. External callers can run `oneagent session watch S --turn T --snapshot --json` to read local status once without a listening session or any message delivery.

### Background daemon, fleet and clients

- **Background collection**: Run `./oneagent daemon` to index native CLI sessions automatically. Register it as a login service with `./oneagent daemon install` (launchd on macOS, systemd user unit on Linux; on headless Linux hosts run `loginctl enable-linger $USER` once so it stays active after logout) and remove it with `./oneagent daemon uninstall`.
- **Desktop and mobile**: Run desktop with `cd app/desktop && GOTOOLCHAIN=auto go run .`, or start mobile with `cd app/mobile && npm install && npx expo start --ios`.
- **Self-hosted gateway**: Run `./oneagent serve token` once per device. Follow the [configuration example](config.example.toml) and start `./oneagent serve --listen 127.0.0.1:8787` for local access. For phones and other machines, use [your own HTTPS gateway](docs/mobile-gateway.md).

See [docs/usage.md](docs/usage.md) and [docs/工作区交接指南.md](docs/工作区交接指南.md) for the full command reference and cross-CLI workspace handoff guide.

## Supported engines

| CLI | `--engine` | Resume & branching | Thinking effort | Quota & cost |
| --- | --- | --- | --- | --- |
| OpenAI Codex | `codex` | Native resume · turn fork · native queue & approvals | `low` ~ `xhigh` | Live quota · token cost |
| Claude Code | `claude` | Native resume · turn fork (`--fork-at`) | `minimal` ~ `max` | Live quota · token cost |
| Google Antigravity | `agy` | Native resume · copy-branch (images & tool results) | Inherited | Live quota · token cost |
| Pi | `pi` | Native resume · native fork | Includes `off` | Token cost |
| xAI Grok | `grok` | Native resume · end fork · live model switch | `off` ~ `max` | Token cost |

All engines support `--from` to carry conversation text across engines. Exact behavior depends on the installed CLI version and selected model.

## Architecture

Agents always run on the machine that holds your code. oneAgent separates drivers and protocols, the local daemon, and the gateway/clients into clean layers: the local daemon collects native sessions and uses each CLI's resume capability to continue runs, switching control when idle so only one process writes at a time.

```mermaid
flowchart LR
    T["Terminal"] <--> C["Agent CLI"]
    C <--> D["Local daemon"]
    D <--> A["Desktop"]
    D <--> G["Self-hosted gateway"]
    G <--> P["Mobile · Web"]
    G <--> R["Remote daemon"]
```

- **Local-first without a gateway**: Run the CLI or desktop app locally for unified collection, search, memory and the built-in assistant.
- **Unified multi-machine fleet**: Configure a [self-hosted gateway](docs/mobile-gateway.md) and scoped device tokens so machines behind NAT push sessions outbound and accept commands, while mobile and web never need direct database access.
- **Embed as a Go SDK**: Core capabilities live in layered, importable Go packages—call `session.ServeWorkerIfRequested()` before parsing flags, then use `session.Manager`, `cli.Main` or `daemon.Run`. See the [Go SDK guide](docs/sdk.md).

---

[User guide](docs/usage.md) · [Workspace handoff](docs/工作区交接指南.md) · [Project memory](docs/project-memory.md) · [SuperAgent assistant](docs/assistant-runtime.md) · [Gateway setup](docs/mobile-gateway.md) · [Architecture](docs/architecture.md) · [Go SDK](docs/sdk.md) · [Documentation index](docs/INDEX.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE)
