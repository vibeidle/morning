// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { AvailableModel, Schemas } from "./api";
import { expandAvailableModels, groupTilePresets, hasExecutableLLMCandidate, matchExpandedModel, matchProviderPreset } from "./models";

function makeInfo(
  id: string,
  name: string,
  overrides: Partial<Schemas["http.ModelInfoResp"]> = {},
): Schemas["http.ModelInfoResp"] {
  return {
    id,
    name,
    kind: "llm",
    contextWindow: 128000,
    maxOutputTokens: 16384,
    thinking: false,
    reasoningLevels: [],
    fast: false,
    inputModalities: ["text"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
    ...overrides,
  };
}

describe("expandAvailableModels", () => {
  it("keeps single-provider models unprefixed without regressions", () => {
    const info = makeInfo("gpt-5-mini", "GPT-5 Mini", { contextWindow: 128000, thinking: true });
    const models: AvailableModel[] = [
      {
        info,
        providers: [
          { providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info },
        ],
      },
    ];

    const expanded = expandAvailableModels(models);
    expect(expanded).toHaveLength(1);
    expect(expanded[0]).toMatchObject({
      id: "gpt-5-mini",
      rawModelID: "gpt-5-mini",
      providerID: "openai",
      providerName: "OpenAI",
      providerDisabled: false,
      providerWeight: 1,
      isMultiProvider: false,
      displayName: "GPT-5 Mini",
      prefixedName: "GPT-5 Mini",
      info,
    });
  });

  it("splits multi-provider models into separate prefixed entries with provider-specific capabilities and deterministic order", () => {
    const aggInfo = makeInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", { contextWindow: 200000, thinking: true });
    const anthropicInfo = makeInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", {
      contextWindow: 200000,
      thinking: true,
      inputModalities: ["text", "image"],
    });
    const openrouterInfo = makeInfo("claude-sonnet-4.5", "Claude Sonnet 4.5", {
      contextWindow: 1000000,
      thinking: false,
      inputModalities: ["text"],
    });

    const models: AvailableModel[] = [
      {
        info: makeInfo("gpt-5-mini", "GPT-5 Mini"),
        providers: [
          { providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info: makeInfo("gpt-5-mini", "GPT-5 Mini") },
        ],
      },
      {
        info: aggInfo,
        providers: [
          { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 2, info: openrouterInfo },
          { providerID: "anthropic", providerName: "Anthropic", disabled: false, weight: 1, info: anthropicInfo },
        ],
      },
    ];

    const expanded = expandAvailableModels(models);
    expect(expanded.map((e) => e.id)).toEqual([
      "anthropic/claude-sonnet-4.5",
      "openrouter/claude-sonnet-4.5",
      "gpt-5-mini",
    ]);

    expect(expanded[0]).toMatchObject({
      id: "anthropic/claude-sonnet-4.5",
      rawModelID: "claude-sonnet-4.5",
      providerID: "anthropic",
      providerName: "Anthropic",
      providerDisabled: false,
      providerWeight: 1,
      isMultiProvider: true,
      displayName: "Claude Sonnet 4.5",
      prefixedName: "Anthropic / Claude Sonnet 4.5",
      info: anthropicInfo,
    });

    expect(expanded[1]).toMatchObject({
      id: "openrouter/claude-sonnet-4.5",
      rawModelID: "claude-sonnet-4.5",
      providerID: "openrouter",
      providerName: "OpenRouter",
      providerDisabled: false,
      providerWeight: 2,
      isMultiProvider: true,
      displayName: "Claude Sonnet 4.5",
      prefixedName: "OpenRouter / Claude Sonnet 4.5",
      info: openrouterInfo,
    });
  });

  it("handles empty providers array and marks colliding multi-provider rows non-routable instead of falling back to bare ID or synthesizing :/:", () => {
    const bareInfo = makeInfo("claude-sonnet-4.5", "Claude Sonnet 4.5");
    const literalAInfo = makeInfo("anthropic/claude-sonnet-4.5", "Anthropic Claude Sonnet 4.5");
    const literalBInfo = makeInfo("openrouter/claude-sonnet-4.5", "OpenRouter Claude Sonnet 4.5");
    const orphanInfo = makeInfo("orphan-model", "Orphan Model");

    const models: AvailableModel[] = [
      {
        info: bareInfo,
        providers: [
          { providerID: "anthropic", providerName: "Anthropic", disabled: false, weight: 1, info: bareInfo },
          { providerID: "openrouter", providerName: "OpenRouter", disabled: true, weight: 0, info: bareInfo },
        ],
      },
      {
        info: literalAInfo,
        providers: [
          { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: literalAInfo },
        ],
      },
      {
        info: literalBInfo,
        providers: [
          { providerID: "openrouter", providerName: "OpenRouter", disabled: false, weight: 1, info: literalBInfo },
        ],
      },
      {
        info: orphanInfo,
        providers: [],
      },
    ];

    const expanded = expandAvailableModels(models);
    expect(expanded).toHaveLength(5);
    const keys = expanded.map((e) => e.key);
    expect(new Set(keys).size).toBe(5);

    const literalA = expanded.find((e) => e.rawModelID === "anthropic/claude-sonnet-4.5")!;
    expect(literalA).toMatchObject({ id: "anthropic/claude-sonnet-4.5", routable: true });

    const literalB = expanded.find((e) => e.rawModelID === "openrouter/claude-sonnet-4.5")!;
    expect(literalB).toMatchObject({ id: "openrouter/claude-sonnet-4.5", routable: true });

    const anthropicSplit = expanded.find((e) => e.rawModelID === "claude-sonnet-4.5" && e.providerID === "anthropic")!;
    expect(anthropicSplit.routable).toBe(false);
    expect(anthropicSplit.id).toBe("");

    const openrouterSplit = expanded.find((e) => e.rawModelID === "claude-sonnet-4.5" && e.providerID === "openrouter")!;
    expect(openrouterSplit.routable).toBe(false);
    expect(openrouterSplit.id).toBe("");
    expect(openrouterSplit.providerDisabled).toBe(true);
    expect(openrouterSplit.providerWeight).toBe(0);

    const orphanEntry = expanded.find((e) => e.rawModelID === "orphan-model")!;
    expect(orphanEntry).toMatchObject({
      id: "orphan-model",
      routable: true,
      providerID: "",
      providerName: "",
      providerDisabled: false,
      providerWeight: 0,
      isMultiProvider: false,
    });
  });
});

