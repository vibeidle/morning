// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { act } from "react";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EvidencePeekProvider, useEvidencePeek } from "@/components/evidence-peek";
import { client } from "@/lib/api";
import { events, type CloudEvent } from "@/lib/events";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { EntitiesPage } from "./entities";

const mockSession = { isAdmin: true };

vi.mock("@/lib/auth", () => ({
  meKey: ["me"] as const,
  useSession: () => ({ isAdmin: mockSession.isAdmin, localAdministrator: mockSession.isAdmin }),
  canReadChannel: () => true,
  canWriteChannel: () => mockSession.isAdmin,
  canViewLibraryPlugins: () => false,
}));

vi.mock("@/components/plugins/entity-detail-panels", () => ({
  EntityDetailPanels: (props: { identityURI?: string }) => (
    <div data-testid="mock-entity-detail-panels" data-identity-uri={props.identityURI ?? ""} />
  ),
}));

vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("reduce"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

const ALICE_DC = "morning://channels/ch_dc/contacts/alice_dc";
const ALICE_FS = "morning://channels/ch_fs/contacts/alice_fs";
const BOB_DC = "morning://channels/ch_dc/contacts/bob_dc";
const GRP_1 = "morning://channels/ch_dc/groups/grp_1";

function PeekObserver() {
  const peek = useEvidencePeek();
  return <div data-testid="peek-uri">{peek.activeURI ?? ""}</div>;
}

function setup(initialPath = "/entities", staleTime = 0) {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime } } });
  const root = createRootRoute({
    component: () => (
      <EvidencePeekProvider>
        <PeekObserver />
        <OutletStub />
      </EvidencePeekProvider>
    ),
  });
  const app = createRoute({ getParentRoute: () => root, id: "app" });
  const entities = createRoute({
    getParentRoute: () => app,
    path: "/entities",
    validateSearch: (s: Record<string, unknown>) => ({
      uri: typeof s.uri === "string" ? s.uri : undefined,
      scope: s.scope === "all" || s.scope === "account" ? s.scope : undefined,
      tab: typeof s.tab === "string" ? s.tab : undefined,
      view: typeof s.view === "string" ? s.view : undefined,
      channelID: typeof s.channelID === "string" ? s.channelID : undefined,
      morningID: typeof s.morningID === "string" ? s.morningID : undefined,
      archiveReason: typeof s.archiveReason === "string" ? s.archiveReason : undefined,
      sort: typeof s.sort === "string" ? s.sort : undefined,
      defaultView: typeof s.defaultView === "string" ? s.defaultView : undefined,
    }),
    component: EntitiesPage,
  });
  const assistant = createRoute({
    getParentRoute: () => app,
    path: "/assistant",
    validateSearch: (s: Record<string, unknown>) => ({
      prompt: typeof s.prompt === "string" ? s.prompt : undefined,
    }),
    component: () => <div data-testid="assistant-route" />,
  });
  const chat = createRoute({
    getParentRoute: () => app,
    path: "/chat/$channelID/$sessionID",
    component: () => <div data-testid="chat-route" />,
  });
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([entities, assistant, chat])]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  render(
    <QueryClientProvider client={query}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { query, router };
}

function OutletStub() {
  return <EntitiesPage />;
}

beforeEach(() => {
  chooseLocale("zh-Hans");
  mockSession.isAdmin = true;
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("loads V3 Neon workbench with summary rail, collapsed directory, pinyin MatchBadge, Space quick peek, and zero banned jargon", async () => {
  const dirCalls: Array<Record<string, unknown>> = [];
  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "工作Discord", online: true },
          { id: "ch_remote", type: "discord", name: "总部Discord", online: true, remote: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 2, contact: 1, group: 1, recorded: 1, archived: 0, strangers: 0, pendingMerge: 1 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "工作Discord", online: true, count: 2 }],
        labels: [{ label: "核心客户", count: 1 }],
        pinned: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "alice_dc",
            name: "林疏影",
            accountCount: 2,
            pinnedAt: "2026-12-15T10:00:00Z",
          },
        ],
      });
    }
    if (path === "/api/v1/directory") {
      const q = opts?.params?.query ?? {};
      dirCalls.push(q);
      return ok({
        items: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "alice_dc",
            name: "林疏影",
            accountCount: 2,
            labels: ["核心客户"],
            pinned: true,
            refCount: 5,
            matchField: q.keyword ? "displayName" : undefined,
            matchKind: q.keyword ? "initials" : undefined,
            matchValue: q.keyword ? "林疏影" : undefined,
            lastActivityAt: "2026-12-15T10:00:00Z",
          },
        ],
        pagination: { has_more_before: false, has_more_after: false },
        coverage: { excludedChannels: [{ channelID: "ch_remote", reason: "remote_directory" }] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: ["核心客户"],
        note: "关键决策人",
        stats: { messageCount30d: 42, groupCount: 3, refCount: 5, relationCount: 2 },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({ items: [], hasMoreAfter: false });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  setup();

  expect(await screen.findByRole("link", { name: "林疏影" })).toBeTruthy();
  expect(dirCalls.some((q) => q.collapsePersons === true)).toBe(true);
  expect(screen.getByText("2 账号")).toBeTruthy();
  expect(document.querySelector("[data-directory-rail]")).toBeTruthy();
  expect(document.querySelector("[data-directory-remote-coverage]")).toBeNull();

  expect(screen.queryByText(/双向反链|反链|受保护|只读锁|@ 提及试一试|动态/)).toBeNull();

  const search = screen.getByPlaceholderText(entitiesText.searchDirectoryPlaceholder);
  fireEvent.change(search, { target: { value: "lsy" } });
  await waitFor(() => expect(dirCalls.some((q) => q.keyword === "lsy")).toBe(true));
  expect(await screen.findByText(entitiesText.matchInitials)).toBeTruthy();

  search.blur();
  fireEvent.keyDown(window, { key: " " });
  const peekDrawer = await waitFor(() => {
    const el = document.querySelector("[data-quick-peek-drawer]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(await within(peekDrawer).findByText("关键决策人")).toBeTruthy();
});

it("renders full-width detail page with flat peer breadcrumb, history back, multi-account scope, unified hero tags, group announcement only in Overview, and 4 tabs", async () => {
  const annotateCalls: Array<Record<string, unknown>> = [];
  const relationPosts: Array<Record<string, unknown>> = [];
  const memberQueries: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "工作Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      if (q.uri === GRP_1) {
        return ok({
          identityURI: GRP_1,
          channelID: "ch_dc",
          kind: "group",
          sourceID: "grp_1",
          name: "核心项目群",
          labels: ["售前"],
          groupProfile: {
            announcement: "每周三上午十点对齐进度",
            announcementEditor: "林疏影",
            memberCount: 28,
          },
          stats: { messageCount30d: null, groupCount: 0, refCount: 4, relationCount: 1 },
          coverage: { indexPending: ["ch_dc"] },
        });
      }
      return ok({
        identityURI: String(q.uri || ALICE_DC),
        channelID: q.uri === ALICE_FS ? "ch_fs" : "ch_dc",
        kind: "contact",
        sourceID: q.uri === ALICE_FS ? "alice_fs" : "alice_dc",
        name: "林疏影",
        labels: ["VIP"],
        note: "初始备注",
        scope: q.scope === "account" ? "account" : "all",
        person: {
          personID: "per_1",
          displayName: "林疏影",
          accountCount: 2,
          accounts: [
            { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
            { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影(飞书)" },
          ],
        },
        accounts: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            channelName: "工作Discord",
            kind: "contact",
            sourceID: "alice_dc",
            name: "林疏影",
            company: "星海数据",
            job: "VP",
            phones: ["13800138000"],
            overriddenFields: ["company"],
          },
        ],
        aggregatedProfile: { company: "星海数据", job: "VP", phones: ["13800138000"] },
        stats: { messageCount30d: 36, groupCount: 1, refCount: 2, relationCount: 1 },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({
        items: [
          {
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "ses_1",
            sessionName: "核心项目群",
            sessionKind: "group",
            messageID: "m_1",
            messageURI: "morning://channels/ch_dc/sessions/ses_1/messages/m_1",
            content: "下周确认最终报价",
            type: "text",
            time: "2026-12-15T08:00:00Z",
            viaAccountURI: ALICE_DC,
          },
        ],
        hasMoreAfter: false,
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({
        items: [
          {
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "ses_1",
            sessionURI: "morning://channels/ch_dc/sessions/ses_1",
            kind: "dm",
            name: "林疏影",
            viaAccountURI: ALICE_DC,
          },
        ],
      });
    }
    if (path === "/api/v1/identities/groups") {
      return ok({
        total: 1,
        items: [
          {
            groupURI: GRP_1,
            channelID: "ch_dc",
            channelType: "discord",
            groupID: "grp_1",
            groupName: "核心项目群",
            memberCount: 28,
            viaAccountURI: ALICE_DC,
          },
        ],
      });
    }
    if (path === "/api/v1/identities/relations") {
      return ok({
        scope: q.scope === "account" ? "account" : "all",
        total: 1,
        items: [
          {
            relationIDs: ["rel_1"],
            category: "partner",
            direction: "symmetric",
            note: "共同推进 Q4 合作",
            createdBy: "human",
            createdAt: "2026-12-10T00:00:00Z",
            updatedAt: "2026-12-10T00:00:00Z",
            viaAccountURI: ALICE_DC,
            peer: {
              identityURI: BOB_DC,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "bob_dc",
              name: "陈志远",
              accountCount: 1,
            },
          },
        ],
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        scope: q.scope === "account" ? "account" : "all",
        unscopedCount: 4,
        hasMoreAfter: false,
        counts: { all: 1, document: 1, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        items: [
          {
            kind: "document",
            resourceKey: "node_doc_1",
            nodeID: "node_doc_1",
            path: "/Q4/方案.md",
            title: "Q4 合作方案",
            reference: "morning://files/node_doc_1",
            sourceMessageURI: "morning://channels/ch_dc/sessions/ses_1/messages/m_1",
            updatedAt: "2026-12-15T09:00:00Z",
            viaAccountURIs: [ALICE_DC],
          },
        ],
      });
    }
    if (path === "/api/v1/channels/{channelID}/groups/{groupID}/members") {
      memberQueries.push(q);
      return ok({
        total: 2,
        items: [
          { contactID: "alice_dc", identityURI: ALICE_DC, displayName: "林疏影", isFriend: true, role: "owner" },
          { contactID: "stranger_1", identityURI: "morning://channels/ch_dc/contacts/stranger_1", displayName: "阿杰", isFriend: false },
        ],
        pagination: { has_more_after: false },
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [
          { identityURI: BOB_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "bob_dc", name: "陈志远" },
        ],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    return ok({ items: [], pagination: {} });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
    if (path === "/api/v1/identities/annotate") {
      annotateCalls.push(opts?.body ?? {});
      return ok({ items: [], writtenURIs: [ALICE_DC] });
    }
    if (path === "/api/v1/identities/relations") {
      relationPosts.push(opts?.body ?? {});
      return ok({ id: "rel_new" });
    }
    return ok({});
  }) as never);

  const { router } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);

  const hero = await waitFor(() => {
    const el = document.querySelector("[data-entity-hero]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(within(hero).getByText("VIP")).toBeTruthy();
  expect(document.querySelector("[data-account-scope-bar]")).toBeTruthy();

  const breadcrumb = document.querySelector("[data-entity-breadcrumb]")!;
  expect(breadcrumb.textContent).toContain("人与群");
  expect(breadcrumb.textContent).toContain("林疏影");

  fireEvent.click(within(hero).getByRole("button", { name: entitiesText.addLabelShort }));
  const tagInput = within(hero).getByLabelText(entitiesText.addLabel);
  fireEvent.change(tagInput, { target: { value: "重点" } });
  fireEvent.submit(tagInput.closest("form")!);
  await waitFor(() => {
    expect(annotateCalls).toContainEqual(
      expect.objectContaining({ uri: ALICE_DC, addLabels: ["重点"] }),
    );
  });

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabContent) }));
  expect(await screen.findByText("Q4 合作方案")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: entitiesText.viewOriginalMessage }));
  await waitFor(() => {
    expect(screen.getByTestId("peek-uri").textContent).toBe(
      "morning://channels/ch_dc/sessions/ses_1/messages/m_1",
    );
  });

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabRelations) }));
  const groupCard = await screen.findByRole("button", { name: /核心项目群/ });
  fireEvent.click(groupCard);

  await waitFor(() => {
    expect(router.state.location.searchStr).toContain(encodeURIComponent(GRP_1));
  });

  const groupAnnouncement = await waitFor(() => {
    const el = document.querySelector("[data-group-announcement]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(within(groupAnnouncement).getByText("每周三上午十点对齐进度")).toBeTruthy();
  const groupHero = document.querySelector("[data-entity-hero]") as HTMLElement;
  expect(within(groupHero).queryByText("每周三上午十点对齐进度")).toBeNull();
  expect(screen.getByText(entitiesText.metricIndexPending)).toBeTruthy();

  const groupBreadcrumb = document.querySelector("[data-entity-breadcrumb]")!;
  expect(groupBreadcrumb.textContent).toContain("核心项目群");
  expect(groupBreadcrumb.textContent).not.toContain("林疏影");

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMembersAndRelations) }));
  expect(await screen.findByText("阿杰")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: entitiesText.memberFilterStranger }));
  await waitFor(() => expect(memberQueries.some((q) => q.filter === "stranger")).toBe(true));

  const pageHeader = document.querySelector("[aria-label='页头']") as HTMLElement;
  expect(within(pageHeader).queryByRole("button", { name: /^返回$|^Back$/ })).toBeNull();
  router.history.back();
  await waitFor(() => {
    expect(router.state.location.searchStr).not.toContain("tab=relations");
  });
  router.history.back();
  await waitFor(() => {
    expect(router.state.location.searchStr).toContain(encodeURIComponent(ALICE_DC));
  });
});

