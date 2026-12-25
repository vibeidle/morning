// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { client } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { formatMessage } from "@/locales/format-message";
import { modelsChinese, modelsEnglish } from "@/locales/models";
import { sharedChinese } from "@/locales/shared";
import { TooltipProvider } from "@/components/ui/menu";
import AdminStoragePage from "./admin-storage";
import ModelsPage from "./models";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });
beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => { cleanup(); vi.restoreAllMocks(); });

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: query.includes("reduce"), media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

const fullPresets = [
  { id: "magpie", name: "magpie", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:3425/v1"], keyRequired: false, canListModels: true, compat: {} },
  { id: "ollama", name: "Ollama", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:11434/v1"], keyRequired: false, canListModels: true, compat: {} },
  { id: "openrouter", name: "OpenRouter", protocol: "openai-completions", baseURLs: ["https://openrouter.ai/api/v1"], keyRequired: true, canListModels: true, compat: { thinkingFormat: "openrouter" } },
  { id: "new-api", name: "New API", protocol: "openai-completions", baseURLs: [], keyRequired: true, canListModels: true, compat: {} },
  { id: "openai", name: "OpenAI", protocol: "openai-responses", baseURLs: ["https://api.openai.com/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "anthropic", name: "Anthropic", protocol: "anthropic-messages", baseURLs: ["https://api.anthropic.com/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "gemini", name: "Google Gemini", protocol: "google-gemini", baseURLs: ["https://generativelanguage.googleapis.com/v1beta"], keyRequired: true, canListModels: true, compat: {} },
  { id: "deepseek", name: "DeepSeek", protocol: "openai-completions", baseURLs: ["https://api.deepseek.com"], keyRequired: true, canListModels: true, compat: {} },
  { id: "volcengine", name: "Volcengine Ark", protocol: "openai-responses", baseURLs: ["https://ark.cn-beijing.volces.com/api/v3", "https://ark.ap-southeast.bytepluses.com/api/v3"], keyRequired: true, canListModels: true, compat: {} },
  { id: "dashscope", name: "Alibaba Cloud Model Studio", protocol: "openai-completions", baseURLs: ["https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "bedrock", name: "Amazon Bedrock (OpenAI compatible)", protocol: "openai-completions", baseURLs: ["https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"], keyRequired: true, canListModels: false, compat: {} },
  { id: "custom-responses", name: "Custom OpenAI Responses", protocol: "openai-responses", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-completions", name: "Custom OpenAI Chat Completions", protocol: "openai-completions", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-anthropic", name: "Custom Anthropic Messages", protocol: "anthropic-messages", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-gemini", name: "Custom Google Gemini", protocol: "google-gemini", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-systemone", name: "Custom System One", protocol: "systemone", baseURLs: [], keyRequired: true, canListModels: false, compat: {} },
];

function makeModelInfo(id: string, name = id, overrides: Record<string, unknown> = {}) {
  return {
    id,
    name,
    kind: "llm",
    contextWindow: 128000,
    maxOutputTokens: 16384,
    thinking: false,
    inputModalities: ["text"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
    ...overrides,
  };
}

it("TestS12StorageAndModelHelpWeb", async () => {
  const storagePolicy = "未配置公开访问地址时，AI 会直接读取文件内容。";
  const storageUpdatePolicy = "设为默认前会测试写入；已有文件继续从原存储读取。修改立即生效，无需重启。";
  let storageMode = "ready";
  let releaseStorage: ((result: never) => void) | undefined;
  const storages = [
    { id: "local-default", name: "local-default", type: "local", source: "web", active: true, files: 3, bytes: 2048, publicDomain: "", config: {}, createdAt: "2026-11-20T00:00:00Z", updatedAt: "2026-11-20T00:00:00Z", test: { ok: true, testedAt: "2026-11-20T00:00:00Z" } },
    { id: "env-archive", name: "env-archive", type: "local", source: "env", active: false, files: 7, bytes: 4096, publicDomain: "", config: {}, createdAt: "2026-11-20T00:00:00Z", updatedAt: "2026-11-20T00:00:00Z" },
  ];
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/storages" && storageMode === "pending") return new Promise(resolve => { releaseStorage = resolve; }) as never;
    if (path === "/api/v1/storages" && storageMode === "forbidden") return { error: { code: "common.permission_denied", message: "Storage list forbidden." }, response: new Response(null, { status: 403 }) } as never;
    if (path === "/api/v1/storages") return ok({ items: storages });
    if (path === "/api/v1/storage-settings") return ok({ activeStorageID: "local-default" });
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [{
      id: "review-provider", name: "Review provider", preset: "custom-completions", protocol: "openai-completions", baseURL: "http://127.0.0.1:11434/v1", apiKey: "sk-e********wire", disabled: false, weight: 1,
      compat: {}, headers: [], models: [{ modelID: "review-v1" }], source: "env", createdAt: "2026-11-20T00:00:00Z", updatedAt: "2026-11-20T00:00:00Z",
    }] });
    if (path === "/api/v1/models") return ok({ items: [{ info: makeModelInfo("review-v1", "Review v1", { contextWindow: 32768 }), providers: [{ providerID: "review-provider", providerName: "Review provider", disabled: false, weight: 1, info: makeModelInfo("review-v1", "Review v1", { contextWindow: 32768 }) }] }] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "review-v1" });
    return ok({ items: [] });
  });

  const storageQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const storageView = render(<TooltipProvider><QueryClientProvider client={storageQuery}><AdminStoragePage /></QueryClientProvider></TooltipProvider>);
  expect(storageView.container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(storageView.container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  const localStorageRow = await screen.findByRole("row", { name: /local-default/ });
  expect(localStorageRow.textContent).toContain("3 个 · 2.0 KB");
  const archiveStorageRow = screen.getByRole("row", { name: /env-archive/ });
  expect(archiveStorageRow.textContent).toContain("7 个 · 4.0 KB");
  expect(screen.getAllByText("local-default").length).toBeGreaterThan(0);
  expect(screen.getAllByText("env-archive").length).toBeGreaterThan(0);
  expect(screen.getByText("环境配置")).toBeTruthy();
  expect(screen.getByText("默认")).toBeTruthy();
  expect(screen.getByText("非默认")).toBeTruthy();
  expect(screen.getByText("通过")).toBeTruthy();
  expect(screen.getByText("未测试")).toBeTruthy();
  expect(screen.queryByText(storagePolicy)).toBeNull();
  expect(screen.queryByText(storageUpdatePolicy)).toBeNull();
  expect(screen.queryByRole("button", { name: "帮助" })).toBeNull();
  storageQuery.clear();
  storageView.unmount();

  storageMode = "pending";
  const recoveryQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<TooltipProvider><QueryClientProvider client={recoveryQuery}><AdminStoragePage /></QueryClientProvider></TooltipProvider>);
  expect(screen.getAllByRole("row")).toHaveLength(3);
  expect(screen.queryByText("local-default")).toBeNull();
  storageMode = "forbidden";
  await act(async () => releaseStorage?.({ error: { code: "common.permission_denied", message: "Storage list forbidden." }, response: new Response(null, { status: 403 }) } as never));
  fireEvent.click(await screen.findByText("详情"));
  expect(await screen.findByText("Storage list forbidden.")).toBeTruthy();
  storageMode = "ready";
  fireEvent.click(screen.getByRole("button", { name: "重试" }));
  const recoveredStorageRow = await screen.findByRole("row", { name: /local-default/ });
  expect(recoveredStorageRow.textContent).toContain("3 个 · 2.0 KB");
  recoveryQuery.clear();
  cleanup();

  const modelsQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const modelsView = render(<TooltipProvider><QueryClientProvider client={modelsQuery}><ModelsPage /></QueryClientProvider></TooltipProvider>);
  expect(modelsView.container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(modelsView.container.querySelector("[data-page-content]")?.className).not.toContain("max-w-readable");
  expect((await screen.findAllByText("Review provider")).length).toBeGreaterThan(0);
  expect(screen.queryByText("sk-e********wire")).toBeNull();
  expect(screen.queryByLabelText("名称")).toBeNull();
  expect(screen.queryByLabelText("API 地址")).toBeNull();
  expect(screen.queryByLabelText("API Key")).toBeNull();
  expect(screen.getAllByText("环境变量").length).toBeGreaterThan(0);
  expect((await screen.findAllByText("review-v1")).length).toBeGreaterThan(0);
  expect(screen.getAllByRole("combobox")[0].getAttribute("data-value")).toBe("review-v1");
  expect(screen.getAllByRole("combobox")[0].textContent).toContain("Review v1");
  expect(screen.queryByLabelText("总结语言")).toBeNull();
  expect(screen.queryByRole("button", { name: "帮助" })).toBeNull();
  expect(screen.getByText(modelsChinese.defaultModelHint)).toBeTruthy();
  expect(screen.getByRole("heading", { level: 2, name: /可用模型/ })).toBeTruthy();
  expect(screen.getByRole("heading", { level: 2, name: /供应商/ })).toBeTruthy();
  expect(modelsView.container.textContent).not.toContain("· 默认");

  const providerRow = modelsView.container.querySelector<HTMLElement>("[data-provider-id='review-provider']")!;
  expect(providerRow).not.toBeNull();
  fireEvent.click(within(providerRow).getByRole("button", { name: /Review provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Review provider" });
  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  expect(within(editDialog).getByText("sk-e********wire")).toBeTruthy();
  expect(within(editDialog).getByLabelText("名称")).toBeTruthy();
  expect(within(editDialog).getByLabelText("API 地址")).toBeTruthy();
  expect(within(editDialog).getByLabelText("API Key")).toBeTruthy();
  modelsQuery.clear();
});

it("TestS12ModelsReadStatesWeb", async () => {
  let mode = "pending";
  let releaseProviders: ((result: never) => void) | undefined;
  vi.spyOn(client, "GET").mockImplementation(async path => {
    if (path === "/api/v1/modelproviders" && mode === "pending") return new Promise(resolve => { releaseProviders = resolve; }) as never;
    if (path === "/api/v1/modelproviders" && mode === "forbidden") return { error: { code: "common.permission_denied", message: "Provider list forbidden." }, response: new Response(null, { status: 403 }) } as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [{ id: "recovered", name: "Recovered provider", preset: "custom-completions", protocol: "openai-completions", baseURL: "http://127.0.0.1:11434/v1", apiKey: "", disabled: false, weight: 1, compat: {}, headers: [], models: [], source: "env" }] });
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  });
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);
  try {
    await waitFor(() => expect(releaseProviders).toBeDefined());
    expect(screen.queryByText("添加第一个供应商")).toBeNull();
    mode = "forbidden";
    await act(async () => releaseProviders?.({ error: { code: "common.permission_denied", message: "Provider list forbidden." }, response: new Response(null, { status: 403 }) } as never));
    fireEvent.click(await screen.findByText("详情"));
    expect(await screen.findByText("Provider list forbidden.")).toBeTruthy();
    mode = "ready";
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect((await screen.findAllByText("Recovered provider")).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "帮助" })).toBeNull();
  } finally {
    query.clear();
  }
});

it("renders single-column 3-section order, splits multi-provider models with provider prefix, expands provider via link, and allows 1-click default & provider-targeted test", async () => {
  const providers = [
    {
      id: "magpie-local",
      name: "Magpie Local",
      preset: "magpie",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:3425/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5" }],
      source: "",
    },
    {
      id: "openai-main",
      name: "OpenAI Main",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-p********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5" }, { modelID: "gpt-4o" }],
      source: "",
    },
  ];
  let defaultModelID = "magpie-local/claude-sonnet-4.5";

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] }),
            providers: [
              { providerID: "magpie-local", providerName: "Magpie Local", disabled: false, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5") },
              { providerID: "openai-main", providerName: "OpenAI Main", disabled: false, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5") },
            ],
          },
          {
            info: makeModelInfo("gpt-4o", "GPT-4o", { contextWindow: 128000, inputModalities: ["text", "image"] }),
            providers: [
              { providerID: "openai-main", providerName: "OpenAI Main", disabled: false, weight: 1, info: makeModelInfo("gpt-4o", "GPT-4o") },
            ],
          },
          {
            info: makeModelInfo("hidden-disabled", "Hidden Disabled"),
            providers: [
              { providerID: "openai-main", providerName: "OpenAI Main", disabled: true, weight: 1, info: makeModelInfo("hidden-disabled", "Hidden Disabled") },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/settings") {
      defaultModelID = String(opts.body.defaultModelID ?? "");
      return ok({ defaultModelID });
    }
    return ok({});
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-check") {
      return ok({ modelID: "gpt-4o", providerID: "openai-main", success: true, durationMilliseconds: 88 });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  await screen.findAllByText(/Claude Sonnet 4\.5/);

  expect(container.querySelector("aside")).toBeNull();
  const h2Texts = Array.from(container.querySelectorAll("h2")).map((el) => el.textContent?.trim() ?? "");
  expect(h2Texts[0]).toContain("默认模型");
  expect(h2Texts[1]).toContain("可用模型");
  expect(h2Texts[2]).toContain("供应商");

  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']");
  expect(availableSection).not.toBeNull();

  const rows = within(availableSection!).getAllByRole("listitem");
  expect(rows).toHaveLength(3);
  expect(within(availableSection!).queryByText("Hidden Disabled")).toBeNull();
  expect(within(availableSection!).getByText("magpie-local/claude-sonnet-4.5")).toBeTruthy();
  expect(within(availableSection!).getByText("openai-main/claude-sonnet-4.5")).toBeTruthy();

  expect(within(availableSection!).queryAllByRole("switch")).toHaveLength(0);
  expect(within(availableSection!).queryByRole("button", { name: /更多操作|高级覆盖/ })).toBeNull();

  expect(screen.queryByText("sk-p********1234")).toBeNull();
  expect(screen.queryByLabelText("名称")).toBeNull();
  expect(screen.queryByLabelText("API 地址")).toBeNull();
  expect(screen.queryByLabelText("API Key")).toBeNull();

  const magpieClaudeRow = rows.find((r) => r.textContent?.includes("magpie-local/claude-sonnet-4.5"))!;
  const openaiClaudeRow = rows.find((r) => r.textContent?.includes("openai-main/claude-sonnet-4.5"))!;
  const gptRow = rows.find((r) => r.textContent?.includes("gpt-4o"))!;

  expect(within(magpieClaudeRow).getByRole("button", { name: "Magpie Local" })).toBeTruthy();
  const defaultStar = within(magpieClaudeRow).getByRole("button", { name: "当前默认模型" });
  expect(defaultStar.getAttribute("aria-pressed")).toBe("true");
  expect(defaultStar.classList.contains("size-7")).toBe(true);
  expect(defaultStar.classList.contains("border")).toBe(false);
  expect(defaultStar.textContent).toBe("");

  const openaiLink = within(openaiClaudeRow).getByRole("button", { name: "OpenAI Main" });
  fireEvent.click(openaiLink);
  const editDialog = await screen.findByRole("dialog", { name: "OpenAI Main" });
  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  expect(within(editDialog).getByText("sk-p********1234")).toBeTruthy();
  expect(within(editDialog).getByLabelText("名称")).toBeTruthy();
  fireEvent.click(within(editDialog).getByRole("button", { name: "关闭" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  const setDefaultBtn = within(gptRow).getByRole("button", { name: /设为默认模型/ });
  expect(setDefaultBtn.classList.contains("size-7")).toBe(true);
  expect(setDefaultBtn.classList.contains("border")).toBe(false);
  expect(setDefaultBtn.textContent).toBe("");
  fireEvent.click(setDefaultBtn);
  await waitFor(() => {
    expect(put).toHaveBeenCalledWith("/api/v1/settings", { body: { defaultModelID: "gpt-4o" } });
  });

  const testBtn = within(gptRow).getByRole("button", { name: "测试模型 gpt-4o" });
  expect(testBtn.classList.contains("size-7")).toBe(true);
  expect(testBtn.classList.contains("border")).toBe(false);
  expect(testBtn.textContent).toBe("");
  fireEvent.click(testBtn);
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-check", { body: { modelID: "gpt-4o", providerID: "openai-main" } });
  });

  query.clear();
});

it("pins default model, truncates Available models at 8 with expand-all, and searches across full list", async () => {
  const tenModels = Array.from({ length: 10 }, (_, i) => {
    const id = `model-${String(i + 1).padStart(2, "0")}`;
    return {
      info: makeModelInfo(id, `Model ${i + 1}`),
      providers: [{ providerID: "p1", providerName: "Provider One", disabled: false, weight: 1, info: makeModelInfo(id, `Model ${i + 1}`) }],
    };
  });
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") {
      return ok({ items: [{ id: "p1", name: "Provider One", preset: "openai", protocol: "openai-responses", baseURL: "https://api.openai.com/v1", apiKey: "", disabled: false, weight: 1, compat: {}, headers: [], models: tenModels.map((m) => ({ modelID: m.info.id })) }] });
    }
    if (path === "/api/v1/models") return ok({ items: tenModels });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "model-10" });
    return ok({ items: [] });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  await screen.findAllByText("Model 10");
  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']")!;
  const initialRows = within(availableSection).getAllByRole("listitem");
  expect(initialRows).toHaveLength(8);
  expect(initialRows[0].textContent).toContain("Model 10");
  expect(within(availableSection).queryByText("Model 9")).toBeNull();

  const searchInput = within(availableSection).getByRole("textbox");
  fireEvent.change(searchInput, { target: { value: "model-09" } });
  expect(within(availableSection).getByText("Model 9")).toBeTruthy();

  fireEvent.change(searchInput, { target: { value: "" } });
  expect(within(availableSection).getAllByRole("listitem")).toHaveLength(8);
  fireEvent.click(within(availableSection).getByRole("button", { name: "展开全部 10 个模型" }));
  expect(within(availableSection).getAllByRole("listitem")).toHaveLength(10);
  expect(within(availableSection).getByText("Model 9")).toBeTruthy();
  expect(within(availableSection).getByRole("button", { name: "收起" })).toBeTruthy();

  query.clear();
});

