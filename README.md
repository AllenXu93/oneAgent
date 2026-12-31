# oneAgent

**English** · [简体中文](README_zh.md)　｜　[Quick start](#quick-start) · [Desktop](app/desktop/README.md) · [Mobile](mobile/README.md) · [Docs](docs/INDEX.md)

**Keep one coding task together across agents and devices.** Let Codex implement a change, ask Claude Code to review the same files, and handle approval requests from your phone. Back at your desk, open the reply to see what changed in that turn.

![A hand-drawn oneAgent workflow. Codex edits retry.go, Claude Code reviews the patch, and a developer approves a request on mobile and inspects the diff on desktop.](docs/images/oneagent-workflow-en.webp)

oneAgent runs on your own macOS or Linux machine. It uses the **Codex, Claude Code, Antigravity, Pi and Grok** CLIs you already have installed and signed in. Start on one machine and add a self-hosted gateway when you want remote access.

## One change, three questions

Suppose an agent fixes a retry loop and reports that the tests pass. You still want to know whether it counted the **initial request** as a retry.

| What you want to know | Where to look |
| --- | --- |
| What did we originally agree on? | Search for `retry.go` across titles, messages and tool output. The daemon can also index sessions you started directly in a supported CLI. |
| Would another agent catch a mistake? | Choose a second CLI in the original conversation and send a review request. Both conversations appear under one task. Choose the recipient for each follow-up. |
| What actually changed? | Open the results on a reply to inspect available file diffs, images and published reports. A completion notification takes you back to the relevant turn. |

## Quick start

Run these commands from the repository root on macOS or Linux with Go 1.26+ and Make. The first task uses Codex. The optional review uses Claude Code. Sign in to each CLI you plan to use. Real tasks consume your provider's model quota.

```sh
make build
./oneagent cli list --all
```

The commands above do not start a model task. Look for the path of your CLI in the output. If you only have one agent, substitute its [engine ID](#engines-and-developer-interfaces) for `codex` in step 1 and skip to step 3.

### 1. Give Codex a small, testable task

Create a Go function with a boundary bug in a temporary directory. Keep using the same shell so that `demo` and `sid` stay available.

```sh
demo=$(mktemp -d)
git init -q "$demo"
printf 'package retry\n\nfunc attempts(retries int) int { return retries }\n' > "$demo/retry.go"

sid=$(./oneagent new --engine codex --cwd "$demo" \
  "Fix retry.go. Always make the initial request. Treat negative retries as zero. Edit only this file.")
./oneagent session wait "$sid"
cat "$demo/retry.go"
```

`new` prints the session ID. `wait` prints the last reply when the turn ends. Check the result yourself. For `-1`, `0` and `2` retries, you should get `1`, `1` and `3` total attempts.

### 2. Ask Claude Code for a second opinion

```sh
review=$(./oneagent new --engine claude --cwd "$demo" --from "$sid" \
  "Review only. Do not edit files. For -1, 0 and 2 retries, show expected vs actual attempts and explain each.")
./oneagent session wait "$review"
./oneagent session read --chat "$review"
```

`--cwd` gives both agents access to the same files. `--from` copies user and assistant messages into a new session without replaying tool calls. For a blind review, drop `--from "$sid"` and state the rules in your review request.

> The import limit is 200 messages or 32,768 characters. If either limit is exceeded, the task still runs and a notice explains why the history was omitted. For linked conversations and directed follow-ups, use [workspace handoff](docs/工作区交接指南.md) on desktop or web.

### 3. Return to the implementation

```sh
./oneagent session send "$sid" "Add a table-driven test for -1, 0 and 2 retries."
./oneagent session follow "$sid"
./oneagent cost --session "$sid"
```

Press Ctrl+C to stop watching the output. The worker keeps running. Use `./oneagent session stop "$sid"` to stop the session. Cost estimates use reported token counts and available model prices. Check your provider's bill for actual charges.

## Everyday workflows

### Keep using your terminal

A background worker runs sessions started with `oneagent new`. You can also launch your usual CLI directly. Run `./oneagent daemon` to index supported native session files locally. Indexing history alone gives oneAgent no control over an external process.

| Task | Command |
| --- | --- |
| List recent sessions, including completed work | `./oneagent session list --all --limit 10` |
| Search titles, messages and tool output | `./oneagent session search retry.go` |
| Read just the conversation or include stored tool input and output | `./oneagent session read --chat "$sid"` or `./oneagent session read --full "$sid"` |
| Set reasoning effort for the next turn | `./oneagent session set --effort high "$sid"` |
| Take over an idle session in its native CLI | `./oneagent attach "$sid"` |
| Check weekly usage and model prices | `./oneagent cost --week` and `./oneagent pricing` |

<details>
<summary>When should I resume, fork, hand off or transfer a snapshot?</summary>

| Goal | Action | What carries over |
| --- | --- | --- |
| Continue with the same agent | `session send` | A new turn in the current managed session |
| Try a different decision | `new --resume <native-id> --fork-at 2` with a supported engine and the original directory | A branch of the native conversation. Files still share the working directory. Use a separate Git worktree to isolate edits. |
| Give another agent background | `new --from` | User and assistant text in a separate session |
| Keep implementation and review under one task | Workspace handoff on desktop or web | Linked conversations, the handoff request and a choice of recipient for follow-ups |
| Move uncommitted edits across machines | `handoff scan` → `publish --path` → `start` | Selected file changes. The target needs a compatible Git baseline. [Example](docs/工作区交接指南.md#用命令行分开发布和接手) |

</details>

### Organize work on desktop

Browse the [desktop app](app/desktop/README.md) by session, workspace or board. Subagents stay grouped with the parent conversation. Queue a follow-up while an agent works, or steer the current turn when the engine supports it.

- **Review and revise.** Start an [automated review](docs/usage.md#桌面自动评审) with `/review claude Check retry boundaries` and check progress with `/review status`. This authorizes the implementation session to make fixes. Use the separate review above if you only want feedback.
- **Reuse project knowledge.** Enable [project memory](docs/project-memory.md) for selected workspaces to keep build commands, test conventions and decisions. With injection enabled, selected notes are sent to the model as context.
- **Track usage.** Compare estimated costs for a task with the subscription quota reported by each CLI. Available quota windows vary by provider.

<details>
<summary>See the desktop quota panel</summary>

![The desktop quota panel displays available usage windows and reset times by CLI.](docs/images/oneagent-quota.png)

</details>

### Step away from your desk

Enable [interactive approvals and questions](docs/session-agent-actions.md) for a supported managed session. Review command or file requests and answer questions on desktop or mobile. A [completion notification](docs/turn-completion-notifications.md) opens the relevant turn so you can check [file changes and artifacts](docs/session-results.md).

The mobile app also supports [scheduled work, GitHub PR reviews and time-limited result sharing](docs/automation-and-sharing.md). Check the selected text, attachments and expiry before sharing. Anyone with the link can read the snapshot.

## Choose your setup

| Use case | What you need | Guide |
| --- | --- | --- |
| Run and search locally | CLI and a signed-in agent. Run the daemon to index native history. | [CLI handbook](docs/usage.md) |
| macOS desktop | Separate Go module using Go 1.27.3. Packaging also requires Node and npm. | [Run and build](app/desktop/README.md#运行) |
| Phone or browser | Self-hosted gateway, HTTPS and a device token. The full multi-machine setup uses PostgreSQL. | [Gateway](docs/mobile-gateway.md) · [Mobile app](mobile/README.md) |
| Hand off to another machine | A daemon on the target host, appropriate permissions and a mapped workspace | [Multiple machines](docs/usage.md#多台机器) · [Directory mapping](docs/工作区交接指南.md#映射各环境的目录) |

The agent runs where the working directory lives. Phones and browsers use the gateway to read sessions and send requests. A local handoff can see uncommitted files in the same directory. A remote mapping selects a directory on another host. To move changes there, sync your code first or use a [review snapshot](docs/usage.md#跨机器交接代码审查).

<details>
<summary>Build the embedded web client and start a gateway</summary>

Use [config.example.toml](config.example.toml) and the [gateway guide](docs/mobile-gateway.md) to prepare `~/.config/oneagent/config.toml`. Build the web client before compiling Go so the binary includes the UI at `/app/`.

```sh
(cd web && npm ci && npm run build)
make build
./oneagent serve token
```

Generate a separate token for each device. Keep the output private and put it in the corresponding entry under `[gateway.tokens]`. Configure storage and device permissions before starting the local listener.

```sh
./oneagent serve --listen 127.0.0.1:8787
```

Visit `http://127.0.0.1:8787/app/` locally. Use a trusted HTTPS endpoint for other devices. Enter the gateway address on first mobile login. Reloading the web page requires the token again.

</details>

<details>
<summary>Find unfinished work on another machine</summary>

Exclude private directories with `[collect].exclude_dirs` before running `./oneagent daemon` on the execution host. Use `./oneagent daemon install` to start it at login and `./oneagent daemon uninstall` to remove the service.

Configure the gateway URL and device token under `[remote]` on the controlling machine. Then check machine heartbeats, list unfinished main sessions and search user messages.

```sh
./oneagent fleet machines
./oneagent fleet sessions --scope main --status unfinished --brief
./oneagent fleet search --role user -- retry.go
```

</details>

> [!IMPORTANT]
> Conversations can contain source code, credentials and tool output. Review collection scope before syncing. Enable `accept_commands` only if you trust the controllers and database writers. Local `--approval bypass` requests elevated permissions for the session, including later turns. See [security guidance](SECURITY.md).

## Engines and developer interfaces

| CLI | `--engine` | Fork at a specific point | `--no-tools` | Compact context |
| --- | --- | --- | --- | --- |
| OpenAI Codex | `codex` | Yes | Yes | Yes |
| Claude Code | `claude` | Yes | Yes | Yes |
| Antigravity | `agy` | — | Yes | — |
| Pi | `pi` | — | Yes | Yes |
| Grok | `grok` | — | — | — |

The table shows the capabilities exposed by oneAgent's drivers. Installed CLI versions and models may impose further limits. See [native resume and fork](docs/usage.md#续用与分叉原生会话) and [engine message formats](docs/messages/README.md).

To manage sessions from a Go application, start with `session.Manager` in the [Go SDK](docs/sdk.md). The host must call `session.ServeWorkerIfRequested()` before parsing arguments. See the [CLI entry point](cmd/oneagent/main.go) for a working example.

[Architecture](docs/architecture.md) · [Event protocol](docs/protocol.md) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [MIT license](LICENSE)
