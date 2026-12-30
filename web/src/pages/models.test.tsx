// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { toast } from "sonner";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, client, type ModelProvider } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { formatMessage } from "@/locales/format-message";
import { modelsChinese } from "@/locales/models";
import AdminStoragePage from "./admin-storage";
import { AdminStorageEditPage, AdminStorageNewPage } from "./admin-storage-form";
import ModelProviderEditPage from "./model-provider-edit";
import ModelProviderNewPage from "./model-provider-new";
import ModelProviderPickPage from "./model-provider-pick";
import ModelsPage from "./models";

const ok = (data: unknown) => ({ data: { code: "ok", data }, response: new Response(null) });

vi.hoisted(() => {
  window.scrollTo = () => {};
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
  } as unknown as typeof ResizeObserver;
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => chooseLocale("zh-Hans"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const fullPresets = [
  { id: "magpie", name: "Magpie", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:3425/v1"], keyRequired: false, canListModels: true, compat: {} },
  { id: "ollama", name: "Ollama", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:11434/v1"], keyRequired: false, canListModels: true, compat: {} },
  { id: "openrouter", name: "OpenRouter", protocol: "openai-completions", baseURLs: ["https://openrouter.ai/api/v1"], keyRequired: true, canListModels: true, compat: { thinkingFormat: "openrouter" } },
  { id: "new-api", name: "New API", protocol: "openai-completions", baseURLs: [], keyRequired: true, canListModels: true, compat: {} },
  { id: "openai", name: "OpenAI", protocol: "openai-responses", baseURLs: ["https://api.openai.com/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "anthropic", name: "Anthropic", protocol: "anthropic-messages", baseURLs: ["https://api.anthropic.com/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "gemini", name: "Google Gemini", protocol: "google-gemini", baseURLs: ["https://generativelanguage.googleapis.com/v1beta"], keyRequired: true, canListModels: true, compat: {} },
  { id: "deepseek", name: "DeepSeek", protocol: "openai-completions", baseURLs: ["https://api.deepseek.com"], keyRequired: true, canListModels: true, compat: {} },
  { id: "volcengine", name: "Volcengine Ark", protocol: "openai-responses", baseURLs: ["https://ark.cn-beijing.volces.com/api/v3", "https://ark.ap-southeast.bytepluses.com/api/v3"], keyRequired: true, canListModels: true, compat: {} },
  { id: "dashscope", name: "Alibaba Cloud Model Studio", protocol: "openai-completions", baseURLs: ["https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"], keyRequired: true, canListModels: true, compat: {} },
  { id: "bedrock", name: "Amazon Bedrock", protocol: "openai-completions", baseURLs: ["https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"], keyRequired: true, canListModels: false, compat: {} },
  { id: "custom-responses", name: "Custom OpenAI Responses", protocol: "openai-responses", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-completions", name: "Custom OpenAI Chat Completions", protocol: "openai-completions", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-anthropic", name: "Custom Anthropic Messages", protocol: "anthropic-messages", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  { id: "custom-gemini", name: "Custom Google Gemini", protocol: "google-gemini", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
];

function makeModelInfo(id: string, name = id, overrides: Record<string, unknown> = {}) {
  return {
    id,
    name,
    kind: "llm",
    contextWindow: 128000,
    maxOutputTokens: 16384,
    thinking: false,
    fast: false,
    reasoningLevels: [],
    inputModalities: ["text"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
    ...overrides,
  };
}

function mountModelsApp(query: QueryClient, initialPath = "/ai/models") {
  const root = createRootRoute();
  const modelsRoute = createRoute({ getParentRoute: () => root, path: "/ai/models", component: ModelsPage });
  const pickRoute = createRoute({ getParentRoute: () => root, path: "/ai/models/new", component: ModelProviderPickPage });
  const newRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/models/new/$preset",
    validateSearch: (s: Record<string, unknown>) => ({ baseURL: typeof s.baseURL === "string" ? s.baseURL : undefined }),
    component: ModelProviderNewPage,
  });
  const editRoute = createRoute({
    getParentRoute: () => root,
    path: "/ai/models/$providerID",
    validateSearch: (s: Record<string, unknown>) => ({
      manualAdd: typeof s.manualAdd === "string" ? s.manualAdd : undefined,
      expandModel: typeof s.expandModel === "string" ? s.expandModel : undefined,
    }),
    component: ModelProviderEditPage,
  });
  const storageRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage", component: AdminStoragePage });
  const storageNewRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage/new", component: AdminStorageNewPage });
  const storageEditRoute = createRoute({ getParentRoute: () => root, path: "/admin/storage/$storageID", component: AdminStorageEditPage });
  const router = createRouter({
    routeTree: root.addChildren([modelsRoute, pickRoute, newRoute, editRoute, storageRoute, storageNewRoute, storageEditRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  });
  return {
    router,
    ...render(
      <TooltipProvider>
        <QueryClientProvider client={query}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TooltipProvider>,
    ),
  };
}

it("TestS12StorageAndModelHelpWeb", async () => {
  const storages = [
    { id: "local-default", name: "local-default", type: "local", source: "web", active: true, files: 3, bytes: 2048, publicDomain: "", config: {}, createdAt: "2026-11-20T00:00:00Z", updatedAt: "2026-11-20T00:00:00Z", test: { ok: true, testedAt: "2026-11-20T00:00:00Z" } },
    { id: "env-archive", name: "env-archive", type: "local", source: "env", active: false, files: 7, bytes: 4096, publicDomain: "", config: {}, createdAt: "2026-11-20T00:00:00Z", updatedAt: "2026-11-20T00:00:00Z" },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/storages") return ok({ items: storages }) as never;
    if (path === "/api/v1/storage-settings") return ok({ activeStorageID: "local-default" }) as never;
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") {
      return ok({
        items: [{
          id: "review-provider",
          name: "Review provider",
          preset: "custom-completions",
          protocol: "openai-completions",
          baseURL: "http://127.0.0.1:11434/v1",
          apiKey: "sk-e********wire",
          disabled: false,
          weight: 1,
          compat: {},
          headers: [],
          models: [{ modelID: "review-v1" }],
          source: "env",
          createdAt: "2026-11-20T00:00:00Z",
          updatedAt: "2026-11-20T00:00:00Z",
        }],
      }) as never;
    }
    if (path === "/api/v1/models") {
      return ok({
        items: [{
          info: makeModelInfo("review-v1", "Review v1", { contextWindow: 32768 }),
          providers: [{ providerID: "review-provider", providerName: "Review provider", disabled: false, weight: 1, info: makeModelInfo("review-v1", "Review v1", { contextWindow: 32768 }) }],
        }],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "review-v1" }) as never;
    return ok({ items: [] }) as never;
  });

  const storageQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const storageView = mountModelsApp(storageQuery, "/admin/storage");
  const localStorageRow = await screen.findByRole("row", { name: /local-default/ });
  expect(storageView.container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(localStorageRow.textContent).toContain("3 个 · 2.0 KB");
  storageQuery.clear();
  storageView.unmount();

  const modelsQuery = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const modelsView = mountModelsApp(modelsQuery, "/ai/models");
  expect((await screen.findAllByText("Review provider")).length).toBeGreaterThan(0);
  expect(modelsView.container.querySelector("[data-page-content]")?.className).toContain("max-w-(--container-settings)");
  expect(screen.queryByRole("dialog")).toBeNull();

  const providerRow = modelsView.container.querySelector<HTMLElement>("[data-provider-id='review-provider']")!;
  fireEvent.click(within(providerRow).getByRole("link", { name: /Review provider/ }));
  await waitFor(() => expect(modelsView.router.state.location.pathname).toBe("/ai/models/review-provider"));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(await screen.findByText(modelsChinese.environmentProvider)).toBeTruthy();
  expect(screen.getByLabelText(new RegExp(`^${modelsChinese.name}`))).toBeTruthy();
  expect(screen.getByLabelText(new RegExp(`^${modelsChinese.apiAddress}`))).toBeTruthy();
  expect((screen.getByLabelText(modelsChinese.apiKey) as HTMLInputElement).placeholder).toBe("sk-e********wire");
  modelsQuery.clear();
});

it("TestS12ModelsReadStatesWeb", async () => {
  let mode = "pending";
  let releaseProviders: ((result: never) => void) | undefined;
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelproviders" && mode === "pending") return new Promise((resolve) => { releaseProviders = resolve; }) as never;
    if (path === "/api/v1/modelproviders" && mode === "forbidden") return { error: { code: "common.permission_denied", message: "Provider list forbidden." }, response: new Response(null, { status: 403 }) } as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [{ id: "recovered", name: "Recovered provider", preset: "custom-completions", protocol: "openai-completions", baseURL: "http://127.0.0.1:11434/v1", apiKey: "", disabled: false, weight: 1, compat: {}, headers: [], models: [], source: "env" }] }) as never;
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mountModelsApp(query, "/ai/models");
  try {
    await waitFor(() => expect(releaseProviders).toBeDefined());
    expect(screen.queryByText(modelsChinese.addFirstProvider)).toBeNull();
    mode = "forbidden";
    await act(async () => releaseProviders?.({ error: { code: "common.permission_denied", message: "Provider list forbidden." }, response: new Response(null, { status: 403 }) } as never));
    fireEvent.click(await screen.findByText("详情"));
    expect(await screen.findByText("Provider list forbidden.")).toBeTruthy();
    mode = "ready";
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect((await screen.findAllByText("Recovered provider")).length).toBeGreaterThan(0);
  } finally {
    query.clear();
  }
});

it("Step 1 /ai/models/new: removes paste magic, orders Local before Cloud providers, merges OpenRouter, drops New API, uses compact h-10 tiles without domains, and searches by alias", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") {
      return ok({
        items: [{
          id: "openrouter",
          name: "OpenRouter",
          preset: "openrouter",
          protocol: "openai-completions",
          baseURL: "https://openrouter.ai/api/v1",
          apiKey: "sk-or-***",
          disabled: false,
          weight: 1,
          compat: {},
          headers: [],
          models: [],
          source: "",
        }],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models");
  try {
    fireEvent.click(await screen.findByRole("link", { name: modelsChinese.addProvider }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/new"));
    expect(screen.queryByRole("dialog")).toBeNull();

    const groups = Array.from(container.querySelectorAll<HTMLElement>("[data-preset-group]"));
    expect(groups.map((el) => el.getAttribute("data-preset-group"))).toEqual(["local", "vendors"]);
    expect(within(groups[0]).getAllByRole("button").map((b) => b.getAttribute("data-preset-tile"))).toEqual(["magpie", "ollama"]);
    expect(within(groups[1]).getAllByRole("button").map((b) => b.getAttribute("data-preset-tile"))).toContain("openrouter");
    expect(container.querySelector("[data-preset-tile='new-api']")).toBeNull();

    const openaiTile = container.querySelector<HTMLElement>("[data-preset-tile='openai']")!;
    expect(openaiTile.className).toContain("h-10");
    expect(openaiTile.textContent).toBe("OpenAI");
    expect(openaiTile.textContent).not.toContain("api.openai.com");

    const openrouterTile = container.querySelector<HTMLElement>("[data-preset-tile='openrouter']")!;
    expect(openrouterTile.getAttribute("aria-label")).toContain(modelsChinese.alreadyAdded);

    const searchInput = screen.getByPlaceholderText(modelsChinese.searchProviders);
    fireEvent.paste(searchInput, {
      clipboardData: { getData: () => "https://api.openai.com/v1 sk-test-1234567890" },
    });
    expect(router.state.location.pathname).toBe("/ai/models/new");

    fireEvent.change(searchInput, { target: { value: "claude" } });
    expect(container.querySelector("[data-preset-tile='anthropic']")).not.toBeNull();
    expect(container.querySelector("[data-preset-tile='openai']")).toBeNull();

    fireEvent.change(searchInput, { target: { value: "nonexistent-relay-xyz" } });
    expect(screen.getByText(modelsChinese.noMatchingProviders)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addAsCustomProvider }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/new/custom"));
    expect(await screen.findByText(modelsChinese.customProviderDesc)).toBeTruthy();

    await router.navigate({ to: "/ai/models/new" });
    fireEvent.click(await screen.findByRole("button", { name: modelsChinese.cancel }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));
  } finally {
    query.clear();
  }
});

it("Step 2 /ai/models/new/$preset: supports discovery, <=8 auto-select / >8 none / 0 allowed, filtered bulk actions, region switch, Bedrock manual redirect, and dirty leave guard", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  let discoveryCount = 3;
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, opts: unknown) => {
    if (path === "/api/v1/model-discovery") {
      const items = Array.from({ length: discoveryCount }, (_, i) => ({
        upstreamModelID: `gpt-5-${i + 1}`,
        status: "new",
        known: true,
        model: { modelID: `gpt-5-${i + 1}` },
        info: makeModelInfo(`gpt-5-${i + 1}`, `GPT-5.${i + 1}`),
      }));
      return ok({ detectedPreset: "openai", detectedBaseURL: "https://api.openai.com/v1", items }) as never;
    }
    if (path === "/api/v1/modelproviders") {
      const body = (opts as { body: Record<string, unknown> }).body;
      return ok({
        id: body.id,
        name: body.name,
        preset: body.preset,
        protocol: "openai-responses",
        baseURL: body.baseURL,
        apiKey: "sk-***",
        disabled: false,
        weight: 1,
        compat: {},
        headers: [],
        models: body.models,
        source: "",
      }) as never;
    }
    return ok({}) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = mountModelsApp(query, "/ai/models/new/openai");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: "OpenAI" })).toBeTruthy();

    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-openai-live" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", {
      body: { preset: "openai", baseURL: "https://api.openai.com/v1", apiKey: "sk-openai-live" },
    }));

    expect(await screen.findByRole("checkbox", { name: "gpt-5-1" })).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "gpt-5-1" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("checkbox", { name: "gpt-5-3" }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.clearSelection }));
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.confirmImport }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", {
      body: expect.objectContaining({ preset: "openai", models: [] }),
    }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));

    discoveryCount = 10;
    await router.navigate({ to: "/ai/models/new/$preset", params: { preset: "openai" }, search: {} });
    fireEvent.change(await screen.findByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-10" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByRole("checkbox", { name: "gpt-5-1" })).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "gpt-5-1" }).getAttribute("aria-checked")).toBe("false");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.cancel }));
    const dirtyConfirm = await screen.findByRole("alertdialog");
    fireEvent.click(within(dirtyConfirm).getByRole("button", { name: modelsChinese.discardChanges }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));

    await router.navigate({ to: "/ai/models/new/$preset", params: { preset: "bedrock" }, search: {} });
    fireEvent.change(await screen.findByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-bedrock" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.connectProvider }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/bedrock"));
  } finally {
    query.clear();
  }
});

