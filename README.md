# oneAgent

<p align="center">
  <strong>The Unified Orchestration, Telemetry, and Multi-Client Platform for Autonomous AI Coding Agents</strong>
</p>

<p align="center">
  <strong>English</strong> | <a href="README_zh.md">简体中文</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go" alt="Go Version" />
  <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-brightgreen?style=flat" alt="Platforms" />
  <img src="https://img.shields.io/badge/Engines-Claude%20%7C%20Codex%20%7C%20Antigravity%20%7C%20Pi-blueviolet?style=flat" alt="Engines" />
  <img src="https://img.shields.io/badge/Desktop-Native%20Go%20UI%20(mygo)-orange?style=flat" alt="Desktop UI" />
  <img src="https://img.shields.io/badge/Mobile-Expo%20%2F%20React%20Native-61DAFB?style=flat&logo=react" alt="Mobile App" />
  <img src="https://img.shields.io/badge/Web-Svelte%20PWA%20(Embedded)-FF3E00?style=flat&logo=svelte" alt="Web PWA" />
</p>

---

## 📌 Value Proposition & Why oneAgent?

As autonomous AI coding agents—such as **Claude Code**, **OpenAI Codex CLI**, **Google Antigravity (agy)**, and **Pi**—rapidly transform software engineering, developers face critical fragmentation and observability gaps:

* **Toolchain Fragmentation**: Every agent CLI has its own bespoke command syntax, configuration semantics, and lifecycle rules.
* **Siloed Conversation Data**: Agent transcripts are scattered across isolated directories (`~/.claude/projects/`, `.codex/sessions/`, `brain/`). You cannot easily search across them, correlate past changes, or inspect historical decision rationale.
* **Fragile Long-Running Jobs**: Agent processes tied to SSH sessions or terminal windows terminate unexpectedly when connections drop. Background execution lacks seamless terminal re-attachment (`attach`) and live instruction steering (`steer`).
* **Device & Compute Disconnect**: High-powered GPU servers and remote devboxes run heavy coding agents, while developers commute with laptops or mobile phones. Developers lack a unified, lightweight control interface.
* **Token Cost Opacity**: Most CLIs do not provide turn-level or historical cost attribution, leaving teams blind to token consumption.

### 🌟 What oneAgent Solves

**oneAgent** is an open-source **orchestration engine and multi-platform hub** designed to unify AI coding agents into a cohesive, resilient, and observable developer workflow:

1. **Unified Control Plane**: One standard CLI and REST API to launch, inspect, steer, fork, and terminate Claude, Codex, Agy, and Pi.
2. **Dual-Track Ingestion (Active + Passive)**: Launch sessions through oneAgent, or continue using your normal agent CLIs in your native terminal—oneAgent's edge daemon passively collects, parses, and unifies native transcripts in real-time.
3. **Resilient Zero-Drop Worker Architecture**: Worker processes decouple from CLI process groups via kernel file locks and deterministic output replays. If a worker process is killed, any subsequent query immediately resurrects it and takes over with zero lost events and zero duplicate executions.
4. **Cross-Engine Context Forking & Migration**: Branch any conversation at a specific turn (`--fork-at 2`), or seamlessly hand off conversation context from Claude to Codex (`--from S`).
5. **Multi-Machine Fleet & NAT Traversal**: Remote worker daemons connect outbound to the oneAgent gateway via reverse-polling. No inbound open ports, public IPs, or direct database credentials required on your dev machines.
6. **Unified Client Ecosystem**:
   * **Desktop App (`app/desktop`)**: Ultra-lightweight native Go UI (powered by `mygo`). Zero Electron, zero Node, zero WebView. Starts in milliseconds with minimal memory footprint.
   * **Mobile App (`mobile/`)**: Native iOS & Android client built with Expo (React Native), featuring hardware-backed iOS Keychain security and real-time remote steering.
   * **Web App / PWA (`web/`)**: Clean Svelte SPA embedded directly inside the Go binary (`oneagent serve`), accessible anywhere via Tailscale or HTTPS.
