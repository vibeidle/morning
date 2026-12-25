import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { adminStorageChinese as zh, adminStorageEnglish as en } from "@/locales/admin-storage";
import AdminStoragePage from "./admin-storage";

vi.mock("@/components/layout/app-layout", async () => {
  const { Page } = await import("@/components/layout/page");
  return { Page, PageHeader: ({ title }: { title: string }) => <h1>{title}</h1> };
});

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("localizes the storage page and add dialog when the language changes", async () => {
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.spyOn(client, "GET").mockResolvedValue({ data: { code: "ok", data: { items: [] } }, response: new Response(null) } as never);
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={query}><AdminStoragePage /></QueryClientProvider>);
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  expect(await screen.findByRole("heading", { name: zh.title })).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: zh.add }));
  expect(screen.getByRole("dialog").textContent).toContain(zh.local);
  act(() => chooseLocale("en"));
  expect(within(screen.getByRole("dialog")).getByRole("heading", { name: en.createTitle })).toBeTruthy();
  query.clear();
});
