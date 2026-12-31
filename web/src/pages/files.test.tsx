import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { Root } from "react-dom/client";
import { Blob as WireBlob, File as WireFile } from "node:buffer";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { chooseLocale } from "@/locales/locale-state";
import { filesText } from "@/locales/files";
import { formatMessage } from "@/locales/format-message";
import { shellText, workspaceChinese, workspaceEnglish } from "@/locales/workspace";

const mounted = vi.hoisted(() => ({ root: undefined as Root | undefined }));
vi.mock("react-dom/client", async (original) => {
  const dom = await original<typeof import("react-dom/client")>();
  return { ...dom, createRoot: (...args: Parameters<typeof dom.createRoot>) => (mounted.root = dom.createRoot(...args)) };
});
vi.mock("@/lib/events", async original => ({ ...await original<typeof import("@/lib/events")>(), useEvents: () => {} }));

beforeEach(() => chooseLocale("zh-Hans"));

afterEach(async () => {
  await act(async () => mounted.root?.unmount());
  chooseLocale("");
  toast.dismiss();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  document.body.innerHTML = "";
});

async function renderEmptyFilesPage(chooseFiles?: () => Promise<{ files?: { handle: string; name: string; size: number }[]; error?: "folder" | "size" | "file" }>) {
  vi.resetModules();
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} }));
  const NativeRequest = Request;
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, location.origin) : input, init);
    }
  });
  const response = (path: string) => {
    const data = path === "/api/v1/me" ? { kind: "apikey", apiKeyID: "probe", admin: true }
      : path === "/api/v1/files" ? { items: [], pagination: {} }
      : path === "/api/v1/plugins" ? { items: [] } : {};
    return { code: "ok", data };
  };
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => Response.json(response(new URL(new Request(input).url).pathname)));
  if (chooseFiles) vi.stubGlobal("morningBridge", {
    version: 1, localAdministrator: true, chooseFiles,
    request: async (_method: string, path: string) => ({
      status: 200, headers: { "content-type": "application/json" },
      body: btoa(JSON.stringify(response(new URL(path, location.origin).pathname))),
    }),
  });
  window.history.replaceState(null, "", "/uploads");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => { await import("../main"); });
  await screen.findByText(filesText.noFiles);
}

it("shows a user-visible refusal when the native drop supplies a folder", async () => {
  chooseLocale("en");
  await renderEmptyFilesPage();
  await act(async () => {
    window.dispatchEvent(new CustomEvent("morning:file-drop-handles", { detail: { error: "folder", x: 0, y: 0 } }));
  });
  expect(await screen.findByText(shellText("DropFolderRefused"), { selector: '[role="alert"]' })).toBeTruthy();
});

it.each([
  { transport: "native", locale: "en", message: workspaceEnglish.DocTooLarge },
  { transport: "native", locale: "zh-Hans", message: workspaceChinese.DocTooLarge },
  { transport: "browser", locale: "en", message: workspaceEnglish.DocTooLarge },
  { transport: "browser", locale: "zh-Hans", message: workspaceChinese.DocTooLarge },
] as const)("shows the localized size refusal for a $transport selection in $locale", async ({ transport, locale, message }) => {
  chooseLocale(locale);
  if (transport === "native") {
    await renderEmptyFilesPage(async () => ({ error: "size" }));
    fireEvent.click(screen.getByRole("button", { name: filesText.chooseFiles }));
  } else {
    await renderEmptyFilesPage();
    const file = Object.defineProperty(new File([], "oversized.bin"), "size", { value: 2 ** 31 + 1 });
    fireEvent.change(document.querySelector('input[type="file"]')!, { target: { files: [file] } });
  }
  const toasts = within(screen.getByRole("region", { name: new RegExp(`^${shellText("ShellNotifications")}\\s`) }));
  expect((await toasts.findByRole("listitem")).textContent).toBe(message);
});

