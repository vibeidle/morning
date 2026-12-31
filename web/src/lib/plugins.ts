import { QueryClientContext, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useContext, useSyncExternalStore } from "react";
import { client, unwrap, type Principal, type Schemas } from "@/lib/api";
import { useEvents } from "@/lib/events";
import { refreshLive } from "@/lib/live-cache";

export const pluginKeys = {
  all: () => ["plugins"] as const,
  list: (management: boolean) => ["plugins", management] as const,
  detail: (packageName: string) => ["plugins", "detail", packageName] as const,
  settings: () => ["plugin-settings"] as const,
  viewCatalog: () => ["plugins", "views"] as const,
  viewCatalogFull: () => ["plugins", "views", "full"] as const,
  viewConfig: (packageName: string) => ["plugin-view-config", packageName] as const,
  jobs: () => ["plugin-jobs"] as const,
  services: () => ["plugin-services"] as const,
  docs: (packageName: string) => ["plugin-docs", packageName] as const,
  filesAll: () => ["plugin-files"] as const,
  filesPrefix: (packageName: string) => ["plugin-files", packageName] as const,
  files: (packageName: string, path?: string, versionKey?: string) =>
    ["plugin-files", packageName, versionKey ?? "", path ?? ""] as const,
  versions: (packageName: string) => ["plugin-versions", packageName] as const,
  runtime: (packageName: string) => ["plugin-runtime", packageName] as const,
  logs: (packageName: string) => ["plugin-logs", packageName] as const,
  config: (packageName: string) => ["plugin-config", packageName] as const,
  board: (packageName: string, pageID: string) => ["plugin-board", packageName, pageID] as const,
  inUse: (packageName: string) => ["plugin-in-use", packageName] as const,
  catalog: () => ["plugin-catalog"] as const,
};

export interface VisiblePluginEntry {
  name: string;
  title?: string;
  titles?: Record<string, string>;
  description?: string;
  descriptions?: Record<string, string>;
  version?: string;
  enabled: boolean;
  approvalRequired?: boolean;
  permissions?: string[];
  riskLevel?: string;
  visibility?: string;
  origin?: string;
  needsConfig?: boolean;
  canUndo?: boolean;
  viewError?: string;
  pinnedPages?: string[];
  acceptedMounts?: Schemas["http.PluginAcceptedMountsResp"];
  ui?: Schemas["http.PluginUISummaryResp"];
}

function sameStringSet(a?: readonly string[], b?: readonly string[]): boolean {
  const sa = [...(a ?? [])].sort();
  const sb = [...(b ?? [])].sort();
  return sa.length === sb.length && sa.every((v, i) => v === sb[i]);
}

/** Reports whether pageID is explicitly pinned to the host sidebar in pinned_pages_json. */
export function isPagePinned(pkg: Pick<VisiblePluginEntry, "pinnedPages">, pageID: string): boolean {
  return Boolean(pkg.pinnedPages?.includes(pageID));
}

/** Reports whether panel is explicitly confirmed in accepted_mounts_json with matching slot and channelTypes. */
export function isPanelMountAccepted(
  pkg: Pick<VisiblePluginEntry, "acceptedMounts">,
  panel: Pick<Schemas["http.PluginUIPanelResp"], "id" | "slot" | "channelTypes">,
): boolean {
  return Boolean(
    pkg.acceptedMounts?.panels?.some(
      (m) => m.panelID === panel.id && m.slot === panel.slot && sameStringSet(m.channelTypes, panel.channelTypes),
    ),
  );
}

/** Action placements accepted by Manifest v1 for backward compatibility but no longer rendered or shown in host UI. */
export const DEPRECATED_ACTION_PLACEMENTS: ReadonlySet<string> = new Set(["channel.header"]);

/** Reports whether an action placement is deprecated and should be excluded from host UI rendering and lists. */
export function isDeprecatedActionPlacement(placement: string | undefined): boolean {
  return Boolean(placement && DEPRECATED_ACTION_PLACEMENTS.has(placement));
}

