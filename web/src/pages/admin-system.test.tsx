// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale, getLocale } from "@/locales/locale-state";
import AdminSystemPage from "./admin-system";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) }) as never;

beforeEach(() => {
  delete window.morningBridge;
  delete window.mygo;
  chooseLocale("zh-Hans");
  vi.spyOn(client, "GET").mockImplementation(async (path: string) => {
    if (path === "/api/v1/morning") return ok({ id: "mo_local_01", name: "Windows-PC", alias: "" });
    return ok({});
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  delete window.morningBridge;
  delete window.mygo;
  Reflect.deleteProperty(navigator, "clipboard");
  chooseLocale("");
});

it("renders General with device name editor, copyable device ID, Appearance, and Language (no local alias)", async () => {
  const put = vi.spyOn(client, "PUT").mockImplementation(async (path: string, req?: unknown) => {
    if (path === "/api/v1/morning") {
      const body = (req as { body: { name: string } }).body;
      return ok({ id: "mo_local_01", name: body.name.trim(), alias: "" });
    }
    return ok({});
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={query}><AdminSystemPage /></QueryClientProvider>);

  expect(await screen.findByRole("heading", { level: 1, name: "通用" })).toBeTruthy();
  expect(container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(screen.getAllByRole("heading", { level: 2 }).map((el) => el.textContent)).toEqual([
    "本机名称",
    "设备 ID",
    "外观",
    "语言",
  ]);
  expect(screen.queryByText("本地别名")).toBeNull();
  expect(screen.queryByText("实例名称")).toBeNull();

  const nameInput = await screen.findByLabelText("本机名称");
  const nameSection = nameInput.closest("section")!;
  const saveButton = within(nameSection).getByRole("button", { name: "保存" }) as HTMLButtonElement;
  expect(saveButton.disabled).toBe(true);
  fireEvent.change(nameInput, { target: { value: "   " } });
  expect(saveButton.disabled).toBe(true);
  fireEvent.change(nameInput, { target: { value: "Studio-Mac" } });
  expect(saveButton.disabled).toBe(false);
  fireEvent.click(saveButton);
  await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/morning", { body: { name: "Studio-Mac" } }));
  await waitFor(() => expect(query.getQueryData(["morning"])).toEqual({ id: "mo_local_01", name: "Studio-Mac", alias: "" }));

  expect(screen.getByText("mo_local_01")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "复制设备 ID" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("mo_local_01"));
  query.clear();
});

it("switches interface language via native select and ignores no-op changes", async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<QueryClientProvider client={query}><AdminSystemPage /></QueryClientProvider>);

  const select = screen.getByRole("combobox", { name: "更改界面语言" }) as HTMLSelectElement;
  expect(select.value).toBe("zh-Hans");
  expect(Array.from(select.options, (option) => [option.value, option.text])).toEqual([
    ["", "跟随系统"],
    ["en", "English"],
    ["zh-Hans", "简体中文"],
  ]);

  const setItem = vi.spyOn(Storage.prototype, "setItem");
  fireEvent.change(select, { target: { value: "zh-Hans" } });
  expect(setItem).not.toHaveBeenCalled();

  fireEvent.change(select, { target: { value: "en" } });
  expect(getLocale()).toBe("en");
  expect(document.documentElement.lang).toBe("en");

  const englishSelect = screen.getByRole("combobox", { name: "Change interface language" }) as HTMLSelectElement;
  expect(englishSelect.value).toBe("en");
  expect(container.querySelector("h1")?.textContent).toBe("General");
  query.clear();
});

it("rolls back language select in the app window when restart confirmation is cancelled and ignores no-op selection", async () => {
  const storedChoice = "zh-Hans";
  const call = vi.fn(async (method: string) => {
    if (method === "WebBridge.LocaleChoice") return storedChoice;
    if (method === "WebBridge.SetLocale") return undefined;
    return undefined;
  });
  Object.defineProperty(window, "mygo", { configurable: true, value: { locale: "zh-Hans", call } });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={query}><AdminSystemPage /></QueryClientProvider>);

  const select = screen.getByRole("combobox", { name: "更改界面语言" }) as HTMLSelectElement;
  await waitFor(() => expect(select.value).toBe("zh-Hans"));

  fireEvent.change(select, { target: { value: "zh-Hans" } });
  expect(call).not.toHaveBeenCalledWith("WebBridge.SetLocale", "zh-Hans");

  fireEvent.change(select, { target: { value: "en" } });
  await waitFor(() => expect(call).toHaveBeenCalledWith("WebBridge.SetLocale", "en"));
  await waitFor(() => expect(select.value).toBe("zh-Hans"));
  expect(document.documentElement.lang).toBe("zh-CN");
  query.clear();
});
