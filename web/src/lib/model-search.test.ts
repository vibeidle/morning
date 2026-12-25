// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import {
  groupModels,
  inferModelMaker,
  modelSearchTokens,
  normalizeModelSearchText,
  searchModels,
  type ModelSearchItem,
} from "./model-search";
import { findCatalogInfo, inferModelCapabilities, isValidModelID } from "./models";

describe("normalizeModelSearchText & modelSearchTokens", () => {
  it("normalizes NFKC, trims, lowercases, collapses whitespace, and preserves / : . @ - _", () => {
    expect(normalizeModelSearchText("  Pie/Auto/GPT-6.3-Astra  ")).toBe("pie/auto/gpt-6.3-astra");
    expect(normalizeModelSearchText("  Qwen3:32b\t\n  @2025_05  ")).toBe("qwen3:32b @2025_05");
    expect(normalizeModelSearchText("ＧＰＴ－５．２／ａｕｔｏ")).toBe("gpt-5.2/auto");
    expect(modelSearchTokens("   ")).toEqual([]);
    expect(modelSearchTokens("gpt  6.3  pie/auto")).toEqual(["gpt", "6.3", "pie/auto"]);
  });
});

describe("inferModelMaker & groupModels", () => {
  it("infers makers across bare, prefixed, and colon-tagged IDs and puts unknown in Other last", () => {
    expect(inferModelMaker("gpt-6.3-astra", "GPT-6.3 Astra")).toBe("OpenAI");
    expect(inferModelMaker("pie/auto/gpt-6.3-astra")).toBe("OpenAI");
    expect(inferModelMaker("anthropic/claude-opus-4.5", "Claude Opus 4.5")).toBe("Anthropic");
    expect(inferModelMaker("pie/auto/claude-opus-4.5")).toBe("Anthropic");
    expect(inferModelMaker("gemini-2.5-pro")).toBe("Google");
    expect(inferModelMaker("deepseek-r1")).toBe("DeepSeek");
    expect(inferModelMaker("qwen3:32b")).toBe("Qwen");
    expect(inferModelMaker("meta-llama/llama-3.3-70b-instruct:free")).toBe("Meta");
    expect(inferModelMaker("x-ai/grok-3")).toBe("xAI");
    expect(inferModelMaker("mistral-large")).toBe("Mistral");
    expect(inferModelMaker("my-internal-model")).toBe("");

    const items = [
      { id: "custom-model", name: "Custom Model" },
      { id: "qwen3:32b", name: "Qwen3 32B" },
      { id: "anthropic/claude-opus-4.5", name: "Claude Opus 4.5" },
      { id: "openai/gpt-5.2", name: "GPT-5.2" },
    ];
    const groups = groupModels(items, (m) => ({ id: m.id, name: m.name }), { otherLabel: "其他" });
    expect(groups.map((g) => g.label)).toEqual(["OpenAI", "Anthropic", "Qwen", "其他"]);
    expect(groups.at(-1)?.items.map((m) => m.id)).toEqual(["custom-model"]);
  });
});

