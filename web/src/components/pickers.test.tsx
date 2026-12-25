// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ModelSelect } from "@/components/pickers";
import { client, type AvailableModel } from "@/lib/api";
import { chooseLocale } from "@/locales/locale-state";
import { operationsControlsEnglish } from "@/locales/operations-controls";

vi.hoisted(() => {
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeAvailableModel(
  id: string,
  name: string,
  opts: {
    contextWindow?: number;
    thinking?: boolean;
    inputModalities?: string[];
    providers?: { providerID: string; providerName?: string }[];
  } = {},
): AvailableModel {
  const info = {
    id,
    name,
    kind: "llm" as const,
    contextWindow: opts.contextWindow ?? 128000,
    maxOutputTokens: 16384,
    thinking: opts.thinking ?? false,
    reasoningLevels: [] as string[],
    fast: false,
    inputModalities: opts.inputModalities ?? ["text"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
  };
  return {
    info,
    providers: (opts.providers ?? [{ providerID: "p1", providerName: "Provider One" }]).map((p) => ({
      providerID: p.providerID,
      providerName: p.providerName ?? p.providerID,
      disabled: false,
      weight: 1,
      info,
    })),
  };
}

it("opens ModelSelect popover combobox, filters by multi-word query, supports keyboard navigation, Escape clear/close, and emptyLabel clear", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra", {
      contextWindow: 256000,
      thinking: true,
      inputModalities: ["text", "image"],
      providers: [{ providerID: "magpie", providerName: "Magpie" }],
    }),
    makeAvailableModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", {
      contextWindow: 200000,
      thinking: true,
      inputModalities: ["text", "image"],
      providers: [{ providerID: "openrouter", providerName: "OpenRouter" }],
    }),
    makeAvailableModel("qwen3:32b", "Qwen3 32B", {
      contextWindow: 32768,
      providers: [{ providerID: "ollama", providerName: "Ollama" }],
    }),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Model picker" emptyLabel="Unspecified" value="" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Model picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    expect(trigger.textContent).toContain("Unspecified");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(trigger.getAttribute("aria-haspopup")).toBe("listbox");

    fireEvent.click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const searchInput = await screen.findByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    await waitFor(() => expect(document.activeElement).toBe(searchInput));

    const listbox = screen.getByRole("listbox");
    expect(within(listbox).getByText("OpenAI")).toBeTruthy();
    expect(within(listbox).getByText("Anthropic")).toBeTruthy();
    expect(within(listbox).getByText("Qwen")).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "gpt 6.3" } });
    const filteredOptions = within(listbox).getAllByRole("option");
    expect(filteredOptions).toHaveLength(1);
    expect(filteredOptions[0].textContent).toContain("GPT-6.3 Astra");
    expect(filteredOptions[0].textContent).toContain("pie/auto/gpt-6.3-astra");
    expect(filteredOptions[0].textContent).toContain("256K");
    expect(filteredOptions[0].textContent).toContain("Reasoning");
    expect(filteredOptions[0].textContent).not.toContain("Vision");

    fireEvent.keyDown(searchInput, { key: "Escape" });
    expect((searchInput as HTMLInputElement).value).toBe("");
    expect(screen.getByRole("listbox")).toBeTruthy();

    fireEvent.keyDown(searchInput, { key: "End" });
    fireEvent.keyDown(searchInput, { key: "ArrowUp" });
    fireEvent.keyDown(searchInput, { key: "Home" });
    fireEvent.keyDown(searchInput, { key: "ArrowDown" });
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(onChange).toHaveBeenCalledWith("pie/auto/gpt-6.3-astra");
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());

    view.rerender(
      <QueryClientProvider client={query}>
        <ModelSelect aria-label="Model picker" emptyLabel="Unspecified" value="pie/auto/gpt-6.3-astra" onChange={onChange} />
      </QueryClientProvider>,
    );
    expect(trigger.textContent).toContain("GPT-6.3 Astra");
    fireEvent.click(trigger);
    const emptyOption = await screen.findByRole("option", { name: "Unspecified" });
    fireEvent.click(emptyOption);
    expect(onChange).toHaveBeenLastCalledWith("");

    fireEvent.click(trigger);
    const searchInput2 = await screen.findByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    fireEvent.keyDown(searchInput2, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  } finally {
    query.clear();
  }
});

