import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { shellText } from "@/locales/workspace";
import { createAppRouter } from "@/router";

vi.hoisted(() => {
  window.scrollTo = () => {};
  window.matchMedia = media => ({ matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false });
});

const projects = { id: "node_projects", kind: "directory", path: "/Projects", etag: "projects", links: [] };
const handbook = { id: "node_handbook", kind: "document", path: "/Projects/Design handbook.md", content: "Working agreements", etag: "handbook", links: [] };
const handbookMatch = { nodeID: handbook.id, parentID: projects.id, path: handbook.path, name: "Design handbook", kind: "document", updatedAt: "2026-12-30T10:00:00Z" };
const customers = { id: "node_customers", kind: "table", path: "/Projects/Customers.data", etag: "customers" };
const projectsMatch = { nodeID: projects.id, parentID: "node_root", path: projects.path, name: "Projects", kind: "directory", updatedAt: "2026-12-30T10:00:00Z", itemCount: 2 };
const customersMatch = { nodeID: customers.id, parentID: projects.id, path: customers.path, name: "Customers", kind: "table", updatedAt: "2026-12-30T10:00:00Z", itemCount: 0 };
const recentKey = "morning-library-recent";
const reply = (data: unknown) => ({ data: { code: "ok", data }, response: new Response() }) as never;
const palette = () => screen.getByRole("dialog", { name: "Quick open" });

async function setup(initial = "/workspace", empty = false, channels: unknown[] = []) {
  chooseLocale("en");
  window.history.replaceState(null, "", initial);
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    const query = (options as { params?: { query?: Record<string, string> } } | undefined)?.params?.query;
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/plugins") return reply({ items: [] });
    if (path === "/api/v1/morning") return reply({ name: "Fixture" });
    if (path === "/api/v1/channels") return reply({ items: channels, pagination: { has_more_after: false } });
    if (path === "/api/v1/outbox" || path === "/api/v1/automations" || path === "/api/v1/runs") return reply({ items: [], pagination: { has_more_after: false } });
    if (path === "/api/v1/channels/{channelID}") {
      const id = (options as { params?: { path?: { channelID?: string } } } | undefined)?.params?.path?.channelID;
      return reply((channels as { id: string }[]).find(ch => ch.id === id) ?? channels[0]);
    }
    if (path === "/api/v1/channels/{channelID}/sessions") return reply({ items: [], pagination: { has_more_after: false } });
    if (path === "/api/v1/directory") return reply({ items: [], pagination: { has_more_after: false } });
    if (path.endsWith("/files/list")) return reply(empty ? [] : query?.path === "/" ? [projects] : query?.path === projects.path ? [customers, handbook] : []);
    if (path.endsWith("/files") && (query?.path === handbook.path || query?.nodeID === handbook.id)) return reply(handbook);
    if (path.endsWith("/files") && (query?.path === customers.path || query?.nodeID === customers.id)) return reply(customers);
    if (path.endsWith("/files") && query?.path === projects.path) return reply(projects);
    if (path.endsWith("/files") && query?.nodeID === "node_deleted") {
      return { error: { code: "common.not_found", message: "Bound target is missing" }, response: new Response(null, { status: 404 }) } as never;
    }
    if (path.endsWith("/files")) return reply({ ...projects, path: "/", id: "node_root" });
    if (path.endsWith("/nodes")) return reply(query?.nameContains === "des" ? [handbookMatch, { nodeID: "node_note", parentID: "node_root", path: "/A Design note.md", name: "A Design note", kind: "document", updatedAt: "2026-12-30T09:00:00Z" }] : query?.nameContains === "cu" ? [customersMatch] : query?.nameContains ? [] : empty ? [] : [projectsMatch, customersMatch, handbookMatch]);
    if (path === "/api/v1/workspace/tables/{id}") return reply({});
    throw new Error(`Unexpected GET ${path}`);
  });
  vi.spyOn(client, "POST").mockImplementation(async (path, options) => {
    if (path === "/api/v1/messages/search") return reply({ groups: [], coverage: { searched: [], skipped: [] } });
    return reply({
      items: path === "/api/v1/workspace/search" && (options as { body: { query: string } })?.body.query === "zzzz"
        ? [{ reference: "morning://docs/node_handbook", title: "Body-only match", kind: "document", path: handbook.path, hits: [] }]
        : [],
      pagination: { has_more_after: false },
    });
  });
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createAppRouter(queries);
  render(<QueryClientProvider client={queries}><RouterProvider router={router} /></QueryClientProvider>);
  await screen.findByRole("heading", { name: empty ? "Your Library is empty" : initial === "/workspace" ? "Library" : "Design handbook" });
  return { user: userEvent.setup(), router };
}

