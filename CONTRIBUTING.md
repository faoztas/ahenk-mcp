# Contributing to Ahenk MCP

Check [existing issues](https://github.com/faoztas/ahenk-mcp/issues) before opening a new one. Use the [bug report template](.github/ISSUE_TEMPLATE/bug_report.md) for reproducible problems and follow the [security policy](SECURITY.md) for vulnerabilities. Follow the [code of conduct](CODE_OF_CONDUCT.md) in project discussions.

Use English for project-maintained documentation, prompts, comments, and messages. Preserve MCP names, schemas, error codes, CLI commands, and SQLite compatibility. For changes to routing, snapshots, or artifacts, run the offline checks below and include results in your pull request.

Use disposable Git repositories and fixture providers for tests. If a change requires a live provider check, document the exact model, transport, policy gate, and redacted outcome. Keep raw prompts, responses, credentials, account bindings, diffs, and local state private.

## Local checks

```sh
CGO_ENABLED=0 go test -mod=readonly -count=1 ./...
CGO_ENABLED=1 go test -mod=readonly -race -count=1 ./...
CGO_ENABLED=0 go vet -mod=readonly ./...
go mod verify
```

The race detector requires a C toolchain, such as Xcode Command Line Tools on macOS. CI runs the offline suite, vet, module verification, race tests, and an extracted package check on all four supported platforms. Intel macOS CI also compares independent build outputs and tests the extracted package's MCP restart contract. [CI workflow](.github/workflows/ci.yml)

Run `make dist` for Intel macOS or `make dist DIST_ARCH=arm64` for Apple Silicon. For Linux packages, run `make dist DIST_OS=linux` for amd64 or `make dist DIST_OS=linux DIST_ARCH=arm64` for arm64. Review the archive's license and third-party files and check the pinned dependency terms when dependencies change. See the [license inventory](docs/third-party-licenses.md).

## Release tags

Use tags in the form `vMAJOR.MINOR.PATCH`. Increment the minor version for pre-1.0 milestones and the patch version for fixes on a milestone line. Update the source version and changelog on the verified release revision before tagging. Push the intended tag to trigger native tests and package builds on macOS and Ubuntu, each on amd64 and arm64. Every extracted executable must report the exact tag version and target. Publication waits for all four archives, verification of one `SHA256SUMS.txt` manifest, and successful uploads. [Release workflow](.github/workflows/release.yml)

Live provider and host acceptance is tracked separately. [Goal ledger](docs/goal-status.md)
