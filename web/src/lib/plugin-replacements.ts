import { type QueryClient, useQuery } from "@tanstack/react-query";
import { client, unwrap, type Schemas } from "@/lib/api";
import { localizePluginTitle, pluginKeys, pluginSettingsQuery } from "@/lib/plugins";

export const HOST_ROUTE_REPLACE_PATTERN = /^(?:channel:[a-z0-9][a-z0-9_-]{0,63}|entities|workspace)$/;
export const NATIVE_REPLACEMENT_SENTINEL = "$native";

export type ReplacementOrderMap = Record<string, string[]>;

export function isNativeReplacementSelected(target: string, orderMap?: ReplacementOrderMap): boolean {
  return orderMap?.[target]?.[0] === NATIVE_REPLACEMENT_SENTINEL;
}

export interface PluginReplacementCandidate {
  target: string;
  key: string;
  pluginName: string;
  pageID: string;
  digest: string;
  title: string;
  ownPageIDs: string[];
  keepAlive: boolean;
}

export function isValidReplacementTarget(target: string | undefined): target is string {
  return Boolean(target && HOST_ROUTE_REPLACE_PATTERN.test(target));
}

/** Reads server-persisted replacementOrder from GET /api/v1/plugin-settings. */
export function useServerReplacementOrder(enabled: boolean): {
  orderMap: ReplacementOrderMap;
  isReady: boolean;
} {
  const query = useQuery({
    ...pluginSettingsQuery(),
    enabled,
    retry: false,
  });
  return {
    orderMap: query.data?.replacementOrder ?? {},
    isReady: !enabled || query.isFetched || query.isError,
  };
}

/** Updates a single replacement target's plugin precedence order on the server (pass null to delete the target override). */
export async function patchReplacementOrder(
  queryClient: QueryClient,
  target: string,
  orderedPluginNames: string[] | null,
): Promise<Schemas["http.PluginSettingsResp"]> {
  const payload: Record<string, unknown> = {
    replacementOrder: {
      [target]: orderedPluginNames === null
        ? null
        : Array.from(new Set(orderedPluginNames.map((n) => n.trim()).filter(Boolean))),
    },
  };
  const updated = await unwrap<Schemas["http.PluginSettingsResp"]>(
    client.PATCH("/api/v1/plugin-settings", { body: payload }),
  );
  queryClient.setQueryData(pluginKeys.settings(), updated);
  return updated;
}

/**
 * listReplacementCandidates returns enabled plugin pages targeting `target` in effective precedence order.
 * Non-administrators ALWAYS receive an empty array.
 * Supports both server plugin-name entries ("my-plugin") and legacy "my-plugin/pageID" entries.
 */
export function listReplacementCandidates(
  plugins: readonly Schemas["http.PluginResp"][] | undefined,
  target: string,
  locale: string,
  isAdmin: boolean,
  orderMap?: ReplacementOrderMap,
): PluginReplacementCandidate[] {
  if (!isAdmin || !plugins || !isValidReplacementTarget(target)) return [];
  const candidates: PluginReplacementCandidate[] = [];
  for (const pkg of plugins) {
    if (!pkg.enabled || !pkg.ui?.digest || !pkg.ui.pages?.length) continue;
    const ownPageIDs = pkg.ui.pages.map((p) => p.id);
    for (const page of pkg.ui.pages) {
      if (page.replaces !== target) continue;
      candidates.push({
        target,
        key: `${pkg.name}/${page.id}`,
        pluginName: pkg.name,
        pageID: page.id,
        digest: pkg.ui.digest,
        title: localizePluginTitle(page.title, page.titles, locale),
        ownPageIDs,
        keepAlive: Boolean(page.keepAlive),
      });
    }
  }
  const explicitOrder = orderMap?.[target] ?? [];
  const rank = new Map<string, number>();
  explicitOrder.forEach((entry, idx) => {
    if (!rank.has(entry)) rank.set(entry, idx);
  });
  const rankOf = (c: PluginReplacementCandidate): number | undefined =>
    rank.get(c.pluginName) ?? rank.get(c.key);
  candidates.sort((a, b) => {
    const rankA = rankOf(a);
    const rankB = rankOf(b);
    if (rankA !== undefined && rankB !== undefined) return rankA - rankB;
    if (rankA !== undefined) return -1;
    if (rankB !== undefined) return 1;
    return a.pluginName.localeCompare(b.pluginName) || a.pageID.localeCompare(b.pageID);
  });
  return candidates;
}

/**
 * resolveReplacement returns the single active replacement page for `target`, or null for non-admins,
 * explicit native Morning selection (`["native"]`), or no match.
 */
export function resolveReplacement(
  plugins: readonly Schemas["http.PluginResp"][] | undefined,
  target: string,
  locale: string,
  isAdmin: boolean,
  orderMap?: ReplacementOrderMap,
): PluginReplacementCandidate | null {
  if (!isAdmin || isNativeReplacementSelected(target, orderMap)) return null;
  const candidates = listReplacementCandidates(plugins, target, locale, isAdmin, orderMap);
  return candidates[0] ?? null;
}

/**
 * groupAllReplacementCandidates collects every replaced route target across enabled plugins for management ordering.
 */
export function groupAllReplacementCandidates(
  plugins: readonly Schemas["http.PluginResp"][] | undefined,
  locale: string,
  isAdmin: boolean,
  orderMap?: ReplacementOrderMap,
): Array<{ target: string; candidates: PluginReplacementCandidate[] }> {
  if (!isAdmin || !plugins) return [];
  const targets = new Set<string>();
  for (const pkg of plugins) {
    if (!pkg.enabled || !pkg.ui?.digest || !pkg.ui.pages?.length) continue;
    for (const page of pkg.ui.pages) {
      if (isValidReplacementTarget(page.replaces)) {
        targets.add(page.replaces);
      }
    }
  }
  return Array.from(targets)
    .sort()
    .map((target) => ({
      target,
      candidates: listReplacementCandidates(plugins, target, locale, isAdmin, orderMap),
    }));
}