afterEach(() => {
  cleanup();
  chooseLocale("");
  vi.restoreAllMocks();
  localStorage.removeItem(recentKey);
  localStorage.removeItem("morning-workspace-tree-expanded");
  window.history.replaceState(null, "", "/");
});

it("shows the ranked name and parent for a collapsed-folder match", async () => {
  const { user } = await setup();
  const rail = await screen.findByRole("complementary", { name: "Library" });
  expect(await within(rail).findByRole("button", { name: "Projects" })).toBeTruthy();
  expect(within(rail).queryByRole("button", { name: "Design handbook" })).toBeNull();
  await user.keyboard("{Meta>}k{/Meta}");
  const input = within(palette()).getByRole("combobox");
  expect(document.activeElement).toBe(input);
  await user.keyboard("des");
  const results = await within(palette()).findAllByRole("option");
  expect(results[0].textContent).toBe("Design handbookProjects");
  expect(results[0].querySelector("strong")?.textContent).toBe("Des");
  expect(results[1].textContent).toBe("A Design note");
});

it("opens the keyboard choice by stable ID and puts it first in Recent", async () => {
  const { user, router } = await setup();
  const destinations: string[] = [];
  router.subscribe("onBeforeNavigate", ({ toLocation }) => destinations.push(toLocation.href));
  localStorage.setItem(recentKey, JSON.stringify(["node_deleted"]));
  const trigger = screen.getByRole("button", { name: "Search Ctrl+K" });
  await user.click(trigger);
  expect(await within(palette()).findByText("No recent items")).toBeTruthy();
  expect(within(palette()).queryByRole("alert")).toBeNull();
  await user.keyboard("des");
  await within(palette()).findByRole("option", { name: /Design handbook/ });
  await user.keyboard("{ArrowDown}");
  expect(within(palette()).getByRole("option", { name: "A Design note", selected: true })).toBeTruthy();
  await user.keyboard("{ArrowUp}{Enter}");
  expect(await screen.findByRole("heading", { name: "Design handbook" })).toBeTruthy();
  expect(new URLSearchParams(window.location.search).get("nodeID")).toBe(handbook.id);
  expect(window.location.search).not.toContain(".md");
  expect(destinations).toEqual([`/workspace?nodeID=${handbook.id}`]);
  await user.click(trigger);
  const recent = await within(palette()).findAllByRole("option");
  expect(recent[0].textContent).toBe("Design handbookProjects");
  expect(JSON.parse(localStorage.getItem(recentKey)!)[0]).toMatchObject({ id: handbook.id, name: "Design handbook", kind: "document" });
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog", { name: "Quick open" })).toBeNull();
  await waitFor(() => expect(document.activeElement).toBe(trigger));
});

it("opens a document from a direct link with breadcrumb path and auto-collapsed rail", async () => {
  await setup(`/workspace?nodeID=${handbook.id}`);
  expect(await screen.findByRole("heading", { name: "Design handbook" })).toBeTruthy();
  const crumbNav = screen.getByRole("navigation", { name: shellText("ShellBreadcrumb") });
  expect(within(crumbNav).getByRole("button", { name: "Projects" })).toBeTruthy();
});

it("offers the document page actions together and confirms deletion by path", async () => {
  const { user } = await setup(`/workspace?nodeID=${handbook.id}`);
  await user.click(within(screen.getByRole("region", { name: shellText("ShellPageHeader") })).getByRole("button", { name: shellText("ShellPageActions") }));
  const menu = screen.getByRole("menu");
  expect(within(menu).getAllByRole("menuitem").map(item => item.textContent)).toEqual(["Rename", "Move to…", "Copy link", "Copy @reference", "View Markdown source", "Download .md", "Page info", "Delete…"]);
  expect(within(menu).getAllByRole("separator")).toHaveLength(2);
  await user.click(within(menu).getByRole("menuitem", { name: "Delete…" }));
  const confirm = await screen.findByRole("dialog", { name: /Delete.*Design handbook/ });
  expect(within(confirm).getByText("Projects / Design handbook.md")).toBeTruthy();
  expect(document.activeElement).toBe(within(confirm).getByRole("button", { name: "Cancel" }));
});