describe("matchExpandedModel", () => {
  it("matches qualified providerID/rawModelID after multi-provider shrinks to single provider and rejects other providers (including slash-bearing model IDs)", () => {
    const infoSimple = makeInfo("m", "Model M");
    const infoSlash = makeInfo("org/m", "Org Model M");

    const onlyB = expandAvailableModels([
      {
        info: infoSimple,
        providers: [{ providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: infoSimple }],
      },
      {
        info: infoSlash,
        providers: [{ providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: infoSlash }],
      },
    ]);

    const matchedSimple = matchExpandedModel(onlyB, "b/m");
    expect(matchedSimple?.kind).toBe("entry");
    if (matchedSimple?.kind === "entry") {
      expect(matchedSimple.entry.providerID).toBe("b");
      expect(matchedSimple.entry.rawModelID).toBe("m");
    }

    const matchedSlash = matchExpandedModel(onlyB, "b/org/m");
    expect(matchedSlash?.kind).toBe("entry");
    if (matchedSlash?.kind === "entry") {
      expect(matchedSlash.entry.providerID).toBe("b");
      expect(matchedSlash.entry.rawModelID).toBe("org/m");
    }

    const onlyA = expandAvailableModels([
      {
        info: infoSimple,
        providers: [{ providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: infoSimple }],
      },
      {
        info: infoSlash,
        providers: [{ providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: infoSlash }],
      },
    ]);
    expect(matchExpandedModel(onlyA, "b/m")).toBeUndefined();
    expect(matchExpandedModel(onlyA, "b/org/m")).toBeUndefined();
  });

  it("prefers exact literal model IDs over colliding multi-provider rows and keeps bare multi-provider defaults as legacy-bare", () => {
    const bareInfo = makeInfo("m", "Model M");
    const literalInfo = makeInfo("a/m", "Literal A/M");
    const entries = expandAvailableModels([
      {
        info: bareInfo,
        providers: [
          { providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: bareInfo },
          { providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: bareInfo },
        ],
      },
      {
        info: literalInfo,
        providers: [{ providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: literalInfo }],
      },
    ]);

    const exactLiteral = matchExpandedModel(entries, "a/m");
    expect(exactLiteral?.kind).toBe("entry");
    if (exactLiteral?.kind === "entry") {
      expect(exactLiteral.entry.rawModelID).toBe("a/m");
      expect(exactLiteral.entry.providerID).toBe("b");
    }

    const bareMatch = matchExpandedModel(entries, "m");
    expect(bareMatch?.kind).toBe("legacy-bare");
    if (bareMatch?.kind === "legacy-bare") {
      expect(bareMatch.entries).toHaveLength(2);
    }

    const bQualified = matchExpandedModel(entries, "b/m");
    expect(bQualified?.kind).toBe("entry");
    if (bQualified?.kind === "entry") {
      expect(bQualified.entry.providerID).toBe("b");
      expect(bQualified.entry.rawModelID).toBe("m");
    }
  });
});

