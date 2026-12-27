# Building and Distributing Engine-Backed Channel Plugins

This guide documents the recommended architecture, packaging, release, and cross-platform supervision conventions for external **Channel plugins** that pair a Morning Admin Plugin with a standalone local **Engine** executable (for example, `vibeidle/morning-plugin-telegram`).

> For the Channel wire protocol, see [Channel Developer Guide](../channel/README.md).
> For `plugin.json` fields and `morning.exec` managed services, see [Authoring Plugins](authoring.md).
> For Release Manifest v1 and `morning plugin pack`, see [Publishing Plugins](publishing.md).

## 1. Repository Naming & Architecture Split

Use the repository naming convention **`morning-plugin-<platform>`** (with the standalone executable named **`<platform>-engine`**) rather than `morning-channel-<platform>`. Keeping "Channel" as Morning's internal protocol concept and exposing "Plugin + Engine" externally avoids ambiguity for users and operators.

Keep both deliverables in one repository with a strict responsibility boundary:

```text
morning-plugin-<platform>/
├── cmd/<platform>-engine/        # Standalone binary (daemon + ctl CLI + embedded ui:// view)
├── internal/                     # Engine runtime, local store, media cache, self-updater
├── web/<platform>-view/          # Optional custom Channel View bundled into the engine binary
├── plugins/morning/              # Morning Admin Plugin (plugin.json, functions/, view/, README.md)
├── scripts/
│   ├── install.sh                # macOS / Linux engine installer
│   ├── install.ps1               # Windows engine installer
│   ├── update-manifest.py        # Deterministic plugin packer + manifests branch updater
│   └── build-local.sh            # Local developer build helper
└── .github/workflows/
    ├── release-engine.yml        # Triggered by engine/v* tags
    └── release-plugin.yml        # Triggered by plugin/v* tags
```

| Layer | Owns | Does Not Own |
| --- | --- | --- |
| **Engine (`<platform>-engine`)** | Upstream protocol connection(s), local SQLite/media storage, `pkg/channel` yamux tunnel & tools, optional embedded `ui://` Channel View, local control IPC server, `ctl` CLI (including `ctl update check\|apply`) | Morning host lifecycle supervision or plugin manifest packaging |
| **Admin Plugin (`plugins/morning/`)** | Installing and updating `<platform>-engine`, supervising the singleton daemon via `morning.exec.{startService,stopService,listServices}`, account onboarding/management UI, global proxy/storage/doctor screens | Protocol sync loops, direct SQLite writes, or secret persistence |

### Independent Versioning & Compatibility Floors

Decouple Engine and Plugin release cadences starting from **`v0.0.1`**:

- **Engine tags**: `engine/v<SemVer>` (for example `engine/v0.0.1`, `engine/v0.1.0-beta.1`).
- **Plugin tags**: `plugin/v<SemVer>` (for example `plugin/v0.0.1`).
- **Compatibility floors**:
  - The Admin Plugin declares `engines.morning` in `plugins/morning/plugin.json` and passes the same `--min-morning` constraint when publishing `plugin/manifest.json` (use `>=0.0.3` whenever the plugin depends on `morning.exec.startService`).
  - The Admin Plugin defines a `MIN_ENGINE_VERSION` constant and prompts the operator to update the engine when the installed binary is older.
- **Public Go dependency hygiene**: `go.mod` must require a published `github.com/vibeidle/morning` version (never commit a local `replace github.com/vibeidle/morning => ../morning`). Use an ignored local `go.work` file during concurrent host+engine development, and verify `GOWORK=off go vet ./...` and `GOWORK=off go test -race -count=1 ./...` in CI.

## 2. Two-Track GitHub Releases & Orphan `manifests` Branch

For open-source repositories, use GitHub Releases for immutable binary/plugin archives and an **orphan `manifests` branch** served over `raw.githubusercontent.com` for version indexes. This avoids GitHub REST API's 60 req/hr unauthenticated rate limit without requiring an external CDN or GitHub Pages.