it("handles merge review view (confirm link, dismiss as not same person, and undo exclusion) and enforces non-admin read-only mode", async () => {
  const postCalls: Array<{ path: string; body: unknown }> = [];
  const deleteCalls: Array<{ path: string; query: unknown }> = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, contact: 1, group: 0, recorded: 0, archived: 0, strangers: 0, pendingMerge: 1 },
        channels: [],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "alice_dc", name: "林疏影" }],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/persons/suggestions") {
      return ok({
        items: [
          {
            confidence: "high",
            reason: "phone",
            matchedValue: "13800138000",
            accounts: [
              { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
              { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影(飞书)" },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/persons/exclusions") {
      return ok({
        items: [
          { uriA: ALICE_DC, uriB: BOB_DC, reason: "同名", dismissedBy: "human", createdAt: "2026-12-14T00:00:00Z" },
        ],
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: ["客户"],
        stats: { messageCount30d: 10, groupCount: 0, refCount: 0, relationCount: 0 },
      });
    }
    return ok({ items: [], total: 0, hasMoreAfter: false, counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 } });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: unknown }) => {
    postCalls.push({ path, body: opts?.body });
    return ok({});
  }) as never);

  vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts?: { params?: { query?: unknown } }) => {
    deleteCalls.push({ path, query: opts?.params?.query });
    return ok({});
  }) as never);

  setup();
  const mergeNav = await screen.findByRole("button", { name: new RegExp(entitiesText.mergeSuggestions) });
  fireEvent.click(mergeNav);

  expect(await screen.findByText("林疏影(飞书)")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: entitiesText.notSamePerson }));
  await waitFor(() => {
    expect(postCalls.some((c) => c.path === "/api/v1/persons/exclusions")).toBe(true);
  });

  fireEvent.click(screen.getByRole("button", { name: entitiesText.mergeConfirm }));
  await waitFor(() => {
    expect(postCalls.some((c) => c.path === "/api/v1/persons/link")).toBe(true);
  });

  fireEvent.click(screen.getByRole("button", { name: entitiesText.mergeUndoDismiss }));
  await waitFor(() => {
    expect(deleteCalls).toContainEqual({
      path: "/api/v1/persons/exclusions",
      query: { uriA: ALICE_DC, uriB: BOB_DC },
    });
  });

  cleanup();
  mockSession.isAdmin = false;
  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  await waitFor(() => expect(document.querySelector("[data-entity-detail-page]")).toBeTruthy());
  expect(document.querySelector("[data-entity-note-section]")).toBeNull();
  expect(screen.queryByRole("button", { name: entitiesText.addLabelShort })).toBeNull();
  expect(screen.queryByRole("button", { name: entitiesText.pin })).toBeNull();
});

it("separates preview and infinite message caches with 15s staleTime so Overview/Space-peek -> Messages never crashes (M1)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, contact: 1, group: 0, recorded: 0, archived: 0, strangers: 0, pendingMerge: 0 },
        channels: [],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "alice_dc", name: "林疏影" }],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        stats: { messageCount30d: 12, groupCount: 0, refCount: 0, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({
        items: [
          {
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "ses_1",
            sessionName: "私聊",
            sessionKind: "dm",
            messageID: "m_1",
            messageURI: "morning://channels/ch_dc/sessions/ses_1/messages/m_1",
            content: "本周五发方案",
            type: "text",
            time: "2026-12-15T08:00:00Z",
            viaAccountURI: ALICE_DC,
          },
        ],
        hasMoreAfter: false,
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        scope: "all",
        unscopedCount: 0,
        hasMoreAfter: false,
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        items: [],
      });
    }
    return ok({ items: [], total: 0 });
  }) as never);

  setup("/entities", 15_000);
  expect(await screen.findByRole("link", { name: "林疏影" })).toBeTruthy();

  fireEvent.keyDown(window, { key: " " });
  const peekDrawer = await waitFor(() => {
    const el = document.querySelector("[data-quick-peek-drawer]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(await within(peekDrawer).findByText("本周五发方案")).toBeTruthy();

  fireEvent.keyDown(window, { key: "Enter" });
  expect(await screen.findByText("本周五发方案")).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMessages) }));
  expect(await screen.findByText("本周五发方案")).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabOverview) }));
  expect(await screen.findByText("本周五发方案")).toBeTruthy();
});

