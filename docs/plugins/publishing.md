# Publishing and Distributing morning Plugins

morning treats universal HTTP(S) distribution as a first-class channel alongside GitHub and npm. Every remote source requires a valid non-empty SemVer `version` in `plugin.json`.

> For manifest fields, permissions, and local development, see [Authoring Plugins](authoring.md).
> For two-track `engine/v*` + `plugin/v*` releases with an orphan `manifests` branch, see [Engine-Backed Channel Plugins](channel-engine-guide.md).

## 1. Universal HTTP(S) Release Manifest v1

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

## 2. Source Spec Syntax (`source_spec`)

morning stores the canonical `source_spec` as the single source of truth for update tracking and version pinning:

| Distribution Kind | `source_spec` Format | Tracking Behavior |
| --- | --- | --- |
| **HTTP(S) Release Manifest (latest)** | `https://cdn.example.com/plugins/demo/manifest.json` | Tracks `"latest"` channel (or `versions[0]`). |
| **HTTP(S) Release Manifest (channel)** | `https://cdn.example.com/plugins/demo/manifest.json#beta` | Tracks the named non-SemVer channel. |
| **HTTP(S) Release Manifest (pinned)** | `https://cdn.example.com/plugins/demo/manifest.json#1.2.0` | Pinned to exact SemVer; update checks report `"pinned"`. |
| **Zero-config Direct Archive** | `https://example.com/releases/demo-1.2.0.tar.gz`<br>`https://example.com/releases/demo-1.2.0.zip`<br>`https://example.com/releases/demo.morning-plugin.json` | Detected automatically by magic bytes/content (`.tar.gz`, `.zip`, or exported `.morning-plugin.json` bundle). Does not accept `#channel`/`#version` fragments or multi-version switching. |
| **GitHub Repository / Subdir** | `github:owner/repo[/subdir][#ref]`<br>`https://github.com/owner/repo`<br>`https://github.com/owner/repo/tree/<ref>[/<subdir>]` | Tracks branch HEAD unless `#<40-char SHA>` or a GitHub Release tag (pinned to its 40-char commit SHA). Subdir checks query `/commits?per_page=1&sha=<ref>&path=<subdir>`. Note: GitHub `/releases/download/...` asset URLs are handled as universal HTTP(S) sources. |
| **npm Registry** | `npm:<pkg>` / `npm:<pkg>@<tag>` / `npm:<pkg>@<exact-version>` | `@<exact-version>` is pinned; `@<dist-tag>` (default `latest`) tracks that tag. SemVer ranges (`^1.0.0`, `~1.0.0`) are rejected. |

## 3. CLI Packaging and Version Management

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

## 4. Discovery Catalog (`MORNING_PLUGIN_CATALOG`)

morning's **Plugins → Discover** tab (`GET /api/v1/plugins/catalog`) reads a lightweight JSON catalog configured via `MORNING_PLUGIN_CATALOG` (or config file):

- Default (unset): empty catalog (no network request; Discover shows "No recommended plugins yet" while keeping direct URL/path install active)
- Custom remote URL: any `http://` or `https://` URL (max `4 MiB`, 15s timeout, no userinfo)
- Local file: an absolute file path or `file:///abs/path/catalog.json`
- Disabled (offline / air-gapped): `"off"`, `"false"`, `"0"`, `"none"`, or `"disabled"`

### Catalog Entry Fields

| Field | Required | Type | Notes |
| --- | --- | --- | --- |
| `name` | Yes | Valid package name | Deduplicated by `name`; invalid names are skipped. |
| `spec` | Yes | `http(s)://`, `github:...`, or `npm:...` | Remote specs only; local filesystem paths are rejected. |
| `description` | No | String | Short summary for discovery cards. |
| `version` | No | String | Latest advertised version. |
| `category` | No | String | Grouping label (e.g. `"channels"`, `"analytics"`, `"productivity"`). |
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
  "generated": "2026-12-24T12:00:00Z",
  "plugins": [
    {
      "name": "sample-connector",
      "repo": "example-org/sample-connector",
      "spec": "https://cdn.example.com/morning-plugins/sample-connector/manifest.json",
      "description": "Manage external connector status, device authorization, channels, and updates.",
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
      "spec": "github:example-org/daily-chat-analyst",
      "description": "Summarize daily conversations into a Library table.",
      "version": "0.1.0",
      "category": "analytics",
      "keywords": ["analysis", "digest", "automation"],
      "updatedAt": "2026-12-22T09:00:00Z",
      "engines": { "morning": ">=0.0.1" }
    }
  ]
}
```