/** Reports whether action is explicitly confirmed in accepted_mounts_json with matching placement and channelTypes. */
export function isActionMountAccepted(
  pkg: Pick<VisiblePluginEntry, "acceptedMounts">,
  action: Pick<Schemas["http.PluginUIActionResp"], "id" | "placement" | "channelTypes">,
): boolean {
  if (isDeprecatedActionPlacement(action.placement)) return false;
  return Boolean(
    pkg.acceptedMounts?.actions?.some(
      (m) => m.actionID === action.id && m.placement === action.placement && sameStringSet(m.channelTypes, action.channelTypes),
    ),
  );
}

export function canAccessPluginViews(user: Principal | null | undefined, isAdminFlag?: boolean): boolean {
  if (isAdminFlag || user?.admin) return true;
  if (!user) return false;
  return Boolean(user.workspaceRead || user.allChannels || (user.channelPermissions?.length ?? 0) > 0);
}

/** Reads the cached principal directly from QueryClient without requiring additional auth-mock exports. */
export function useCachedMePrincipal(): Principal | null | undefined {
  const queryClient = useContext(QueryClientContext);
  const subscribe = useCallback(
    (onStoreChange: () => void) => {
      if (!queryClient) return () => {};
      let prev = queryClient.getQueryData<Principal | null>(["me"]);
      return queryClient.getQueryCache().subscribe((event) => {
        if (event.query.queryKey[0] !== "me") return;
        const next = queryClient.getQueryData<Principal | null>(["me"]);
        if (!Object.is(prev, next)) {
          prev = next;
          onStoreChange();
        }
      });
    },
    [queryClient],
  );
  const getSnapshot = useCallback(
    () => queryClient?.getQueryData<Principal | null>(["me"]),
    [queryClient],
  );
  return useSyncExternalStore(subscribe, getSnapshot, () => undefined);
}

const LOCALIZED_README_RE = /^readme\.([a-z]{2}(?:-[a-z]{2,4})?)\.md$/i;
const ROOT_README_RE = /^readme\.md$/i;

const ISO_639_1_LANGUAGES = new Set([
  "aa", "ab", "ae", "af", "ak", "am", "an", "ar",
  "as", "av", "ay", "az", "ba", "be", "bg", "bh",
  "bi", "bm", "bn", "bo", "br", "bs", "ca", "ce",
  "ch", "co", "cr", "cs", "cu", "cv", "cy", "da",
  "de", "dv", "dz", "ee", "el", "en", "eo", "es",
  "et", "eu", "fa", "ff", "fi", "fj", "fo", "fr",
  "fy", "ga", "gd", "gl", "gn", "gu", "gv", "ha",
  "he", "hi", "ho", "hr", "ht", "hu", "hy", "hz",
  "ia", "id", "ie", "ig", "ii", "ik", "io", "is",
  "it", "iu", "ja", "jv", "ka", "kg", "ki", "kj",
  "kk", "kl", "km", "kn", "ko", "kr", "ks", "ku",
  "kv", "kw", "ky", "la", "lb", "lg", "li", "ln",
  "lo", "lt", "lu", "lv", "mg", "mh", "mi", "mk",
  "ml", "mn", "mr", "ms", "mt", "my", "na", "nb",
  "nd", "ne", "ng", "nl", "nn", "no", "nr", "nv",
  "ny", "oc", "oj", "om", "or", "os", "pa", "pi",
  "pl", "ps", "pt", "qu", "rm", "rn", "ro", "ru",
  "rw", "sa", "sc", "sd", "se", "sg", "si", "sk",
  "sl", "sm", "sn", "so", "sq", "sr", "ss", "st",
  "su", "sv", "sw", "ta", "te", "tg", "th", "ti",
  "tk", "tl", "tn", "to", "tr", "ts", "tt", "tw",
  "ty", "ug", "uk", "ur", "uz", "ve", "vi", "vo",
  "wa", "wo", "xh", "yi", "yo", "za", "zh", "zu",
]);

