import { describe, expect, it } from "vitest";
import type { ModelProvider } from "./api";
import {
  IMPORT_AUTO_SELECT_LIMIT,
  applyModelCapabilityOverride,
  buildCreateProviderModels,
  buildDiscoveryRefreshPayload,
  buildProviderUpdatePayload,
  createImportDraft,
  createProviderEditDraft,
  reduceImportDraft,
  reduceProviderEditDraft,
  selectProviderEditSummary,
  type DiscoveredModel,
  type ImportDraftInput,
  type ModelInfo,
  type ProviderModel,
} from "./provider-draft";

function makeModelInfo(id: string, name = id, overrides: Partial<ModelInfo> = {}): ModelInfo {
  return {
    id,
    name,
    kind: "llm",
    contextWindow: 128000,
    maxOutputTokens: 8192,
    thinking: false,
    fast: false,
    toolCalling: true,
    streaming: true,
    structuredOutput: true,
    inputModalities: ["text"],
    reasoningLevels: [],
    assumed: [],
    ...overrides,
  };
}

function makeDiscovered(
  modelID: string,
  opts: {
    upstreamModelID?: string;
    model?: Partial<ProviderModel>;
    info?: Partial<ModelInfo>;
    status?: "new" | "existing";
  } = {},
): DiscoveredModel {
  const upstreamModelID = opts.upstreamModelID ?? modelID;
  return {
    upstreamModelID,
    status: opts.status ?? "new",
    known: true,
    model: {
      modelID,
      contextWindow: 128000,
      ...opts.model,
    },
    info: makeModelInfo(modelID, modelID, opts.info),
  };
}