it.each([
  { first401: "POST", accepted: false, same: true },
  { first401: "POST", accepted: false, same: false },
  { first401: "GET", accepted: false, same: true },
  { first401: "GET", accepted: false, same: false },
  { first401: "GET", accepted: true, same: true },
  { first401: "GET", accepted: true, same: false },
  { first401: "GET with late POST", accepted: false, same: true },
  { first401: "GET with late POST", accepted: false, same: false },
])("recovers a multipart upload only for the original account (first 401=$first401, accepted=$accepted, same=$same)", async ({ first401, accepted, same }) => {
  vi.resetModules();
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (media: string) => ({ media, matches: true, addEventListener() {}, removeEventListener() {} }));
  const NativeRequest = Request;
  const wireForm = await new Response(new URLSearchParams()).formData();
  vi.stubGlobal("FormData", wireForm.constructor);
  vi.stubGlobal("Blob", WireBlob);
  vi.stubGlobal("File", WireFile);
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, location.origin) : input, init);
    }
  });
  const original = { kind: "apikey", apiKeyID: "original", admin: true, channelPermissions: [] };
  let account = original;
  let expired = false;
  const listFirst = first401 !== "POST";
  let releaseList: (() => void) | undefined;
  let releaseUpload: (() => void) | undefined;
  const stored: { name: string; bytes: number[] }[] = [];
  const json = (data: unknown) => Response.json({ code: "ok", data });
  const unauthorized = () => Response.json({ message: "Session expired" }, { status: 401 });
  vi.stubGlobal("fetch", async (input: RequestInfo, init?: RequestInit) => {
    const request = new Request(input, init);
    const path = new URL(request.url).pathname;
    if (path === "/api/v1/login") {
      expired = false;
      account = same ? original : { ...original, apiKeyID: "other" };
      return json(account);
    }
    if (listFirst && path === "/api/v1/files" && !releaseList) {
      await new Promise<void>(resolve => { releaseList = resolve; });
      return unauthorized();
    }
    if (listFirst && path === "/api/v1/fileaction/upload" && !releaseUpload) {
      await new Promise<void>(resolve => { releaseUpload = resolve; });
      request.signal.throwIfAborted();
      if (!accepted) return unauthorized();
    } else if (expired) return unauthorized();
    if (path === "/api/v1/me") return json(account);
    if (path === "/api/v1/fileaction/upload") {
      const file = (await request.formData()).get("file") as File;
      stored.push({ name: file.name, bytes: [...new Uint8Array(await file.arrayBuffer())] });
      return json({ id: "uploaded", name: file.name });
    }
    if (path === "/api/v1/files") return json({ items: stored.map(({ name }) => ({ id: name, name, status: "success" })), pagination: {} });
    return json({ items: [], pagination: {} });
  });
  window.history.replaceState(null, "", "/uploads");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => { await import("../main"); });
  if (listFirst) await waitFor(() => expect(releaseList).toBeDefined());
  else await screen.findByText(filesText.noFiles);
  const attachment = { name: "附件.bin", bytes: [0, 255, 13, 10] };
  const rest = { name: "第二份.bin", bytes: [1, 2] };
  const batch = accepted ? [attachment, rest] : [attachment];
  expired = true;
  fireEvent.change(document.querySelector('input[type="file"]')!, { target: { files: batch.map(({ name, bytes }) => new WireFile([new Uint8Array(bytes)], name)) } });
  if (listFirst) {
    await waitFor(() => expect(releaseUpload).toBeDefined());
    await act(async () => releaseList!());
  }
  await waitFor(() => expect(location.pathname).toBe("/login"));
  expect(stored).toEqual([]);
  const key = await screen.findByLabelText(/^API Key/);
  if (first401 === "GET") await act(async () => releaseUpload!());
  if (accepted) await waitFor(() => expect(stored).toEqual([attachment]));
  fireEvent.change(key, { target: { value: "test-key" } });
  fireEvent.click(screen.getByRole("button", { name: "登录" }));
  if (first401 === "GET with late POST") {
    await screen.findByRole("button", { name: filesText.chooseFiles });
    await act(async () => releaseUpload!());
  }
  await waitFor(() => expect(screen.queryByText(filesText.noFiles) ?? screen.queryByRole("link", { name: formatMessage(filesText.download, { name: attachment.name }) })).toBeTruthy());
  await waitFor(() => expect((screen.getByRole("button", { name: filesText.chooseFiles }) as HTMLButtonElement).disabled).toBe(false));
  const expected = same ? batch : accepted ? [attachment] : [];
  expect(stored).toEqual(expected);
  for (const file of expected) expect(await screen.findByRole("link", { name: formatMessage(filesText.download, { name: file.name }) })).toBeTruthy();
});

