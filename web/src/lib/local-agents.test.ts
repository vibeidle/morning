// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { client } from "./api";
import {
  isLocalAgentChannelType,
  LOCAL_AGENT_CHANNEL_TYPES,
  localAgentsQuery,
  MANAGEABLE_LOCAL_AGENT_CHANNEL_TYPES,
  MANAGEABLE_LOCAL_AGENTS,
  setLocalAgentEnabled,
} from "./local-agents";

afterEach(() => {
  vi.restoreAllMocks();
});

it("splits manageable local agents from local agent channel types while retaining retired opencode", () => {
  expect(MANAGEABLE_LOCAL_AGENTS).toEqual(["claude", "codex", "pi", "agy"]);
  expect(MANAGEABLE_LOCAL_AGENT_CHANNEL_TYPES).toEqual(["claude-code", "codex", "pi", "antigravity"]);
  expect(LOCAL_AGENT_CHANNEL_TYPES).toEqual(["claude-code", "codex", "opencode", "pi", "antigravity"]);

  expect(isLocalAgentChannelType("claude-code")).toBe(true);
  expect(isLocalAgentChannelType("codex")).toBe(true);
  expect(isLocalAgentChannelType("opencode")).toBe(true);
  expect(isLocalAgentChannelType("pi")).toBe(true);
  expect(isLocalAgentChannelType("antigravity")).toBe(true);
  expect(isLocalAgentChannelType("morning-cli")).toBe(false);
  expect(isLocalAgentChannelType("discord")).toBe(false);
  expect(isLocalAgentChannelType(undefined)).toBe(false);
});

it("fetches local agents and updates one agent through typed endpoints", async () => {
  const item = {
    agent: "claude" as const,
    channelType: "claude-code" as const,
    title: "Claude Code",
    supported: true,
    available: true,
    sourcePath: "/home/dev/.claude",
    enabled: true,
    channelID: "ch_1",
    online: false,
    processState: "starting" as const,
  };
  const get = vi.spyOn(client, "GET").mockResolvedValue({ data: { code: "ok", data: { items: [item] } }, response: new Response(null) } as never);
  const put = vi.spyOn(client, "PUT").mockResolvedValue({ data: { code: "ok", data: item }, response: new Response(null) } as never);

  const list = await localAgentsQuery().queryFn!({} as never);
  expect(get).toHaveBeenCalledWith("/api/v1/local-agents");
  expect(list.items).toEqual([item]);

  const updated = await setLocalAgentEnabled("claude", true);
  expect(put).toHaveBeenCalledWith("/api/v1/local-agents/{agent}", { params: { path: { agent: "claude" } }, body: { enabled: true } });
  expect(updated).toEqual(item);
});