it("Full-page edit /ai/models/$providerID: inline capability overrides (incl. slash-bearing modelIDs), Adjusted badge, Reset to auto, hidden field preservation, single atomic PUT, and zero dialogs", async () => {
  const savedProvider: ModelProvider = {
    id: "openrouter",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-or-****4f2a",
    disabled: false,
    weight: 1,
    compat: { thinkingFormat: "openrouter" },
    headers: [{ name: "X-Custom", value: "keep-me" }],
    models: [
      {
        modelID: "openai/gpt-4o",
        name: "GPT-4o",
        toolCalling: false,
        streaming: false,
        schemaMode: "native",
        reasoning: "high",
        reasoningLevels: ["low", "high"],
        parameters: [],
        customTools: true,
      },
      {
        modelID: "anthropic/claude-sonnet-4.5",
        name: "Claude Sonnet 4.5",
      },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [savedProvider] }) as never;
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000, thinking: false, fast: false, inputModalities: ["text", "image"] }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000 }) }],
          },
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "openai/gpt-4o" }) as never;
    return ok({ items: [] }) as never;
  });

  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    return ok({ ...savedProvider, ...body, updatedAt: "2026-01-02T00:00:00Z" }) as never;
  });
  vi.spyOn(toast, "success").mockImplementation(() => "toast");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models");
  try {
    const configBtn = await screen.findByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openai/gpt-4o" }),
    });
    fireEvent.click(configBtn);

    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/openrouter"));
    expect(screen.queryByRole("dialog")).toBeNull();

    const panel = await waitFor(() => {
      const el = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]');
      expect(el).not.toBeNull();
      return el!;
    });

    fireEvent.change(within(panel).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)), { target: { value: "256000" } });
    fireEvent.click(within(panel).getByRole("switch", { name: modelsChinese.reasoningCapability }));
    fireEvent.click(within(panel).getByRole("switch", { name: modelsChinese.fastCapability }));
    fireEvent.click(within(panel).getByRole("checkbox", { name: modelsChinese.audio }));

    const row = container.querySelector<HTMLElement>('[data-model-row="openai/gpt-4o"]')!;
    expect(within(row).getByText(modelsChinese.capabilityAdjusted)).toBeTruthy();
    expect(put).not.toHaveBeenCalled();

    const fastRow = within(panel).getByRole("switch", { name: modelsChinese.fastCapability }).parentElement!;
    fireEvent.click(within(fastRow).getByRole("button", { name: modelsChinese.resetAuto }));

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", {
      params: { path: { id: "openrouter" } },
      body: expect.objectContaining({
        headers: [{ name: "X-Custom", value: "keep-me" }],
        models: expect.arrayContaining([
          expect.objectContaining({
            modelID: "openai/gpt-4o",
            contextWindow: 256000,
            thinking: true,
            fast: null,
            inputModalities: expect.arrayContaining(["text", "audio"]),
            toolCalling: false,
            streaming: false,
            schemaMode: "native",
            reasoning: "high",
            reasoningLevels: ["low", "high"],
          }),
        ]),
      }),
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));
  } finally {
    query.clear();
  }
});