describe("searchModels", () => {
  const sample: ModelSearchItem[] = [
    {
      id: "pie/auto/gpt-6.3-astra",
      name: "GPT-6.3 Astra",
      upstreamModelID: "pie/auto/gpt-6.3-astra",
      providerIDs: ["magpie"],
      providerNames: ["Magpie"],
    },
    {
      id: "anthropic/claude-opus-4.5",
      name: "Claude Opus 4.5",
      upstreamModelID: "anthropic/claude-opus-4.5",
      providerIDs: ["openrouter"],
      providerNames: ["OpenRouter"],
    },
    {
      id: "claude-sonnet-4.5",
      name: "Claude Sonnet 4.5",
      upstreamModelID: "anthropic/claude-sonnet-4.5",
      providerIDs: ["openai-relay"],
      providerNames: ["OpenAI Relay"],
    },
    {
      id: "qwen3:32b",
      name: "Qwen3 32B",
      upstreamModelID: "qwen3:32b",
      providerIDs: ["ollama"],
      providerNames: ["Ollama"],
    },
    {
      id: "gpt-4.1",
      name: "GPT-4.1",
      providerIDs: ["openai"],
      providerNames: ["OpenAI"],
    },
    {
      id: "gpt-4.10",
      name: "GPT-4.10",
      providerIDs: ["openai"],
      providerNames: ["OpenAI"],
    },
    {
      id: "gpt-4.2",
      name: "GPT-4.2",
      providerIDs: ["openai"],
      providerNames: ["OpenAI"],
    },
  ];

  it("matches multi-word AND queries across id, name, upstream ID, provider names, and maker", () => {
    expect(searchModels(sample, (x) => x, "gpt 6.3").map((x) => x.id)).toEqual(["pie/auto/gpt-6.3-astra"]);
    expect(searchModels(sample, (x) => x, "pie/auto").map((x) => x.id)).toEqual(["pie/auto/gpt-6.3-astra"]);
    expect(searchModels(sample, (x) => x, "claude opus").map((x) => x.id)).toEqual(["anthropic/claude-opus-4.5"]);
    expect(searchModels(sample, (x) => x, "openai sonnet").map((x) => x.id)).toEqual(["claude-sonnet-4.5"]);
    expect(searchModels(sample, (x) => x, "qwen3:32b").map((x) => x.id)).toEqual(["qwen3:32b"]);
    expect(searchModels(sample, (x) => x, "ollama qwen").map((x) => x.id)).toEqual(["qwen3:32b"]);
    expect(searchModels(sample, (x) => x, "gpt sonnet")).toEqual([]);
  });

  it("ranks exact ID > exact Name > ID prefix > Name prefix > ID contains > Name contains > upstream > provider/maker", () => {
    const rankSample: ModelSearchItem[] = [
      { id: "provider-hit", name: "Gamma", providerNames: ["Alpha Cloud"] },
      { id: "upstream-hit", name: "Delta", upstreamModelID: "vendor/alpha-v1" },
      { id: "x-name-contains", name: "Super Alpha Model" },
      { id: "x-id-contains", name: "Beta", upstreamModelID: "other" },
      { id: "my-alpha-id", name: "Omega" },
      { id: "z-name-prefix", name: "Alpha Pro" },
      { id: "alpha-mini", name: "Mini" },
      { id: "exact-name-id", name: "Alpha" },
      { id: "alpha", name: "Exact ID Model" },
    ];
    const ranked = searchModels(rankSample, (x) => x, "alpha").map((x) => x.id);
    expect(ranked).toEqual([
      "alpha",
      "exact-name-id",
      "alpha-mini",
      "z-name-prefix",
      "my-alpha-id",
      "x-name-contains",
      "upstream-hit",
      "provider-hit",
    ]);
  });

  it("pins selectedID on empty query and on matching query, and uses numeric-aware stable ordering", () => {
    const emptyPinned = searchModels(sample, (x) => x, "", "qwen3:32b").map((x) => x.id);
    expect(emptyPinned[0]).toBe("qwen3:32b");
    const gptIds = emptyPinned.filter((id) => id.startsWith("gpt-4."));
    expect(gptIds).toEqual(["gpt-4.1", "gpt-4.2", "gpt-4.10"]);

    const matchPinned = searchModels(sample, (x) => x, "gpt", "gpt-4.10").map((x) => x.id);
    expect(matchPinned[0]).toBe("gpt-4.10");

    const nonMatchSelected = searchModels(sample, (x) => x, "qwen", "gpt-4.10").map((x) => x.id);
    expect(nonMatchSelected).toEqual(["qwen3:32b"]);
  });
});