it("renders empty-state Magpie 3-col tile grid without custom-* or Remote Magpie tiles, handles local Magpie fallback and connect", async () => {
  const providers: unknown[] = [];
  let failMagpie = true;
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);
  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/model-discovery" && opts.body.localMagpie) {
      if (failMagpie) {
        return { error: { code: "common.upstream_error", message: "local magpie not running" }, response: new Response(null, { status: 502 }) };
      }
      return ok({
        detectedPreset: "magpie",
        detectedBaseURL: "http://127.0.0.1:3425/v1",
        items: [{ upstreamModelID: "claude-sonnet-4.5", status: "new", known: true, model: { modelID: "claude-sonnet-4.5" }, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5") }],
        removed: [],
      });
    }
    if (path === "/api/v1/modelproviders") {
      const created = { id: opts.body.id, name: opts.body.name, preset: opts.body.preset, protocol: "openai-completions", baseURL: opts.body.baseURL, apiKey: "", compat: {}, disabled: false, weight: 1, headers: [], models: opts.body.models ?? [], source: "" };
      providers.push(created);
      return ok(created);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const emptyHeading = await screen.findByRole("heading", { level: 2, name: "添加第一个供应商" });
  expect(emptyHeading).toBeTruthy();
  const emptySection = emptyHeading.closest("[data-section='add-provider']")!;
  expect(emptySection.className).not.toContain("rounded-card");
  expect(emptySection.className).not.toContain("border");
  const magpieBtn = screen.getByRole("button", { name: "magpie" });
  expect(magpieBtn.className).not.toContain("border");
  expect(magpieBtn.querySelector(".rounded-md.border")).toBeNull();
  expect(screen.queryByRole("heading", { level: 2, name: /默认模型/ })).toBeNull();
  expect(screen.queryByRole("heading", { level: 2, name: /可用模型/ })).toBeNull();

  expect(screen.getByText("本机")).toBeTruthy();
  expect(screen.getByText("中转聚合")).toBeTruthy();
  expect(screen.getByText("主流厂商")).toBeTruthy();
  expect(screen.getByRole("button", { name: "magpie" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "火山方舟" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "阿里云百炼" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Amazon Bedrock" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Custom OpenAI|Custom Anthropic|Custom Gemini|Custom System One/i })).toBeNull();
  expect(screen.queryByRole("button", { name: /远程 magpie|Remote magpie/i })).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "magpie" }));
  fireEvent.click(await screen.findByRole("button", { name: "连接本机 magpie" }));
  expect(await screen.findByRole("alert")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "改填自定义地址" }));
  expect(screen.getByLabelText(/API 地址/)).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /返回/ }));
  failMagpie = false;
  fireEvent.click(screen.getByRole("button", { name: "magpie" }));
  fireEvent.click(screen.getByRole("button", { name: "连接本机 magpie" }));
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", { body: { localMagpie: true } });
  });
  expect(post).not.toHaveBeenCalledWith("/api/v1/modelproviders", expect.anything());
  expect(await screen.findByText("已选 1 / 共 1")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "确认导入" }));
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", expect.objectContaining({
      body: expect.objectContaining({ preset: "magpie", baseURL: "http://127.0.0.1:3425/v1", models: [{ modelID: "claude-sonnet-4.5" }] }),
    }));
  });

  query.clear();
});

it("supports smart paste for OpenAI, multi-region DashScope, and unknown URL+Key into Custom Provider, plus region switch and Bedrock manual flow", async () => {
  const providers: Record<string, unknown>[] = [];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);
  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: opts.body.preset === "auto" ? "new-api" : opts.body.preset,
        detectedBaseURL: opts.body.baseURL || "https://relay.example.test/v1",
        items: [{ upstreamModelID: "gpt-4o", status: "new", known: true, model: { modelID: "gpt-4o" }, info: makeModelInfo("gpt-4o", "GPT-4o") }],
        removed: [],
      });
    }
    if (path === "/api/v1/modelproviders") {
      const created = { id: opts.body.id, name: opts.body.name, preset: opts.body.preset, protocol: "openai-completions", baseURL: opts.body.baseURL, apiKey: "sk-****", compat: {}, disabled: false, weight: 1, headers: [], models: opts.body.models ?? [], source: "" };
      providers.push(created);
      return ok(created);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const searchInput = await screen.findByPlaceholderText(modelsChinese.searchProvidersOrPaste);
  fireEvent.paste(searchInput, { clipboardData: { getData: () => "https://api.openai.com/v1" } });
  expect(screen.getByText("OpenAI")).toBeTruthy();
  expect(screen.getByLabelText(/API Key/)).toBeTruthy();
  expect(screen.queryByLabelText(/API 地址/)).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /返回/ }));
  const searchInput2 = screen.getByPlaceholderText(modelsChinese.searchProvidersOrPaste);
  fireEvent.paste(searchInput2, { clipboardData: { getData: () => "https://dashscope-intl.aliyuncs.com/compatible-mode/v1 sk-dash-intl-key-1234567890" } });
  expect(screen.getByText("阿里云百炼")).toBeTruthy();
  expect((screen.getByLabelText(/API Key/) as HTMLInputElement).value).toBe("sk-dash-intl-key-1234567890");
  expect(screen.getByRole("button", { name: "国际" }).getAttribute("aria-pressed")).toBe("true");

  fireEvent.click(screen.getByRole("button", { name: /返回/ }));
  fireEvent.click(screen.getByRole("button", { name: "火山方舟" }));
  fireEvent.click(screen.getByRole("button", { name: "国际" }));
  fireEvent.change(screen.getByLabelText(/API Key/), { target: { value: "sk-volc-test" } });
  fireEvent.click(screen.getByRole("button", { name: "连接" }));
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", {
      body: { preset: "volcengine", baseURL: "https://ark.ap-southeast.bytepluses.com/api/v3", apiKey: "sk-volc-test" },
    });
  });
  expect(post).not.toHaveBeenCalledWith("/api/v1/modelproviders", expect.anything());
  fireEvent.click(await screen.findByRole("button", { name: "确认导入" }));
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", expect.objectContaining({
      body: expect.objectContaining({ preset: "volcengine", baseURL: "https://ark.ap-southeast.bytepluses.com/api/v3" }),
    }));
  });

  fireEvent.click(await screen.findByRole("button", { name: /添加供应商/ }));
  const addDialog = await screen.findByRole("dialog", { name: modelsChinese.addProvider });
  expect(container.querySelector("[data-section='add-provider']")).toBeNull();
  const searchInput3 = within(addDialog).getByPlaceholderText(modelsChinese.searchProvidersOrPaste);
  fireEvent.paste(searchInput3, { clipboardData: { getData: () => "https://relay.example.test/v1 sk-relay-key-1234567890" } });
  expect((within(addDialog).getByLabelText(/API 地址/) as HTMLInputElement).value).toBe("https://relay.example.test/v1");
  expect((within(addDialog).getByLabelText(/API Key/) as HTMLInputElement).value).toBe("sk-relay-key-1234567890");
  fireEvent.click(within(addDialog).getByRole("button", { name: /高级：手动指定协议/ }));
  const protocolSelect = within(addDialog).getByLabelText(/协议/) as HTMLSelectElement;
  expect(Array.from(protocolSelect.options).map((o) => o.value)).toEqual(
    expect.arrayContaining(["auto", "custom-responses", "custom-completions", "custom-anthropic", "custom-gemini", "custom-systemone"]),
  );
  fireEvent.click(within(addDialog).getByRole("button", { name: "连接" }));
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", {
      body: { preset: "auto", baseURL: "https://relay.example.test/v1", apiKey: "sk-relay-key-1234567890" },
    });
  });
  const confirmImportBtn = await within(addDialog).findByRole("button", { name: "确认导入" });
  expect(addDialog.querySelector("svg[data-vendor-icon='new-api']")).not.toBeNull();
  fireEvent.click(confirmImportBtn);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  post.mockClear();
  fireEvent.click(await screen.findByRole("button", { name: /添加供应商/ }));
  const addDialog2 = await screen.findByRole("dialog", { name: modelsChinese.addProvider });
  fireEvent.click(within(addDialog2).getByRole("button", { name: "Amazon Bedrock" }));
  const bedrockURL = within(addDialog2).getByLabelText(/API 地址/) as HTMLInputElement;
  expect(bedrockURL.value).toBe("https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1");
  fireEvent.change(bedrockURL, { target: { value: "https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1" } });
  fireEvent.change(within(addDialog2).getByLabelText(/API Key/), { target: { value: "sk-bedrock-test" } });
  fireEvent.click(within(addDialog2).getByRole("button", { name: "连接" }));
  await waitFor(() => {
    expect(post).not.toHaveBeenCalledWith("/api/v1/model-discovery", expect.anything());
    expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", expect.objectContaining({
      body: expect.objectContaining({
        preset: "bedrock",
        baseURL: "https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1",
        apiKey: "sk-bedrock-test",
        models: [],
      }),
    }));
  });
  const bedrockDialog = await screen.findByRole("dialog", { name: "Amazon Bedrock" });
  expect(within(bedrockDialog).getByRole("textbox", { name: modelsChinese.modelID })).toBeTruthy();

  query.clear();
});

it("preserves legacy hidden fields, exposes 4 override fields, enforces moved key-leak guard, and supports toggledOffModels undo", async () => {
  const legacyProvider = {
    id: "legacy-or",
    name: "Legacy Router",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-o********9999",
    compat: { thinkingFormat: "openrouter", replayReasoning: true, disablePromptCacheKey: true },
    disabled: false,
    weight: 7,
    headers: [{ name: "X-Org", value: "acme" }],
    models: [
      {
        modelID: "claude-sonnet-4.5",
        upstreamModelID: "anthropic/claude-sonnet-4.5",
        schemaMode: "prompt",
        reasoning: "low",
        parameters: [{ name: "temperature", value: 0.3 }],
      },
    ],
    source: "",
  };
  let savedProvider = structuredClone(legacyProvider);

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(savedProvider)] });
    if (path === "/api/v1/model-catalog") return ok({ items: [makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] })] });
    if (path === "/api/v1/models") {
      return ok({
        items: savedProvider.models.map((m) => ({
          info: makeModelInfo(m.modelID, "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] }),
          providers: [{ providerID: "legacy-or", providerName: savedProvider.name, disabled: false, weight: 7, info: makeModelInfo(m.modelID, "Claude Sonnet 4.5") }],
        })),
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "claude-sonnet-4.5" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      savedProvider = { ...savedProvider, ...opts.body } as typeof savedProvider;
      return ok(savedProvider);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='legacy-or']");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(screen.queryByLabelText("名称")).toBeNull();
  expect(screen.queryByLabelText("API 地址")).toBeNull();
  expect(screen.queryByLabelText("API Key")).toBeNull();

  fireEvent.click(within(providerRow).getByRole("button", { name: /Legacy Router/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Legacy Router" });

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  expect(within(editDialog).getByLabelText("名称")).toBeTruthy();

  const urlInput = within(editDialog).getByLabelText("API 地址") as HTMLInputElement;
  fireEvent.change(urlInput, { target: { value: "https://other-host.example/v1" } });
  expect(within(editDialog).getByText(modelsChinese.movedKeyHint)).toBeTruthy();
  expect((within(editDialog).getByRole("button", { name: "保存" }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(urlInput, { target: { value: "https://openrouter.ai/api/v1" } });

  const nameInput = within(editDialog).getByLabelText("名称") as HTMLInputElement;
  fireEvent.change(nameInput, { target: { value: "Legacy Router Renamed" } });

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabModels }));
  expect(within(editDialog).queryByRole("button", { name: /更多操作|More/i })).toBeNull();
  const configureBtn = within(editDialog).getByRole("button", { name: /配置模型能力：claude-sonnet-4\.5/ });
  expect(configureBtn.classList.contains("size-7")).toBe(true);
  expect(configureBtn.classList.contains("border")).toBe(false);
  fireEvent.click(configureBtn);

  const overrideDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(overrideDialog).getByLabelText("上下文窗口")).toBeTruthy();
  expect(within(overrideDialog).getByLabelText("最大输出")).toBeTruthy();
  expect(within(overrideDialog).getByLabelText("推理能力")).toBeTruthy();
  expect(within(overrideDialog).getByText("输入模态")).toBeTruthy();
  expect(within(overrideDialog).queryByLabelText("结构化输出")).toBeNull();
  expect(within(overrideDialog).queryByLabelText("推理等级")).toBeNull();

  fireEvent.change(within(overrideDialog).getByLabelText("上下文窗口"), { target: { value: "256000" } });
  fireEvent.click(within(overrideDialog).getByRole("button", { name: modelsChinese.applyToDraft }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  const modelCheckbox = within(editDialog).getByRole("checkbox", { name: /启用模型 claude-sonnet-4\.5/ });
  fireEvent.click(modelCheckbox);
  expect(modelCheckbox.getAttribute("aria-checked")).toBe("false");
  fireEvent.click(modelCheckbox);
  expect(modelCheckbox.getAttribute("aria-checked")).toBe("true");
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: "保存" }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "legacy-or" } },
      body: expect.objectContaining({
        name: "Legacy Router Renamed",
        weight: 7,
        headers: [{ name: "X-Org", value: "acme" }],
        compat: { thinkingFormat: "openrouter", replayReasoning: true, disablePromptCacheKey: true },
        models: [expect.objectContaining({
          modelID: "claude-sonnet-4.5",
          upstreamModelID: "anthropic/claude-sonnet-4.5",
          contextWindow: 256000,
          schemaMode: "prompt",
          reasoning: "low",
          parameters: [{ name: "temperature", value: 0.3 }],
        })],
      }),
    }));
  });

  query.clear();
});

it("renders without crashing when provider response omits optional string fields", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") {
      return ok({ items: [{ id: "demo", name: "Local provider", preset: "openai", models: [], weight: 1 }] });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  expect((await screen.findAllByText("Local provider")).length).toBeGreaterThan(0);
  expect(screen.getByRole("button", { name: "添加供应商" })).toBeTruthy();
  query.clear();
});

it("validates empty and invalid manual model IDs with live locale alerts and recovers on valid input", async () => {
  let savedProvider = {
    id: "manual-provider",
    name: "Manual Provider",
    preset: "custom-completions",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:1/v1",
    apiKey: "",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [] as { modelID: string }[],
    source: "",
  };
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(savedProvider)] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: { modelID: string }[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      savedProvider = { ...savedProvider, models: opts.body.models ?? [] };
      return ok(savedProvider);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='manual-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(screen.queryByRole("button", { name: modelsChinese.addManually })).toBeNull();
  fireEvent.click(within(providerRow).getByRole("button", { name: /Manual Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Manual Provider" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addManually }));
  const addButton = within(editDialog).getByRole("button", { name: modelsChinese.addModel }) as HTMLButtonElement;
  expect(addButton.disabled).toBe(false);
  fireEvent.click(addButton);
  expect(within(editDialog).getByRole("alert").textContent).toBe(formatMessage(modelsChinese.invalidModelID, { id: "—" }));
  expect(put).not.toHaveBeenCalled();

  await act(async () => { chooseLocale("en"); });
  expect(within(editDialog).getByRole("alert").textContent).toBe(formatMessage(modelsEnglish.invalidModelID, { id: "—" }));

  const modelInput = within(editDialog).getByRole("textbox", { name: modelsEnglish.modelID });
  fireEvent.change(modelInput, { target: { value: "bad*model" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsEnglish.addModel }));
  expect(within(editDialog).getByRole("alert").textContent).toBe(formatMessage(modelsEnglish.invalidModelID, { id: "bad*model" }));

  await act(async () => { chooseLocale("zh-Hans"); });
  expect(within(editDialog).getByRole("alert").textContent).toBe(formatMessage(modelsChinese.invalidModelID, { id: "bad*model" }));

  fireEvent.change(modelInput, { target: { value: "pie/auto/gpt-6.3-astra" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addModel }));
  expect(put).not.toHaveBeenCalled();
  expect(await within(editDialog).findByText("pie/auto/gpt-6.3-astra")).toBeTruthy();
  expect(within(editDialog).queryByRole("alert")).toBeNull();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addManually }));
  const modelInput2 = within(editDialog).getByRole("textbox", { name: modelsChinese.modelID });
  fireEvent.change(modelInput2, { target: { value: "qwen3:32b" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addModel }));
  expect(put).not.toHaveBeenCalled();
  expect(await within(editDialog).findByText("qwen3:32b")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "manual-provider" } },
      body: expect.objectContaining({
        models: expect.arrayContaining([{ modelID: "pie/auto/gpt-6.3-astra" }, { modelID: "qwen3:32b" }]),
      }),
    }));
    const submittedModels = (put.mock.calls[0][1] as { body: { models: unknown[] } }).body.models;
    expect(submittedModels).toHaveLength(2);
  });
  query.clear();
});