function makeProvider(overrides: Partial<ModelProvider> = {}): ModelProvider {
  return {
    id: "openai",
    name: "OpenAI",
    preset: "openai",
    protocol: "openai-responses",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-o********1234",
    compat: {},
    disabled: false,
    weight: 1,
    headers: [{ name: "X-Trace", value: "keep-me" }],
    models: [{ modelID: "gpt-6-astra", contextWindow: 128000 }],
    source: "",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function makeImportInput(count: number, overrides: Partial<ImportDraftInput> = {}): ImportDraftInput {
  return {
    source: { kind: "preset", presetID: "openai" },
    presetID: "openai",
    protocol: "openai-responses",
    name: "OpenAI",
    baseURL: "https://api.openai.com/v1",
    apiKey: "sk-test-key",
    discoveredItems: Array.from({ length: count }, (_, i) => makeDiscovered(`m-${i + 1}`)),
    ...overrides,
  };
}

describe("ImportDraft (AddProviderPanel Step 2)", () => {
  it("auto-selects all when 1 <= discovered <= 8, and selects none when 0 or > 8", () => {
    const empty = createImportDraft(makeImportInput(0));
    expect(empty.selectedIDs.size).toBe(0);
    expect(buildCreateProviderModels(empty)).toEqual([]);

    const exactLimit = createImportDraft(makeImportInput(IMPORT_AUTO_SELECT_LIMIT));
    expect(exactLimit.selectedIDs.size).toBe(IMPORT_AUTO_SELECT_LIMIT);
    expect(buildCreateProviderModels(exactLimit).map((m) => m.modelID)).toEqual([
      "m-1",
      "m-2",
      "m-3",
      "m-4",
      "m-5",
      "m-6",
      "m-7",
      "m-8",
    ]);

    const aboveLimit = createImportDraft(makeImportInput(IMPORT_AUTO_SELECT_LIMIT + 1));
    expect(aboveLimit.selectedIDs.size).toBe(0);
    expect(buildCreateProviderModels(aboveLimit)).toEqual([]);
  });

  it("reconciles by preserving selection, search, and viewTab only when (presetID, baseURL, modelID sequence) matches", () => {
    let draft = reduceImportDraft(null, { type: "reconcile", next: makeImportInput(4) });
    draft = reduceImportDraft(draft, { type: "toggle", modelID: "m-2", enabled: false });
    draft = reduceImportDraft(draft, { type: "set-search", search: "m-" });
    draft = reduceImportDraft(draft, { type: "set-view-tab", viewTab: "enabled" });

    const preserved = reduceImportDraft(draft, {
      type: "reconcile",
      next: makeImportInput(4, { apiKey: "sk-updated-key", name: "OpenAI Renamed" }),
    });
    expect([...preserved.selectedIDs]).toEqual(["m-1", "m-3", "m-4"]);
    expect(preserved.search).toBe("m-");
    expect(preserved.viewTab).toBe("enabled");
    expect(preserved.apiKey).toBe("sk-updated-key");
    expect(preserved.name).toBe("OpenAI Renamed");

    const differentURL = reduceImportDraft(preserved, {
      type: "reconcile",
      next: makeImportInput(4, { baseURL: "https://mirror.example.com/v1" }),
    });
    expect([...differentURL.selectedIDs]).toEqual(["m-1", "m-2", "m-3", "m-4"]);
    expect(differentURL.search).toBe("");
    expect(differentURL.viewTab).toBe("all");

    const differentOrder = reduceImportDraft(preserved, {
      type: "reconcile",
      next: makeImportInput(4, {
        discoveredItems: [makeDiscovered("m-4"), makeDiscovered("m-3"), makeDiscovered("m-2"), makeDiscovered("m-1")],
      }),
    });
    expect([...differentOrder.selectedIDs]).toEqual(["m-4", "m-3", "m-2", "m-1"]);
    expect(differentOrder.search).toBe("");
    expect(differentOrder.viewTab).toBe("all");

    const differentPreset = reduceImportDraft(preserved, {
      type: "reconcile",
      next: makeImportInput(9, { presetID: "openrouter" }),
    });
    expect(differentPreset.selectedIDs.size).toBe(0);
    expect(differentPreset.search).toBe("");
  });

  it("applies filtered bulk actions only to targetIDs, preserves out-of-filter selection, and outputs discovered order", () => {
    let draft = createImportDraft(makeImportInput(5));
    draft = reduceImportDraft(draft, { type: "bulk", action: "clear", targetIDs: ["m-2", "m-4"] });
    expect([...draft.selectedIDs].sort()).toEqual(["m-1", "m-3", "m-5"]);

    draft = reduceImportDraft(draft, { type: "bulk", action: "invert", targetIDs: ["m-1", "m-2"] });
    expect([...draft.selectedIDs].sort()).toEqual(["m-2", "m-3", "m-5"]);

    draft = reduceImportDraft(draft, { type: "bulk", action: "select-all", targetIDs: ["m-4"] });
    expect(buildCreateProviderModels(draft).map((m) => m.modelID)).toEqual(["m-2", "m-3", "m-4", "m-5"]);

    draft = reduceImportDraft(draft, { type: "bulk", action: "clear", targetIDs: ["m-1", "m-2", "m-3", "m-4", "m-5"] });
    expect(buildCreateProviderModels(draft)).toEqual([]);
  });
});

describe("ProviderEditDraft ordering, dirty tracking, and hidden-field preservation", () => {
  const hiddenFieldsModel: ProviderModel = {
    modelID: "hidden-m",
    name: "Hidden Model",
    upstreamModelID: "up/hidden-m",
    kind: "llm",
    contextWindow: 128000,
    maxOutputTokens: 8192,
    thinking: true,
    fast: false,
    reasoningLevels: ["low", "high"],
    toolCalling: false,
    streaming: false,
    schemaMode: "tool",
    reasoning: "medium",
    inputModalities: ["text", "image"],
    parameters: [{ name: "temperature", value: 0.2 }],
    customTools: true,
  };

  it("orders baseline models in baseline order first, followed by new enabled models in relative order", () => {
    const provider = makeProvider({
      models: [{ modelID: "base-b" }, { modelID: "base-a" }],
    });
    let draft = createProviderEditDraft(provider);
    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "manual-1" });
    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "manual-2" });
    draft = reduceProviderEditDraft(draft, {
      type: "apply-discovery",
      response: {
        items: [makeDiscovered("disc-1"), makeDiscovered("disc-2")],
        removed: [],
      },
    });
    draft = reduceProviderEditDraft(draft, { type: "toggle-model", modelID: "disc-2", enabled: true });

    const summary = selectProviderEditSummary(draft);
    expect(summary.enabledModelsOrdered.map((m) => m.modelID)).toEqual([
      "base-b",
      "base-a",
      "manual-2",
      "manual-1",
      "disc-2",
    ]);
    expect(summary.addedCount).toBe(3);
    expect(summary.removedCount).toBe(0);
    expect(summary.modelsDirty).toBe(true);
    expect(summary.connDirty).toBe(false);
    expect(summary.isDirty).toBe(true);
  });

  it("keeps disabled rows in draftEntries, restores overrides and hidden fields on re-toggle, and preserves hidden fields across bulk and capability override", () => {
    const provider = makeProvider({
      models: [hiddenFieldsModel, { modelID: "out-of-filter", schemaMode: "prompt", toolCalling: false, streaming: false }],
    });
    let draft = createProviderEditDraft(provider);

    draft = reduceProviderEditDraft(draft, {
      type: "apply-override",
      modelID: "hidden-m",
      override: {
        contextWindow: "200000",
        maxOutputTokens: "16384",
        thinking: false,
        fast: true,
        supportsFast: true,
        inputModalities: ["image", "text"],
      },
    });
    draft = reduceProviderEditDraft(draft, { type: "toggle-model", modelID: "hidden-m", enabled: false });
    expect(draft.entries).toHaveLength(2);
    expect(draft.entries[0].enabled).toBe(false);
    expect(selectProviderEditSummary(draft).removedCount).toBe(1);

    draft = reduceProviderEditDraft(draft, { type: "bulk-models", action: "invert", targetIDs: ["hidden-m"] });
    expect(draft.entries[0].enabled).toBe(true);
    expect(draft.entries[1].enabled).toBe(true);

    const updatedHidden = draft.entries[0].model;
    expect(updatedHidden).toEqual({
      ...hiddenFieldsModel,
      contextWindow: 200000,
      maxOutputTokens: 16384,
      thinking: false,
      fast: true,
      inputModalities: ["image", "text"],
    });
    expect(draft.entries[1].model).toEqual({
      modelID: "out-of-filter",
      schemaMode: "prompt",
      toolCalling: false,
      streaming: false,
    });

    const withoutFast = applyModelCapabilityOverride(hiddenFieldsModel, {
      contextWindow: 64000,
      maxOutputTokens: 4096,
      thinking: null,
      fast: true,
      supportsFast: false,
      inputModalities: null,
    });
    expect(withoutFast.fast).toBe(false);
    expect(withoutFast.reasoningLevels).toEqual(["low", "high"]);
    expect(withoutFast.schemaMode).toBe("tool");
    expect(withoutFast.reasoning).toBe("medium");
    expect(withoutFast.parameters).toEqual([{ name: "temperature", value: 0.2 }]);
    expect(withoutFast.toolCalling).toBe(false);
    expect(withoutFast.streaming).toBe(false);
    expect(withoutFast.customTools).toBe(true);
  });

  it("ignores inputModalities order in dirty detection and marks modelsDirty when only reasoningLevels is backfilled (R7 PR6 AC-2b)", () => {
    const provider = makeProvider({
      models: [{ modelID: "relay-model", contextWindow: 128000, fast: true, inputModalities: ["text", "image"] }],
    });
    let draft = createProviderEditDraft(provider);
    expect(selectProviderEditSummary(draft).isDirty).toBe(false);

    draft = reduceProviderEditDraft(draft, {
      type: "apply-override",
      modelID: "relay-model",
      override: {
        contextWindow: 128000,
        maxOutputTokens: 0,
        thinking: null,
        fast: true,
        supportsFast: true,
        inputModalities: ["image", "text"],
      },
    });
    expect(selectProviderEditSummary(draft).modelsDirty).toBe(false);

    draft = reduceProviderEditDraft(draft, {
      type: "apply-discovery",
      response: {
        items: [
          makeDiscovered("relay-model", {
            status: "existing",
            model: {
              modelID: "relay-model",
              contextWindow: 128000,
              fast: true,
              reasoningLevels: ["low", "medium", "high", "xhigh"],
            },
          }),
        ],
        removed: [],
      },
    });
    const summary = selectProviderEditSummary(draft);
    expect(summary.modelsDirty).toBe(true);
    expect(summary.isDirty).toBe(true);
    expect(summary.enabledModelsOrdered[0].reasoningLevels).toEqual(["low", "medium", "high", "xhigh"]);
  });
});

