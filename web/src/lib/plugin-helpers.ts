import type { Schemas } from "@/lib/api";

export type PluginPackage = Schemas["http.PluginResp"];
export type PluginDetail = Schemas["http.PluginDetailResp"];
export type PluginHook = Schemas["http.PluginHookResp"];
export type PluginJob = Schemas["http.PluginJobResp"];
export type PluginService = Schemas["http.PluginServiceResp"];
export type PluginUpdate = Schemas["http.PluginUpdateResp"];
export type PluginPreview = Schemas["http.PluginPreviewResp"];
export type PluginSettings = Schemas["http.PluginSettingsResp"];

export type PluginSourceKind = "https" | "github" | "npm" | "local" | "dev" | "builtin";
export type PluginRiskLevel = "declarative" | "sandboxed" | "standard" | "elevated";

export function isWarningScanFinding(finding: { severity?: string } | null | undefined): boolean {
  return finding?.severity === "warn" || finding?.severity === "error";
}
export type PluginPermissionKey =
  | "library.read"
  | "library.write"
  | "channels.read"
  | "channels.write"
  | "people.read"
  | "people.write"
  | "events.read"
  | "events.write"
  | "net"
  | "llm"
  | "exec";

export const PERMISSION_ORDER: readonly PluginPermissionKey[] = [
  "library.read",
  "library.write",
  "channels.read",
  "channels.write",
  "people.read",
  "people.write",
  "events.read",
  "events.write",
  "net",
  "llm",
  "exec",
];

export type SourceInputParseResult =
  | { state: "empty" }
  | { state: "search"; text: string }
  | { state: "error"; code: "userinfo" | "single_manifest" | "root_webpage"; text: string }
  | {
      state: "source";
      kind: "https" | "github" | "npm" | "local";
      archive: boolean;
      insecure: boolean;
      base: string;
      wanted: string;
      text: string;
    };

