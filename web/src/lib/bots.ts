import { useQuery, useQueryClient } from "@tanstack/react-query";
import { client, unwrap, type Schemas } from "./api";
import { useEvents } from "./events";
import { refreshLive } from "./live-cache";
import { formatPromptPlainText } from "./prompt-mentions";
import { missingResource, readNode, type WorkspaceNode } from "./workspace";

export type Bot = Schemas["http.BotResp"];
export type BotsResp = Schemas["http.BotsResp"];
export type CreateBotReq = Schemas["http.CreateBotReq"];
export type UpdateBotReq = Schemas["http.UpdateBotReq"];
export type BotDisableResp = Schemas["http.BotDisableResp"];
export type BotEnableResp = Schemas["http.BotEnableResp"];
export type BotReferenceConflict = Schemas["http.BotReferenceConflictResp"];

export const botKeys = {
  all: () => ["bots"] as const,
  list: (enabled?: boolean) => ["bots", "list", enabled === undefined ? "all" : String(enabled)] as const,
  detail: (botID: string) => ["bots", "detail", botID] as const,
  soul: (path: string) => ["bots", "soul", path] as const,
  subtree: (path: string) => ["bots", "subtree", path] as const,
};

export function useBots(enabled = true, enabledFilter?: boolean) {
  return useQuery({
    queryKey: botKeys.list(enabledFilter),
    enabled,
    staleTime: 20_000,
    queryFn: async () => {
      const resp = await unwrap<BotsResp>(
        client.GET("/api/v1/bots", {
          params: {
            query: enabledFilter === undefined ? {} : { enabled: enabledFilter },
          },
        }),
      );
      return resp.items ?? [];
    },
  });
}

export function useBot(botID: string | undefined, enabled = true) {
  return useQuery({
    queryKey: botKeys.detail(botID ?? ""),
    enabled: enabled && Boolean(botID),
    staleTime: 15_000,
    queryFn: () =>
      unwrap<Bot>(
        client.GET("/api/v1/bots/{botID}", {
          params: { path: { botID: botID! } },
        }),
      ),
  });
}

/** useBotsLive refreshes bot queries on bot.updated events and stream reconnects. */
export function useBotsLive(enabled = true) {
  const queryClient = useQueryClient();
  const refresh = () => {
    if (!enabled) return;
    refreshLive(queryClient, { queryKey: botKeys.all() });
  };
  useEvents((event) => {
    if (!enabled) return;
    if (event.type === "bot.updated") {
      refresh();
    }
  }, refresh);
}

export type BotSoulResult = {
  missing: boolean;
  node: WorkspaceNode | null;
  content: string;
  etag: string;
};

export async function fetchBotSoul(path: string): Promise<BotSoulResult> {
  try {
    const node = await readNode({ path });
    return {
      missing: false,
      node,
      content: node.content ?? "",
      etag: node.etag ?? "",
    };
  } catch (err) {
    if (missingResource(err)) {
      return { missing: true, node: null, content: "", etag: "" };
    }
    throw err;
  }
}

export function useBotSoul(path: string | undefined, enabled = true) {
  return useQuery<BotSoulResult>({
    queryKey: botKeys.soul(path ?? ""),
    enabled: enabled && Boolean(path),
    staleTime: 60_000,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnMount: false,
    queryFn: () => fetchBotSoul(path!),
  });
}

export function botLibraryDir(bot: Pick<Bot, "slug" | "soulPath">): string {
  const path = bot.soulPath?.trim();
  if (path && path.startsWith("/")) {
    const idx = path.lastIndexOf("/");
    if (idx > 0) return path.slice(0, idx);
  }
  return `/bots/${bot.slug}`;
}

export function botSoulPath(bot: Pick<Bot, "slug" | "soulPath">): string {
  const path = bot.soulPath?.trim();
  return path && path.startsWith("/") ? path : `/bots/${bot.slug}/SOUL`;
}

export function formatBotSoulDisplayPath(soulPath: string): string {
  const cleaned = soulPath.trim().replace(/^\/+/, "");
  if (!cleaned) return "";
  return cleaned.split("/").filter(Boolean).join(" / ");
}

export const MAX_BOT_NAME_RUNES = 64;

export function matchesBotSearch(bot: Pick<Bot, "name" | "description">, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return (
    bot.name.toLowerCase().includes(q) ||
    formatPromptPlainText(bot.description ?? "").toLowerCase().includes(q)
  );
}

const BOT_AVATAR_TONES = [
  "bg-option-6-bg text-option-6-fg border-option-6-fg/25",
  "bg-success-soft text-success border-success/30",
  "bg-warning-soft text-warning border-warning/30",
  "bg-option-7-bg text-option-7-fg border-option-7-fg/25",
  "bg-option-8-bg text-option-8-fg border-option-8-fg/25",
  "bg-muted text-foreground border-border",
] as const;

export function botAvatarTone(name?: string): string {
  const trimmed = (name ?? "").trim();
  if (!trimmed) return BOT_AVATAR_TONES[BOT_AVATAR_TONES.length - 1];
  let sum = 0;
  for (let i = 0; i < trimmed.length; i++) {
    sum += trimmed.charCodeAt(i);
  }
  return BOT_AVATAR_TONES[sum % BOT_AVATAR_TONES.length];
}

export function botInitials(name?: string, slug?: string): string {
  const text = (name || slug || "B").trim();
  return Array.from(text)[0]?.toUpperCase() ?? "B";
}