it("sends only modified fields in profileOverrides three-state patch (M2) and renders all multi-account nicknames (M9)", async () => {
  const annotateBodies: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: String(q.uri || ALICE_DC),
        channelID: q.uri === ALICE_FS ? "ch_fs" : "ch_dc",
        kind: "contact",
        sourceID: q.uri === ALICE_FS ? "alice_fs" : "alice_dc",
        name: "林疏影",
        scope: q.scope === "account" ? "account" : "all",
        person: {
          personID: "per_1",
          displayName: "林疏影",
          accountCount: 2,
          accounts: [
            { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
            { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影" },
          ],
        },
        accounts: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            channelName: "Discord",
            kind: "contact",
            sourceID: "alice_dc",
            name: "林疏影",
            nickName: "DC-Nickname",
            remark: "old-remark",
            company: "星海数据",
            job: "VP",
            phones: ["13800138000"],
          },
          {
            identityURI: ALICE_FS,
            channelID: "ch_fs",
            channelType: "feishu",
            channelName: "飞书",
            kind: "contact",
            sourceID: "alice_fs",
            name: "林疏影",
            nickName: "FS-Nickname",
          },
        ],
        aggregatedProfile: { company: "星海数据", job: "VP", phones: ["13800138000"], remark: "old-remark" },
        stats: { messageCount30d: 10, groupCount: 0, refCount: 0, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        scope: "all",
        unscopedCount: 0,
        hasMoreAfter: false,
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        items: [],
      });
    }
    return ok({ items: [], total: 0, hasMoreAfter: false });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts?: { body?: Record<string, unknown> }) => {
    if (path === "/api/v1/identities/annotate") {
      annotateBodies.push(opts?.body ?? {});
      return ok({ items: [], writtenURIs: [ALICE_DC] });
    }
    return ok({});
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  const profileSection = await waitFor(() => {
    const el = document.querySelector("[data-entity-basic-profile]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(profileSection.textContent).toContain("DC-Nickname");
  expect(profileSection.textContent).toContain("FS-Nickname");

  const scopeBar = document.querySelector("[data-account-scope-bar]") as HTMLElement;
  fireEvent.click(within(scopeBar).getByRole("button", { name: "Discord" }));

  await waitFor(() => {
    const el = document.querySelector("[data-entity-basic-profile]") as HTMLElement;
    expect(el.textContent).toContain("DC-Nickname");
    expect(el.textContent).not.toContain("FS-Nickname");
  });

  fireEvent.click(screen.getByRole("button", { name: entitiesText.editProfileFields }));
  const remarkInput = screen.getByLabelText(entitiesText.remark) as HTMLInputElement;
  fireEvent.change(remarkInput, { target: { value: "new-remark" } });
  fireEvent.click(screen.getByRole("button", { name: entitiesText.save }));

  await waitFor(() => expect(annotateBodies.length).toBe(1));
  expect(annotateBodies[0]).toEqual({
    uri: ALICE_DC,
    scope: "account",
    profileOverrides: { remark: "new-remark" },
  });
});

it("refreshes messages and sessions after unlinking an account with 15s staleTime (M3)", async () => {
  let linked = true;
  let messageFetchCount = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        person: linked
          ? {
              personID: "per_1",
              displayName: "林疏影",
              accountCount: 2,
              accounts: [
                { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
                { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影飞书" },
              ],
            }
          : undefined,
        stats: { messageCount30d: linked ? 5 : 1, groupCount: 0, refCount: 0, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/messages") {
      messageFetchCount += 1;
      return ok({
        items: linked
          ? [
              {
                channelID: "ch_fs",
                channelType: "feishu",
                sessionID: "ses_fs",
                sessionName: "飞书私聊",
                sessionKind: "dm",
                messageID: "m_fs_1",
                messageURI: "morning://channels/ch_fs/sessions/ses_fs/messages/m_fs_1",
                content: "来自第二账号的旧发言",
                type: "text",
                time: "2026-12-15T08:00:00Z",
                viaAccountURI: ALICE_FS,
              },
            ]
          : [],
        hasMoreAfter: false,
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        scope: "all",
        unscopedCount: 0,
        hasMoreAfter: false,
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        items: [],
      });
    }
    return ok({ items: [], total: 0, hasMoreAfter: false });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/persons/unlink") {
      linked = false;
      return ok({ unlinked: true });
    }
    return ok({});
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`, 15_000);
  expect(await screen.findByText("来自第二账号的旧发言")).toBeTruthy();

  const unlinkBtns = screen.getAllByRole("button", { name: entitiesText.unlinkAccount });
  fireEvent.click(unlinkBtns[1]);

  await waitFor(() => expect(messageFetchCount).toBeGreaterThanOrEqual(2));
  await waitFor(() => expect(screen.queryByText("来自第二账号的旧发言")).toBeNull());
});

it("unifies deduped content counts, same-category unscoped hint (M5), full 20 sessions + 4 coverage notices (M6), mediaHref file links (M7), and 101-group pagination + relation error retry (M8)", async () => {
  const sessionLimits: number[] = [];
  let failRelations = true;

  const page1Groups = Array.from({ length: 100 }, (_, i) => ({
    groupURI: `morning://channels/ch_dc/groups/grp_${i + 1}`,
    channelID: "ch_dc",
    channelType: "discord",
    groupID: `grp_${i + 1}`,
    groupName: `群聊 ${i + 1}`,
    memberCount: 10,
    viaAccountURI: ALICE_DC,
  }));

  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "工作Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "企业飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        scope: q.scope === "account" ? "account" : "all",
        person: {
          personID: "per_1",
          displayName: "林疏影",
          accountCount: 2,
          accounts: [
            { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
            { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影" },
          ],
        },
        coverage: { unbackedChannels: ["ch_fs"], indexPending: ["ch_dc"] },
        stats: { messageCount30d: 10, groupCount: 101, refCount: 2, relationCount: 1 },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      sessionLimits.push(Number(q.limit ?? 0));
      return ok({
        coverage: { unavailableChannels: ["ch_dc"], incompleteChannels: ["ch_fs"] },
        items: Array.from({ length: Number(q.limit ?? 20) }, (_, i) => ({
          channelID: "ch_dc",
          channelType: "discord",
          sessionID: `ses_${i + 1}`,
          sessionURI: `morning://channels/ch_dc/sessions/ses_${i + 1}`,
          kind: "dm",
          name: `会话 ${i + 1}`,
          viaAccountURI: ALICE_DC,
        })),
      });
    }
    if (path === "/api/v1/identities/content") {
      if (q.limit === 1) {
        return ok({
          scope: q.scope === "account" ? "account" : "all",
          unscopedCount: 1,
          hasMoreAfter: false,
          counts: { all: 1, document: 1, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
          items: [],
        });
      }
      if (q.kind === "document") {
        return ok({
          scope: "account",
          unscopedCount: 2,
          hasMoreAfter: false,
          counts: { all: 4, document: 1, table_row: 0, chat: 0, run: 0, automation: 0, file: 3 },
          items: [
            {
              kind: "document",
              resourceKey: "node_doc_1",
              path: "/Doc.md",
              title: "单账号文档",
              reference: "morning://files/node_doc_1",
              updatedAt: "2026-12-15T09:00:00Z",
              viaAccountURIs: [ALICE_DC],
            },
          ],
        });
      }
      return ok({
        scope: "account",
        unscopedCount: 4,
        hasMoreAfter: false,
        counts: { all: 4, document: 1, table_row: 0, chat: 0, run: 0, automation: 0, file: 3 },
        items: [
          {
            kind: "file",
            resourceKey: "f_media",
            title: "内部附件",
            fileURL: "media://file_0000000000e008000000000000/test.png?dl=1",
            updatedAt: "2026-12-15T09:00:00Z",
            viaAccountURIs: [ALICE_DC],
          },
          {
            kind: "file",
            resourceKey: "f_https",
            title: "公网文档",
            fileURL: "https://cdn.example.com/report.pdf",
            updatedAt: "2026-12-15T09:00:00Z",
            viaAccountURIs: [ALICE_DC],
          },
          {
            kind: "file",
            resourceKey: "f_bad",
            title: "非法协议文件",
            fileURL: "javascript:alert(1)",
            updatedAt: "2026-12-15T09:00:00Z",
            viaAccountURIs: [ALICE_DC],
          },
        ],
      });
    }
    if (path === "/api/v1/identities/groups") {
      if (q.after === "morning://channels/ch_dc/groups/grp_100") {
        return ok({
          total: 101,
          items: [
            {
              groupURI: "morning://channels/ch_dc/groups/grp_101",
              channelID: "ch_dc",
              channelType: "discord",
              groupID: "grp_101",
              groupName: "第101个群聊",
              memberCount: 12,
              viaAccountURI: ALICE_DC,
            },
          ],
        });
      }
      return ok({ total: 101, items: page1Groups });
    }
    if (path === "/api/v1/identities/relations") {
      if (failRelations) {
        return { data: undefined, error: { message: "db error" }, response: new Response(null, { status: 500 }) };
      }
      return ok({ scope: "account", total: 0, items: [] });
    }
    return ok({ items: [], hasMoreAfter: false });
  }) as never);

  const { router } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&scope=account&tab=content`, 15_000);

  const metrics = await waitFor(() => {
    const el = document.querySelector("[data-overview-metrics]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  await waitFor(() => {
    expect(within(metrics).getByRole("button", { name: new RegExp(`${entitiesText.metricContent}.*1`) })).toBeTruthy();
  });
  expect(screen.getByRole("tab", { name: new RegExp(`${entitiesText.tabContent}.*1`) })).toBeTruthy();

  const mediaLink = await screen.findByRole("link", {
    name: formatMessage(entitiesText.openContentAria, { title: "内部附件" }),
  });
  expect(mediaLink.getAttribute("href")).toBe("/files/file_0000000000e008000000000000/test.png?dl=1");
  const httpsLink = screen.getByRole("link", {
    name: formatMessage(entitiesText.openContentAria, { title: "公网文档" }),
  });
  expect(httpsLink.getAttribute("href")).toBe("https://cdn.example.com/report.pdf");
  expect(
    screen.queryByRole("link", {
      name: formatMessage(entitiesText.openContentAria, { title: "非法协议文件" }),
    }),
  ).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: new RegExp(entitiesText.contentKindDocument) }));
  expect(await screen.findByRole("button", { name: entitiesText.switchToAllAccounts })).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMessages) }));
  expect(await screen.findByText("会话 20")).toBeTruthy();
  expect(sessionLimits.every((n) => n === 20)).toBe(true);
  expect(screen.getByText(/当前暂不可用/)).toBeTruthy();
  expect(screen.getByText(/仅返回了部分数据/)).toBeTruthy();
  expect(screen.getByText(/尚未开启备份/)).toBeTruthy();
  expect(screen.getByText(/备份索引构建中/)).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabRelations) }));
  expect(await screen.findByText(formatMessage(entitiesText.sharedGroupsCount, { count: 101 }))).toBeTruthy();
  const loadMoreGroupsBtn = await screen.findByRole("button", { name: entitiesText.loadMoreGroups });
  fireEvent.click(loadMoreGroupsBtn);
  expect(await screen.findByText("第101个群聊")).toBeTruthy();

  const relSection = document.querySelector("[data-entity-relations-section]") as HTMLElement;
  const retryBtn = await within(relSection).findByRole("button", { name: /重试|Retry/ });
  expect(within(relSection).queryByText(entitiesText.noRelationsYet)).toBeNull();
  failRelations = false;
  fireEvent.click(retryBtn);
  expect(await within(relSection).findByText(entitiesText.noRelationsYet)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /第101个群聊/ }));
  await waitFor(() => {
    expect(router.state.location.searchStr).toContain("grp_101");
  });
  const detailHeader = document.querySelector("[aria-label='页头']") as HTMLElement;
  expect(within(detailHeader).queryByRole("button", { name: /^返回$|^Back$/ })).toBeNull();
  router.history.back();
  await waitFor(() => {
    expect(screen.getByRole("tab", { name: new RegExp(entitiesText.tabRelations) }).getAttribute("aria-selected")).toBe("true");
  });
});

it("isolates in-flight preview and session GETs across unlink regardless of early or late resolution (M3 race)", async () => {
  const runCase = async (resolveEarly: boolean) => {
    cleanup();
    vi.restoreAllMocks();

    let linked = true;
    let previewCallCount = 0;
    let sessionCallCount = 0;
    let releasePreview: () => void = () => {};
    let releaseSessions: () => void = () => {};
    let previewStartedResolve!: () => void;
    let sessionsStartedResolve!: () => void;
    const previewStarted = new Promise<void>((resolve) => {
      previewStartedResolve = resolve;
    });
    const sessionsStarted = new Promise<void>((resolve) => {
      sessionsStartedResolve = resolve;
    });

    const staleFeishuMessages = ok({
      items: [
        {
          channelID: "ch_fs",
          channelType: "feishu",
          sessionID: "ses_fs",
          sessionName: "飞书单聊",
          sessionKind: "dm",
          messageID: "m_fs_race",
          messageURI: "morning://channels/ch_fs/sessions/ses_fs/messages/m_fs_race",
          content: "飞书竞态旧发言",
          time: "2026-12-16T09:00:00Z",
        },
      ],
      hasMoreAfter: false,
    });
    const freshDiscordMessages = ok({
      items: [
        {
          channelID: "ch_dc",
          channelType: "discord",
          sessionID: "ses_dc",
          sessionName: "Discord单聊",
          sessionKind: "dm",
          messageID: "m_dc_clean",
          messageURI: "morning://channels/ch_dc/sessions/ses_dc/messages/m_dc_clean",
          content: "Discord最新发言",
          time: "2026-12-16T10:00:00Z",
        },
      ],
      hasMoreAfter: false,
    });
    const staleFeishuSessions = ok({
      items: [
        {
          sessionURI: "morning://channels/ch_fs/sessions/ses_fs",
          channelID: "ch_fs",
          channelType: "feishu",
          sessionID: "ses_fs",
          name: "飞书竞态会话",
          kind: "dm",
        },
      ],
    });
    const freshDiscordSessions = ok({
      items: [
        {
          sessionURI: "morning://channels/ch_dc/sessions/ses_dc",
          channelID: "ch_dc",
          channelType: "discord",
          sessionID: "ses_dc",
          name: "Discord保留会话",
          kind: "dm",
        },
      ],
    });

    vi.spyOn(client, "GET").mockImplementation((async (
      path: string,
      opts?: { params?: { query?: Record<string, unknown> } },
    ) => {
      if (path === "/api/v1/channels") {
        return ok({
          items: [
            { id: "ch_dc", type: "discord", name: "工作Discord", online: true },
            { id: "ch_fs", type: "feishu", name: "工作飞书", online: true },
          ],
          pagination: {},
        });
      }
      if (path === "/api/v1/identities/detail") {
        return ok({
          identityURI: ALICE_DC,
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "alice_dc",
          name: "林疏影",
          labels: [],
          person: linked
            ? {
                personID: "per_alice",
                displayName: "林疏影",
                accountCount: 2,
                accounts: [
                  { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
                  { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影·飞书" },
                ],
              }
            : undefined,
          accounts: linked
            ? [
                { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
                { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影·飞书" },
              ]
            : [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
          stats: { messageCount30d: 4, groupCount: 0, refCount: 0, relationCount: 0 },
        });
      }
      if (path === "/api/v1/identities/messages") {
        const limit = Number(opts?.params?.query?.limit ?? 30);
        if (limit === 3) {
          previewCallCount += 1;
          if (previewCallCount === 1) {
            previewStartedResolve();
            if (!resolveEarly) {
              await new Promise<void>((resolve) => {
                releasePreview = resolve;
              });
            }
            return staleFeishuMessages;
          }
          return freshDiscordMessages;
        }
        return linked ? staleFeishuMessages : freshDiscordMessages;
      }
      if (path === "/api/v1/identities/sessions") {
        sessionCallCount += 1;
        if (sessionCallCount === 1) {
          sessionsStartedResolve();
          if (!resolveEarly) {
            await new Promise<void>((resolve) => {
              releaseSessions = resolve;
            });
          }
          return staleFeishuSessions;
        }
        return freshDiscordSessions;
      }
      if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
      if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
      if (path === "/api/v1/identities/content") {
        return ok({
          items: [],
          counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
          hasMoreAfter: false,
        });
      }
      return ok({ items: [] });
    }) as never);

    vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
      if (path === "/api/v1/persons/unlink") {
        linked = false;
        return ok({});
      }
      return ok({});
    }) as never);

    const allAccountsLabel = formatMessage(entitiesText.allAccounts, { count: 2 });
    const { router } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&scope=all`, 15_000);
    await screen.findByRole("button", { name: allAccountsLabel });
    await previewStarted;
    await sessionsStarted;

    if (resolveEarly) {
      expect(await screen.findByText("飞书竞态旧发言")).toBeTruthy();
    }

    const unlinkButtons = screen.getAllByRole("button", { name: entitiesText.unlinkAccount });
    fireEvent.click(unlinkButtons[1]!);

    await waitFor(() => {
      expect(screen.queryByRole("button", { name: allAccountsLabel })).toBeNull();
    });

    if (!resolveEarly) {
      releasePreview();
      releaseSessions();
      await Promise.resolve();
    }

    expect(await screen.findByText("Discord最新发言")).toBeTruthy();
    expect(screen.queryByText("飞书竞态旧发言")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMessages) }));
    const dcSessionLink = await screen.findByRole("link", { name: /Discord保留会话/ });
    expect(dcSessionLink.getAttribute("href")).toBe("/chat/ch_dc/ses_dc");
    expect(screen.queryByRole("link", { name: /飞书竞态会话/ })).toBeNull();
    expect(screen.queryByText("飞书竞态旧发言")).toBeNull();

    fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe("/chat/ch_dc/ses_dc");
    });
  };

  await runCase(false);
  await runCase(true);
});