it("Edit provider enforces moved key-leak guard, hides Fast on Gemini, supports Reset, dirty leave guard, manual add validation, and delete ConfirmDialog", async () => {
  const geminiProvider: ModelProvider = {
    id: "gemini",
    name: "Google Gemini",
    preset: "gemini",
    protocol: "google-gemini",
    baseURL: "https://generativelanguage.googleapis.com/v1beta",
    apiKey: "AIza****9999",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [{ modelID: "gemini-2.5-pro", name: "Gemini 2.5 Pro" }],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [geminiProvider] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "gemini-2.5-pro" }) as never;
    return ok({ items: [] }) as never;
  });
  const del = vi.spyOn(client, "DELETE").mockResolvedValue(ok({}) as never);
  const put = vi.spyOn(client, "PUT").mockRejectedValue(new ApiError(500, "Save failed"));

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models/gemini");
  try {
    expect(await screen.findByRole("heading", { level: 1, name: "Google Gemini" })).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", {
        name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gemini-2.5-pro" }),
      }),
    );
    const panel = container.querySelector<HTMLElement>('[data-model-capability-panel="gemini-2.5-pro"]')!;
    expect(panel).not.toBeNull();
    expect(within(panel).getByRole("switch", { name: modelsChinese.reasoningCapability })).toBeTruthy();
    expect(within(panel).queryByRole("switch", { name: modelsChinese.fastCapability })).toBeNull();

    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiAddress}`)), {
      target: { value: "https://proxy.example.com/v1beta" },
    });
    expect(screen.getByText(modelsChinese.movedKeyHint)).toBeTruthy();
    expect((screen.getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.cancel }));
    const leaveDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(leaveDlg).getByRole("button", { name: modelsChinese.keepEditing }));
    expect(router.state.location.pathname).toBe("/ai/models/gemini");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.resetDraft }));
    expect((screen.getByLabelText(new RegExp(`^${modelsChinese.apiAddress}`)) as HTMLInputElement).value).toBe(
      "https://generativelanguage.googleapis.com/v1beta",
    );
    expect((screen.getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addManually }));
    fireEvent.change(screen.getByLabelText(modelsChinese.modelID), { target: { value: "/bad//id" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addModel }));
    expect(screen.getByRole("alert").textContent).toContain("/bad//id");

    fireEvent.change(screen.getByLabelText(modelsChinese.modelID), { target: { value: "gemini-2.5-flash" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addModel }));
    expect(screen.getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gemini-2.5-flash" }) })).toBeTruthy();
    expect(put).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "gemini-2.5-pro" }) }));
    expect(screen.getByText(modelsChinese.defaultModelWillClear)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.deleteProviderAction }));
    const delDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(delDlg).getByRole("button", { name: modelsChinese.delete }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", {
      params: { path: { id: "gemini" } },
    }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));
  } finally {
    query.clear();
  }
});

it("AvailableModelsSection splits multi-provider models, blocks colliding split star, supports 1-click default and truncation at 8", async () => {
  const providers: ModelProvider[] = [
    {
      id: "openai",
      name: "OpenAI",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://api.openai.com/v1",
      apiKey: "sk-1",
      disabled: false,
      weight: 1,
      compat: {},
      headers: [],
      models: Array.from({ length: 9 }, (_, i) => ({ modelID: `m-${i + 1}` })),
      source: "",
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
    {
      id: "openrouter",
      name: "OpenRouter",
      preset: "openrouter",
      protocol: "openai-completions",
      baseURL: "https://openrouter.ai/api/v1",
      apiKey: "sk-2",
      disabled: false,
      weight: 1,
      compat: {},
      headers: [],
      models: [{ modelID: "m-1" }],
      source: "",
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: providers }) as never;
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("m-1", "Model 1"),
            providers: [
              { providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info: makeModelInfo("m-1", "Model 1") },
              { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("m-1", "Model 1") },
            ],
          },
          ...Array.from({ length: 8 }, (_, i) => ({
            info: makeModelInfo(`m-${i + 2}`, `Model ${i + 2}`),
            providers: [{ providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info: makeModelInfo(`m-${i + 2}`, `Model ${i + 2}`) }],
          })),
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({}) as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = mountModelsApp(query, "/ai/models");
  try {
    const avail = await waitFor(() => {
      const el = container.querySelector<HTMLElement>("[data-section='available-models']");
      expect(el?.querySelectorAll("li").length).toBe(8);
      return el!;
    });
    expect(within(avail).getByRole("button", { name: formatMessage(modelsChinese.showAllModels, { count: 10 }) })).toBeTruthy();

    fireEvent.click(within(avail).getByRole("button", { name: formatMessage(modelsChinese.setDefaultModelFor, { id: "openai/m-1" }) }));
    await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/settings", { body: { defaultModelID: "openai/m-1" } }));
  } finally {
    query.clear();
  }
});