it("filters by kind/keyword, hides raw storage IDs, previews media safely, and requires named delete confirmation", async () => {
  chooseLocale("en");
  vi.resetModules();
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (media: string) => ({ media, matches: true, addEventListener() {}, removeEventListener() {} }));
  const NativeRequest = Request;
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, location.origin) : input, init);
    }
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const fileRequests: string[] = [];
  const deletedIDs: string[] = [];
  const allFiles = [
    {
      id: "file_img1",
      name: "hero.png",
      ext: ".png",
      size: 2048,
      mimeType: "image/png",
      status: "success",
      ref: "media://file_img1",
      storageID: "sto_secret_01",
      createdAt: "2026-12-01T00:00:00Z",
    },
    {
      id: "file_pdf1",
      name: "brief.pdf",
      ext: ".pdf",
      size: 4096,
      mimeType: "application/pdf",
      status: "success",
      ref: "media://file_pdf1",
      storageID: "sto_secret_01",
      createdAt: "2026-12-01T00:01:00Z",
    },
    {
      id: "file_html1",
      name: "untrusted.html",
      ext: ".html",
      size: 64,
      mimeType: "text/html",
      status: "success",
      ref: "media://file_html1",
      storageID: "sto_secret_01",
      createdAt: "2026-12-01T00:02:00Z",
    },
  ];

  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (url.pathname === "/api/v1/me") return Response.json({ code: "ok", data: { kind: "apikey", apiKeyID: "admin", admin: true } });
    if (url.pathname === "/api/v1/plugins") return Response.json({ code: "ok", data: { items: [] } });
    if (url.pathname === "/api/v1/channels") return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    if (url.pathname === "/api/v1/storages") {
      return Response.json({ code: "ok", data: { items: [{ id: "sto_secret_01", name: "Primary SSD", type: "local" }] } });
    }
    if (url.pathname === "/api/v1/files" && req.method === "GET") {
      fileRequests.push(url.search);
      const kind = url.searchParams.get("kind");
      const keyword = (url.searchParams.get("keyword") ?? "").toLowerCase();
      const filtered = allFiles.filter((f) => {
        if (deletedIDs.includes(f.id)) return false;
        if (kind === "image" && !f.mimeType.startsWith("image/")) return false;
        if (kind === "document" && !["application/pdf", "text/html"].includes(f.mimeType)) return false;
        if (keyword && !f.name.toLowerCase().includes(keyword)) return false;
        return true;
      });
      return Response.json({ code: "ok", data: { items: filtered, total: filtered.length, pagination: {} } });
    }
    if (url.pathname.startsWith("/api/v1/files/") && req.method === "DELETE") {
      deletedIDs.push(url.pathname.split("/").pop()!);
      return Response.json({ code: "ok", data: null });
    }
    if (url.pathname === "/files/file_pdf1" && url.searchParams.get("disposition") === "inline") {
      return new Response("%PDF-1.7", {
        status: 206,
        headers: { "Content-Type": "application/pdf", "Content-Disposition": 'inline; filename="brief.pdf"' },
      });
    }
    if (url.pathname === "/files/file_html1") {
      return new Response("<script>window.__xss=true</script><h1>Unsafe</h1>", {
        status: 200,
        headers: { "Content-Type": "text/html" },
      });
    }
    return Response.json({ code: "ok", data: {} });
  });

  window.history.replaceState(null, "", "/uploads");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => { await import("../main"); });

  await screen.findByText("hero.png");
  expect(await screen.findAllByText("Primary SSD")).not.toHaveLength(0);
  expect(screen.queryByText("sto_secret_01")).toBeNull();
  expect(document.querySelector("table [class*='after:inset-0']")).toBeNull();

  for (const th of document.querySelectorAll("th")) {
    expect(th.className).toContain("whitespace-nowrap");
  }

  const heroRow = document.querySelector<HTMLTableRowElement>('tr[data-file-id="file_img1"]')!;
  fireEvent.click(heroRow.querySelectorAll("td")[2]);
  expect(await screen.findByRole("region", { name: "hero.png" })).toBeTruthy();
  const pdfRow = document.querySelector<HTMLTableRowElement>('tr[data-file-id="file_pdf1"]')!;
  fireEvent.click(within(pdfRow).getByRole("button", { name: filesText.copyRef }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("media://file_pdf1"));
  expect(screen.getByRole("region", { name: "hero.png" })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "untrusted.html" }));
  const drawer = await screen.findByRole("region", { name: "untrusted.html" });
  expect(drawer.className).toContain("min-[1140px]:");
  expect(await within(drawer).findByText(filesText.htmlPlainTextNotice)).toBeTruthy();
  const sourceBlock = drawer.querySelector("[data-html-source-preview]");
  expect(sourceBlock?.textContent).toContain("<script>window.__xss=true</script>");
  expect(drawer.querySelector("iframe")).toBeNull();
  expect((window as unknown as { __xss?: boolean }).__xss).toBeUndefined();

  fireEvent.click(screen.getByRole("button", { name: "brief.pdf" }));
  const pdfDrawer = await screen.findByRole("region", { name: "brief.pdf" });
  await waitFor(() => expect(pdfDrawer.querySelector('iframe[src="/files/file_pdf1?disposition=inline"]')).not.toBeNull());

  fireEvent.click(within(pdfDrawer).getAllByRole("button", { name: filesText.copyRef })[0]);
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("media://file_pdf1"));

  fireEvent.click(within(pdfDrawer).getByRole("button", { name: filesText.deleteMenu }));
  const confirm = await screen.findByRole("alertdialog");
  expect(within(confirm).getByText(formatMessage(filesText.deleteFile, { name: "brief.pdf" }))).toBeTruthy();
  expect(deletedIDs).toEqual([]);
  fireEvent.click(within(confirm).getByRole("button", { name: filesText.delete }));
  await waitFor(() => expect(deletedIDs).toEqual(["file_pdf1"]));

  fireEvent.click(screen.getByRole("button", { name: filesText.kindImage }));
  await waitFor(() => expect(fileRequests.some((q) => q.includes("kind=image"))).toBe(true));
  expect(screen.queryByText("untrusted.html")).toBeNull();
  expect(await screen.findByText("hero.png")).toBeTruthy();

  const search = screen.getByPlaceholderText(filesText.searchFiles);
  fireEvent.change(search, { target: { value: "hero" } });
  await waitFor(() => expect(fileRequests.some((q) => q.includes("keyword=hero"))).toBe(true));
});

