// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { AvailableModel, Schemas } from "./api";
import {
  buildModelListboxData,
  describeModelOption,
  formatReasoningLabel,
  isAutoRoutableChatConnection,
  resolveFlatOptionSelection,
  resolveModelSelection,
  type ReasoningLevelLabels,
} from "./model-selection";
import { expandAvailableModels } from "./models";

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

describe("resolveModelSelection bare-ID strategies", () => {
  it("excludes zero-weight and non-tool-calling connections in auto-routable-chat mode while first-enabled picks the first enabled provider", () => {
    const infoA = makeInfo("shared", "Shared Model", { thinking: true, fast: true, toolCalling: true });
    const infoNoTools = makeInfo("shared", "Shared Model", { thinking: true, toolCalling: false });
    const infoB = makeInfo("shared", "Shared Model", { thinking: false, fast: false, toolCalling: true });

    const models: AvailableModel[] = [
      {
        info: infoA,
        providers: [
          { providerID: "prov-a", providerName: "Alpha Provider", disabled: false, weight: 0, info: infoA },
          { providerID: "prov-b", providerName: "Beta Provider", disabled: false, weight: 2, info: infoNoTools },
          { providerID: "prov-c", providerName: "Gamma Provider", disabled: false, weight: 1, info: infoB },
        ],
      },
    ];
    const expanded = expandAvailableModels(models);

    expect(isAutoRoutableChatConnection(expanded[0])).toBe(false);
    expect(isAutoRoutableChatConnection(expanded[1])).toBe(false);
    expect(isAutoRoutableChatConnection(expanded[2])).toBe(true);

    const chatSel = resolveModelSelection(expanded, "shared", "auto-routable-chat");
    expect(chatSel.known).toBe(true);
    expect(chatSel.selectedEntry).toBeUndefined();
    expect(chatSel.legacyMatch?.providerID).toBe("prov-c");
    expect(chatSel.effectiveEntry?.providerID).toBe("prov-c");
    expect(chatSel.candidates.map((c) => c.providerID)).toEqual(["prov-c"]);

    const pickerSel = resolveModelSelection(expanded, "shared", "first-enabled");
    expect(pickerSel.known).toBe(true);
    expect(pickerSel.selectedEntry).toBeUndefined();
    expect(pickerSel.legacyMatch?.providerID).toBe("prov-a");
    expect(pickerSel.effectiveEntry?.providerID).toBe("prov-a");
    expect(pickerSel.candidates.map((c) => c.providerID)).toEqual(["prov-a", "prov-b", "prov-c"]);
  });

  it("honors explicit qualified providerID/modelID even when that provider has weight 0", () => {
    const infoA = makeInfo("shared", "Shared Model", { thinking: true, fast: true });
    const infoB = makeInfo("shared", "Shared Model", { thinking: false, fast: false });
    const expanded = expandAvailableModels([
      {
        info: infoA,
        providers: [
          { providerID: "prov-a", providerName: "Alpha Provider", disabled: false, weight: 0, info: infoA },
          { providerID: "prov-b", providerName: "Beta Provider", disabled: false, weight: 1, info: infoB },
        ],
      },
    ]);

    const sel = resolveModelSelection(expanded, "prov-a/shared", "auto-routable-chat");
    expect(sel.selectedEntry?.providerID).toBe("prov-a");
    expect(sel.effectiveEntry?.info.fast).toBe(true);
    expect(sel.effectiveEntry?.info.thinking).toBe(true);
  });

  it("retains a disabled provider entry in visibleEntries only when it is currently selected", () => {
    const infoA = makeInfo("claude-sonnet", "Claude Sonnet");
    const expanded = expandAvailableModels([
      {
        info: infoA,
        providers: [
          { providerID: "anth", providerName: "Anthropic", disabled: true, weight: 1, info: infoA },
          { providerID: "or", providerName: "OpenRouter", disabled: false, weight: 1, info: infoA },
        ],
      },
    ]);

    const unselected = resolveModelSelection(expanded, "", "first-enabled");
    expect(unselected.visibleEntries.map((e) => e.providerID)).toEqual(["or"]);

    const selectedDisabled = resolveModelSelection(expanded, "anth/claude-sonnet", "first-enabled");
    expect(selectedDisabled.selectedEntry?.providerID).toBe("anth");
    expect(selectedDisabled.visibleEntries.map((e) => e.providerID)).toEqual(["anth", "or"]);
  });

  it("preserves shrunk multi-provider value when re-selecting the matched single-provider option", () => {
    const info = makeInfo("org/m", "Org Model M");
    const expanded = expandAvailableModels([
      {
        info,
        providers: [{ providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info }],
      },
    ]);

    const sel = resolveModelSelection(expanded, "b/org/m", "first-enabled");
    expect(sel.known).toBe(true);
    expect(sel.selectedEntry?.id).toBe("org/m");

    const data = buildModelListboxData({
      selection: sel,
      query: "",
      groupHeaderMode: "collapse-short-search",
    });
    expect(data.flatOptions).toHaveLength(1);
    expect(resolveFlatOptionSelection(data.flatOptions[0], sel)).toBe("b/org/m");
  });
});