describe("ProviderEditDraft moved guard, willClearDefault, manual add, discovery, and reset", () => {
  it("enforces moved key-leak guard and connection validation rules", () => {
    const dbProvider = makeProvider({ apiKey: "sk-s********1234", baseURL: "https://api.openai.com/v1" });
    let draft = createProviderEditDraft(dbProvider);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { baseURL: "https://evil.example.com/v1" },
    });
    let summary = selectProviderEditSummary(draft);
    expect(summary.moved).toBe(true);
    expect(summary.connectionTabError).toBe("moved-key");
    expect(summary.connectionError).toBe("moved-key");
    expect(summary.canSave).toBe(false);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { apiKey: "sk-new-key" },
    });
    summary = selectProviderEditSummary(draft);
    expect(summary.moved).toBe(false);
    expect(summary.connectionError).toBeNull();
    expect(summary.canSave).toBe(true);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { clearKey: true },
    });
    expect(draft.connection.apiKey).toBe("");
    summary = selectProviderEditSummary(draft);
    expect(summary.moved).toBe(false);
    expect(summary.canSave).toBe(true);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { baseURL: "   " },
    });
    summary = selectProviderEditSummary(draft);
    expect(summary.connectionTabError).toBe("api-address-required");
    expect(summary.connectionError).toBe("api-address-required");
    expect(summary.canSave).toBe(false);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { name: "   " },
    });
    summary = selectProviderEditSummary(draft);
    expect(summary.nameEmpty).toBe(true);
    expect(summary.connectionTabError).toBe("api-address-required");
    expect(summary.connectionError).toBe("name-required");
    expect(summary.canSave).toBe(false);

    const envProvider = makeProvider({ source: "env", apiKey: "sk-e********1234", baseURL: "https://api.openai.com/v1" });
    const envDraft = reduceProviderEditDraft(createProviderEditDraft(envProvider), {
      type: "update-connection",
      patch: { baseURL: "" },
    });
    expect(selectProviderEditSummary(envDraft).moved).toBe(false);
    expect(selectProviderEditSummary(envDraft).connectionTabError).toBeNull();
    expect(selectProviderEditSummary(envDraft).connDirty).toBe(false);
  });

  it("computes willClearDefault using exact-first and kind=llm resolution (R1 M4)", () => {
    const literalProvider = makeProvider({
      id: "openai",
      models: [{ modelID: "openai/gpt-5-mini" }],
    });
    const literalOff = reduceProviderEditDraft(createProviderEditDraft(literalProvider), {
      type: "toggle-model",
      modelID: "openai/gpt-5-mini",
      enabled: false,
    });
    expect(
      selectProviderEditSummary(literalOff, {
        providers: [literalProvider],
        catalogByID: new Map(),
        defaultModelID: "openai/gpt-5-mini",
      }).willClearDefault,
    ).toBe(true);

    const provA = makeProvider({ id: "prov-a", models: [{ modelID: "m" }] });
    const sysOne = makeProvider({
      id: "sys1",
      protocol: "systemone",
      models: [{ modelID: "m", kind: "decision" }],
    });
    const provB = makeProvider({ id: "prov-b", protocol: "anthropic-messages", models: [{ modelID: "m" }] });
    const provAOff = reduceProviderEditDraft(createProviderEditDraft(provA), {
      type: "toggle-model",
      modelID: "m",
      enabled: false,
    });

    expect(
      selectProviderEditSummary(provAOff, {
        providers: [provA, sysOne],
        catalogByID: new Map(),
        defaultModelID: "m",
      }).willClearDefault,
    ).toBe(true);

    expect(
      selectProviderEditSummary(provAOff, {
        providers: [provA, sysOne, provB],
        catalogByID: new Map(),
        defaultModelID: "m",
      }).willClearDefault,
    ).toBe(false);
  });

  it("validates manual model IDs, deduplicates across all entries including disabled/discovered, and sets upstream/decision kind", () => {
    const sysProvider = makeProvider({
      id: "sys1",
      protocol: "systemone",
      models: [{ modelID: "existing-m", kind: "decision" }],
    });
    let draft = createProviderEditDraft(sysProvider);

    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "bad model id!" });
    expect(draft.manualError).toEqual({ kind: "invalid", id: "bad model id!" });
    expect(draft.entries).toHaveLength(1);

    draft = reduceProviderEditDraft(draft, { type: "toggle-model", modelID: "existing-m", enabled: false });
    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "existing-m" });
    expect(draft.manualError).toEqual({ kind: "duplicate", id: "existing-m" });

    draft = reduceProviderEditDraft(draft, {
      type: "add-manual-model",
      modelID: " custom-dec ",
      upstreamModelID: " custom-dec ",
    });
    expect(draft.manualError).toBeNull();
    expect(draft.entries[0]).toEqual({
      model: { modelID: "custom-dec", kind: "decision" },
      enabled: true,
      origin: "manual",
    });

    draft = reduceProviderEditDraft(draft, {
      type: "add-manual-model",
      modelID: "alias-dec",
      upstreamModelID: "upstream-dec",
    });
    expect(draft.entries[0]).toEqual({
      model: { modelID: "alias-dec", upstreamModelID: "upstream-dec", kind: "decision" },
      enabled: true,
      origin: "manual",
    });
  });

  it("compiles buildDiscoveryRefreshPayload with R1 M5 and env omission rules", () => {
    const provider = makeProvider({
      id: "custom-disc",
      baseURL: "http://127.0.0.1:8001/v1",
      apiKey: "sk-s********9999",
      models: [{ modelID: "m1" }],
    });
    let draft = createProviderEditDraft(provider);

    const p1 = buildDiscoveryRefreshPayload(draft);
    expect(p1).toEqual({ providerID: "custom-disc", models: [{ modelID: "m1" }] });
    expect("apiKey" in p1).toBe(false);
    expect("baseURL" in p1).toBe(false);

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { baseURL: "http://127.0.0.1:8002/v1", clearKey: true },
    });
    const p2 = buildDiscoveryRefreshPayload(draft);
    expect(p2).toEqual({
      providerID: "custom-disc",
      models: [{ modelID: "m1" }],
      baseURL: "http://127.0.0.1:8002/v1",
      apiKey: "",
    });

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { clearKey: false, apiKey: "  sk-replacement  " },
    });
    const p3 = buildDiscoveryRefreshPayload(draft);
    expect(p3.apiKey).toBe("sk-replacement");
    expect(p3.baseURL).toBe("http://127.0.0.1:8002/v1");

    const envDraft = reduceProviderEditDraft(
      createProviderEditDraft(makeProvider({ id: "env-p", source: "env", baseURL: "https://env.example/v1" })),
      { type: "update-connection", patch: { baseURL: "https://other.example/v1", apiKey: "sk-x", clearKey: true } },
    );
    const envPayload = buildDiscoveryRefreshPayload(envDraft);
    expect("baseURL" in envPayload).toBe(false);
    expect("apiKey" in envPayload).toBe(false);
  });

  it("merges discovery non-destructively (R7 PR6 AC-2) and preserves discovered candidates & removedUpstream on reset (R1 M3 & R2 AC3e)", () => {
    const provider = makeProvider({
      id: "reset-prov",
      name: "Conn Baseline",
      baseURL: "http://127.0.0.1:8123/v1",
      apiKey: "sk-b********5678",
      models: [
        { modelID: "old-model", contextWindow: 128000 },
        { modelID: "custom-model", contextWindow: 65536, fast: false, reasoningLevels: ["low", "high"] },
      ],
    });
    let draft = createProviderEditDraft(provider);

    draft = reduceProviderEditDraft(draft, {
      type: "apply-discovery",
      response: {
        items: [
          makeDiscovered("old-model", {
            status: "existing",
            model: { modelID: "old-model", contextWindow: 128000, fast: true, reasoningLevels: ["low", "high"] },
            info: makeModelInfo("old-model", "Old Model Discovered", { fast: true }),
          }),
          makeDiscovered("custom-model", {
            status: "existing",
            model: { modelID: "custom-model", contextWindow: 65536, fast: true, reasoningLevels: ["off", "max"] },
            info: makeModelInfo("custom-model", "Custom Model"),
          }),
          makeDiscovered("new-model", {
            status: "new",
            model: { modelID: "new-model", contextWindow: 64000 },
            info: makeModelInfo("new-model", "New Model", { contextWindow: 64000 }),
          }),
        ],
        removed: [{ modelID: "old-model" }],
      },
    });

    expect(draft.entries.find((e) => e.model.modelID === "old-model")?.model).toMatchObject({
      fast: true,
      reasoningLevels: ["low", "high"],
    });
    expect(draft.entries.find((e) => e.model.modelID === "custom-model")?.model).toMatchObject({
      fast: false,
      reasoningLevels: ["low", "high"],
    });
    expect(draft.entries.find((e) => e.model.modelID === "new-model")).toMatchObject({
      enabled: false,
      origin: "discovered",
    });

    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { name: "Edited Name", baseURL: "http://127.0.0.1:9999/v1", apiKey: "sk-temp" },
    });
    draft = reduceProviderEditDraft(draft, { type: "toggle-model", modelID: "new-model", enabled: true });
    draft = reduceProviderEditDraft(draft, {
      type: "apply-override",
      modelID: "new-model",
      override: {
        contextWindow: 300000,
        maxOutputTokens: 0,
        thinking: null,
        fast: null,
        supportsFast: true,
        inputModalities: null,
      },
    });
    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "temp-manual" });

    draft = reduceProviderEditDraft(draft, { type: "reset" });

    expect(draft.connection).toEqual({
      name: "Conn Baseline",
      baseURL: "http://127.0.0.1:8123/v1",
      apiKey: "",
      clearKey: false,
    });
    expect(draft.entries.some((e) => e.model.modelID === "temp-manual")).toBe(false);

    const oldEntry = draft.entries.find((e) => e.model.modelID === "old-model")!;
    expect(oldEntry.enabled).toBe(true);
    expect(oldEntry.model.fast).toBeUndefined();
    expect(oldEntry.model.reasoningLevels).toBeUndefined();
    expect(oldEntry.discoveredInfo?.name).toBe("Old Model Discovered");
    expect(oldEntry.removedUpstream).toBe(true);

    const newEntry = draft.entries.find((e) => e.model.modelID === "new-model")!;
    expect(newEntry.origin).toBe("discovered");
    expect(newEntry.enabled).toBe(false);
    expect(newEntry.model.contextWindow).toBe(64000);
    expect(newEntry.discoveredInfo?.name).toBe("New Model");

    expect(selectProviderEditSummary(draft).isDirty).toBe(false);
  });

  it("matches discovery by upstreamModelID alias without duplicating, backfills manual models, and updates discovered baselineModel on subsequent refresh", () => {
    const provider = makeProvider({
      models: [{ modelID: "my-alias", upstreamModelID: "vendor/real-model" }],
    });
    let draft = createProviderEditDraft(provider);
    draft = reduceProviderEditDraft(draft, { type: "add-manual-model", modelID: "manual-m" });

    draft = reduceProviderEditDraft(draft, {
      type: "apply-discovery",
      response: {
        items: [
          makeDiscovered("vendor/real-model", {
            upstreamModelID: "vendor/real-model",
            model: { modelID: "vendor/real-model", fast: true, reasoningLevels: ["low", "high"] },
            info: makeModelInfo("vendor/real-model", "Real Model"),
          }),
          makeDiscovered("manual-m", {
            model: { modelID: "manual-m", fast: true },
            info: makeModelInfo("manual-m", "Manual Model"),
          }),
          makeDiscovered("cand-1", {
            model: { modelID: "cand-1", contextWindow: 64000 },
            info: makeModelInfo("cand-1", "Candidate v1"),
          }),
        ],
        removed: [],
      },
    });

    expect(draft.entries.map((e) => e.model.modelID)).toEqual(["manual-m", "my-alias", "cand-1"]);
    expect(draft.entries.find((e) => e.model.modelID === "my-alias")?.model).toMatchObject({
      fast: true,
      reasoningLevels: ["low", "high"],
    });
    expect(draft.entries.find((e) => e.model.modelID === "manual-m")?.model.fast).toBe(true);

    draft = reduceProviderEditDraft(draft, {
      type: "apply-discovery",
      response: {
        items: [
          makeDiscovered("cand-1", {
            model: { modelID: "cand-1", contextWindow: 256000 },
            info: makeModelInfo("cand-1", "Candidate v2"),
          }),
        ],
        removed: [],
      },
    });
    draft = reduceProviderEditDraft(draft, { type: "reset" });
    const cand = draft.entries.find((e) => e.model.modelID === "cand-1")!;
    expect(cand.model.contextWindow).toBe(256000);
    expect(cand.discoveredInfo?.name).toBe("Candidate v2");
    expect(cand.enabled).toBe(false);
  });

  it("reads live provider metadata on mid-edit refresh for moved, willClearDefault, and env discovery omission", () => {
    const initialNoKey = makeProvider({
      id: "draft-review",
      baseURL: "https://relay.example/v1",
      apiKey: "",
      models: [{ modelID: "m" }],
    });
    const draftKeyAdded = reduceProviderEditDraft(createProviderEditDraft(initialNoKey), {
      type: "update-connection",
      patch: { baseURL: "https://new.example/v1" },
    });
    const refreshedWithKey = { ...initialNoKey, apiKey: "sk-l********9999" };
    const summaryKeyAdded = selectProviderEditSummary(draftKeyAdded, {
      provider: refreshedWithKey,
      providers: [refreshedWithKey],
      catalogByID: new Map(),
      defaultModelID: "",
    });
    expect(summaryKeyAdded.moved).toBe(true);
    expect(summaryKeyAdded.connectionTabError).toBe("moved-key");
    expect(summaryKeyAdded.connectionError).toBe("moved-key");
    expect(summaryKeyAdded.canSave).toBe(false);

    const initialWithKey = makeProvider({
      id: "draft-review",
      baseURL: "https://relay.example/v1",
      apiKey: "sk-o********1234",
      models: [{ modelID: "m" }],
    });
    const draftKeyCleared = reduceProviderEditDraft(createProviderEditDraft(initialWithKey), {
      type: "update-connection",
      patch: { baseURL: "https://new.example/v1" },
    });
    const refreshedNoKey = { ...initialWithKey, apiKey: "" };
    const summaryKeyCleared = selectProviderEditSummary(draftKeyCleared, {
      provider: refreshedNoKey,
      providers: [refreshedNoKey],
      catalogByID: new Map(),
      defaultModelID: "",
    });
    expect(summaryKeyCleared.moved).toBe(false);
    expect(summaryKeyCleared.connectionTabError).toBeNull();
    expect(summaryKeyCleared.connectionError).toBeNull();
    expect(summaryKeyCleared.isDirty).toBe(true);
    expect(summaryKeyCleared.canSave).toBe(true);

    const initialDisabled = makeProvider({
      id: "draft-review",
      disabled: true,
      weight: 1,
      models: [{ modelID: "m" }],
    });
    const draftModelRemoved = reduceProviderEditDraft(createProviderEditDraft(initialDisabled), {
      type: "toggle-model",
      modelID: "m",
      enabled: false,
    });
    const refreshedEnabled = { ...initialDisabled, disabled: false };
    const summaryDefault = selectProviderEditSummary(draftModelRemoved, {
      provider: refreshedEnabled,
      providers: [refreshedEnabled],
      catalogByID: new Map(),
      defaultModelID: "m",
    });
    expect(summaryDefault.willClearDefault).toBe(true);
    expect(summaryDefault.enabledModelsOrdered).toEqual([]);

    const refreshedEnv = { ...initialNoKey, source: "env" as const };
    const envSummary = selectProviderEditSummary(draftKeyAdded, {
      provider: refreshedEnv,
      providers: [refreshedEnv],
      catalogByID: new Map(),
      defaultModelID: "",
    });
    expect(envSummary.fromEnv).toBe(true);
    expect(envSummary.moved).toBe(false);
    expect(envSummary.connDirty).toBe(false);
    const envDiscovery = buildDiscoveryRefreshPayload(draftKeyAdded, refreshedEnv);
    expect("baseURL" in envDiscovery).toBe(false);
    expect("apiKey" in envDiscovery).toBe(false);
  });
});