```text
Branch `manifests` (orphan, separate from `main` source history):
├── engine/manifest.json          # Custom engine asset index (consumed by install scripts & ctl update)
└── plugin/manifest.json          # Standard Morning Release Manifest v1 (consumed by morning plugin install/update)
```

### Release Tag Rules

1. **Engine workflow (`engine/v*`)**:
   - Verifies embedded Channel View tests/lint/build and Go `vet`/`-race` tests.
   - Cross-compiles pure-Go (`CGO_ENABLED=0`) archives for supported targets (start with verified targets such as `darwin/arm64` `.tar.gz` and `windows/amd64` `.zip`; expand only after testing each platform).
   - Creates a GitHub Release with `--latest` for stable versions (`--prerelease --latest=false` for prereleases), attaching platform archives and `checksums.txt`.
   - Updates `manifests:engine/manifest.json`.
   - URL-encode slashes in tag download URLs (`engine%2Fv0.0.1`).
2. **Plugin workflow (`plugin/v*`)**:
   - Runs plugin backend/UI tests (`node --test`).
   - Deterministically packs `plugins/morning/` into a flat `.tar.gz` (excluding `*.test.*` and dotfiles, zeroing both tar entry `mtime`/`uid`/`gid` and gzip header `mtime=0`) and computes its W3C SRI `sha256-...` digest.
   - Creates a GitHub Release with **`--latest=false`** so plugin releases never steal the repository's GitHub `Latest` release badge from the engine.
   - Updates `manifests:plugin/manifest.json` using Morning's [Release Manifest v1](publishing.md#1-universal-https-release-manifest-v1) format.

### Engine Manifest Schema (`manifests:engine/manifest.json`)

Unlike `plugin/manifest.json`, the engine index is owned by the plugin/engine pair and uses a compact platform-keyed schema:

```json
{
  "schemaVersion": 1,
  "channels": {
    "latest": "0.0.1"
  },
  "versions": {
    "0.0.1": {
      "publishedAt": "2026-12-27T12:00:00Z",
      "changelog": "<platform>-engine v0.0.1",
      "assets": {
        "darwin/arm64": {
          "url": "https://github.com/<owner>/morning-plugin-<platform>/releases/download/engine%2Fv0.0.1/<platform>-engine_0.0.1_darwin_arm64.tar.gz",
          "sha256": "<64-char lowercase hex>",
          "size": 12345678
        },
        "windows/amd64": {
          "url": "https://github.com/<owner>/morning-plugin-<platform>/releases/download/engine%2Fv0.0.1/<platform>-engine_0.0.1_windows_amd64.zip",
          "sha256": "<64-char lowercase hex>",
          "size": 12345678
        }
      }
    }
  }
}
```

### CI Concurrency & Re-Run Safety

- **Concurrent `manifests` pushes**: Engine and plugin workflows can be tagged at the same time. Always update the `manifests` branch inside a bounded retry loop (fetch `origin/manifests` → reset temporary worktree → replay `update-manifest.py` → commit → push; retry up to 4 times on push conflict).
- **Idempotent re-runs**: When re-running a release job for an existing tag, use `gh release upload <tag> ... --clobber` (instead of failing on `gh release create`) and pass `--allow-overwrite` to `update-manifest.py` so the manifest digests stay strictly matched to the uploaded archives. When overwriting a version older than the current `channels.latest`, guard against moving `channels.latest` backward.

## 3. Engine Installation, Cross-Platform Launch & Self-Update

### Binary Lookup Order

Install engines into Morning's bin directory by default and resolve them in deterministic order:

- **macOS / Linux**:
  1. `$MORNING_HOME/bin/<platform>-engine`
  2. `$HOME/.morning/bin/<platform>-engine`
  3. `<platform>-engine` on `PATH`