it("keeps Edit Provider Dialog closed when clicking inside the delete ConfirmDialog", async () => {
  let providers = [
    {
      id: "delete-target",
      name: "Delete Target",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-t********9999",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "gpt-4o" }],
      source: "",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const del = vi.spyOn(client, "DELETE").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelproviders/{id}") {
      providers = [];
      return ok({});
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='delete-target']");
    expect(el).not.toBeNull();
    return el!;
  });

  fireEvent.click(within(providerRow).getByRole("button", { name: modelsChinese.delete }));
  const confirmDialog = await screen.findByRole("alertdialog");
  fireEvent.click(within(confirmDialog).getByRole("heading", { name: formatMessage(modelsChinese.deleteTitle, { name: "Delete Target" }) }));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(within(confirmDialog).getByText(modelsChinese.deleteHint));
  expect(screen.queryByRole("dialog")).toBeNull();

  const cancelBtn = within(confirmDialog).getByRole("button", { name: "取消" });
  expect(cancelBtn).toBeTruthy();
  fireEvent.click(cancelBtn);
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(del).not.toHaveBeenCalled();

  fireEvent.click(within(providerRow).getByRole("button", { name: modelsChinese.delete }));
  const confirmDialog2 = await screen.findByRole("alertdialog");
  fireEvent.click(within(confirmDialog2).getByText(modelsChinese.deleteHint));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(within(confirmDialog2).getByRole("button", { name: modelsChinese.delete }));
  await waitFor(() => {
    expect(del).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", { params: { path: { id: "delete-target" } } });
  });
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.queryByRole("dialog")).toBeNull();

  query.clear();
});

it("uses unified multi-word search, resolves catalog metadata for prefixed IDs in Edit Provider, clears default on last provider delete, and removes box-in-box borders", async () => {
  let defaultModelID = "pie/auto/claude-opus-4.5";
  let providers = [
    {
      id: "magpie-relay",
      name: "Magpie Relay",
      preset: "magpie",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:3425/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [
        { modelID: "pie/auto/claude-opus-4.5" },
        { modelID: "pie/auto/gpt-6.3-astra" },
        { modelID: "qwen3:32b" },
      ],
      source: "",
    },
    {
      id: "backup-empty",
      name: "Backup Empty",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [],
      source: "",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/model-catalog") {
      return ok({
        items: [
          makeModelInfo("claude-opus-4.5", "Claude Opus 4.5", {
            contextWindow: 200000,
            thinking: true,
            inputModalities: ["text", "image"],
          }),
        ],
      });
    }
    if (path === "/api/v1/models") {
      if (!providers.some((p) => p.id === "magpie-relay")) return ok({ items: [] });
      return ok({
        items: [
          {
            info: makeModelInfo("pie/auto/claude-opus-4.5", "Claude Opus 4.5", {
              contextWindow: 200000,
              thinking: true,
              inputModalities: ["text", "image"],
            }),
            providers: [{ providerID: "magpie-relay", providerName: "Magpie Relay", disabled: false, weight: 1, info: makeModelInfo("pie/auto/claude-opus-4.5", "Claude Opus 4.5") }],
          },
          {
            info: makeModelInfo("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra", { contextWindow: 128000 }),
            providers: [{ providerID: "magpie-relay", providerName: "Magpie Relay", disabled: false, weight: 1, info: makeModelInfo("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra") }],
          },
          {
            info: makeModelInfo("qwen3:32b", "Qwen3 32B", { contextWindow: 32768 }),
            providers: [{ providerID: "magpie-relay", providerName: "Magpie Relay", disabled: false, weight: 1, info: makeModelInfo("qwen3:32b", "Qwen3 32B") }],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "DELETE").mockImplementation((async (path: string, opts: { params?: { path?: { id?: string } } }) => {
    if (path === "/api/v1/modelproviders/{id}" && opts.params?.path?.id === "magpie-relay") {
      providers = providers.filter((p) => p.id !== "magpie-relay");
      defaultModelID = "";
      return ok(null);
    }
    return ok(null);
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  await screen.findByText("GPT-6.3 Astra");

  const defaultSection = container.querySelector<HTMLElement>("[data-section='default-model']")!;
  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']")!;
  const providersSection = container.querySelector<HTMLElement>("[data-section='providers']")!;
  expect(defaultSection.className).not.toContain("rounded-card");
  expect(defaultSection.className).toContain("border-b");
  expect(availableSection.className).not.toContain("rounded-card");
  expect(availableSection.className).toContain("border-b");
  expect(availableSection.querySelector("ul")!.className).not.toContain("rounded-md");
  expect(providersSection.className).toContain("pb-5");
  expect(providersSection.className).not.toContain("border-b");
  expect(providersSection.className).not.toContain("rounded-card");
  expect(providersSection.querySelector("ul")!.className).not.toContain("rounded-card");

  const availSearch = within(availableSection).getByRole("textbox");
  fireEvent.change(availSearch, { target: { value: "gpt 6.3" } });
  expect(within(availableSection).getAllByRole("listitem")).toHaveLength(1);
  expect(within(availableSection).getByText("GPT-6.3 Astra")).toBeTruthy();
  fireEvent.change(availSearch, { target: { value: "claude opus" } });
  expect(within(availableSection).getAllByRole("listitem")).toHaveLength(1);
  expect(within(availableSection).getByText("Claude Opus 4.5")).toBeTruthy();
  fireEvent.change(availSearch, { target: { value: "" } });

  const magpieRow = container.querySelector<HTMLElement>("[data-provider-id='magpie-relay']")!;
  fireEvent.click(within(magpieRow).getByRole("button", { name: /Magpie Relay/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Magpie Relay" });
  expect(within(editDialog).getByText("Claude Opus 4.5")).toBeTruthy();
  expect(within(editDialog).getByText("200K")).toBeTruthy();
  expect(within(editDialog).getByText(modelsChinese.reasoning)).toBeTruthy();
  expect(within(editDialog).getByText(modelsChinese.vision)).toBeTruthy();
  expect(editDialog.querySelector("ul")!.className).not.toContain("rounded-md");

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addManually }));
  const manualForm = within(editDialog).getByRole("textbox", { name: modelsChinese.modelID }).closest("form")!;
  expect(manualForm.className).not.toContain("rounded-md");

  const dialogSearch = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(dialogSearch, { target: { value: "pie/auto claude" } });
  expect(within(editDialog).getAllByRole("listitem")).toHaveLength(1);
  expect(within(editDialog).getByText("Claude Opus 4.5")).toBeTruthy();
  fireEvent.click(within(editDialog).getByRole("button", { name: "关闭" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  fireEvent.click(screen.getByRole("button", { name: modelsChinese.addProvider }));
  const addDialog = await screen.findByRole("dialog", { name: modelsChinese.addProvider });
  const magpieTile = within(addDialog).getByRole("button", { name: /^magpie\b/ });
  expect(magpieTile.className).not.toContain("border");
  expect(magpieTile.querySelector(".rounded-md.border")).toBeNull();
  fireEvent.click(magpieTile);
  const localConnectBtn = await within(addDialog).findByRole("button", { name: modelsChinese.connectLocalMagpie });
  expect(localConnectBtn.parentElement!.className).not.toContain("rounded-lg");
  expect(localConnectBtn.parentElement!.className).not.toContain("border");
  fireEvent.click(within(addDialog).getByRole("button", { name: "关闭" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  expect(within(defaultSection).getByRole("combobox").getAttribute("data-value")).toBe("pie/auto/claude-opus-4.5");
  fireEvent.click(within(magpieRow).getByRole("button", { name: modelsChinese.delete }));
  const confirm = await screen.findByRole("alertdialog");
  expect(within(confirm).getByText(modelsChinese.deleteHint)).toBeTruthy();
  fireEvent.click(within(confirm).getByRole("button", { name: modelsChinese.delete }));
  await waitFor(() => {
    expect(within(defaultSection).getByRole("combobox").getAttribute("data-value")).toBe("");
    expect(within(defaultSection).getByRole("combobox").textContent).toContain(modelsChinese.unspecified);
  });

  query.clear();
});

it("keeps fixed stable vendor order without row jumping on toggle, marks removed upstream models, and recovers from discovery errors", async () => {
  const provider = {
    id: "openrouter-sort",
    name: "OpenRouter Sort",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-o********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      { modelID: "custom-z-model" },
      { modelID: "qwen3:32b" },
    ],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  let failDiscovery = true;
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      if (failDiscovery) {
        return { error: { code: "common.upstream_error", message: "upstream timeout" }, response: new Response(null, { status: 502 }) };
      }
      return ok({
        detectedPreset: "openrouter",
        detectedBaseURL: "https://openrouter.ai/api/v1",
        items: [
          {
            upstreamModelID: "gpt-5.2",
            status: "new",
            known: true,
            model: { modelID: "gpt-5.2" },
            info: makeModelInfo("gpt-5.2", "GPT-5.2"),
          },
          {
            upstreamModelID: "anthropic/claude-opus-4.5",
            status: "new",
            known: true,
            model: { modelID: "anthropic/claude-opus-4.5" },
            info: makeModelInfo("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
          },
          {
            upstreamModelID: "qwen3:32b",
            status: "existing",
            known: true,
            model: { modelID: "qwen3:32b" },
            info: makeModelInfo("qwen3:32b", "Qwen3 32B"),
          },
        ],
        removed: [{ modelID: "custom-z-model" }],
      });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='openrouter-sort']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /OpenRouter Sort/ }));
  const editDialog = await screen.findByRole("dialog", { name: "OpenRouter Sort" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  expect(await within(editDialog).findByRole("alert")).toBeTruthy();

  failDiscovery = false;
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.retry }));
  await within(editDialog).findByText("GPT-5.2");
  expect(within(editDialog).getByText(modelsChinese.removedUpstream)).toBeTruthy();

  const getRowOrder = () =>
    within(editDialog).getAllByRole("listitem").map((li) => ({
      text: li.textContent ?? "",
      checked: within(li).getByRole("checkbox").getAttribute("aria-checked"),
    }));

  const rowsEmpty = getRowOrder();
  expect(rowsEmpty).toHaveLength(4);
  expect(rowsEmpty[0].text).toContain("gpt-5.2");
  expect(rowsEmpty[1].text).toContain("anthropic/claude-opus-4.5");
  expect(rowsEmpty[2].text).toContain("qwen3:32b");
  expect(rowsEmpty[3].text).toContain("custom-z-model");
  expect(rowsEmpty.map((r) => r.checked)).toEqual(["false", "false", "true", "true"]);

  fireEvent.click(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gpt-5.2" }) }));
  const afterToggle = getRowOrder();
  expect(afterToggle.map((r) => r.checked)).toEqual(["true", "false", "true", "true"]);
  expect(afterToggle[0].text).toContain("gpt-5.2");
  expect(afterToggle[1].text).toContain("anthropic/claude-opus-4.5");
  expect(afterToggle[2].text).toContain("qwen3:32b");
  expect(afterToggle[3].text).toContain("custom-z-model");

  const dialogSearch = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(dialogSearch, { target: { value: "gpt 5.2" } });
  const rowsFiltered = getRowOrder();
  expect(rowsFiltered).toHaveLength(1);
  expect(rowsFiltered[0].text).toContain("GPT-5.2");

  fireEvent.change(dialogSearch, { target: { value: "   " } });
  expect(getRowOrder().map((r) => r.checked)).toEqual(["true", "false", "true", "true"]);

  query.clear();
});

it("AC-1: Add Provider Step 2 defers POST until confirm, enforces <=8 all / >8 none / 0 allowed pre-selection, supports filtered bulk actions and Back draft preservation", async () => {
  const providers: Record<string, unknown>[] = [];
  let discoveryItems: Record<string, unknown>[] = [];

  const makeDiscovered = (id: string, name: string, overrides: Record<string, unknown> = {}) => ({
    upstreamModelID: id,
    status: "new",
    known: true,
    model: { modelID: id },
    info: makeModelInfo(id, name, overrides),
  });

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: opts.body.preset || "openrouter",
        detectedBaseURL: opts.body.baseURL || "https://openrouter.ai/api/v1",
        items: discoveryItems,
        removed: [],
      });
    }
    if (path === "/api/v1/modelproviders") {
      const created = {
        id: opts.body.id,
        name: opts.body.name,
        preset: opts.body.preset,
        protocol: "openai-completions",
        baseURL: opts.body.baseURL,
        apiKey: "sk-****",
        compat: {},
        disabled: false,
        weight: 1,
        headers: [],
        models: opts.body.models ?? [],
        source: "",
      };
      providers.push(created);
      return ok(created);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  discoveryItems = [
    makeDiscovered("anthropic/claude-opus-4.5", "Claude Opus 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] }),
    makeDiscovered("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true }),
    makeDiscovered("openai/gpt-5.2", "GPT-5.2", { contextWindow: 128000 }),
    makeDiscovered("openai/gpt-4o", "GPT-4o", { contextWindow: 128000, inputModalities: ["text", "image"] }),
    makeDiscovered("google/gemini-2.5-pro", "Gemini 2.5 Pro", { contextWindow: 1000000 }),
    makeDiscovered("deepseek/deepseek-r1", "DeepSeek R1", { thinking: true }),
    makeDiscovered("qwen/qwen3-32b", "Qwen3 32B"),
    makeDiscovered("meta/llama-3.3-70b", "Llama 3.3 70B"),
    makeDiscovered("mistral/mistral-large", "Mistral Large"),
  ];

  fireEvent.click(await screen.findByRole("button", { name: "OpenRouter" }));
  fireEvent.change(screen.getByLabelText(/API Key/), { target: { value: "sk-or-test-key" } });
  fireEvent.click(screen.getByRole("button", { name: "连接" }));

  expect(await screen.findByText("已选 0 / 共 9")).toBeTruthy();
  expect(post).not.toHaveBeenCalledWith("/api/v1/modelproviders", expect.anything());
  expect(screen.getAllByText("200K").length).toBeGreaterThan(0);
  expect(screen.getAllByText("推理").length).toBeGreaterThan(0);
  expect(screen.getAllByText("视觉").length).toBeGreaterThan(0);

  const step2Search = screen.getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(step2Search, { target: { value: "claude opus" } });
  expect(screen.getByText("当前匹配 1（已选 0 / 总已选 0）")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "全选" }));
  expect(screen.getByText("当前匹配 1（已选 1 / 总已选 1）")).toBeTruthy();

  fireEvent.change(step2Search, { target: { value: "openai" } });
  expect(screen.getByText("当前匹配 2（已选 0 / 总已选 1）")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "反选" }));
  expect(screen.getByText("当前匹配 2（已选 2 / 总已选 3）")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "清空" }));
  expect(screen.getByText("当前匹配 2（已选 0 / 总已选 1）")).toBeTruthy();

  fireEvent.change(step2Search, { target: { value: "gpt 5.2" } });
  fireEvent.click(screen.getByRole("button", { name: "全选" }));
  expect(screen.getByText("当前匹配 1（已选 1 / 总已选 2）")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /返回/ }));
  expect((screen.getByLabelText(/API Key/) as HTMLInputElement).value).toBe("sk-or-test-key");
  fireEvent.click(screen.getByRole("button", { name: "连接" }));
  expect(await screen.findByText("当前匹配 1（已选 1 / 总已选 2）")).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "确认导入" }));
  await waitFor(() => {
    const providerPosts = (post.mock.calls as unknown[][]).filter((call) => call[0] === "/api/v1/modelproviders");
    expect(providerPosts).toHaveLength(1);
    expect(providerPosts[0][1]).toEqual(expect.objectContaining({
      body: expect.objectContaining({
        preset: "openrouter",
        models: [{ modelID: "anthropic/claude-opus-4.5" }, { modelID: "openai/gpt-5.2" }],
      }),
    }));
  });

  post.mockClear();
  discoveryItems = Array.from({ length: 8 }, (_, i) => makeDiscovered(`ollama-m${i + 1}`, `Ollama M${i + 1}`));
  fireEvent.click(await screen.findByRole("button", { name: modelsChinese.addProvider }));
  const dialog8 = await screen.findByRole("dialog", { name: modelsChinese.addProvider });
  fireEvent.click(within(dialog8).getByRole("button", { name: "Ollama" }));
  fireEvent.click(within(dialog8).getByRole("button", { name: "连接" }));
  expect(await within(dialog8).findByText("已选 8 / 共 8")).toBeTruthy();
  expect(post).not.toHaveBeenCalledWith("/api/v1/modelproviders", expect.anything());
  fireEvent.click(within(dialog8).getByRole("button", { name: "确认导入" }));
  await waitFor(() => {
    const providerPosts = (post.mock.calls as unknown[][]).filter((call) => call[0] === "/api/v1/modelproviders");
    expect(providerPosts).toHaveLength(1);
    expect((providerPosts[0][1] as { body: { models: unknown[] } }).body.models).toHaveLength(8);
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  post.mockClear();
  discoveryItems = [];
  fireEvent.click(await screen.findByRole("button", { name: modelsChinese.addProvider }));
  const dialog0 = await screen.findByRole("dialog", { name: modelsChinese.addProvider });
  fireEvent.click(within(dialog0).getByRole("button", { name: /^Ollama/ }));
  fireEvent.click(within(dialog0).getByRole("button", { name: "连接" }));
  const confirmEmptyBtn = await within(dialog0).findByRole("button", { name: "确认导入" }) as HTMLButtonElement;
  expect(confirmEmptyBtn.disabled).toBe(false);
  fireEvent.click(confirmEmptyBtn);
  await waitFor(() => {
    const providerPosts = (post.mock.calls as unknown[][]).filter((call) => call[0] === "/api/v1/modelproviders");
    expect(providerPosts).toHaveLength(1);
    expect((providerPosts[0][1] as { body: { models: unknown[] } }).body.models).toEqual([]);
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  query.clear();
});

it("AC-2: Edit Provider bulk actions (clear -> filter -> select all / invert) stay in draft with 0 PUTs until Save, preserve out-of-filter rows, and reflect cleared default on Save", async () => {
  let defaultModelID = "claude-opus-4.5";
  let provider = {
    id: "bulk-provider",
    name: "Bulk Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-b********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      { modelID: "claude-opus-4.5", contextWindow: 200000 },
      { modelID: "claude-sonnet-4.5" },
      { modelID: "gpt-4o" },
    ],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") {
      return ok({
        items: provider.models.map((m) => ({
          info: makeModelInfo(m.modelID, m.modelID),
          providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 1, info: makeModelInfo(m.modelID, m.modelID) }],
        })),
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "openrouter",
        detectedBaseURL: "https://openrouter.ai/api/v1",
        items: [
          { upstreamModelID: "gpt-5.2", status: "new", known: true, model: { modelID: "gpt-5.2" }, info: makeModelInfo("gpt-5.2", "GPT-5.2") },
          { upstreamModelID: "qwen3:32b", status: "new", known: true, model: { modelID: "qwen3:32b" }, info: makeModelInfo("qwen3:32b", "Qwen3 32B") },
        ],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: { modelID: string }[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      provider = { ...provider, models: opts.body.models ?? [] } as typeof provider;
      if (!provider.models.some((m) => m.modelID === defaultModelID)) {
        defaultModelID = "";
      }
      return ok(provider);
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const defaultSection = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-section='default-model']");
    expect(el).not.toBeNull();
    return el!;
  });
  expect(within(defaultSection).getByRole("combobox").getAttribute("data-value")).toBe("claude-opus-4.5");

  const providerRow = container.querySelector<HTMLElement>("[data-provider-id='bulk-provider']")!;
  fireEvent.click(within(providerRow).getByRole("button", { name: /Bulk Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Bulk Provider" });

  const toolbar = editDialog.querySelector<HTMLElement>("[data-model-selector-toolbar]")!;
  const footer = editDialog.querySelector<HTMLElement>("[data-edit-provider-footer]")!;
  expect(toolbar).not.toBeNull();
  expect(footer).not.toBeNull();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await within(editDialog).findByText("GPT-5.2");
  expect(within(toolbar).getByText("已启用 3 / 共 5")).toBeTruthy();
  expect(within(footer).getByText("已启用 3 / 共 5")).toBeTruthy();

  put.mockClear();
  fireEvent.click(within(editDialog).getByRole("button", { name: "清空" }));
  expect(put).not.toHaveBeenCalled();
  expect(within(toolbar).getByText("已启用 0 / 共 5")).toBeTruthy();
  expect(within(footer).getByText("已启用 0 / 共 5")).toBeTruthy();
  expect(footer.textContent).toContain("(+0 / −3)");
  expect(within(footer).getByText(modelsChinese.defaultModelWillClear)).toBeTruthy();

  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "claude" } });
  expect(within(toolbar).getByText("当前匹配 2（已启用 0）")).toBeTruthy();
  expect(within(footer).getByText("已启用 0 / 共 5")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: "全选" }));
  expect(within(toolbar).getByText("当前匹配 2（已启用 2）")).toBeTruthy();
  expect(within(footer).getByText("已启用 2 / 共 5")).toBeTruthy();
  expect(footer.textContent).toContain("(+0 / −1)");
  expect(within(footer).queryByText(modelsChinese.defaultModelWillClear)).toBeNull();

  fireEvent.change(searchInput, { target: { value: "gpt" } });
  expect(within(toolbar).getByText("当前匹配 2（已启用 0）")).toBeTruthy();
  fireEvent.click(within(editDialog).getByRole("button", { name: "反选" }));
  expect(put).not.toHaveBeenCalled();
  expect(within(toolbar).getByText("当前匹配 2（已启用 2）")).toBeTruthy();
  expect(within(footer).getByText("已启用 4 / 共 5")).toBeTruthy();
  expect(footer.textContent).toContain("(+1 / −0)");

  fireEvent.change(searchInput, { target: { value: "" } });
  expect(within(toolbar).getByText("已启用 4 / 共 5")).toBeTruthy();
  expect(within(footer).getByText("已启用 4 / 共 5")).toBeTruthy();
  expect(footer.textContent).toContain("(+1 / −0)");

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const bodyModels = (put.mock.calls[0][1] as { body: { models: { modelID: string; contextWindow?: number }[] } }).body.models;
    expect(bodyModels.map((m) => m.modelID).sort()).toEqual(["claude-opus-4.5", "claude-sonnet-4.5", "gpt-4o", "gpt-5.2"]);
    expect(bodyModels.find((m) => m.modelID === "claude-opus-4.5")?.contextWindow).toBe(200000);
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  put.mockClear();
  fireEvent.click(within(providerRow).getByRole("button", { name: /Bulk Provider/ }));
  const editDialog2 = await screen.findByRole("dialog", { name: "Bulk Provider" });
  fireEvent.click(within(editDialog2).getByRole("button", { name: "清空" }));
  fireEvent.click(within(editDialog2).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      body: expect.objectContaining({ models: [] }),
    }));
  });
  await waitFor(() => {
    const combo = within(defaultSection).getByRole("combobox");
    expect(combo.getAttribute("data-value")).toBe("");
    expect(combo.textContent).toContain(modelsChinese.unspecified);
  });

  query.clear();
});