it("shows error and retry on overview groups 500, preserves total 101 and loaded page on page-2 500, and deduplicates message coverage notices (M8 & M6)", async () => {
  let failOverviewGroups = true;
  let failSecondPage = true;
  const first100Groups = Array.from({ length: 100 }, (_, idx) => ({
    groupURI: `morning://channels/ch_dc/groups/g_${idx + 1}`,
    channelID: "ch_dc",
    channelType: "discord",
    groupID: `g_${idx + 1}`,
    groupName: `核心群 ${idx + 1}`,
    memberCount: 20,
    role: "member",
  }));

  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 5, groupCount: 101, refCount: 0, relationCount: 1 },
        coverage: {
          indexPending: ["ch_dc"],
          unbackedChannels: ["ch_dc"],
        },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({
        items: [],
        hasMoreAfter: false,
        coverage: {
          indexPending: ["ch_dc"],
          unbackedChannels: ["ch_dc"],
        },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({
        items: [],
        coverage: {
          indexPending: ["ch_dc"],
          unbackedChannels: ["ch_dc"],
        },
      });
    }
    if (path === "/api/v1/identities/groups") {
      const after = opts?.params?.query?.after;
      if (!after) {
        if (failOverviewGroups) {
          return {
            error: { code: "common.internal", message: "groups unavailable" },
            response: new Response(null, { status: 500 }),
          };
        }
        return ok({ items: first100Groups, total: 101 });
      }
      if (failSecondPage) {
        return {
          error: { code: "common.internal", message: "page 2 failed" },
          response: new Response(null, { status: 500 }),
        };
      }
      return ok({
        items: [
          {
            groupURI: "morning://channels/ch_dc/groups/g_101",
            channelID: "ch_dc",
            channelType: "discord",
            groupID: "g_101",
            groupName: "第101个群聊",
            memberCount: 12,
            role: "member",
          },
        ],
        total: 101,
      });
    }
    if (path === "/api/v1/identities/relations") {
      return ok({
        items: [
          {
            relationIDs: ["rel_1"],
            category: "colleague",
            direction: "symmetric",
            peer: {
              identityURI: BOB_DC,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "bob_dc",
              name: "顾明哲",
            },
          },
        ],
        total: 1,
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&scope=all`);

  const overviewRetry = await screen.findByRole("button", { name: /重试|Retry/ });
  expect(screen.queryByText(entitiesText.noSharedGroups)).toBeNull();
  failOverviewGroups = false;
  fireEvent.click(overviewRetry);
  expect(await screen.findByText("核心群 1")).toBeTruthy();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMessages) }));
  await waitFor(() => {
    expect(screen.getAllByText(/备份索引构建中/)).toHaveLength(1);
    expect(screen.getAllByText(/尚未开启备份/)).toHaveLength(1);
  });

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabRelations) }));
  const groupsSection = document.querySelector("[data-shared-groups-section]") as HTMLElement;
  expect(
    await within(groupsSection).findByText(formatMessage(entitiesText.sharedGroupsCount, { count: 101 })),
  ).toBeTruthy();
  expect(within(groupsSection).getByText("核心群 1")).toBeTruthy();

  const loadMoreBtn = await within(groupsSection).findByRole("button", { name: entitiesText.loadMoreGroups });
  fireEvent.click(loadMoreBtn);

  const nextPageRetry = await within(groupsSection).findByRole("button", { name: /重试|Retry/ });
  expect(
    within(groupsSection).getByText(formatMessage(entitiesText.sharedGroupsCount, { count: 101 })),
  ).toBeTruthy();
  expect(within(groupsSection).getByText("核心群 1")).toBeTruthy();

  failSecondPage = false;
  fireEvent.click(nextPageRetry);
  expect(await within(groupsSection).findByText("第101个群聊")).toBeTruthy();
  expect(
    within(groupsSection).getByText(formatMessage(entitiesText.sharedGroupsCount, { count: 101 })),
  ).toBeTruthy();
});

it("aggregates all linked accounts' org/region/remark/signature in scope=all and formats complete or truncated mention chat titles in Related Content", async () => {
  const accounts = [
    {
      identityURI: ALICE_DC,
      channelID: "ch_dc",
      channelType: "discord",
      sourceID: "alice_dc",
      name: "林疏影",
      nickName: "疏影DC",
      remark: "林总",
      company: "虚构灯塔设计",
      department: "体验团队",
      job: "体验设计负责人",
      country: "中国",
      province: "浙江",
      city: "杭州",
      signature: "专注设计系统",
      phones: ["13800138000"],
      emails: ["alice@dc.example.com"],
    },
    {
      identityURI: ALICE_FS,
      channelID: "ch_fs",
      channelType: "feishu",
      sourceID: "alice_fs",
      name: "Evelyn Lin",
      nickName: "EvelynFS",
      remark: "Evelyn",
      company: "Fictional Lighthouse Studio",
      department: "Product",
      job: "Principal Designer",
      country: "Singapore",
      province: "Central",
      city: "Singapore",
      signature: "Design systems lead",
      phones: ["+65-8000-0001"],
      emails: ["evelyn@lighthouse.example.com"],
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "工作Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "工作飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      const reqURI = String(opts?.params?.query?.uri ?? ALICE_DC);
      const isFeishu = reqURI === ALICE_FS;
      return ok({
        identityURI: reqURI,
        channelID: isFeishu ? "ch_fs" : "ch_dc",
        channelType: isFeishu ? "feishu" : "discord",
        kind: "contact",
        sourceID: isFeishu ? "alice_fs" : "alice_dc",
        name: isFeishu ? "Evelyn Lin" : "林疏影",
        labels: [],
        person: {
          personID: "per_alice",
          displayName: "林疏影",
          accountCount: 2,
          accounts: [
            { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
            { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "Evelyn Lin" },
          ],
        },
        accounts,
        aggregatedProfile: {
          company: "虚构灯塔设计",
          department: "体验团队",
          job: "体验设计负责人",
          country: "中国",
          province: "浙江",
          city: "杭州",
          remark: "林总",
          signature: "专注设计系统",
          phones: ["13800138000", "+65-8000-0001"],
          emails: ["alice@dc.example.com", "evelyn@lighthouse.example.com"],
        },
        stats: { messageCount30d: 16, groupCount: 0, refCount: 2, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/sessions") return ok({ items: [] });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [
          {
            kind: "chat",
            resourceKey: "chat_trunc",
            chatSessionID: "chat_trunc",
            title: "@[林疏影](morning://channels/ch_01m",
            summary: "@[林疏影](morning://channels/ch_01m...",
            viaAccountURIs: [ALICE_DC],
          },
          {
            kind: "chat",
            resourceKey: "chat_full",
            chatSessionID: "chat_full",
            title: "@[林疏影](morning://channels/ch_dc/contacts/alice_dc) 灯塔跨渠道联调对话",
            summary: "请跟进 @[林疏影](morning://channels/ch_dc/contacts/alice_dc) 的设计稿",
            viaAccountURIs: [ALICE_DC],
          },
        ],
        counts: { all: 2, document: 0, table_row: 0, chat: 2, run: 0, automation: 0, file: 0 },
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&scope=all`);

  const profileCard = await screen.findByText(entitiesText.basicProfile);
  const profileSection = profileCard.closest("section") as HTMLElement;
  expect(within(profileSection).getByText("虚构灯塔设计 · 体验团队 · 体验设计负责人")).toBeTruthy();
  expect(within(profileSection).getByText("Fictional Lighthouse Studio · Product · Principal Designer")).toBeTruthy();
  expect(within(profileSection).getByText("中国 · 浙江 · 杭州")).toBeTruthy();
  expect(within(profileSection).getByText("Singapore · Central · Singapore")).toBeTruthy();
  expect(within(profileSection).getByText("林总")).toBeTruthy();
  expect(within(profileSection).getByText("Evelyn")).toBeTruthy();
  expect(within(profileSection).getByText("专注设计系统")).toBeTruthy();
  expect(within(profileSection).getByText("Design systems lead")).toBeTruthy();

  const scopeBar = document.querySelector("[data-account-scope-bar]") as HTMLElement;
  fireEvent.click(within(scopeBar).getByRole("button", { name: "工作飞书" }));

  await waitFor(() => {
    const updatedSection = screen.getByText(entitiesText.basicProfile).closest("section") as HTMLElement;
    expect(within(updatedSection).getByText("Fictional Lighthouse Studio · Product · Principal Designer")).toBeTruthy();
    expect(within(updatedSection).queryByText("虚构灯塔设计 · 体验团队 · 体验设计负责人")).toBeNull();
    expect(within(updatedSection).getByText("Singapore · Central · Singapore")).toBeTruthy();
    expect(within(updatedSection).queryByText("中国 · 浙江 · 杭州")).toBeNull();
    expect(within(updatedSection).getByText("Design systems lead")).toBeTruthy();
    expect(within(updatedSection).queryByText("专注设计系统")).toBeNull();
  });

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabContent) }));
  expect(await screen.findByText("@林疏影")).toBeTruthy();
  expect(screen.getByText("@林疏影...")).toBeTruthy();
  expect(screen.getByText("@林疏影 灯塔跨渠道联调对话")).toBeTruthy();
  expect(screen.getByText("请跟进 @林疏影 的设计稿")).toBeTruthy();
  expect(screen.getByRole("link", { name: formatMessage(entitiesText.openContentAria, { title: "@林疏影" }) })).toBeTruthy();
  expect(document.body.textContent ?? "").not.toContain("morning://");
});