describe("isValidModelID (parity with backend llm.ValidModelID)", () => {
  it("accepts valid ASCII model IDs including /, :, @, ., _, -", () => {
    for (const valid of [
      "gpt-5.2",
      "custom-v1",
      "pie/auto/gpt-6.3-astra",
      "anthropic/claude-opus-4.5",
      "openai/gpt-5.2",
      "qwen3:32b",
      "meta-llama/llama-3.3-70b-instruct:free",
      "gemini-2.5-pro@2025-05",
      "a_b.c-d/e:f@g",
    ]) {
      expect(isValidModelID(valid), `expected ${valid} to be valid`).toBe(true);
    }
  });

  it("rejects empty, whitespace/control, leading/trailing/double slashes, . or .. segments, and forbidden chars", () => {
    for (const invalid of [
      "",
      " ",
      "bad model",
      "bad\tmodel",
      "bad\nmodel",
      "/leading",
      "trailing/",
      "/",
      "a//b",
      ".",
      "..",
      "a/./b",
      "a/../b",
      "./a",
      "a/..",
      "bad*model",
      "bad\\model",
      "bad?model",
      "bad#model",
      "bad%model",
      "模型-1",
    ]) {
      expect(isValidModelID(invalid), `expected ${JSON.stringify(invalid)} to be invalid`).toBe(false);
    }
  });
});

describe("findCatalogInfo & inferModelCapabilities for prefixed upstream IDs", () => {
  const catalog = [
    {
      id: "claude-opus-4.5",
      name: "Claude Opus 4.5",
      kind: "llm" as const,
      contextWindow: 200000,
      maxOutputTokens: 32000,
      thinking: true,
      reasoningLevels: [] as string[],
      fast: false,
      inputModalities: ["text", "image"],
      streaming: true,
      toolCalling: true,
      structuredOutput: true,
      assumed: [],
    },
  ];
  const catalogByID = new Map(catalog.map((c) => [c.id, c]));

  it("matches prefixed and dated IDs back to built-in catalog metadata", () => {
    expect(findCatalogInfo(catalogByID, "anthropic/claude-opus-4.5")?.name).toBe("Claude Opus 4.5");
    expect(findCatalogInfo(catalogByID, "pie/auto/claude-opus-4.5")?.name).toBe("Claude Opus 4.5");
    expect(findCatalogInfo(catalogByID, "anthropic/claude-opus-4-5-20251101")?.name).toBe("Claude Opus 4.5");

    const caps = inferModelCapabilities(
      { modelID: "pie/auto/claude-opus-4.5" },
      findCatalogInfo(catalogByID, "pie/auto/claude-opus-4.5"),
      undefined,
      "openai-completions",
    );
    expect(caps.name).toBe("Claude Opus 4.5");
    expect(caps.contextWindow).toBe(200000);
    expect(caps.thinking).toBe(true);
    expect(caps.inputModalities).toEqual(["text", "image"]);
  });

  it("caches the lowercase catalog index per catalogByID map instance", () => {
    const freshCatalogByID = new Map(catalog.map((c) => [c.id, c]));
    const iterSpy = vi.spyOn(freshCatalogByID, Symbol.iterator);

    expect(findCatalogInfo(freshCatalogByID, "anthropic/claude-opus-4.5")?.name).toBe("Claude Opus 4.5");
    expect(findCatalogInfo(freshCatalogByID, "pie/auto/claude-opus-4.5")?.name).toBe("Claude Opus 4.5");
    expect(findCatalogInfo(freshCatalogByID, "unknown/model")).toBeUndefined();
    expect(iterSpy).toHaveBeenCalledTimes(1);
    iterSpy.mockRestore();

    const secondCatalogByID = new Map([
      [
        "gpt-5.2",
        {
          ...catalog[0],
          id: "gpt-5.2",
          name: "GPT-5.2",
        },
      ],
    ]);
    expect(findCatalogInfo(secondCatalogByID, "openai/gpt-5.2")?.name).toBe("GPT-5.2");
  });
});
