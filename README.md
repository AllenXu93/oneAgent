# oneAgent

<p align="center">
  <strong>The Unified Orchestration, Cross-CLI Collaboration, and Multi-Client Observability Hub for Autonomous AI Coding Agents</strong>
</p>

<p align="center">
  <strong>English</strong> | <a href="README_zh.md">简体中文</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go" alt="Go Version" />
  <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-brightgreen?style=flat" alt="Platforms" />
  <img src="https://img.shields.io/badge/Engines-Claude%20%7C%20Codex%20%7C%20Antigravity%20%7C%20Pi%20%7C%20Grok-blueviolet?style=flat" alt="Engines" />
  <img src="https://img.shields.io/badge/Desktop-Native%20Go%20UI%20(mygo)-orange?style=flat" alt="Desktop UI" />
  <img src="https://img.shields.io/badge/Mobile-Expo%20%2F%20React%20Native-61DAFB?style=flat&logo=react" alt="Mobile App" />
  <img src="https://img.shields.io/badge/Web-Svelte%20PWA%20(Embedded)-FF3E00?style=flat&logo=svelte" alt="Web PWA" />
  <img src="https://img.shields.io/badge/License-MIT-blue?style=flat" alt="License" />
</p>

---

> **Before connecting a device** — Start locally. Sessions can contain source code and credentials. Use HTTPS and a separate secret per device (`oneagent serve token`). Leave remote commands off unless you trust every controller. See [security and execution permissions](SECURITY.md) and [contributing](CONTRIBUTING.md).

## 📌 Value Proposition & Why oneAgent?

As autonomous AI coding agents—such as **Claude Code**, **OpenAI Codex CLI**, **Google Antigravity (agy)**, **Pi**, and **xAI Grok**—rapidly transform software engineering, developers face critical fragmentation and observability gaps:

* **Toolchain Fragmentation & Syntax Silos**: Every agent CLI has its own bespoke command syntax, configuration semantics, lifecycle rules, and wire protocols. There is no unified way to schedule, batch-script, or seamlessly switch between them.
* **Siloed Conversation Data**: Agent transcripts are scattered across isolated directories (`~/.claude/projects/`, `.codex/sessions/`, `brain/`). You cannot easily search across them, correlate past changes across machines, or inspect historical decision rationale.
* **Collaboration & Review Barriers**: In a real-world project, using one Agent (e.g. Codex) for feature implementation and another (e.g. Grok) for adversarial code review requires tedious manual diff copying, context re-prompting, or branch juggling.
* **Fragile Long-Running Jobs**: Agent processes tied to SSH sessions or terminal windows terminate unexpectedly when connections drop. Background execution lacks seamless terminal re-attachment (`attach`) and live instruction steering (`steer`).
* **Device & Compute Disconnect**: High-powered GPU servers and remote devboxes run heavy coding agents, while developers commute with laptops or mobile phones. Developers lack a unified, lightweight, secure control interface.
* **Token Cost Opacity**: Most CLIs do not provide turn-level or historical cost attribution, leaving teams blind to token consumption until end-of-month invoices arrive.

---

### 🌟 What oneAgent Solves

**oneAgent** is an open-source **orchestration engine and multi-platform hub** designed to unify AI coding agents into a cohesive, resilient, and observable developer workflow:

1. **Unified Control Plane Across 5 Major Engines**  
   One standard CLI and REST API to launch, inspect, steer, switch models, adjust thinking effort, and terminate **Claude Code**, **OpenAI Codex**, **Google Antigravity**, **Pi**, and **xAI Grok**.
2. **Dual-Track Ingestion (Active + Passive)**  
   Launch managed sessions directly through oneAgent, or continue using your normal agent CLIs in your native terminal—oneAgent's edge daemon passively collects, parses, and unifies native transcripts, commands, and file edits in real-time.
3. **Cross-CLI Workspace Handoff & Collaborative Review**  
   Hand over tasks between CLIs within the same Git workspace in a single click (e.g. Codex writes the code → Grok audits edge cases); share centralized `AGENTS.md` rules with per-CLI supplements; aggregate implementation and review sessions in a hierarchical Task Overview Tree.
4. **Resilient Zero-Drop Worker Architecture**  
   Worker processes decouple from CLI process groups via kernel file locks and deterministic output replays. If a worker process crashes or is killed, any subsequent query immediately resurrects it and takes over with zero lost events and zero duplicate executions.