it("shows em-dash instead of Indexing or Not backed up when messageCount30d is null on an unbacked channel in QuickPeek and Detail (M1)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, contact: 1, group: 0, recorded: 0, archived: 0, strangers: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "工作Discord", online: true, count: 1 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "alice_dc",
            name: "林疏影",
            labels: [],
            accountCount: 1,
            refCount: 0,
          },
        ],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            sourceID: "alice_dc",
            name: "林疏影",
          },
        ],
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({ items: [], hasMoreAfter: false, coverage: { unbackedChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({ items: [], coverage: { unbackedChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup("/entities");
  await screen.findByText("林疏影");
  fireEvent.keyDown(window, { key: " " });

  const peek = await screen.findByRole("region", { name: "林疏影" });
  expect(within(peek).queryByText(/未备份|Not backed up/)).toBeNull();
  expect(within(peek).queryByText(entitiesText.metricIndexPending)).toBeNull();
  expect(await within(peek).findByText("—")).toBeTruthy();

  fireEvent.click(within(peek).getByRole("button", { name: entitiesText.openFullDetail }));
  const metrics = await waitFor(() => {
    const el = document.querySelector("[data-overview-metrics]") as HTMLElement | null;
    expect(el).toBeTruthy();
    return el!;
  });
  expect(within(metrics).queryByText(/未备份|Not backed up/)).toBeNull();
  expect(within(metrics).queryByText(entitiesText.metricIndexPending)).toBeNull();
  expect(within(metrics).getAllByText("—").length).toBeGreaterThan(0);
});

it("implements 7-item live tuning: channel terminology, inline subline metadata, activity default sort, friends view, exact total, preserved filters, and context-aware coverage", async () => {
  const dirQueries: Array<Record<string, unknown>> = [];
  const summaryQueries: Array<Record<string, unknown>> = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      summaryQueries.push(q);
      return ok({
        counts: { all: 36373, recorded: 938, friends: 1059, contact: 35860, group: 513, strangers: 34220, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", displayName: "个人Discord", online: true, count: 36373 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      dirQueries.push(q);
      if (q.friendsOnly) {
        return ok({
          total: 1059,
          items: [
            {
              identityURI: ALICE_DC,
              channelID: "ch_dc",
              channelType: "discord",
              kind: "contact",
              sourceID: "uid_hidden_raw_id",
              name: "林疏影",
              nickName: "小影",
              country: "中国",
              province: "浙江",
              city: "杭州",
              signature: "长期主义",
              isFriend: true,
              refCount: 2,
            },
          ],
          pagination: { has_more_after: true, after_cursor: "cur_1" },
          coverage: { excludedChannels: [] },
        });
      }
      return ok({
        total: 36373,
        items: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "uid_hidden_raw_id",
            name: "林疏影",
            nickName: "小影",
            country: "中国",
            province: "浙江",
            city: "杭州",
            signature: "长期主义",
            isFriend: true,
            refCount: 2,
          },
          {
            identityURI: GRP_1,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "group",
            sourceID: "grp_raw_id",
            name: "核心项目群",
            memberCount: 473,
            announcement: "每周三上午十点对齐进度",
            refCount: 1,
          },
          {
            identityURI: BOB_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "uid_never_display_raw",
            name: "陈志远",
            refCount: 0,
          },
        ],
        pagination: { has_more_after: true, after_cursor: "cur_all_1" },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({
        items: [
          {
            messageURI: "morning://channels/ch_dc/sessions/s1/messages/m1",
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "s1",
            sessionName: "林疏影",
            sessionKind: "dm",
            messageID: "m1",
            senderID: "alice_dc",
            time: "2026-12-16T10:00:00Z",
            type: "text",
            content: "在线实时拉取的发言",
            viaAccountURI: ALICE_DC,
          },
        ],
        hasMoreAfter: false,
        coverage: { liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({ items: [], coverage: { liveChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        unscopedCount: 0,
        hasMoreAfter: false,
        coverage: { unbackedChannels: ["ch_dc"] },
      });
    }
    return ok({ items: [] });
  }) as never);

  setup("/entities");
  await screen.findByText("林疏影");

  expect(document.body.textContent).not.toContain("渠道");
  expect(screen.queryByText(/含群内陌生人|Include group strangers/)).toBeNull();
  expect(screen.getByText(formatMessage(entitiesText.itemsCount, { count: 36373 }))).toBeTruthy();
  expect(screen.getByText(/3 \/ 36373/)).toBeTruthy();

  const headers = Array.from(document.querySelectorAll("thead th")).map((th) => th.textContent?.trim());
  expect(headers).not.toContain("通道");
  expect(headers).not.toContain("渠道");

  const rail = document.querySelector("[data-directory-rail]") as HTMLElement;
  expect(within(rail).queryByText(entitiesText.peopleGroups)).toBeNull();
  expect(within(rail).getByText("1059")).toBeTruthy();

  const sortSelect = screen.getByLabelText(entitiesText.sortBy) as HTMLSelectElement;
  expect(sortSelect.value).toBe("activity");
  const optionLabels = Array.from(sortSelect.options).map((o) => o.textContent);
  expect(optionLabels).toEqual([
    entitiesText.sortActivity,
    entitiesText.sortDefault,
    entitiesText.sortRefs,
    entitiesText.sortName,
  ]);
  expect(summaryQueries[0]).toMatchObject({ collapsePersons: true, includeMembers: true });
  expect(dirQueries[0]).toMatchObject({ sort: "activity", includeMembers: true });

  expect(document.body.textContent).not.toContain("uid_never_display_raw");
  expect(screen.getByText("小影")).toBeTruthy();
  expect(screen.getByText("中国 · 浙江 · 杭州")).toBeTruthy();
  expect(screen.getByText("长期主义")).toBeTruthy();
  expect(screen.getByText("473 人")).toBeTruthy();
  expect(screen.getByText("每周三上午十点对齐进度")).toBeTruthy();

  fireEvent.click(within(rail).getByRole("button", { name: new RegExp(entitiesText.friends) }));
  fireEvent.change(sortSelect, { target: { value: "refs" } });
  await waitFor(() => {
    expect(dirQueries.some((q) => q.friendsOnly === true && q.sort === "refs")).toBe(true);
  });

  fireEvent.click(await screen.findByText("林疏影"));
  await screen.findByText(entitiesText.tabOverview);
  expect(screen.queryByRole("button", { name: /^返回$|^Back$/ })).toBeNull();
  expect(screen.queryByText(/暂无法查看历史发言/)).toBeNull();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabMessages) }));
  expect(await screen.findByText("在线实时拉取的发言")).toBeTruthy();
  expect(screen.queryByText(/直接从在线通道实时读取最近发言/)).toBeNull();
  expect(screen.queryByText(/暂无法查看历史发言/)).toBeNull();

  fireEvent.click(screen.getByRole("tab", { name: new RegExp(entitiesText.tabContent) }));
  expect(screen.queryByText(/暂无法检索本地备份文件/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${entitiesText.contentKindFile}`) }));
  expect(await screen.findByText(/暂无法检索本地备份文件/)).toBeTruthy();
  expect(screen.queryByText(/暂无法查看历史发言/)).toBeNull();

  const breadcrumb = document.querySelector("[data-entity-breadcrumb]") as HTMLElement;
  fireEvent.click(within(breadcrumb).getByRole("button", { name: entitiesText.peopleGroups }));
  await waitFor(() => {
    const restoredSort = screen.getByLabelText(entitiesText.sortBy) as HTMLSelectElement;
    expect(restoredSort.value).toBe("refs");
  });
  const restoredRail = document.querySelector("[data-directory-rail]") as HTMLElement;
  expect(
    within(restoredRail)
      .getByRole("button", { name: new RegExp(entitiesText.friends) })
      .getAttribute("aria-current"),
  ).toBe("page");
});

it("shows only unavailable notice when live sessions succeed but messages fail (M4 case 1)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({
        items: [
          {
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "ses_dm",
            sessionURI: "morning://channels/ch_dc/sessions/ses_dm",
            kind: "dm",
            name: "林疏影",
            viaAccountURI: ALICE_DC,
          },
        ],
        coverage: { liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({
        items: [],
        hasMoreAfter: false,
        coverage: { unavailableChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        unscopedCount: 0,
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&tab=messages`);
  await screen.findByText(entitiesText.noRecentMessages);
  const notice = document.querySelector("[data-coverage-notice]") as HTMLElement;
  expect(notice).toBeTruthy();
  expect(notice.textContent).toContain("工作Discord");
  expect(notice.textContent).toContain("暂不可用");
  expect(notice.textContent).not.toContain("直接从在线通道实时读取");
  expect(notice.textContent).not.toContain("尚未开启备份");
});

it("preserves page 1 messages and surfaces unavailable notice when load more fails (M4 case 2)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({ items: [], coverage: { liveChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/messages") {
      if (q.after === "cur_page_1") {
        return ok({
          items: [],
          hasMoreAfter: false,
          coverage: { unavailableChannels: ["ch_dc"] },
        });
      }
      return ok({
        items: [
          {
            messageURI: "morning://channels/ch_dc/sessions/s1/messages/m1",
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "s1",
            sessionName: "林疏影",
            sessionKind: "dm",
            messageID: "m1",
            senderID: "alice_dc",
            time: "2026-12-16T10:00:00Z",
            type: "text",
            content: "第一页已加载的实时发言",
            viaAccountURI: ALICE_DC,
          },
        ],
        hasMoreAfter: true,
        afterCursor: "cur_page_1",
        coverage: { liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        unscopedCount: 0,
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&tab=messages`);
  expect(await screen.findByText("第一页已加载的实时发言")).toBeTruthy();
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: entitiesText.loadMoreMessages }));
  await waitFor(() => {
    const notice = document.querySelector("[data-coverage-notice]") as HTMLElement;
    expect(notice?.textContent).toContain("暂不可用");
  });
  expect(screen.getByText("第一页已加载的实时发言")).toBeTruthy();
  const finalNotice = document.querySelector("[data-coverage-notice]") as HTMLElement;
  expect(finalNotice.textContent).not.toContain("直接从在线通道实时读取");
});

it("shows clean empty state without live or unbacked notice when switching a 0-group online contact to group messages (M4 case 3)", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    const q = opts?.params?.query ?? {};
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({ items: [], coverage: { liveChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/messages") {
      if (q.sessionKind === "group") {
        return ok({ items: [], hasMoreAfter: false, coverage: {} });
      }
      return ok({
        items: [
          {
            messageURI: "morning://channels/ch_dc/sessions/s1/messages/m1",
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "s1",
            sessionName: "林疏影",
            sessionKind: "dm",
            messageID: "m1",
            senderID: "alice_dc",
            time: "2026-12-16T10:00:00Z",
            type: "text",
            content: "私聊实时发言",
            viaAccountURI: ALICE_DC,
          },
        ],
        hasMoreAfter: false,
        coverage: { liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        unscopedCount: 0,
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}&tab=messages`);
  expect(await screen.findByText("私聊实时发言")).toBeTruthy();
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: entitiesText.messageScopeGroup }));
  await screen.findByText(entitiesText.noRecentMessages);
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();
});

it("persists People & Groups rail state to morning-entities-rail-open, toggles with Cmd+Shift+\\, and opens overlay drawer below 960px", async () => {
  localStorage.clear();
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/directory/summary") {
      return ok({ counts: { all: 1, recorded: 0, friends: 0, contact: 1, group: 0, pendingMerge: 0, archived: 0 }, channels: [], labels: [], pinned: [] });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [
          {
            identityURI: "morning://identities/contact/ch_1/u_1",
            kind: "contact",
            name: "林疏影",
            channelID: "ch_1",
            channelType: "feishu",
            sourceID: "u_1",
            recorded: true,
          },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: "morning://identities/contact/ch_1/u_1",
        kind: "contact",
        name: "林疏影",
        stats: { messageCount30d: 1, groupCount: 0, refCount: 0, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/content") {
      return ok({
        scope: "all",
        unscopedCount: 0,
        hasMoreAfter: false,
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        items: [],
      });
    }
    return ok({ items: [] });
  }) as never);

  const prevMatchMedia = window.matchMedia;
  let wide = true;
  const listeners = new Set<() => void>();
  window.matchMedia = ((query: string) => ({
    matches: query.includes("min-width: 960px") ? wide : query.includes("reduce"),
    media: query,
    onchange: null,
    addEventListener: (_: string, fn: () => void) => listeners.add(fn),
    removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;

  try {
    const { router } = setup("/entities");
    await waitFor(() => expect(document.querySelector("[data-directory-rail]")).not.toBeNull());

    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    await waitFor(() => expect(document.querySelector("[data-directory-rail]")).toBeNull());
    expect(localStorage.getItem("morning-entities-rail-open")).toBe("false");

    fireEvent.keyDown(window, { key: "[" });
    await waitFor(() => expect(document.querySelector("[data-directory-rail]")).not.toBeNull());
    expect(localStorage.getItem("morning-entities-rail-open")).toBe("true");

    wide = false;
    act(() => {
      for (const fn of listeners) fn();
    });
    expect(document.querySelector("[data-directory-rail-drawer]")).toBeNull();
    fireEvent.keyDown(window, { key: "\\", code: "Backslash", ctrlKey: true, shiftKey: true });
    const drawer = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-directory-rail-drawer]");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(drawer.className).toContain("w-subnav");
    expect(document.querySelector("[data-directory-rail-backdrop]")).not.toBeNull();

    const drawerBtn = within(drawer).getAllByRole("button")[0];
    drawerBtn.focus();
    fireEvent.keyDown(drawerBtn, { key: "Enter" });
    fireEvent.keyDown(drawerBtn, { key: " " });
    expect(router.state.location.pathname).toBe("/entities");
    expect(document.querySelector("[data-quick-peek-drawer]")).toBeNull();

    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(document.querySelector("[data-directory-rail-drawer]")).toBeNull());

    fireEvent.keyDown(window, { key: "[" });
    await waitFor(() => expect(document.querySelector("[data-directory-rail-drawer]")).not.toBeNull());
    fireEvent.keyDown(window, { key: "[" });
    await waitFor(() => expect(document.querySelector("[data-directory-rail-drawer]")).toBeNull());

    wide = true;
    act(() => {
      for (const fn of listeners) fn();
    });
    const rail = await waitFor(() => {
      const el = document.querySelector<HTMLElement>("[data-directory-rail]");
      expect(el).not.toBeNull();
      return el!;
    });
    const railBtn = within(rail).getAllByRole("button")[0];
    railBtn.focus();
    expect(document.activeElement).toBe(railBtn);

    const openMenu = document.createElement("div");
    openMenu.setAttribute("role", "menu");
    openMenu.setAttribute("data-state", "open");
    const menuItem = document.createElement("button");
    menuItem.setAttribute("role", "menuitem");
    menuItem.textContent = "Menu Item";
    openMenu.appendChild(menuItem);
    document.body.appendChild(openMenu);
    try {
      menuItem.focus();
      expect(document.activeElement).toBe(menuItem);
      const downEvt = new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true });
      menuItem.dispatchEvent(downEvt);
      expect(downEvt.defaultPrevented).toBe(false);
      expect(document.activeElement).toBe(menuItem);
      const upEvt = new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true });
      menuItem.dispatchEvent(upEvt);
      expect(upEvt.defaultPrevented).toBe(false);
      expect(document.activeElement).toBe(menuItem);
    } finally {
      openMenu.remove();
    }

    railBtn.focus();
    expect(document.activeElement).toBe(railBtn);
    fireEvent.keyDown(railBtn, { key: "ArrowDown" });
    expect(document.activeElement).not.toBe(railBtn);
    fireEvent.keyDown(window, { key: "Enter" });
    expect(await screen.findByRole("heading", { name: "林疏影" })).toBeTruthy();
  } finally {
    window.matchMedia = prevMatchMedia;
    localStorage.clear();
  }
});