it("opens the selected table beside the current document without changing its URL", async () => {
  const initial = `/workspace?nodeID=${handbook.id}`;
  const { user } = await setup(initial);
  await user.keyboard("{Meta>}k{/Meta}cu");
  expect(await within(palette()).findByRole("option", { name: /Customers/ })).toBeTruthy();
  expect(within(palette()).getByText("open beside")).toBeTruthy();
  await user.keyboard("{Control>}{Enter}{/Control}");
  const side = await screen.findByRole("complementary", { name: "open beside" });
  expect(await within(side).findByRole("heading", { name: "Customers" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "Design handbook" })).toBeTruthy();
  expect(window.location.pathname + window.location.search).toBe(initial);
  await user.click(within(side).getByRole("button", { name: "Close" }));
  expect(screen.queryByRole("complementary", { name: "open beside" })).toBeNull();
});

it("shows an empty tree hint and no duplicate heading or empty-page menu", async () => {
  await setup("/workspace", true);
  expect(within(screen.getByRole("complementary", { name: "Library" })).getByText("Nothing here yet")).toBeTruthy();
  expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
  expect(within(screen.getByRole("region", { name: shellText("ShellPageHeader") })).queryByRole("button", { name: shellText("ShellPageActions") })).toBeNull();
});

it("offers full-text search instead of an error when names do not match", async () => {
  const { user } = await setup();
  await user.keyboard("{Control>}k{/Control}");
  await user.keyboard("zzzz");
  expect(await within(palette()).findByText("No matches")).toBeTruthy();
  expect(within(palette()).queryByRole("alert")).toBeNull();
  expect(within(palette()).getByRole("option", { name: "Search all content for “zzzz”" })).toBeTruthy();
  await user.keyboard("{Enter}");
  expect(await screen.findByRole("heading", { name: "Search all content" })).toBeTruthy();
  expect(new URLSearchParams(window.location.search).get("search")).toBe("zzzz");
  expect(await screen.findByText("Body-only match")).toBeTruthy();
});

it("refreshes the Library tree, body and quick open after navigation and window focus when another client changes the Library", async () => {
  chooseLocale("en");
  window.history.replaceState(null, "", "/workspace");
  let entries: (typeof projects | typeof customers)[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path: string, options) => {
    const query = (options as { params?: { query?: Record<string, string> } } | undefined)?.params?.query;
    if (path === "/api/v1/me") return reply({ kind: "apikey", admin: true, channelPermissions: [] });
    if (path === "/api/v1/plugins") return reply({ items: [] });
    if (path === "/api/v1/morning") return reply({ name: "Fixture" });
    if (path === "/api/v1/channels" || path === "/api/v1/outbox") return reply({ items: [], pagination: { has_more_after: false } });
    if (path === "/api/v1/channels" || path === "/api/v1/automations" || path === "/api/v1/runs" || path === "/api/v1/outbox") return reply({ items: [], pagination: { has_more_after: false } });
    if (path.endsWith("/files/list")) return reply(query?.path === "/" ? entries : []);
    if (path.endsWith("/files")) return reply({ ...projects, path: "/", id: "node_root" });
    if (path.endsWith("/nodes")) return reply(entries.filter(item => item.path.toLowerCase().includes((query?.nameContains ?? "").toLowerCase())).map(item => ({ nodeID: item.id, parentID: "node_root", path: item.path, name: item.path.slice(1).replace(/\.(md|data)$/, ""), kind: item.kind, updatedAt: "2026-12-30T10:00:00Z" })));
    if (path === "/api/v1/directory") return reply({ items: [], pagination: { has_more_after: false } });
    throw new Error(`Unexpected GET ${path}`);
  });
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } });
  const router = createAppRouter(queries);
  render(<QueryClientProvider client={queries}><RouterProvider router={router} /></QueryClientProvider>);
  const user = userEvent.setup();
  const rail = () => screen.getByRole("complementary", { name: "Library" });

  await screen.findByRole("heading", { name: "Your Library is empty" });
  expect(within(rail()).getByText("Nothing here yet")).toBeTruthy();

  entries = [projects, { ...customers, path: "/Customers.data" }];
  await user.click(screen.getByRole("link", { name: "Files & attachments" }));
  expect(await within(rail()).findByRole("button", { name: "Projects" })).toBeTruthy();
  expect(within(rail()).queryByRole("button", { name: "Customers" })).toBeNull();

  await user.click(within(rail()).getByRole("button", { name: /All items/ }));
  const content = () => screen.getByRole("main").querySelector<HTMLElement>("[data-page-content]")!;
  expect(await within(content()).findByRole("button", { name: "Customers" })).toBeTruthy();

  await user.keyboard("{Meta>}k{/Meta}cu");
  expect(await within(palette()).findByRole("option", { name: /Customers/ })).toBeTruthy();
  await user.keyboard("{Escape}");

  entries = [];
  window.dispatchEvent(new Event("focus"));
  await screen.findByRole("heading", { name: "Your Library is empty" });
  expect(await within(rail()).findByText("Nothing here yet")).toBeTruthy();
  expect(within(rail()).queryByRole("button", { name: "Projects" })).toBeNull();

  entries = [projects];
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  document.dispatchEvent(new Event("visibilitychange"));
  expect(await within(rail()).findByRole("button", { name: "Projects" })).toBeTruthy();
  expect(await within(content()).findByRole("button", { name: "Projects" })).toBeTruthy();
});