7. **Precise Turn-Level Token & Cost Accounting**: Parses streaming token usage (input, output, cache-read, cache-write) against official vendor price schedules to provide turn-level, session-level, and periodic cost breakdowns.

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

    subgraph GatewayLayer["Gateway & API Layer"]
        Gateway["oneAgent Gateway (HTTP/2 TLS / WebSocket)<br/><code>oneagent serve</code>"]
        Tokens["Device Token Auth<br/>(Bearer Token / SecureStore)"]
        PWAStatic["Embedded PWA Static Host<br/>(<code>/app/</code>)"]
    end

    subgraph EdgeMachine["Edge Node / Compute Server (macOS / Linux)"]
        Daemon["Edge Daemon (oneagent daemon)<br/>• Session Sync • Passive Ingest • Command Claim"]
        LocalDB[("Local Storage<br/>SQLite / State Dir")]
        
        subgraph SessionWorkers["Worker Runtime (Autonomous Processes)"]
            Worker1["Worker #1<br/>Kernel File Lock / Stream Parser"]
            Worker2["Worker #2<br/>Auto-Recovery / Output Replay"]
        end

        subgraph AgentEngines["Underlying Agent Engines"]
            Claude["Claude Code<br/>(Stream-JSON / Attach)"]
            Codex["OpenAI Codex CLI<br/>(AppServer / FIFO)"]
            Agy["Google Antigravity<br/>(Transcript Logs)"]
            Pi["Pi CLI<br/>(RPC / Extension)"]
        end
    end

    subgraph CentralDB["Central Database (Fleet Storage)"]
        Postgres[("PostgreSQL Shared DB<br/>(Multi-Machine Aggregation & Command Queue)")]
    end

    %% Wiring
    Desktop -- "Unix Domain Socket" --> Daemon
    Desktop -. "Optional Remote API" .-> Gateway
    Mobile -- "HTTPS / WebSocket" --> Gateway
    WebPWA -- "HTTPS / TLS" --> Gateway
    CLI -- "Local Exec" --> Daemon
    CLI -. "Remote Query (--remote)" .-> Postgres

    Gateway --> Tokens
    Gateway --> PWAStatic
    Gateway <--> Postgres

    Daemon <--> LocalDB
    Daemon -- "Outbound Reverse Ingest (POST /v1/ingest)" --> Gateway
    Daemon -. "Direct DB Mode" .-> Postgres

    Daemon --> SessionWorkers
    Worker1 --> Claude
    Worker1 --> Codex
    Worker2 --> Agy
    Worker2 --> Pi