it("awaits pending sessions before navigating on Open Chat, hydrates pending 30d stats, renders recent-message skeletons, and uses compact directory column breakpoints", async () => {
  let resolveSessions!: (value: unknown) => void;
  let resolveMessages!: (value: unknown) => void;
  let resolveStats!: (value: unknown) => void;
  const sessionsPromise = new Promise((r) => { resolveSessions = r; });
  const messagesPromise = new Promise((r) => { resolveMessages = r; });
  const statsPromise = new Promise((r) => { resolveStats = r; });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, recorded: 1, friends: 1, contact: 1, group: 0, strangers: 0, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", online: true, count: 1 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        total: 1,
        items: [
          {
            identityURI: ALICE_DC,
            channelID: "ch_dc",
            channelType: "discord",
            kind: "contact",
            sourceID: "user_alpha",
            name: "林疏影",
            refCount: 3,
            matchField: "sourceID",
            matchKind: "exact",
            matchValue: "user_alpha",
          },
        ],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "user_alpha",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "user_alpha", name: "林疏影" }],
        stats: { messageCount30d: null, messageCount30dPending: true, groupCount: 2, refCount: 3, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return await sessionsPromise;
    }
    if (path === "/api/v1/identities/messages") {
      return await messagesPromise;
    }
    if (path === "/api/v1/identities/stats") {
      return await statsPromise;
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 3, document: 3, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        unscopedCount: 3,
        hasMoreAfter: false,
      });
    }
    return ok({ items: [] });
  }) as never);

  const { router } = setup("/entities");
  await screen.findByText("林疏影");

  const rail = document.querySelector("[data-directory-rail]") as HTMLElement;
  expect(rail.className).toContain("w-subnav");
  expect(rail.className).toContain("bg-sidebar");
  expect(rail.className).not.toContain("bg-sidebar/60");
  expect(rail.className).toContain("border-border-subtle");
  const ths = Array.from(document.querySelectorAll("thead th"));
  expect(ths.some((th) => th.className.includes("@[500px]/entities-table:table-cell"))).toBe(true);
  expect(ths.some((th) => th.className.includes("@[600px]/entities-table:table-cell"))).toBe(true);
  expect(ths.some((th) => th.className.includes("@[860px]"))).toBe(false);

  fireEvent.click(screen.getByText("林疏影"));
  await screen.findByText(entitiesText.tabOverview);

  expect(document.querySelector("[data-recent-messages-skeleton]")).toBeTruthy();
  expect(screen.queryByText(entitiesText.noRecentMessages)).toBeNull();
  expect(within(document.querySelector("[data-overview-metrics]") as HTMLElement).getByText("3")).toBeTruthy();

  const openChatBtn = screen.getByRole("button", { name: entitiesText.openChat });
  fireEvent.click(openChatBtn);
  expect(router.state.location.pathname).toBe("/entities");

  resolveStats(ok({ messageCount30d: 500, messageCount30dApprox: true, coverage: { liveChannels: ["ch_dc"] } }));
  await waitFor(() => {
    expect(within(document.querySelector("[data-overview-metrics]") as HTMLElement).getByText("500+")).toBeTruthy();
  });

  resolveMessages(ok({ items: [], hasMoreAfter: false, coverage: { liveChannels: ["ch_dc"] } }));
  resolveSessions(ok({
    items: [
      {
        sessionURI: "morning://channels/ch_dc/sessions/user_alpha",
        channelID: "ch_dc",
        channelType: "discord",
        sessionID: "user_alpha",
        name: "林疏影",
        kind: "dm",
        viaAccountURI: ALICE_DC,
      },
    ],
    coverage: { liveChannels: ["ch_dc"] },
  }));

  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/chat/ch_dc/user_alpha");
  });
});

it("does not treat session errors or unavailable/incomplete channels as empty history on Open Chat and Analyze (M7)", async () => {
  const errSpy = vi.spyOn(toast, "error").mockImplementation(() => "" as never);
  const infoSpy = vi.spyOn(toast, "info").mockImplementation(() => "" as never);
  let mode: "error" | "unavailable" | "empty" = "error";
  let resolveSessions!: (value: unknown) => void;
  let rejectSessions!: (reason?: unknown) => void;
  let pendingSessions = new Promise((res, rej) => {
    resolveSessions = res;
    rejectSessions = rej;
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 2, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/sessions") {
      if (mode === "error") {
        return await pendingSessions;
      }
      if (mode === "unavailable") {
        return ok({ items: [], coverage: { unavailableChannels: ["ch_dc"] } });
      }
      return ok({ items: [], coverage: {} });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const { router, query } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  await screen.findByText(entitiesText.tabOverview);

  fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
  rejectSessions(new Error("HTTP 500"));
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(1);
  });
  expect(infoSpy).not.toHaveBeenCalled();
  expect(router.state.location.pathname).toBe("/entities");

  mode = "unavailable";
  await query.invalidateQueries({ queryKey: ["identity-sessions"] });
  fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(2);
  });
  expect(infoSpy).not.toHaveBeenCalled();
  expect(router.state.location.pathname).toBe("/entities");

  fireEvent.click(screen.getByRole("button", { name: entitiesText.analyzeSummarize }));
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(3);
  });
  expect(router.state.location.pathname).toBe("/entities");

  mode = "empty";
  await query.invalidateQueries({ queryKey: ["identity-sessions"] });
  fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
  await waitFor(() => {
    expect(router.state.location.pathname).toBe("/channels/ch_dc");
  });
  expect(infoSpy).toHaveBeenCalledTimes(1);
  void resolveSessions;
});

it("guards late async Open Chat and Analyze responses across unmount, entity switch, and scope change (M8)", async () => {
  const errSpy = vi.spyOn(toast, "error").mockImplementation(() => "" as never);
  const infoSpy = vi.spyOn(toast, "info").mockImplementation(() => "" as never);
  let resolveSessionsA!: (value: unknown) => void;
  let resolveSessionsScope!: (value: unknown) => void;
  let resolveSessionsSwitch!: (value: unknown) => void;
  let sessionCall = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string, opts?: { params?: { query?: { uri?: string; scope?: string } } }) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "Discord", online: true },
          { id: "ch_fs", type: "feishu", name: "飞书", online: true },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 2, recorded: 2, friends: 2, contact: 2, group: 0, strangers: 0, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", online: true, count: 2 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        total: 2,
        items: [
          { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "alice_dc", name: "林疏影", refCount: 0 },
          { identityURI: BOB_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "bob_dc", name: "周沉", refCount: 0 },
        ],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      const u = opts?.params?.query?.uri ?? ALICE_DC;
      if (u === BOB_DC) {
        return ok({
          identityURI: BOB_DC,
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "bob_dc",
          name: "周沉",
          labels: [],
          accounts: [{ identityURI: BOB_DC, channelID: "ch_dc", channelType: "discord", sourceID: "bob_dc", name: "周沉" }],
          stats: { messageCount30d: 1, groupCount: 0, refCount: 0, relationCount: 0 },
          coverage: {},
        });
      }
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        person: {
          personID: "p_alice",
          accountCount: 2,
          accounts: [
            { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
            { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影" },
          ],
        },
        accounts: [
          { identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" },
          { identityURI: ALICE_FS, channelID: "ch_fs", channelType: "feishu", sourceID: "alice_fs", name: "林疏影" },
        ],
        stats: { messageCount30d: 3, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/sessions") {
      sessionCall += 1;
      if (sessionCall === 1) {
        return await new Promise((r) => {
          resolveSessionsA = r;
        });
      }
      if (sessionCall === 2) {
        return await new Promise((r) => {
          resolveSessionsScope = r;
        });
      }
      if (sessionCall === 3) {
        return await new Promise((r) => {
          resolveSessionsSwitch = r;
        });
      }
      return ok({ items: [], coverage: {} });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const { router } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  await screen.findByText(entitiesText.tabOverview);

  fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
  await router.navigate({ to: "/entities", search: {} });
  await waitFor(() => {
    expect(document.querySelector("[data-overview-metrics]")).toBeNull();
  });

  resolveSessionsA(ok({
    items: [{ sessionURI: "morning://channels/ch_dc/sessions/alice_room", channelID: "ch_dc", channelType: "discord", sessionID: "alice_room", name: "林疏影", kind: "dm", viaAccountURI: ALICE_DC }],
    coverage: {},
  }));
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  expect(router.state.location.pathname).toBe("/entities");
  expect(errSpy).not.toHaveBeenCalled();
  expect(infoSpy).not.toHaveBeenCalled();

  await router.navigate({ to: "/entities", search: { uri: ALICE_DC } });
  await screen.findByText(entitiesText.tabOverview);
  fireEvent.click(screen.getByRole("button", { name: entitiesText.analyzeSummarize }));
  fireEvent.click(screen.getByRole("button", { name: "飞书" }));
  resolveSessionsScope(ok({ items: [], coverage: {} }));
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  expect(router.state.location.pathname).toBe("/entities");
  expect(errSpy).not.toHaveBeenCalled();
  expect(infoSpy).not.toHaveBeenCalled();

  fireEvent.click(await screen.findByRole("button", { name: entitiesText.openChat }));
  await router.navigate({ to: "/entities", search: { uri: BOB_DC } });
  await screen.findByRole("heading", { name: "周沉" });
  resolveSessionsSwitch(ok({
    items: [{ sessionURI: "morning://channels/ch_fs/sessions/alice_fs", channelID: "ch_fs", channelType: "feishu", sessionID: "alice_fs", name: "林疏影", kind: "dm", viaAccountURI: ALICE_FS }],
    coverage: {},
  }));
  for (let i = 0; i < 6; i += 1) {
    await Promise.resolve();
  }
  expect(router.state.location.pathname).toBe("/entities");
  expect(errSpy).not.toHaveBeenCalled();
  expect(infoSpy).not.toHaveBeenCalled();
});

it("never leaks stale disabled statsQuery data into refreshed inline detail stats in Detail and QuickPeek (M9)", async () => {
  let detailStage = 0;
  let statsCalls = 0;

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, recorded: 1, friends: 1, contact: 1, group: 0, strangers: 0, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", online: true, count: 1 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        total: 1,
        items: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "alice_dc", name: "林疏影", refCount: 0 }],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      if (detailStage === 0) {
        return ok({
          identityURI: ALICE_DC,
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "alice_dc",
          name: "林疏影",
          labels: [],
          accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
          stats: { messageCount30d: null, messageCount30dPending: true, groupCount: 0, refCount: 0, relationCount: 0 },
          coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
        });
      }
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 4, messageCount30dApprox: false, messageCount30dPending: false, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/stats") {
      statsCalls += 1;
      return ok({ messageCount30d: 500, messageCount30dApprox: true, coverage: { liveChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/sessions") return ok({ items: [], coverage: {} });
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const { query } = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  await waitFor(() => {
    expect(within(document.querySelector("[data-overview-metrics]") as HTMLElement).getByText("500+")).toBeTruthy();
  });
  expect(statsCalls).toBe(1);

  detailStage = 1;
  await query.invalidateQueries({ queryKey: ["identity-detail"] });
  await waitFor(() => {
    const metrics = document.querySelector("[data-overview-metrics]") as HTMLElement;
    expect(metrics.textContent ?? "").toContain("4");
    expect(metrics.textContent ?? "").not.toContain("4+");
    expect(metrics.textContent ?? "").not.toContain("500+");
  });
  expect(statsCalls).toBe(1);

  cleanup();
  detailStage = 0;
  statsCalls = 0;
  const peekEnv = setup("/entities");
  await screen.findByText("林疏影");
  fireEvent.keyDown(window, { key: " " });
  await waitFor(() => {
    const drawer = document.querySelector("[data-quick-peek-drawer]") as HTMLElement;
    expect(drawer).toBeTruthy();
    expect(drawer.textContent ?? "").toContain("500+");
  });
  expect(statsCalls).toBe(1);

  detailStage = 1;
  await peekEnv.query.invalidateQueries({ queryKey: ["identity-detail"] });
  await waitFor(() => {
    const drawer = document.querySelector("[data-quick-peek-drawer]") as HTMLElement;
    expect(drawer.textContent ?? "").toContain("4");
    expect(drawer.textContent ?? "").not.toContain("4+");
    expect(drawer.textContent ?? "").not.toContain("500+");
  });
  expect(statsCalls).toBe(1);
});

it("aligns directory loading skeleton columns with real table and distinguishes Group ID badge on group sourceID matches", async () => {
  let resolveDirectory!: (value: unknown) => void;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, recorded: 0, friends: 0, contact: 0, group: 1, strangers: 0, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", online: true, count: 1 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return await new Promise((r) => {
        resolveDirectory = r;
      });
    }
    return ok({ items: [] });
  }) as never);

  setup("/entities");
  await waitFor(() => {
    const skeletonTable = document.querySelector("[data-directory-skeleton-table]") as HTMLElement;
    expect(skeletonTable).toBeTruthy();
    expect(skeletonTable.className).toContain("table-fixed");
    const firstRowCells = Array.from(skeletonTable.querySelectorAll("tbody tr:first-child td"));
    expect(firstRowCells).toHaveLength(5);
    expect(firstRowCells[2]?.className).toContain("@[600px]/entities-table:table-cell");
    expect(firstRowCells[3]?.className).toContain("@[440px]/entities-table:table-cell");
    expect(firstRowCells[4]?.className).toContain("@[500px]/entities-table:table-cell");
  });

  resolveDirectory(ok({
    total: 1,
    items: [
      {
        identityURI: GRP_1,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "group",
        sourceID: "room_99@group",
        name: "核心项目群",
        refCount: 0,
        matchField: "sourceID",
        matchKind: "exact",
        matchValue: "room_99@group",
      },
    ],
    pagination: { has_more_after: false },
    coverage: { excludedChannels: [] },
  }));

  await screen.findByText("核心项目群");
  expect(screen.getByText(`${entitiesText.groupId} · room_99@group`)).toBeTruthy();
});

