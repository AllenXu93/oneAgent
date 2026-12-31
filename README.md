# oneAgent

**English** · [简体中文](README_zh.md)　｜　[User guide](docs/usage.md) · [Desktop](app/desktop/README.md) · [Mobile](mobile/README.md)

**Keep using your favorite coding CLI. Pick up the same conversation in oneAgent and switch back when you like.**

oneAgent works with **Codex, Claude Code, Grok, Pi and Antigravity**. Keep your existing CLI setup and start tasks directly in your terminal, just as you do today.

![One session, two ways in. Start in the native CLI, continue in oneAgent and return to the original CLI.](docs/images/oneagent-workflow-en.webp)

## Why oneAgent

- **Continue the same session.** Start in Codex, check progress and send a follow-up from your phone, then pick up in Codex at your desk. The conversation stays with you.
- **Bring in another agent.** Ask Claude Code to review what Codex wrote in the same workspace. Their conversations stay separate and linked under one task, so you can compare the feedback with the changes.
- **See what needs you.** Track work on your laptop and remote machines together. Respond to approval requests and inspect the files changed in each turn.

## Desktop and mobile

The same retry fix on two screens. Browse projects alongside the code on desktop, then check the test results and follow up on your phone.

<p align="center">
  <img src="docs/images/oneagent-desktop.png" width="74%" alt="Desktop showing conversations across agents alongside a Codex reply with code and test results">
  <img src="docs/images/oneagent-mobile.png" width="24%" alt="Mobile showing the same Codex session, test results and message composer">
</p>

*Rendered with demo data. The mobile view uses the mobile client's web preview.*

## Architecture

Agents run on the machine that holds your code. A local daemon indexes native session records and uses each CLI's resume support to continue a conversation. Switch control when the session is idle so only one process writes to it at a time.

```mermaid
flowchart LR
    T["Terminal"] <--> C["Agent CLI"]
    C <--> D["Local daemon"]
    D <--> A["Desktop"]
    D <--> G["Self-hosted gateway"]
    G <--> P["Mobile · Web"]
    G <--> R["Remote daemon"]
```

Local use needs no gateway. For access from other devices, configure a [self-hosted gateway](docs/mobile-gateway.md) and device permissions.

[Architecture](docs/architecture.md) · [Documentation](docs/INDEX.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE)