describe("buildProviderUpdatePayload (db vs env, shared across 3 call sites)", () => {
  it("builds full db payload from draft or partial overrides while preserving untouched server fields", () => {
    const dbProvider = makeProvider({
      name: "Primary",
      preset: "openai",
      baseURL: "https://api.openai.com/v1",
      weight: 3,
      disabled: false,
      compat: { defaultReasoning: "high" },
      headers: [{ name: "X-Env", value: "prod" }],
      models: [{ modelID: "m1" }],
      source: "",
    });

    const toggled = buildProviderUpdatePayload(dbProvider, { disabled: true });
    expect(toggled).toEqual({
      name: "Primary",
      disabled: true,
      weight: 3,
      compat: { defaultReasoning: "high" },
      headers: [{ name: "X-Env", value: "prod" }],
      models: [{ modelID: "m1" }],
      preset: "openai",
      baseURL: "https://api.openai.com/v1",
    });
    expect("apiKey" in toggled).toBe(false);

    const modelUpdated = buildProviderUpdatePayload(dbProvider, {
      models: [{ modelID: "m1", fast: true }],
    });
    expect(modelUpdated.models).toEqual([{ modelID: "m1", fast: true }]);
    expect(modelUpdated.preset).toBe("openai");
    expect("apiKey" in modelUpdated).toBe(false);

    let draft = createProviderEditDraft(dbProvider);
    draft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { name: "  Primary Edited  ", baseURL: " https://mirror.example/v1 ", apiKey: " sk-next " },
    });
    const fromDraft = buildProviderUpdatePayload(dbProvider, draft);
    expect(fromDraft.name).toBe("Primary Edited");
    expect(fromDraft.baseURL).toBe("https://mirror.example/v1");
    expect(fromDraft.apiKey).toBe("sk-next");
    expect(fromDraft.preset).toBe("openai");

    const clearedDraft = reduceProviderEditDraft(draft, {
      type: "update-connection",
      patch: { clearKey: true },
    });
    expect(buildProviderUpdatePayload(dbProvider, clearedDraft).apiKey).toBe("");
  });

  it("completely omits preset, baseURL, and apiKey for env providers across draft and direct overrides", () => {
    const envProvider = makeProvider({
      id: "env-magpie",
      name: "magpie",
      preset: "magpie",
      baseURL: "http://127.0.0.1:3425/v1",
      apiKey: "sk-e********1234",
      source: "env",
    });

    const direct = buildProviderUpdatePayload(envProvider, {
      name: "Renamed Env",
      baseURL: "https://ignored.example/v1",
      apiKey: "sk-ignored",
      disabled: true,
    });
    expect(direct).toEqual({
      name: "Renamed Env",
      disabled: true,
      weight: envProvider.weight,
      compat: envProvider.compat,
      headers: envProvider.headers,
      models: envProvider.models,
    });
    expect("preset" in direct).toBe(false);
    expect("baseURL" in direct).toBe(false);
    expect("apiKey" in direct).toBe(false);

    const envDraft = reduceProviderEditDraft(createProviderEditDraft(envProvider), {
      type: "update-connection",
      patch: { name: "My Renamed magpie", baseURL: "https://ignored.example/v1", apiKey: "sk-ignored" },
    });
    const fromEnvDraft = buildProviderUpdatePayload(envProvider, envDraft);
    expect(fromEnvDraft.name).toBe("My Renamed magpie");
    expect("preset" in fromEnvDraft).toBe(false);
    expect("baseURL" in fromEnvDraft).toBe(false);
    expect("apiKey" in fromEnvDraft).toBe(false);
  });
});