it("waits for in-flight refetch on Refresh and forces network retry under 15s staleTime for Open Chat and Analyze (M7 R3)", async () => {
  const errSpy = vi.spyOn(toast, "error").mockImplementation(() => "" as never);
  const infoSpy = vi.spyOn(toast, "info").mockImplementation(() => "" as never);
  let sessionsCalls = 0;
  let rejectRefetch!: (reason?: unknown) => void;
  let refetchStarted = false;

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/channels/{channelID}/contacts/{contactID}") {
      return ok({ id: "alice_dc", name: "林疏影" });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 1, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/sessions") {
      sessionsCalls += 1;
      if (sessionsCalls === 1) {
        return ok({ items: [], coverage: {} });
      }
      if (sessionsCalls === 2) {
        refetchStarted = true;
        return await new Promise((_, rej) => {
          rejectRefetch = rej;
        });
      }
      if (sessionsCalls === 3) {
        throw new Error("HTTP 500 again");
      }
      return ok({
        items: [
          {
            sessionURI: "morning://channels/ch_dc/sessions/restored",
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "restored",
            name: "林疏影",
            kind: "dm",
            viaAccountURI: ALICE_DC,
          },
        ],
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const refetchEnv = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`, 15_000);
  await screen.findByText(entitiesText.tabOverview);
  await waitFor(() => {
    expect(sessionsCalls).toBe(1);
  });

  fireEvent.click(screen.getByRole("button", { name: entitiesText.refreshSource }));
  await waitFor(() => {
    expect(refetchStarted).toBe(true);
  });

  fireEvent.click(screen.getByRole("button", { name: entitiesText.openChat }));
  expect(refetchEnv.router.state.location.pathname).toBe("/entities");
  expect(infoSpy).not.toHaveBeenCalled();

  rejectRefetch(new Error("HTTP 500"));
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(1);
  });
  expect(refetchEnv.router.state.location.pathname).toBe("/entities");
  expect(infoSpy).not.toHaveBeenCalled();

  const openChatAfterError = screen.getByRole("button", { name: entitiesText.openChat }) as HTMLButtonElement;
  await waitFor(() => expect(openChatAfterError.disabled).toBe(false));
  fireEvent.click(openChatAfterError);
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(2);
  });
  expect(sessionsCalls).toBe(3);
  expect(refetchEnv.router.state.location.pathname).toBe("/entities");
  expect(infoSpy).not.toHaveBeenCalled();

  const analyzeAfterError = screen.getByRole("button", { name: entitiesText.analyzeSummarize }) as HTMLButtonElement;
  await waitFor(() => expect(analyzeAfterError.disabled).toBe(false));
  fireEvent.click(analyzeAfterError);
  await waitFor(() => {
    expect(sessionsCalls).toBe(4);
    expect(screen.getByRole("dialog")).toBeTruthy();
  });
  expect(refetchEnv.router.state.location.pathname).toBe("/entities");
  expect(infoSpy).not.toHaveBeenCalled();

  fireEvent.click(openChatAfterError);
  await waitFor(() => {
    expect(refetchEnv.router.state.location.pathname).toBe("/chat/ch_dc/restored");
  });
  expect(infoSpy).not.toHaveBeenCalled();

  cleanup();
  errSpy.mockClear();
  infoSpy.mockClear();
  let retryCalls = 0;
  let resolveFirstUnavailable!: (value: unknown) => void;
  const firstUnavailablePromise = new Promise((r) => {
    resolveFirstUnavailable = r;
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 1, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/sessions") {
      retryCalls += 1;
      if (retryCalls === 1) {
        return await firstUnavailablePromise;
      }
      return ok({
        items: [
          {
            sessionURI: "morning://channels/ch_dc/sessions/alice_room",
            channelID: "ch_dc",
            channelType: "discord",
            sessionID: "alice_room",
            name: "林疏影",
            kind: "dm",
            viaAccountURI: ALICE_DC,
          },
        ],
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const retryEnv = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`, 15_000);
  await screen.findByText(entitiesText.tabOverview);

  fireEvent.click(screen.getByRole("button", { name: entitiesText.openChat }));
  resolveFirstUnavailable(ok({ items: [], coverage: { unavailableChannels: ["ch_dc"] } }));
  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(1);
  });
  expect(retryCalls).toBe(1);

  fireEvent.click(screen.getByRole("button", { name: entitiesText.openChat }));
  await waitFor(() => {
    expect(retryEnv.router.state.location.pathname).toBe("/chat/ch_dc/alice_room");
  });
  expect(retryCalls).toBe(2);
});

