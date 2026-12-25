import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { toast } from "sonner";
import { client, errorMessage, unwrap, type Schemas } from "./api";
import { channelKeys } from "./channels";

/** Manageable local coding agent keys controlled by /api/v1/local-agents. */
export const MANAGEABLE_LOCAL_AGENTS = ["claude", "codex", "pi", "agy"] as const;

/** Manageable local coding agent Channel.type values (excludes retired historical types). */
export const MANAGEABLE_LOCAL_AGENT_CHANNEL_TYPES = ["claude-code", "codex", "pi", "antigravity"] as const;

/**
 * Canonical Channel.type values treated as local coding agents across chat rendering,
 * navigation, and directory guards — intentionally retains retired "opencode" so
 * historical OpenCode Channels never degrade into ordinary chat Channels.
 */
export const LOCAL_AGENT_CHANNEL_TYPES = ["claude-code", "codex", "opencode", "pi", "antigravity"] as const;

export type ManageableLocalAgent = (typeof MANAGEABLE_LOCAL_AGENTS)[number];
export type ManageableLocalAgentChannelType = (typeof MANAGEABLE_LOCAL_AGENT_CHANNEL_TYPES)[number];
export type LocalAgentChannelType = (typeof LOCAL_AGENT_CHANNEL_TYPES)[number];
export type LocalAgent = Schemas["http.LocalAgentResp"];
export type LocalAgentKind = LocalAgent["agent"];

/** isLocalAgentChannelType reports whether channelType is a local coding agent type (including retired opencode). */
export function isLocalAgentChannelType(channelType?: string): channelType is LocalAgentChannelType {
  return channelType !== undefined && (LOCAL_AGENT_CHANNEL_TYPES as readonly string[]).includes(channelType);
}

export const localAgentKeys = {
  all: () => ["local-agents"] as const,
};

/** localAgentsQuery fetches all manageable local coding agents and their runtime supervision state. */
export function localAgentsQuery() {
  return queryOptions({
    queryKey: localAgentKeys.all(),
    queryFn: () => unwrap<Schemas["http.LocalAgentsResp"]>(client.GET("/api/v1/local-agents")),
  });
}

/** setLocalAgentEnabled persists enablement and starts or stops one managed local coding agent collector. */
export function setLocalAgentEnabled(agent: LocalAgentKind, enabled: boolean) {
  return unwrap<LocalAgent>(client.PUT("/api/v1/local-agents/{agent}", {
    params: { path: { agent } },
    body: { enabled },
  }));
}

/** useLocalAgents polls while any enabled local agent is transitioning and refreshes the channel lists on state changes. */
export function useLocalAgents(enabled = true) {
  const queryClient = useQueryClient();
  const query = useQuery({
    ...localAgentsQuery(),
    enabled,
    refetchInterval: (q) => q.state.data?.items.some((item) => item.enabled && (item.processState === "starting" || item.processState === "restarting")) ? 1500 : false,
    refetchIntervalInBackground: false,
  });
  const signature = query.data?.items.map((item) => `${item.agent}:${item.enabled}:${item.online}:${item.processState}`).join("|") ?? "";
  useEffect(() => {
    if (!signature) return;
    void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
    void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
  }, [queryClient, signature]);
  return query;
}

/** useToggleLocalAgent mutates one local coding agent's enabled state and synchronizes cached agent and channel lists. */
export function useToggleLocalAgent() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ agent, enabled }: { agent: LocalAgentKind; enabled: boolean }) => setLocalAgentEnabled(agent, enabled),
    onSuccess: (updated) => {
      queryClient.setQueryData<Schemas["http.LocalAgentsResp"]>(localAgentKeys.all(), (previous) => {
        if (!previous) return { items: [updated] };
        return { items: previous.items.map((item) => item.agent === updated.agent ? updated : item) };
      });
      void queryClient.invalidateQueries({ queryKey: channelKeys.all() });
      void queryClient.invalidateQueries({ queryKey: channelKeys.sidebar() });
    },
    onError: (error) => {
      toast.error(errorMessage(error));
      void queryClient.invalidateQueries({ queryKey: localAgentKeys.all() });
    },
  });
}