it("preserves unknown ModelSelect value without dropping it and renders 220 models smoothly", async () => {
  const manyModels: AvailableModel[] = Array.from({ length: 220 }, (_, i) =>
    makeAvailableModel(`vendor/model-${i + 1}`, `Vendor Model ${i + 1}`),
  );
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: manyModels } },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Many models" emptyLabel="Unspecified" value="deleted/legacy-model" onChange={() => {}} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Many models" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    expect(trigger.textContent).toContain(`deleted/legacy-model${operationsControlsEnglish.notCurrentlyConfigured}`);

    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox");
    expect(listbox.className).toContain("max-h-72");
    expect(listbox.className).toContain("overflow-y-auto");
    const options = within(listbox).getAllByRole("option");
    expect(options).toHaveLength(222);
    expect(options[1].textContent).toContain(`deleted/legacy-model${operationsControlsEnglish.notCurrentlyConfigured}`);
    expect(options[50].className).toContain("[content-visibility:auto]");

    const searchInput = screen.getByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    fireEvent.change(searchInput, { target: { value: "model-219" } });
    const hits = within(listbox).getAllByRole("option");
    expect(hits).toHaveLength(1);
    expect(hits[0].textContent).toContain("Vendor Model 219");
  } finally {
    query.clear();
  }
});

it("highlights and selects the last option on End key in ModelSelect", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra"),
    makeAvailableModel("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
    makeAvailableModel("qwen3:32b", "Qwen3 32B"),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="End nav picker" emptyLabel="Unspecified" value="" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "End nav picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const searchInput = await screen.findByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    const listbox = screen.getByRole("listbox");
    const options = within(listbox).getAllByRole("option");
    expect(options).toHaveLength(4);
    expect(options[0].hasAttribute("data-highlighted")).toBe(true);
    expect(searchInput.getAttribute("aria-activedescendant")).toBe(options[0].id);

    fireEvent.keyDown(searchInput, { key: "End" });
    expect(options[3].hasAttribute("data-highlighted")).toBe(true);
    expect(options[0].hasAttribute("data-highlighted")).toBe(false);
    expect(searchInput.getAttribute("aria-activedescendant")).toBe(options[3].id);

    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("qwen3:32b");
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  } finally {
    query.clear();
  }
});

it("wraps from first to last option on ArrowUp and steps to second-to-last on a second ArrowUp in ModelSelect", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra"),
    makeAvailableModel("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
    makeAvailableModel("qwen3:32b", "Qwen3 32B"),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="ArrowUp nav picker" emptyLabel="Unspecified" value="" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "ArrowUp nav picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const searchInput = await screen.findByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    const listbox = screen.getByRole("listbox");
    const options = within(listbox).getAllByRole("option");
    expect(options).toHaveLength(4);
    expect(options[0].hasAttribute("data-highlighted")).toBe(true);
    expect(searchInput.getAttribute("aria-activedescendant")).toBe(options[0].id);

    fireEvent.keyDown(searchInput, { key: "ArrowUp" });
    expect(options[3].hasAttribute("data-highlighted")).toBe(true);
    expect(options[0].hasAttribute("data-highlighted")).toBe(false);
    expect(searchInput.getAttribute("aria-activedescendant")).toBe(options[3].id);

    fireEvent.keyDown(searchInput, { key: "ArrowUp" });
    expect(options[2].hasAttribute("data-highlighted")).toBe(true);
    expect(options[3].hasAttribute("data-highlighted")).toBe(false);
    expect(searchInput.getAttribute("aria-activedescendant")).toBe(options[2].id);

    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("anthropic/claude-opus-4.5");
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
  } finally {
    query.clear();
  }
});

it("closes popover without firing onChange when clicking the already-selected option in ModelSelect", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra"),
    makeAvailableModel("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Same value picker" emptyLabel="Unspecified" value="pie/auto/gpt-6.3-astra" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Same value picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(trigger);

    const currentOption = await screen.findByRole("option", { name: /GPT-6.3 Astra/ });
    expect(currentOption.getAttribute("aria-selected")).toBe("true");
    fireEvent.click(currentOption);

    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    expect(onChange).not.toHaveBeenCalled();
  } finally {
    query.clear();
  }
});

