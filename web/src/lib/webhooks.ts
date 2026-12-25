import { useQueries } from "@tanstack/react-query";
import { useMemo } from "react";
import { client, unwrap, type Page as ListPage, type Session, type Webhook } from "./api";
import { compact } from "./query";
import { sessionKey, type ScopeLabelLookup } from "./scope-labels";
import { webhooksText } from "@/locales/webhooks";

export const webhooksKey = ["webhooks"] as const;

export function webhookHost(url?: string): string {
  if (!url) return "";
  try {
    return new URL(url).host;
  } catch {
    return url.replace(/^https?:\/\//i, "").split("/")[0] || url;
  }
}

export function webhookName(webhook?: Pick<Webhook, "name" | "url">): string {
  if (webhook?.name?.trim()) return webhook.name.trim();
  return webhookHost(webhook?.url) || webhooksText.webhooks;
}

export function resolveWebhookSessionLabel(
  webhook: Pick<Webhook, "sessionNames"> | undefined,
  channelID: string,
  sessionID: string,
  lookupLabel: ScopeLabelLookup,
  fallbackNames?: ReadonlyMap<string, string>,
): string {
  const key = `${channelID}:${sessionID}`;
  const serverName = webhook?.sessionNames?.[key]?.trim();
  if (serverName) return serverName;
  const cached = lookupLabel(sessionKey(channelID, sessionID));
  if (typeof cached === "string" && cached.trim()) return cached.trim();
  const fetched = fallbackNames?.get(key)?.trim();
  if (fetched) return fetched;
  return sessionID;
}

export function useUnresolvedScopeSessionNames(
  webhooks: ReadonlyArray<Pick<Webhook, "scope" | "sessionNames">>,
  knownChannelIDs: ReadonlySet<string>,
  lookupLabel: ScopeLabelLookup,
): ReadonlyMap<string, string> {
  const unresolvedChannelIDs = useMemo(() => {
    const ids = new Set<string>();
    for (const w of webhooks) {
      for (const r of w.scope?.channels ?? []) {
        if (!r.channelID || !r.sessionIDs?.length || !knownChannelIDs.has(r.channelID)) continue;
        for (const sid of r.sessionIDs) {
          const serverName = w.sessionNames?.[`${r.channelID}:${sid}`]?.trim();
          if (serverName) continue;
          const cached = lookupLabel(sessionKey(r.channelID, sid));
          if (typeof cached === "string" && cached.trim()) continue;
          ids.add(r.channelID);
          break;
        }
      }
    }
    return [...ids].sort();
  }, [knownChannelIDs, lookupLabel, webhooks]);

  const queries = useQueries({
    queries: unresolvedChannelIDs.map((channelID) => ({
      queryKey: ["webhook-scope-sessions", channelID],
      queryFn: async () => {
        try {
          const page = await unwrap<ListPage<Session>>(
            client.GET("/api/v1/channels/{channelID}/sessions", {
              params: { path: { channelID }, query: compact({ limit: 100 }) },
            }),
          );
          return page.items ?? [];
        } catch {
          return [] as Session[];
        }
      },
      staleTime: 60_000,
    })),
  });

  const resolved = new Map<string, string>();
  unresolvedChannelIDs.forEach((channelID, idx) => {
    for (const item of queries[idx]?.data ?? []) {
      if (item.id && item.name?.trim()) {
        resolved.set(`${channelID}:${item.id}`, item.name.trim());
      }
    }
  });
  return resolved;
}