- **Windows**:
  1. `%USERPROFILE%\.morning\bin\<platform>-engine.exe` (via `morning.context.homeDir`)
  2. `<platform>-engine.exe` on `PATH`

### Cross-Platform Plugin Execution (`functions/common.js`)

- Detect Windows with **`globalThis.morning?.context?.os === "windows"`** and read the user home directory from `globalThis.morning?.context?.homeDir`.
- **Never invoke `/bin/sh` or `/bin/bash` on Windows**:
  - For `ctl` commands on Windows, iterate over candidate executable paths (`<homeDir>\.morning\bin\<platform>-engine.exe`, `<platform>-engine.exe`), invoking `morning.exec.start({ argv: [candidate, "ctl", ...args] })` directly until `status !== "failed_to_start"`.
  - For `morning.exec.startService`, pass `[resolvedExePath, "daemon"]` directly so Morning supervises the engine process directly without an intermediate shell window.
- **Installers (`scripts/install.sh` & `scripts/install.ps1`)**:
  - Support `--check` / `--json` / `--channel` / `--version` / `--manifest-url` / `--install-dir` (PowerShell equivalents `-Check`, `-Json`, `-Channel`, `-Version`, `-ManifestUrl`, `-InstallDir`).
  - On macOS, avoid a hard dependency on `python3` (which triggers an Xcode CLT prompt on clean machines): prefer `jq`, fall back to macOS's built-in JXA (`osascript -l JavaScript`), and then `python3`. Honor macOS `scutil --proxy` when no proxy environment variables are set.
  - On Windows, launch PowerShell with `-NoProfile -NonInteractive -ExecutionPolicy Bypass`, force UTF-8 console output encoding, verify SHA-256 via `Get-FileHash`, and swap running executables via a `.old` rename before moving the staged binary into place.

### Built-In Self-Update (`ctl update check|apply --json`)

- Fetch `manifests:engine/manifest.json` using the configured HTTP proxy (defaulting to system proxy).
- Enforce HTTPS download URLs (allowing loopback HTTP only for offline tests), reject URLs with userinfo, cap manifest (`1 MiB`) and archive/binary (`128 MiB`) sizes, skip symlinks during archive extraction, verify SHA-256 before writing, and atomically replace the resolved `os.Executable()` target (using `.old` rename fallback on Windows).
- In the Admin Plugin's `engine-update` handler, when `action === "apply"` returns `updated: true` and the managed daemon service is active (`desiredState === "running"` or active phase), automatically stop and restart the managed service so the new binary takes effect immediately.

## 4. Daemon Supervision, Locking, IPC & Local Storage

### Data Directory & Permissions

Resolve the engine data directory in this precedence order:

1. `--data-dir` flag
2. `<PLATFORM>_DATA_DIR`
3. `MORNING_PLUGIN_DATA_DIR` (automatically injected by Morning for managed services and plugin `exec`)
4. `$MORNING_HOME/data/plugins/<plugin>` (resolving `HOME`, `USERPROFILE`, and `os.UserHomeDir()` when `MORNING_HOME` is unset)

Admin Plugin `functions/*.js` should **not** pass `--data-dir`; rely on Morning's injected `MORNING_PLUGIN_DATA_DIR`. Create data directories with `0700` and sensitive files (credentials, sessions, locks, SQLite databases, control sockets) with `0600`.

### Single-Writer Locking, Control IPC & Shutdown

- **Exclusive daemon lock**: Use `syscall.Flock` on Unix and `golang.org/x/sys/windows.LockFileEx` (`LOCKFILE_EXCLUSIVE_LOCK|LOCKFILE_FAIL_IMMEDIATELY`) on Windows. Never fall back to offline writes when `daemon.lock` is held and control IPC is unreachable (`service_unreachable`).
- **Control IPC**:
  - Unix (`!windows`): Unix domain socket `<dataDir>/control.sock` (`0600`), validating path length against the platform `sun_path` limit before listening.
  - Windows (`windows`): Per-user Named Pipe (`\\.\pipe\morning-<platform>-ipc-<sha256(userSID + "\x00" + lower(clean(dataDir)))[:16]>`) via `github.com/Microsoft/go-winio` with a current-user SDDL descriptor (avoiding `sun_path` limits and permission pitfalls).
