// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { adminStorageChinese as zh, adminStorageEnglish as en } from "@/locales/admin-storage";
import AdminStoragePage from "./admin-storage";
import { AdminStorageEditPage, AdminStorageNewPage } from "./admin-storage-form";

vi.hoisted(() => {
  window.scrollTo = () => {};
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
});

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function mountStorageApp(query: QueryClient, initialPath = "/admin/storage") {
  const root = createRootRoute();
  const listRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage", component: AdminStoragePage });
  const newRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage/new", component: AdminStorageNewPage });
  const editRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage/$storageID", component: AdminStorageEditPage });
  const router = createRouter({
    routeTree: root.addChildren([listRoute, newRoute, editRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return {
    router,
    ...render(
      <QueryClientProvider client={query}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

it("navigates from storage list to dedicated /admin/storage/new page with no modal and localizes dynamically", async () => {
  vi.spyOn(client, "GET").mockResolvedValue(ok({ items: [] }));
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountStorageApp(query);
  try {
    expect(await screen.findByRole("heading", { name: zh.title })).toBeTruthy();
    expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
    expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");

    fireEvent.click(await screen.findByRole("link", { name: zh.add }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/storage/new"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(await screen.findByRole("heading", { level: 1, name: zh.createTitle })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: new RegExp(zh.type) }).textContent).toContain(zh.local);

    act(() => chooseLocale("en"));
    expect(screen.getByRole("heading", { level: 1, name: en.createTitle })).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("creates and edits storage via full-page forms with dynamic sections, validation, dirty leave guard, and delete confirm", async () => {
  let storages = [
    {
      id: "archive-s3",
      name: "华东归档",
      type: "s3" as const,
      source: "web",
      active: false,
      files: 0,
      bytes: 0,
      publicDomain: "https://cdn.example.com",
      config: { bucket_name: "my-bucket", region: "us-east-1", endpoint: "https://s3.example.com", use_path_style: true },
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/storages") return ok({ items: storages });
    return ok({});
  });
  const post = vi.spyOn(client, "POST").mockImplementation(async (_path: string, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    const created = { ...storages[0], id: String(body.id), name: String(body.name), type: body.type as "local", config: body.config };
    storages = [...storages, created as never];
    return ok(created);
  });
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok(storages[0]));
  const del = vi.spyOn(client, "DELETE").mockImplementation(async () => {
    storages = [];
    return ok({});
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = mountStorageApp(query, "/admin/storage/new");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: zh.createTitle })).toBeTruthy();

    fireEvent.change(screen.getByRole("combobox", { name: new RegExp(zh.type) }), { target: { value: "local" } });
    expect(screen.getByLabelText(new RegExp(zh.basePath.replace(/[()]/g, "\\$&")))).toBeTruthy();
    expect(screen.queryByLabelText(new RegExp(zh.accessKey))).toBeNull();

    fireEvent.change(screen.getByLabelText(new RegExp(`^${zh.id}`)), { target: { value: "INVALID ID!" } });
    fireEvent.click(screen.getByRole("button", { name: zh.create }));
    expect(await screen.findByText(zh.idInvalid)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: zh.cancel }));
    const confirmDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(confirmDlg).getByRole("button", { name: "取消" }));
    expect(router.state.location.pathname).toBe("/admin/storage/new");

    fireEvent.change(screen.getByLabelText(new RegExp(`^${zh.id}`)), { target: { value: "local-disk" } });
    fireEvent.change(screen.getByLabelText(zh.name), { target: { value: "本地备份" } });
    fireEvent.change(screen.getByLabelText(new RegExp(zh.basePath.replace(/[()]/g, "\\$&"))), { target: { value: "/data/morning" } });
    fireEvent.click(screen.getByRole("button", { name: zh.create }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/api/v1/storages", {
        body: {
          id: "local-disk",
          type: "local",
          name: "本地备份",
          publicDomain: "",
          config: { base_path: "/data/morning" },
        },
      }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/storage"));

    fireEvent.click(await screen.findByRole("link", { name: /华东归档/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/storage/archive-s3"));
    expect(await screen.findByRole("heading", { level: 1, name: "华东归档" })).toBeTruthy();
    expect((screen.getByLabelText(new RegExp(`^${zh.id}`)) as HTMLInputElement).disabled).toBe(true);

    fireEvent.change(screen.getByLabelText(zh.name), { target: { value: "华东归档二号" } });
    fireEvent.click(screen.getByRole("button", { name: zh.save }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/storages/{storageID}", expect.objectContaining({
      params: { path: { storageID: "archive-s3" } },
    })));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/storage"));

    await router.navigate({ to: "/admin/storage/$storageID", params: { storageID: "archive-s3" } });
    fireEvent.click(await screen.findByRole("button", { name: zh.deleteMore }));
    const delDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(delDlg).getByRole("button", { name: zh.delete }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/storages/{storageID}", {
      params: { path: { storageID: "archive-s3" } },
    }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/admin/storage"));
  } finally {
    query.clear();
  }
});
