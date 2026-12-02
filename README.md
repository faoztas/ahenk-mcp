# Ahenk MCP

Ahenk MCP is a local Model Context Protocol server for delegating scoped tasks from Codex, Claude Code, and other MCP clients. It queues jobs, routes them by quota and repository policy, and returns results with a reviewable audit trail.

[CI](https://github.com/faoztas/ahenk-mcp/actions/workflows/ci.yml) · [Releases](https://github.com/faoztas/ahenk-mcp/releases) · [Operator guide](docs/operator-guide.md) · [Apache-2.0](LICENSE)

## Requirements and installation

Use a [published release](https://github.com/faoztas/ahenk-mcp/releases) and verify its archive with `SHA256SUMS.txt`. Prebuilt binaries do not require Go. Git is required for registered repositories.

| Platform | CI check | Release archive |
| --- | --- | --- |
| macOS, Intel | macOS x64 | `ahenk-darwin-amd64.tar.gz` |
| macOS, Apple Silicon | macOS arm64 | `ahenk-darwin-arm64.tar.gz` |
| Linux, x86-64 | Ubuntu x64 | `ahenk-linux-amd64.tar.gz` |
| Linux, ARM64 | Ubuntu arm64 | `ahenk-linux-arm64.tar.gz` |

[Verified binary installation](docs/installation.md#install-the-prebuilt-binary) · [Build from source with Go 1.27 or newer](docs/installation.md#build-from-source) · [Release workflow](.github/workflows/release.yml)

## Quickstart

1. [Create the offline fixture](docs/installation.md#try-the-offline-fixture) to get a disposable Git repository and an `ahenk.json` file. The fixture requires no provider account.
2. Connect your client using the [Codex CLI and ChatGPT desktop example](examples/codex-ahenk.toml) or the [Claude Code example](examples/claude-ahenk.mcp.json). Use absolute paths to the executable and `ahenk.json`. Other MCP clients can launch `ahenk serve --stdio --config /absolute/path/to/ahenk.json` over local stdio.
3. Call `ahenk.list_capabilities` with `{"repo_id":"demo"}` and look for `scheduler_status: active`. Then [submit the fixture job](docs/installation.md#connect-codex-or-claude-code) and inspect its result.

## Providers and scope

Ahenk supports offline fixtures and scoped routes for AGY Headless, OpenCode Free, Codex CLI, and Claude CLI. Register approved Git repositories and file paths in `ahenk.json` and keep job state outside those repositories.

- [Provider configuration and repository permissions](docs/operator-guide.md#configuration-and-security)
- [Routing, quotas, and repository presets](docs/operator-guide.md#quota-aware-routing)
- [Snapshots, artifacts, and multi-client operation](docs/operator-guide.md#workspace-snapshots-artifacts-and-handoffs)
- [Diagnostics and MCP tool reference](docs/operator-guide.md#status-and-limitations) · [MCP tools](docs/installation.md#mcp-tools)
- [Private source policy](docs/private-source-policy.md) · [Local Swift and XCTest](docs/local-swift.md) · [Acceptance evidence](docs/goal-status.md)

## Support and contributing

Use [GitHub Issues](https://github.com/faoztas/ahenk-mcp/issues/new/choose) for reproducible bugs with redacted diagnostics. Report vulnerabilities through the [security policy](SECURITY.md).

[Contributing and local checks](CONTRIBUTING.md) · [Code of conduct](CODE_OF_CONDUCT.md) · [Changelog](CHANGELOG.md) · [Third-party licenses](docs/third-party-licenses.md)