- **Orphan-free supervision**: Follow [Managed Services (§5.4)](authoring.md#54-morningexecstartservicestopservicelistservices-managed-services): when `MORNING_SERVICE_SUPERVISED=1`, watch `stdin` for EOF in addition to `SIGTERM`/`SIGINT`, drain active connections/flows, close SQLite cleanly, and release `daemon.lock` promptly.
- **Local storage accounting**: Track per-account database and media cache usage (`ctl storage stats --json`) and provide explicit cleanup (`ctl storage clean --target ...`). Avoid imposing arbitrary silent local cache eviction limits unless required by the upstream platform.

## 5. Security, Secrets & Network Proxy Conventions

- **Admin Plugin handler contract**:
  - Every `ui.server` handler that invokes `morning.exec.*` must declare `"readOnly": false` in `plugin.json`.
  - Every handler accepting credentials (tokens, passwords, verification codes, proxy secrets) must declare `"redactInput": true` in `plugin.json` and pass `"redactStdin": true` to `morning.exec.start`, delivering secrets strictly over stdin JSON—never in CLI flags, argv, or logs.
- **Build-time embedded app credentials** (when the upstream protocol requires an app ID/hash):
  - Inject credentials only at build time via CI secrets (or a gitignored `.env.local` for local dev) using a per-binary random-mask XOR `-ldflags` generator.
  - Verify zero plaintext leakage in every compiled binary using `strings "$BIN" | grep -Fce "$SECRET"` (avoid `grep -q` under `set -o pipefail`, where SIGPIPE can mask a positive match).
  - Never persist built-in credentials in plaintext into user config files (`accounts.json` / `credentials.json`); fall back to the embedded credentials at runtime so credential rotation works automatically on engine upgrade.
- **System proxy by default**:
  - Default global proxy mode to `"system"`: environment variables (`HTTPS_PROXY`, `HTTP_PROXY`, `ALL_PROXY`, `NO_PROXY`) take precedence, falling back to OS proxy settings (`scutil --proxy` on macOS, WinINet registry `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings` on Windows).
  - Always bypass loopback addresses (`127.0.0.1`, `::1`, `localhost`) and redact usernames/passwords in status summaries and logs.

## 6. Channel Tool Naming & Custom Channel View (`ui://`)

- **Unprefixed Channel tool names**: Declare Channel extension tools with concise domain names (for example `peer.resolve`, `message.react`, `topic.list`) without repeating the platform name (`telegram.peer.resolve`). Morning automatically namespaces Channel tools under `<channelID>.*`.
- **Custom Channel View (`ui://manifest`)**:
  - Render full-width content beneath Morning's single 44px host header bar (do not stack a redundant second header bar).
  - Use only Morning's 33 frozen `--morning-*` design tokens (no `:root` overrides or hardcoded `light-dark()`).
  - Pass raw `media://` references directly to `<mk-avatar>` and `<mk-lightbox>` (pre-resolving to `mygo://localhost/files/...` breaks MorningKit media resolution on Morning Desktop; use `resolveMediaUrl()` only for plain HTML `<img>`/`<video>`/`<audio>` elements).
  - When paginating ascending message lists via `pkg/channel.Page`, pass `before: "END"` on the initial query so the newest page loads first instead of clipping at the oldest 50 messages.
  - Emit `channel.updated` whenever connection state transitions (for example `connected ↔ flood_wait` or `auth_expired`), and clear transient cooldown states automatically when timers expire.
- **Synthetic test fixtures only**: Never commit real account IDs, bot usernames, tokens, phone numbers, or chat content in unit/E2E fixtures.