/** Returns the ordered locale fallback chain for plugin metadata and README localization. */
export function localeFallbackChain(locale?: string): string[] {
  const trimmed = locale?.trim() ?? "";
  if (!trimmed) return [];
  const lower = trimmed.toLowerCase();
  if (lower === "zh-hans" || lower === "zh-cn" || lower === "zh-sg") {
    return ["zh-Hans", "zh-CN", "zh"];
  }
  if (lower === "zh-hant" || lower === "zh-tw" || lower === "zh-hk") {
    return ["zh-Hant", "zh-TW", "zh-HK", "zh"];
  }
  const dashIdx = trimmed.indexOf("-");
  if (dashIdx > 0) {
    const base = trimmed.slice(0, dashIdx);
    return base.toLowerCase() === lower ? [trimmed] : [trimmed, base];
  }
  return [trimmed];
}

function lookupLocalizedValue(
  map: Record<string, string> | undefined,
  locale: string | undefined,
): string | undefined {
  if (!map || !locale) return undefined;
  const chain = localeFallbackChain(locale);
  if (chain.length === 0) return undefined;
  const lowerMap = new Map<string, string>();
  for (const [k, v] of Object.entries(map)) {
    if (!v) continue;
    const lk = k.toLowerCase();
    if (!lowerMap.has(lk)) lowerMap.set(lk, v);
  }
  for (const candidate of chain) {
    const exact = map[candidate];
    if (exact) return exact;
    const found = lowerMap.get(candidate.toLowerCase());
    if (found) return found;
  }
  return undefined;
}

export function pluginTitle(name: string, title?: string) {
  const characters = Array.from(title || name);
  return characters.length > 64 ? characters.slice(0, 63).join("") + "…" : title || name;
}

/** Selects the best localized text for locale without truncating (used for descriptions and README text). */
export function localizePluginText(
  fallback: string,
  map?: Record<string, string>,
  locale?: string,
): string {
  return lookupLocalizedValue(map, locale) ?? fallback;
}

/** localizePluginTitle selects the best localized title for locale, falling back to the default title, and truncates to 64 chars. */
export function localizePluginTitle(
  fallback: string,
  titles?: Record<string, string>,
  locale?: string,
): string {
  return pluginTitle(localizePluginText(fallback, titles, locale));
}

/** Selects the best localized README content for locale, falling back to defaultReadme. */
export function selectLocalizedReadme(
  defaultReadme: string | undefined,
  readmes: Record<string, string> | undefined,
  locale?: string,
): string {
  const matched = lookupLocalizedValue(readmes, locale);
  if (matched && matched.trim()) return matched;
  return defaultReadme ?? "";
}

/** Returns true when path is a root-level README.md filename (case-insensitive). */
export function isRootReadmePath(path: string): boolean {
  return !path.includes("/") && ROOT_README_RE.test(path);
}

/** Extracts the locale subtag from a root-level README.<locale>.md filename when its primary subtag is in ISO-639-1. */
export function parseLocalizedReadmeLocale(path: string): string | null {
  if (path.includes("/")) return null;
  const match = LOCALIZED_README_RE.exec(path);
  if (!match?.[1]) return null;
  const tag = match[1];
  const primary = (tag.split("-")[0] ?? "").toLowerCase();
  if (!ISO_639_1_LANGUAGES.has(primary)) return null;
  return tag;
}

/** Returns true when path is a root README.md or a valid root README.<locale>.md. */
export function isRootLocalizedReadmePath(path: string): boolean {
  return isRootReadmePath(path) || parseLocalizedReadmeLocale(path) !== null;
}