describe("hasExecutableLLMCandidate", () => {
  it("matches exact literal IDs first, rejects decision models, and enforces executable routes", () => {
    const literalProviders = [
      { id: "openai", protocol: "openai-responses", disabled: false, weight: 1, models: [{ modelID: "openai/gpt-5-mini" }] },
    ];
    expect(hasExecutableLLMCandidate(literalProviders, "openai/gpt-5-mini")).toBe(true);
    expect(hasExecutableLLMCandidate([{ ...literalProviders[0], models: [] }], "openai/gpt-5-mini")).toBe(false);

    const decisionOnly = [
      { id: "sys1", protocol: "systemone", disabled: false, weight: 1, models: [{ modelID: "m", kind: "decision" as const }] },
    ];
    expect(hasExecutableLLMCandidate(decisionOnly, "m")).toBe(false);

    expect(
      hasExecutableLLMCandidate(
        [
          { id: "a", protocol: "openai-responses", disabled: false, weight: 0, models: [{ modelID: "m" }] },
          { id: "b", protocol: "openai-responses", disabled: true, weight: 1, models: [{ modelID: "m" }] },
        ],
        "m",
      ),
    ).toBe(false);

    expect(
      hasExecutableLLMCandidate(
        [
          { id: "a", protocol: "openai-responses", disabled: false, weight: 1, models: [] },
          { id: "b", protocol: "anthropic-messages", disabled: false, weight: 1, models: [{ modelID: "m" }] },
          { id: "sys1", protocol: "systemone", disabled: false, weight: 1, models: [{ modelID: "m", kind: "decision" as const }] },
        ],
        "m",
      ),
    ).toBe(true);

    expect(
      hasExecutableLLMCandidate(
        [{ id: "b", protocol: "openai-completions", disabled: false, weight: 1, models: [{ modelID: "org/m" }] }],
        "b/org/m",
      ),
    ).toBe(true);
    expect(
      hasExecutableLLMCandidate(
        [{ id: "a", protocol: "openai-completions", disabled: false, weight: 1, models: [{ modelID: "org/m" }] }],
        "b/org/m",
      ),
    ).toBe(false);
  });
});

describe("groupTilePresets and matchProviderPreset", () => {
  const samplePresets: Schemas["http.ModelPresetResp"][] = [
    { id: "magpie", name: "Magpie", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:3425/v1"], keyRequired: false, canListModels: true, compat: {} },
    { id: "ollama", name: "Ollama", protocol: "openai-completions", baseURLs: ["http://127.0.0.1:11434/v1"], keyRequired: false, canListModels: true, compat: {} },
    { id: "openrouter", name: "OpenRouter", protocol: "openai-completions", baseURLs: ["https://openrouter.ai/api/v1"], keyRequired: true, canListModels: true, compat: {} },
    { id: "new-api", name: "New API", protocol: "openai-completions", baseURLs: [], keyRequired: true, canListModels: true, compat: {} },
    { id: "openai", name: "OpenAI", protocol: "openai-responses", baseURLs: ["https://api.openai.com/v1"], keyRequired: true, canListModels: true, compat: {} },
    { id: "anthropic", name: "Anthropic", protocol: "anthropic-messages", baseURLs: ["https://api.anthropic.com/v1"], keyRequired: true, canListModels: true, compat: {} },
    { id: "custom-completions", name: "Custom OpenAI", protocol: "openai-completions", baseURLs: [], keyRequired: false, canListModels: true, compat: {} },
  ];

  it("places Local first, merges OpenRouter into Cloud providers, and removes relays & new-api", () => {
    const groups = groupTilePresets(samplePresets);
    expect(groups.map((g) => g.key)).toEqual(["local", "vendors"]);
    expect(groups[0].items.map((p) => p.id)).toEqual(["magpie", "ollama"]);
    expect(groups[1].items.map((p) => p.id)).toEqual(["openai", "anthropic", "openrouter"]);
    expect(groups.flatMap((g) => g.items).some((p) => p.id === "new-api" || p.id.startsWith("custom-"))).toBe(false);
  });

  it("matches presets by name, ID, and aliases (e.g. claude -> Anthropic)", () => {
    const anthropic = samplePresets.find((p) => p.id === "anthropic")!;
    expect(matchProviderPreset(anthropic, "claude", "Anthropic")).toBe(true);
    expect(matchProviderPreset(anthropic, "anthropic", "Anthropic")).toBe(true);
    expect(matchProviderPreset(anthropic, "gpt", "Anthropic")).toBe(false);
  });
});
