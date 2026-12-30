# Publishing and Distributing morning Plugins

morning supports two first-class remote distribution tracks—**zero-config GitHub Releases** for open-source plugins and **Universal HTTP(S) Release Manifest v1** for closed-source, CDN, or intranet distribution—alongside npm and direct archive URLs. Every remote source requires a valid non-empty SemVer `version` in `plugin.json`.

> For manifest fields, permissions, i18n metadata, and local development, see [Authoring Plugins](authoring.md).
> For two-track `v*` + `engine/v*` + `engine-latest` zero-orphan-branch releases, see [Engine-Backed Channel Plugins](channel-engine-guide.md) and the live reference implementation [`vibeidle/morning-plugin-telegram`](https://github.com/vibeidle/morning-plugin-telegram).

## 1. Zero-Config Open-Source Distribution via GitHub Releases

Open-source plugins hosted on GitHub do not need a custom manifest server, CDN, or orphan `manifests` branch. Users install directly with:

```sh
morning plugin install vibeidle/morning-plugin-telegram
# Or paste vibeidle/morning-plugin-telegram or https://github.com/vibeidle/morning-plugin-telegram in Plugins → Discover
```

### Release Discovery, Tracking & Readable Tag Pinning

- **Latest Release probing (0 REST API quota)**: For bare `<owner>/<repo>` (or `#latest`, `github:<owner>/<repo>`, or `https://github.com/<owner>/<repo>`), morning sends a `HEAD` request to `/releases/latest` (following up to 2 same-host repository rename redirects). When the Latest Release tag is a stable SemVer release (`^v?MAJOR.MINOR.PATCH[+build]$`, without a `-prerelease` suffix), morning adopts it directly. If the repository's Latest Release is a prerelease or a non-plugin tag (for example `v1.0.0-rc.1` or `engine/v0.1.0`), morning falls back to `/releases.atom` and then `/releases?per_page=50` to pick the highest stable plugin SemVer release.
- **No silent branch downgrade**: On first install of a bare `<owner>/<repo>`, if the repository genuinely has no plugin releases (`302 → /releases` or `404`), morning falls back to tracking the default branch. Once installed from a Release tag, update checks, `morning plugin update`, version switches, and update dialogs **never** silently downgrade back to a branch on transient `429`/`5xx` errors or deleted releases.
- **Readable SemVer tag pinning**: Pinning to a release tag keeps the human-readable `<owner>/<repo>#v1.2.3` spec (preserving original tag casing such as `#v1.0.0-RC1`) instead of rewriting it to a 40-character commit SHA. Switching back to `latest` restores bare `<owner>/<repo>`.
- **Automatic asset selection & SHA-256 verification**:
  - For single-plugin repositories, morning inspects the release assets and selects the plugin archive (`.tar.gz`, `.tgz`, `.zip`, or `.morning-plugin.json`) while automatically excluding checksum/metadata files (`checksums.txt`, `SHA256SUMS`, `.sig`, `.asc`, `.pem`) and platform-specific binary archives (containing tokens such as `darwin`, `linux`, `windows`, `arm64`, `amd64`, `x86_64`, `aarch64`).
  - Downloads are verified against GitHub's `asset.digest` (`sha256:...`) when present, or against `checksums.txt` / `SHA256SUMS` attached to the same release. Any digest mismatch aborts installation immediately.
  - When unauthenticated GitHub REST API rate limits (`403`/`429`) occur, morning first fetches `checksums.txt` directly (0 API quota), applies the same asset selector, and enforces SHA-256 verification. If `checksums.txt` is absent (`404`), background updates and non-interactive CLI installs fail with a retryable error rather than silently switching to source archives; interactive Web previews may fall back to the tag source archive with an explicit `source_archive_fallback` warning banner and require matching `approvedDigest` on install.
  - If a release has no prebuilt plugin archive, morning downloads the tag source archive from `codeload` and applies unified directory auto-discovery.

### Example GitHub Actions Workflow (`v*` Tags)

```yaml
name: Release Plugin
on:
  push:
    tags:
      - "v*"

permissions:
  contents: write

jobs:
  release:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Pack plugin archive
        env:
          TAG: ${{ github.ref_name }}
        run: |
          mkdir -p dist
          # Deterministic flat .tar.gz from plugin/ (or use `morning plugin pack` / a Python tarfile packer
          # as in vibeidle/morning-plugin-telegram/scripts/update-manifest.py to exclude *.test.* files).
          tar --sort=name --mtime='UTC 1970-01-01' --owner=0 --group=0 --numeric-owner \
            --exclude='*.test.*' --exclude='.DS_Store' --exclude='node_modules' \
            -C ./plugin -cf - . | gzip -n > "./dist/my-plugin-${TAG}.tar.gz"
          (cd dist && sha256sum "my-plugin-${TAG}.tar.gz" > checksums.txt)
      - name: Create GitHub Release
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          TAG: ${{ github.ref_name }}
        run: |
          FLAGS=(--title "$TAG" --generate-notes)
          if [[ "$TAG" == *-* ]]; then
            FLAGS+=(--prerelease --latest=false)
          else
            FLAGS+=(--latest)
          fi
          gh release create "$TAG" dist/* "${FLAGS[@]}"
```

> Add a repository `.github/release.yml` so GitHub Releases categorize `--generate-notes` cleanly without maintaining a duplicate root `CHANGELOG.md`; keep only the bundled `plugin/CHANGELOG.md` for morning's plugin detail view.

### Unified Directory Auto-Discovery & Multi-Plugin Collection Repositories

When resolving a bare GitHub repository source archive without an explicit `<subdir>`, morning discovers `plugin.json` in priority order:

1. Repository root: `<top>/plugin.json` (single plugin)
2. Standard subdirectory: `<top>/plugin/plugin.json` (single plugin)
3. Collection directories (only when rules 1–2 do not match):
   - `<top>/plugins/<dir>/plugin.json` and `<top>/packages/<dir>/plugin.json`
   - Direct top-level subdirectories `<top>/<dir>/plugin.json` (excluding `.git`, `node_modules`, `dist`, `build`, `vendor`, `docs`, `scripts`, `testdata`, `examples`, `src`)

- **Auto-discovered subdir is never persisted into `source_spec`**: `owner/repo` remains clean so single-plugin repositories can reorganize into `plugin/` or evolve into a multi-plugin collection without breaking updates.
- **Multi-plugin collection repositories (≥ 2 matches)**:
  - The embedded Web Console calls `POST /api/v1/plugins/resolve-source`, renders each discovered plugin card (icon, localized title/description, version, subdir, risk level, and installed/conflict status), disables malformed (`invalidError`) or duplicate-name (`duplicateName`) items, and routes each chosen plugin to its own security Review page (`owner/repo/<subdir>`).
  - `morning plugin install owner/repo` prints each discovered plugin with copy-ready `morning plugin install owner/repo/<subdir>` commands.
  - Explicit collection subdirectories (`owner/repo/plugins/weather`) may version independently of the repository tag (for example plugin `0.3.1` under repo tag `v2.0.0`). When the repository cuts a new tag without changing a plugin's bundle digest, morning silently advances its recorded revision without prompting a false update.
- **Localized READMEs**: Ship `README.md` (English default) alongside optional root `README.<locale>.md` files (for example `README.zh-CN.md`, `README.ja.md`, up to 8 files with valid ISO-639-1 language codes). Keep `CHANGELOG.md` in English.

## 2. Universal HTTP(S) Release Manifest v1

A Release Manifest v1 JSON document lets a single static HTTPS URL publish multiple versions and release channels (such as `latest` and `beta`) with integrity verification and lightweight conditional update checks.

### Schema

| Field | Required | Type / Constraints | Notes |
| --- | --- | --- | --- |
| `schemaVersion` | Yes | `1` | Must equal `1`. |
| `name` | Yes | Valid package name | Must match `plugin.json`'s `name` inside every referenced archive. |
| `channels` | No | `Record<string, string>` | Maps channel names (`^[a-z0-9][a-z0-9._-]{0,63}$`) to versions in `versions[]`. **Channel names must not be valid SemVer** (e.g. `"latest"`, `"beta"`, `"lts"` are valid; `"1.0.0"` is rejected). When `"latest"` is omitted, default resolution selects `versions[0]`. |
| `versions` | Yes | Array (`1..100` items; **20 recommended**) | Ordered newest-first. Duplicate `version` values are rejected. |
| `versions[].version` | Yes | SemVer string | Must match `plugin.json`'s `version` inside the unpacked archive. |
| `versions[].publishedAt` | No | RFC 3339 timestamp | Displayed in version pickers and previews. |
| `versions[].engines` | No | `{ "morning": ">=MAJOR.MINOR.PATCH" }` | Minimum morning host version. |
| `versions[].changelog` | No | String | Release summary shown during previews and version switches. |
| `versions[].archive.url` | Yes | `http(s)://` URL or relative path | Relative paths resolve against the manifest URL. No userinfo allowed. |
| `versions[].archive.integrity` | Yes | W3C SRI string | Standard `sha256-...`, `sha384-...`, or `sha512-...` (base64 digest). Verified before unpacking. |

Unknown fields in the manifest or version objects are ignored for forward compatibility.

### Complete Release Manifest v1 Example

```json
{
  "schemaVersion": 1,
  "name": "sample-connector",
  "channels": {
    "latest": "0.2.0",
    "beta": "0.3.0-beta.1"
  },
  "versions": [
    {
      "version": "0.3.0-beta.1",
      "publishedAt": "2026-12-24T10:00:00Z",
      "engines": { "morning": ">=0.0.1" },
      "changelog": "Preview support for background diagnostics.",
      "archive": {
        "url": "./releases/sample-connector-0.3.0-beta.1.tar.gz",
        "integrity": "sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU="
      }
    },
    {
      "version": "0.2.0",
      "publishedAt": "2026-12-20T08:30:00Z",
      "engines": { "morning": ">=0.0.1" },
      "changelog": "Migrate to morning v0.2 ui.server handlers.",
      "archive": {
        "url": "https://cdn.example.com/morning-plugins/sample-connector/releases/sample-connector-0.2.0.tar.gz",
        "integrity": "sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU="
      }
    }
  ]
}
```

### Transport, Caching (`ETag` / `304`), and Limits

- **Conditional update checks**: morning caches `ETag` and `Last-Modified` per tracked source in memory and sends `If-None-Match` / `If-Modified-Since` on update checks. An HTTP `304 Not Modified` response reuses the previous check result without downloading any archive.
- **Metadata short-circuiting**: Even on `200 OK`, if the selected channel resolves to the already-installed version and matching integrity hash, morning reports `current` without fetching the archive.
- **Private networks & proxies**: Source downloads use Go's standard `http.Transport` with `http.ProxyFromEnvironment` (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`), permitting intranet/LAN hosts and corporate proxies. URLs with userinfo are rejected; redirects follow at most `5` hops and strip `Authorization`, `Proxy-Authorization`, and `Cookie` across origins.
- **Archive & unpack limits**:
  - Release Manifest JSON: ≤ `1 MiB`
  - Downloaded archive: ≤ `64 MiB`
  - Expanded archive bytes: ≤ `128 MiB`
  - Validated bundle size: ≤ `32 MiB`
  - Maximum archive file count: `2048` files
  - Layout: both flat archives (`plugin.json` at root) and single top-level wrapper directories (`my-plugin-1.0.0/plugin.json`) are supported.

## 3. Source Spec Syntax (`source_spec`)

morning stores the canonical `source_spec` as the single source of truth for update tracking and version pinning:

| Distribution Kind | `source_spec` Format | Tracking Behavior |
| --- | --- | --- |
| **GitHub Release (default)** | `owner/repo[/subdir]` (canonical)<br>`github:owner/repo[/subdir]`<br>`https://github.com/owner/repo` | Prefers GitHub Latest Release (`v*` SemVer tag); falls back to `default_branch` on first install only when no plugin Release exists. Installed Release plugins never silently downgrade to a branch. Stored canonically as bare `owner/repo[/subdir]`. |
| **GitHub Release (strict latest)** | `owner/repo[/subdir]#latest`<br>`github:owner/repo[/subdir]#latest` | Strictly tracks GitHub Latest Release; returns `NotFound` if no plugin Release exists. |
| **GitHub Release (pinned tag)** | `owner/repo[/subdir]#v1.2.3`<br>`owner/repo[/subdir]#1.2.3` | Pinned to the exact SemVer Release tag (preserving original tag casing in `source_spec`; update checks report `"pinned"`). Compatible with `github:` prefix. |
| **GitHub Commit / Branch** | `owner/repo[/subdir]#<40-char SHA>`<br>`owner/repo[/subdir]#<branch>`<br>`https://github.com/owner/repo/tree/<ref>[/<subdir>]` | `#<40-char SHA>` is pinned; `#<branch>` tracks branch HEAD via `/commits`. Note: GitHub `/releases/download/...` asset URLs are handled as universal HTTP(S) sources. |
| **HTTP(S) Release Manifest (latest)** | `https://cdn.example.com/plugins/demo/manifest.json` | Tracks `"latest"` channel (or `versions[0]`). |
| **HTTP(S) Release Manifest (channel)** | `https://cdn.example.com/plugins/demo/manifest.json#beta` | Tracks the named non-SemVer channel. |
| **HTTP(S) Release Manifest (pinned)** | `https://cdn.example.com/plugins/demo/manifest.json#1.2.0` | Pinned to exact SemVer; update checks report `"pinned"`. |
| **Zero-config Direct Archive** | `https://example.com/releases/demo-1.2.0.tar.gz`<br>`https://example.com/releases/demo-1.2.0.zip`<br>`https://example.com/releases/demo.morning-plugin.json` | Detected automatically by magic bytes/content (`.tar.gz`, `.zip`, or exported `.morning-plugin.json` bundle). Does not accept `#channel`/`#version` fragments or multi-version switching. |
| **npm Registry** | `npm:<pkg>` / `npm:<pkg>@<tag>` / `npm:<pkg>@<exact-version>` | Explicit `npm:` prefix is required (`npm://...` and bare `@scope/pkg` are rejected). `@<exact-version>` is pinned; `@<dist-tag>` (default `latest`) tracks that tag. SemVer ranges (`^1.0.0`, `~1.0.0`) are rejected. |

> **CLI local path precedence**: When running `morning plugin install|validate|inspect <arg>`, if `<arg>` exists on disk (`os.Stat`), the CLI always treats it as a local directory before interpreting bare `owner/repo` as a remote GitHub source.

## 4. CLI Packaging and Version Management

### Pack a Release Archive (`morning plugin pack`)

`morning plugin pack` validates the plugin offline (requiring a valid SemVer `version`), creates a deterministic `.tar.gz` (default) or `.zip` archive, computes its W3C `sha256-...` SRI digest, and prints a ready-to-paste Release Manifest v1 `manifestEntry`:

```sh
# Pack into a flat .tar.gz with SRI and a Release Manifest v1 snippet
morning plugin pack ./plugins/sample-connector \
  --format tar.gz \
  --out ./dist \
  --url https://cdn.example.com/morning-plugins/sample-connector/releases/ \
  --changelog "Migrate to morning v0.2 ui.server handlers."

# Pack as .zip
morning plugin pack ./plugins/sample-connector --format zip --out ./dist
```

Running `morning plugin pack` repeatedly into the plugin directory excludes generated archives automatically so consecutive builds stay deterministic.

### List Versions and Switch Channels (`versions` / `switch`)

```sh
# Inspect available versions, channels, and pinned state
morning plugin versions sample-connector

# Dry-run a version switch or rollback to inspect permission/automation/config impact
morning plugin switch sample-connector 0.1.0 --dry-run

# Switch to a channel or pinned version (pass --approve-digest if new capabilities require approval)
morning plugin switch sample-connector beta
morning plugin switch sample-connector 0.2.0 --approve-digest <digest>

# Check and apply updates
morning plugin check-updates
morning plugin update sample-connector
```

When switching back to an older version with `additionalProperties: false` in `configSchema`, `switch --dry-run` reports `removedAutomations`, `removedBots`, and `unknownConfigKeys`; morning retains hidden user configuration and `writeOnly` secrets safely in storage so upgrading back restores them without re-entry.

### Example Self-Hosted Release Workflow (Cloudflare R2 / Static Storage)

1. Bump `version` in `plugins/sample-connector/plugin.json` and validate offline:
   ```sh
   morning plugin validate --offline ./plugins/sample-connector
   ```
2. Build the immutable versioned archive and generate its `manifestEntry`:
   ```sh
   morning plugin pack ./plugins/sample-connector \
     --out ./dist \
     --url https://cdn.example.com/morning-plugins/sample-connector/releases/ \
     --changelog "Release v0.2.0" > ./dist/pack.json
   ```
3. Upload `./dist/sample-connector-0.2.0.tar.gz` to object storage under an immutable path (`releases/sample-connector-0.2.0.tar.gz`, long `Cache-Control: public, max-age=31536000, immutable`).
4. Prepend `manifestEntry` from `./dist/pack.json` to `versions` in `manifest.json` (keeping the latest ~20 releases, hard max 100) and update `channels.latest` (or `channels.beta`).
5. Upload `manifest.json` with a short cache TTL (`Cache-Control: public, max-age=60`) and `ETag` enabled so morning's hourly update checks short-circuit with HTTP `304 Not Modified`.
6. Users install with:
   ```sh
   morning plugin install https://cdn.example.com/morning-plugins/sample-connector/manifest.json
   # Or follow beta / pin an exact version:
   morning plugin install https://cdn.example.com/morning-plugins/sample-connector/manifest.json#beta
   morning plugin install https://cdn.example.com/morning-plugins/sample-connector/manifest.json#0.2.0
   ```

## 5. Discovery Catalog (`MORNING_PLUGIN_CATALOG`)

morning's **Plugins → Discover** tab (`GET /api/v1/plugins/catalog`) reads a lightweight JSON catalog configured via `MORNING_PLUGIN_CATALOG` (or config file):

- Default (unset): fetches the official community catalog (`https://mornin.cc/plugins/catalog.json`, falling back to `https://raw.githubusercontent.com/vibeidle/morning-plugins/dist/catalog.json`) with process-local in-memory caching (5-minute TTL, `If-None-Match` / `If-Modified-Since` HTTP `304 Not Modified` revalidation, and concurrent request deduplication)
- Custom remote URL: any `http://` or `https://` URL (max `4 MiB`, 15s timeout, no userinfo); never falls back to the official default URLs on error
- Local file: an absolute file path or `file:///abs/path/catalog.json`
- Disabled (offline / air-gapped): `"off"`, `"false"`, `"0"`, `"none"`, or `"disabled"` (returns `disabled: true` with 0 HTTP requests)

### Catalog Entry Fields

| Field | Required | Type | Notes |
| --- | --- | --- | --- |
| `name` | Yes | Valid package name | Deduplicated by `name`; invalid names are skipped. |
| `spec` | Yes | `owner/repo[/subdir][#ref]`, `http(s)://`, `github:...`, or `npm:...` | Remote specs only; GitHub specs normalize to bare `owner/repo[/subdir][#ref]`; `npm://`, bare npm names, and local paths are rejected. |
| `title` | No | String | Optional display title (trimmed; ≤ `2048` runes, no NUL bytes). |
| `titles` | No | `Record<string, string>` | Optional localized display titles (up to 32 locale keys, `1..2048` runes, no NUL bytes); malformed entries are dropped gracefully. |
| `description` | No | String | Short summary for discovery cards. |
| `descriptions` | No | `Record<string, string>` | Optional localized descriptions (same constraints as `titles`). |
| `icon` | No | Lucide icon name or `{ path, viewBox?, mode? }` | Validated with the same icon rules as `plugin.json`; malformed icons degrade to omitted without dropping the entry. |
| `author` | No | String | Optional publisher/author name (≤ `256` runes, no NUL bytes). |
| `official` | No | Boolean | Marks officially maintained plugins with an `Official` badge in Discover. |
| `version` | No | String | Latest advertised version. |
| `category` | No | String | Lowercased grouping label (`"channels"`, `"skills"`, `"workflow"`, `"integration"`, `"other"`; unknown or empty values appear under `"other"`). |
| `keywords` | No | `string[]` (max 10) | Deduplicated search tags. |
| `updatedAt` | No | RFC 3339 timestamp | Last update timestamp. |
| `engines` | No | `{ "morning": ">=MAJOR.MINOR.PATCH" }` | Minimum compatible morning version. |
| `repo` | No | String | Source repository reference (`owner/repo` or URL). |
| `stars` | No | Non-negative integer | Popularity hint. |
| `changelog` | No | String | Latest release notes snippet. |

### Complete Catalog JSON Example

```json
{
  "version": 1,
  "generated": "2026-12-31T12:00:00Z",
  "plugins": [
    {
      "name": "sample-connector",
      "repo": "example-org/sample-connector",
      "spec": "https://cdn.example.com/morning-plugins/sample-connector/manifest.json",
      "title": "Sample Connector",
      "titles": {
        "zh-Hans": "示例连接器"
      },
      "description": "Manage external connector status, device authorization, channels, and updates.",
      "descriptions": {
        "zh-Hans": "管理外部连接器状态、设备授权、通道与版本更新。"
      },
      "icon": {
        "path": "M12 2L2 7l10 5 10-5-10-5z",
        "viewBox": "0 0 24 24",
        "mode": "fill"
      },
      "author": "vibeidle",
      "official": true,
      "version": "0.2.0",
      "category": "channels",
      "keywords": ["channels", "messaging", "runtime"],
      "updatedAt": "2026-12-24T10:00:00Z",
      "engines": { "morning": ">=0.0.1" },
      "stars": 128,
      "changelog": "Migrate to morning v0.2 ui.server handlers."
    },
    {
      "name": "daily-chat-analyst",
      "repo": "example-org/daily-chat-analyst",
      "spec": "example-org/daily-chat-analyst",
      "title": "Daily Chat Analyst",
      "titles": {
        "zh-Hans": "每日聊天洞察"
      },
      "description": "Summarize daily conversations into a Library table.",
      "descriptions": {
        "zh-Hans": "自动总结每日对话并写入资料库数据表。"
      },
      "icon": "bar-chart-3",
      "author": "example-org",
      "version": "0.1.0",
      "category": "workflow",
      "keywords": ["analysis", "digest", "automation"],
      "updatedAt": "2026-12-22T09:00:00Z",
      "engines": { "morning": ">=0.0.1" }
    }
  ]
}
```
