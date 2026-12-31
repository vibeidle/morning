// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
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
  const { container, router } = mountModelsApp(query, "/ai/models/openrouter?expandModel=openai%2Fgpt-4o");
  try {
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

it("M2: custom provider submits normalized discovered /v1 baseURL and clears stale probe, old key, and old preset when clearing key or switching protocol", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/model-discovery") {
      if (body.preset === "custom-anthropic") {
        return ok({
          detectedPreset: "custom-anthropic",
          detectedBaseURL: "https://relay.example.com/v1",
          items: [{
            upstreamModelID: "claude-sonnet-4.5",
            status: "new",
            known: true,
            model: { modelID: "claude-sonnet-4.5" },
            info: makeModelInfo("claude-sonnet-4.5", "Claude Sonnet 4.5"),
          }],
        }) as never;
      }
      return ok({
        detectedPreset: "custom-completions",
        detectedBaseURL: "https://relay.example.com/v1",
        items: [{
          upstreamModelID: "gpt-4o",
          status: "new",
          known: true,
          model: { modelID: "gpt-4o" },
          info: makeModelInfo("gpt-4o", "GPT-4o"),
        }],
      }) as never;
    }
    if (path === "/api/v1/modelproviders") {
      return ok({
        id: body.id,
        name: body.name,
        preset: body.preset,
        protocol: "openai-completions",
        baseURL: body.baseURL,
        apiKey: body.apiKey ? "sk-***" : "",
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
  const { router } = mountModelsApp(query, "/ai/models/new/custom");
  try {
    const urlInput = (await screen.findByLabelText(new RegExp(`^${modelsChinese.apiAddress}`))) as HTMLInputElement;
    const keyInput = screen.getByLabelText(new RegExp(`^${modelsChinese.apiKey}`)) as HTMLInputElement;

    fireEvent.change(urlInput, { target: { value: "https://relay.example.com" } });
    fireEvent.change(keyInput, { target: { value: "sk-old-secret" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));

    expect(await screen.findByRole("checkbox", { name: "gpt-4o" })).toBeTruthy();
    expect(urlInput.value).toBe("https://relay.example.com/v1");

    fireEvent.change(keyInput, { target: { value: "" } });
    expect(screen.queryByRole("checkbox", { name: "gpt-4o" })).toBeNull();
    expect(screen.getByText(modelsChinese.fetchModelsIdleHint)).toBeTruthy();

    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.protocol}`)), { target: { value: "custom-anthropic" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByRole("checkbox", { name: "claude-sonnet-4.5" })).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: "gpt-4o" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.confirmImport }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", {
        body: expect.objectContaining({
          preset: "custom-anthropic",
          baseURL: "https://relay.example.com/v1",
          models: [expect.objectContaining({ modelID: "claude-sonnet-4.5" })],
        }),
      }),
    );
    const postCalls = post.mock.calls as unknown as [string, { body?: Record<string, unknown> }][];
    const createCall = postCalls.find(([path]) => path === "/api/v1/modelproviders");
    expect(createCall?.[1]?.body?.apiKey).toBeUndefined();
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));
  } finally {
    query.clear();
  }
});

it("M3: allows direct creation of non-discoverable custom protocol (custom-systemone) without discovery and opens manual add on edit page", async () => {
  let providers: ModelProvider[] = [];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: providers }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, opts: unknown) => {
    if (path === "/api/v1/modelproviders") {
      const body = (opts as { body: Record<string, unknown> }).body;
      const created: ModelProvider = {
        id: String(body.id),
        name: String(body.name),
        preset: String(body.preset),
        protocol: "systemone",
        baseURL: String(body.baseURL),
        apiKey: "sk-sys-***",
        disabled: false,
        weight: 1,
        compat: {},
        headers: [],
        models: [],
        source: "",
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      };
      providers = [created];
      return ok(created) as never;
    }
    return ok({}) as never;
  });
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path: string, opts: unknown) => {
    const body = (opts as { body: Record<string, unknown> }).body;
    providers = [{ ...providers[0], ...body, updatedAt: "2026-01-02T00:00:00Z" } as ModelProvider];
    return ok(providers[0]) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = mountModelsApp(query, "/ai/models/new/custom");
  try {
    fireEvent.change(await screen.findByLabelText(new RegExp(`^${modelsChinese.protocol}`)), {
      target: { value: "custom-systemone" },
    });
    expect(screen.queryByRole("button", { name: modelsChinese.fetchModels })).toBeNull();
    expect(screen.getByText(modelsChinese.bedrockNoDiscoveryHint)).toBeTruthy();

    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiAddress}`)), {
      target: { value: "https://systemone.example.com/v1" },
    });
    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), {
      target: { value: "sk-systemone-live" },
    });

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.connectProvider }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/custom-systemone"));
    const postCalls = post.mock.calls as unknown as [string, { body?: Record<string, unknown> }][];
    expect(postCalls.some(([path]) => path === "/api/v1/model-discovery")).toBe(false);
    expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", {
      body: expect.objectContaining({
        preset: "custom-systemone",
        baseURL: "https://systemone.example.com/v1",
        apiKey: "sk-systemone-live",
        models: [],
      }),
    });

    const manualInput = await screen.findByLabelText(modelsChinese.modelID);
    fireEvent.change(manualInput, { target: { value: "decide-v1" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addModel }));
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.save }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", {
        params: { path: { id: "custom-systemone" } },
        body: expect.objectContaining({
          models: [expect.objectContaining({ modelID: "decide-v1", kind: "decision" })],
        }),
      }),
    );
  } finally {
    query.clear();
  }
});