/** Selects the best document among root README variants for the active locale. */
export function selectLocalizedDoc<T extends { path?: string; name: string }>(
  docs: readonly T[],
  locale?: string,
): T | undefined {
  if (docs.length === 0) return undefined;
  const byLocale = new Map<string, T>();
  const byLowerLocale = new Map<string, T>();
  let defaultReadme: T | undefined;
  for (const doc of docs) {
    const p = doc.path || doc.name;
    if (isRootReadmePath(p)) {
      if (!defaultReadme) defaultReadme = doc;
      continue;
    }
    const tag = parseLocalizedReadmeLocale(p);
    if (tag) {
      if (!byLocale.has(tag)) byLocale.set(tag, doc);
      const lowerTag = tag.toLowerCase();
      if (!byLowerLocale.has(lowerTag)) byLowerLocale.set(lowerTag, doc);
    }
  }
  for (const candidate of localeFallbackChain(locale)) {
    const exact = byLocale.get(candidate);
    if (exact) return exact;
    const found = byLowerLocale.get(candidate.toLowerCase());
    if (found) return found;
  }
  return defaultReadme ?? docs[0];
}

/** matchesChannelType checks an optional channelTypes filter against the current Channel's type. */
export function matchesChannelType(channelTypes: string[] | undefined, channelType: string | undefined): boolean {
  if (!channelTypes || channelTypes.length === 0) return true;
  return Boolean(channelType && channelTypes.includes(channelType));
}

export function pluginListQuery(management: boolean) {
  return queryOptions({
    queryKey: pluginKeys.list(management),
    queryFn: async () =>
      (await unwrap<Schemas["http.PluginListResp"]>(client.GET("/api/v1/plugins", { params: { query: { management } } })))?.items ?? [],
  });
}

export function pluginDetailQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.detail(packageName),
    staleTime: 0,
    queryFn: async () =>
      unwrap<Schemas["http.PluginDetailResp"]>(
        client.GET("/api/v1/plugins/{name}", { params: { path: { name: packageName } } }),
      ),
  });
}

export function pluginSettingsQuery() {
  return queryOptions({
    queryKey: pluginKeys.settings(),
    queryFn: async () =>
      unwrap<Schemas["http.PluginSettingsResp"]>(client.GET("/api/v1/plugin-settings")),
  });
}

/** Full /api/v1/views/plugins response including server sidebarOrder (available to both admins and eligible viewers). */
export function pluginViewCatalogFullQuery() {
  return queryOptions({
    queryKey: pluginKeys.viewCatalogFull(),
    queryFn: async () => {
      const res = await unwrap<Schemas["http.PluginViewCatalogResp"]>(client.GET("/api/v1/views/plugins"));
      return {
        items: (res?.items ?? []).map((item): VisiblePluginEntry => ({
          name: item.name,
          title: item.title,
          titles: item.titles,
          description: item.description,
          descriptions: item.descriptions,
          version: item.version,
          enabled: true,
          permissions: item.permissions,
          riskLevel: item.riskLevel,
          visibility: item.visibility,
          origin: item.origin,
          pinnedPages: item.pinnedPages,
          acceptedMounts: item.acceptedMounts,
          viewError: item.viewError,
          ui: item.ui,
        })),
        sidebarOrder: res?.sidebarOrder ?? [],
      };
    },
  });
}

/** Compact plugin view catalog for non-admin viewers; returns only workspace-visible enabled packages. */
export function pluginViewCatalogQuery() {
  return queryOptions({
    queryKey: pluginKeys.viewCatalog(),
    queryFn: async (): Promise<VisiblePluginEntry[]> => {
      const items = (await unwrap<Schemas["http.PluginViewCatalogResp"]>(client.GET("/api/v1/views/plugins")))?.items ?? [];
      return items
        .filter((item) => item.visibility === "workspace")
        .map((item) => ({
          name: item.name,
          title: item.title,
          titles: item.titles,
          description: item.description,
          descriptions: item.descriptions,
          version: item.version,
          enabled: true,
          permissions: item.permissions,
          riskLevel: item.riskLevel,
          visibility: item.visibility,
          origin: item.origin,
          pinnedPages: item.pinnedPages,
          acceptedMounts: item.acceptedMounts,
          viewError: item.viewError,
          ui: item.ui,
        }));
    },
  });
}