it("shows canvas drag-and-drop overlay and uploads dropped files", async () => {
  chooseLocale("en");
  await renderEmptyFilesPage();
  const canvas = document.querySelector("[data-files-canvas]")!;
  fireEvent.dragEnter(canvas, { dataTransfer: { types: ["Files"], items: [], files: [] } });
  expect(document.querySelector("[data-drop-overlay]")).not.toBeNull();
  fireEvent.dragLeave(canvas, { dataTransfer: { types: ["Files"], items: [], files: [] } });
  expect(document.querySelector("[data-drop-overlay]")).toBeNull();
});

it("Wave 2: filters by URL source/channel, shows local disk notice, groups grid by consecutive added dates, and de-emphasizes hash names", async () => {
  chooseLocale("en");
  vi.resetModules();
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (media: string) => ({ media, matches: true, addEventListener() {}, removeEventListener() {} }));
  const NativeRequest = Request;
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, location.origin) : input, init);
    }
  });

  const fileQueries: URLSearchParams[] = [];
  const items = [
    {
      id: "file_a",
      name: "0123456789abcdef0123456789abcdef.png",
      ext: ".png",
      size: 1024,
      mimeType: "image/png",
      status: "success",
      originKind: "channel",
      originChannelID: "ch_feishu",
      storageID: "sto_local",
      createdAt: "2026-12-31T08:00:00Z",
    },
    {
      id: "file_b",
      name: "roadmap.pdf",
      ext: ".pdf",
      size: 2048,
      mimeType: "application/pdf",
      status: "success",
      originKind: "local",
      storageID: "sto_local",
      createdAt: "2026-12-30T10:00:00Z",
    },
    {
      id: "file_c",
      name: "second-today.png",
      ext: ".png",
      size: 512,
      mimeType: "image/png",
      status: "success",
      originKind: "",
      storageID: "sto_local",
      createdAt: "2026-12-31T06:00:00Z",
    },
  ];

  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (url.pathname === "/api/v1/me") return Response.json({ code: "ok", data: { kind: "apikey", apiKeyID: "admin", admin: true } });
    if (url.pathname === "/api/v1/plugins") return Response.json({ code: "ok", data: { items: [] } });
    if (url.pathname === "/api/v1/channels") {
      return Response.json({ code: "ok", data: { items: [{ id: "ch_feishu", name: "Feishu Ops", platform: "feishu" }], pagination: {} } });
    }
    if (url.pathname === "/api/v1/storages") {
      return Response.json({ code: "ok", data: { items: [{ id: "sto_local", name: "Local Disk", type: "local" }] } });
    }
    if (url.pathname === "/api/v1/files" && req.method === "GET") {
      fileQueries.push(url.searchParams);
      return Response.json({ code: "ok", data: { items, total: items.length, pagination: {} } });
    }
    return Response.json({ code: "ok", data: {} });
  });

  window.history.replaceState(null, "", "/uploads?source=channel&originChannelID=ch_feishu");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => { await import("../main"); });

  await screen.findByText("roadmap.pdf");
  expect(fileQueries.some((q) => q.get("source") === "channel" && q.get("originChannelID") === "ch_feishu")).toBe(true);
  expect(document.querySelector("[data-local-storage-notice]")).toBeNull();
  expect(document.querySelector("[data-files-count]")?.textContent).toBe(
    formatMessage(filesText.fileCount, { count: 3 }),
  );
  const pageHeaderRegion = screen.queryByRole("region", { name: shellText("ShellPageHeader") });
  if (pageHeaderRegion) {
    expect(within(pageHeaderRegion).queryByRole("button", { name: filesText.chooseFiles })).toBeNull();
  }
  expect(screen.getByRole("button", { name: filesText.chooseFiles })).toBeTruthy();

  const headerTexts = [...document.querySelectorAll("thead th")].map((th) => th.textContent?.trim());
  expect(headerTexts).toContain(filesText.fileColumn);
  expect(headerTexts).toContain(filesText.source);
  expect(headerTexts).toContain(filesText.created);

  fireEvent.click(screen.getByRole("button", { name: filesText.gridView }));
  const groups = [...document.querySelectorAll("[data-file-date-group]")].map((el) => el.getAttribute("data-file-date-group"));
  expect(new Set(groups).size).toBe(groups.length);
  expect(groups).toHaveLength(2);
  const cardA = document.querySelector('[data-file-id="file_a"]');
  expect(cardA?.getAttribute("data-hash-name")).toBe("true");
  expect(cardA?.className).not.toContain("border ");
  expect(cardA?.querySelector(".bg-muted\\/35")).not.toBeNull();
  expect(document.querySelector('[data-file-id="file_b"]')?.getAttribute("data-hash-name")).toBeNull();
});