it("renders model vendor icons in ModelSelect trigger and option rows using model author rather than relay provider", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("anthropic/claude-opus-4.5", "Claude Opus 4.5", {
      providers: [{ providerID: "openrouter", providerName: "OpenRouter" }],
    }),
    makeAvailableModel("pie/auto/gpt-6.3-astra", "GPT-6.3 Astra", {
      providers: [{ providerID: "magpie", providerName: "Magpie" }],
    }),
    makeAvailableModel("qwen3:32b", "Qwen3 32B", {
      providers: [{ providerID: "ollama", providerName: "Ollama" }],
    }),
    makeAvailableModel("my-local-model-v1", "My Local Model", {
      providers: [{ providerID: "custom", providerName: "Custom" }],
    }),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Vendor icon picker" emptyLabel="Unspecified" value="anthropic/claude-opus-4.5" onChange={() => {}} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Vendor icon picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    const triggerIcon = trigger.querySelector("svg[data-vendor-icon='anthropic']");
    expect(triggerIcon).not.toBeNull();
    expect(triggerIcon?.getAttribute("width")).toBe("14");
    expect(triggerIcon?.getAttribute("height")).toBe("14");
    expect(trigger.querySelector("svg[data-vendor-icon='openrouter']")).toBeNull();

    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox");
    const claudeOpt = within(listbox).getByRole("option", { name: /Claude Opus 4\.5/ });
    const gptOpt = within(listbox).getByRole("option", { name: /GPT-6\.3 Astra/ });
    const qwenOpt = within(listbox).getByRole("option", { name: /Qwen3 32B/ });
    const customOpt = within(listbox).getByRole("option", { name: /My Local Model/ });

    const claudeOptIcon = claudeOpt.querySelector("svg[data-vendor-icon='anthropic']");
    expect(claudeOptIcon).not.toBeNull();
    expect(claudeOptIcon?.getAttribute("width")).toBe("14");
    expect(claudeOptIcon?.getAttribute("height")).toBe("14");
    expect(gptOpt.querySelector("svg[data-vendor-icon='openai']")).not.toBeNull();
    expect(qwenOpt.querySelector("svg[data-vendor-icon='alibaba']")).not.toBeNull();
    expect(customOpt.querySelector("svg[data-vendor-icon]")).toBeNull();
    const customFallbackIcon = customOpt.querySelector("svg[data-vendor-fallback='model']");
    expect(customFallbackIcon).not.toBeNull();
    expect(customFallbackIcon?.getAttribute("width")).toBe("14");
    expect(customFallbackIcon?.getAttribute("height")).toBe("14");
    expect(customFallbackIcon?.classList.contains("lucide-sparkles")).toBe(true);
    expect(customFallbackIcon?.classList.contains("lucide-server")).toBe(false);
  } finally {
    query.clear();
  }
});

