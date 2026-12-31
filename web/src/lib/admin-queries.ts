import { queryOptions } from "@tanstack/react-query";
import { client, unwrap, type APIKey, type Page as ListPage, type Schemas } from "./api";
import { compact, readAllPages } from "./query";

type Settings = Schemas["http.SettingsResp"];

export const adminKeys = {
  apiKeys: () => ["admin", "apikeys"] as const,
  apiKeyDetail: (id: string) => ["admin", "apikey", id] as const,
  apiKeysSummary: () => ["admin", "apikeys-summary"] as const,
  storages: () => ["admin", "storages"] as const,
  storageSettings: () => ["admin", "storage-settings"] as const,
  settings: () => ["admin", "settings"] as const,
  lanSharing: () => ["admin", "lan-sharing"] as const,
  mcpSkill: () => ["admin", "mcp-skill"] as const,
  desktopBrowserAddress: () => ["desktop", "browser-address"] as const,
  desktopUpdateState: () => ["desktop", "update-state"] as const,
};

export function adminStoragesQuery() {
  return queryOptions({
    queryKey: adminKeys.storages(),
    queryFn: () => unwrap<Schemas["http.StoragesResp"]>(client.GET("/api/v1/storages")),
    staleTime: 0,
  });
}

export function adminSettingsQuery() {
  return queryOptions({
    queryKey: adminKeys.settings(),
    queryFn: () => unwrap<Settings>(client.GET("/api/v1/system-settings")),
    staleTime: 0,
  });
}

export function adminLANSharingQuery(initial: Schemas["http.LANSharingResp"]) {
  return queryOptions({
    queryKey: adminKeys.lanSharing(),
    queryFn: () => unwrap<Schemas["http.LANSharingResp"]>(client.GET("/api/v1/lan-sharing")),
    initialData: initial,
  });
}

export function adminMCPSkillQuery() {
  return queryOptions({
    queryKey: adminKeys.mcpSkill(),
    queryFn: () => unwrap<Schemas["http.MCPSkillResp"]>(client.GET("/api/v1/mcp/skill")),
    staleTime: Infinity,
  });
}

/** adminAPIKeysSummaryQuery walks all cursor pages into an isolated cache key so summary counts stay exact past 100 keys without colliding with infinite queries. */
export function adminAPIKeysSummaryQuery() {
  return queryOptions({
    queryKey: adminKeys.apiKeysSummary(),
    queryFn: () =>
      readAllPages<APIKey>((after) =>
        unwrap<ListPage<APIKey>>(
          client.GET("/api/v1/apikeys", { params: { query: compact({ after, limit: 100 }) as never } }),
        ),
      ),
  });
}