it("AC-2 (R1 M1): Edit Provider preserves all draft checkbox states and counts on Save PUT failure and succeeds on retry", async () => {
  let provider = {
    id: "bulk-fail-provider",
    name: "Bulk Fail Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-b********5678",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      { modelID: "claude-opus-4.5", contextWindow: 200000 },
      { modelID: "claude-sonnet-4.5" },
      { modelID: "gpt-4o" },
    ],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") {
      return ok({
        items: provider.models.map((m) => ({
          info: makeModelInfo(m.modelID, m.modelID),
          providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 1, info: makeModelInfo(m.modelID, m.modelID) }],
        })),
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "openrouter",
        detectedBaseURL: "https://openrouter.ai/api/v1",
        items: [
          { upstreamModelID: "claude-haiku-4.5", status: "new", known: true, model: { modelID: "claude-haiku-4.5" }, info: makeModelInfo("claude-haiku-4.5", "Claude Haiku 4.5") },
          { upstreamModelID: "gpt-5.2", status: "new", known: true, model: { modelID: "gpt-5.2" }, info: makeModelInfo("gpt-5.2", "GPT-5.2") },
        ],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  let failPut = true;
  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: { modelID: string }[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      if (failPut) {
        return { error: { code: "common.internal", message: "bulk update failed" }, response: new Response(null, { status: 500 }) };
      }
      provider = { ...provider, models: opts.body.models ?? [] } as typeof provider;
      return ok(provider);
    }
    return ok({});
  }) as never);

  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-error");
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-success");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='bulk-fail-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /Bulk Fail Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Bulk Fail Provider" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await within(editDialog).findByText("GPT-5.2");
  expect(within(editDialog).getAllByText("已启用 3 / 共 5").length).toBeGreaterThan(0);

  const checkboxState = (modelID: string) =>
    within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: modelID }) }).getAttribute("aria-checked");

  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "claude" } });
  expect(within(editDialog).getByText("当前匹配 3（已启用 2）")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: "清空" }));
  expect(put).not.toHaveBeenCalled();
  expect(within(editDialog).getByText("当前匹配 3（已启用 0）")).toBeTruthy();
  expect(checkboxState("claude-opus-4.5")).toBe("false");
  expect(checkboxState("claude-sonnet-4.5")).toBe("false");
  expect(checkboxState("claude-haiku-4.5")).toBe("false");

  toastError.mockClear();
  toastSuccess.mockClear();
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(toastError).toHaveBeenCalledWith("bulk update failed");
  });
  expect(toastSuccess).not.toHaveBeenCalled();

  expect(within(editDialog).getByText("当前匹配 3（已启用 0）")).toBeTruthy();
  expect(checkboxState("claude-opus-4.5")).toBe("false");
  expect(checkboxState("claude-sonnet-4.5")).toBe("false");
  expect(checkboxState("claude-haiku-4.5")).toBe("false");

  failPut = false;
  put.mockClear();
  toastError.mockClear();
  toastSuccess.mockClear();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "bulk-fail-provider" } },
      body: expect.objectContaining({ models: [{ modelID: "gpt-4o" }] }),
    }));
    expect(toastSuccess).toHaveBeenCalledWith(modelsChinese.providerUpdated);
  });
  expect(toastError).not.toHaveBeenCalled();
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  query.clear();
});

it("AC-2 (R2 M1): Edit Provider filtered Clear and Invert preserve all hidden fields of untouched out-of-filter models and toggled-off models", async () => {
  const betaModel = {
    modelID: "beta-1",
    upstreamModelID: "vendor/beta-1",
    contextWindow: 333000,
    maxOutputTokens: 16384,
    thinking: true,
    inputModalities: ["text", "image"],
    schemaMode: "prompt",
    reasoning: "high",
    parameters: [{ name: "temperature", value: 0.1 }],
  };
  const alphaOneModel = {
    modelID: "alpha-1",
    contextWindow: 200000,
    reasoning: "medium",
  };
  let provider = {
    id: "hidden-fields-provider",
    name: "Hidden Fields Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-h********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [alphaOneModel, betaModel] as Record<string, unknown>[],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "openrouter",
        detectedBaseURL: "https://openrouter.ai/api/v1",
        items: [
          { upstreamModelID: "alpha-2", status: "new", known: true, model: { modelID: "alpha-2" }, info: makeModelInfo("alpha-2", "Alpha 2") },
        ],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: Record<string, unknown>[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      provider = { ...provider, models: opts.body.models ?? [] };
      return ok(structuredClone(provider));
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='hidden-fields-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /Hidden Fields Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Hidden Fields Provider" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await within(editDialog).findByText("Alpha 2");

  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "alpha" } });
  expect(within(editDialog).getByText("当前匹配 2（已启用 1）")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: "反选" }));
  expect(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "alpha-2" }) }).getAttribute("aria-checked")).toBe("true");
  expect(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "alpha-1" }) }).getAttribute("aria-checked")).toBe("false");

  fireEvent.click(within(editDialog).getByRole("button", { name: "清空" }));
  expect(within(editDialog).getByText("当前匹配 2（已启用 0）")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: "反选" }));
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  expect((put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models).toEqual([
    alphaOneModel,
    betaModel,
    { modelID: "alpha-2" },
  ]);

  query.clear();
});

it("AC-2 (R2 M2): Edit Provider keeps previously unchecked models visible and preserves overrides across failed Save and retry", async () => {
  const alphaOne = { modelID: "alpha-1", contextWindow: 256000, reasoning: "high" };
  let provider = {
    id: "toggled-off-retry-provider",
    name: "Toggled Off Retry Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-t********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [alphaOne, { modelID: "alpha-2" }, { modelID: "beta-1" }] as Record<string, unknown>[],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  let failPut = true;
  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: Record<string, unknown>[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      if (failPut) {
        return { error: { code: "common.internal", message: "save failed" }, response: new Response(null, { status: 500 }) };
      }
      provider = { ...provider, models: opts.body.models ?? [] };
      return ok(structuredClone(provider));
    }
    return ok({});
  }) as never);

  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-error");
  const toastSuccess = vi.spyOn(toast, "success").mockImplementation(() => "toast-success");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='toggled-off-retry-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /Toggled Off Retry Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Toggled Off Retry Provider" });

  const checkboxState = (modelID: string) =>
    within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: modelID }) }).getAttribute("aria-checked");

  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "alpha" } });
  expect(within(editDialog).getByText("当前匹配 2（已启用 2）")).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: "清空" }));
  expect(checkboxState("alpha-1")).toBe("false");
  expect(checkboxState("alpha-2")).toBe("false");

  fireEvent.click(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "alpha-1" }) }));
  expect(checkboxState("alpha-1")).toBe("true");
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(toastError).toHaveBeenCalledWith("save failed");
  });
  expect(toastSuccess).not.toHaveBeenCalled();
  expect(checkboxState("alpha-1")).toBe("true");
  expect(checkboxState("alpha-2")).toBe("false");

  failPut = false;
  put.mockClear();
  toastError.mockClear();
  toastSuccess.mockClear();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(toastSuccess).toHaveBeenCalledWith(modelsChinese.providerUpdated);
  });
  expect((put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models).toEqual([
    alphaOne,
    { modelID: "beta-1" },
  ]);

  query.clear();
});

it("AC-2 (R2 Consider 1a): Edit Provider disables controls while Save PUT is pending and prevents concurrent PUTs", async () => {
  let provider = {
    id: "pending-bulk-provider",
    name: "Pending Bulk Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-p********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "alpha-1" }, { modelID: "beta-1" }] as { modelID: string }[],
    source: "",
  };
  let releasePut: (() => void) | undefined;

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: { modelID: string }[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      await new Promise<void>((resolve) => {
        releasePut = resolve;
      });
      provider = { ...provider, models: opts.body.models ?? [] };
      return ok(structuredClone(provider));
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='pending-bulk-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /Pending Bulk Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Pending Bulk Provider" });

  const selectAllBtn = within(editDialog).getByRole("button", { name: "全选" }) as HTMLButtonElement;
  const clearBtn = within(editDialog).getByRole("button", { name: "清空" }) as HTMLButtonElement;
  const invertBtn = within(editDialog).getByRole("button", { name: "反选" }) as HTMLButtonElement;
  const saveBtn = within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;

  fireEvent.click(invertBtn);
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(saveBtn);
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));

  expect(saveBtn.disabled).toBe(true);
  expect(selectAllBtn.disabled).toBe(true);
  expect(clearBtn.disabled).toBe(true);
  expect(invertBtn.disabled).toBe(true);

  fireEvent.click(saveBtn);
  fireEvent.click(selectAllBtn);
  expect(put).toHaveBeenCalledTimes(1);

  await act(async () => releasePut?.());
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  query.clear();
});

it("AC-2 (R2 Consider 1b): Edit Provider syncs provider cache on Save PUT success so reopening before refetch completes reads latest models", async () => {
  let provider = {
    id: "race-window-provider",
    name: "Race Window Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-r********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "alpha-1" }, { modelID: "alpha-2" }, { modelID: "beta-1" }] as { modelID: string }[],
    source: "",
  };
  let holdProvidersRefetch = false;
  const pendingRefetches: (() => void)[] = [];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") {
      if (holdProvidersRefetch) {
        await new Promise<void>((resolve) => {
          pendingRefetches.push(resolve);
        });
      }
      return ok({ items: [structuredClone(provider)] });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: { models?: { modelID: string }[] } }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      provider = { ...provider, models: opts.body.models ?? [] };
      holdProvidersRefetch = true;
      return ok(structuredClone(provider));
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='race-window-provider']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /Race Window Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Race Window Provider" });

  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "alpha" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: "清空" }));
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  expect((put.mock.calls[0][1] as { body: { models: { modelID: string }[] } }).body.models.map((m) => m.modelID)).toEqual(["beta-1"]);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(pendingRefetches.length).toBeGreaterThan(0);

  fireEvent.click(within(providerRow).getByRole("button", { name: /Race Window Provider/ }));
  const editDialog2 = await screen.findByRole("dialog", { name: "Race Window Provider" });
  expect(within(editDialog2).getAllByText("已启用 1 / 共 1").length).toBeGreaterThan(0);
  expect(within(editDialog2).getByText("beta-1")).toBeTruthy();

  holdProvidersRefetch = false;
  await act(async () => {
    while (pendingRefetches.length > 0) pendingRefetches.shift()?.();
  });
  query.clear();
});