it("lets TableBeside stretch full drawer height without max-h-72 and prompts Discard on route change with a rejected edit", async () => {
  const initial = `/workspace?nodeID=${handbook.id}`;
  const tableDef = {
    id: customers.id,
    path: customers.path,
    name: "Customers",
    primary: "name",
    definitionETag: "d1",
    tableETag: "t1",
    fields: [{ id: "name", name: "Name", kind: "text", description: "", writable: true, sortable: true, operators: ["eq"], fullTextEligible: true, fullTextSelected: true, orderedIndex: true, membershipIndex: false, config: {} }],
    views: [{ id: "default", name: "Customers", viewETag: "dv1", queryRev: "dq1", isDefault: true, status: "ready" }],
    defaultView: { isDefault: true, status: "ready", viewETag: "dv1", queryRev: "dq1", issues: [], view: { id: "default", name: "Customers", layout: "table", fieldOrder: ["name"], hidden: [], widths: {}, sort: [] } },
    indexes: [],
    fullText: ["name"],
  };
  const { user, router } = await setup(initial);
  const get = vi.mocked(client.GET as (path: string, options: unknown) => Promise<never>).getMockImplementation()!;
  vi.mocked(client.GET as (path: string, options: unknown) => Promise<never>).mockImplementation(async (path: string, options) => {
    if (path === "/api/v1/workspace/tables/{id}") return { data: JSON.stringify({ code: "ok", data: tableDef }), response: new Response() } as never;
    if (path === "/api/v1/channels" || path === "/api/v1/automations" || path === "/api/v1/runs" || path === "/api/v1/outbox") return reply({ items: [], pagination: { has_more_after: false } });
    return get(path, options);
  });
  vi.mocked(client.POST).mockImplementation(async (path, options) => {
    if (path === "/api/v1/messages/search") return reply({ groups: [], coverage: { searched: [], skipped: [] } });
    if (path === "/api/v1/workspace/tables/{id}/rows/query" || path === "/api/v1/workspace/tables/{id}/rows/window") {
      const { fields = [], rows, aggregate } = (options as { body: { fields?: string[]; rows?: string[]; aggregate?: unknown[] } }).body;
      if (aggregate) return { data: JSON.stringify({ code: "ok", data: { kind: "aggregate", items: [{ total: 1 }], pagination: { has_more_before: false, has_more_after: false } } }), response: new Response() } as never;
      const projected = { rowID: "r1", etag: "e1", values: Object.fromEntries(Object.entries({ name: "Acme" }).filter(([field]) => fields.includes(field))) };
      const headerFields = fields.map(id => ({ id, name: id === "name" ? "Name" : id, kind: "text" }));
      return { data: JSON.stringify({ code: "ok", data: rows ? { kind: "exact", tableID: customers.id, definitionETag: "d1", fields: headerFields, items: [{ row: projected }] } : { kind: "rows", tableID: customers.id, definitionETag: "d1", viewID: "default", viewETag: "dv1", queryRev: "dq1", fields: headerFields, items: [projected], total: 1, pagination: { has_more_before: false, has_more_after: false } } }), response: new Response() } as never;
    }
    return reply({ items: [], pagination: { has_more_after: false } });
  });
  vi.spyOn(client, "PATCH").mockResolvedValue({ data: JSON.stringify({ code: "ok", data: { status: "failed", items: [], error: { code: "invalid_value", message: "Rejected" } } }), response: new Response() } as never);

  await user.keyboard("{Control>}k{/Control}cu");
  await within(palette()).findByRole("option", { name: /Customers/ });
  await user.keyboard("{Control>}{Enter}{/Control}");
  const side = await screen.findByRole("complementary", { name: "open beside" });
  const cell = await within(side).findByRole("gridcell", { name: "Name · r1" });
  expect(cell.closest("section")?.className).not.toContain("max-h-72");

  await user.dblClick(cell);
  const input = within(side).getByRole("textbox", { name: "Name" });
  await user.clear(input);
  await user.type(input, "Rejected draft{Enter}");
  await screen.findByRole("dialog", { name: "Cell write status" });
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("link", { name: "Automations" }));
  const confirm = await screen.findByRole("alertdialog");
  await user.click(within(confirm).getByRole("button", { name: "Discard changes" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations"));
});

it("lists active sidebar channels on cold start, omits disabled channels, and navigates on selection", async () => {
  const activeChannel = { id: "ch_active", name: "Work Discord", type: "discord", online: true, disabled: false };
  const disabledChannel = { id: "ch_disabled", name: "Disabled Agent", type: "codex", online: false, disabled: true };
  const { user, router } = await setup("/workspace", false, [activeChannel, disabledChannel]);
  await screen.findByRole("link", { name: "Work Discord" });
  expect(screen.queryByRole("link", { name: "Disabled Agent" })).toBeNull();

  await user.keyboard("{Meta>}k{/Meta}");
  expect(await within(palette()).findByRole("option", { name: "Work Discord" })).toBeTruthy();
  expect(within(palette()).queryByRole("option", { name: /Disabled Agent/ })).toBeNull();
  await user.click(within(palette()).getByRole("option", { name: "Automations" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/automations"));

  await user.keyboard("{Meta>}k{/Meta}");
  await user.click(within(palette()).getByRole("option", { name: "Work Discord" }));
  await waitFor(() => expect(router.state.location.pathname).toBe("/channels/ch_active"));
});

it("enforces platform primary modifier for beside opening on Windows and macOS", async () => {
  const originalPlatform = Object.getOwnPropertyDescriptor(window.navigator, "platform");
  const originalUAData = Object.getOwnPropertyDescriptor(window.navigator, "userAgentData");
  const setPlatform = (platform: string) => {
    Object.defineProperty(window.navigator, "userAgentData", { configurable: true, value: undefined });
    Object.defineProperty(window.navigator, "platform", { configurable: true, value: platform });
  };
  try {
    setPlatform("Win32");
    const { user } = await setup("/workspace");
    await user.keyboard("{Control>}k{/Control}");
    const dialog = palette();
    expect(dialog.textContent).toContain("Ctrl+,");
    expect(dialog.textContent).toContain("Ctrl ↵ open beside");
    await user.keyboard("cu");
    await within(dialog).findByRole("option", { name: /Customers/ });
    await user.keyboard("{Meta>}{Enter}{/Meta}");
    expect(screen.queryByRole("complementary", { name: "open beside" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Quick open" })).toBeTruthy();
    await user.keyboard("{Control>}{Enter}{/Control}");
    const side = await screen.findByRole("complementary", { name: "open beside" });
    expect(side.querySelector("header")?.className).toContain("titlebar-inset-right");
    await user.click(within(side).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("complementary", { name: "open beside" })).toBeNull());

    setPlatform("MacIntel");
    await user.keyboard("{Meta>}k{/Meta}");
    const macDialog = palette();
    expect(macDialog.textContent).toContain("⌘,");
    expect(macDialog.textContent).toContain("⌘ ↵ open beside");
    await user.keyboard("cu");
    await within(macDialog).findByRole("option", { name: /Customers/ });
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect(screen.queryByRole("complementary", { name: "open beside" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Quick open" })).toBeTruthy();
    await user.keyboard("{Meta>}{Enter}{/Meta}");
    expect(await screen.findByRole("complementary", { name: "open beside" })).toBeTruthy();
  } finally {
    if (originalPlatform) Object.defineProperty(window.navigator, "platform", originalPlatform);
    else delete (window.navigator as unknown as Record<string, unknown>).platform;
    if (originalUAData) Object.defineProperty(window.navigator, "userAgentData", originalUAData);
    else delete (window.navigator as unknown as Record<string, unknown>).userAgentData;
  }
});
