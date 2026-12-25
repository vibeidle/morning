// @vitest-environment jsdom
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { type Channel } from "./api";
import { channelKey, channelLabel, channelNavMode, channelsKey, deriveChannelTraits, deriveChannelView, useChannelsLive } from "./channels";
import { events, type CloudEvent } from "./events";

const listeners = new Set<(event: CloudEvent) => void>();
const opens = new Set<() => void>();
const source = { online: false };

const row = () => ({ id: "ch_1", type: "example", name: "工作号", accountID: "account", online: source.online });

/** Probe mounts the shared entry next to the two queries that carry the online flag. */
function Probe() {
  useChannelsLive();
  const list = useQuery({
    queryKey: channelsKey,
    queryFn: async () => {
      return [row()];
    },
  });
  const detail = useQuery({
    queryKey: channelKey("ch_1"),
    queryFn: async () => {
      return row();
    },
  });
  return <p>{`${list.data?.[0]?.online ? "online" : "offline"} / ${detail.data?.online ? "online" : "offline"}`}</p>;
}

beforeEach(() => {
  source.online = false;
  listeners.clear();
  opens.clear();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation((fn) => {
    opens.add(fn);
    return () => {
      opens.delete(fn);
    };
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("refreshes the channel list and the detail entry on channel.status and after a socket open", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], {kind:"apikey", admin:true, apiKeyID:"key_admin"});
  render(
    <QueryClientProvider client={queryClient}>
      <Probe />
    </QueryClientProvider>,
  );
  await waitFor(() => expect(screen.getByText("offline / offline")).toBeTruthy());

  source.online = true;
  await act(async () => listeners.forEach((fn) => fn({ id: "status-1", source: "/channels/ch_1", type: "channel.status", data: { online: true } })));
  await waitFor(() => expect(screen.getByText("online / online")).toBeTruthy());

  source.online = false;
  await act(async () => opens.forEach((fn) => fn()));
  await waitFor(() => expect(screen.getByText("offline / offline")).toBeTruthy());
  queryClient.clear();
});

it("refreshes cached contacts and groups on directory.updated", async () => {
  let contactsFetches = 0;
  let groupsFetches = 0;
  function DirectoryProbe() {
    useChannelsLive();
    const contacts = useQuery({
      queryKey: ["contacts", "ch_1", ""],
      queryFn: async () => {
        contactsFetches += 1;
        return [{ id: `c_${contactsFetches}` }];
      },
    });
    const groups = useQuery({
      queryKey: ["groups", "ch_1", ""],
      queryFn: async () => {
        groupsFetches += 1;
        return [{ id: `g_${groupsFetches}` }];
      },
    });
    return <p>{`${contacts.data?.[0]?.id ?? ""} / ${groups.data?.[0]?.id ?? ""}`}</p>;
  }

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["me"], { kind: "apikey", admin: true, apiKeyID: "key_admin" });
  render(
    <QueryClientProvider client={queryClient}>
      <DirectoryProbe />
    </QueryClientProvider>,
  );
  await waitFor(() => expect(screen.getByText("c_1 / g_1")).toBeTruthy());

  await act(async () =>
    listeners.forEach((fn) =>
      fn({
        id: "dir-1",
        source: "/channels/ch_1",
        type: "directory.updated",
        data: { full: true, contacts: 10, groups: 2 },
      }),
    ),
  );
  await waitFor(() => expect(screen.getByText("c_2 / g_2")).toBeTruthy());
  queryClient.clear();
});

it("shows alias before owner name and displays the source nickname alongside", () => {
 const channel = { id: "ch_fixture", morningID: "mo_fixture", type: "fixture", name: "alice", alias: "bj", displayName: "Robert", comment: "private note" };
 expect(channelLabel(channel)).toBe("bj · Robert");
 expect(channelLabel({ ...channel, alias: "" })).toBe("alice · Robert");
 expect(channelLabel({ ...channel, alias: "", displayName: "alice" })).toBe("alice");
 const unnamed = { ...channel, alias: "", name: "", accountID: "source-account" };
 expect(channelLabel(unnamed, "聊天")).toBe("Robert");
 expect(channelLabel({ ...unnamed, displayName: "" }, "聊天")).toBe("聊天");
 expect(channelLabel({ ...unnamed, displayName: "" })).toBe("source-account");
});