it("M4: pressing Enter in model search never submits create or edit forms and filtered bulk selection matches submitted models", async () => {
  const existingProvider: ModelProvider = {
    id: "openai",
    name: "OpenAI",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-***",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [
      { modelID: "gpt-4o", schemaMode: "native" },
      { modelID: "gpt-4o-mini", reasoning: "low" },
      { modelID: "o3-mini", toolCalling: false },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [existingProvider] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string, opts: unknown) => {
    if (path === "/api/v1/model-discovery") {
      return ok({
        detectedPreset: "openai",
        detectedBaseURL: "https://api.openai.com/v1",
        items: [
          { upstreamModelID: "gpt-5", status: "new", known: true, model: { modelID: "gpt-5" }, info: makeModelInfo("gpt-5", "GPT-5") },
          { upstreamModelID: "gpt-5-mini", status: "new", known: true, model: { modelID: "gpt-5-mini" }, info: makeModelInfo("gpt-5-mini", "GPT-5 Mini") },
          { upstreamModelID: "o4-mini", status: "new", known: true, model: { modelID: "o4-mini" }, info: makeModelInfo("o4-mini", "o4-mini") },
        ],
      }) as never;
    }
    const body = (opts as { body: Record<string, unknown> }).body;
    return ok({ ...existingProvider, id: body.id, models: body.models }) as never;
  });
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ ...existingProvider, updatedAt: "2026-01-02T00:00:00Z" }) as never);

  const user = userEvent.setup();
  const qNew = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const newView = mountModelsApp(qNew, "/ai/models/new/openai");
  try {
    fireEvent.change(await screen.findByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-enter-test" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByRole("checkbox", { name: "gpt-5" })).toBeTruthy();

    const searchInput = screen.getByLabelText(modelsChinese.searchModels);
    await user.type(searchInput, "gpt-5{Enter}");
    const postCalls = post.mock.calls as unknown as [string, { body?: Record<string, unknown> }][];
    expect(postCalls.filter(([p]) => p === "/api/v1/modelproviders")).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.clearSelection }));
    fireEvent.change(searchInput, { target: { value: "" } });
    expect(screen.getByRole("checkbox", { name: "gpt-5" }).getAttribute("aria-checked")).toBe("false");
    expect(screen.getByRole("checkbox", { name: "o4-mini" }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.confirmImport }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/api/v1/modelproviders", {
        body: expect.objectContaining({
          models: [expect.objectContaining({ modelID: "o4-mini" })],
        }),
      }),
    );
  } finally {
    qNew.clear();
    newView.unmount();
  }

  const qEdit = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const editView = mountModelsApp(qEdit, "/ai/models/openai");
  try {
    const searchInput = await screen.findByLabelText(modelsChinese.searchModels);
    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.name}`)), { target: { value: "OpenAI Edited" } });
    expect((screen.getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement).disabled).toBe(false);

    await user.type(searchInput, "gpt-4o{Enter}");
    expect(put).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.clearSelection }));
    fireEvent.change(searchInput, { target: { value: "" } });
    expect(screen.getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "o3-mini" }) }).getAttribute("aria-checked")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.save }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", {
        params: { path: { id: "openai" } },
        body: expect.objectContaining({
          name: "OpenAI Edited",
          models: [expect.objectContaining({ modelID: "o3-mini", toolCalling: false })],
        }),
      }),
    );
  } finally {
    qEdit.clear();
    editView.unmount();
  }
});

it("M7: handles empty-state local Magpie fallback link, multi-region switch, and providers omitting optional fields", async () => {
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });
  let magpieAttempts = 0;
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      magpieAttempts += 1;
      if (magpieAttempts === 1) {
        return { error: { code: "upstream", message: "Local Magpie unreachable" }, response: new Response(null, { status: 502 }) } as never;
      }
      return ok({
        detectedPreset: "magpie",
        detectedBaseURL: "http://127.0.0.1:3425/v1",
        items: [{ upstreamModelID: "local-qwen", status: "new", known: true, model: { modelID: "local-qwen" }, info: makeModelInfo("local-qwen", "Local Qwen") }],
      }) as never;
    }
    return ok({}) as never;
  });

  const q1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v1 = mountModelsApp(q1, "/ai/models");
  try {
    expect(await screen.findByText(modelsChinese.addFirstProvider)).toBeTruthy();
    fireEvent.click(v1.container.querySelector<HTMLElement>("[data-preset-tile='magpie']")!);
    await waitFor(() => expect(v1.router.state.location.pathname).toBe("/ai/models/new/magpie"));

    fireEvent.click(await screen.findByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByText("Local Magpie unreachable")).toBeTruthy();
    expect(screen.getByRole("link", { name: modelsChinese.useCustomAddressInstead }).getAttribute("href")).toBe("/ai/models/new/custom");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByRole("checkbox", { name: "local-qwen" })).toBeTruthy();
    expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", { body: { localMagpie: true } });

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.cancel }));
    const discardDlg = await screen.findByRole("alertdialog");
    fireEvent.click(within(discardDlg).getByRole("button", { name: modelsChinese.discardChanges }));
    await waitFor(() => expect(v1.router.state.location.pathname).toBe("/ai/models"));

    await v1.router.navigate({ to: "/ai/models/new/$preset", params: { preset: "dashscope" }, search: {} });
    const chinaBtn = await screen.findByRole("button", { name: modelsChinese.regionChina });
    const intlBtn = screen.getByRole("button", { name: modelsChinese.regionInternational });
    expect(chinaBtn.getAttribute("aria-pressed")).toBe("true");
    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-dash-cn" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    expect(await screen.findByRole("checkbox", { name: "local-qwen" })).toBeTruthy();

    fireEvent.click(chinaBtn);
    expect(screen.getByRole("checkbox", { name: "local-qwen" })).toBeTruthy();

    fireEvent.click(intlBtn);
    expect(intlBtn.getAttribute("aria-pressed")).toBe("true");
    expect(screen.queryByRole("checkbox", { name: "local-qwen" })).toBeNull();
    fireEvent.change(screen.getByLabelText(new RegExp(`^${modelsChinese.apiKey}`)), { target: { value: "sk-dash-intl" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.fetchModels }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/api/v1/model-discovery", {
        body: {
          preset: "dashscope",
          baseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
          apiKey: "sk-dash-intl",
        },
      }),
    );
  } finally {
    q1.clear();
    v1.unmount();
  }

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") {
      return ok({
        items: [{ id: "sparse", name: "Sparse", preset: "custom-completions", protocol: "openai-completions", disabled: false, weight: 1 }],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });
  const q2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v2 = mountModelsApp(q2, "/ai/models");
  try {
    expect(await screen.findByText("Sparse")).toBeTruthy();
  } finally {
    q2.clear();
    v2.unmount();
  }
});

it("M7: keeps edit page closed when clicking inside row delete ConfirmDialog and deletes provider cleanly", async () => {
  const provider: ModelProvider = {
    id: "deepseek",
    name: "DeepSeek",
    preset: "deepseek",
    protocol: "openai-completions",
    baseURL: "https://api.deepseek.com",
    apiKey: "sk-ds",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [{ modelID: "deepseek-chat" }],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  let list: ModelProvider[] = [provider];
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: list }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: list.length ? "deepseek-chat" : "" }) as never;
    return ok({ items: [] }) as never;
  });
  const del = vi.spyOn(client, "DELETE").mockImplementation(async () => {
    list = [];
    return ok({}) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { router } = mountModelsApp(query, "/ai/models");
  try {
    fireEvent.click(await screen.findByRole("button", { name: modelsChinese.delete }));
    const dlg = await screen.findByRole("alertdialog");
    expect(router.state.location.pathname).toBe("/ai/models");
    fireEvent.click(within(dlg).getByRole("button", { name: modelsChinese.cancel }));
    expect(router.state.location.pathname).toBe("/ai/models");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.delete }));
    const dlg2 = await screen.findByRole("alertdialog");
    fireEvent.click(within(dlg2).getByRole("button", { name: modelsChinese.delete }));
    await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", { params: { path: { id: "deepseek" } } }));
    expect(await screen.findByText(modelsChinese.addFirstProvider)).toBeTruthy();
  } finally {
    query.clear();
  }
});

it("M7: Edit Provider keeps stable vendor order on toggle, supports view tabs, preserves draft across Save PUT failure & retry, blocks concurrent PUTs, and syncs cache on success", async () => {
  let provider: ModelProvider = {
    id: "openrouter",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-or-****",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [
      { modelID: "openai/gpt-4o", name: "GPT-4o" },
      { modelID: "openai/gpt-4o-mini", name: "GPT-4o Mini" },
      { modelID: "anthropic/claude-sonnet-4.5", name: "Claude Sonnet 4.5" },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  let putCount = 0;
  let releaseSecondPut: ((value: never) => void) | undefined;
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path, opts: unknown) => {
    putCount += 1;
    const body = (opts as { body: Record<string, unknown> }).body;
    if (putCount === 1) {
      return { error: { code: "internal", message: "Transient save error" }, response: new Response(null, { status: 500 }) } as never;
    }
    return new Promise((resolve) => {
      releaseSecondPut = () => {
        provider = { ...provider, ...body, updatedAt: "2026-01-02T00:00:00Z" } as ModelProvider;
        resolve(ok(provider) as never);
      };
    }) as never;
  });
  vi.spyOn(toast, "error").mockImplementation(() => "err");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models/openrouter");
  try {
    await screen.findByRole("heading", { level: 1, name: "OpenRouter" });
    const rowOrderBefore = Array.from(container.querySelectorAll<HTMLElement>("[data-model-row]")).map((el) => el.getAttribute("data-model-row"));

    fireEvent.click(screen.getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "openai/gpt-4o" }) }));
    const rowOrderAfter = Array.from(container.querySelectorAll<HTMLElement>("[data-model-row]")).map((el) => el.getAttribute("data-model-row"));
    expect(rowOrderAfter).toEqual(rowOrderBefore);

    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${modelsChinese.filterDisabled}`) }));
    expect(Array.from(container.querySelectorAll<HTMLElement>("[data-model-row]")).map((el) => el.getAttribute("data-model-row"))).toEqual(["openai/gpt-4o"]);
    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${modelsChinese.filterEnabled}`) }));
    expect(Array.from(container.querySelectorAll<HTMLElement>("[data-model-row]")).map((el) => el.getAttribute("data-model-row"))).toEqual([
      "openai/gpt-4o-mini",
      "anthropic/claude-sonnet-4.5",
    ]);
    fireEvent.click(screen.getByRole("button", { name: new RegExp(`^${modelsChinese.filterAll}`) }));

    const saveBtn = screen.getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(router.state.location.pathname).toBe("/ai/models/openrouter");
    expect(screen.getByRole("checkbox", { name: formatMessage(modelsChinese.toggleModel, { id: "openai/gpt-4o" }) }).getAttribute("aria-checked")).toBe("false");

    fireEvent.click(saveBtn);
    await waitFor(() => expect(saveBtn.disabled).toBe(true));
    fireEvent.click(saveBtn);
    expect(put).toHaveBeenCalledTimes(2);

    await act(async () => releaseSecondPut?.(undefined as never));
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));

    await router.navigate({ to: "/ai/models/$providerID", params: { providerID: "openrouter" }, search: {} });
    await screen.findByRole("heading", { level: 1, name: "OpenRouter" });
    expect(container.querySelector('[data-model-row="openai/gpt-4o"]')).toBeNull();
    expect(container.querySelector('[data-model-row="openai/gpt-4o-mini"]')).not.toBeNull();
  } finally {
    query.clear();
  }
});

it("M7: Edit Provider refresh discovery respects apiKey modes, backfills fast and reasoningLevels, handles removedUpstream & errors, and preserves suggestions on Reset", async () => {
  const provider: ModelProvider = {
    id: "openai",
    name: "OpenAI",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-saved-****",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [
      { modelID: "gpt-5", name: "GPT-5" },
      { modelID: "legacy-model", name: "Legacy" },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  let call = 0;
  const post = vi.spyOn(client, "POST").mockImplementation(async (path: string) => {
    if (path === "/api/v1/model-discovery") {
      call += 1;
      if (call === 1) {
        return { error: { code: "upstream", message: "Upstream 503" }, response: new Response(null, { status: 503 }) } as never;
      }
      return ok({
        items: [
          {
            upstreamModelID: "gpt-5",
            status: "existing",
            known: true,
            model: { modelID: "gpt-5", fast: true, reasoningLevels: ["low", "high"] },
            info: makeModelInfo("gpt-5", "GPT-5", { fast: true, reasoningLevels: ["low", "high"] }),
          },
          {
            upstreamModelID: "gpt-5-new",
            status: "new",
            known: true,
            model: { modelID: "gpt-5-new" },
            info: makeModelInfo("gpt-5-new", "GPT-5 New"),
          },
        ],
        removed: [{ modelID: "legacy-model" }],
      }) as never;
    }
    return ok({}) as never;
  });
  const put = vi.spyOn(client, "PUT").mockResolvedValue(ok({ ...provider, updatedAt: "2026-01-02T00:00:00Z" }) as never);
  vi.spyOn(toast, "error").mockImplementation(() => "err");
  vi.spyOn(toast, "success").mockImplementation(() => "ok");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = mountModelsApp(query, "/ai/models/openai");
  try {
    await screen.findByRole("heading", { level: 1, name: "OpenAI" });

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.refreshModels }));
    expect(await screen.findByText(/Upstream 503/)).toBeTruthy();
    expect((post.mock.calls[0]?.[1] as { body: Record<string, unknown> }).body.apiKey).toBeUndefined();

    fireEvent.click(screen.getByRole("switch", { name: modelsChinese.clearSavedKey }));
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.retry }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    expect((post.mock.calls[1]?.[1] as { body: Record<string, unknown> }).body.apiKey).toBe("");

    expect(await screen.findByText(modelsChinese.removedUpstream)).toBeTruthy();
    expect(container.querySelector('[data-model-row="gpt-5-new"]')).not.toBeNull();
    expect(put).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.resetDraft }));
    expect(screen.getByText(modelsChinese.removedUpstream)).toBeTruthy();
    expect(container.querySelector('[data-model-row="gpt-5-new"]')).not.toBeNull();

    fireEvent.change(screen.getByLabelText(modelsChinese.apiKey), { target: { value: "sk-replacement" } });
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.refreshModels }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(3));
    expect((post.mock.calls[2]?.[1] as { body: Record<string, unknown> }).body.apiKey).toBe("sk-replacement");

    fireEvent.click(screen.getByRole("button", { name: modelsChinese.save }));
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith("/api/v1/modelproviders/{id}", {
        params: { path: { id: "openai" } },
        body: expect.objectContaining({
          apiKey: "sk-replacement",
          models: expect.arrayContaining([
            expect.objectContaining({ modelID: "gpt-5", fast: true, reasoningLevels: ["low", "high"] }),
          ]),
        }),
      }),
    );
  } finally {
    query.clear();
  }
});

it("M7: AvailableModelsSection blocks colliding split and non-LLM stars, handles mixed disabled splits, and pins default model across search", async () => {
  const providers: ModelProvider[] = [
    {
      id: "a",
      name: "Provider A",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://a.example.com/v1",
      apiKey: "sk-a",
      disabled: false,
      weight: 1,
      compat: {},
      headers: [],
      models: [{ modelID: "shared" }, { modelID: "a/shared" }],
      source: "",
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
    {
      id: "b",
      name: "Provider B",
      preset: "openai",
      protocol: "openai-responses",
      baseURL: "https://b.example.com/v1",
      apiKey: "sk-b",
      disabled: true,
      weight: 1,
      compat: {},
      headers: [],
      models: [{ modelID: "shared" }, { modelID: "only-b" }],
      source: "",
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
    {
      id: "sys",
      name: "SystemOne",
      preset: "custom-systemone",
      protocol: "systemone",
      baseURL: "https://sys.example.com/v1",
      apiKey: "sk-s",
      disabled: false,
      weight: 1,
      compat: {},
      headers: [],
      models: [{ modelID: "decide-1", kind: "decision" }],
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
            info: makeModelInfo("shared", "Shared Model"),
            providers: [
              { providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: makeModelInfo("shared", "Shared Model") },
              { providerID: "b", providerName: "Provider B", disabled: true, weight: 1, info: makeModelInfo("shared", "Shared Model") },
            ],
          },
          {
            info: makeModelInfo("a/shared", "Literal A Shared"),
            providers: [
              { providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: makeModelInfo("a/shared", "Literal A Shared") },
            ],
          },
          {
            info: makeModelInfo("only-b", "Only B Disabled"),
            providers: [
              { providerID: "b", providerName: "Provider B", disabled: true, weight: 1, info: makeModelInfo("only-b", "Only B Disabled") },
            ],
          },
          {
            info: makeModelInfo("decide-1", "Decision Model", { kind: "decision", toolCalling: false }),
            providers: [
              { providerID: "sys", providerName: "SystemOne", disabled: false, weight: 1, info: makeModelInfo("decide-1", "Decision Model", { kind: "decision", toolCalling: false }) },
            ],
          },
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "shared" }) as never;
    return ok({ items: [] }) as never;
  });

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = mountModelsApp(query, "/ai/models");
  try {
    const avail = await waitFor(() => {
      const el = container.querySelector<HTMLElement>("[data-section='available-models']");
      expect(el?.querySelectorAll("li").length).toBeGreaterThan(0);
      return el!;
    });

    expect(within(avail).queryByText("Only B Disabled")).toBeNull();
    expect(within(avail).getByText("Provider B")).toBeTruthy();

    const collidingStar = within(avail).getByRole("button", {
      name: formatMessage(modelsChinese.cannotSetDefaultCollision, { id: "a/shared" }),
    }) as HTMLButtonElement;
    expect(collidingStar.disabled).toBe(true);

    const nonLLMStar = within(avail).getByRole("button", {
      name: modelsChinese.cannotSetDefaultNonLLM,
    }) as HTMLButtonElement;
    expect(nonLLMStar.disabled).toBe(true);

    const disabledStar = within(avail).getByRole("button", {
      name: modelsChinese.cannotSetDefaultInactive,
    }) as HTMLButtonElement;
    expect(disabledStar.disabled).toBe(true);

    const searchInput = within(avail).getByLabelText(modelsChinese.searchModels);
    fireEvent.change(searchInput, { target: { value: "Decision" } });
    expect(within(avail).getByText("Decision Model")).toBeTruthy();
    expect(within(avail).queryByText("Literal A Shared")).toBeNull();
  } finally {
    query.clear();
  }
});

it("Pack B1: disables macOS auto-capitalization, auto-correct, spellcheck, and autocomplete on model search and ID inputs", async () => {
  const provider: ModelProvider = {
    id: "openai",
    name: "OpenAI",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-***",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [{ modelID: "gpt-4o", name: "GPT-4o" }],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/models") {
      return ok({
        items: [{
          info: makeModelInfo("gpt-4o", "GPT-4o"),
          providers: [{ providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info: makeModelInfo("gpt-4o", "GPT-4o") }],
        }],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const assertNoAutoText = (input: HTMLElement) => {
    expect(input.getAttribute("autocapitalize")).toBe("none");
    expect(input.getAttribute("autocorrect")).toBe("off");
    expect(input.getAttribute("spellcheck")).toBe("false");
    expect(input.getAttribute("autocomplete")).toBe("off");
  };

  const q1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v1 = mountModelsApp(q1, "/ai/models");
  try {
    assertNoAutoText(await screen.findByLabelText(modelsChinese.searchModels));
  } finally {
    q1.clear();
    v1.unmount();
  }

  const q2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v2 = mountModelsApp(q2, "/ai/models/new");
  try {
    assertNoAutoText(await screen.findByLabelText(modelsChinese.searchProviders));
  } finally {
    q2.clear();
    v2.unmount();
  }

  const q3 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v3 = mountModelsApp(q3, "/ai/models/openai");
  try {
    assertNoAutoText(await screen.findByLabelText(modelsChinese.searchModels));
    assertNoAutoText(screen.getByLabelText(new RegExp(`^${modelsChinese.apiAddress}`)));
    fireEvent.click(screen.getByRole("button", { name: modelsChinese.addManually }));
    assertNoAutoText(screen.getByLabelText(modelsChinese.modelID));
    assertNoAutoText(screen.getByLabelText(modelsChinese.upstreamModelName));
  } finally {
    q3.clear();
    v3.unmount();
  }

  const q4 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v4 = mountModelsApp(q4, "/ai/models/new/custom");
  try {
    assertNoAutoText(await screen.findByLabelText(new RegExp(`^${modelsChinese.apiAddress}`)));
  } finally {
    q4.clear();
    v4.unmount();
  }
});

it("Pack B2: edits model capabilities inline on /ai/models preserving provider & sibling models, omitting apiKey, hiding Fast on Gemini, handling env/collision/disabled rows and Reset/Cancel", async () => {
  let openrouterProvider: ModelProvider = {
    id: "openrouter",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-or-****4f2a",
    disabled: false,
    weight: 2,
    compat: { thinkingFormat: "openrouter" },
    headers: [{ name: "X-Keep", value: "yes" }],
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
        contextWindow: 200000,
      },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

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

  const envProvider: ModelProvider = {
    id: "env-magpie",
    name: "Env Magpie",
    preset: "magpie",
    protocol: "openai-completions",
    baseURL: "http://127.0.0.1:3425/v1",
    apiKey: "sk-env-****",
    disabled: true,
    weight: 1,
    compat: {},
    headers: [],
    models: [{ modelID: "shared-m", name: "Shared Model" }],
    source: "env",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  const activeSharedProvider: ModelProvider = {
    id: "p-active",
    name: "Active Provider",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-active-****",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [{ modelID: "shared-m", name: "Shared Model" }, { modelID: "p-active/shared-m", name: "Literal Shared" }],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") {
      return ok({ items: [openrouterProvider, geminiProvider, envProvider, activeSharedProvider] }) as never;
    }
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000, thinking: false, fast: false, inputModalities: ["text", "image"] }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 2, info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000, thinking: false, fast: false, inputModalities: ["text", "image"] }) }],
          },
          {
            info: makeModelInfo("gemini-2.5-pro", "Gemini 2.5 Pro", { contextWindow: 1000000, thinking: true }),
            providers: [{ providerID: "gemini", providerName: "Google Gemini", disabled: false, weight: 1, info: makeModelInfo("gemini-2.5-pro", "Gemini 2.5 Pro", { contextWindow: 1000000, thinking: true }) }],
          },
          {
            info: makeModelInfo("shared-m", "Shared Model", { contextWindow: 64000 }),
            providers: [
              { providerID: "p-active", providerName: "Active Provider", disabled: false, weight: 1, info: makeModelInfo("shared-m", "Shared Model", { contextWindow: 64000 }) },
              { providerID: "env-magpie", providerName: "Env Magpie", disabled: true, weight: 1, info: makeModelInfo("shared-m", "Shared Model", { contextWindow: 64000 }) },
            ],
          },
          {
            info: makeModelInfo("p-active/shared-m", "Literal Shared", { contextWindow: 64000 }),
            providers: [{ providerID: "p-active", providerName: "Active Provider", disabled: false, weight: 1, info: makeModelInfo("p-active/shared-m", "Literal Shared", { contextWindow: 64000 }) }],
          },
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const put = vi.spyOn(client, "PUT").mockImplementation(async (path, opts: unknown) => {
    const id = (opts as { params?: { path?: { id?: string } } }).params?.path?.id;
    const body = (opts as { body: Record<string, unknown> }).body;
    if (path === "/api/v1/modelproviders/{id}" && id === "openrouter") {
      openrouterProvider = { ...openrouterProvider, ...body, updatedAt: "2026-01-02T00:00:00Z" } as ModelProvider;
      return ok(openrouterProvider) as never;
    }
    if (path === "/api/v1/modelproviders/{id}" && id === "env-magpie") {
      return ok({ ...envProvider, ...body, updatedAt: "2026-01-02T00:00:00Z" }) as never;
    }
    return ok({}) as never;
  });
  vi.spyOn(toast, "success").mockImplementation(() => "ok");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models");
  try {
    const gptBtn = await screen.findByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openai/gpt-4o" }),
    });
    expect(gptBtn.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(gptBtn);

    expect(router.state.location.pathname).toBe("/ai/models");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(gptBtn.getAttribute("aria-expanded")).toBe("true");

    const panel = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    expect(panel).not.toBeNull();

    const saveBtn = within(panel).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);
    expect(within(panel).getByRole("link", { name: "打开供应商设置" }).getAttribute("href")).toBe("/ai/models/openrouter");

    fireEvent.change(within(panel).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)), { target: { value: "256000" } });
    fireEvent.click(within(panel).getByRole("switch", { name: modelsChinese.reasoningCapability }));
    fireEvent.click(within(panel).getByRole("switch", { name: modelsChinese.fastCapability }));
    fireEvent.click(within(panel).getByRole("checkbox", { name: modelsChinese.audio }));
    expect(saveBtn.disabled).toBe(false);

    fireEvent.click(within(panel).getByRole("button", { name: modelsChinese.resetDraft }));
    expect(saveBtn.disabled).toBe(true);
    expect((within(panel).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)) as HTMLInputElement).value).toBe("");

    fireEvent.change(within(panel).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)), { target: { value: "300000" } });
    fireEvent.click(within(panel).getByRole("button", { name: modelsChinese.cancel }));
    expect(container.querySelector('[data-model-capability-panel="openai/gpt-4o"]')).toBeNull();
    expect(put).not.toHaveBeenCalled();

    fireEvent.click(gptBtn);
    const panel2 = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    fireEvent.change(within(panel2).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)), { target: { value: "256000" } });
    fireEvent.click(within(panel2).getByRole("switch", { name: modelsChinese.reasoningCapability }));
    fireEvent.click(within(panel2).getByRole("button", { name: modelsChinese.save }));

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    const firstCall = put.mock.calls[0] as unknown as [string, { params: { path: { id: string } }; body: Record<string, unknown> }];
    expect(firstCall[0]).toBe("/api/v1/modelproviders/{id}");
    expect(firstCall[1].params.path.id).toBe("openrouter");
    expect("apiKey" in firstCall[1].body).toBe(false);
    expect(firstCall[1].body).toEqual(
      expect.objectContaining({
        name: "OpenRouter",
        baseURL: "https://openrouter.ai/api/v1",
        weight: 2,
        disabled: false,
        compat: { thinkingFormat: "openrouter" },
        headers: [{ name: "X-Keep", value: "yes" }],
        models: [
          expect.objectContaining({
            modelID: "openai/gpt-4o",
            contextWindow: 256000,
            thinking: true,
            toolCalling: false,
            streaming: false,
            schemaMode: "native",
            reasoning: "high",
            reasoningLevels: ["low", "high"],
            customTools: true,
          }),
          expect.objectContaining({
            modelID: "anthropic/claude-sonnet-4.5",
            contextWindow: 200000,
          }),
        ],
      }),
    );
    await waitFor(() => expect(container.querySelector('[data-model-capability-panel="openai/gpt-4o"]')).toBeNull());

    const gptRow = container.querySelector<HTMLElement>('[data-available-model-row="openrouter:openai/gpt-4o"]')!;
    expect(within(gptRow).getByText(modelsChinese.capabilityAdjusted)).toBeTruthy();
    fireEvent.click(gptBtn);
    const panel3 = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    fireEvent.click(within(panel3).getByRole("button", { name: modelsChinese.resetAllCapabilities }));
    fireEvent.click(within(panel3).getByRole("button", { name: modelsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalledTimes(2));
    const resetCall = put.mock.calls[1] as unknown as [string, { params: { path: { id: string } }; body: { models: Array<Record<string, unknown>> } }];
    expect(resetCall[1].body.models[0]).toEqual(
      expect.objectContaining({
        modelID: "openai/gpt-4o",
        contextWindow: 0,
        maxOutputTokens: 0,
        thinking: null,
        fast: null,
        inputModalities: null,
      }),
    );

    const geminiBtn = screen.getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "gemini-2.5-pro" }),
    });
    fireEvent.click(geminiBtn);
    const geminiPanel = container.querySelector<HTMLElement>('[data-model-capability-panel="gemini-2.5-pro"]')!;
    expect(geminiPanel).not.toBeNull();
    expect(within(geminiPanel).queryByRole("switch", { name: modelsChinese.fastCapability })).toBeNull();

    const envDisabledBtn = screen.getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "env-magpie/shared-m" }),
    });
    fireEvent.click(envDisabledBtn);
    const envPanel = container.querySelector<HTMLElement>('[data-model-capability-panel="shared-m"]')!;
    expect(within(envPanel).getByText(modelsChinese.environmentProvider)).toBeTruthy();
    expect((within(envPanel).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)) as HTMLInputElement).disabled).toBe(true);
    expect((within(envPanel).getByLabelText(new RegExp(`^${modelsChinese.maxOutput}`)) as HTMLInputElement).disabled).toBe(true);
    expect((within(envPanel).getByRole("switch", { name: modelsChinese.reasoningCapability }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(envPanel).getByRole("checkbox", { name: modelsChinese.audio }) as HTMLButtonElement).disabled).toBe(true);
    const envSaveBtn = within(envPanel).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
    expect(envSaveBtn.disabled).toBe(true);
    fireEvent.click(envSaveBtn);
    expect(put).toHaveBeenCalledTimes(2);

    const collisionBtn = screen.getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "Active Provider / shared-m" }),
    });
    fireEvent.click(collisionBtn);
    expect(container.querySelector('[data-model-capability-panel="shared-m"]')).not.toBeNull();
  } finally {
    query.clear();
  }
});

it("Pack B3: auto-scrolls and highlights the expanded model row on /ai/models/$providerID?expandModel=<id>", async () => {
  const provider: ModelProvider = {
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
    models: [
      { modelID: "openai/gpt-4o", name: "GPT-4o" },
      { modelID: "anthropic/claude-sonnet-4.5", name: "Claude Sonnet 4.5" },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const scrollSpy = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = mountModelsApp(query, "/ai/models/openrouter?expandModel=anthropic%2Fclaude-sonnet-4.5");
  try {
    const targetRow = await waitFor(() => {
      const el = container.querySelector<HTMLElement>('[data-model-row="anthropic/claude-sonnet-4.5"]');
      expect(el).not.toBeNull();
      return el!;
    });
    expect(container.querySelector('[data-model-capability-panel="anthropic/claude-sonnet-4.5"]')).not.toBeNull();
    expect(scrollSpy).toHaveBeenCalledTimes(1);
    expect(scrollSpy.mock.instances[0]).toBe(targetRow);
    expect(scrollSpy).toHaveBeenCalledWith({ block: "center", behavior: "smooth" });
  } finally {
    query.clear();
  }
});

it("Pack B4: normalizes lowercase magpie preset name to Magpie and renders Step 1/2 footer indicators", async () => {
  const presetsWithLowercaseMagpie = fullPresets.map((p) => (p.id === "magpie" ? { ...p, name: "magpie" } : p));
  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: presetsWithLowercaseMagpie }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [] }) as never;
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  const q1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const v1 = mountModelsApp(q1, "/ai/models/new");
  try {
    const magpieTile = await waitFor(() => {
      const el = v1.container.querySelector<HTMLElement>("[data-preset-tile='magpie']");
      expect(el).not.toBeNull();
      return el!;
    });
    expect(magpieTile.textContent).toBe("Magpie");
    const footer1 = v1.container.querySelector<HTMLElement>("[data-settings-sticky-footer]")!;
    expect(within(footer1).getByText("第 1 步，共 2 步")).toBeTruthy();

    fireEvent.click(magpieTile);
    await waitFor(() => expect(v1.router.state.location.pathname).toBe("/ai/models/new/magpie"));
    expect(await screen.findByRole("heading", { level: 1, name: "Magpie" })).toBeTruthy();
    const footer2 = v1.container.querySelector<HTMLElement>("[data-settings-sticky-footer]")!;
    expect(within(footer2).getByText("第 2 步，共 2 步")).toBeTruthy();

    act(() => chooseLocale("en"));
    expect(within(footer2).getByText("Step 2 of 2")).toBeTruthy();
    await v1.router.navigate({ to: "/ai/models/new" });
    const footerEn = await waitFor(() => {
      const el = v1.container.querySelector<HTMLElement>("[data-settings-sticky-footer]");
      expect(el && within(el).queryByText("Step 1 of 2")).not.toBeNull();
      return el!;
    });
    expect(within(footerEn).getByText("Step 1 of 2")).toBeTruthy();
  } finally {
    q1.clear();
    v1.unmount();
  }
});

it("Pack B review fixes M1-M4: serializes same-provider saves without clobbering, keeps newly opened row on delayed save, preserves dirty draft across provider refetch, and locks fromEnv read-only", async () => {
  let provider: ModelProvider = {
    id: "openrouter",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-or-****",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [
      { modelID: "openai/gpt-4o", name: "GPT-4o" },
      { modelID: "anthropic/claude-sonnet-4.5", name: "Claude Sonnet 4.5" },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000 }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000 }) }],
          },
          {
            info: makeModelInfo("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000 }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000 }) }],
          },
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  let putCount = 0;
  let releaseFirstPut: (() => void) | undefined;
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path, opts: unknown) => {
    putCount += 1;
    const body = (opts as { body: Record<string, unknown> }).body;
    if (putCount === 1) {
      return new Promise((resolve) => {
        releaseFirstPut = () => {
          provider = { ...provider, ...body, updatedAt: "2026-01-03T00:00:00Z" } as ModelProvider;
          resolve(ok(provider) as never);
        };
      }) as never;
    }
    provider = { ...provider, ...body, updatedAt: "2026-01-04T00:00:00Z" } as ModelProvider;
    return ok(provider) as never;
  });
  vi.spyOn(toast, "success").mockImplementation(() => "ok");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = mountModelsApp(query, "/ai/models");
  try {
    const btnA = await screen.findByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openai/gpt-4o" }),
    });
    fireEvent.click(btnA);
    const panelA = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    const ctxInputA = within(panelA).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`)) as HTMLInputElement;
    fireEvent.change(ctxInputA, { target: { value: "256000" } });
    expect(ctxInputA.value).toBe("256000");

    provider = { ...provider, name: "OpenRouter Refetched", updatedAt: "2026-01-02T00:00:00Z" };
    await act(async () => {
      await query.refetchQueries({ queryKey: ["modelproviders"] });
    });
    expect(await screen.findByText("OpenRouter Refetched")).toBeTruthy();
    const ctxInputAAfterRefetch = within(
      container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!,
    ).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`), { selector: "input" }) as HTMLInputElement;
    expect(ctxInputAAfterRefetch.value).toBe("256000");

    fireEvent.click(within(container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!).getByRole("button", { name: modelsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));

    const providerSwitch = screen.getByRole("switch", {
      name: formatMessage(modelsChinese.toggleProvider, { name: "OpenRouter Refetched" }),
    }) as HTMLButtonElement;
    expect(providerSwitch.disabled).toBe(true);

    const btnB = screen.getByRole("button", {
      name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "anthropic/claude-sonnet-4.5" }),
    });
    fireEvent.click(btnB);
    const panelB = container.querySelector<HTMLElement>('[data-model-capability-panel="anthropic/claude-sonnet-4.5"]')!;
    const outInputB = within(panelB).getByLabelText(new RegExp(`^${modelsChinese.maxOutput}`)) as HTMLInputElement;
    fireEvent.change(outInputB, { target: { value: "16384" } });
    const saveBtnB = within(panelB).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
    expect(saveBtnB.disabled).toBe(true);

    await act(async () => {
      releaseFirstPut?.();
    });

    await waitFor(() => expect(saveBtnB.disabled).toBe(false));
    expect(container.querySelector('[data-model-capability-panel="anthropic/claude-sonnet-4.5"]')).not.toBeNull();
    expect(
      (within(container.querySelector<HTMLElement>('[data-model-capability-panel="anthropic/claude-sonnet-4.5"]')!).getByLabelText(
        new RegExp(`^${modelsChinese.maxOutput}`),
        { selector: "input" },
      ) as HTMLInputElement).value,
    ).toBe("16384");

    fireEvent.click(saveBtnB);
    await waitFor(() => expect(put).toHaveBeenCalledTimes(2));
    const secondBody = (put.mock.calls[1] as unknown as [string, { body: { models: Array<Record<string, unknown>> } }])[1].body;
    expect("apiKey" in secondBody).toBe(false);
    expect(secondBody.models).toEqual([
      expect.objectContaining({ modelID: "openai/gpt-4o", contextWindow: 256000 }),
      expect.objectContaining({ modelID: "anthropic/claude-sonnet-4.5", maxOutputTokens: 16384 }),
    ]);
  } finally {
    query.clear();
  }
});

it("Pack B M1 follow-up: serializes in-flight provider writes across unmount/remount and merges only dirty override fields onto latest cache", async () => {
  let provider: ModelProvider = {
    id: "openrouter",
    name: "OpenRouter",
    preset: "openrouter",
    protocol: "openai-completions",
    baseURL: "https://openrouter.ai/api/v1",
    apiKey: "sk-or-****",
    disabled: false,
    weight: 1,
    compat: {},
    headers: [],
    models: [
      { modelID: "openai/gpt-4o", name: "GPT-4o" },
      { modelID: "anthropic/claude-sonnet-4.5", name: "Claude Sonnet 4.5" },
    ],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };

  vi.spyOn(client, "GET").mockImplementation(async (path) => {
    if (path === "/api/v1/modelpresets") return ok({ items: fullPresets }) as never;
    if (path === "/api/v1/modelproviders") return ok({ items: [provider] }) as never;
    if (path === "/api/v1/models") {
      return ok({
        items: [
          {
            info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000 }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("openai/gpt-4o", "GPT-4o", { contextWindow: 128000 }) }],
          },
          {
            info: makeModelInfo("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000 }),
            providers: [{ providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: makeModelInfo("anthropic/claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000 }) }],
          },
        ],
      }) as never;
    }
    if (path === "/api/v1/settings") return ok({ defaultModelID: "" }) as never;
    return ok({ items: [] }) as never;
  });

  let putCount = 0;
  let releaseFirstPut: (() => void) | undefined;
  const put = vi.spyOn(client, "PUT").mockImplementation(async (_path, opts: unknown) => {
    putCount += 1;
    const body = (opts as { body: Record<string, unknown> }).body;
    if (putCount === 1) {
      return new Promise((resolve) => {
        releaseFirstPut = () => {
          provider = { ...provider, ...body, updatedAt: "2026-01-02T00:00:00Z" } as ModelProvider;
          resolve(ok(provider) as never);
        };
      }) as never;
    }
    provider = { ...provider, ...body, updatedAt: `2026-01-0${putCount + 1}T00:00:00Z` } as ModelProvider;
    return ok(provider) as never;
  });
  vi.spyOn(toast, "success").mockImplementation(() => "ok");

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, router } = mountModelsApp(query, "/ai/models");
  try {
    fireEvent.click(
      await screen.findByRole("button", {
        name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openai/gpt-4o" }),
      }),
    );
    const panelA = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    fireEvent.change(within(panelA).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`), { selector: "input" }), {
      target: { value: "256000" },
    });
    fireEvent.click(within(panelA).getByRole("button", { name: modelsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));

    await router.navigate({ to: "/ai/models/new" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models/new"));
    await router.navigate({ to: "/ai/models" });
    await waitFor(() => expect(router.state.location.pathname).toBe("/ai/models"));

    const switchAfterRemount = (await screen.findByRole("switch", {
      name: formatMessage(modelsChinese.toggleProvider, { name: "OpenRouter" }),
    })) as HTMLButtonElement;
    expect(switchAfterRemount.disabled).toBe(true);

    fireEvent.click(
      screen.getByRole("button", {
        name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "anthropic/claude-sonnet-4.5" }),
      }),
    );
    const panelB = container.querySelector<HTMLElement>('[data-model-capability-panel="anthropic/claude-sonnet-4.5"]')!;
    fireEvent.change(within(panelB).getByLabelText(new RegExp(`^${modelsChinese.maxOutput}`), { selector: "input" }), {
      target: { value: "16384" },
    });
    const saveBtnB = within(panelB).getByRole("button", { name: modelsChinese.save }) as HTMLButtonElement;
    expect(saveBtnB.disabled).toBe(true);

    await act(async () => {
      releaseFirstPut?.();
    });
    await waitFor(() => expect(saveBtnB.disabled).toBe(false));
    fireEvent.click(saveBtnB);
    await waitFor(() => expect(put).toHaveBeenCalledTimes(2));

    const secondBody = (put.mock.calls[1] as unknown as [string, { body: { models: Array<Record<string, unknown>> } }])[1].body;
    expect(secondBody.models).toEqual([
      expect.objectContaining({ modelID: "openai/gpt-4o", contextWindow: 256000 }),
      expect.objectContaining({ modelID: "anthropic/claude-sonnet-4.5", maxOutputTokens: 16384 }),
    ]);

    fireEvent.click(
      screen.getByRole("button", {
        name: formatMessage(modelsChinese.configureModelCapabilitiesFor, { id: "openai/gpt-4o" }),
      }),
    );
    const panelA2 = container.querySelector<HTMLElement>('[data-model-capability-panel="openai/gpt-4o"]')!;
    fireEvent.change(within(panelA2).getByLabelText(new RegExp(`^${modelsChinese.contextWindow}`), { selector: "input" }), {
      target: { value: "512000" },
    });

    provider = {
      ...provider,
      updatedAt: "2026-01-05T00:00:00Z",
      models: [
        { modelID: "openai/gpt-4o", name: "GPT-4o", contextWindow: 256000, maxOutputTokens: 32768, thinking: true },
        { modelID: "anthropic/claude-sonnet-4.5", name: "Claude Sonnet 4.5", maxOutputTokens: 16384 },
      ],
    };
    await act(async () => {
      await query.refetchQueries({ queryKey: ["modelproviders"] });
    });

    fireEvent.click(within(panelA2).getByRole("button", { name: modelsChinese.save }));
    await waitFor(() => expect(put).toHaveBeenCalledTimes(3));
    const thirdBody = (put.mock.calls[2] as unknown as [string, { body: { models: Array<Record<string, unknown>> } }])[1].body;
    expect(thirdBody.models[0]).toEqual(
      expect.objectContaining({
        modelID: "openai/gpt-4o",
        contextWindow: 512000,
        maxOutputTokens: 32768,
        thinking: true,
      }),
    );
  } finally {
    query.clear();
  }
});