```

---

## 💻 Client Applications (App Ecosystem)

### 1. Desktop App (`app/desktop`)

Built with [mygo](https://github.com/egoist/mygo), our native desktop client **completely eliminates Electron, Node, and WebView overhead**. It compiles into a single native binary that launches in milliseconds with low CPU and memory footprints.

* **Multi-Dimensional Navigation**: Switch effortlessly between **Active Conversations**, **Directory Trees**, and **Workspaces**. Includes time-based filtering (1h / 1d / 1w / 1m) and unread notification indicators.
* **Native Token & Cost Charts**: Settings panel includes built-in vector charts (`mygo/ui/chart`) to visualize historical token usage and daily/weekly/monthly cost trends across machines.
* **Cross-Machine Workspace Merging**: Automatically clusters directory workspaces sharing the same Git remote across different nodes into unified server-level workspaces.
* **Streaming & Collapsible Activity Timeline**: Turn status displays live timers and execution summaries. Expanding the turn reveals command outputs, code diffs, web searches, and thinking traces.
* **Turn-Level Cost Observability**: Real-time token counts, per-million pricing specs (`Input $4/M · Output $20/M`), and estimated dollar costs displayed right beside execution durations.
* **Non-Blocking Multi-Turn Queue & Steering**: Queue instructions while an agent turn is actively running. Steer queued prompts directly into the running turn or edit/delete them on the fly.
* **Native Terminal Handover (Attach)**: Instantly spawn an active terminal window (`attach S`) to engage in native interactive dialog whenever full terminal fidelity is desired.

#### 🖥️ Desktop UI Schematic

```text
+---------------------------------------------------------------------------------------------------------------+
| oneAgent Desktop  [Workspace: backend-core]                     [ Search sessions, folders, workspaces... ]   |
+------------------------------------+--------------------------------------------------------------------------+
| View: [Active Sessions] (Dirs) (WS)| ⚡ backend-core / fix-auth-deadlock                         [Claude 3.7 Sonnet] |
| Filter: [All Engines v] [1 Day v]  | CWD: /Users/alexx/work/auth-service  ·  Tokens: 42.5k  ·  Cost: $0.18    |
+------------------------------------+--------------------------------------------------------------------------+
|  ▼ 📂 /Users/alexx/work/auth       | 👤 User (15:20):                                                         |
|    [C] fix-auth-deadlock     2m ago|    Lock contention causes deadlock during concurrent logins. Check       |
|    [X] refactor-token-cache 10m ago|    auth_service.go and fix it.                                           |
|    [A] benchmark-jwt-crypto  1h ago|                                                                          |
|                                    | ⚙️ Turn Status (Duration 1m 24s · Turn Usage: 8.2k tokens · $0.035)       [Collapse ▲]|
|  ▼ 📂 /Users/alexx/work/oneAgent   | ┌──────────────────────────────────────────────────────────────────────┐ |
|    [C] update-mobile-gateway 3h ago| │ ✔ [Command Executed]  go test -race -run TestConcurrentLogin ./...     │ |
|    [P] sync-sqlite-events    1d ago| │ ✔ [File Read]         internal/auth/auth_service.go                    │ |
|                                    | │ ✔ [File Edited]       internal/auth/auth_service.go (Inspect Diff)     │ |
|  ▼ 🌐 Remote: gpu-cluster-1        | └──────────────────────────────────────────────────────────────────────┘ |
|    [X] fine-tune-lora-v2    30m ago| 🤖 Assistant:                                                            |
|                                    |    The deadlock occurred due to inverted mutex acquisition order.     |
|                                    |    I have refactored the lock granularity. `go test -race` passes now.   |
+------------------------------------+--------------------------------------------------------------------------+
| 📌 Unread Sessions (2):            | ⏳ Queued Messages (1):                                                  |
|   • [X] refactor-token-cache (x3)  |   ↳ "Also add OpenTelemetry span instrumentation here"   [Edit][Del][Steer]  |
|   • [A] benchmark-jwt-crypto       +--------------------------------------------------------------------------+
|                                    | [ 📎 Attach File ]  Type your next prompt... (Enter send, Shift+Enter newline)|
| [Daemon Connected · 3 Machines]    | Model: [Default (Sonnet)]  Effort: [High v]   [ Terminal Attach ]  [ Send 🚀 ]|
+------------------------------------+--------------------------------------------------------------------------+
```

---

### 2. Mobile App (`mobile/`)

Built with **Expo (React Native)** for on-the-go oversight and mobile intervention across your entire agent fleet. Available on iOS and Android.

* **Cursor-Based WebSocket Streaming (`/v1/stream`)**: Establishes a lightweight persistent connection with the gateway, streaming only delta events by cursor to provide sub-second latency while conserving mobile battery and bandwidth.
* **Hardware-Grade Credential Security**: Gateway tokens reside in the iOS Keychain (via `expo-secure-store`), avoiding plaintext exposure.
* **Pinned Follows (`关注`)**: Pin critical sessions to track long-running multi-day tasks in a dedicated tab even after they scroll off the recent active window.
* **Native Typography & Zero HTML Overhead**: Markdown streams render straight to native Text primitives for butter-smooth scrolling.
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
 │ [X] train-lora-checkpoint │         │ ⚙️ Tool Running...        │
 │ Epoch 4/10 complete       │         │ ↳ git diff (3 files)      │
 │ Status: completed · $1.42 │         │                           │
 ├───────────────────────────┤         │ 🤖 Assistant:             │
 │ 🔴 dev-box · 1h ago       │         │ Running test suite to     │
 │ [A] docker-build-pipeline │         │ verify race conditions... │
 │ Error: exit code 1        │         ├───────────────────────────┤
 │ Status: failed    · $0.05 │         │ [💬 Input instruction...] │
 ├───────────────────────────┤         │ Model: Sonnet Effort: High│
 │  📥 Sessions 📁 Dirs ➕ New│         │ [ ⏹ Stop ]    [ 🚀 Send ] │
 └───────────────────────────┘         └───────────────────────────┘
```

---

### 3. Web App / PWA (`web/`)

A clean **Svelte & Vite** SPA pre-compiled and embedded inside the `oneagent` Go binary:
* Launch `oneagent serve` to serve both the HTTP API and the Web PWA out of the box.
* Pair with **Tailscale Serve** to get instant, secure HTTPS access across your personal devices without domain setup or TLS certificate management.

---

## ⚡ Core Feature Matrix

| Capability | oneAgent | Traditional Single-Engine CLI |
|---|---|---|
| **Multi-Engine Orchestration** | Unified CLI/API for Claude, Codex, Agy, and Pi | Incompatible syntax, disparate options |
| **Session Ingestion** | **Dual-Track**: Managed runs + Real-time passive capture of native CLI runs | Only sees sessions started within its own tool |
| **Failure Tolerance** | Autonomous workers with kernel file locks; auto-takeover on query | Process killed when terminal or SSH session drops |
| **Context Forking & Transfer** | Fork at any turn (`--fork-at`), cross-engine migration (`--from`) | Locked within a single provider's proprietary format |
| **Fleet Coordination** | Outbound reverse-tunnel architecture behind NATs & firewalls | Requires complex SSH jumps and manual terminal multiplexing |
| **Cost & Token Economics** | Token counts (input/output/cache) + real-time dollar valuations | Unmonitored blackbox until billing cycle arrives |

---

## 🚀 Quick Start

### 1. Build and Verify

Requires **Go 1.26+** and at least one logged-in agent CLI (e.g. `claude` or `codex`):