const BARE_GITHUB_OWNER_RE = /^[A-Za-z0-9-]+$/;
const BARE_GITHUB_REPO_RE = /^[A-Za-z0-9_.-]+$/;
const GITHUB_REF_FORBIDDEN_RE = /[\s#?~^:*[]/;

function parseBareGitHubShorthand(raw: string): { ownerRepo: string; subdir: string; ref: string } | null {
  if (
    !raw ||
    /\s/.test(raw) ||
    raw.includes(":") ||
    raw.startsWith(".") ||
    raw.startsWith("/") ||
    raw.startsWith("~") ||
    raw.startsWith("@")
  ) {
    return null;
  }
  const hashIdx = raw.indexOf("#");
  const pathPart = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw;
  const ref = hashIdx >= 0 ? raw.slice(hashIdx + 1) : "";
  if (hashIdx >= 0 && !ref) return null;
  if (ref) {
    if (
      ref.startsWith("/") ||
      ref.endsWith("/") ||
      ref.includes("//") ||
      ref.includes("..") ||
      GITHUB_REF_FORBIDDEN_RE.test(ref)
    ) {
      return null;
    }
  }
  const segments = pathPart.split("/");
  if (segments.length < 2) return null;
  for (const seg of segments) {
    if (!seg || seg === "." || seg === "..") return null;
  }
  const [owner = "", repo = ""] = segments;
  if (!BARE_GITHUB_OWNER_RE.test(owner) || !BARE_GITHUB_REPO_RE.test(repo)) return null;
  return {
    ownerRepo: `${owner}/${repo}`,
    subdir: segments.slice(2).join("/"),
    ref,
  };
}

/** Classifies Discover input into empty, keyword search, invalid source syntax, or installable source spec. */
export function parsePluginSourceInput(raw: string): SourceInputParseResult {
  const text = raw.trim();
  if (!text) return { state: "empty" };
  const isURL = /^https?:\/\//i.test(text);
  const isPath = /^(\/|~\/|[a-zA-Z]:[\\/])/.test(text);
  const isExplicitGitHub = /^github:/i.test(text);
  const isExplicitNpm = /^npm:(?!\/\/)/i.test(text);
  const bareGitHub = !isURL && !isPath && !isExplicitGitHub && !isExplicitNpm ? parseBareGitHubShorthand(text) : null;
  if (!isURL && !isPath && !isExplicitGitHub && !isExplicitNpm && !bareGitHub) {
    return { state: "search", text };
  }
  if (isURL && /^https?:\/\/[^/]*@/.test(text)) {
    return { state: "error", code: "userinfo", text };
  }
  const hashIdx = text.indexOf("#");
  const base = hashIdx >= 0 ? text.slice(0, hashIdx) : text;
  const ref = hashIdx >= 0 ? text.slice(hashIdx + 1) : "";
  if (isURL && /\/plugin\.json$/i.test(base)) {
    return { state: "error", code: "single_manifest", text };
  }
  if (isURL && /^https?:\/\/[^/]+\/?$/.test(base)) {
    return { state: "error", code: "root_webpage", text };
  }
  const archive = isURL && /\.(tar\.gz|tgz|zip|morning-plugin\.json)$/i.test(base);
  const githubRepoURL = /^https?:\/\/github\.com\/[^/]+\/[^/]+(\/tree\/.*)?\/?$/i.test(base);
  const kind: "https" | "github" | "npm" | "local" = isPath
    ? "local"
    : isExplicitNpm
      ? "npm"
      : isExplicitGitHub || githubRepoURL || Boolean(bareGitHub)
        ? "github"
        : "https";
  let wanted = bareGitHub ? bareGitHub.ref : ref;
  if (kind === "npm" && !wanted) {
    const withoutPrefix = base.replace(/^npm:/i, "");
    const atIdx = withoutPrefix.startsWith("@") ? withoutPrefix.indexOf("@", 1) : withoutPrefix.indexOf("@");
    wanted = atIdx > 0 ? withoutPrefix.slice(atIdx + 1) : "";
  }
  return {
    state: "source",
    kind,
    archive,
    insecure: /^http:\/\//i.test(text),
    base,
    wanted,
    text,
  };
}

export function sourceKindOf(pkg: Pick<PluginPackage, "origin" | "builtin" | "source">): PluginSourceKind {
  if (pkg.builtin || pkg.origin === "builtin") return "builtin";
  if (pkg.origin === "dev") return "dev";
  if (pkg.origin === "local") return "local";
  const spec = pkg.source?.spec?.trim() ?? "";
  if (/^npm:(?!\/\/)/i.test(spec)) return "npm";
  if (parseGitHubSpec(spec) !== null) {
    return "github";
  }
  if (/^https?:\/\//i.test(spec)) return "https";
  return "local";
}

export type TrackInfo =
  | { mode: "none" }
  | { mode: "archive" }
  | { mode: "pinned"; ref: string }
  | { mode: "channel"; channel: string };

const SEMVER_RE = /^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;
export const RELEASE_SEMVER_RE = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?$/;
const SHA40_RE = /^[0-9a-f]{40}$/i;

export function isCommitSHA(ref: string): boolean {
  return SHA40_RE.test(ref.trim());
}

export function isReleaseSemverTag(ref: string): boolean {
  return RELEASE_SEMVER_RE.test(ref.trim());
}

export interface ParsedGitHubSpec {
  ownerRepo: string;
  subdir: string;
  ref: string;
  isTreeUrl: boolean;
  isPinnedTreeRef: boolean;
}

function parsePrefixedGitHubShorthand(after: string): { ownerRepo: string; subdir: string; ref: string } | null {
  if (
    !after ||
    after.includes("\0") ||
    after.includes("\r") ||
    after.includes("\n") ||
    after.startsWith(".") ||
    after.startsWith("/") ||
    after.startsWith("~") ||
    after.startsWith("@")
  ) {
    return null;
  }
  const hashIdx = after.indexOf("#");
  const pathPart = hashIdx >= 0 ? after.slice(0, hashIdx) : after;
  const ref = hashIdx >= 0 ? after.slice(hashIdx + 1) : "";
  if (hashIdx >= 0 && !ref) return null;
  if (ref) {
    if (
      ref.startsWith("/") ||
      ref.endsWith("/") ||
      ref.includes("//") ||
      ref.includes("..") ||
      GITHUB_REF_FORBIDDEN_RE.test(ref)
    ) {
      return null;
    }
  }
  const segments = pathPart.split("/");
  if (segments.length < 2) return null;
  for (const seg of segments) {
    if (!seg || seg === "." || seg === "..") return null;
  }
  const [owner = "", repo = ""] = segments;
  if (!BARE_GITHUB_OWNER_RE.test(owner) || !BARE_GITHUB_REPO_RE.test(repo)) return null;
  return {
    ownerRepo: `${owner}/${repo}`,
    subdir: segments.slice(2).join("/"),
    ref,
  };
}

export function parseGitHubSpec(spec: string): ParsedGitHubSpec | null {
  const trimmed = spec.trim();
  if (/^github:/i.test(trimmed)) {
    const after = trimmed.slice("github:".length);
    const parsed = parsePrefixedGitHubShorthand(after);
    if (!parsed) return null;
    return {
      ...parsed,
      isTreeUrl: false,
      isPinnedTreeRef: false,
    };
  }
  const urlMatch = /^https?:\/\/github\.com\/([^/?#]+)\/([^/?#]+)(?:\/tree\/([^?#]+))?\/?(?:#([^?#]+))?$/i.exec(
    trimmed,
  );
  if (!urlMatch) {
    const bare = parseBareGitHubShorthand(trimmed);
    if (!bare) return null;
    return {
      ...bare,
      isTreeUrl: false,
      isPinnedTreeRef: false,
    };
  }
  const ownerRepo = `${urlMatch[1]}/${urlMatch[2]}`;
  const treeRest = (urlMatch[3] ?? "").replace(/\/+$/, "");
  const fragRef = urlMatch[4] ?? "";
  if (treeRest) {
    const slashIdx = treeRest.indexOf("/");
    const rawFirst = slashIdx >= 0 ? treeRest.slice(0, slashIdx) : treeRest;
    const rawRest = slashIdx >= 0 ? treeRest.slice(slashIdx + 1).replace(/^\/+|\/+$/g, "") : "";
    let firstSeg = rawFirst;
    let restSubdir = rawRest;
    try {
      firstSeg = decodeURIComponent(rawFirst);
    } catch {
      firstSeg = rawFirst;
    }
    try {
      restSubdir = decodeURIComponent(rawRest);
    } catch {
      restSubdir = rawRest;
    }
    if (RELEASE_SEMVER_RE.test(firstSeg) || SHA40_RE.test(firstSeg)) {
      return {
        ownerRepo,
        subdir: restSubdir,
        ref: firstSeg,
        isTreeUrl: true,
        isPinnedTreeRef: true,
      };
    }
    return {
      ownerRepo,
      subdir: "",
      ref: treeRest,
      isTreeUrl: true,
      isPinnedTreeRef: false,
    };
  }
  return {
    ownerRepo,
    subdir: "",
    ref: fragRef,
    isTreeUrl: false,
    isPinnedTreeRef: false,
  };
}

export function isArchiveSpec(spec: string): boolean {
  const withoutHash = spec.trim().split("#")[0] ?? "";
  const pathPart = withoutHash.split("?")[0] ?? "";
  return /^https?:\/\//i.test(pathPart) && /\.(tar\.gz|tgz|zip|morning-plugin\.json)$/i.test(pathPart);
}

const HEX_DIGEST_RE = /^[0-9a-f]{40,64}$/i;

/** Formats a revision/digest for UI labels, shortening 40-64 char hex hashes to 8 chars. */
export function formatRevisionLabel(revision: string | undefined): string {
  const trimmed = revision?.trim() ?? "";
  if (!trimmed) return "";
  return HEX_DIGEST_RE.test(trimmed) ? trimmed.slice(0, 8) : trimmed;
}

/**
 * Formats the target version displayed in the direct source update dialog.
 * Prefers preview.version when available; if the version string did not change,
 * appends the short digest so local/archive content updates remain distinguishable.
 */
export function formatDirectUpdateVersion(
  fromVersion: string | undefined,
  previewVersion: string | undefined,
  previewDigest: string | undefined,
  updateRevision: string | undefined,
): string {
  const cleanPreviewVersion = previewVersion?.trim() ?? "";
  if (cleanPreviewVersion) {
    if (fromVersion && cleanPreviewVersion === fromVersion) {
      const digest = formatRevisionLabel(previewDigest || updateRevision);
      return digest && digest !== cleanPreviewVersion
        ? `${cleanPreviewVersion} (${digest})`
        : cleanPreviewVersion;
    }
    return cleanPreviewVersion;
  }
  return formatRevisionLabel(previewDigest || updateRevision);
}

/**
 * Returns true when a plugin must update directly via POST /plugins/validate + POST /plugins/update
 * instead of POST /plugins/{name}/switch-version (tracked local directories and direct archives).
 */
export function usesDirectSourceUpdate(
  pkg: Pick<PluginPackage, "origin" | "builtin" | "source" | "update">,
  cachedVersions?: Pick<Schemas["http.PluginVersionsResp"], "directArchive" | "supportsVersions"> | null,
): boolean {
  const spec = pkg.source?.spec?.trim() ?? "";
  if (sourceKindOf(pkg) === "local" && Boolean(spec)) return true;
  if (trackInfoOf(pkg).mode === "archive") return true;
  if (pkg.update?.directArchive) return true;
  if (cachedVersions?.directArchive || cachedVersions?.supportsVersions === false) return true;
  return false;
}

export function trackInfoOf(pkg: Pick<PluginPackage, "origin" | "builtin" | "source" | "update">): TrackInfo {
  const kind = sourceKindOf(pkg);
  if (kind === "local" || kind === "dev" || kind === "builtin") return { mode: "none" };
  const spec = pkg.source?.spec?.trim() ?? "";
  if (!spec) return { mode: "none" };
  if (isArchiveSpec(spec) || pkg.update?.directArchive) return { mode: "archive" };
  if (kind === "github") {
    const gh = parseGitHubSpec(spec);
    if (
      pkg.update?.state === "pinned" ||
      (gh && (!gh.isTreeUrl || gh.isPinnedTreeRef) && (RELEASE_SEMVER_RE.test(gh.ref) || SHA40_RE.test(gh.ref)))
    ) {
      return { mode: "pinned", ref: gh?.ref || specRefOf(spec, kind) };
    }
    if (gh?.isTreeUrl) {
      return { mode: "channel", channel: "" };
    }
    if (gh?.ref) {
      return { mode: "channel", channel: gh.ref };
    }
    const rev = pkg.source?.revision?.trim() ?? "";
    if (rev && RELEASE_SEMVER_RE.test(rev)) {
      return { mode: "channel", channel: "latest" };
    }
    return { mode: "channel", channel: "" };
  }
  if (pkg.update?.state === "pinned") {
    return { mode: "pinned", ref: specRefOf(spec, kind) };
  }
  const ref = specRefOf(spec, kind);
  if (!ref) return { mode: "channel", channel: "latest" };
  if (SEMVER_RE.test(ref) || SHA40_RE.test(ref)) {
    return { mode: "pinned", ref };
  }
  return { mode: "channel", channel: ref };
}

/**
 * Reduces a plugin source spec to its canonical origin key (matching backend canonicalSourceKey)
 * for same-source vs cross-source conflict detection (intentionally excluding GitHub subdir).
 */
export function canonicalPluginSourceKey(rawSpec: string): string {
  const trimmed = rawSpec.trim();
  if (!trimmed) return "";
  if (/^(\/|~\/|[a-zA-Z]:[\\/])/.test(trimmed)) {
    const normalized = trimmed.length > 1 ? trimmed.replace(/[\\/]+$/, "") : trimmed;
    return `local:${normalized}`;
  }
  if (/^npm:/i.test(trimmed)) {
    const base = specBaseOf(trimmed, "npm").replace(/^npm:/i, "").toLowerCase();
    return `npm:${base}`;
  }
  const gh = parseGitHubSpec(trimmed);
  if (gh) {
    const [owner = "", rawRepo = ""] = gh.ownerRepo.split("/");
    const repo = rawRepo.toLowerCase().replace(/\.git$/, "");
    return `github:${owner.toLowerCase()}/${repo}`;
  }
  if (/^https?:\/\//i.test(trimmed)) {
    try {
      const parsed = new URL(trimmed);
      parsed.search = "";
      parsed.hash = "";
      return parsed.toString();
    } catch {
      return trimmed;
    }
  }
  return trimmed;
}

export function sameCanonicalPluginSource(a: string, b: string): boolean {
  return canonicalPluginSourceKey(a) === canonicalPluginSourceKey(b);
}

export type CatalogInstallMatch = "none" | "installed" | "local_or_dev" | "source_conflict";

/**
 * Classifies how an installed plugin matches a catalog/collection candidate spec.
 * Checks builtin/local/dev/untracked-source BEFORE sameCanonicalPluginSource because
 * sameCanonicalPluginSource("", "") returns true.
 */
export function classifyCatalogInstallMatch(
  installed: Pick<PluginPackage, "origin" | "builtin" | "source"> | undefined,
  candidateSpec: string | undefined,
): CatalogInstallMatch {
  if (!installed) return "none";
  if (
    installed.builtin ||
    installed.origin === "builtin" ||
    installed.origin === "local" ||
    installed.origin === "dev" ||
    !installed.source?.spec?.trim()
  ) {
    return "local_or_dev";
  }
  const candidate = candidateSpec?.trim() ?? "";
  if (candidate && sameCanonicalPluginSource(installed.source.spec, candidate)) {
    return "installed";
  }
  return "source_conflict";
}

export function specBaseOf(spec: string, kind?: PluginSourceKind): string {
  const trimmed = spec.trim();
  const effectiveKind = kind ?? (/^npm:/i.test(trimmed) ? "npm" : "https");
  if (effectiveKind === "npm") {
    const rest = trimmed.replace(/^npm:/i, "");
    const atIdx = rest.startsWith("@") ? rest.indexOf("@", 1) : rest.indexOf("@");
    return atIdx > 0 ? trimmed.slice(0, trimmed.length - (rest.length - atIdx)) : trimmed;
  }
  const hashIdx = trimmed.indexOf("#");
  return hashIdx >= 0 ? trimmed.slice(0, hashIdx) : trimmed;
}

export function specRefOf(spec: string, kind?: PluginSourceKind): string {
  const trimmed = spec.trim();
  const effectiveKind = kind ?? (/^npm:/i.test(trimmed) ? "npm" : "https");
  if (effectiveKind === "npm") {
    const rest = trimmed.replace(/^npm:/i, "");
    const atIdx = rest.startsWith("@") ? rest.indexOf("@", 1) : rest.indexOf("@");
    return atIdx > 0 ? rest.slice(atIdx + 1) : "";
  }
  const hashIdx = trimmed.indexOf("#");
  return hashIdx >= 0 ? trimmed.slice(hashIdx + 1) : "";
}

export function buildSpecForTarget(spec: string, target: string, resolvedSubdir?: string): string {
  const trimmed = spec.trim();
  const isNpm = /^npm:/i.test(trimmed);
  if (isNpm) {
    const base = specBaseOf(trimmed, "npm");
    if (!target || target === "latest") return base;
    return `${base}@${target}`;
  }
  const gh = parseGitHubSpec(trimmed);
  if (gh) {
    if (!target) return trimmed;
    const subdir = (resolvedSubdir?.trim() || gh.subdir).replace(/^\/+|\/+$/g, "");
    const base = subdir ? `${gh.ownerRepo}/${subdir}` : gh.ownerRepo;
    const candidate = target === "latest" ? base : `${base}#${target}`;
    return parseBareGitHubShorthand(candidate) ? candidate : `github:${candidate}`;
  }
  const base = specBaseOf(trimmed, "https");
  if (!target || target === "latest") return base;
  return `${base}#${target}`;
}

/**
 * Resolves the switch-version target that preserves a tracked plugin's channel or GitHub branch/default branch
 * instead of silently pinning the offered revision number or rewriting GitHub refs to "latest".
 */
export function updateSwitchTargetOf(
  pkg: Pick<PluginPackage, "origin" | "builtin" | "source" | "update">,
): {
  target: string;
  targetChannel?: string;
  canUnlockToChannel?: string;
  preserveSource?: boolean;
  sourceSpec?: string;
} {
  const kind = sourceKindOf(pkg);
  const track = trackInfoOf(pkg);
  if (kind === "github" && track.mode === "channel") {
    return {
      target: pkg.update?.revision || "",
      targetChannel: track.channel || undefined,
      canUnlockToChannel: track.channel || undefined,
      preserveSource: true,
      sourceSpec: pkg.source?.spec || "",
    };
  }
  if (track.mode === "channel") {
    return {
      target: track.channel,
      targetChannel: track.channel,
      canUnlockToChannel: track.channel,
    };
  }
  return {
    target: pkg.update?.revision || "latest",
  };
}

export function effectiveRiskLevel(
  pkg: Pick<PluginPackage, "riskLevel" | "permissions" | "ui" | "tools" | "hooks">,
): PluginRiskLevel {
  if (pkg.riskLevel) return pkg.riskLevel;
  const perms = pkg.permissions ?? [];
  const hasReplaces = Boolean(pkg.ui?.pages?.some((p) => Boolean(p.replaces)));
  if (perms.includes("exec") || hasReplaces) return "elevated";
  if (perms.length > 0 || (pkg.tools?.length ?? 0) > 0 || (pkg.hooks?.length ?? 0) > 0) return "standard";
  if ((pkg.ui?.pages?.length ?? 0) > 0 || (pkg.ui?.panels?.length ?? 0) > 0 || (pkg.ui?.actions?.length ?? 0) > 0) {
    return "sandboxed";
  }
  return "declarative";
}

export function countUnmountedSlots(
  pkg: Pick<PluginPackage, "ui" | "acceptedMounts">,
): number {
  const panels = pkg.ui?.panels ?? [];
  const actions = pkg.ui?.actions ?? [];
  const acceptedPanels = pkg.acceptedMounts?.panels ?? [];
  const acceptedActions = pkg.acceptedMounts?.actions ?? [];
  const sameSet = (a?: readonly string[], b?: readonly string[]) => {
    const sa = [...(a ?? [])].sort();
    const sb = [...(b ?? [])].sort();
    return sa.length === sb.length && sa.every((v, i) => v === sb[i]);
  };
  let unmounted = 0;
  for (const panel of panels) {
    const ok = acceptedPanels.some(
      (m) => m.panelID === panel.id && m.slot === panel.slot && sameSet(m.channelTypes, panel.channelTypes),
    );
    if (!ok) unmounted += 1;
  }
  for (const action of actions) {
    const ok = acceptedActions.some(
      (m) => m.actionID === action.id && m.placement === action.placement && sameSet(m.channelTypes, action.channelTypes),
    );
    if (!ok) unmounted += 1;
  }
  return unmounted;
}

export type PluginAttentionItem = {
  kind: "load" | "approve" | "dev" | "config" | "update" | "mount" | "suspended";
  tone: "danger" | "warn" | "plain";
  tab: "intro" | "settings" | "versions" | "activity" | "automation";
  at?: string;
  approve?: boolean;
  updateVersion?: string;
  updateRequiresApproval?: boolean;
  unmountedCount?: number;
  suspendedCount?: number;
  detailText?: string;
};

/** Computes prioritized administrator attention items for a plugin (most urgent first). */
export function computePluginAttention(
  pkg: Pick<
    PluginPackage,
    "loadError" | "approvalRequired" | "viewError" | "needsConfig" | "update" | "ui" | "acceptedMounts" | "enabled"
  > & {
    automationGroups?: PluginDetail["automationGroups"];
    standaloneRules?: PluginDetail["standaloneRules"];
  },
): PluginAttentionItem[] {
  if (pkg.loadError) {
    return [{ kind: "load", tone: "danger", tab: "intro", detailText: pkg.loadError }];
  }
  if (pkg.approvalRequired) {
    return [{ kind: "approve", tone: "warn", tab: "intro", approve: true }];
  }
  const items: PluginAttentionItem[] = [];
  if (pkg.viewError) {
    items.push({ kind: "dev", tone: "danger", tab: "activity", detailText: pkg.viewError });
  }
  if (pkg.needsConfig) {
    items.push({ kind: "config", tone: "warn", tab: "settings" });
  }
  if (pkg.update?.state === "available") {
    const ask = Boolean(pkg.update.approvalRequired);
    items.push({
      kind: "update",
      tone: ask ? "warn" : "plain",
      tab: "versions",
      updateVersion: pkg.update.revision || undefined,
      updateRequiresApproval: ask,
      detailText: pkg.update.message,
    });
  }
  const unmountedCount = countUnmountedSlots(pkg);
  if (unmountedCount > 0) {
    items.push({ kind: "mount", tone: "plain", tab: "settings", at: "places", unmountedCount });
  }
  if (pkg.enabled) {
    const suspendedRules =
      (pkg.standaloneRules?.filter((r) => r.suspended).length ?? 0) +
      (pkg.automationGroups?.reduce((sum, g) => sum + g.rules.filter((r) => r.suspended).length, 0) ?? 0);
    if (suspendedRules > 0) {
      items.push({ kind: "suspended", tone: "plain", tab: "automation", suspendedCount: suspendedRules });
    }
  }
  return items;
}

/** Sorts sidebar items strictly according to server sidebarOrder (matching both pkg/pageID and pkg:pageID). */
export function sortSidebarItems<T extends { pluginName: string; pageID: string }>(
  items: readonly T[],
  sidebarOrder: readonly string[] | undefined,
): T[] {
  if (!sidebarOrder || sidebarOrder.length === 0) return [...items];
  const rank = new Map<string, number>();
  sidebarOrder.forEach((entry, idx) => {
    const trimmed = entry.trim();
    if (!trimmed) return;
    if (!rank.has(trimmed)) rank.set(trimmed, idx);
    const normalizedSlash = trimmed.replace(":", "/");
    if (!rank.has(normalizedSlash)) rank.set(normalizedSlash, idx);
  });
  return [...items].sort((a, b) => {
    const keyA = `${a.pluginName}/${a.pageID}`;
    const keyB = `${b.pluginName}/${b.pageID}`;
    const ra = rank.get(keyA);
    const rb = rank.get(keyB);
    if (ra !== undefined && rb !== undefined) return ra - rb;
    if (ra !== undefined) return -1;
    if (rb !== undefined) return 1;
    return 0;
  });
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  const kb = bytes / 1024;
  return kb < 10 ? `${kb.toFixed(1)} KB` : `${Math.round(kb)} KB`;
}

export function deterministicToneIndex(seed: string): number {
  let hash = 0;
  for (const ch of seed) {
    hash = (hash * 7 + ch.charCodeAt(0)) % 997;
  }
  return (hash % 8) + 2;
}

export type CodeTokenKind = "plain" | "comment" | "string" | "keyword" | "number";
export type CodeToken = { text: string; kind: CodeTokenKind };
export type HighlightedCodeLine = { lineNumber: number; tokens: CodeToken[] };

const CODE_TOKEN_RE =
  /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|<!--[\s\S]*?-->)|(`(?:[^`\\]|\\.)*`|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*')|\b(import|from|export|default|function|const|let|var|return|if|else|for|of|in|do|while|continue|break|try|catch|finally|new|throw|type|interface|as|typeof|await|async|true|false|null|undefined)\b|\b(\d[\d_]*(?:\.\d+)?)\b/g;

/** Tokenizes source text into per-line syntax segments for read-only code preview. */
export function tokenizeCodeLines(text: string, path: string): HighlightedCodeLine[] {
  const clean = text.replace(/\r\n/g, "\n").replace(/\n$/, "");
  const lines: CodeToken[][] = [[]];
  const push = (segment: string, kind: CodeTokenKind) => {
    const parts = segment.split("\n");
    for (let i = 0; i < parts.length; i += 1) {
      if (i > 0) lines.push([]);
      const part = parts[i] ?? "";
      if (part) lines[lines.length - 1]!.push({ text: part, kind });
    }
  };
  if (/\.md$/i.test(path)) {
    push(clean, "plain");
  } else {
    let offset = 0;
    for (const match of clean.matchAll(CODE_TOKEN_RE)) {
      const idx = match.index ?? 0;
      if (idx > offset) push(clean.slice(offset, idx), "plain");
      const kind: CodeTokenKind = match[1]
        ? "comment"
        : match[2]
          ? "string"
          : match[3]
            ? "keyword"
            : "number";
      push(match[0], kind);
      offset = idx + match[0].length;
    }
    if (offset < clean.length) push(clean.slice(offset), "plain");
  }
  return lines.map((tokens, i) => ({ lineNumber: i + 1, tokens }));
}

export type JsonToken = { text: string; kind: "plain" | "key" | "string" | "literal" };

export function tokenizeJson(value: unknown): JsonToken[] {
  const text = typeof value === "string" ? value : JSON.stringify(value, null, 2) ?? "";
  return text
    .split(/("(?:[^"\\]|\\.)*"\s*:|"(?:[^"\\]|\\.)*"|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?\b)/)
    .filter((s) => s !== "")
    .map((s) => ({
      text: s,
      kind: /^".*:$/s.test(s)
        ? "key"
        : s.startsWith("\"")
          ? "string"
          : /^(?:true|false|null|-?\d)/.test(s)
            ? "literal"
            : "plain",
    }));
}

const PSEUDO_PRERELEASE_RE = /^(?:(?:[0-9A-Za-z.-]+\.)?0\.)?\d{14}-[0-9a-f]{12}$/;

function isDevRunningVersion(prerelease: string | undefined, build: string | undefined): boolean {
  if (build && (build === "dirty" || build.endsWith(".dirty") || build.endsWith("-dirty"))) {
    return true;
  }
  if (prerelease) {
    if (prerelease === "dirty" || prerelease.endsWith("-dirty") || prerelease.endsWith(".dirty")) {
      return true;
    }
    if (PSEUDO_PRERELEASE_RE.test(prerelease)) {
      return true;
    }
  }
  return false;
}

export function isIncompatibleMorningVersion(
  requiredRange: string | undefined,
  currentVersion: string | undefined,
): boolean {
  if (!requiredRange || !currentVersion) return false;
  const reqMatch = /^>=(\d+)\.(\d+)\.(\d+)$/.exec(requiredRange.trim());
  const curMatch = RELEASE_SEMVER_RE.exec(currentVersion.trim());
  if (!reqMatch || !curMatch) return false;
  if (isDevRunningVersion(curMatch[4], curMatch[5])) return false;
  const req = [Number(reqMatch[1]), Number(reqMatch[2]), Number(reqMatch[3])];
  const cur = [Number(curMatch[1]), Number(curMatch[2]), Number(curMatch[3])];
  if (cur[0] === 0 && cur[1] === 0 && cur[2] === 0) return false;
  for (let i = 0; i < 3; i += 1) {
    if (cur[i]! > req[i]!) return false;
    if (cur[i]! < req[i]!) return true;
  }
  return false;
}
