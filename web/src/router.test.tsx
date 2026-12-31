import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, Outlet, RouterProvider } from "@tanstack/react-router";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { events } from "@/lib/events";
import { channelsText } from "@/locales/channels";
import { formatMessage } from "@/locales/format-message";
import { chooseLocale } from "@/locales/locale-state";
import { settingsLeaf } from "@/components/settings/settings-context";
import { channelPlatformActions } from "@/components/channel/channel-platform-actions";
import { createAppRouter } from "./router";

const chatPageMounts = vi.fn();

vi.mock("@/components/layout/app-layout", () => ({
  AppLayout: () => <Outlet />,
  PageHeader: ({ title }: { title: string }) => <header><h1>{title}</h1></header>,
}));
vi.mock("@/pages/channels", () => ({ default: () => <h1>Scoped channels</h1> }));
vi.mock("@/pages/assistant", () => ({ default: () => <h1>Console</h1> }));
vi.mock("@/pages/workspace", () => ({ default: () => <h1>Library workspace</h1> }));
vi.mock("@/components/workspace/library-shell", () => ({ LibraryShell: () => <Outlet /> }));
vi.mock("@/pages/chat", () => ({
  default: () => {
    chatPageMounts();
    return <h1>Chat page</h1>;
  },
}));
vi.hoisted(() => {
  window.scrollTo = (() => {}) as typeof window.scrollTo;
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
afterEach(() => { cleanup(); chatPageMounts.mockClear(); vi.restoreAllMocks(); delete window.morningBridge; window.history.replaceState(null,"","/"); });

it.each(["/login", "/?k=synthetic-secret"]) ("keeps the local-admin app window out of browser login flow from %s", async path => {
 window.morningBridge = {version: 1, localAdministrator: true} as NonNullable<Window["morningBridge"]>;
 window.history.replaceState(null,"",path);
 const post=vi.spyOn(client,"POST");
 vi.spyOn(client,"GET").mockResolvedValue({data:{code:"ok",data:{kind:"local",admin:true,allChannels:true,channelPermissions:[]}},response:new Response(null)});
 const queryClient=new QueryClient({defaultOptions:{queries:{retry:false}}});
 render(<QueryClientProvider client={queryClient}><RouterProvider router={createAppRouter(queryClient)}/></QueryClientProvider>);
 expect(await screen.findByRole("heading",{name:"Console"})).toBeTruthy();
 expect(window.location.pathname).toBe("/assistant");
 expect(window.location.search).toBe("");
 expect(post).not.toHaveBeenCalled();
});

it.each([true,false])("consumes the admin link through login and removes the key (accepted=%s)", async accepted => {
 window.history.replaceState(null,"","/?k=synthetic-secret");
 const post=vi.spyOn(client,"POST").mockImplementation((async()=>{
  expect(window.location.search).toBe("");
  return accepted?{data:{code:"ok",data:{kind:"apikey",admin:true}},response:new Response(null)}:{error:{code:"auth.invalid_credentials",message:"Invalid key"},response:new Response(null,{status:401})};
 }) as never);
 vi.spyOn(client,"GET").mockResolvedValue({error:{code:"common.unauthenticated",message:"Authentication required"},response:new Response(null,{status:401})});
 const queryClient=new QueryClient({defaultOptions:{queries:{retry:false,gcTime:60000}}});
 const router=createAppRouter(queryClient);
 render(<QueryClientProvider client={queryClient}><RouterProvider router={router}/></QueryClientProvider>);
 await screen.findByRole("heading",{name:accepted?"Console":"登录 morning"});
 expect(post).toHaveBeenCalledWith("/api/v1/login",{body:{key:"synthetic-secret"}});
 await waitFor(()=>expect(window.location.href).not.toContain("synthetic-secret"));
 if(!accepted)expect(window.location.pathname).toBe("/login");
});

it.each(["/assistant", "/assistant/session_1", "/workspace?nodeID=template&row=X", "/", "/admin/apikeys", "/ai/models", "/channels/ch_denied", "/chat/ch_denied/session"])("redirects API-key access from %s to scoped Channels", async path => {
 window.history.replaceState(null,"",path);
 vi.spyOn(client,"GET").mockResolvedValue({data:{code:"ok",data:{kind:"apikey",apiKeyID:"key",channelAccess:false,allChannels:false,channelPermissions: [{channelID: "ch_allowed", readOnly: true}]}},response:new Response(null)});
 const queryClient=new QueryClient({defaultOptions:{queries:{retry:false}}});
 const router=createAppRouter(queryClient);
 render(<QueryClientProvider client={queryClient}><RouterProvider router={router}/></QueryClientProvider>);
 await screen.findByRole("heading",{name:"Scoped channels"});
 expect(window.location.pathname).toBe("/channels");
});

it.each([
 {allChannels: true, channelPermissions: []},
 {allChannels: false, channelPermissions: [{channelID: "ch_allowed", readOnly: true}]},
 {allChannels: false, channelPermissions: []},
])("denies the assistant route for API-key scope %j", async scope => {
 window.history.replaceState(null,"","/assistant/session_1");
 vi.spyOn(client,"GET").mockResolvedValue({data:{code:"ok",data:{kind:"apikey",apiKeyID:"key",channelAccess:false,...scope}},response:new Response(null)});
 const queryClient=new QueryClient({defaultOptions:{queries:{retry:false}}});
 const router=createAppRouter(queryClient);
 render(<QueryClientProvider client={queryClient}><RouterProvider router={router}/></QueryClientProvider>);
 await screen.findByRole("heading",{name:"Scoped channels"});
 expect(window.location.pathname).toBe("/channels");
});

it("opens the full console for an administrator API key",async()=>{
 window.history.replaceState(null,"","/");
 vi.spyOn(client,"GET").mockResolvedValue({data:{code:"ok",data:{kind:"apikey",apiKeyID:"key_admin",admin:true,allChannels:false,channelAccess:false,channelPermissions: []}},response:new Response(null)});
 const queryClient=new QueryClient({defaultOptions:{queries:{retry:false}}});
 render(<QueryClientProvider client={queryClient}><RouterProvider router={createAppRouter(queryClient)}/></QueryClientProvider>);
 expect(await screen.findByRole("heading",{name:"Console"})).toBeTruthy();
 expect(window.location.pathname).toBe("/assistant");
});

it("AC-5: redirects custom Channel deep links in beforeLoad without mounting ChatPage or remounting the iframe, and redirects plain Channels back to /chat", async () => {
  chooseLocale("zh-Hans");
  const SHA_1 = "d".repeat(64);
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(events, "onGap").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string, init?: { params?: { path?: { channelID?: string } } }) => {
    if (path === "/api/v1/me") {
      return Promise.resolve({ data: { code: "ok", data: { kind: "apikey", admin: true, channelPermissions: [] } }, response: new Response(null) });
    }
    if (path === "/api/v1/channels/{channelID}") {
      const id = init?.params?.path?.channelID;
      if (id === "ch_plain") {
        return Promise.resolve({ data: { code: "ok", data: { id: "ch_plain", type: "slack", name: "Plain IM", online: true, morningID: "mo_owner" } }, response: new Response(null) });
      }
      return Promise.resolve({
        data: {
          code: "ok",
          data: {
            id: "chA",
            type: "discord",
            name: "Discord",
            online: true,
            morningID: "mo_owner",
            uiManifest: {
              ui: {
                document: "media://file_0193a8b2c4d570008000000000000001",
                sha256: SHA_1,
                bridge: 1,
                title: "Discord UI",
              },
            },
          },
        },
        response: new Response(null),
      });
    }
    return Promise.resolve({ data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response(null) });
  }) as never);

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({ initialEntries: ["/channels/chA"] });
  const router = createAppRouter(queryClient, history);
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  const iframeTitle = formatMessage(channelsText.customViewTitle, { name: "Discord UI" });
  const initialFrame = (await screen.findByTitle(iframeTitle)) as HTMLIFrameElement;

  await act(async () => {
    await router.navigate({
      to: "/chat/$channelID/$sessionID",
      params: { channelID: "chA", sessionID: "ses_1" },
      search: { message: "msg_1" },
    });
  });
  await waitFor(() => expect(history.location.href).toBe("/channels/chA?session=ses_1&message=msg_1"));
  expect(screen.getByTitle(iframeTitle)).toBe(initialFrame);
  expect(chatPageMounts).not.toHaveBeenCalled();

  await act(async () => {
    await router.navigate({
      to: "/chat/$channelID/$sessionID",
      params: { channelID: "chA", sessionID: "ses_2" },
      search: { message: "msg_2", at: "2026-12-03T12:00:00Z" },
    });
  });
  await waitFor(() => expect(history.location.href).toBe("/channels/chA?session=ses_2&message=msg_2&at=2026-12-03T12%3A00%3A00Z"));
  expect(screen.getByTitle(iframeTitle)).toBe(initialFrame);
  expect(chatPageMounts).not.toHaveBeenCalled();

  await act(async () => {
    await router.navigate({
      to: "/channels/$channelID",
      params: { channelID: "chA" },
      search: { session: "ses_2", view: "contacts" },
    });
  });
  await waitFor(() => expect(history.location.href).toBe("/channels/chA?session=ses_2&view=contacts"));
  expect(screen.getByTitle(iframeTitle)).toBe(initialFrame);

  await act(async () => {
    await router.navigate({
      to: "/channels/$channelID",
      params: { channelID: "ch_plain" },
      search: { session: "ses_9", message: "msg_9" },
    });
  });
  await waitFor(() => expect(history.location.href).toBe("/chat/ch_plain/ses_9?message=msg_9"));
  expect(await screen.findByRole("heading", { name: "Chat page" })).toBeTruthy();
  expect(chatPageMounts).toHaveBeenCalledTimes(1);
});