it("uses a human display name instead of a raw account or channel identifier", () => {
 const base = { id: "ch_1", morningID: "mo_1", type: "fixture", name: "dc_slug", accountID: "dc_slug", displayName: "Alice" };
 expect(channelLabel(base)).toBe("Alice");
 expect(channelLabel({ ...base, name: "ch_1" })).toBe("Alice");
 expect(channelLabel({ ...base, alias: "Work" })).toBe("Work · Alice");
 expect(channelLabel({ ...base, name: "Business", alias: "" })).toBe("Business · Alice");
});

it("derives Channel traits strictly from exact standard tool names and local backup state", () => {
  const onlineToolOnly = { id: "ch_rpa", morningID: "mo_1", type: "rpa", online: true, messageBackupEnabled: false };
  expect(deriveChannelTraits(onlineToolOnly, {
    online: true,
    items: [
      { name: "channel.info", readOnly: true },
      { name: "rpa.session.list_fake", readOnly: true },
      { name: "my.sync.pull", readOnly: true },
      { name: "custom.contact.get", readOnly: true },
    ],
  }, true)).toEqual({
    toolsResolved: true,
    hasSessionList: false,
    hasMessageList: false,
    hasMessageSend: false,
    hasSyncPull: false,
    hasContactGet: false,
    hasGroupGet: false,
    hasBackup: false,
    hasSessions: false,
    hasMessages: false,
    hasDirectory: false,
    hasSync: false,
    supportsBackup: false,
  });

  expect(deriveChannelTraits(onlineToolOnly, {
    online: true,
    items: [
      { name: "session.list", readOnly: true },
      { name: "message.list", readOnly: true },
      { name: "message.send", readOnly: false },
      { name: "sync.pull", readOnly: true },
      { name: "contact.get", readOnly: true },
      { name: "group.get", readOnly: true },
    ],
  }, true)).toMatchObject({
    toolsResolved: true,
    hasSessions: true,
    hasDirectory: true,
    hasSync: true,
    supportsBackup: true,
    hasMessageSend: true,
  });

  expect(deriveChannelTraits({ ...onlineToolOnly, online: false, messageBackupEnabled: true }, undefined, false)).toMatchObject({
    toolsResolved: true,
    hasBackup: true,
    hasSessions: true,
    hasMessages: true,
    supportsBackup: true,
    hasDirectory: false,
    hasSync: false,
  });

  expect(deriveChannelTraits({ ...onlineToolOnly, online: true, messageBackupEnabled: true, messageBackup: { sessions: 2, messageCount: 10 } }, {
    online: true,
    items: [{ name: "channel.info", readOnly: true }, { name: "rpa.click", readOnly: false }],
  }, true)).toMatchObject({
    toolsResolved: true,
    hasBackup: true,
    hasSessionList: false,
    hasMessageList: false,
    hasSessions: false,
    hasMessages: false,
    supportsBackup: true,
  });

  expect(deriveChannelTraits(onlineToolOnly, { online: true, items: [{ name: "session.list" }], toolsError: "invalid" }, true)).toMatchObject({
    hasSessions: false,
    hasDirectory: false,
  });
});

it("resolves S1 to S2 when online /tools settles with an error while keeping declared tools false", () => {
  const onlineChannel = { id: "ch_err", morningID: "mo_1", type: "discord", online: true, messageBackupEnabled: false };
  const pendingTraits = deriveChannelTraits(onlineChannel, undefined, false);
  expect(pendingTraits).toMatchObject({ toolsResolved: false, hasDirectory: false, hasSessions: false });
  expect(deriveChannelView(onlineChannel, pendingTraits)).toMatchObject({
    surface: "builtin",
    directoryPending: true,
    sessionList: "pending",
    showSubnav: false,
  });

  const erroredTraits = deriveChannelTraits(onlineChannel, undefined, false, true);
  expect(erroredTraits).toMatchObject({
    toolsResolved: true,
    hasDirectory: false,
    hasSessions: false,
    hasContactGet: false,
    hasGroupGet: false,
  });
  expect(deriveChannelView(onlineChannel, erroredTraits)).toMatchObject({
    surface: "builtin",
    directoryPending: false,
    sessionList: "hidden",
    showSubnav: false,
    modes: [],
  });
});