5. **Turn Results & Git Checkpoint Inspection**  
   Automatically captures Git baseline checkpoints before turns run and computes final deltas upon completion. Inspect **modified file lists**, **syntax-highlighted Git Diffs**, **Markdown report artifacts**, and **native image previews** right beside the turn reply.
6. **Unified Client Ecosystem with System Notifications**  
   * **Desktop App (`app/desktop`)**: Ultra-lightweight native Go UI (powered by `mygo`). Zero Electron, zero Node, zero WebView. Starts in milliseconds with minimal footprint. Supports `/` Skill slash commands, text quotes, message queue steering, and native terminal attach.
   * **Mobile App (`mobile/`)**: Native iOS & Android client built with Expo (React Native), featuring hardware-backed iOS Keychain security, swipe gestures (archive/favorite), and real-time remote steering.
   * **Web App / PWA (`web/`)**: Clean Svelte SPA embedded directly inside the Go binary (`oneagent serve`), accessible anywhere via Tailscale or HTTPS.
   * **Completion Notifications**: Real-time macOS Notification Center alerts and mobile push notifications (Expo Push / APNs / FCM) that jump directly back to the target turn upon completion or error.
7. **Precise Turn-Level Token & Cost Accounting**  
   Parses streaming token usage across all providers (including Antigravity SQLite conversion and Pi deduplication) against an integrated pricing catalog (`oneagent pricing`). Supports single-session end-to-end cost audits (`oneagent cost --session`) and multidimensional visual charts.

---

## 🏗️ System Architecture

oneAgent adopts a decoupled, multi-layered architecture where clients, gateway, edge daemons, and autonomous workers operate independently without blocking:

```mermaid
flowchart TB
    subgraph Clients["Client Ecosystem"]
        CLI["CLI Tool<br/>(oneagent)"]
        Desktop["Native Desktop App<br/>(Go / mygo)"]
        Mobile["Mobile App<br/>(Expo / React Native)"]
        WebPWA["Web PWA<br/>(Embedded Svelte)"]
    end

    subgraph NotificationLayer["Notifications & Push Delivery"]
        DesktopNotify["macOS System Banner<br/>(Notification Center)"]
        MobilePush["Mobile Remote Push<br/>(Expo Push / APNs / FCM)"]
    end

    subgraph GatewayLayer["Gateway & API Layer"]
        Gateway["oneAgent Gateway (HTTP/2 TLS / WebSocket)<br/><code>oneagent serve</code>"]
        Tokens["Device Token Auth<br/>(Bearer Token / SecureStore)"]
        HandoffMgr["Handoff & Rules Hub<br/>(Handoff / AGENTS.md / Task Tree)"]
        PWAStatic["Embedded PWA Static Host<br/>(<code>/app/</code>)"]
    end

    subgraph CentralDB["Central Database (Fleet Storage)"]
        Postgres[("PostgreSQL Shared DB<br/>(Multi-Machine Aggregation & Command Queue)")]
    end

    subgraph EdgeMachine["Edge Node / Compute Server (macOS / Linux)"]
        Daemon["Edge Daemon (oneagent daemon)<br/>• Session Sync • Passive Ingest • Command Claim"]
        LocalDB[("Local Storage<br/>SQLite / State Dir")]
        Checkpoints["Git Checkpoint Engine<br/>(Turn Diffs / Snapshot Trees)"]

        subgraph SessionWorkers["Worker Runtime (Autonomous Processes)"]
            Worker1["Worker #1 (Claude / Codex)<br/>Kernel File Lock / Stream Parser / State Machine"]
            Worker2["Worker #2 (Agy / Pi / Grok)<br/>Auto-Recovery / Output Replay"]
        end

        subgraph AgentEngines["Underlying Agent Engines"]
            Claude["Claude Code<br/>(Stream-JSON / Attach)"]
            Codex["OpenAI Codex CLI<br/>(AppServer / FIFO)"]
            Agy["Google Antigravity<br/>(Transcript Logs / Sidecar DB)"]
            Pi["Pi CLI<br/>(RPC / Extension)"]
            Grok["xAI Grok CLI<br/>(ACP / Native Mode)"]
        end
    end

    %% Wiring
    Desktop -- "Unix Domain Socket" --> Daemon
    Desktop -. "Optional Remote API" .-> Gateway
    Mobile -- "HTTPS / WebSocket" --> Gateway
    WebPWA -- "HTTPS / TLS" --> Gateway
    CLI -- "Local Exec" --> Daemon
    CLI -. "Remote Query (--remote)" .-> Gateway

    Gateway --> Tokens
    Gateway --> HandoffMgr
    Gateway --> PWAStatic
    Gateway --> MobilePush
    Gateway <--> Postgres

    Daemon --> DesktopNotify
    Daemon <--> LocalDB
    Daemon <--> Checkpoints
    Daemon -- "Outbound Reverse Ingest (POST /v1/ingest)" --> Gateway
    Daemon -. "Direct DB Mode" .-> Postgres

    Daemon --> SessionWorkers
    Worker1 --> Claude
    Worker1 --> Codex
    Worker2 --> Agy
    Worker2 --> Pi
    Worker2 --> Grok
```