describe("buildModelListboxData search, route-conflict, and group headers", () => {
  it("indexes prefixedName so colliding non-routable rows match 'Provider / Model' queries while staying blocked from selection", () => {
    const mInfo = makeInfo("m", "Model M");
    const literalInfo = makeInfo("a/m", "Literal A/M");
    const expanded = expandAvailableModels([
      {
        info: mInfo,
        providers: [
          { providerID: "a", providerName: "Provider A", disabled: false, weight: 1, info: mInfo },
          { providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: mInfo },
        ],
      },
      {
        info: literalInfo,
        providers: [{ providerID: "b", providerName: "Provider B", disabled: false, weight: 1, info: literalInfo }],
      },
    ]);

    const selection = resolveModelSelection(expanded, "m", "first-enabled");
    const data = buildModelListboxData({
      selection,
      query: "Provider A / Model M",
      groupHeaderMode: "collapse-short-search",
    });

    expect(data.searched).toHaveLength(1);
    expect(data.searched[0].providerID).toBe("a");
    expect(data.searched[0].routable).toBe(false);

    const presentation = describeModelOption(data.searched[0], selection);
    expect(presentation.isNonRoutable).toBe(true);
    expect(presentation.conflictRouteID).toBe("a/m");
    expect(presentation.displaySubID).toBe("m");
    expect(presentation.showSubID).toBe(true);

    const modelOpt = data.flatOptions.find((o) => o.kind === "model");
    expect(modelOpt).toBeDefined();
    expect(resolveFlatOptionSelection(modelOpt!, selection)).toBeNull();
  });

  it("distinguishes collapse-short-search vs always-multi-group header modes and builds leading/legacy/unknown flat options", () => {
    const models: AvailableModel[] = [
      {
        info: makeInfo("openai/o3-pro", "o3 Pro"),
        providers: [{ providerID: "openai", providerName: "OpenAI", disabled: false, weight: 1, info: makeInfo("openai/o3-pro", "o3 Pro") }],
      },
      {
        info: makeInfo("google/gemini-2.5-pro", "Gemini 2.5 Pro"),
        providers: [{ providerID: "google", providerName: "Google", disabled: false, weight: 1, info: makeInfo("google/gemini-2.5-pro", "Gemini 2.5 Pro") }],
      },
      {
        info: makeInfo("anthropic/claude-opus-4.5", "Claude Opus 4.5"),
        providers: [{ providerID: "anthropic", providerName: "Anthropic", disabled: false, weight: 1, info: makeInfo("anthropic/claude-opus-4.5", "Claude Opus 4.5") }],
      },
    ];
    const expanded = expandAvailableModels(models);
    const selection = resolveModelSelection(expanded, "deleted/model", "first-enabled");

    const pickerShortSearch = buildModelListboxData({
      selection,
      query: "pro",
      groupHeaderMode: "collapse-short-search",
      leadingOption: { kind: "empty", key: "__empty__", id: "", searchText: "Use default" },
    });
    expect(pickerShortSearch.groups).toHaveLength(2);
    expect(pickerShortSearch.showGroupHeaders).toBe(false);
    expect(pickerShortSearch.flatOptions.map((o) => o.kind)).toEqual(["model", "model"]);

    const composerShortSearch = buildModelListboxData({
      selection,
      query: "pro",
      groupHeaderMode: "always-multi-group",
      leadingOption: { kind: "default", key: "__default__", id: "", searchText: "Follow default" },
    });
    expect(composerShortSearch.groups).toHaveLength(2);
    expect(composerShortSearch.showGroupHeaders).toBe(true);

    const composerSingleVendor = buildModelListboxData({
      selection,
      query: "gemini",
      groupHeaderMode: "always-multi-group",
    });
    expect(composerSingleVendor.groups).toHaveLength(1);
    expect(composerSingleVendor.showGroupHeaders).toBe(false);

    const fullList = buildModelListboxData({
      selection,
      query: "",
      groupHeaderMode: "collapse-short-search",
      leadingOption: { kind: "empty", key: "__empty__", id: "", searchText: "Use default" },
    });
    expect(fullList.showGroupHeaders).toBe(true);
    expect(fullList.leadingOptionIndex).toBe(0);
    expect(fullList.unknownOptionIndex).toBe(1);
    expect(fullList.selectedOptionIndex).toBe(1);
    expect(fullList.flatOptions.map((o) => o.kind)).toEqual(["empty", "unknown", "model", "model", "model"]);
  });
});

describe("formatReasoningLabel", () => {
  it("maps every wire reasoning preference using caller-supplied vocabulary without altering copy", () => {
    const assistantLabels: ReasoningLevelLabels = {
      default: "自动",
      off: "关",
      minimal: "最低",
      low: "低",
      medium: "中",
      high: "高",
      xhigh: "超高",
      max: "最高",
    };
    const automationLabels: ReasoningLevelLabels = {
      default: "跟随默认",
      off: "关闭",
      minimal: "极简",
      low: "低",
      medium: "中",
      high: "高",
      xhigh: "极高",
      max: "最高",
    };

    expect(formatReasoningLabel("", assistantLabels)).toBe("自动");
    expect(formatReasoningLabel("off", assistantLabels)).toBe("关");
    expect(formatReasoningLabel("xhigh", assistantLabels)).toBe("超高");
    expect(formatReasoningLabel("", automationLabels)).toBe("跟随默认");
    expect(formatReasoningLabel("off", automationLabels)).toBe("关闭");
    expect(formatReasoningLabel("minimal", automationLabels)).toBe("极简");
    expect(formatReasoningLabel("max", automationLabels)).toBe("最高");
  });
});