it("returns a discriminated custom surface immediately for external Channels declaring ui.manifest.ui", () => {
  const customExternal: Channel = {
    id: "ch_dc",
    morningID: "mo_1",
    type: "discord",
    online: true,
    uiManifest: {
      ui: {
        document: "media://ch_dc/index.html",
        sha256: "a".repeat(64),
        bridge: 1,
        title: "Discord",
      },
    },
  };
  const pendingTraits = deriveChannelTraits(customExternal, undefined, false);
  const resolvedTraits = deriveChannelTraits(customExternal, {
    online: true,
    items: [
      { name: "session.list", readOnly: true },
      { name: "message.list", readOnly: true },
      { name: "sync.pull", readOnly: true },
      { name: "contact.get", readOnly: true },
      { name: "group.get", readOnly: true },
    ],
  }, true);

  const pendingView = deriveChannelView(customExternal, pendingTraits);
  const resolvedView = deriveChannelView(customExternal, resolvedTraits);
  expect(pendingView).toEqual({ surface: "custom", pending: false, hasCustomOverview: true });
  expect(resolvedView).toEqual({ surface: "custom", pending: false, hasCustomOverview: true });
  expect("modes" in resolvedView).toBe(false);
  expect("showSubnav" in resolvedView).toBe(false);
  expect("showSwitcher" in resolvedView).toBe(false);
  expect(channelNavMode("/channels/ch_dc", { tab: "directory" }, resolvedView)).toBe("sessions");

  const localCodexWithManifest = {
    ...customExternal,
    id: "ch_codex",
    type: "codex",
  };
  const codexView = deriveChannelView(localCodexWithManifest, resolvedTraits);
  expect(codexView).toMatchObject({
    surface: "builtin",
    hasCustomOverview: false,
    showSubnav: true,
    modes: ["sessions", "directory"],
  });

  const fallbackExternal = { id: "ch_fallback", morningID: "mo_1", type: "discord", online: true };
  const fallbackView = deriveChannelView(fallbackExternal, resolvedTraits);
  expect(fallbackView).toMatchObject({
    surface: "builtin",
    pending: false,
    sessionList: "visible",
    modes: ["sessions", "directory"],
    showSubnav: true,
    showSwitcher: true,
    hasCustomOverview: false,
    directoryPending: false,
  });
});

it("M11: opens read-only sessions/messages for offline remote channel with owner backup, and hides when owner offline or disconnected", () => {
  const remoteOfflineWithBackup: Channel = {
    id: "ch_rem_bk",
    morningID: "mo_mac",
    remote: true,
    type: "discord",
    name: "Mac Discord",
    online: false,
    messageBackupEnabled: false,
    hasOwnerBackup: true,
    historyReadable: true,
    source: {
      ownerMorningID: "mo_mac",
      ownerMorningName: "Mac Studio",
      hops: 1,
      connectionState: "channel_offline",
      historyReadable: true,
    },
  };
  const backupTraits = deriveChannelTraits(remoteOfflineWithBackup);
  expect(backupTraits.hasSessions).toBe(true);
  expect(backupTraits.hasMessages).toBe(true);
  expect(backupTraits.hasMessageSend).toBe(false);
  expect(deriveChannelView(remoteOfflineWithBackup, backupTraits)).toMatchObject({
    surface: "builtin",
    sessionList: "visible",
    modes: ["sessions"],
  });

  const remoteDisconnected: Channel = {
    ...remoteOfflineWithBackup,
    historyReadable: false,
    source: {
      ownerMorningID: "mo_mac",
      ownerMorningName: "Mac Studio",
      hops: 1,
      connectionState: "disconnected",
      historyReadable: false,
    },
  };
  const discTraits = deriveChannelTraits(remoteDisconnected);
  expect(discTraits.hasSessions).toBe(false);
  expect(discTraits.hasMessages).toBe(false);
  expect(deriveChannelView(remoteDisconnected, discTraits)).toMatchObject({
    surface: "builtin",
    sessionList: "hidden",
    modes: [],
  });
});