---

## 🔄 Core Capabilities Deep Dive

### 1. Cross-CLI Workspace Handoff & Collaborative Review

In complex engineering workflows, different models excel at different tasks. oneAgent lets you chain their strengths within the same Git workspace:

```
[ User Request ] ──> 【Codex】Writes code implementation 
                         │
                         ▼ (One-click Handoff · captures base snapshot & Diff)
                     【Grok】Adversarial code review (edge cases, concurrency)
                         │
                         ▼ (Aggregated in Task Overview · targeted follow-up)
                     【Claude】Fixes discovered security vulnerabilities
```

* **Automatic Context & Diff Packaging**: Select the recipient CLI (e.g. Grok) in the original conversation, type your review instructions, and send. oneAgent automatically captures uncommitted files and Git diff baselines as context for the new session.
* **Shared `AGENTS.md` Rules**: Centralize workspace-level rules in the gateway's `AGENTS.md`, and configure CLI-specific supplemental rules that get injected automatically upon session launch or handoff.
* **Hierarchical Task Overview**: Parent implementation tasks and child review sessions are neatly organized in a tree structure. In Desktop and Web views, use the **Send To** selector to send follow-up questions to a specific agent without mixing context.

### 2. Turn Results & Git Checkpoints

* **Git Checkpoint Diff Inspection**: Automatically snapshots the Git worktree before an agent turn executes and calculates changes upon completion. Click **"Turn Results"** beside any turn reply to inspect the changed files list and colored Git Diffs.
* **Markdown Reports & Structured Artifacts**: Benchmark reports, test outputs, and generated documents are separated into dedicated artifact viewers to keep the conversation stream clean.
* **Cross-Client Image Rendering**: Seamlessly handles inline images and plots generated natively by Claude, Codex, and Pi across desktop and mobile screens.

### 3. System-Level Completion Notifications

* Long-running refactoring or test runs no longer require constant screen-watching.
* **Desktop**: Displays subtle in-app toasts when foregrounded; fires native macOS Notification Center alerts when minimized or running in the background. Clicking the alert immediately activates the window and jumps to the exact turn.
* **Mobile**: Integrated with Expo Push (APNs / FCM) to deliver lockscreen and background notifications even when the app is closed.

---

## 💻 Client Applications (App Ecosystem)

### 1. Desktop App (`app/desktop`)

