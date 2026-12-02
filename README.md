# Ahenk MCP

Ahenk MCP is a local Model Context Protocol server for delegating scoped tasks from Codex, Claude Code, and other MCP clients. It queues jobs, routes them by quota and repository policy, and returns results with a reviewable audit trail.

[CI](https://github.com/faoztas/ahenk-mcp/actions/workflows/ci.yml) · [Releases](https://github.com/faoztas/ahenk-mcp/releases) · [Apache-2.0](LICENSE)

[Install](#requirements-and-installation) · [Try the offline fixture](#try-the-offline-fixture) · [Connect an MCP client](#connect-codex-or-claude-code) · [Get help](#support-and-contributing)

## Requirements and installation

The current source version is `0.7.0`. The tag-triggered release workflow builds the following archives and verifies them against a shared `SHA256SUMS.txt` before publishing. Each archive includes the executable, Apache license, and upstream license notices. [Release workflow](.github/workflows/release.yml)

| Platform | Release archive |
| --- | --- |
| macOS, Intel | `ahenk-darwin-amd64.tar.gz` |
| macOS, Apple Silicon | `ahenk-darwin-arm64.tar.gz` |
| Linux, x86-64 | `ahenk-linux-amd64.tar.gz` |
| Linux, ARM64 | `ahenk-linux-arm64.tar.gz` |

### Install the prebuilt binary

Run this in a native macOS or Linux terminal. It uses `curl` and `tar` on both platforms, with `shasum` on macOS and `sha256sum` on Linux. Set `AHENK_TAG` to a published tag that includes your archive and `SHA256SUMS.txt`. Use the [source build](#build-from-source) while those assets are pending. The script verifies the checksum and the executable's version and platform before installing to `~/.local/bin`. Prebuilt installation works without Go. [GitHub Releases](https://github.com/faoztas/ahenk-mcp/releases)

```sh
(
  set -eu
  tag="${AHENK_TAG:?Set AHENK_TAG to a published release tag}"
  case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) printf 'Unsupported operating system\n' >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) printf 'Unsupported machine architecture\n' >&2; exit 1 ;;
  esac
  package="ahenk-$os-$arch"
  archive="$package.tar.gz"
  base="https://github.com/faoztas/ahenk-mcp/releases/download/$tag"
  downloads="$(mktemp -d)"
  trap 'rm -rf "$downloads"' EXIT
  cd "$downloads"
  curl -fsSLO "$base/$archive"
  curl -fsSLO "$base/SHA256SUMS.txt"
  awk -v archive="$archive" '
    NF == 2 && $2 == archive { print; matches++ }
    END { if (matches != 1) exit 1 }
  ' SHA256SUMS.txt > archive.sha256
  case "$os" in
    darwin) shasum -a 256 -c archive.sha256 ;;
    linux) sha256sum -c archive.sha256 ;;
  esac
  tar -xzf "$archive"
  version="$("./$package/ahenk" --version)"
  test "$version" = "ahenk ${tag#v} $os/$arch"
  bin_dir="$HOME/.local/bin"
  mkdir -p "$bin_dir"
  staged="$(mktemp "$bin_dir/.ahenk.XXXXXXXX")"
  trap 'rm -f "$staged"; rm -rf "$downloads"' EXIT
  install -m 0755 "$package/ahenk" "$staged"
  mv -f "$staged" "$bin_dir/ahenk"
  "$bin_dir/ahenk" --version
)
```

Use `~/.local/bin/ahenk` directly or add `~/.local/bin` to your `PATH`. Git is required for registered repositories and the offline fixture below.

### Try the offline fixture

The fixture exercises the scheduler and a synthetic patch without signing in to a provider. This command creates a disposable Git repository, a private state directory, and a ready-to-use configuration. [Fixture configuration reference](examples/ahenk.fixture.json)

```sh
(
  set -eu
  umask 077
  demo_dir="$(mktemp -d /tmp/ahenk-demo.XXXXXXXX)"
  demo_dir="$(cd "$demo_dir" && pwd -P)"
  mkdir "$demo_dir/state"
  git init -q "$demo_dir/repo"
  printf 'before\n' > "$demo_dir/repo/fixture.txt"
  git -C "$demo_dir/repo" add fixture.txt
  git -C "$demo_dir/repo" -c user.name=Fixture -c user.email=fixture@example.test \
    -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -qm "Initialize fixture"
  cat > "$demo_dir/ahenk.json" <<EOF
{
  "state_dir": "$demo_dir/state",
  "enable_fixture": true,
  "repositories": {
    "demo": {
      "root": "$demo_dir/repo",
      "allowed_paths": ["fixture.txt"],
      "providers": ["fixture-a", "fixture-b"]
    }
  },
  "providers": []
}
EOF
  printf 'Configuration file: %s\n' "$demo_dir/ahenk.json"
)
```

Use the printed configuration path in the client setup below and submit the sample `delegate_task` request. [Connect Codex or Claude Code](#connect-codex-or-claude-code)

### Build from source

Install Go 1.27 or newer and Git. The core uses pure-Go SQLite and builds with CGO disabled.

```sh
git clone https://github.com/faoztas/ahenk-mcp.git
cd ahenk-mcp
mkdir -p bin
CGO_ENABLED=0 go build -mod=readonly -trimpath -o bin/ahenk ./cmd/ahenk
bin/ahenk --version
```

## Connect Codex or Claude Code

Replace the placeholders in each client example with the same absolute path to the Ahenk binary and the same absolute path to your local `ahenk.json`. Both clients use the same `state_dir` from that configuration. Ahenk uses local stdio, with JSON-RPC on standard output and diagnostics on standard error. The client launches the executable and passes each array element as one argument. Keep each path as one string, including any spaces.

- **Codex CLI and ChatGPT desktop.** Use `~/.codex/config.toml` for a shared installation or a trusted project's `.codex/config.toml` for project-specific settings. Reconnect after changing the configuration. The example uses Codex's `writes` approval mode. Ahenk advertises read-only MCP annotations for discovery and result queries. [Codex example](examples/codex-ahenk.toml) · [Codex MCP configuration](https://learn.chatgpt.com/docs/extend/mcp?surface=app#configure-with-configtoml)
- **Claude Code.** Save the example as `.mcp.json` at the project root, or merge `mcpServers.ahenk` into the existing file. Start Claude Code interactively, review the command and config path, then approve the project server when prompted. Keep the edited copy with local paths private. [Claude Code example](examples/claude-ahenk.mcp.json) · [Claude Code project servers](https://code.claude.com/docs/en/mcp#project-scope)

For a Gemini or OpenCode host pilot, register a stdio server named `ahenk` using the same executable and four arguments shown in the client examples. In each host, select the delegation tool exposed by that Ahenk server.

Review the repository and provider permissions in `ahenk.json` before enabling the server in either client. For the offline fixture, call `list_capabilities` with `{"repo_id":"demo"}` to confirm the scheduler and fixture routes are available. The repository ID refers to the registration in `ahenk.json`, so these calls work from different client working directories.

Submit this example with `delegate_task`.

```json
{
  "request_id": "demo-1",
  "repo_id": "demo",
  "objective": "Verify the synthetic patch workflow",
  "acceptance": [{"id": "patch", "description": "Return an applicable patch for fixture.txt"}],
  "allowed_paths": ["fixture.txt"],
  "mode": "patch",
  "data_class": "synthetic",
  "deadline_seconds": 120
}
```

Call `get_job_status` with `{"job_id":"<returned-job-id>"}` until terminal. Pass the same argument to `get_job_result` for `result.summary` and `result.artifact_id`. To inspect the verified change from `before` to `after`, call `get_job_result` with `{"job_id":"<returned-job-id>","view":"diff","artifact_id":"<returned-artifact-id>"}`.

Both `get_job_status` and `get_routing_audit` accept an optional repository filter, for example `{"job_id":"<returned-job-id>","repo_id":"demo"}`. A job from a different repository returns `NOT_FOUND`.

Ahenk registers 13 MCP tools.

| Operator action | Tools |
| --- | --- |
| Submit work | `delegate_task`, its alias `spawn_subagent`, and `delegate_batch` |
| Monitor and control jobs | `wait_jobs`, `get_job_status`, `list_jobs`, `cancel_job`, `resume_job` |
| Inspect the outcome and actual attempts | `get_job_result`, `get_routing_audit` |
| Inspect availability | `list_capabilities`, `get_provider_quotas`, `get_active_circuit_breakers` |

## Architecture

```mermaid
flowchart LR
    Codex["MCP host"] <-->|MCP over stdio| Server["Ahenk MCP"]
    Server --> Scheduler["Scheduler and route policy"]
    Scheduler <--> State["SQLite job, quota and audit state"]
    Scheduler --> Snapshot["WorkspaceSnapshot"]
    Snapshot --> Worker["Scoped provider worker"]
    Worker --> Verify["Result and artifact verification"]
    Verify --> State
    Verify --> Handoff["Verified batch handoff"]
    Handoff --> Scheduler
    Quota["CodexBar and provider usage evidence"] --> Scheduler
```

## Providers and execution modes

| Provider | Implemented scope |
| --- | --- |
| Local fixtures | Offline, explicitly enabled `read_only` and `patch` tasks, including verified batch handoffs. |
| Antigravity (AGY Headless) | Restricted synthetic pilot through an audited and signed CLI, using the existing authorized local session. Live M1 verified a narrowly scoped synthetic patch. The `analysis` and `review` profiles receive scoped snapshot context and keep provider filesystem tools disabled. |
| OpenCode Free | Anonymous, tool-free, synthetic `read_only` tasks using a trusted installed OpenCode binary and exact zero-price models. The legacy 2.2.6 adapter defaults to `stateless_text`. Discovery on current native clients requires `native_read_ask`. [Discovery configuration](#intel-opencode-free-discovery) |
| Codex CLI and Claude CLI | For read-only file analysis, explicitly set `allowed_paths` and a `public` or `synthetic` data class. Ahenk supplies the approved snapshot files. Objective-only requests carry no file contents. Reviewers receive the verified diff for their scoped handoff. The Intel Codex option-parser check and Claude CLI fixtures cover invocation. Live host-to-worker results are tracked separately. [Pilot results](docs/goal-status.md#host-pilot-baseline-on-26-november-2026) |
| CodexBar | Optional quota observation. Worker headroom requires a fresh observation bound to the worker identity and quota window. |
| GitHub Copilot CLI | Disabled pending verification of access and cost policies. |

Provider CLI availability, model access, and subscription quotas depend on your own authorized accounts. Sign in to AGY through its supported client before using subscription routes. Historical OpenCode Free acceptance used an anonymous worker. The offline fixture workflow requires no provider account.

## Configuration and security

Register each repository by ID, absolute Git root, path allowlist, and provider allowlist. The repository needs a `HEAD` commit. Keep the state directory outside all registered repositories and restricted to its owner (`0700`). Keep local configuration, account bindings, databases, diffs, and logs out of version control. Ahenk reads JSON via `--config`; the offline setup needs no environment variables.

Each repository may set `limits` to tighten the scheduler policy. Supported keys are `max_batch_tasks`, `max_active`, `max_deadline_seconds`, `minimum_quality_tier`, and `require_independent_review`. A repository’s `AGENTS.md` can enter the snapshot only through the registered and requested path scope. Its contents cannot grant permissions. Session continuations remain inside the provider attempt that created them.

Provider opt-in is separate from repository permission. The live pilots require synthetic data and verified provider identities. A dedicated local server can opt in to [private source analysis](docs/private-source-policy.md) with reviewed file and brief digests and an expiring grant for an exact supported route. A path allowlist and temporary workspace restrict the context Ahenk prepares, while the operating system and provider still determine subprocess access. See the [security policy](SECURITY.md).

- **AGY.** `ahenk probe-agy --config FILE` checks the audited binary, signature, and official `/usage` output. Use an exact currently installed model from `agy models`. The signed worker must report fresh native subscription windows for the selected model. Ordinary read-only admission checks the restricted agent profile and checks model, workspace, agent, and permission mode before sending the prompt. Ahenk disables automatic updates and requests `useG1Credits:false`. The CLI does not attest the effective runtime credit setting.
- **OpenCode.** Use `ahenk probe-opencode-catalog --config FILE` to inspect the configured executable’s isolated catalog. Use `--public` for the public catalog. Check the exact model, binary fingerprint, anonymous price evidence and transport against current admission before dispatch. The free catalog rotates. The 10 November receipt applied to one 2.2.6 native route. On 26 November 2026, a direct anonymous Intel 2.4.1 native call returned the expected marker and reported zero cost. The Gemini and Codex host pilots still need candidate results. A read-only native attempt starts a worker on loopback and rejects permission requests and results containing tool calls. Verify the terminal result and reported cost on the selected route. [Historical receipt](docs/evidence/g036-opencode-reconciliation.md)
- **AGY routing upgrade.** Use `agy` in repository provider lists and target provider preferences, and `agy/<model>` for qualified model preferences. New routing decisions, audit entries and quota telemetry use the native ID. Historical routing records retain their original spelling. Private grants continue to require an exact provider and model match.
- **CodexBar.** `ahenk decode-quota --provider codex` (also `antigravity` or `copilot`) normalizes a usage export from stdin without emitting account identifiers. `enable_codexbar` enables live polling of the pinned local binary. For live account binding, `codexbar_account_sha256` accepts `codex` and `agy`. Set each configured key to the SHA-256 of its independently verified, trimmed, lowercase account email. Leave a binding unset if the working session cannot be independently identified. `ahenk probe-codexbar --config FILE --provider codex` (or `agy`) checks the effective source and match without starting the scheduler.
- **Capacity policy.** The optional `capacity_policy` object defaults to `{"mode":"quality_first","agy_weekly_min_remaining_pct_while_codex_available":15,"codex_low_pct":20,"codex_critical_pct":10}`. `balanced` gives latency more weight. `conserve` favors lower usage within the same verified quality tier. Tasks can select a mode through `strategy`. When CodexBar is enabled, Ahenk refreshes its cached quota snapshot every 60 seconds. A controller observation alone cannot establish a worker’s remaining quota. Each AGY family has a separate reserve, a bounded dispatch buffer, and a native subscription quota check before a prompt. Unknown Codex capacity keeps the reserve in place.
- **Capacity warnings.** `list_capabilities` with `include_quota:true` returns the normalized controller, AGY, and OpenCode Free capacity alongside the existing quota fields. Supply `repo_id` for a scoped utility routing preview. Job responses include stable warning IDs and route evidence when relevant. Use `model_audit_file` for the discovered model inventory. Inference evidence admits scoped read-only work. Explicit architecture, planning, reasoning, and research requests require evidence for the requested role. A repository can allow a task-scoped reserve exception with `allow_agy_weekly_reserve_override:true` and a short `agy_weekly_reserve_override` justification on that task. The exception preserves cost, account, exhaustion, and review checks.

### Intel OpenCode Free discovery

For a synthetic read-only pilot with the installed OpenCode App binary, add this entry to the top-level `providers` array. Allow `opencode` in the intended repository’s own `providers` list. Keep the offline fixture configuration separate.

```json
{
  "id": "opencode",
  "path": "/Applications/OpenCode.app/Contents/Resources/opencode-cli",
  "enable_synthetic": true,
  "opencode_transport": "native_read_ask",
  "model": ""
}
```

The provider’s optional `expected_binary_sha256` setting (also accepted as `binary_sha256`) enforces an exact operator pin. With an empty or omitted pin, discovery records the trusted executable’s observed SHA-256 and version when available. An update during a session requires rediscovery.

Leave `model` empty to list the current OpenCode Free text models admitted from the public catalog and the installed OpenCode server's model inventory. To restrict discovery to one exact model, set its full `opencode/<model>` ID. Call `list_capabilities` with `{"repo_id":"demo","provider":"opencode","refresh_catalog":true,"include_quota":true}`, substituting the registered repository ID. If you only know the project's absolute working directory, pass it as `cwd` and omit `repo_id`. Ahenk looks up the existing registration and returns its ID. The refresh reads metadata and the available routes follow catalog changes.

When OpenCode's catalog is unverified and the repository allows OpenCode, a scoped capability lookup includes `next_action: "refresh_opencode_catalog"` and the arguments for a refresh. If an explicit refresh fails, the response suggests checking catalog access. Repository lookup and missing-result errors include the server version and binary digest so clients can check which Ahenk instance handled the request.

The anonymous text route requires explicit zero prices for input, output, and cache reads. The catalog can omit cache-write pricing where the model does not offer it. An advertised cache-write price must be zero. OpenCode Free uses catalog evidence and observed provider cooldowns. Its numeric quota stays `UNKNOWN`, and it works without CodexBar. The current native scope is synthetic read-only. Writer, child, and private-source acceptance require separate evidence.

## Quota-aware routing

Use `list_capabilities` with `include_quota: true` to see known, stale, and unknown windows. Routing uses fresh, matched measurements, keeps Antigravity model families separate, and uses the weekly window for Codex controller capacity. OpenCode Free has no numeric balance. An unscoped `provider.free-limit` response starts a cooldown for the affected model on that route. Other models remain eligible unless the provider explicitly reports a shared scope. Persisted cooldowns honor valid provider retry hints. Newer verified success on the same route supersedes an older gate across restarts. M1 receivers are limited to exact OpenCode routes with local smoke and recovery evidence.

A standalone synthetic read-only `delegate_task` can set `opencode_recheck:true` with `preferred_provider:"opencode"` and an exact native Free `preferred_model`. It runs a fixed marker prompt at most once for a suspicious unscoped native 429. Active explicit scopes remain gated. `list_capabilities` reports effective `retry_at` separately from any provider-reported absolute `reset_at` and leaves live marker probes to explicit recheck tasks.

For a qualified synthetic role, set `task_class` to `architecture`, `planning`, `reasoning`, or `research`. A standalone synthetic read-only task with `role_calibration:true` and an exact preferred route can run the built-in four-role fixture under ordinary quota and cost policy. Durable passing evidence remains bound to that route.

`ahenk import-opencode-cooldown --config FILE --from-state DIR` reads prior cooldown evidence from an idle state directory without modifying its database or WAL. SQLite may use its shared-memory sidecar. Repeat `--from-state` to inspect multiple sources.

### Repository routing presets and one-job overrides

Run these commands locally with the same config and repository ID used by both MCP clients.

```sh
config="/absolute/path/to/ahenk.json"
ahenk routing get --config "$config" --repo demo
ahenk routing set --config "$config" --repo demo quality
```

Choose `quality` to favor verified role evidence and quality tier, `price` to prefer verified free or included execution, or `price_performance` to weigh quality, evidence, cost, reliability, latency and headroom together. The new preset applies to later submissions from open sessions. In order of precedence, Ahenk uses the explicit request profile, the batch profile, the operator preset, the repository's `default_routing_profile`, and the legacy routing policy. Repository scope, provider eligibility, quota, and cost policy still apply.

After setting `quality`, submit a synthetic one-job override through Ahenk's `delegate_task`.

```json
{
  "repo_id": "demo",
  "request_id": "demo-override",
  "target": {"provider": "auto"},
  "objective": "Inspect fixture.txt",
  "acceptance": [{"id": "inspect", "description": "Summarize the fixture"}],
  "allowed_paths": ["fixture.txt"],
  "mode": "read_only",
  "data_class": "synthetic",
  "routing_profile": "price",
  "execution_mode": "wait"
}
```

Price requires verified free or subscription-included cost evidence for an eligible route. Without that evidence, the fixture job reports `BLOCKED`, reason `PRICE_EVIDENCE_REQUIRED`, and zero attempts. The next job inherits `quality` if you omit `routing_profile`. Give that job a fresh request ID such as `demo-auto`. When retrying the same submission, reuse its original request ID and job input to recover the original job, including after reconnecting.

For independent background jobs, set `execution_mode` to `async` and pass the returned IDs to `wait_jobs`. Use `delegate_batch` for dependencies and verified handoffs. A batch can set a profile for its items, and an item can override that profile. Use `get_job_result` to inspect the outcome and `get_routing_audit` to read the effective profile and source, first decision, and execution attempts for the job.

```sh
ahenk routing get --config "$config" --repo demo
ahenk routing reset --config "$config" --repo demo
```

Reset removes the operator preset and returns the repository to its configured or legacy default. To change the same preference in a browser, run `ahenk routing web --config "$config" --repo demo` in an interactive terminal, then open the local address and enter the displayed one-time code.

In Codex, add this example to the project's `AGENTS.md`.

> For approved, scoped delegation, call Ahenk's MCP `delegate_task` with the registered repo ID, allowed paths, and a stable request ID. Use automatic routing and leave `routing_profile` unset unless the operator requests a one-job override. Check the result and routing audit before using the output.

In Claude Code, add this example to the project's `CLAUDE.md`.

> Use the project Ahenk MCP server for approved, scoped delegation. Submit via `delegate_task` with the registered repo ID and a stable request ID. For background calls, pass the job IDs to Ahenk's `wait_jobs`. Leave `routing_profile` unset to inherit the repository preset, and verify any returned artifact before using it.

### Model audits and continuation

Use `ahenk audit-models --config FILE` to discover installed and published candidates. Add `--live` to run bounded synthetic checks. AGY protects a 15% reserve in each shared quota window. OpenCode requires a verified anonymous free route. Set `model_audit_file` to the absolute path of a private, user-owned audit file to load recent passing evidence for synthetic read-only routing. Use a regular file with mode `0600` or `0400` and a single link. To write a new inventory, redirect the audit output under `umask 077`. The same file rules apply to `audit-models --previous`. See the [dated model matrix](docs/evidence/model-compatibility-2026-11-10.md).

A synthetic read-only task can include one `follow_up` prompt to reuse its own native AGY or OpenCode session. Ahenk keeps the original snapshot and deadline and records both terminal turns. A synthetic `trusted-local` task can include a `checkpoint_objective` when the repository explicitly allows both coding providers. Ahenk persists the scoped partial diff, pauses the job, and uses a different provider family on `resume_job`. It verifies the source, artifact hash, and preimages before the second provider starts. The optional `native_child` profiles remain experimental. See the [M2B milestone](docs/milestones/m2b-agent-orchestration.md).

## Workspace snapshots, artifacts, and handoffs

Ahenk defaults to a `head_only` snapshot. `include_working_changes` captures scoped staged and unstaged content. Select untracked files explicitly via `untracked_paths`. Ahenk verifies patches in a separate temporary tree and returns a diff for review, leaving the source worktree and Git index intact. The verification tree provides file separation and is not an operating-system sandbox.

A batch can order jobs with `depends_on` and pass a verified predecessor's `diff` or `summary` via `handoff_from`. Transfers are limited to direct dependencies in the same synthetic batch and snapshot, with a combined 64 KiB budget. The scheduler checks the receiver's scope and the content hash before dispatch. The route view exposes the handoff manifest. The `review` profile requires one verified `diff` handoff in a `distinct_provider` batch and binds its structured verdict to the artifact hash. Use `analysis` for standalone reading without a diff. Tasks requiring deterministic checks that Ahenk cannot run remain blocked.

For a high-level synthetic objective, add `"decompose": true` to `delegate_task`. Ahenk selects a planning-qualified model, validates a graph of one to eight steps, and routes the steps through the same scheduler. The planner cannot change approved paths, provider eligibility, checks, or execution permissions. For patch jobs, a single implementation step keeps the original acceptance criteria. Critical changes and repositories that require review must include a separate reviewer that receives the verified diff. Inspect the parent’s route for the plan hash and retrieve diffs, checks and verdicts from its child jobs.

One stdio process owns each state directory. Additional clients connect to that owner over a local Unix socket when the executable hash, loaded configuration and model audit match. An incompatible connection reports `state_busy` with `next_action` set to `reconnect_after_owner_exits`. After staging a new binary, compare its digest from `shasum -a 256` on macOS or `sha256sum` on Linux with `binary_sha256` from the host’s `list_capabilities` call for the registered repo. If the digest differs or `scheduler_status` is `state_busy`, let active work finish, close the pilot MCP connections, then reconnect with the same config and state. Verify the expected digest and `active` status before submitting. After a transport error, reconnect to the same state and inspect the existing job. To verify replay, send the identical input and request ID and check the returned job ID and attempt count. A job-status read alone shows the stored state. Dynamically registered repositories need registration again after owner restart. On shutdown, Ahenk stops workers. A later connection can resume an eligible job against its original snapshot and deadline. A missing worker lease or cleanup marker quarantines the attempt and can block dispatch.

### Trusted-local synthetic Go tasks

A repository can explicitly opt in to native editing with a `trusted_local` policy. Set the task's `execution_profile` to `trusted-local`, `mode` to `patch`, and `data_class` to `synthetic`. Select the approved source, root module and test files in `allowed_paths`. Include an acceptance criterion with a registered `check_id`. For example, add this policy to a disposable repository's configuration.

```json
"trusted_local": {
  "provider": "agy",
  "write_paths": ["calc.go"],
  "go_checks": {"target": "TestCalculation"}
}
```

Historical Intel OpenCode writer acceptance used an audited native GLM route. A new model or binary requires its own writer acceptance. The writer performs native file operations in a private detached worktree. Ahenk executes the named root-package Go test, records its exit status, and checks that the test run left the diff and source unchanged. The provider command tools stay disabled. Go must be available on the server's path. Dependency downloads are disabled for these checks.

Trusted-local execution has the host authority of the local user and provides no OS-level containment. Limit it to disposable synthetic data and trusted test code. The restricted, analysis, review and patch-only routes keep their existing defaults. See the [security policy](SECURITY.md) for the execution boundary.

## Status and limitations

The offline core, a synthetic AGY-to-OpenCode M1 batch, and automatic AGY decomposition and coding have acceptance evidence. Provider-native subagents remain experimental. Signed AGY 1.5.4 did not return a verifiable child identity, and the OpenCode Free child attempt hit an upstream rate limit. The live adapters are opt-in pilots with version, permission, and data restrictions. Direct `implementation` worktree execution is available only for an explicitly preferred offline fixture provider. Native synthetic writers require the separate trusted-local opt-in and registered check evidence. See the [M2A milestone](docs/milestones/m2a-real-coding-agents.md), [goal status](docs/goal-status.md), and [M1 evidence](docs/evidence/m1-build.md). See the [public beta acceptance record](docs/evidence/public-beta-acceptance.md) for the initial Intel beta results. The [goal ledger](docs/goal-status.md) tracks candidate qualification.

`ahenk readiness --config FILE` reads local state without initiating provider calls. It reports `OFFLINE_CORE_READY`, `AGY_LIVE_READY`, `OPENCODE_LIVE_READY`, and `MULTI_PROVIDER_LIVE_READY` separately. Individual live readiness uses a controlled synthetic `read_only` task with a `readiness` acceptance item of the form `Return exactly ahenk-ready-<unique-marker>`. The marker suffix must be 8–64 ASCII letters, digits, underscores, or hyphens. Multi-provider readiness additionally requires a verified diff handoff in a `distinct_provider` batch.

Use `ahenk --help` for the command list or `ahenk serve --help` for server options. For diagnostics, start with `ahenk --version` and `ahenk readiness --config FILE`. From the MCP host, `list_capabilities` reports `binary_sha256`, `scheduler_status`, and eligible routes for the specified repository. For a submitted job, `get_routing_audit` reports the initial route and actual attempts. Use the provider probes in [Configuration and security](#configuration-and-security) to check a configured worker.

## Development and testing

```sh
CGO_ENABLED=0 go test -mod=readonly -count=1 ./...
CGO_ENABLED=1 go test -mod=readonly -race -count=1 ./...
CGO_ENABLED=0 go vet -mod=readonly ./...
go mod verify
```

CI runs module verification, the offline Go suite, `go vet`, race detection, and an extracted-package check on four GitHub-hosted runners. The race detector requires a C toolchain, such as Xcode Command Line Tools on macOS. [CI workflow](.github/workflows/ci.yml)

| CI job | Runner |
| --- | --- |
| `macOS x64` | `macos-15-intel` |
| `macOS arm64` | `macos-15` |
| `Ubuntu x64` | `ubuntu-24.04` |
| `Ubuntu arm64` | `ubuntu-24.04-arm` |

The Intel job also builds twice, compares archive hashes and extracted trees, and runs `TestIntelPackageMCPContract` against an extracted binary. The release workflow builds and tests on the same native platforms and checks each packaged executable against the exact tag version. These jobs cover the offline core and packaging. The local Swift and XCTest runner verifies approved code on macOS or in a disposable iOS Simulator under an enforced network policy. Live provider and host pilots have their own qualification records. [Release workflow](.github/workflows/release.yml) · [Swift and XCTest runner](docs/local-swift.md) · [Goal ledger](docs/goal-status.md)

For local builds, run `make dist` for Intel macOS or `make dist DIST_ARCH=arm64` for Apple Silicon. Use `make dist DIST_OS=linux` for Linux amd64 and `make dist DIST_OS=linux DIST_ARCH=arm64` for Linux arm64. [Contribution and tagging guidance](CONTRIBUTING.md)

## Support and contributing

For setup or behavior questions, check [Status and limitations](#status-and-limitations) and [Configuration and security](#configuration-and-security). Report reproducible bugs through [GitHub Issues](https://github.com/faoztas/ahenk-mcp/issues/new/choose) with a synthetic example and redacted diagnostics. Use the private reporting process for vulnerabilities. [Security policy](SECURITY.md)

Read the [contribution guide](CONTRIBUTING.md) before opening a pull request. The [code of conduct](CODE_OF_CONDUCT.md) applies to participation in the project. The [changelog](CHANGELOG.md) lists release changes.

## License and attribution

Copyright 2026 Furkan Anıl Öztaş.

Ahenk MCP is distributed under the [Apache License, Version 2.0](LICENSE) (`Apache-2.0`). Dependencies retain their upstream terms. See [third-party licensing](docs/third-party-licenses.md) for the inventory and binary redistribution requirements. Ahenk MCP is an independent project.
