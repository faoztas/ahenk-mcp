# Installation and MCP clients

Use the [platform matrix](../README.md#requirements-and-installation) to select an archive. Once connected, see the [operator guide](operator-guide.md) for repository and provider policy, routing, and troubleshooting.

## Install the prebuilt binary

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

## Try the offline fixture

The fixture exercises the scheduler and a synthetic patch without signing in to a provider. This command creates a disposable Git repository, a private state directory, and a ready-to-use configuration. [Fixture configuration reference](../examples/ahenk.fixture.json)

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

## Build from source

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

- **Codex CLI and ChatGPT desktop.** Use `~/.codex/config.toml` for a shared installation or a trusted project's `.codex/config.toml` for project-specific settings. Reconnect after changing the configuration. The example uses Codex's `writes` approval mode. Ahenk advertises read-only MCP annotations for discovery and result queries. [Codex example](../examples/codex-ahenk.toml) · [Codex MCP configuration](https://learn.chatgpt.com/docs/extend/mcp?surface=app#configure-with-configtoml)
- **Claude Code.** Save the example as `.mcp.json` at the project root, or merge `mcpServers.ahenk` into the existing file. Start Claude Code interactively, review the command and config path, then approve the project server when prompted. Keep the edited copy with local paths private. [Claude Code example](../examples/claude-ahenk.mcp.json) · [Claude Code project servers](https://code.claude.com/docs/en/mcp#project-scope)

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

## MCP tools

Ahenk registers 13 MCP tools.

| Operator action | Tools |
| --- | --- |
| Submit work | `delegate_task`, its alias `spawn_subagent`, and `delegate_batch` |
| Monitor and control jobs | `wait_jobs`, `get_job_status`, `list_jobs`, `cancel_job`, `resume_job` |
| Inspect the outcome and actual attempts | `get_job_result`, `get_routing_audit` |
| Inspect availability | `list_capabilities`, `get_provider_quotas`, `get_active_circuit_breakers` |