Built with [mygo](https://github.com/egoist/mygo), our native desktop client **completely eliminates Electron, Node, and WebView overhead**. It compiles into a single native binary that launches in milliseconds with low CPU and memory footprints.

* Switch between **Sessions**, **Workspaces**, and **Board**, or filter by time. Sessions and Board group child agents under their parents and show pending questions even when a group is collapsed.
* **Smart Composer**:
  - Type `/` to open the **Skill Slash Command menu** and quickly inject registered instructions.
  - Highlights quoted text references, placed seamlessly behind command text.
  - **Queue Steering (Steer)**: Queue follow-up prompts while a turn is actively executing. Edit, delete, or merge queued messages directly into the running turn.
* **Native Token & Cost Charts**: Settings panel includes built-in vector charts (`mygo/ui/chart`) to visualize historical token usage and daily/weekly/monthly cost trends across machines.
* **Native Terminal Handover (Attach)**: Instantly spawn an active terminal window (`attach S`) to engage in native interactive dialog whenever full terminal fidelity is desired.

#### 🖥️ Desktop UI Schematic

```text
+-----------------------------------------------------------------------------------------------------------------------+
| oneAgent Desktop  [Workspace: backend-core]                                [ Search sessions, folders, workspaces... ]|
+------------------------------------+----------------------------------------------------------------------------------+
| View: [Sessions] (Workspaces) (Board)| ⚡ backend-core / fix-auth-deadlock                                 [Claude 3.7 Sonnet] |
| Filter: [All Engines v] [1 Day v]  | CWD: /Users/alexx/work/auth-service  ·  Tokens: 42.5k  ·  Cost: $0.18            |
+------------------------------------+----------------------------------------------------------------------------------+
|  ▼ 📂 /Users/alexx/work/auth       | 👤 User (15:20):                                                                 |
|    [C] fix-auth-deadlock     2m ago|    Lock contention causes deadlock during concurrent logins. Check               |
|    [G] review-auth-logic    10m ago|    auth_service.go and fix it.                                                   |
|    [X] refactor-token-cache  1h ago|                                                                                  |
|                                    | ⚙️ Turn Status (Duration 1m 24s · Turn Usage: 8.2k tokens · $0.035)              [Collapse ▲] |
|  ▼ 📂 /Users/alexx/work/oneAgent   | ┌──────────────────────────────────────────────────────────────────────────────┐ |
|    [C] update-mobile-gateway 3h ago| │ ✔ [Command Executed]  go test -race -run TestConcurrentLogin ./...                  │ |
|    [P] sync-sqlite-events    1d ago| │ ✔ [File Read]         internal/auth/auth_service.go                                 │ |
|                                    | │ ✔ [File Edited]       internal/auth/auth_service.go (Inspect Diff)                  │ |
|  ▼ 🌐 Remote: gpu-cluster-1        | └──────────────────────────────────────────────────────────────────────────────┘ |
|    [G] audit-distributed-lock 30m  | 🤖 Assistant:                                                                    |
|                                    |    Refactored lock granularity. `go test -race` passes cleanly.                  |
|                                    |    [📄 Turn Results: 2 Files Changed · 1 Test Artifact]                          |
+------------------------------------+----------------------------------------------------------------------------------+
| 📌 Unread Sessions (2):            | ⏳ Queued Messages (1):                                                              |
|   • [G] review-auth-logic (x2)     |   ↳ "Verify whether context cancellation propagates correctly"     [Edit][Del][Steer] |
|   • [X] refactor-token-cache       +----------------------------------------------------------------------------------+
|                                    | [ 📎 Attach ] [/ Skills ]  Type your next prompt... (Enter send, Shift+Enter newline)|
| [Daemon Connected · 3 Machines]    | CLI: [Grok v]  Model: [grok-4.7]  Effort: [High v]       [ Terminal Attach ] [ Send 🚀 ]|
+------------------------------------+----------------------------------------------------------------------------------+
```

---

### 2. Mobile App (`mobile/`)

Built with **Expo (React Native)** for on-the-go oversight and mobile intervention across your entire agent fleet. Available on iOS and Android.

* **Cursor-Based WebSocket Streaming (`/v1/stream`)**: Establishes a persistent delta connection with the gateway, streaming only events by cursor to provide sub-second latency while conserving battery and data.
* **Hardware-Grade Credential Security**: Gateway tokens reside securely in the iOS Keychain (via `expo-secure-store`).
* **Quick Swipe Gestures**: Swipe list items to quickly **favorite/pin** or **archive** conversations.
* **Pinned Follows (`关注`)**: Pin critical long-running tasks to track them continuously across sessions.
* **Remote Fleet Steering**: Check agent runs on your home Mac or GPU cluster while away. Queue instructions, cancel runaway processes, or trigger new runs anytime.

#### 📱 Mobile UI Schematic

```text
 ┌───────────────────────────┐         ┌───────────────────────────┐
 │ oneAgent Fleet       🔍 ⚙️ │         │ ‹ Session Details     ··· │
 ├───────────────────────────┤         ├───────────────────────────┤
 │ [All]  [Active]  [Workspace]│        │ ⚡ fix-auth-deadlock      │
 ├───────────────────────────┤         │ Host: macbook · Claude    │
 │ 🟢 macbook · 2m ago       │         │ Status: in_progress · 42s │
 │ [C] fix-auth-deadlock     │         ├───────────────────────────┤
 │ Lock contention deadlock..│         │ 👤 User:                  │
 │ Tokens: 42.5k · $0.18     │         │ Fix the concurrency lock  │
 ├───────────────────────────┤         │ issue in auth_service.go. │
 │ ⚪ gpu-cluster-1 · 15m ago │         │                           │
 │ [G] review-auth-logic     │         ├───────────────────────────┤
 │ Found 1 boundary condition│         │ ⚙️ Tool Running...        │
 │ Status: completed · $0.22 │         │ ↳ git diff (2 files)      │
 ├───────────────────────────┤         │                           │
 │ 🔴 dev-box · 1h ago       │         │ 🤖 Assistant:             │
 │ [A] docker-build-pipeline │         │ Test suite verified.      │
 │ Error: exit code 1        │         │ [📄 Results: 2 Modified]  │
 ├───────────────────────────┤         ├───────────────────────────┤
 │  📥 Sessions 📁 Dirs ➕ New│         │ [💬 Input instruction...] │
 └───────────────────────────┘         └───────────────────────────┘
```

---

### 3. Web App / PWA (`web/`)

A clean **Svelte & Vite** SPA pre-compiled and embedded inside the `oneagent` Go binary:
* Launch `oneagent serve` to serve both the HTTP API and the Web PWA out of the box.
* Pair with **Tailscale Serve** to get instant, secure HTTPS access across your personal devices without domain setup or TLS certificate management.
* Full support for initiating **Workspace Handoffs**, inspecting **Task Trees**, and previewing **Markdown artifacts**.

---

## ⚡ Core Feature Matrix

| Capability | oneAgent | Traditional Single-Engine CLI |
|---|---|---|
| **Multi-Engine Orchestration** | Unified CLI/API for Claude, Codex, Agy, Pi, and Grok | Incompatible syntax, disparate options, no scripting unity |
| **Session Ingestion** | **Dual-Track**: Managed runs + Real-time passive capture of native runs | Only sees sessions started within its own tool |
| **Cross-CLI Handoff** | Switch CLI in same workspace; shared `AGENTS.md` rules | Locked within single proprietary format; manual copy required |
| **Turn Results & Diffs** | Per-turn Git checkpoints with live diffs and artifact inspection | Only raw text streams; hard to inspect actual code mutations |
| **Failure Tolerance** | Autonomous workers with kernel file locks; auto-takeover on query | Process killed when terminal or SSH session drops |
| **Fleet Coordination** | Outbound reverse-tunnel architecture behind NATs & firewalls | Requires complex SSH jumps and manual terminal multiplexing |
| **Completion Notifications** | Native macOS Notification Center + Mobile push notifications (APNs/FCM)| Must keep terminal visible to check when tasks finish |
| **Cost & Token Economics** | Token counts (input/output/cache) + real-time dollar valuations | Unmonitored blackbox until billing cycle arrives |

---

## 🚀 Quick Start

### 1. Build and Verify

Requires **Go 1.26+** and at least one logged-in agent CLI (e.g. `claude`, `codex`, or `grok`):

```bash
# Clone the repository
git clone https://github.com/allenXu93/oneAgent.git
cd oneAgent

# Build the oneagent binary. Build on the machine that runs it: an x86_64
# binary on Apple Silicon runs under Rosetta and costs battery for nothing.
go build -o oneagent ./cmd/oneagent

# Inspect installed CLIs, versions, and update statuses
./oneagent cli list --all --check
```

The `Makefile` wraps the same build for the host architecture and stamps the version from `git describe`: `make build`, `make test`, `make race`, `make desktop`. Tagged releases are built into darwin/linux amd64/arm64 archives by `goreleaser release` from `.goreleaser.yaml`.

### 2. Essential Commands

```bash
# Start a managed session (prints Session ID, e.g. 019a3b...)
./oneagent new --engine codex --cwd /path/to/repo "Fix flaky unit tests"

# Start a Grok session with specific model, thinking effort, and image
./oneagent new --engine grok --model grok-4.7 --effort high --image ./arch.png "Analyze architecture"

# Hand over conversation S to Claude to continue refactoring
./oneagent new --engine claude --from S "Refactor based on previous findings"

# Fork from turn 2 of a native Claude conversation into a new branch
./oneagent new --engine claude --resume N --fork-at 2 "Try an event-driven design instead"

# List active and completed sessions (combining managed and passively captured sessions)
./oneagent session list --all

# Read transcript (--chat for conversation only, --full for tool execution details)
./oneagent session read --chat S

# Follow session execution in real-time
./oneagent session follow S

# Append a follow-up instruction to a running session
./oneagent session send S "Also update the README and test coverage"

# Dynamically adjust model and thinking effort for the next turn
./oneagent session set --model gpt-5.5 --effort high S

# Seamlessly attach your terminal directly to the native CLI
./oneagent attach S --terminal

# Audit total token counts and dollar cost of a session (including subagents and sidecars)
./oneagent cost --session S

# View token consumption and estimated dollar costs for this week
./oneagent cost --week

# View token price table across models
./oneagent pricing
```

> [!TIP]
> Managed turns automatically receive `ONEAGENT_SESSION_ID` and `ONEAGENT_STATE_DIR`. Use `oneagent session listen S` (alias `watch`) inside an agent to register an asynchronous completion notification. When session `S` finishes or fails, the daemon automatically queues a completion message into the listening session.

### 3. Multi-Machine Fleet Setup

Configure `~/.config/oneagent/config.toml` on your target machines (refer to [config.example.toml](config.example.toml)), then launch the edge daemon:

```bash
# Run the edge daemon (tracks native files, syncs sessions, and claims commands)
./oneagent daemon

# Launch a session on a remote machine (e.g. gpu-1)
./oneagent new --machine gpu-1 --engine grok --cwd /repo "Run benchmark evaluation"

# Query sessions across all fleet machines
./oneagent session list --remote
```

To keep the daemon running without starting it by hand, install it as a login service. It starts at login, restarts if it exits, and writes to `~/Library/Logs/oneagent/daemon.log` on macOS (`journalctl --user -u oneagent-daemon` on Linux):

```bash
# launchd agent on macOS, systemd user unit on Linux
./oneagent daemon install

# Stop it and remove the service
./oneagent daemon uninstall
```

The service runs the same binary with the `--config` and `--state-dir` given to the install command. On a Linux host with no persistent login session, run `loginctl enable-linger $USER` once so the user unit keeps running after logout.

### 4. Running Gateway and Apps

```bash
# Start the Gateway API with embedded PWA
./oneagent serve --listen 127.0.0.1:8787

# Expose securely over Tailscale HTTPS
tailscale serve --bg https / http://127.0.0.1:8787
```

* **Desktop Client**: `cd app/desktop && go run .`
* **Mobile Client**: `cd mobile && npx expo start --ios`

> [!NOTE]
> To enable mobile background push notifications, set `expo_push = true` under `[gateway]` in your config file, and provide `ONEAGENT_EXPO_ACCESS_TOKEN` in the environment.

---

## 📋 CLI Command Cheatsheet

| Command | Subcommand / Key Flags | Description |
|---|---|---|
| **`oneagent new`** | `[TEXT] --engine <claude\|codex\|agy\|pi\|grok>` | Start a managed session (supports `--from`, `--fork-at`, `--machine`, `--worktree`) |
| **`oneagent session`** | `list [--all] [--remote]` | List active or archived sessions across machines |
| | `read <S> [--chat] [--full] [--limit N]` | Print transcript with optional chat/tool filters |
| | `follow <S>` | Stream transcript deltas in real-time |
| | `send <S> [TEXT]` | Queue instruction for the next turn |
| | `set <S> [--model M] [--effort E] [--name N]` | Adjust model, thinking effort, or title dynamically |
| | `listen <S>` / `watch <S>` | Register one-shot completion watch from inside an agent |
| | `compact <S>` | Trigger context compaction after the current turn |
| | `stop <S>` | Terminate a running session |
| | `archive <S>` / `unarchive <S>` | Hide or restore a session from active listings |
| **`oneagent handoff`** | `scan MACHINE:ENGINE:NATIVE_ID` | Scan workspace changes, base revisions, and target candidates |
| | `publish MACHINE:ENGINE:NATIVE_ID [MSG]` | Publish selected changes and review snapshot to gateway |
| | `start <ID>` | Restore published snapshot and start review session |
| | `list` | List review tasks stored in gateway |
| **`oneagent workspace`**| `create <NAME> --cwd <DIR>` | Register a local directory or Git repo as a workspace |
| | `list` / `show <NAME>` / `remove <NAME>` | Manage named workspaces |
| **`oneagent cost`** | `--session <ID>` | Audit entire session cost (including subagents and sidecars) |
| | `--day` / `--week` / `--month` | Aggregate token consumption by time window |
| **`oneagent pricing`** | `[MODEL]` | Display official token price catalog |
| **`oneagent attach`** | `<S> [--terminal]` | Attach terminal directly to native CLI interface |
| **`oneagent cli`** | `list [--all] [--check]` | Check installed Agent CLIs and versions |
| | `upgrade [NAME]` / `install <NAME>` | Upgrade or install Agent CLIs |
| | `usage [NAME]` | Check official subscription or quota usage |
| **`oneagent daemon`** | `--config <PATH>` | Start background edge daemon for telemetry and execution |
| | `install` / `uninstall` | Install as a launchd agent or systemd user unit, or remove it |
| | `stop` | Stop the daemon serving the state directory |
| **`oneagent serve`** | `--listen <ADDR>` | Start gateway API server with embedded Web PWA |

---

## 🛠️ Supported Engine Matrix

| Engine | Tool / CLI | Protocol Mode | Streaming | Native Resume / Fork | Thinking Effort | Cost Tracking |
|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| **`claude`** | Claude Code | Stream-JSON | ✅ Full | Resume + Turn Fork (`--fork-at`) | `minimal` ~ `max` | ✅ Exact per-event pricing |
| **`codex`** | OpenAI Codex CLI | AppServer (FIFO) | ✅ Full | Resume + Turn Fork (CLI ≥ 0.170.0) + Context Copy (`--from`) | `low` ~ `xhigh` | ✅ Cache delta calculations |
| **`agy`** | Google Antigravity | Transcript Watch | ✅ Full | Resume + Context Copy (`--from`) | Inherited | ✅ Sidecar SQLite auto-conversion |
| **`pi`** | Pi CLI | RPC / Extension | ✅ Full | Resume + Native Fork | Includes `off` | ✅ Price catalog translation |
| **`grok`** | xAI Grok CLI | ACP / Native Mode | ✅ Full | Resume + Fork at End + Model Switch | `off` ~ `max` | ✅ Price catalog translation |

---

## 📦 Go SDK Embedding

oneAgent is engineered as modular Go packages that can be embedded directly into custom hosts, internal platforms, or daemon runners:

```go
package main

import (
    "context"
    "os"
    "github.com/allenXu93/oneAgent/cli"
    "github.com/allenXu93/oneAgent/daemon"
    "github.com/allenXu93/oneAgent/session"
)

func main() {
    // 1. Worker process self-dispatch (must precede user flag parsing)
    session.ServeWorkerIfRequested()

    // 2. Execute oneAgent as a CLI sub-command (e.g., host-cli agent run ...)
    // os.Exit(cli.Main(os.Args[2:], os.Stdout, os.Stderr))

    // 3. Run the telemetry daemon inside your long-lived service
    // err := daemon.Run(ctx, daemon.Options{Config: cfg, Sink: customSink, Log: os.Stderr})
}
```

See [docs/sdk.md](docs/sdk.md) for full SDK contracts and synchronization semantics.

---

## 📚 Documentation Directory

| Topic | Document | Description |
|---|---|---|
| **User Manual** | [CLI Usage Guide (docs/usage.md)](docs/usage.md) | Exhaustive command reference, options, and advanced parameters |
| **Cross-CLI Review**| [Workspace Handoff Guide (docs/工作区交接指南.md)](docs/工作区交接指南.md) | Switching CLIs in one workspace, shared `AGENTS.md`, and task trees |
| **Architecture** | [Architecture & Lifecycle Design (docs/design.md)](docs/design.md) | Worker process fault tolerance, kernel file locks, state machines |
| | [Event Protocols & Wire Format (docs/protocol.md)](docs/protocol.md) | Normalized event streaming and JSON payloads |
| **Clients** | [Desktop App Architecture (docs/client.md)](docs/client.md) | Pure Go UI design, rendering tree, and lightweight trade-offs |
| | [Mobile Gateway & Multi-Device Sync (docs/mobile-gateway.md)](docs/mobile-gateway.md) | WebSocket cursor streaming, Keychain security, and Tailscale |
| | [Completion Notifications (docs/turn-completion-notifications.md)](docs/turn-completion-notifications.md) | System banners and Expo Push delivery contracts |
| | [Turn Results & Diffs (docs/session-results.md)](docs/session-results.md) | Git checkpoints, file diffs, Markdown reports, and media capture |
| **Developer SDK** | [Go SDK Reference (docs/sdk.md)](docs/sdk.md) | Embedding oneAgent primitives into custom Go hosts |

---

## 📄 License

This project is licensed under the [MIT License](LICENSE). Contributions, issues, and feature requests are welcome!