it("AC-3 & AC-4: Available Models configures single-provider and split multi-provider rows directly without radio switcher and unifies borderless icon buttons", async () => {
  let providers = [
    {
      id: "magpie-local",
      name: "Magpie Local",
      preset: "magpie",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:3425/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5", contextWindow: 160000, reasoning: "high" }],
      source: "",
    },
    {
      id: "openai-main",
      name: "OpenAI Main",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-p********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [
        { modelID: "claude-sonnet-4.5", contextWindow: 220000, schemaMode: "prompt", parameters: [{ name: "temperature", value: 0.2 }] },
        { modelID: "gpt-4o", contextWindow: 128000, reasoning: "low" },
      ],
      source: "",
    },
  ];
  const defaultModelID = "magpie-local/claude-sonnet-4.5";

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true, inputModalities: ["text", "image"] }),
            providers: [
              { providerID: "magpie-local", providerName: "Magpie Local", disabled: false, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 160000 }) },
              { providerID: "openai-main", providerName: "OpenAI Main", disabled: false, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 220000 }) },
            ],
          },
          {
            info: makeModelInfo("gpt-4o", "GPT-4o", { contextWindow: 128000, inputModalities: ["text", "image"] }),
            providers: [
              { providerID: "openai-main", providerName: "OpenAI Main", disabled: false, weight: 1, info: makeModelInfo("gpt-4o", "GPT-4o") },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { params?: { path?: { id?: string } }; body: Record<string, unknown> }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      const targetID = opts.params?.path?.id;
      providers = providers.map((p) => (p.id === targetID ? { ...p, ...opts.body } as typeof p : p));
      return ok(providers.find((p) => p.id === targetID));
    }
    return ok({});
  }) as never);

  let checkCall = 0;
  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-check") {
      checkCall += 1;
      if (checkCall === 1) return ok({ modelID: "magpie-local/claude-sonnet-4.5", success: true, durationMilliseconds: 142 });
      return ok({ modelID: "gpt-4o", success: false, durationMilliseconds: 50, error: "upstream 401 unauthorized" });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(<TooltipProvider><QueryClientProvider client={query}><ModelsPage /></QueryClientProvider></TooltipProvider>);

  await screen.findAllByText(/Claude Sonnet 4\.5/);

  const defaultSection = container.querySelector<HTMLElement>("[data-section='default-model']")!;
  const defaultCheckBtn = within(defaultSection).getByRole("button", { name: "测试模型 magpie-local/claude-sonnet-4.5" });
  expect(defaultCheckBtn.classList.contains("size-7")).toBe(true);
  expect(defaultCheckBtn.classList.contains("border")).toBe(false);
  expect(defaultCheckBtn.classList.contains("bg-card")).toBe(false);
  expect(defaultCheckBtn.textContent).toBe("");
  fireEvent.click(defaultCheckBtn);
  expect(await within(defaultSection).findByText("142 ms")).toBeTruthy();

  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']")!;
  const listItems = within(availableSection).getAllByRole("listitem");
  const magpieClaudeRow = listItems.find((r) => r.textContent?.includes("magpie-local/claude-sonnet-4.5"))!;
  const openaiClaudeRow = listItems.find((r) => r.textContent?.includes("openai-main/claude-sonnet-4.5"))!;
  const gptRow = listItems.find((r) => r.textContent?.includes("gpt-4o"))!;

  const activeStar = within(magpieClaudeRow).getByRole("button", { name: "当前默认模型" });
  expect(activeStar.querySelector("svg")?.getAttribute("class")).toContain("fill-current");
  fireEvent.click(activeStar);
  expect(put).not.toHaveBeenCalled();

  const gptCheckBtn = within(gptRow).getByRole("button", { name: "测试模型 gpt-4o" });
  fireEvent.click(gptCheckBtn);
  const failStatus = await within(gptRow).findByRole("status", { name: "upstream 401 unauthorized" });
  expect(failStatus.textContent).toBe("");

  const gptConfigBtn = within(gptRow).getByRole("button", { name: "配置模型能力：gpt-4o" });
  expect(gptConfigBtn.classList.contains("size-7")).toBe(true);
  expect(gptConfigBtn.classList.contains("border")).toBe(false);
  expect(gptConfigBtn.classList.contains("bg-card")).toBe(false);
  fireEvent.click(gptConfigBtn);

  const singleDialog = await screen.findByRole("dialog", { name: /GPT-4o/ });
  expect(within(singleDialog).queryByRole("radiogroup")).toBeNull();
  expect((within(singleDialog).getByLabelText("上下文窗口") as HTMLInputElement).value).toBe("128000");
  fireEvent.change(within(singleDialog).getByLabelText("上下文窗口"), { target: { value: "256000" } });
  fireEvent.click(within(singleDialog).getByRole("button", { name: "保存" }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "openai-main" } },
      body: expect.objectContaining({
        models: expect.arrayContaining([
          expect.objectContaining({ modelID: "gpt-4o", contextWindow: 256000, reasoning: "low" }),
        ]),
      }),
    }));
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  put.mockClear();
  const openaiClaudeConfigBtn = within(openaiClaudeRow).getByRole("button", { name: "配置模型能力：openai-main/claude-sonnet-4.5" });
  fireEvent.click(openaiClaudeConfigBtn);
  const directProviderDialog = await screen.findByRole("dialog", { name: /Claude Sonnet 4\.5/ });
  expect(within(directProviderDialog).queryByRole("radiogroup")).toBeNull();
  expect(within(directProviderDialog).getByText(formatMessage(modelsChinese.overrideProviderSubtext, { name: "OpenAI Main" }))).toBeTruthy();
  expect((within(directProviderDialog).getByLabelText("上下文窗口") as HTMLInputElement).value).toBe("220000");

  fireEvent.change(within(directProviderDialog).getByLabelText("上下文窗口"), { target: { value: "300000" } });
  fireEvent.click(within(directProviderDialog).getByRole("button", { name: "保存" }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "openai-main" } },
      body: expect.objectContaining({
        models: expect.arrayContaining([
          expect.objectContaining({
            modelID: "claude-sonnet-4.5",
            contextWindow: 300000,
            schemaMode: "prompt",
            parameters: [{ name: "temperature", value: 0.2 }],
          }),
        ]),
      }),
    }));
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  query.clear();
});

it("renders dedicated provider vendor icons on Add Provider preset tiles, provider rows, and model vendor icons on default and available models", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const emptyQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const emptyView = render(
    <TooltipProvider>
      <QueryClientProvider client={emptyQuery}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  await screen.findByRole("heading", { level: 2, name: "添加第一个供应商" });
  const expectedTiles: readonly [string, string][] = [
    ["magpie", "magpie"],
    ["Ollama", "ollama"],
    ["OpenRouter", "openrouter"],
    ["New API", "new-api"],
    ["OpenAI", "openai"],
    ["Anthropic", "anthropic"],
    ["Google Gemini", "google"],
    ["DeepSeek", "deepseek"],
    ["火山方舟", "bytedance"],
    ["阿里云百炼", "alibaba"],
    ["Amazon Bedrock", "bedrock"],
  ];
  for (const [label, vendor] of expectedTiles) {
    const tile = screen.getByRole("button", { name: label });
    expect(tile.querySelector(`svg[data-vendor-icon='${vendor}']`), `missing ${vendor} icon on ${label}`).not.toBeNull();
  }
  emptyQuery.clear();
  emptyView.unmount();

  vi.restoreAllMocks();
  const providers = [
    {
      id: "or-relay",
      name: "OpenRouter Relay",
      preset: "openrouter",
      protocol: "openai-completions",
      baseURL: "https://openrouter.ai/api/v1",
      apiKey: "sk-o********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "anthropic/claude-opus-4.5" }],
      source: "",
    },
    {
      id: "my-local-ollama",
      name: "Local Ollama Proxy",
      preset: "custom-completions",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:11434/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "my-local-model-v1" }],
      source: "",
    },
    {
      id: "corp-gateway",
      name: "Corp Gateway",
      preset: "custom-completions",
      protocol: "openai-completions",
      baseURL: "https://llm.corp.internal/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "gpt-4o" }],
      source: "",
    },
  ];
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
            providers: [{ providerID: "or-relay", providerName: "OpenRouter Relay", disabled: false, weight: 1, info: makeModelInfo("anthropic/claude-opus-4.5", "Claude Opus 4.5") }],
          },
          {
            info: makeModelInfo("gpt-4o", "GPT-4o"),
            providers: [{ providerID: "corp-gateway", providerName: "Corp Gateway", disabled: false, weight: 1, info: makeModelInfo("gpt-4o", "GPT-4o") }],
          },
          {
            info: makeModelInfo("my-local-model-v1", "My Local Model"),
            providers: [{ providerID: "my-local-ollama", providerName: "Local Ollama Proxy", disabled: false, weight: 1, info: makeModelInfo("my-local-model-v1", "My Local Model") }],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "anthropic/claude-opus-4.5" });
    return ok({ items: [] });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  await screen.findAllByText("Claude Opus 4.5");

  const defaultSection = container.querySelector<HTMLElement>("[data-section='default-model']")!;
  const defaultTriggerIcon = defaultSection.querySelector("svg[data-vendor-icon='anthropic']");
  expect(defaultTriggerIcon).not.toBeNull();
  expect(defaultTriggerIcon?.getAttribute("width")).toBe("15");
  expect(defaultTriggerIcon?.getAttribute("height")).toBe("15");

  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']")!;
  const availableRows = within(availableSection).getAllByRole("listitem");
  const claudeAvailRow = availableRows.find((r) => r.textContent?.includes("Claude Opus 4.5"))!;
  const gptAvailRow = availableRows.find((r) => r.textContent?.includes("GPT-4o"))!;
  const localAvailRow = availableRows.find((r) => r.textContent?.includes("My Local Model"))!;
  expect(claudeAvailRow.querySelector("svg[data-vendor-icon='anthropic']")).not.toBeNull();
  expect(claudeAvailRow.querySelector("svg[data-vendor-icon='openrouter']")).toBeNull();
  expect(gptAvailRow.querySelector("svg[data-vendor-icon='openai']")).not.toBeNull();
  const localFallbackSvg = localAvailRow.querySelector("svg[data-vendor-fallback='model']");
  expect(localFallbackSvg).not.toBeNull();
  expect(localFallbackSvg?.classList.contains("lucide-sparkles")).toBe(true);
  expect(localFallbackSvg?.classList.contains("lucide-server")).toBe(false);

  const orRow = container.querySelector<HTMLElement>("[data-provider-id='or-relay']")!;
  const ollamaRow = container.querySelector<HTMLElement>("[data-provider-id='my-local-ollama']")!;
  const corpRow = container.querySelector<HTMLElement>("[data-provider-id='corp-gateway']")!;
  expect(orRow.querySelector("svg[data-vendor-icon='openrouter']")).not.toBeNull();
  expect(ollamaRow.querySelector("svg[data-vendor-icon='ollama']")).not.toBeNull();
  expect(corpRow.querySelector("svg[data-vendor-icon]")).toBeNull();
  const corpFallbackSvg = corpRow.querySelector("svg[data-vendor-fallback='provider']");
  expect(corpFallbackSvg).not.toBeNull();
  expect(corpFallbackSvg?.classList.contains("lucide-server")).toBe(true);
  expect(corpFallbackSvg?.classList.contains("lucide-sparkles")).toBe(false);

  query.clear();
});

it("preserves auto-detected New API preset icon on Step 2 import confirmation while falling back to Server for truly unknown custom relays", async () => {
  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/model-discovery") {
      const url = String(opts.body.baseURL ?? "");
      if (url.includes("relay.example.test")) {
        return ok({
          detectedPreset: "new-api",
          detectedBaseURL: url,
          items: [{ upstreamModelID: "gpt-4o", status: "new", known: true, model: { modelID: "gpt-4o" }, info: makeModelInfo("gpt-4o", "GPT-4o") }],
          removed: [],
        });
      }
      return ok({
        detectedPreset: "",
        detectedBaseURL: url,
        items: [{ upstreamModelID: "my-local-model-v1", status: "new", known: true, model: { modelID: "my-local-model-v1" }, info: makeModelInfo("my-local-model-v1", "My Local Model") }],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const searchInput = await screen.findByPlaceholderText(modelsChinese.searchProvidersOrPaste);
  fireEvent.paste(searchInput, { clipboardData: { getData: () => "https://relay.example.test/v1 sk-relay-key-1234567890" } });
  fireEvent.click(screen.getByRole("button", { name: "连接" }));
  await screen.findByRole("button", { name: "确认导入" });

  const step2Section = container.querySelector<HTMLElement>("[data-section='add-provider']")!;
  expect(step2Section.querySelector("svg[data-vendor-icon='new-api']")).not.toBeNull();
  expect(step2Section.querySelector("svg[data-vendor-fallback='provider']")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: /返回/ }));
  const urlInput = screen.getByLabelText(/API 地址/) as HTMLInputElement;
  fireEvent.change(urlInput, { target: { value: "https://unknown-gateway.internal.test/v1" } });
  fireEvent.click(screen.getByRole("button", { name: "连接" }));
  await screen.findByRole("button", { name: "确认导入" });

  const step2Unknown = container.querySelector<HTMLElement>("[data-section='add-provider']")!;
  expect(step2Unknown.querySelector("svg[data-vendor-icon='new-api']")).toBeNull();
  const unknownProviderSvg = step2Unknown.querySelector("svg[data-vendor-fallback='provider']");
  expect(unknownProviderSvg).not.toBeNull();
  expect(unknownProviderSvg?.classList.contains("lucide-server")).toBe(true);
  expect(unknownProviderSvg?.classList.contains("lucide-sparkles")).toBe(false);

  query.clear();
});

it("R6 AC-2: keeps single-column layout and splits multi-provider models with provider prefix, provider-specific capabilities, prefixed default, targeted test, and single-provider override", async () => {
  const anthropicSonnet = makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", {
    contextWindow: 200000,
    thinking: true,
    inputModalities: ["text", "image"],
  });
  const openrouterSonnet = makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", {
    contextWindow: 1000000,
    thinking: false,
    inputModalities: ["text"],
  });
  const gptMini = makeModelInfo("gpt-5-mini", "GPT-5 Mini", { contextWindow: 128000 });
  const decisionModel = makeModelInfo("router-decide", "Router Decide", { kind: "decision", contextWindow: 32000 });

  let providers = [
    {
      id: "anthropic",
      name: "Anthropic",
      preset: "anthropic",
      protocol: "anthropic-messages",
      baseURL: "https://api.anthropic.com/v1",
      apiKey: "sk-a********1111",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5", contextWindow: 200000 }],
      source: "",
    },
    {
      id: "openrouter",
      name: "OpenRouter",
      preset: "openrouter",
      protocol: "openai-completions",
      baseURL: "https://openrouter.ai/api/v1",
      apiKey: "sk-o********2222",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [
        { modelID: "claude-sonnet-4.5", contextWindow: 1000000, schemaMode: "prompt" },
        { modelID: "gpt-5-mini", contextWindow: 128000 },
        { modelID: "router-decide", kind: "decision" },
      ],
      source: "",
    },
  ];
  let defaultModelID = "claude-sonnet-4.5";

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: anthropicSonnet,
            providers: [
              { providerID: "anthropic", providerName: "Anthropic", disabled: false, weight: 1, info: anthropicSonnet },
              { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: openrouterSonnet },
            ],
          },
          {
            info: gptMini,
            providers: [
              { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: gptMini },
            ],
          },
          {
            info: decisionModel,
            providers: [
              { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: decisionModel },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { params?: { path?: { id?: string } }; body: Record<string, unknown> }) => {
    if (path === "/api/v1/settings") {
      defaultModelID = String(opts.body.defaultModelID ?? "");
      return ok({ defaultModelID });
    }
    if (path === "/api/v1/modelproviders/{id}") {
      const targetID = opts.params?.path?.id;
      providers = providers.map((p) => (p.id === targetID ? { ...p, ...opts.body } as typeof p : p));
      return ok(providers.find((p) => p.id === targetID));
    }
    return ok({});
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-check") {
      return ok({ modelID: "claude-sonnet-4.5", providerID: "openrouter", success: true, durationMilliseconds: 64 });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  await screen.findByText("GPT-5 Mini");

  const sections = Array.from(container.querySelectorAll("section[data-section]")).map((el) => el.getAttribute("data-section"));
  expect(sections).toEqual(["default-model", "available-models", "providers"]);
  expect(container.querySelector("[data-section='available-models']")?.parentElement?.className).not.toMatch(/grid-cols-2|lg:grid-cols-2/);

  const availableSection = container.querySelector<HTMLElement>("[data-section='available-models']")!;
  const rows = within(availableSection).getAllByRole("listitem");
  expect(rows).toHaveLength(4);

  const anthropicRow = rows.find((r) => r.textContent?.includes("anthropic/claude-sonnet-4.5"));
  const openrouterRow = rows.find((r) => r.textContent?.includes("openrouter/claude-sonnet-4.5"));
  const gptRow = rows.find((r) => r.textContent?.includes("gpt-5-mini"));
  const decisionRow = rows.find((r) => r.textContent?.includes("router-decide"));
  expect(anthropicRow).toBeTruthy();
  expect(openrouterRow).toBeTruthy();
  expect(gptRow).toBeTruthy();
  expect(decisionRow).toBeTruthy();

  expect(anthropicRow!.textContent).toContain("Anthropic / Claude Sonnet 4.5");
  expect(anthropicRow!.textContent).toContain("200K");
  expect(anthropicRow!.textContent).toContain(modelsChinese.reasoning);
  expect(anthropicRow!.textContent).toContain(modelsChinese.vision);

  expect(openrouterRow!.textContent).toContain("OpenRouter / Claude Sonnet 4.5");
  expect(openrouterRow!.textContent).toContain("1M");
  expect(openrouterRow!.textContent).not.toContain(modelsChinese.reasoning);
  expect(openrouterRow!.textContent).not.toContain(modelsChinese.vision);

  expect(gptRow!.textContent).not.toContain("OpenRouter / GPT-5 Mini");

  const decisionStar = within(decisionRow!).getByRole("button", { name: modelsChinese.cannotSetDefaultNonLLM }) as HTMLButtonElement;
  expect(decisionStar.disabled).toBe(true);

  const orStar = within(openrouterRow!).getByRole("button", {
    name: formatMessage(modelsChinese.setDefaultModelFor, { id: "openrouter/claude-sonnet-4.5" }),
  });
  fireEvent.click(orStar);
  await waitFor(() => {
    expect(put).toHaveBeenCalledWith("/api/v1/settings", { body: { defaultModelID: "openrouter/claude-sonnet-4.5" } });
  });

  const orTest = within(openrouterRow!).getByRole("button", {
    name: formatMessage(modelsChinese.testModel, { id: "openrouter/claude-sonnet-4.5" }),
  });
  fireEvent.click(orTest);
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-check", {
      body: { modelID: "claude-sonnet-4.5", providerID: "openrouter" },
    });
  });
  expect(await within(openrouterRow!).findByText("64 ms")).toBeTruthy();

  put.mockClear();
  const orConfig = within(openrouterRow!).getByRole("button", {
    name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openrouter/claude-sonnet-4.5" }),
  });
  fireEvent.click(orConfig);
  const overrideDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(overrideDialog).queryByRole("radiogroup")).toBeNull();
  expect(within(overrideDialog).getByText(formatMessage(modelsChinese.overrideProviderSubtext, { name: "OpenRouter" }))).toBeTruthy();
  fireEvent.change(within(overrideDialog).getByLabelText("上下文窗口"), { target: { value: "512000" } });
  fireEvent.click(within(overrideDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "openrouter" } },
      body: expect.objectContaining({
        models: expect.arrayContaining([
          expect.objectContaining({ modelID: "claude-sonnet-4.5", contextWindow: 512000, schemaMode: "prompt" }),
        ]),
      }),
    }));
  });

  query.clear();
});

