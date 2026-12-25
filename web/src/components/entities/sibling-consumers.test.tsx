// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GroupMemberList } from "@/components/channel/directory-profiles";
import { ComposerAutocompleteMenu, type AutocompleteItem } from "@/components/composer-autocomplete";
import { EntityPicker } from "@/components/entity-picker";
import { IdentityPicker } from "@/components/table/references";
import { client } from "@/lib/api";
import { entitiesText } from "@/locales/entities";
import { chooseLocale } from "@/locales/locale-state";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = ((media: string) => ({
    matches: true,
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Wave D sibling consumers pinyin & account-level semantics", () => {
  it("EntityPicker explicitly passes collapsePersons=false and renders pinyin MatchBadge", async () => {
    const dirQueries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: Record<string, unknown> } },
    ) => {
      if (path === "/api/v1/channels") {
        return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
      }
      if (path === "/api/v1/directory") {
        dirQueries.push(opts?.params?.query ?? {});
        return ok({
          items: [
            {
              identityURI: "morning://channels/ch_dc/contacts/alice",
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "alice",
              name: "林疏影",
              matchField: "displayName",
              matchKind: "initials",
              matchValue: "林疏影",
            },
          ],
          pagination: { has_more_after: false },
          coverage: { excludedChannels: [] },
        });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <EntityPicker onPick={() => {}} onClose={() => {}} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("林疏影")).toBeTruthy();
    expect(screen.getByText(entitiesText.matchInitials)).toBeTruthy();
    expect(dirQueries.some((q) => q.collapsePersons === false && q.kind === "contact")).toBe(true);
  });

  it("ComposerAutocompleteMenu highlights pinyin match provenance on directory items", () => {
    const items: AutocompleteItem[] = [
      {
        kind: "directory",
        key: "dir:alice",
        mentionKind: "contact",
        channelID: "ch_dc",
        sourceID: "alice",
        item: {
          identityURI: "morning://channels/ch_dc/contacts/alice",
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "alice",
          name: "林疏影",
          matchField: "displayName",
          matchKind: "pinyin",
          matchValue: "林疏影",
        },
      },
    ];

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <ComposerAutocompleteMenu
          listboxID="test-list"
          mode="@"
          status="results"
          directoryItems={items}
          libraryItems={[]}
          skillItems={[]}
          flatItems={items}
          activeIndex={0}
          onHoverIndex={() => {}}
          onSelect={() => {}}
        />
      </QueryClientProvider>,
    );

    expect(screen.getByText("林疏影")).toBeTruthy();
    expect(screen.getByText(entitiesText.matchPinyin)).toBeTruthy();
  });

  it("IdentityPicker displays MatchBadge for pinyin hits", async () => {
    vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
      if (path === "/api/v1/directory") {
        return ok({
          items: [
            {
              identityURI: "morning://channels/ch_dc/contacts/alice",
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "alice",
              name: "林疏影",
              matchField: "company",
              matchKind: "initials",
              matchValue: "星海数据",
            },
          ],
          pagination: { has_more_after: false },
          coverage: { excludedChannels: [] },
        });
      }
      return ok({ items: [] });
    }) as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <IdentityPicker
          field={{ id: "fld_1", name: "负责人", kind: "identity", config: {} } as never}
          query="xhsj"
          selected={[]}
          inputRef={null}
          search={() => {}}
          choose={() => {}}
          removeLast={() => {}}
          commit={() => {}}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("林疏影")).toBeTruthy();
    expect(screen.getByText(`${entitiesText.matchFieldCompany} · ${entitiesText.matchInitials}`)).toBeTruthy();
  });

  it("GroupMemberList forwards server-side pinyin keyword and friend/stranger filter", async () => {
    const queries: Array<Record<string, unknown>> = [];
    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: Record<string, unknown> } },
    ) => {
      if (path === "/api/v1/channels/{channelID}/groups/{groupID}/members") {
        queries.push(opts?.params?.query ?? {});
        return ok({
          total: 1,
          items: [{ contactID: "u_1", displayName: "阿杰", isFriend: false, role: "member" }],
          pagination: { has_more_after: false },
        });
      }
      return ok({ items: [], pagination: {} });
    }) as never);

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <GroupMemberList channelID="ch_dc" groupID="grp_1" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("阿杰")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: entitiesText.memberFilterStranger }));
    await waitFor(() => expect(queries.some((q) => q.filter === "stranger")).toBe(true));

    const input = screen.getByPlaceholderText(entitiesText.searchMembersPlaceholder);
    fireEvent.change(input, { target: { value: "ajie" } });
    await waitFor(() => expect(queries.some((q) => q.keyword === "ajie")).toBe(true));
  });

  it("Wave 2B ChatMention: disambiguates channel + origin device, separates archived items, and shows unsynced initial-sync notice", () => {
    const channels = [
      { id: "ch_hub", morningID: "mo_hub", remote: true, type: "discord", name: "华东销售", online: true },
      { id: "ch_studio", morningID: "mo_studio", remote: true, type: "discord", name: "工作Discord", online: true },
      { id: "ch_nas", morningID: "mo_nas", remote: true, type: "dingtalk", name: "仓库钉钉", online: false },
      { id: "ch_feishu", morningID: "mo_studio", remote: true, type: "feishu", name: "项目飞书", online: true },
    ];
    const items: AutocompleteItem[] = [
      {
        kind: "directory",
        key: "dir:1",
        mentionKind: "contact",
        channelID: "ch_hub",
        sourceID: "u_zm1",
        item: {
          identityURI: "morning://channels/ch_hub/contacts/u_zm1",
          channelID: "ch_hub",
          channelType: "discord",
          kind: "contact",
          sourceID: "u_zm1",
          name: "张敏",
          remote: true,
          originMorningName: "Team Hub",
          channelOnline: true,
        },
      },
      {
        kind: "directory",
        key: "dir:2",
        mentionKind: "contact",
        channelID: "ch_nas",
        sourceID: "u_zt",
        item: {
          identityURI: "morning://channels/ch_nas/contacts/u_zt",
          channelID: "ch_nas",
          channelType: "dingtalk",
          kind: "contact",
          sourceID: "u_zt",
          name: "张涛",
          remote: true,
          originMorningName: "办公室 NAS",
          channelOnline: false,
        },
      },
      {
        kind: "directory",
        key: "dir:3",
        mentionKind: "contact",
        channelID: "ch_old",
        sourceID: "u_zl",
        item: {
          identityURI: "morning://channels/ch_old/contacts/u_zl",
          channelID: "ch_old",
          channelType: "discord",
          channelName: "旧Discord",
          kind: "contact",
          sourceID: "u_zl",
          name: "张莉",
          remote: true,
          originMorningName: "办公室 NAS",
          channelOnline: false,
          orphaned: true,
          archiveReason: "channel_disabled",
        },
      },
    ];

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <ComposerAutocompleteMenu
          listboxID="chat-mention-list"
          mode="@"
          status="results"
          channels={channels}
          directoryItems={items}
          excludedChannels={[{ channelID: "ch_feishu", reason: "remote_directory", directoryStatus: "syncing" }]}
          libraryItems={[]}
          skillItems={[]}
          flatItems={items}
          activeIndex={0}
          onHoverIndex={() => {}}
          onSelect={() => {}}
        />
      </QueryClientProvider>,
    );

    expect(screen.getByText("华东销售 · Team Hub")).toBeTruthy();
    expect(screen.getByText("仓库钉钉 · 办公室 NAS")).toBeTruthy();
    expect(screen.getByText("旧Discord · 办公室 NAS")).toBeTruthy();
    expect(screen.queryByText(/ch_old/)).toBeNull();
    expect(screen.getByText("离线")).toBeTruthy();
    expect(screen.getByRole("group", { name: "已归档" })).toBeTruthy();
    expect(screen.getByText("「项目飞书」首次同步还没完成，暂时搜不到")).toBeTruthy();
  });
});
