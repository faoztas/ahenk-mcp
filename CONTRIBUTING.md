# Contributing to Ahenk MCP

Use English for project-maintained documentation, prompts, comments, and messages. Preserve MCP names, schemas, error codes, CLI commands, and SQLite compatibility. For changes to routing, snapshots, or artifacts, run the offline regression suite from the README and include results in your pull request.

Use disposable Git repositories and fixture providers for tests. If a change requires a live provider check, document the exact model, transport, policy gate, and redacted outcome. Keep raw prompts, responses, credentials, account bindings, diffs, and local state private.

For local macOS packages, run `make dist` for Intel and `make dist DIST_ARCH=arm64` for Apple Silicon. Review the archive's license and third-party files and check the pinned dependency terms when dependencies change. See the [license inventory](docs/third-party-licenses.md).

## Release tags

Use `v0.7.0` for the milestone release and increment the patch component for fixes on the `0.7` line, starting with `v0.7.1`. Update the source version and changelog on the verified release revision before tagging. Push the intended `vMAJOR.MINOR.PATCH` tag to trigger the [release workflow](.github/workflows/release.yml). It runs the tests and checks the packaged executable's version on native Intel and Apple Silicon runners. The release is published after both archives and `SHA256SUMS.txt` are uploaded. Check the [goal ledger](docs/goal-status.md) for separate live provider and host acceptance.