it("R6 AC-4: Edit Provider runs as one unified local draft (0 PUTs until Save), keeps stable vendor order, supports view tabs, live diff, Reset, dirty discard guard, failure retry, and single atomic PUT", async () => {
  const initialModels = [
    { modelID: "anthropic/claude-opus-4.5", contextWindow: 200000, schemaMode: "prompt", parameters: [{ name: "temperature", value: 0.2 }] },
    { modelID: "anthropic/claude-sonnet-4.5", contextWindow: 200000 },
    { modelID: "openai/gpt-5.2" },
    { modelID: "openai/gpt-4o" },
    { modelID: "google/gemini-2.5-pro" },
    { modelID: "deepseek/deepseek-r1" },
    { modelID: "qwen/qwen3-32b" },
    { modelID: "meta/llama-3.3-70b" },
    { modelID: "mistral/mistral-large" },
    { modelID: "x-ai/grok-3" },
  ];
  let defaultModelID = "openai/gpt-5.2";
  let provider = {
    id: "openrouter-main",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-o********1234",
    compat: { thinkingFormat: "openrouter" },
    disabled: false,
    weight: 3,
    headers: [{ name: "X-Team", value: "core" }],
    models: structuredClone(initialModels) as Record<string, unknown>[],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") {
      return ok({
        items: provider.models.map((m) => ({
          info: makeModelInfo(String(m.modelID), String(m.modelID)),
          providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 3, info: makeModelInfo(String(m.modelID), String(m.modelID)) }],
        })),
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  let failPut = false;
  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/modelproviders/{id}") {
      if (failPut) {
        return { error: { code: "common.internal", message: "save failed" }, response: new Response(null, { status: 500 }) };
      }
      provider = { ...provider, ...opts.body } as typeof provider;
      const nextIDs = new Set(((opts.body.models as { modelID: string }[]) ?? []).map((m) => m.modelID));
      if (!nextIDs.has(defaultModelID)) defaultModelID = "";
      return ok(structuredClone(provider));
    }
    return ok({});
  }) as never);

  const toastError = vi.spyOn(toast, "error").mockImplementation(() => "toast-err");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const providerRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='openrouter-main']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(providerRow).getByRole("button", { name: /OpenRouter/ }));
  const editDialog = await screen.findByRole("dialog", { name: "OpenRouter" });

  const saveBtn = () => within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
  expect(saveBtn().disabled).toBe(true);
  expect(within(editDialog).queryByRole("button", { name: modelsChinese.resetDraft })).toBeNull();

  const getVisibleModelIDs = () =>
    within(editDialog).getAllByRole("checkbox").map((cb) => cb.getAttribute("aria-label") ?? "");
  const initialOrder = getVisibleModelIDs();
  expect(initialOrder).toHaveLength(10);

  fireEvent.click(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "openai/gpt-5.2" }) }));
  expect(getVisibleModelIDs()).toEqual(initialOrder);
  expect(within(editDialog).getByText(modelsChinese.defaultModelWillClear)).toBeTruthy();
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.clearSelection }));
  const searchInput = within(editDialog).getByPlaceholderText(modelsChinese.searchModels);
  fireEvent.change(searchInput, { target: { value: "claude" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.selectAll }));
  fireEvent.change(searchInput, { target: { value: "gpt" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.invertSelection }));
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.invertSelection }));
  fireEvent.change(searchInput, { target: { value: "" } });

  fireEvent.click(within(editDialog).getByRole("button", { name: new RegExp(`^${modelsChinese.filterEnabled}`) }));
  expect(within(editDialog).getAllByRole("checkbox")).toHaveLength(2);
  fireEvent.click(within(editDialog).getByRole("button", { name: new RegExp(`^${modelsChinese.filterDisabled}`) }));
  expect(within(editDialog).getAllByRole("checkbox")).toHaveLength(8);
  fireEvent.click(within(editDialog).getByRole("button", { name: new RegExp(`^${modelsChinese.filterAll}`) }));
  expect(within(editDialog).getAllByRole("checkbox")).toHaveLength(10);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addManually }));
  fireEvent.change(within(editDialog).getByRole("textbox", { name: modelsChinese.modelID }), { target: { value: "team/alpha" } });
  fireEvent.change(within(editDialog).getByRole("textbox", { name: modelsChinese.upstreamModelName }), { target: { value: "anthropic/claude-sonnet-4.5" } });
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.addModel }));
  expect(within(editDialog).getByText(/team\/alpha.*anthropic\/claude-sonnet-4\.5/)).toBeTruthy();

  const ac4Footer = editDialog.querySelector<HTMLElement>("[data-edit-provider-footer]")!;
  expect(ac4Footer).not.toBeNull();
  expect(within(ac4Footer).getByText("已启用 3 / 共 11")).toBeTruthy();
  expect(ac4Footer.textContent).toContain("(+1 / −8)");
  expect(ac4Footer.textContent).toContain(modelsChinese.unsavedChanges);

  fireEvent.click(within(editDialog).getByRole("button", { name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "anthropic/claude-opus-4.5" }) }));
  const capDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  fireEvent.change(within(capDialog).getByLabelText(modelsChinese.contextWindow), { target: { value: "300000" } });
  fireEvent.click(within(capDialog).getByRole("button", { name: modelsChinese.applyToDraft }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  fireEvent.change(within(editDialog).getByLabelText(modelsChinese.name), { target: { value: "OpenRouter Team" } });

  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.cancel }));
  const discardConfirm = await screen.findByRole("alertdialog");
  expect(within(discardConfirm).getByText(modelsChinese.discardChangesTitle)).toBeTruthy();
  fireEvent.click(within(discardConfirm).getByRole("button", { name: modelsChinese.keepEditing }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect((within(editDialog).getByLabelText(modelsChinese.name) as HTMLInputElement).value).toBe("OpenRouter Team");

  failPut = true;
  fireEvent.click(saveBtn());
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(toastError).toHaveBeenCalledWith("save failed");
  });
  expect(screen.getByRole("dialog", { name: "OpenRouter Team" })).toBeTruthy();
  expect((within(editDialog).getByLabelText(modelsChinese.name) as HTMLInputElement).value).toBe("OpenRouter Team");

  failPut = false;
  put.mockClear();
  fireEvent.click(saveBtn());
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", expect.objectContaining({
      params: { path: { id: "openrouter-main" } },
      body: expect.objectContaining({
        name: "OpenRouter Team",
        weight: 3,
        headers: [{ name: "X-Team", value: "core" }],
        compat: { thinkingFormat: "openrouter" },
        models: [
          expect.objectContaining({
            modelID: "anthropic/claude-opus-4.5",
            contextWindow: 300000,
            schemaMode: "prompt",
            parameters: [{ name: "temperature", value: 0.2 }],
          }),
          expect.objectContaining({ modelID: "anthropic/claude-sonnet-4.5", contextWindow: 200000 }),
          expect.objectContaining({ modelID: "team/alpha", upstreamModelID: "anthropic/claude-sonnet-4.5" }),
        ],
      }),
    }));
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  const updatedRow = container.querySelector<HTMLElement>("[data-provider-id='openrouter-main']")!;
  fireEvent.click(within(updatedRow).getByRole("button", { name: /OpenRouter Team/ }));
  const editDialog2 = await screen.findByRole("dialog", { name: "OpenRouter Team" });
  fireEvent.click(within(editDialog2).getByRole("button", { name: modelsChinese.clearSelection }));
  expect(within(editDialog2).getByRole("button", { name: modelsChinese.resetDraft })).toBeTruthy();
  fireEvent.click(within(editDialog2).getByRole("button", { name: modelsChinese.resetDraft }));
  expect((within(editDialog2).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement).disabled).toBe(true);
  expect(within(editDialog2).queryByRole("button", { name: modelsChinese.resetDraft })).toBeNull();

  put.mockClear();
  fireEvent.click(within(editDialog2).getByRole("button", { name: modelsChinese.clearSelection }));
  fireEvent.keyDown(editDialog2, { key: "Escape" });
  const discardConfirm2 = await screen.findByRole("alertdialog");
  fireEvent.click(within(discardConfirm2).getByRole("button", { name: modelsChinese.discardChanges }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R1 M1 & M2: AvailableModelsSection blocks colliding split star while keeping Test/Edit working, leaves bare default unpinned, and highlights single-provider row for saved b/m", async () => {
  let defaultModelID = "m";
  let shrunkToSingle = false;
  let providers = [
    {
      id: "a",
      name: "Provider A",
      preset: "custom-completions",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:8101/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "m", contextWindow: 128000 }],
      source: "",
    },
    {
      id: "b",
      name: "Provider B",
      preset: "custom-completions",
      protocol: "openai-completions",
      baseURL: "http://127.0.0.1:8102/v1",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [
        { modelID: "m", contextWindow: 256000 },
        { modelID: "a/m", contextWindow: 64000 },
      ],
      source: "",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/models") {
      if (shrunkToSingle) {
        return ok({
          items: [
            {
              info: makeModelInfo("m", "Model M", { contextWindow: 256000 }),
              providers: [
                { providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: makeModelInfo("m", "Model M", { contextWindow: 256000 }) },
              ],
            },
          ],
        });
      }
      return ok({
        items: [
          {
            info: makeModelInfo("m", "Model M"),
            providers: [
              { providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: makeModelInfo("m", "Model M", { contextWindow: 128000 }) },
              { providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: makeModelInfo("m", "Model M", { contextWindow: 256000 }) },
            ],
          },
          {
            info: makeModelInfo("a/m", "Literal A/M", { contextWindow: 64000 }),
            providers: [
              { providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: makeModelInfo("a/m", "Literal A/M", { contextWindow: 64000 }) },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/settings") {
      defaultModelID = String(opts.body.defaultModelID ?? "");
      return ok({ defaultModelID });
    }
    if (path === "/api/v1/modelproviders/{id}") {
      return ok(providers[0]);
    }
    return ok({});
  }) as never);

  const post = vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-check") {
      return ok({ modelID: "m", providerID: "a", success: true, durationMilliseconds: 42 });
    }
    return ok({});
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider delayDuration={0}>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const availableSection = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-section='available-models']");
    expect(el).not.toBeNull();
    expect(within(el!).getAllByRole("listitem")).toHaveLength(3);
    return el!;
  });

  const rows = within(availableSection).getAllByRole("listitem");
  const aSplitRow = rows.find((r) => r.textContent?.includes("Provider A / Model M"))!;
  const bSplitRow = rows.find((r) => r.textContent?.includes("Provider B / Model M"))!;
  const literalRow = rows.find((r) => r.textContent?.includes("Literal A/M"))!;

  const collisionReason = formatMessage(modelsChinese.cannotSetDefaultCollision, { id: "a/m" });
  const aStar = within(aSplitRow).getByRole("button", { name: collisionReason }) as HTMLButtonElement;
  expect(aStar.disabled).toBe(true);
  expect(aStar.getAttribute("aria-pressed")).toBe("false");
  const aStarTrigger = aStar.parentElement as HTMLElement;
  expect(aStarTrigger.getAttribute("tabindex")).toBe("0");
  fireEvent.focus(aStarTrigger);
  await waitFor(() => {
    expect(screen.getAllByRole("tooltip").some((tip) => tip.textContent?.includes(collisionReason))).toBe(true);
  });
  fireEvent.blur(aStarTrigger);
  fireEvent.click(aStarTrigger);
  fireEvent.click(aStar);
  expect(put).not.toHaveBeenCalled();

  const aButtons = within(aSplitRow).getAllByRole("button");
  const aTestBtn = aButtons.find((b) => (b.getAttribute("aria-label") ?? "").includes("测试模型"))!;
  fireEvent.click(aTestBtn);
  await waitFor(() => {
    expect(post).toHaveBeenCalledWith("/api/v1/model-check", { body: { modelID: "m", providerID: "a" } });
  });

  const aConfigBtn = aButtons.find((b) => (b.getAttribute("aria-label") ?? "").includes("配置模型能力"))!;
  fireEvent.click(aConfigBtn);
  const overrideDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(overrideDialog).getByText(formatMessage(modelsChinese.overrideProviderSubtext, { name: "Provider A" }))).toBeTruthy();
  fireEvent.click(within(overrideDialog).getByRole("button", { name: modelsChinese.cancel }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  const literalStar = within(literalRow).getByRole("button", { name: formatMessage(modelsChinese.setDefaultModelFor, { id: "a/m" }) }) as HTMLButtonElement;
  expect(literalStar.disabled).toBe(false);
  fireEvent.click(literalStar);
  await waitFor(() => {
    expect(put).toHaveBeenCalledWith("/api/v1/settings", { body: { defaultModelID: "a/m" } });
  });

  put.mockClear();
  const bStar = within(bSplitRow).getByRole("button", { name: formatMessage(modelsChinese.setDefaultModelFor, { id: "b/m" }) });
  fireEvent.click(bStar);
  await waitFor(() => {
    expect(put).toHaveBeenCalledWith("/api/v1/settings", { body: { defaultModelID: "b/m" } });
  });

  shrunkToSingle = true;
  providers = [providers[1]];
  await act(async () => {
    await query.invalidateQueries();
  });

  await waitFor(() => {
    const singleRows = within(availableSection).getAllByRole("listitem");
    expect(singleRows).toHaveLength(1);
    const singleStar = within(singleRows[0]).getByRole("button", { name: modelsChinese.currentDefaultModel });
    expect(singleStar.getAttribute("aria-pressed")).toBe("true");
  });
  const defaultCombo = container.querySelector<HTMLElement>("[data-section='default-model']")!.querySelector("[role='combobox']")!;
  expect(defaultCombo.textContent).toContain("Model M");
  expect(defaultCombo.textContent).not.toContain("当前未添加");

  query.clear();
});

it("R1 M3: Reset restores original discovered suggestions and preserves removedUpstream badge with 0 PUTs", async () => {
  const provider = {
    id: "reset-prov",
    name: "Reset Provider",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-r********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "old-model", contextWindow: 128000 }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        items: [
          {
            upstreamModelID: "new-model",
            status: "new",
            known: true,
            model: { modelID: "new-model", contextWindow: 64000 },
            info: makeModelInfo("new-model", "New Model", { contextWindow: 64000 }),
          },
        ],
        removed: [{ modelID: "old-model" }],
      });
    }
    return ok({});
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='reset-prov']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Reset Provider/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Reset Provider" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await within(editDialog).findByText("New Model");
  expect(within(editDialog).getByText(modelsChinese.removedUpstream)).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "new-model" }) }));
  fireEvent.click(within(editDialog).getByRole("button", { name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "new-model" }) }));
  const capDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  fireEvent.change(within(capDialog).getByLabelText(modelsChinese.contextWindow), { target: { value: "300000" } });
  fireEvent.click(within(capDialog).getByRole("button", { name: modelsChinese.applyToDraft }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.resetDraft }));
  expect(put).not.toHaveBeenCalled();
  expect(within(editDialog).getByText(modelsChinese.removedUpstream)).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "new-model" }) }));
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const bodyModels = (put.mock.calls[0][1] as { body: { models: { modelID: string; contextWindow?: number }[] } }).body.models;
    const savedNew = bodyModels.find((m) => m.modelID === "new-model");
    expect(savedNew?.contextWindow).toBe(64000);
  });

  query.clear();
});

it("R1 M4: default-model-clear warning matches backend exact-first + kind=llm resolution across literal IDs, decision models, and backup LLM routes", async () => {
  let defaultModelID = "openai/gpt-5-mini";
  let providers: Record<string, unknown>[] = [
    {
      id: "openai",
      name: "OpenAI",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-o********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "openai/gpt-5-mini" }],
      source: "",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers.map((p) => structuredClone(p)) });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID });
    return ok({ items: [] });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const openaiRow = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='openai']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(openaiRow).getByRole("button", { name: /OpenAI/ }));
  const dlgA = await screen.findByRole("dialog", { name: "OpenAI" });
  fireEvent.click(within(dlgA).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "openai/gpt-5-mini" }) }));
  expect(within(dlgA).getByText(modelsChinese.defaultModelWillClear)).toBeTruthy();
  fireEvent.click(within(dlgA).getByRole("button", { name: modelsChinese.resetDraft }));
  fireEvent.click(within(dlgA).getByRole("button", { name: modelsChinese.cancel }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  defaultModelID = "m";
  providers = [
    {
      id: "prov-a",
      name: "Provider A",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-a********1111",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "m" }],
      source: "",
    },
    {
      id: "sys1",
      name: "System One",
      preset: "custom-systemone",
      protocol: "systemone",
      baseURL: "http://127.0.0.1:9001",
      apiKey: "",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "m", kind: "decision" }],
      source: "",
    },
  ];
  await act(async () => {
    await query.invalidateQueries();
  });

  const rowA = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='prov-a']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(rowA).getByRole("button", { name: /Provider A/ }));
  const dlgB = await screen.findByRole("dialog", { name: "Provider A" });
  fireEvent.click(within(dlgB).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "m" }) }));
  expect(within(dlgB).getByText(modelsChinese.defaultModelWillClear)).toBeTruthy();
  fireEvent.click(within(dlgB).getByRole("button", { name: modelsChinese.resetDraft }));
  fireEvent.click(within(dlgB).getByRole("button", { name: modelsChinese.cancel }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  providers.push({
    id: "prov-b",
    name: "Provider B",
    preset: "anthropic",
    protocol: "anthropic-messages",
    baseURL: "https://api.anthropic.com",
    apiKey: "sk-b********2222",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "m" }],
    source: "",
  });
  await act(async () => {
    await query.invalidateQueries();
  });

  fireEvent.click(within(rowA).getByRole("button", { name: /Provider A/ }));
  const dlgC = await screen.findByRole("dialog", { name: "Provider A" });
  fireEvent.click(within(dlgC).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "m" }) }));
  expect(within(dlgC).queryByText(modelsChinese.defaultModelWillClear)).toBeNull();

  query.clear();
});