it("splits multi-provider models in ModelSelect with provider prefix, provider-specific badges, and legacy bare-ID compatibility", async () => {
  const anthropicInfo = {
    id: "claude-sonnet-4.5",
    name: "Claude Sonnet 4.5",
    kind: "llm" as const,
    contextWindow: 200000,
    maxOutputTokens: 16384,
    thinking: true,
    reasoningLevels: [] as string[],
    fast: false,
    inputModalities: ["text", "image"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
  };
  const openrouterInfo = {
    ...anthropicInfo,
    contextWindow: 1000000,
    thinking: false,
    inputModalities: ["text"],
  };
  const catalogModels: AvailableModel[] = [
    {
      info: anthropicInfo,
      providers: [
        { providerID: "anthropic", providerName: "Anthropic", disabled: false, weight: 1, info: anthropicInfo },
        { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: openrouterInfo },
      ],
    },
    makeAvailableModel("gpt-5-mini", "GPT-5 Mini", {
      contextWindow: 128000,
      providers: [{ providerID: "openai", providerName: "OpenAI" }],
    }),
  ];

  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Multi-provider picker" emptyLabel="Unspecified" value="claude-sonnet-4.5" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Multi-provider picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    expect(trigger.textContent).toContain("Claude Sonnet 4.5");
    expect(trigger.textContent).not.toContain(operationsControlsEnglish.notCurrentlyConfigured);

    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox");
    const anthropicOpt = within(listbox).getByRole("option", { name: /Anthropic \/ Claude Sonnet 4\.5/ });
    const openrouterOpt = within(listbox).getByRole("option", { name: /OpenRouter \/ Claude Sonnet 4\.5/ });
    const gptOpt = within(listbox).getByRole("option", { name: /GPT-5 Mini/ });

    expect(anthropicOpt.textContent).toContain("anthropic/claude-sonnet-4.5");
    expect(anthropicOpt.textContent).toContain("200K");
    expect(anthropicOpt.textContent).toContain("Reasoning");
    expect(anthropicOpt.querySelector("svg[data-vendor-icon='anthropic']")).not.toBeNull();

    expect(openrouterOpt.textContent).toContain("openrouter/claude-sonnet-4.5");
    expect(openrouterOpt.textContent).toContain("1M");
    expect(openrouterOpt.textContent).not.toContain("Reasoning");
    expect(openrouterOpt.querySelector("svg[data-vendor-icon='anthropic']")).not.toBeNull();

    expect(gptOpt.textContent).not.toContain("OpenAI /");
    expect(gptOpt.textContent).toContain("gpt-5-mini");

    fireEvent.click(openrouterOpt);
    expect(onChange).toHaveBeenCalledWith("openrouter/claude-sonnet-4.5");

    view.rerender(
      <QueryClientProvider client={query}>
        <ModelSelect aria-label="Multi-provider picker" emptyLabel="Unspecified" value="openrouter/claude-sonnet-4.5" onChange={onChange} />
      </QueryClientProvider>,
    );
    expect(trigger.textContent).toContain("OpenRouter / Claude Sonnet 4.5");
    expect(trigger.querySelector("svg[data-vendor-icon='anthropic']")).not.toBeNull();
  } finally {
    query.clear();
  }
});

it("M1: blocks click and Enter selection on colliding multi-provider rows while keeping literal provider/model selectable and bare default unpinned", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("m", "Model M", {
      providers: [
        { providerID: "a", providerName: "Provider A" },
        { providerID: "b", providerName: "Provider B" },
      ],
    }),
    makeAvailableModel("a/m", "Literal A/M", {
      providers: [{ providerID: "b", providerName: "Provider B" }],
    }),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Collision picker" emptyLabel="Unspecified" value="m" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Collision picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    expect(trigger.textContent).toContain("Model M");
    expect(trigger.textContent).not.toContain("Provider A /");

    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox");
    const collisionOpt = within(listbox).getByRole("option", { name: /Provider A \/ Model M/ });
    expect(collisionOpt.getAttribute("aria-disabled")).toBe("true");
    expect(collisionOpt.getAttribute("aria-selected")).toBe("false");

    fireEvent.click(collisionOpt);
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.getByRole("listbox")).toBeTruthy();

    const searchInput = screen.getByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
    fireEvent.mouseEnter(collisionOpt);
    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(onChange).not.toHaveBeenCalled();
    expect(screen.getByRole("listbox")).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "Provider A / Model M" } });
    const searchedCollision = within(listbox).getByRole("option", { name: /Provider A \/ Model M/ });
    expect(searchedCollision.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(searchedCollision);
    expect(onChange).not.toHaveBeenCalled();
    fireEvent.change(searchInput, { target: { value: "" } });

    const literalOpt = within(listbox).getByRole("option", { name: /Literal A\/M/ });
    expect(literalOpt.getAttribute("aria-disabled")).not.toBe("true");
    fireEvent.click(literalOpt);
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("a/m");
  } finally {
    query.clear();
  }
});