```bash
# Clone the repository
git clone https://github.com/allenXu93/oneAgent.git
cd oneAgent

# Build the oneagent binary
go build -o oneagent ./cmd/oneagent

# Inspect installed CLIs, versions, and update statuses
./oneagent cli list --all --check
```

### 2. Essential Commands

```bash
# Start a managed session (prints Session ID, e.g. 019a3b...)
./oneagent new --engine codex --cwd /path/to/repo "Fix flaky unit tests"

# Hand over conversation S to Claude to continue the refactoring
./oneagent new --engine claude --from S "Refactor based on previous findings"

# Fork from turn 2 of a native Claude conversation into a new branch
./oneagent new --engine claude --resume N --fork-at 2 "Try an event-driven design instead"

# List active and completed sessions (combining managed and passively captured sessions)
./oneagent session list --all

# Read transcript (use --chat for conversation only, --full for tool details)
./oneagent session read --chat S

# Follow session execution in real-time
./oneagent session follow S

# Inside a managed agent, register an asynchronous completion notification
./oneagent session listen S       # alias: session watch S

# Append a follow-up instruction to a running session
./oneagent session send S "Also update the README and test coverage"

# Dynamically adjust model and thinking effort for the next turn
./oneagent session set --model gpt-5.5 --effort high S

# Seamlessly attach your terminal directly to the native CLI
./oneagent attach S --terminal

# View token consumption and estimated dollar costs
./oneagent cost --week
```

Managed turns receive `ONEAGENT_SESSION_ID` and `ONEAGENT_STATE_DIR`. `session listen S`
returns after the daemon persists a one-shot watch; it survives daemon restarts. The target
must be a managed session in the same machine and state directory. The watch follows the
current task, or the last queued turn at registration. Completion, failure, cancellation,
or an incomplete result queues a message containing the target session, turn, and status
in the listening session. A busy listener handles it in a later turn. Already finished
tasks also notify; registering the same task again does not deliver it twice.

Desktop Settings → Agent saves the default model and thinking effort per machine and
agent, applied when opening a conversation or switching agents. Choose CLI default to
restore native defaults. Agent also shows collected skills. Settings → Skill groups them
by name with machine, agent, path, and content variants. Remote daemons must be updated
to report skills; their catalog normally refreshes within ten minutes.

### 3. Multi-Machine Fleet Setup

Configure `~/.config/oneagent/config.toml` on your target machines (refer to [config.example.toml](config.example.toml)), then launch the edge daemon:

```bash
# Run the edge daemon (tracks native files, syncs sessions, and claims commands)
./oneagent daemon

# Launch a session on a remote machine (e.g. gpu-1)
./oneagent new --machine gpu-1 --engine claude --cwd /repo "Fine-tune model evaluation"

# Query sessions across all fleet machines
./oneagent session list --remote
```

### 4. Running Gateway and Apps

```bash
# Start the Gateway API with embedded PWA
./oneagent serve --listen 127.0.0.1:8787

# Expose securely over Tailscale HTTPS
tailscale serve --bg https / http://127.0.0.1:8787
```

* **Desktop Client**: `cd app/desktop && go run .`
* **Mobile Client**: `cd mobile && npx expo start --ios`

---

## 🛠️ Supported Engine Matrix

| Engine | Tool / CLI | Protocol Mode | Streaming | Native Resume / Fork | Thinking Effort | Cost Tracking |
|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| **`claude`** | Claude Code | Stream-JSON | ✅ Full | Resume + Turn Fork (`--fork-at`) | `minimal` ~ `max` | ✅ Exact per-event pricing |
| **`codex`** | OpenAI Codex CLI | AppServer (FIFO) | ✅ Full | Resume + Context Copy (`--from`) | `low` ~ `xhigh` | ✅ Cache delta calculations |
| **`agy`** | Google Antigravity | Transcript Watch | ✅ Full | Resume + Context Copy (`--from`) | Inherited | ⚠️ Host transcript dependent |
| **`pi`** | Pi CLI | RPC / Extension | ✅ Full | Resume + Native Fork | Includes `off` | ✅ Price catalog translation |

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

* [Comprehensive CLI Usage & Examples (docs/usage.md)](docs/usage.md)
* [Architecture & Lifecycle Design (docs/design.md)](docs/design.md)
* [Native Desktop Client Design & Trade-offs (docs/client.md)](docs/client.md)
* [Mobile Gateway & Multi-Device Sync (docs/mobile-gateway.md)](docs/mobile-gateway.md)
* [Event Protocols & Wire Format (docs/protocol.md)](docs/protocol.md)
* [Go SDK Integration Reference (docs/sdk.md)](docs/sdk.md)

---

## 📄 License

This project is licensed under the [MIT License](LICENSE). Contributions, issues, and feature requests are welcome!