it("R1 M5: Refresh discovery omits apiKey when keeping, sends apiKey:'' when clearKey is checked, and sends replacement key when typed, with 0 PUTs", async () => {
  const provider = {
    id: "custom-disc",
    name: "Custom Disc",
    preset: "custom-completions",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:8001/v1",
    apiKey: "sk-s********9999",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "m1" }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const discoveryBodies: Record<string, unknown>[] = [];
  vi.spyOn(client, "POST").mockImplementation((async (path: string, opts: { body: Record<string, unknown> }) => {
    if (path === "/api/v1/model-discovery") {
      discoveryBodies.push(structuredClone(opts.body));
      return ok({ items: [], removed: [] });
    }
    return ok({});
  }) as never);
  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='custom-disc']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Custom Disc/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Custom Disc" });

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(discoveryBodies).toHaveLength(1));
  expect("apiKey" in discoveryBodies[0]).toBe(false);

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  fireEvent.change(within(editDialog).getByLabelText(modelsChinese.apiAddress), { target: { value: "http://127.0.0.1:8002/v1" } });
  fireEvent.click(within(editDialog).getByLabelText(modelsChinese.clearSavedKey));
  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabModels }));
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(discoveryBodies).toHaveLength(2));
  expect(discoveryBodies[1].apiKey).toBe("");
  expect(discoveryBodies[1].baseURL).toBe("http://127.0.0.1:8002/v1");

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  fireEvent.click(within(editDialog).getByLabelText(modelsChinese.clearSavedKey));
  fireEvent.change(within(editDialog).getByLabelText(modelsChinese.apiKey), { target: { value: "sk-new-replacement" } });
  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabModels }));
  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(discoveryBodies).toHaveLength(3));
  expect(discoveryBodies[2].apiKey).toBe("sk-new-replacement");

  expect(put).not.toHaveBeenCalled();
  query.clear();
});

it("R1 M6: shows disabled split rows in mixed multi-provider splits while hiding single-disabled models, and discloses disabled star tooltip on hover & focus with 0 PUTs on click", async () => {
  const providers = [
    {
      id: "prov-a",
      name: "Provider A",
      preset: "anthropic",
      protocol: "anthropic-messages",
      baseURL: "https://api.anthropic.com",
      apiKey: "sk-a********1111",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5" }],
      source: "",
    },
    {
      id: "prov-b",
      name: "Provider B",
      preset: "openrouter",
      protocol: "openai-completions",
      baseURL: "https://openrouter.ai/api/v1",
      apiKey: "sk-b********2222",
      compat: {},
      disabled: true,
      weight: 1,
      headers: [],
      models: [{ modelID: "claude-sonnet-4.5" }, { modelID: "only-disabled-model" }],
      source: "",
    },
    {
      id: "prov-zero",
      name: "Zero Weight",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-z********3333",
      compat: {},
      disabled: false,
      weight: 0,
      headers: [],
      models: [{ modelID: "zero-model" }],
      source: "",
    },
  ];

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: providers });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5"),
            providers: [
              { providerID: "prov-a", providerName: "Provider A", disabled: false, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5") },
              { providerID: "prov-b", providerName: "Provider B", disabled: true, weight: 1, info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5") },
            ],
          },
          {
            info: makeModelInfo("only-disabled-model", "Only Disabled"),
            providers: [
              { providerID: "prov-b", providerName: "Provider B", disabled: true, weight: 1, info: makeModelInfo("only-disabled-model", "Only Disabled") },
            ],
          },
          {
            info: makeModelInfo("zero-model", "Zero Model"),
            providers: [
              { providerID: "prov-zero", providerName: "Zero Weight", disabled: false, weight: 0, info: makeModelInfo("zero-model", "Zero Model") },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok({})) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider delayDuration={0}>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const availableSection = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-section='available-models']");
    expect(el).not.toBeNull();
    expect(within(el!).getAllByRole("listitem").length).toBeGreaterThanOrEqual(2);
    return el!;
  });

  expect(within(availableSection).queryByText("Only Disabled")).toBeNull();
  const rows = within(availableSection).getAllByRole("listitem");
  expect(rows).toHaveLength(3);
  const disabledSplitRow = rows.find((r) => r.textContent?.includes("Provider B / Claude Sonnet 4.5"))!;
  expect(disabledSplitRow).toBeTruthy();
  expect(within(disabledSplitRow).getByText(modelsChinese.disabled)).toBeTruthy();

  const disabledStar = within(disabledSplitRow).getByRole("button", { name: modelsChinese.cannotSetDefaultInactive }) as HTMLButtonElement;
  expect(disabledStar.disabled).toBe(true);
  const triggerSpan = disabledStar.parentElement as HTMLElement;
  expect(triggerSpan.tagName).toBe("SPAN");
  expect(triggerSpan.getAttribute("tabindex")).toBe("0");

  fireEvent.focus(triggerSpan);
  await waitFor(() => {
    const tips = screen.getAllByRole("tooltip");
    expect(tips.some((tip) => tip.textContent?.includes(modelsChinese.cannotSetDefaultInactive))).toBe(true);
  });
  fireEvent.blur(triggerSpan);

  fireEvent.click(triggerSpan);
  fireEvent.click(disabledStar);
  expect(put).not.toHaveBeenCalled();

  const zeroRow = rows.find((r) => r.textContent?.includes("Zero Model"))!;
  const zeroStar = within(zeroRow).getByRole("button", { name: modelsChinese.cannotSetDefaultInactive }) as HTMLButtonElement;
  const zeroTrigger = zeroStar.parentElement as HTMLElement;
  expect(zeroTrigger.getAttribute("tabindex")).toBe("0");
  fireEvent.pointerMove(zeroTrigger);
  await waitFor(() => {
    const tips = screen.getAllByRole("tooltip");
    expect(tips.some((tip) => tip.textContent?.includes(modelsChinese.cannotSetDefaultInactive))).toBe(true);
  });
  fireEvent.click(zeroTrigger);
  fireEvent.click(zeroStar);
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R1 M7: 4-field capability editor inside Edit Provider preserves existing toolCalling and streaming overrides verbatim in the single Save PUT", async () => {
  const provider = {
    id: "cap-preserve",
    name: "Cap Preserve",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-c********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      {
        modelID: "gpt-4o",
        contextWindow: 128000,
        toolCalling: false,
        streaming: false,
        schemaMode: "prompt",
      },
    ],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
    return ok({ ...provider, ...opts.body });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='cap-preserve']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Cap Preserve/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Cap Preserve" });

  fireEvent.click(within(editDialog).getByRole("button", { name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gpt-4o" }) }));
  const capDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(capDialog).getAllByRole("switch")).toHaveLength(2);
  expect(within(capDialog).getByRole("switch", { name: modelsChinese.reasoningCapability })).toBeTruthy();
  expect(within(capDialog).getByRole("switch", { name: modelsChinese.fastCapability })).toBeTruthy();
  fireEvent.change(within(capDialog).getByLabelText(modelsChinese.contextWindow), { target: { value: "262144" } });
  fireEvent.click(within(capDialog).getByRole("button", { name: modelsChinese.applyToDraft }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const bodyModels = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    expect(bodyModels).toHaveLength(1);
    expect(bodyModels[0]).toMatchObject({
      modelID: "gpt-4o",
      contextWindow: 262144,
      toolCalling: false,
      streaming: false,
      schemaMode: "prompt",
    });
  });

  query.clear();
});

it("R2 AC2h2: Edit Provider preserves exact DOM row order within a single vendor group across checkbox toggles with 0 PUTs", async () => {
  const provider = {
    id: "openrouter-order",
    name: "OpenRouter Order",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-o********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      { modelID: "openai/gpt-4o" },
      { modelID: "openai/gpt-5" },
      { modelID: "openai/gpt-5.2" },
      { modelID: "anthropic/claude-opus-4.5" },
      { modelID: "anthropic/claude-sonnet-4.5" },
    ],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='openrouter-order']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /OpenRouter Order/ }));
  const editDialog = await screen.findByRole("dialog", { name: "OpenRouter Order" });

  const openAIHeading = within(editDialog).getByText("OpenAI");
  const openAIGroup = openAIHeading.parentElement as HTMLElement;
  const getOpenAIOrder = () =>
    within(openAIGroup).getAllByRole("checkbox").map((cb) => cb.getAttribute("aria-label") ?? "");
  const getAllOrder = () =>
    within(editDialog).getAllByRole("checkbox").map((cb) => cb.getAttribute("aria-label") ?? "");

  const initialOpenAIOrder = getOpenAIOrder();
  const initialAllOrder = getAllOrder();
  expect(initialOpenAIOrder).toHaveLength(3);
  expect(initialAllOrder).toHaveLength(5);

  const firstCheckbox = () => within(openAIGroup).getByRole("checkbox", { name: initialOpenAIOrder[0] });
  const secondCheckbox = () => within(openAIGroup).getByRole("checkbox", { name: initialOpenAIOrder[1] });

  fireEvent.click(firstCheckbox());
  expect(firstCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(getOpenAIOrder()).toEqual(initialOpenAIOrder);
  expect(getAllOrder()).toEqual(initialAllOrder);

  fireEvent.click(secondCheckbox());
  expect(secondCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(getOpenAIOrder()).toEqual(initialOpenAIOrder);
  expect(getAllOrder()).toEqual(initialAllOrder);

  fireEvent.click(firstCheckbox());
  expect(firstCheckbox().getAttribute("aria-checked")).toBe("true");
  expect(secondCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(getOpenAIOrder()).toEqual(initialOpenAIOrder);
  expect(getAllOrder()).toEqual(initialAllOrder);
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R2 AC3d: dirty Edit Provider dialog opens discard confirmation on close X button, keeps draft on Keep editing, closes with 0 PUTs on Discard, and closes directly when clean", async () => {
  const provider = {
    id: "close-guard-x",
    name: "Close Guard X",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-g********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "gpt-4o" }, { modelID: "gpt-5" }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='close-guard-x']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Close Guard X/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Close Guard X" });

  const gpt4oCheckbox = () =>
    within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gpt-4o" }) });
  fireEvent.click(gpt4oCheckbox());
  expect(gpt4oCheckbox().getAttribute("aria-checked")).toBe("false");

  fireEvent.click(within(editDialog).getByRole("button", { name: sharedChinese.dialogClose }));
  const xConfirm = await screen.findByRole("alertdialog");
  expect(within(xConfirm).getByText(modelsChinese.discardChangesTitle)).toBeTruthy();
  expect(screen.getByRole("dialog", { name: "Close Guard X" })).toBeTruthy();
  fireEvent.click(within(xConfirm).getByRole("button", { name: modelsChinese.keepEditing }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.getByRole("dialog", { name: "Close Guard X" })).toBeTruthy();
  expect(gpt4oCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: sharedChinese.dialogClose }));
  const discardConfirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(discardConfirm).getByRole("button", { name: modelsChinese.discardChanges }));
  await waitFor(() => {
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(row).getByRole("button", { name: /Close Guard X/ }));
  const cleanDialog = await screen.findByRole("dialog", { name: "Close Guard X" });
  expect(
    within(cleanDialog)
      .getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gpt-4o" }) })
      .getAttribute("aria-checked"),
  ).toBe("true");
  fireEvent.click(within(cleanDialog).getByRole("button", { name: sharedChinese.dialogClose }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R2 AC3c: dirty Edit Provider dialog opens discard confirmation on backdrop outside-pointer interaction, keeps draft on Keep editing, and closes with 0 PUTs on Discard", async () => {
  const provider = {
    id: "close-guard-backdrop",
    name: "Close Guard Backdrop",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-g********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "gpt-4o" }, { modelID: "gpt-5" }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='close-guard-backdrop']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Close Guard Backdrop/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Close Guard Backdrop" });

  const gpt4oCheckbox = () =>
    within(editDialog).getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gpt-4o" }) });
  fireEvent.click(gpt4oCheckbox());
  expect(gpt4oCheckbox().getAttribute("aria-checked")).toBe("false");

  const overlay = editDialog.previousElementSibling as HTMLElement;
  expect(overlay).not.toBeNull();
  expect(overlay.getAttribute("data-state")).toBe("open");

  await waitFor(() => {
    fireEvent.pointerDown(overlay, { button: 0, pointerType: "mouse" });
    fireEvent.click(overlay);
    expect(screen.getByRole("alertdialog")).toBeTruthy();
  });
  const backdropConfirm = screen.getByRole("alertdialog");
  expect(within(backdropConfirm).getByText(modelsChinese.discardChangesTitle)).toBeTruthy();
  expect(screen.getByRole("dialog", { name: "Close Guard Backdrop" })).toBeTruthy();
  fireEvent.click(within(backdropConfirm).getByRole("button", { name: modelsChinese.keepEditing }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.getByRole("dialog", { name: "Close Guard Backdrop" })).toBeTruthy();
  expect(gpt4oCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(put).not.toHaveBeenCalled();

  fireEvent.pointerDown(overlay, { button: 0, pointerType: "mouse" });
  fireEvent.click(overlay);
  const discardConfirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(discardConfirm).getByRole("button", { name: modelsChinese.discardChanges }));
  await waitFor(() => {
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R2 AC3e: Reset restores edited Connection tab fields (name, baseURL, replacement apiKey, clearKey) to baseline with Save disabled and 0 PUTs", async () => {
  const provider = {
    id: "conn-reset",
    name: "Conn Baseline",
    preset: "custom-completions",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:8123/v1",
    apiKey: "sk-b********5678",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "m1" }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") return ok({ items: [] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async () => ok(structuredClone(provider))) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='conn-reset']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Conn Baseline/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Conn Baseline" });

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));

  const nameInput = () => within(editDialog).getByLabelText(modelsChinese.name) as HTMLInputElement;
  const baseURLInput = () => within(editDialog).getByLabelText(modelsChinese.apiAddress) as HTMLInputElement;
  const apiKeyInput = () => within(editDialog).getByLabelText(modelsChinese.apiKey) as HTMLInputElement;
  const clearKeyCheckbox = () => within(editDialog).getByRole("checkbox", { name: modelsChinese.clearSavedKey });
  const saveBtn = () => within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;

  expect(nameInput().value).toBe("Conn Baseline");
  expect(baseURLInput().value).toBe("http://127.0.0.1:8123/v1");
  expect(apiKeyInput().value).toBe("");
  expect(clearKeyCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(saveBtn().disabled).toBe(true);
  expect(within(editDialog).queryByRole("button", { name: modelsChinese.resetDraft })).toBeNull();

  fireEvent.change(nameInput(), { target: { value: "Conn Edited" } });
  fireEvent.change(baseURLInput(), { target: { value: "http://127.0.0.1:9999/v1" } });
  fireEvent.change(apiKeyInput(), { target: { value: "sk-temp-replacement" } });
  expect(saveBtn().disabled).toBe(false);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.resetDraft }));
  expect(nameInput().value).toBe("Conn Baseline");
  expect(baseURLInput().value).toBe("http://127.0.0.1:8123/v1");
  expect(apiKeyInput().value).toBe("");
  expect(clearKeyCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(saveBtn().disabled).toBe(true);
  expect(within(editDialog).queryByRole("button", { name: modelsChinese.resetDraft })).toBeNull();
  expect(put).not.toHaveBeenCalled();

  fireEvent.change(nameInput(), { target: { value: "Conn Cleared" } });
  fireEvent.change(baseURLInput(), { target: { value: "http://127.0.0.1:7777/v1" } });
  fireEvent.click(clearKeyCheckbox());
  expect(clearKeyCheckbox().getAttribute("aria-checked")).toBe("true");
  expect(apiKeyInput().disabled).toBe(true);
  expect(saveBtn().disabled).toBe(false);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.resetDraft }));
  expect(nameInput().value).toBe("Conn Baseline");
  expect(baseURLInput().value).toBe("http://127.0.0.1:8123/v1");
  expect(apiKeyInput().value).toBe("");
  expect(apiKeyInput().disabled).toBe(false);
  expect(clearKeyCheckbox().getAttribute("aria-checked")).toBe("false");
  expect(saveBtn().disabled).toBe(true);
  expect(within(editDialog).queryByRole("button", { name: modelsChinese.resetDraft })).toBeNull();
  expect(put).not.toHaveBeenCalled();

  query.clear();
});