it("M2: recognizes valid providerID/rawModelID after multi-provider shrinks to single provider without marking unconfigured, and rejects deleted provider", async () => {
  let catalogModels: AvailableModel[] = [
    makeAvailableModel("org/m", "Org Model M", {
      providers: [{ providerID: "b", providerName: "Provider B" }],
    }),
  ];
  vi.spyOn(client, "GET").mockImplementation((async () => ({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  })) as never);

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Shrunk picker" emptyLabel="Unspecified" value="b/org/m" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Shrunk picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));
    expect(trigger.textContent).toContain("Org Model M");
    expect(trigger.textContent).not.toContain(operationsControlsEnglish.notCurrentlyConfigured);

    fireEvent.click(trigger);
    const listbox = await screen.findByRole("listbox");
    const bOpt = within(listbox).getByRole("option", { name: /Org Model M/ });
    expect(bOpt.getAttribute("aria-selected")).toBe("true");
    fireEvent.click(bOpt);
    expect(onChange).not.toHaveBeenCalled();

    catalogModels = [
      makeAvailableModel("org/m", "Org Model M", {
        providers: [{ providerID: "a", providerName: "Provider A" }],
      }),
    ];
    await query.invalidateQueries();
    view.rerender(
      <QueryClientProvider client={query}>
        <ModelSelect aria-label="Shrunk picker" emptyLabel="Unspecified" value="b/org/m" onChange={onChange} />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(trigger.textContent).toContain(`b/org/m${operationsControlsEnglish.notCurrentlyConfigured}`);
    });
  } finally {
    query.clear();
  }
});

it("resets search query and aligns active option when ModelSelect reopens during Popover exit animation", async () => {
  const catalogModels: AvailableModel[] = [
    makeAvailableModel("gpt-5", "GPT-5"),
    makeAvailableModel("claude", "Claude"),
  ];
  vi.spyOn(client, "GET").mockResolvedValue({
    data: { code: "ok", data: { items: catalogModels } },
    response: new Response(null),
  } as never);

  const origGetComputedStyle = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((elt, pseudoElt) => {
    const base = origGetComputedStyle(elt, pseudoElt);
    if (elt instanceof HTMLElement && elt.className.includes("animate-out")) {
      return new Proxy(base, {
        get(target, prop) {
          if (prop === "animationName") {
            return elt.getAttribute("data-state") === "closed" ? "exit" : "enter";
          }
          const value = Reflect.get(target, prop, target);
          return typeof value === "function" ? value.bind(target) : value;
        },
      });
    }
    return base;
  });

  const onChange = vi.fn();
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={query}>
      <ModelSelect aria-label="Reopen animation picker" value="gpt-5" onChange={onChange} />
    </QueryClientProvider>,
  );

  try {
    const trigger = screen.getByRole("combobox", { name: "Reopen animation picker" });
    await waitFor(() => expect((trigger as HTMLButtonElement).disabled).toBe(false));

    fireEvent.click(trigger);
    const searchInput = (await screen.findByPlaceholderText(
      operationsControlsEnglish.searchIdsOrNames,
    )) as HTMLInputElement;
    fireEvent.change(searchInput, { target: { value: "gpt" } });
    expect(within(screen.getByRole("listbox")).getAllByRole("option")).toHaveLength(1);

    fireEvent.keyDown(searchInput, { key: "Enter" });
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(searchInput.isConnected).toBe(true);

    fireEvent.pointerDown(trigger);
    fireEvent.mouseDown(trigger);
    fireEvent.mouseUp(trigger);
    fireEvent.click(trigger);

    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const reopenedInput = screen.getByPlaceholderText(
      operationsControlsEnglish.searchIdsOrNames,
    ) as HTMLInputElement;
    expect(reopenedInput).toBe(searchInput);
    expect(reopenedInput.value).toBe("");

    const listbox = screen.getByRole("listbox");
    const options = within(listbox).getAllByRole("option");
    expect(options).toHaveLength(3);
    expect(options[1].textContent).toContain("GPT-5");
    expect(options[1].getAttribute("aria-selected")).toBe("true");
    expect(options[1].hasAttribute("data-highlighted")).toBe(true);
    expect(reopenedInput.getAttribute("aria-activedescendant")).toBe(options[1].id);

    fireEvent.keyDown(reopenedInput, { key: "Enter" });
    expect(onChange).not.toHaveBeenCalled();
  } finally {
    query.clear();
  }
});
