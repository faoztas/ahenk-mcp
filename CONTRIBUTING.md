# Contributing to Ahenk MCP

Use English for project-maintained documentation, prompts, comments, and messages. Preserve MCP names, schemas, error codes, CLI commands, and SQLite compatibility. For changes to routing, snapshots, or artifacts, run the offline regression suite from the README and include results in your pull request.

Use disposable Git repositories and fixture providers for tests. If a change requires a live provider check, document the exact model, transport, policy gate, and redacted outcome. Keep raw prompts, responses, credentials, account bindings, diffs, and local state private.

Run `make dist` for Intel macOS or `make dist DIST_ARCH=arm64` for Apple Silicon. For Linux packages, run `make dist DIST_OS=linux` for amd64 or `make dist DIST_OS=linux DIST_ARCH=arm64` for arm64. Review the archive's license and third-party files and check the pinned dependency terms when dependencies change. See the [license inventory](docs/third-party-licenses.md).

## Release tags

Use `v0.7.0` for the milestone release and increment the patch component for fixes on the `0.7` line, starting with `v0.7.1`. Update the source version and changelog on the verified release revision before tagging. Push the intended `vMAJOR.MINOR.PATCH` tag to trigger native tests and package builds on macOS and Ubuntu, each on amd64 and arm64. Every extracted executable must report the exact tag version and target. Publication waits for all four archives, verification of one `SHA256SUMS.txt` manifest, and successful uploads. [Release workflow](.github/workflows/release.yml)

Live provider and host acceptance is tracked separately. [Goal ledger](docs/goal-status.md)