it("keeps both Open Chat and Analyze buttons re-enabled when clicked alternately while sessions are pending (M8 R3)", async () => {
  const errSpy = vi.spyOn(toast, "error").mockImplementation(() => "" as never);
  let resolvePending!: (value: unknown) => void;
  let pendingPromise = new Promise((r) => {
    resolvePending = r;
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: 1, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: {},
      });
    }
    if (path === "/api/v1/identities/sessions") {
      return await pendingPromise;
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const env = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`, 15_000);
  await screen.findByText(entitiesText.tabOverview);

  const openChatBtn = screen.getByRole("button", { name: entitiesText.openChat }) as HTMLButtonElement;
  const analyzeBtn = screen.getByRole("button", { name: entitiesText.analyzeSummarize }) as HTMLButtonElement;

  fireEvent.click(openChatBtn);
  fireEvent.click(analyzeBtn);
  resolvePending(ok({ items: [], coverage: { unavailableChannels: ["ch_dc"] } }));

  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(1);
    expect(openChatBtn.disabled).toBe(false);
    expect(analyzeBtn.disabled).toBe(false);
  });
  expect(env.router.state.location.pathname).toBe("/entities");

  errSpy.mockClear();
  pendingPromise = new Promise((r) => {
    resolvePending = r;
  });
  fireEvent.click(analyzeBtn);
  fireEvent.click(openChatBtn);
  resolvePending(ok({ items: [], coverage: { unavailableChannels: ["ch_dc"] } }));

  await waitFor(() => {
    expect(errSpy).toHaveBeenCalledTimes(1);
    expect(openChatBtn.disabled).toBe(false);
    expect(analyzeBtn.disabled).toBe(false);
  });
  expect(env.router.state.location.pathname).toBe("/entities");
});

it("displays em-dash instead of 0 when async /identities/stats fails in Detail and QuickPeek, while preserving exact 0 (M9 R3)", async () => {
  let statsMode: "error" | "zero" = "error";

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({ items: [{ id: "ch_dc", type: "discord", name: "Discord", online: true }], pagination: {} });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 1, recorded: 1, friends: 1, contact: 1, group: 0, strangers: 0, archived: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "Discord", online: true, count: 1 }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      return ok({
        total: 1,
        items: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "alice_dc", name: "林疏影", refCount: 0 }],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ALICE_DC,
        channelID: "ch_dc",
        channelType: "discord",
        kind: "contact",
        sourceID: "alice_dc",
        name: "林疏影",
        labels: [],
        accounts: [{ identityURI: ALICE_DC, channelID: "ch_dc", channelType: "discord", sourceID: "alice_dc", name: "林疏影" }],
        stats: { messageCount30d: null, messageCount30dPending: true, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_dc"], liveChannels: ["ch_dc"] },
      });
    }
    if (path === "/api/v1/identities/stats") {
      if (statsMode === "error") {
        throw new Error("HTTP 500");
      }
      return ok({ messageCount30d: 0, messageCount30dApprox: false, coverage: { liveChannels: ["ch_dc"] } });
    }
    if (path === "/api/v1/identities/sessions") return ok({ items: [], coverage: {} });
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, unscopedCount: 0, hasMoreAfter: false });
    }
    return ok({ items: [] });
  }) as never);

  const detailEnv = setup(`/entities?uri=${encodeURIComponent(ALICE_DC)}`);
  await screen.findByText(entitiesText.tabOverview);
  await waitFor(() => {
    const labelEl = within(document.querySelector("[data-overview-metrics]") as HTMLElement).getByText(entitiesText.metricMessages30d);
    expect(labelEl.nextElementSibling?.textContent?.trim()).toBe("—");
  });

  statsMode = "zero";
  await detailEnv.query.invalidateQueries({ queryKey: ["identity-stats"] });
  await waitFor(() => {
    const labelEl = within(document.querySelector("[data-overview-metrics]") as HTMLElement).getByText(entitiesText.metricMessages30d);
    expect(labelEl.nextElementSibling?.textContent?.trim()).toBe("0");
  });

  cleanup();
  statsMode = "error";
  const peekEnv = setup("/entities");
  await screen.findByText("林疏影");
  fireEvent.keyDown(window, { key: " " });
  await waitFor(() => {
    const drawer = document.querySelector("[data-quick-peek-drawer]") as HTMLElement;
    expect(drawer).toBeTruthy();
    const labelEl = within(drawer).getByText(entitiesText.metricMessages30d);
    expect(labelEl.nextElementSibling?.textContent?.trim()).toBe("—");
  });

  statsMode = "zero";
  await peekEnv.query.invalidateQueries({ queryKey: ["identity-stats"] });
  await waitFor(() => {
    const drawer = document.querySelector("[data-quick-peek-drawer]") as HTMLElement;
    const labelEl = within(drawer).getByText(entitiesText.metricMessages30d);
    expect(labelEl.nextElementSibling?.textContent?.trim()).toBe("0");
  });
});

it("refreshes standalone /entities directory list and summary on directory.updated", async () => {
  const listeners = new Set<(event: CloudEvent) => void>();
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});

  let summaryCalls = 0;
  let directoryCalls = 0;
  let synced = false;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [{ id: "ch_dc", type: "discord", name: "工作 Discord", online: true }],
        pagination: {},
      });
    }
    if (path === "/api/v1/plugins") return ok({ items: [] });
    if (path === "/api/v1/directory/summary") {
      summaryCalls += 1;
      const n = synced ? 2 : 1;
      return ok({
        counts: { all: n, contact: n, group: 0, recorded: 0, archived: 0, strangers: 0, pendingMerge: 0 },
        channels: [{ channelID: "ch_dc", channelType: "discord", name: "工作 Discord", online: true, count: n }],
        labels: [],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      directoryCalls += 1;
      const items = [
        {
          identityURI: ALICE_DC,
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "alice_dc",
          name: "林疏影",
          accountCount: 1,
          labels: [],
        },
      ];
      if (synced) {
        items.push({
          identityURI: BOB_DC,
          channelID: "ch_dc",
          channelType: "discord",
          kind: "contact",
          sourceID: "bob_dc",
          name: "周明远",
          accountCount: 1,
          labels: [],
        });
      }
      return ok({
        items,
        pagination: { has_more_before: false, has_more_after: false },
        coverage: {},
      });
    }
    return ok({ items: [] });
  }) as never);

  setup("/entities");
  await screen.findByText("林疏影");
  expect(screen.queryByText("周明远")).toBeNull();
  expect(listeners.size).toBeGreaterThan(0);
  const initialSummaryCalls = summaryCalls;
  const initialDirectoryCalls = directoryCalls;

  synced = true;
  await act(async () => {
    listeners.forEach((fn) =>
      fn({
        id: "evt_dir_entities_1",
        source: "/channels/ch_dc",
        type: "directory.updated",
        data: { full: false, contacts: 1, groups: 0 },
      }),
    );
  });

  await screen.findByText("周明远");
  await waitFor(() => {
    expect(summaryCalls).toBeGreaterThan(initialSummaryCalls);
    expect(directoryCalls).toBeGreaterThan(initialDirectoryCalls);
  });
});

it("Wave 2B: unifies remote L1 entities, syncs URL filters, renders all 3 archiveReasons, and allows editing archived notes & labels", async () => {
  const dirCalls: Array<Record<string, unknown>> = [];
  const ARCHIVED_URI = "morning://channels/ch_hub_1/contacts/u_wangfang";
  vi.spyOn(client, "GET").mockImplementation((async (
    path: string,
    opts?: { params?: { query?: Record<string, unknown> } },
  ) => {
    if (path === "/api/v1/channels") {
      return ok({
        items: [
          { id: "ch_dc", type: "discord", name: "家庭Discord", online: true },
          { id: "ch_hub_1", type: "discord", name: "客服一号", online: true, remote: true, morningID: "mo_hub", morningName: "Team Hub" },
        ],
        pagination: {},
      });
    }
    if (path === "/api/v1/directory/summary") {
      return ok({
        counts: { all: 3, contact: 2, group: 1, recorded: 1, archived: 3, strangers: 0, pendingMerge: 2 },
        channels: [
          { channelID: "ch_dc", channelType: "discord", name: "家庭Discord", online: true, count: 1, remote: false },
          { channelID: "ch_hub_1", channelType: "discord", name: "客服一号", online: true, count: 2, remote: true, originMorningID: "mo_hub", originMorningName: "Team Hub" },
        ],
        labels: [{ label: "重点客户", count: 1 }],
        pinned: [],
      });
    }
    if (path === "/api/v1/directory") {
      const q = opts?.params?.query ?? {};
      dirCalls.push(q);
      if (q.archived) {
        return ok({
          items: [
            { identityURI: ARCHIVED_URI, channelID: "ch_hub_1", channelType: "discord", kind: "contact", sourceID: "u_wangfang", name: "王芳", orphaned: true, archiveReason: "channel_removed", remote: true, originMorningID: "mo_hub", originMorningName: "Team Hub", labels: ["重点客户"] },
            { identityURI: "morning://channels/ch_dis/contacts/u_zhao", channelID: "ch_dis", channelType: "discord", kind: "contact", sourceID: "u_zhao", name: "赵琳", orphaned: true, archiveReason: "channel_disabled", remote: true, originMorningID: "mo_nas", originMorningName: "办公室 NAS" },
            { identityURI: "morning://channels/ch_dc/contacts/u_wu", channelID: "ch_dc", channelType: "discord", kind: "contact", sourceID: "u_wu", name: "吴迪", orphaned: true, archiveReason: "source_missing" },
          ],
          pagination: { has_more_after: false },
          coverage: { excludedChannels: [] },
        });
      }
      return ok({
        items: [
          { identityURI: "morning://channels/ch_hub_1/contacts/u_chen", channelID: "ch_hub_1", channelType: "discord", kind: "contact", sourceID: "u_chen", name: "陈立", remote: true, originMorningID: "mo_hub", originMorningName: "Team Hub", channelOnline: true },
        ],
        pagination: { has_more_after: false },
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ARCHIVED_URI,
        channelID: "ch_hub_1",
        kind: "contact",
        sourceID: "u_wangfang",
        name: "王芳",
        orphaned: true,
        archiveReason: "channel_removed",
        channelRemote: true,
        originMorningName: "Team Hub",
        labels: ["重点客户"],
        note: "负责华东区续约",
        stats: { messageCount30d: 0, groupCount: 0, refCount: 3, relationCount: 0 },
      });
    }
    if (path === "/api/v1/identities/messages") return ok({ items: [], hasMoreAfter: false });
    if (path === "/api/v1/identities/sessions") return ok({ items: [], coverage: {} });
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") return ok({ items: [], counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 }, hasMoreAfter: false });
    return ok({ items: [] });
  }) as never);

  const putSpy = vi.spyOn(client, "PUT").mockResolvedValue(
    ok({ note: "更新后的归档备注", noteSource: "human", noteUpdatedAt: "2026-12-24T12:00:00Z" }) as never,
  );
  const postSpy = vi.spyOn(client, "POST").mockResolvedValue(
    ok({ writtenURIs: [ARCHIVED_URI] }) as never,
  );

  const env = setup("/entities?view=archived&archiveReason=channel_removed&morningID=mo_hub");
  expect(await screen.findByRole("link", { name: "王芳" })).toBeTruthy();
  expect(document.querySelector("[data-directory-remote-coverage]")).toBeNull();
  expect(dirCalls.some((q) => q.archived === true && q.archiveReason === "channel_removed" && q.morningID === "mo_hub")).toBe(true);

  const rows = Array.from(document.querySelectorAll("[data-directory-row]"));
  expect(rows[0]?.textContent).toContain(entitiesText.archiveReasonChannelRemoved);
  expect(rows[1]?.textContent).toContain(entitiesText.archiveReasonChannelDisabled);
  expect(rows[2]?.textContent).toContain(entitiesText.archiveReasonSourceMissing);
  expect(document.body.textContent).not.toContain("已删好友");

  const rail = document.querySelector("[data-directory-rail]") as HTMLElement;
  expect(rail.querySelector(".bg-warning-soft")).toBeNull();

  const filterGroup = document.querySelector("[data-archive-reason-filters]") as HTMLElement;
  fireEvent.click(within(filterGroup).getByRole("button", { name: entitiesText.archiveReasonChannelDisabled }));
  await waitFor(() => expect(env.router.state.location.searchStr).toContain("archiveReason=channel_disabled"));

  fireEvent.click(await screen.findByRole("link", { name: "王芳" }));
  expect(await screen.findByText(entitiesText.archivedSourceRemovedTitle)).toBeTruthy();
  expect((screen.getByRole("button", { name: entitiesText.openChat }) as HTMLButtonElement).disabled).toBe(true);

  const noteSection = document.querySelector("[data-entity-note-section]") as HTMLElement;
  fireEvent.click(within(noteSection).getByText("负责华东区续约"));
  const noteInput = await screen.findByLabelText(entitiesText.note);
  fireEvent.change(noteInput, { target: { value: "更新后的归档备注" } });
  fireEvent.blur(noteInput);
  await waitFor(() =>
    expect(putSpy).toHaveBeenCalledWith("/api/v1/identities/note", {
      body: { uri: ARCHIVED_URI, note: "更新后的归档备注" },
    }),
  );

  fireEvent.click(screen.getByRole("button", { name: entitiesText.addLabelShort }));
  const labelInput = screen.getByLabelText(entitiesText.addLabel);
  fireEvent.change(labelInput, { target: { value: "已跟进" } });
  fireEvent.submit(labelInput.closest("form")!);
  await waitFor(() =>
    expect(postSpy).toHaveBeenCalledWith("/api/v1/identities/annotate", {
      body: { uri: ARCHIVED_URI, scope: "all", addLabels: ["已跟进"] },
    }),
  );
});

it("archived channel_removed detail and quick peek distinguish connected, disconnected, and never-direct-linked origin devices without bogus backup notice", async () => {
  const ARCHIVED_URI = "morning://channels/ch_a0001/contacts/u_lin";
  let remotesResponse: Array<Record<string, unknown>> = [
    { id: "mo_mac", name: "Mac-Source", local: false, outboundConnected: true, inboundConnected: false, enabled: true },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/channels") return ok({ items: [], pagination: {} });
    if (path === "/api/v1/remotes") return ok({ items: remotesResponse });
    if (path === "/api/v1/directory/summary") {
      return ok({ total: 1, archivedCount: 1, pendingMerges: 0, labels: [], channels: [], pinned: [] });
    }
    if (path === "/api/v1/directory") {
      return ok({
        items: [
          {
            identityURI: ARCHIVED_URI,
            channelID: "ch_a0001",
            channelName: "商务Discord",
            channelType: "discord",
            kind: "contact",
            sourceID: "u_lin",
            name: "林小满",
            orphaned: true,
            archiveReason: "channel_removed",
            remote: true,
            originMorningID: "mo_mac",
            originMorningName: "Mac-Source",
          },
        ],
        pagination: {},
        coverage: { excludedChannels: [] },
      });
    }
    if (path === "/api/v1/identities/detail") {
      return ok({
        identityURI: ARCHIVED_URI,
        channelID: "ch_a0001",
        channelName: "商务Discord",
        channelType: "discord",
        kind: "contact",
        sourceID: "u_lin",
        name: "林小满",
        orphaned: true,
        archiveReason: "channel_removed",
        channelRemote: true,
        originMorningName: "Mac-Source",
        stats: { messageCount30d: null, groupCount: 0, refCount: 0, relationCount: 0 },
        coverage: { unbackedChannels: ["ch_a0001"] },
      });
    }
    if (path === "/api/v1/identities/messages") {
      return ok({ items: [], hasMoreAfter: false, coverage: { unbackedChannels: ["ch_a0001"] } });
    }
    if (path === "/api/v1/identities/sessions") {
      return ok({ items: [], coverage: { unbackedChannels: ["ch_a0001"] } });
    }
    if (path === "/api/v1/identities/groups") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/relations") return ok({ items: [], total: 0 });
    if (path === "/api/v1/identities/content") {
      return ok({
        items: [],
        counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
        hasMoreAfter: false,
        coverage: { unbackedChannels: ["ch_a0001"] },
      });
    }
    return ok({ items: [] });
  }) as never);

  const first = setup(`/entities?uri=${encodeURIComponent(ARCHIVED_URI)}`);
  expect(await screen.findByText(entitiesText.archivedSourceRemovedTitle)).toBeTruthy();
  const connectedLink = await screen.findByRole("link", { name: entitiesText.goRemoteDevices });
  expect(connectedLink.getAttribute("href")).toBe("/admin/remotes/mo_mac");
  expect(screen.queryByRole("link", { name: /重新连接 Mac-Source/ })).toBeNull();
  expect(document.body.textContent).toContain("商务Discord");
  expect(document.body.textContent).not.toContain("尚未开启备份");
  expect(document.body.textContent).not.toContain("ch_a0001");
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();
  cleanup();
  first.query.clear();

  remotesResponse = [
    { id: "mo_other", name: "Other-Hub", local: false, outboundConnected: true, inboundConnected: false, enabled: true },
  ];
  const absent = setup(`/entities?uri=${encodeURIComponent(ARCHIVED_URI)}`);
  expect(await screen.findByText(entitiesText.archivedSourceRemovedTitle)).toBeTruthy();
  const absentLink = await screen.findByRole("link", { name: entitiesText.goRemoteDevices });
  expect(absentLink.getAttribute("href")).toBe("/admin/remotes");
  expect(screen.queryByRole("link", { name: /重新连接 Mac-Source/ })).toBeNull();
  expect(document.body.textContent).not.toContain("尚未开启备份");
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();
  cleanup();
  absent.query.clear();

  const absentPeek = setup("/entities?view=archived");
  expect(await screen.findByRole("link", { name: "林小满" })).toBeTruthy();
  fireEvent.keyDown(window, { key: " " });
  const peekDrawer = await waitFor(() => {
    const el = document.querySelector("[data-quick-peek-drawer]");
    expect(el).toBeTruthy();
    return el as HTMLElement;
  });
  expect(await within(peekDrawer).findByRole("link", { name: entitiesText.goRemoteDevices })).toBeTruthy();
  expect(within(peekDrawer).queryByRole("link", { name: /重新连接 Mac-Source/ })).toBeNull();
  cleanup();
  absentPeek.query.clear();

  remotesResponse = [
    { id: "mo_mac", name: "Mac-Source", local: false, outboundConnected: false, inboundConnected: false, enabled: true },
  ];
  const disconnected = setup(`/entities?uri=${encodeURIComponent(ARCHIVED_URI)}`);
  expect(await screen.findByText(entitiesText.archivedSourceRemovedTitle)).toBeTruthy();
  const reconnectLink = await screen.findByRole("link", { name: "重新连接 Mac-Source" });
  expect(reconnectLink.getAttribute("href")).toBe("/admin/remotes");
  expect(document.body.textContent).not.toContain("尚未开启备份");
  expect(document.querySelector("[data-coverage-notice]")).toBeNull();
  disconnected.query.clear();
});