/** Role-aware plugin view catalog: admins use management list, eligible non-admins share /api/v1/views/plugins. */
export function useVisiblePluginCatalog(opts: { isAdmin: boolean; user?: Principal | null; enabled?: boolean }) {
  const enabled = opts.enabled ?? true;
  const allowNonAdmin = !opts.isAdmin && canAccessPluginViews(opts.user, false);
  const adminQuery = useQuery({
    ...pluginListQuery(true),
    enabled: enabled && opts.isAdmin,
  });
  const viewQuery = useQuery({
    ...pluginViewCatalogFullQuery(),
    enabled: enabled && allowNonAdmin,
    select: (data): VisiblePluginEntry[] =>
      data.items.filter((item) => item.visibility === "workspace"),
  });
  return opts.isAdmin ? adminQuery : viewQuery;
}

/** Reads sidebarOrder from /api/v1/views/plugins (works for both admin and eligible non-admin viewers). */
export function usePluginSidebarOrder(opts: { isAdmin: boolean; user?: Principal | null; enabled?: boolean }): string[] {
  const enabled = (opts.enabled ?? true) && canAccessPluginViews(opts.user, opts.isAdmin);
  const viewFullQuery = useQuery({
    ...pluginViewCatalogFullQuery(),
    enabled,
    retry: false,
  });
  const settingsQuery = useQuery({
    ...pluginSettingsQuery(),
    enabled: enabled && opts.isAdmin,
    retry: false,
  });
  if (viewFullQuery.data?.sidebarOrder && viewFullQuery.data.sidebarOrder.length > 0) {
    return viewFullQuery.data.sidebarOrder;
  }
  if (opts.isAdmin && settingsQuery.data?.sidebarOrder && settingsQuery.data.sidebarOrder.length > 0) {
    return settingsQuery.data.sidebarOrder;
  }
  return viewFullQuery.data?.sidebarOrder ?? settingsQuery.data?.sidebarOrder ?? [];
}

export function pluginViewConfigQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.viewConfig(packageName),
    staleTime: 0,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginViewConfigResp"]>(
        client.GET("/api/v1/views/plugin/{name}/config", { params: { path: { name: packageName } } }),
      ),
  });
}

/** usePluginEvents refreshes plugin caches whenever the server publishes plugin.changed or plugin.config_changed. */
export function usePluginEvents(enabled = true) {
  const queryClient = useQueryClient();
  useEvents((event) => {
    if (event.type === "plugin.changed") {
      refreshLive(queryClient, { queryKey: pluginKeys.all() });
      refreshLive(queryClient, { queryKey: pluginKeys.settings() });
      refreshLive(queryClient, { queryKey: pluginKeys.jobs() });
      refreshLive(queryClient, { queryKey: pluginKeys.services() });
      refreshLive(queryClient, { queryKey: pluginKeys.filesAll() });
    } else if (event.type === "plugin.config_changed") {
      refreshLive(queryClient, { queryKey: ["plugin-view-config"] });
      refreshLive(queryClient, { queryKey: ["plugin-config"] });
      refreshLive(queryClient, { queryKey: pluginKeys.all() });
    }
  }, undefined, enabled);
}

export function pluginJobsQuery() {
  return queryOptions({
    queryKey: pluginKeys.jobs(),
    queryFn: async () => (await unwrap<Schemas["http.PluginJobsResp"]>(client.GET("/api/v1/plugins/jobs"))).items ?? [],
  });
}

export function pluginServicesQuery() {
  return queryOptions({
    queryKey: pluginKeys.services(),
    queryFn: async () =>
      (await unwrap<Schemas["http.PluginServicesResp"]>(client.GET("/api/v1/plugin-services"))).items ?? [],
  });
}