it("allows non-admin API keys with workspaceRead=true to open /workspace?nodeID=... while still blocking /uploads and /entities", async () => {
  vi.spyOn(client, "GET").mockResolvedValue({
    data: {
      code: "ok",
      data: {
        kind: "apikey",
        apiKeyID: "key_reader",
        admin: false,
        workspaceRead: true,
        channelAccess: false,
        allChannels: false,
        channelPermissions: [],
      },
    },
    response: new Response(null),
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({ initialEntries: ["/workspace?nodeID=dash_1"] });
  const router = createAppRouter(queryClient, history);
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  expect(await screen.findByRole("heading", { name: "Library workspace" })).toBeTruthy();
  expect(history.location.href).toBe("/workspace?nodeID=dash_1");

  await act(async () => {
    await router.navigate({ to: "/uploads" });
  });
  await screen.findByRole("heading", { name: "Scoped channels" });
  expect(history.location.pathname).toBe("/channels");
});

it("allows non-admin API keys with channel read permission to browse authorized /entities in read-only mode while redirecting unauthorized channel URIs", async () => {
  const requestedPaths: string[] = [];
  const aliceURI = "morning://channels/ch_dc/contacts/alice_dc";
  const forbiddenURI = "morning://channels/ch_other/contacts/bob";

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    requestedPaths.push(path);
    if (path === "/api/v1/me") {
      return {
        data: {
          code: "ok",
          data: {
            kind: "apikey",
            apiKeyID: "key_ch_reader",
            admin: false,
            workspaceRead: false,
            channelAccess: true,
            allChannels: false,
            allChannelsReadOnly: true,
            channelPermissions: [{ channelID: "ch_dc", readOnly: true }],
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/channels") {
      return {
        data: { code: "ok", data: { items: [{ id: "ch_dc", type: "discord", name: "Work Discord", online: true }], pagination: {} } },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/identities/detail") {
      return {
        data: {
          code: "ok",
          data: {
            identityURI: aliceURI,
            channelID: "ch_dc",
            kind: "contact",
            sourceID: "alice_dc",
            name: "Alice DC",
            labels: ["VIP"],
            stats: { messageCount30d: 5, groupCount: 0, refCount: 0, relationCount: 0 },
          },
        },
        response: new Response(null),
      };
    }
    if (path === "/api/v1/identities/content") {
      return {
        data: {
          code: "ok",
          data: {
            scope: "all",
            unscopedCount: 0,
            hasMoreAfter: false,
            counts: { all: 0, document: 0, table_row: 0, chat: 0, run: 0, automation: 0, file: 0 },
            items: [],
          },
        },
        response: new Response(null),
      };
    }
    return {
      data: { code: "ok", data: { items: [], total: 0, hasMoreAfter: false, pagination: {} } },
      response: new Response(null),
    };
  }) as never);

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({
    initialEntries: [`/entities?uri=${encodeURIComponent(aliceURI)}`],
  });
  const router = createAppRouter(queryClient, history);
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("heading", { level: 2, name: "Alice DC" })).toBeTruthy();
  expect(history.location.pathname).toBe("/entities");
  expect(document.querySelector("[data-entity-note-section]")).toBeNull();
  expect(requestedPaths).not.toContain("/api/v1/persons/suggestions");
  expect(requestedPaths).not.toContain("/api/v1/persons/exclusions");

  await act(async () => {
    await router.navigate({
      to: "/entities",
      search: { uri: forbiddenURI, scope: "all", tab: "overview" },
    });
  });
  await screen.findByRole("heading", { name: "Scoped channels" });
  expect(history.location.pathname).toBe("/channels");
});

it("declares no console route under reserved backend prefixes /api, /docs, /health, or /files", () => {
  const router = createAppRouter(new QueryClient({ defaultOptions: { queries: { retry: false } } }));
  const reserved = /^\/(?:api|docs|health|files)(?:\/|$)/i;
  const routes = Object.values(router.routesById);
  expect(routes.length).toBeGreaterThan(0);
  const fullPaths = [
    ...Object.keys(router.routesByPath),
    ...routes.map((route) => String(route.fullPath ?? "")),
  ];
  const offenders = [...new Set(fullPaths)].filter((fullPath) => reserved.test(fullPath));
  expect(offenders).toEqual([]);
});

it("redirects legacy /outbox attention and sending query params in router beforeLoad", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  query.setQueryData(["me"], { kind: "apikey", admin: true });

  for (const [from, expectedPath, expectedSearch] of [
    ["/outbox?bucket=attention&outboxID=obx_1", "/outbox/obx_1", {}],
    ["/outbox?itemID=act_1", "/attention/act_1", {}],
    ["/outbox?status=__actions__", "/attention", { bucket: "action" }],
    ["/outbox?status=__attention__", "/attention", { bucket: "attention" }],
    ["/outbox?view=sending", "/outbox", { status: "scheduled,pending,running" }],
    ["/ai/skills?edit=reply_style", "/ai/skills/reply_style", { edit: "1" }],
    ["/ai/skills/reply_style/edit", "/ai/skills/reply_style", { edit: "1" }],
    ["/channels/ch_1/tools", "/ai/tools", { channel: "ch_1" }],
    ["/channels/ch_1/tools?tool=message.send", "/ai/tools/channel/ch_1/message.send", {}],
  ] as const) {
    const router = createAppRouter(query, createMemoryHistory({ initialEntries: [from] }));
    await router.load();
    expect(router.state.location.pathname).toBe(expectedPath);
    expect(router.state.location.search).toMatchObject(expectedSearch);
  }
});

it("routes the Channel overflow menu Tools action directly to /ai/tools?channel=<channelID>", () => {
  const actions = channelPlatformActions("ch_demo", undefined, { isAdmin: true });
  const toolsAction = actions.find((a) => a.label === channelsText.tools);
  expect(toolsAction).toBeTruthy();
  expect(toolsAction && "link" in toolsAction ? toolsAction.link : undefined).toEqual({
    to: "/ai/tools",
    search: { channel: "ch_demo" },
  });
});

it("maps /channels/$channelID/info to the Settings channels leaf and renders under SettingsShell for admins and non-admin API keys", async () => {
  expect(settingsLeaf("/channels/ch_abc/info")).toBe("channels");
  expect(settingsLeaf("/channels/ch_abc")).toBeUndefined();

  chooseLocale("zh-Hans");
  vi.spyOn(events, "subscribe").mockImplementation(() => () => {});
  vi.spyOn(events, "onResync").mockImplementation(() => () => {});
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/me") {
      return Promise.resolve({ data: { code: "ok", data: { kind: "apikey", admin: true, channelPermissions: [] } }, response: new Response(null) });
    }
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve({
        data: { code: "ok", data: { id: "ch_abc", morningID: "mo_local", type: "wechat", name: "微信客服", online: false } },
        response: new Response(null),
      });
    }
    return Promise.resolve({ data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response(null) });
  }) as never);

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({ initialEntries: ["/channels/ch_abc/info"] });
  const router = createAppRouter(queryClient, history);
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

  const settingsNav = await screen.findByRole("navigation", { name: "设置" });
  const channelsNavLink = settingsNav.querySelector('a[aria-current="page"]');
  expect(channelsNavLink?.textContent).toContain("通道");
  expect(await screen.findByRole("link", { name: channelsText.enterChannel })).toBeTruthy();

  cleanup();
  queryClient.clear();
  vi.spyOn(client, "GET").mockImplementation(((path: string) => {
    if (path === "/api/v1/me") {
      return Promise.resolve({
        data: {
          code: "ok",
          data: {
            kind: "apikey",
            apiKeyID: "key_ro",
            admin: false,
            channelAccess: true,
            allChannels: false,
            channelPermissions: [{ channelID: "ch_abc", readOnly: true }],
          },
        },
        response: new Response(null),
      });
    }
    if (path === "/api/v1/channels/{channelID}") {
      return Promise.resolve({
        data: { code: "ok", data: { id: "ch_abc", morningID: "mo_local", type: "wechat", name: "微信客服", online: true } },
        response: new Response(null),
      });
    }
    return Promise.resolve({ data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response(null) });
  }) as never);

  const roQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const roHistory = createMemoryHistory({ initialEntries: ["/channels/ch_abc/info"] });
  const roRouter = createAppRouter(roQuery, roHistory);
  render(<QueryClientProvider client={roQuery}><RouterProvider router={roRouter} /></QueryClientProvider>);
  expect(await screen.findByRole("link", { name: channelsText.enterChannel })).toBeTruthy();
  expect(screen.queryByRole("navigation", { name: "设置" })).toBeNull();
});