it("R7 AC-3: Edit Provider renders single-row editable header (icon + inline name + type/env badges), removes duplicate Connection Name field, and keeps unified draft flow", async () => {
  const provider = {
    id: "env-magpie",
    name: "magpie",
    preset: "magpie",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:3425/v1",
    apiKey: "",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "claude-sonnet-4.5" }],
    source: "env",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] });
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            id: "claude-sonnet-4.5",
            name: "Claude Sonnet 4.5",
            kind: "llm",
            info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5"),
            providers: [
              {
                providerID: "env-magpie",
                providerName: provider.name,
                disabled: false,
                weight: 1,
                info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5"),
              },
            ],
          },
        ],
      });
    }
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: Record<string, unknown> }) => {
    provider.name = String(opts.body.name ?? provider.name);
    return ok({ ...provider });
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='env-magpie']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /magpie/ }));
  const editDialog = await screen.findByRole("dialog", { name: "magpie" });

  const nameInput = within(editDialog).getByLabelText(modelsChinese.name) as HTMLInputElement;
  expect(nameInput.value).toBe("magpie");
  const headerRow = nameInput.parentElement!;
  expect(headerRow.className).toContain("flex");
  expect(headerRow.className).toContain("items-center");
  expect(headerRow.querySelector("svg[data-vendor-icon='magpie']")).not.toBeNull();
  expect(within(headerRow).getByText("magpie")).toBeTruthy();
  expect(within(headerRow).getByText(modelsChinese.environment)).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabConnection }));
  expect(within(editDialog).getAllByLabelText(modelsChinese.name)).toHaveLength(1);
  fireEvent.click(within(editDialog).getByRole("tab", { name: modelsChinese.tabModels }));

  const saveBtn = () => within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
  expect(saveBtn().disabled).toBe(true);

  fireEvent.change(nameInput, { target: { value: "   " } });
  expect(nameInput.getAttribute("aria-invalid")).toBe("true");
  expect(saveBtn().disabled).toBe(true);
  expect(within(editDialog).getByText(modelsChinese.nameRequired)).toBeTruthy();
  expect(put).not.toHaveBeenCalled();

  fireEvent.change(nameInput, { target: { value: "Local Gateway" } });
  fireEvent.blur(nameInput);
  expect(nameInput.getAttribute("aria-invalid")).toBe("false");
  expect(put).not.toHaveBeenCalled();
  expect(saveBtn().disabled).toBe(false);
  expect(screen.getByRole("dialog", { name: "Local Gateway" })).toBeTruthy();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.resetDraft }));
  expect(nameInput.value).toBe("magpie");
  expect(saveBtn().disabled).toBe(true);
  expect(put).not.toHaveBeenCalled();

  nameInput.focus();
  expect(document.activeElement).toBe(nameInput);
  fireEvent.change(nameInput, { target: { value: "My Renamed magpie" } });
  expect(document.activeElement).toBe(nameInput);
  fireEvent.keyDown(nameInput, { key: "Escape" });
  const escapeDiscardConfirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(escapeDiscardConfirm).getByRole("button", { name: modelsChinese.keepEditing }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.getByRole("dialog", { name: "My Renamed magpie" })).toBeTruthy();
  expect(nameInput.value).toBe("My Renamed magpie");
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.cancel }));
  const discardConfirm = await screen.findByRole("alertdialog");
  fireEvent.click(within(discardConfirm).getByRole("button", { name: modelsChinese.keepEditing }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(screen.getByRole("dialog", { name: "My Renamed magpie" })).toBeTruthy();
  expect(nameInput.value).toBe("My Renamed magpie");
  expect(put).not.toHaveBeenCalled();

  fireEvent.click(saveBtn());
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith(
      "/api/v1/modelproviders/{id}",
      expect.objectContaining({
        params: { path: { id: "env-magpie" } },
        body: expect.objectContaining({ name: "My Renamed magpie" }),
      }),
    );
  });

  query.clear();
});

it("R7 PR6 AC-2: refreshing a saved provider backfills fast and reasoningLevels onto existing saved models without overwriting explicit overrides", async () => {
  let provider = {
    id: "magpie-refresh",
    name: "magpie",
    preset: "magpie",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:3425/v1",
    apiKey: "",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [
      { modelID: "magpie-auto", contextWindow: 128000 },
      { modelID: "magpie-custom", contextWindow: 65536, fast: false, reasoningLevels: ["low", "high"] },
    ] as Record<string, unknown>[],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("magpie-auto", "Magpie Auto", { contextWindow: 128000 }),
            providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 1, info: makeModelInfo("magpie-auto", "Magpie Auto", { contextWindow: 128000 }) }],
          },
          {
            info: makeModelInfo("magpie-custom", "Magpie Custom", { contextWindow: 65536, fast: false, reasoningLevels: ["low", "high"] }),
            providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 1, info: makeModelInfo("magpie-custom", "Magpie Custom", { contextWindow: 65536, fast: false, reasoningLevels: ["low", "high"] }) }],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "magpie",
        detectedBaseURL: "http://127.0.0.1:3425/v1",
        items: [
          {
            upstreamModelID: "magpie-auto",
            status: "existing",
            known: false,
            model: {
              modelID: "magpie-auto",
              contextWindow: 128000,
              fast: true,
              reasoningLevels: ["off", "low", "medium", "high", "xhigh"],
            },
            info: makeModelInfo("magpie-auto", "Magpie Auto", {
              contextWindow: 128000,
              thinking: true,
              fast: true,
              reasoningLevels: ["off", "low", "medium", "high", "xhigh"],
            }),
          },
          {
            upstreamModelID: "magpie-custom",
            status: "existing",
            known: false,
            model: {
              modelID: "magpie-custom",
              contextWindow: 65536,
              fast: true,
              reasoningLevels: ["off", "low", "medium", "high", "xhigh"],
            },
            info: makeModelInfo("magpie-custom", "Magpie Custom", {
              contextWindow: 65536,
              thinking: true,
              fast: false,
              reasoningLevels: ["low", "high"],
            }),
          },
        ],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: { models?: Record<string, unknown>[] } }) => {
    provider = { ...provider, models: opts.body.models ?? provider.models };
    return ok(structuredClone(provider));
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='magpie-refresh']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /magpie/ }));
  const editDialog = await screen.findByRole("dialog", { name: "magpie" });

  const saveBtn = () => within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
  expect(saveBtn().disabled).toBe(true);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(saveBtn().disabled).toBe(false));

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.resetDraft }));
  expect(saveBtn().disabled).toBe(true);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(saveBtn().disabled).toBe(false));
  fireEvent.click(saveBtn());

  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const bodyModels = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    const autoModel = bodyModels.find((m) => m.modelID === "magpie-auto");
    const customModel = bodyModels.find((m) => m.modelID === "magpie-custom");
    expect(autoModel).toMatchObject({
      modelID: "magpie-auto",
      contextWindow: 128000,
      fast: true,
      reasoningLevels: ["off", "low", "medium", "high", "xhigh"],
    });
    expect(customModel).toMatchObject({
      modelID: "magpie-custom",
      contextWindow: 65536,
      fast: false,
      reasoningLevels: ["low", "high"],
    });
  });

  query.clear();
});

it("R7 PR6 AC-2b: Refresh backfilling only reasoningLevels marks draft dirty and persists on Save", async () => {
  let provider: Record<string, unknown> = {
    id: "levels-only-refresh",
    name: "Levels Relay",
    preset: "custom-completions",
    protocol: "openai-completions",
    baseURL: "https://relay.example.com/v1",
    apiKey: "sk-l********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [],
    models: [{ modelID: "relay-model", contextWindow: 128000, fast: true }],
    source: "",
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/modelproviders") return ok({ items: [structuredClone(provider)] });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("relay-model", "Relay Model", { contextWindow: 128000, fast: true }),
            providers: [{ providerID: provider.id, providerName: provider.name, disabled: false, weight: 1, info: makeModelInfo("relay-model", "Relay Model", { contextWindow: 128000, fast: true }) }],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  vi.spyOn(client, "POST").mockImplementation((async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "custom-completions",
        detectedBaseURL: "https://relay.example.com/v1",
        items: [
          {
            upstreamModelID: "relay-model",
            status: "existing",
            known: false,
            model: {
              modelID: "relay-model",
              contextWindow: 128000,
              fast: true,
              reasoningLevels: ["low", "medium", "high", "xhigh"],
            },
            info: makeModelInfo("relay-model", "Relay Model", {
              contextWindow: 128000,
              thinking: true,
              fast: true,
              reasoningLevels: ["low", "medium", "high", "xhigh"],
            }),
          },
        ],
        removed: [],
      });
    }
    return ok({});
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { body: { models?: Record<string, unknown>[] } }) => {
    provider = { ...provider, models: opts.body.models ?? provider.models };
    return ok(structuredClone(provider));
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const row = await waitFor(() => {
    const el = container.querySelector<HTMLElement>("[data-provider-id='levels-only-refresh']");
    expect(el).not.toBeNull();
    return el!;
  });
  fireEvent.click(within(row).getByRole("button", { name: /Levels Relay/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Levels Relay" });

  const saveBtn = () => within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
  expect(saveBtn().disabled).toBe(true);

  fireEvent.click(within(editDialog).getByRole("button", { name: modelsChinese.refreshModels }));
  await waitFor(() => expect(saveBtn().disabled).toBe(false));
  fireEvent.click(saveBtn());

  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const bodyModels = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    expect(bodyModels).toEqual([
      expect.objectContaining({
        modelID: "relay-model",
        contextWindow: 128000,
        fast: true,
        reasoningLevels: ["low", "medium", "high", "xhigh"],
      }),
    ]);
  });

  query.clear();
});

it("R7 PR6 AC-3: Model Capability Editor toggles Fast on/off, supports Reset to auto, persists true/false/null, and hides Fast on Gemini", async () => {
  const catalog = [
    makeModelInfo("gpt-6-sol", "GPT-6 Sol", {
      contextWindow: 200000,
      thinking: true,
      fast: true,
      reasoningLevels: ["off", "low", "medium", "high", "xhigh", "max"],
    }),
    makeModelInfo("gemini-3.5-flash", "Gemini 3.5 Flash", {
      contextWindow: 1000000,
      thinking: true,
      fast: false,
      reasoningLevels: ["minimal", "low", "medium", "high"],
    }),
  ];
  const providers: Record<string, unknown>[] = [
    {
      id: "relay-fast",
      name: "Relay Fast",
      preset: "custom-completions",
      protocol: "openai-completions",
      baseURL: "https://relay.example.com/v1",
      apiKey: "sk-r********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "gpt-6-sol" }, { modelID: "custom-uncataloged" }],
      source: "",
    },
    {
      id: "gem-prov",
      name: "Gemini Main",
      preset: "gemini",
      protocol: "google-gemini",
      baseURL: "https://generativelanguage.googleapis.com/v1beta",
      apiKey: "AIza********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "gemini-3.5-flash" }],
      source: "",
    },
    {
      id: "sys-prov",
      name: "System One",
      preset: "custom-systemone",
      protocol: "systemone",
      baseURL: "https://systemone.example.com/v1",
      apiKey: "sk-s********1234",
      compat: {},
      disabled: false,
      weight: 1,
      headers: [],
      models: [{ modelID: "jev-decision", kind: "decision" }],
      source: "",
    },
  ];

  const getModelFast = (providerID: string, modelID: string): boolean => {
    const p = providers.find((item) => item.id === providerID) as { models: { modelID: string; fast?: boolean | null }[] };
    const m = p.models.find((item) => item.modelID === modelID);
    if (m?.fast != null) return m.fast;
    const found = catalog.find((c) => c.id === modelID) as { fast?: boolean } | undefined;
    return found?.fast ?? false;
  };

  vi.spyOn(client, "GET").mockImplementation((async (path: string) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets });
    if (path === "/api/v1/model-catalog") return ok({ items: catalog });
    if (path === "/api/v1/modelproviders") return ok({ items: structuredClone(providers) });
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("gpt-6-sol", "GPT-6 Sol", { thinking: true, fast: getModelFast("relay-fast", "gpt-6-sol") }),
            providers: [
              {
                providerID: "relay-fast",
                providerName: "Relay Fast",
                disabled: false,
                weight: 1,
                info: makeModelInfo("gpt-6-sol", "GPT-6 Sol", { thinking: true, fast: getModelFast("relay-fast", "gpt-6-sol") }),
              },
            ],
          },
          {
            info: makeModelInfo("custom-uncataloged", "custom-uncataloged", { fast: getModelFast("relay-fast", "custom-uncataloged") }),
            providers: [
              {
                providerID: "relay-fast",
                providerName: "Relay Fast",
                disabled: false,
                weight: 1,
                info: makeModelInfo("custom-uncataloged", "custom-uncataloged", { fast: getModelFast("relay-fast", "custom-uncataloged") }),
              },
            ],
          },
          {
            info: makeModelInfo("gemini-3.5-flash", "Gemini 3.5 Flash", { thinking: true, fast: false }),
            providers: [
              {
                providerID: "gem-prov",
                providerName: "Gemini Main",
                disabled: false,
                weight: 1,
                info: makeModelInfo("gemini-3.5-flash", "Gemini 3.5 Flash", { thinking: true, fast: false }),
              },
            ],
          },
        ],
      });
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" });
    return ok({ items: [] });
  }) as never);

  const put = vi.spyOn(client, "PUT").mockImplementation((async (_path: string, opts: { params: { path: { id: string } }; body: { models?: Record<string, unknown>[] } }) => {
    const idx = providers.findIndex((p) => p.id === opts.params.path.id);
    if (idx >= 0 && opts.body.models) {
      providers[idx] = { ...providers[idx], models: structuredClone(opts.body.models) };
    }
    return ok(structuredClone(providers[idx]));
  }) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <TooltipProvider>
      <QueryClientProvider client={query}>
        <ModelsPage />
      </QueryClientProvider>
    </TooltipProvider>,
  );

  const solConfigBtn = await screen.findByRole("button", {
    name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gpt-6-sol" }),
  });
  fireEvent.click(solConfigBtn);
  const solDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  const fastSwitch1 = within(solDialog).getByRole("switch", { name: modelsChinese.fastCapability });
  expect(fastSwitch1.getAttribute("aria-checked")).toBe("true");
  expect(within(solDialog).queryByRole("button", { name: modelsChinese.resetAuto })).toBeNull();

  fireEvent.click(fastSwitch1);
  expect(fastSwitch1.getAttribute("aria-checked")).toBe("false");
  expect(within(solDialog).getByRole("button", { name: modelsChinese.resetAuto })).toBeTruthy();

  fireEvent.click(within(solDialog).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const models = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    expect(models.find((m) => m.modelID === "gpt-6-sol")).toMatchObject({ modelID: "gpt-6-sol", fast: false });
  });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  put.mockClear();
  fireEvent.click(
    await screen.findByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gpt-6-sol" }),
    }),
  );
  const solDialog2 = await screen.findByRole("dialog", { name: /配置模型能力/ });
  const fastSwitch2 = within(solDialog2).getByRole("switch", { name: modelsChinese.fastCapability });
  expect(fastSwitch2.getAttribute("aria-checked")).toBe("false");
  fireEvent.click(within(solDialog2).getByRole("button", { name: modelsChinese.resetAuto }));
  expect(fastSwitch2.getAttribute("aria-checked")).toBe("true");
  expect(within(solDialog2).queryByRole("button", { name: modelsChinese.resetAuto })).toBeNull();

  fireEvent.click(within(solDialog2).getByRole("button", { name: modelsChinese.save }));
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const models = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    expect(models.find((m) => m.modelID === "gpt-6-sol")).toMatchObject({ modelID: "gpt-6-sol", fast: null });
  });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  put.mockClear();
  const relayRow = container.querySelector<HTMLElement>("[data-provider-id='relay-fast']")!;
  fireEvent.click(within(relayRow).getByRole("button", { name: /Relay Fast/ }));
  const editDialog = await screen.findByRole("dialog", { name: "Relay Fast" });
  fireEvent.click(
    within(editDialog).getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "custom-uncataloged" }),
    }),
  );
  const customCapDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  const customFastSwitch = within(customCapDialog).getByRole("switch", { name: modelsChinese.fastCapability });
  expect(customFastSwitch.getAttribute("aria-checked")).toBe("false");
  fireEvent.click(customFastSwitch);
  expect(customFastSwitch.getAttribute("aria-checked")).toBe("true");
  fireEvent.click(within(customCapDialog).getByRole("button", { name: modelsChinese.applyToDraft }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  const saveEditBtn = within(editDialog).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
  expect(saveEditBtn.disabled).toBe(false);
  fireEvent.click(saveEditBtn);
  await waitFor(() => {
    expect(put).toHaveBeenCalledTimes(1);
    const models = (put.mock.calls[0][1] as { body: { models: Record<string, unknown>[] } }).body.models;
    expect(models.find((m) => m.modelID === "custom-uncataloged")).toMatchObject({ modelID: "custom-uncataloged", fast: true });
  });
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Relay Fast" })).toBeNull());

  fireEvent.click(
    await screen.findByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gemini-3.5-flash" }),
    }),
  );
  const geminiDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(geminiDialog).queryByRole("switch", { name: modelsChinese.fastCapability })).toBeNull();
  expect(within(geminiDialog).getAllByRole("switch")).toHaveLength(1);
  fireEvent.click(within(geminiDialog).getByRole("button", { name: modelsChinese.cancel }));
  await waitFor(() => expect(screen.queryByRole("dialog", { name: /配置模型能力/ })).toBeNull());

  const sysRow = container.querySelector<HTMLElement>("[data-provider-id='sys-prov']")!;
  fireEvent.click(within(sysRow).getByRole("button", { name: /System One/ }));
  const sysEditDialog = await screen.findByRole("dialog", { name: "System One" });
  fireEvent.click(
    within(sysEditDialog).getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "jev-decision" }),
    }),
  );
  const sysCapDialog = await screen.findByRole("dialog", { name: /配置模型能力/ });
  expect(within(sysCapDialog).queryByRole("switch", { name: modelsChinese.fastCapability })).toBeNull();
  expect(within(sysCapDialog).getAllByRole("switch")).toHaveLength(1);

  query.clear();
});