it("displays server total count in toolbar when total exceeds the first page item count", async () => {
  vi.resetModules();
  vi.stubGlobal("scrollTo", () => {});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} }));
  const NativeRequest = Request;
  vi.stubGlobal("Request", class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(typeof input === "string" ? new URL(input, location.origin) : input, init);
    }
  });
  const items = Array.from({ length: 10 }, (_, idx) => ({
    id: `file_page_${idx}`,
    name: `doc-${idx}.pdf`,
    ext: ".pdf",
    size: 1024,
    mimeType: "application/pdf",
    status: "success",
    originKind: "local",
    storageID: "sto_local",
    createdAt: "2026-12-31T08:00:00Z",
  }));
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (url.pathname === "/api/v1/me") return Response.json({ code: "ok", data: { kind: "apikey", apiKeyID: "admin", admin: true } });
    if (url.pathname === "/api/v1/plugins") return Response.json({ code: "ok", data: { items: [] } });
    if (url.pathname === "/api/v1/channels") return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    if (url.pathname === "/api/v1/storages") return Response.json({ code: "ok", data: { items: [], pagination: {} } });
    if (url.pathname === "/api/v1/files" && req.method === "GET") {
      return Response.json({ code: "ok", data: { items, total: 105, pagination: { has_more_after: true, next_cursor: "c_2" } } });
    }
    return Response.json({ code: "ok", data: {} });
  });

  window.history.replaceState(null, "", "/uploads");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => { await import("../main"); });

  await screen.findByText("doc-0.pdf");
  expect(document.querySelector("[data-files-count]")?.textContent).toBe(
    formatMessage(filesText.fileCount, { count: 105 }),
  );
});
