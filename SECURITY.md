# Security

Treat the gateway, database and connected machines as one trust boundary. A session may include source code, local paths, messages and tool output. Review collection exclusions and restrict access to backups, logs and exports.

## Deployment

- Keep the listener on loopback or a trusted private network. Use HTTPS for remote clients. Enable proxy trust only behind your own TLS terminator and prevent direct access to the upstream listener.
- Run `oneagent serve token` separately for each device. Store its output privately. Grant read access first, control only when needed, and use separate machine-bound ingest tokens. Remove a lost device's credential from the server, restart it and replace the client credential.
- Confirm the destination before entering a token. The mobile app starts without a gateway. The web client keeps a token only while the page is open.
- Leave remote command acceptance off unless every controller and database writer is trusted. Run agents in isolated workspaces with least privilege. Native CLI permissions, installed extensions and local settings still apply.
- Use interactive approval for sensitive work. Local `new --approval bypass` requests elevated automation for that session, including later turns. Never use it with untrusted tasks, remote control or sensitive data. Upgrading does not change a CLI process already running.

## Reporting

Please use **Security → Report a vulnerability** on the repository if available. Otherwise ask the maintainers for a private contact channel without disclosing details publicly. Include the affected version, platform, impact and a minimal reproduction with fictional data. Do not attach raw sessions, configuration, tokens or full logs.

If a credential was exposed, revoke it promptly, replace it where used and check access records. Removing text from Git does not revoke a credential.