export function pluginDocsQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.docs(packageName),
    staleTime: 0,
    queryFn: async () =>
      (await unwrap<Schemas["http.PluginDocsResp"]>(
        client.GET("/api/v1/plugins/{name}/docs", { params: { path: { name: packageName } } }),
      ))?.documents ?? [],
  });
}

export function pluginFilesQuery(packageName: string, path?: string, versionKey?: string) {
  return queryOptions({
    queryKey: pluginKeys.files(packageName, path, versionKey),
    staleTime: 30_000,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginFilesResp"]>(
        client.GET("/api/v1/plugins/{name}/files", {
          params: { path: { name: packageName }, ...(path ? { query: { path } } : {}) },
        }),
      ),
  });
}

export function pluginVersionsQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.versions(packageName),
    staleTime: 30_000,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginVersionsResp"]>(
        client.GET("/api/v1/plugins/{name}/versions", { params: { path: { name: packageName } } }),
      ),
  });
}

export function pluginRuntimeQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.runtime(packageName),
    staleTime: 0,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginRuntimeResp"]>(
        client.GET("/api/v1/plugins/{name}/runtime", { params: { path: { name: packageName } } }),
      ),
  });
}

export function pluginLogsQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.logs(packageName),
    staleTime: 0,
    retry: false,
    queryFn: async () =>
      (await unwrap<Schemas["http.PluginLogsResp"]>(
        client.GET("/api/v1/plugins/{name}/logs", { params: { path: { name: packageName } } }),
      ))?.items ?? [],
  });
}

export function pluginInUseQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.inUse(packageName),
    staleTime: 0,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginInUseResp"]>(
        client.GET("/api/v1/plugins/{name}/in-use", { params: { path: { name: packageName } } }),
      ),
  });
}

export function pluginConfigQuery(packageName: string) {
  return queryOptions({
    queryKey: pluginKeys.config(packageName),
    staleTime: 0,
    gcTime: 0,
    queryFn: async () =>
      unwrap<Schemas["http.PluginConfigResp"]>(
        client.GET("/api/v1/plugins/{name}/config", {
          params: { path: { name: packageName } },
        }),
      ),
  });
}

export function pluginBoardQuery(packageName: string, pageID: string) {
  return queryOptions({
    queryKey: pluginKeys.board(packageName, pageID),
    staleTime: 0,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginBoardResp"]>(
        client.GET("/api/v1/plugins/{name}/board/{pageID}", {
          params: { path: { name: packageName, pageID } },
        }),
      ),
  });
}

export function pluginCatalogQuery() {
  return queryOptions({
    queryKey: pluginKeys.catalog(),
    staleTime: 60_000,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.PluginCatalogResp"]>(client.GET("/api/v1/plugins/catalog")),
  });
}

export async function exportPluginBundle(packageName: string, format: "json" | "zip" | "tar.gz" = "tar.gz") {
  const res = await unwrap<Schemas["http.PluginExportResp"]>(
    client.POST("/api/v1/plugins/{name}/export", {
      params: { path: { name: packageName } },
      body: { format },
    }),
  );
  if (typeof window !== "undefined" && typeof Blob !== "undefined" && typeof URL.createObjectURL === "function") {
    let blob: Blob;
    const base64 = format === "tar.gz" ? res.archiveBase64 : format === "zip" ? (res.zipBase64 ?? res.archiveBase64) : undefined;
    if (base64) {
      const binary = atob(base64);
      const bytes = new Uint8Array(binary.length);
      for (let i = 0; i < binary.length; i += 1) bytes[i] = binary.charCodeAt(i);
      blob = new Blob([bytes], { type: format === "tar.gz" ? "application/gzip" : "application/zip" });
    } else {
      blob = new Blob([JSON.stringify(res.bundle, null, 2)], { type: "application/json" });
    }
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = res.filename;
    a.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return res;
}