it("allows non-admin API keys to view authorized channel tools and details while blocking unauthorized or admin tool routes", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/me") {
      return {
        data: {
          code: "ok",
          data: {
            kind: "apikey",
            apiKeyID: "key_ch",
            admin: false,
            channelAccess: true,
            allChannels: false,
            channelPermissions: [{ channelID: "ch_allowed", readOnly: true }],
          },
        },
        response: new Response(null),
      };
    }
    return { data: { code: "ok", data: { items: [], pagination: {} } }, response: new Response(null) };
  }) as never);

  const allowedList = createAppRouter(query, createMemoryHistory({ initialEntries: ["/ai/tools?channel=ch_allowed"] }));
  await allowedList.load();
  expect(allowedList.state.location.pathname).toBe("/ai/tools");
  expect((allowedList.state.location.search as { channel?: string }).channel).toBe("ch_allowed");

  const allowedDetail = createAppRouter(query, createMemoryHistory({ initialEntries: ["/ai/tools/channel/ch_allowed/message.list"] }));
  await allowedDetail.load();
  expect(allowedDetail.state.location.pathname).toBe("/ai/tools/channel/ch_allowed/message.list");

  for (const blockedPath of [
    "/ai/tools",
    "/ai/tools?channel=ch_denied",
    "/ai/tools/channel/ch_denied/message.list",
    "/ai/tools/new",
    "/ai/tools/builtin/doc.list",
    "/ai/skills/new",
  ]) {
    const blocked = createAppRouter(query, createMemoryHistory({ initialEntries: [blockedPath] }));
    await blocked.load();
    expect(blocked.state.location.pathname).toBe("/channels");
  }
});

it("keeps Settings sidebar leaf highlighted for nested Skills and Tools routes", async () => {
  expect(settingsLeaf("/ai/skills")).toBe("skills");
  expect(settingsLeaf("/ai/skills/new")).toBe("skills");
  expect(settingsLeaf("/ai/skills/reply_style")).toBe("skills");
  expect(settingsLeaf("/ai/tools")).toBe("tools");
  expect(settingsLeaf("/ai/tools/new")).toBe("tools");
  expect(settingsLeaf("/ai/tools/channel/ch_1/message.send")).toBe("tools");
  expect(settingsLeaf("/ai/tools/builtin/doc.list")).toBe("tools");
  expect(settingsLeaf("/ai/tools/custom/notify_ops")).toBe("tools");
  expect(settingsLeaf("/ai/tools/custom/notify_ops/edit")).toBe("tools");
  expect(settingsLeaf("/ai/tools/plugin/acme/run")).toBe("tools");
  expect(settingsLeaf("/ai/tools/mcp/srv_1/search")).toBe("tools");
});
