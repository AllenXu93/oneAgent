# Contributing to oneAgent

Start with [the architecture guide](docs/architecture.md) and [module conventions](docs/modules/README.md). Include a regression test when fixing behavior. Run the checks for the modules you changed.

```sh
go test ./...
(cd app/desktop && GOTOOLCHAIN=auto go test ./...)
(cd app/web && npm ci && npm run check && npm test && npm run build)
(cd app/mobile && npm ci --ignore-scripts && npm run typecheck && npm test && npm run lint)
```

Use fictional fixtures and reserved example domains. Review the staged diff, commit author, co-author trailers and screenshots for private information. Use an email address you are comfortable publishing. Do not commit customer data, credentials, logs, internal endpoints, private service names, local databases or signing material. See [SECURITY.md](SECURITY.md) for private reporting.

Contribute only code and assets you have permission to publish under the project's [MIT license](LICENSE). Keep third-party attribution intact and document new dependencies.

## Release checks

Scan a fresh source export with `gitleaks dir --redact=100` and the intended repository history with `gitleaks git --redact=100 --log-opts="--all --full-history -m"`. Review the actual branches, PR text, screenshots, logs and artifacts that will be visible. Do not mirror a private development repository as a release shortcut.

For a desktop build run `python3 scripts/check-desktop-release.py /path/to/oneAgent.app` and scan the unpacked bundle for secrets. Verify signatures and review third-party license files before distributing. The bundled Node runtime is copied from a checksum-verified upstream archive. Keep its license and the notices produced from esbuild's input list.

When upgrading MyGo, refresh `app/desktop/resources/LICENSE.mygo` from the pinned module. The terminal plugin records the source revision for its bundled native library in `plugins/terminal/mygo-plugin.json`. Use the LICENSE from that Ghostty revision for `app/desktop/resources/LICENSE.ghostty`.
