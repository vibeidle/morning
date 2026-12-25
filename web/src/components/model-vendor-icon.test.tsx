// @vitest-environment jsdom
import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import {
  ModelVendorIcon,
  ProviderVendorIcon,
  VENDOR_ICON_KEYS,
  VendorMark,
  resolveModelVendorKey,
  resolveProviderPresetKey,
  type VendorIconKey,
} from "@/components/model-vendor-icon";

afterEach(() => {
  cleanup();
});

const COLOR_LITERAL_RE = /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|oklch)\s*\(/i;

describe("resolveModelVendorKey", () => {
  const cases: readonly [string, string | undefined, VendorIconKey | null][] = [
    ["anthropic/claude-opus-4.5", undefined, "anthropic"],
    ["claude-3.7-sonnet", undefined, "anthropic"],
    ["us.anthropic.claude-sonnet-4-20250514-v1:0", undefined, "anthropic"],
    ["pie/auto/claude-opus-5-5", undefined, "anthropic"],
    ["openai/gpt-5.4", undefined, "openai"],
    ["gpt-4o", undefined, "openai"],
    ["gpt4o", undefined, "openai"],
    ["gpt4", undefined, "openai"],
    ["gpt_4", undefined, "openai"],
    ["o1", undefined, "openai"],
    ["o3-mini", undefined, "openai"],
    ["o4-mini", undefined, "openai"],
    ["o10", undefined, null],
    ["chatgpt-4o-latest", undefined, "openai"],
    ["codex-mini", undefined, "openai"],
    ["pie/auto/gpt-6.3-astra", undefined, "openai"],
    ["Qwen/Qwen2.5-7B-Instruct-GPTQ-Int4", undefined, "alibaba"],
    ["meta-llama/Llama-3.3-70B-Instruct-GPTQ", undefined, "meta"],
    ["my-local-model-GPTQ", undefined, null],
    ["custom-endpoint-gptq", "Custom Local GPTQ", null],
    ["google/gemini-2.5-pro", undefined, "google"],
    ["gemini-2.5-flash", undefined, "google"],
    ["gemma-3-27b", undefined, "google"],
    ["deepseek/deepseek-r1", undefined, "deepseek"],
    ["deepseek-chat", undefined, "deepseek"],
    ["deepseek-reasoner", undefined, "deepseek"],
    ["qwen/qwen3-235b", undefined, "alibaba"],
    ["qwq-32b", undefined, "alibaba"],
    ["dashscope/custom-model", undefined, "alibaba"],
    ["doubao-1.5-pro", undefined, "bytedance"],
    ["seed-1.6", undefined, "bytedance"],
    ["bytedance/seed-1.6", undefined, "bytedance"],
    ["volcengine/ep-20260101", undefined, "bytedance"],
    ["zhipu/glm-4.5", undefined, "zhipu"],
    ["glm-4.5", undefined, "zhipu"],
    ["chatglm", undefined, "zhipu"],
    ["moonshot/v1-8k", undefined, "moonshot"],
    ["kimi-k2", undefined, "moonshot"],
    ["minimax/m1", undefined, "minimax"],
    ["abab6.5", undefined, "minimax"],
    ["minimax-m1", undefined, "minimax"],
    ["x-ai/grok-3", undefined, "xai"],
    ["grok-4", undefined, "xai"],
    ["meta-llama/llama-4-maverick", undefined, "meta"],
    ["llama-3.3", undefined, "meta"],
    ["mistralai/mistral-large", undefined, "mistral"],
    ["mistralai/custom-model", undefined, "mistral"],
    ["codestral", undefined, "mistral"],
    ["pixtral", undefined, "mistral"],
    ["mixtral", undefined, "mistral"],
    ["tencent/hunyuan-turbo", undefined, "tencent"],
    ["microsoft/phi-4", undefined, "microsoft"],
    ["phixture", undefined, null],
    ["metaphor", undefined, null],
    ["seedling", undefined, null],
    ["glmnet-v1", undefined, null],
    ["azure/my-deployment", undefined, "microsoft"],
    ["azure/gpt-4o", undefined, "openai"],
    ["amazon.nova-pro-v1:0", undefined, "bedrock"],
    ["amazon.titan-text-express-v1", undefined, "bedrock"],
    ["openrouter/anthropic/claude-opus-4.5", undefined, "anthropic"],
    ["custom-endpoint-1", "Claude Sonnet 4.5", "anthropic"],
    ["my-local-model-v1", "My Local Model", null],
    ["", "", null],
  ];

  it.each(cases)("resolves (%s, %s) -> %s", (modelID, modelName, expected) => {
    expect(resolveModelVendorKey(modelID, modelName)).toBe(expected);
  });

  it("never maps relay platforms as model author vendors", () => {
    expect(resolveModelVendorKey("openrouter/custom-unknown")).toBeNull();
    expect(resolveModelVendorKey("magpie/custom-unknown")).toBeNull();
    expect(resolveModelVendorKey("ollama/custom-unknown")).toBeNull();
    expect(resolveModelVendorKey("new-api/custom-unknown")).toBeNull();
    expect(resolveModelVendorKey(null, null)).toBeNull();
  });
});

describe("resolveProviderPresetKey", () => {
  const presetCases: readonly [string | null | undefined, string | null | undefined, VendorIconKey | null][] = [
    ["openai", undefined, "openai"],
    ["anthropic", undefined, "anthropic"],
    ["google", undefined, "google"],
    ["gemini", undefined, "google"],
    ["deepseek", undefined, "deepseek"],
    ["dashscope", undefined, "alibaba"],
    ["qwen", undefined, "alibaba"],
    ["alibaba", undefined, "alibaba"],
    ["volcengine", undefined, "bytedance"],
    ["ark", undefined, "bytedance"],
    ["doubao", undefined, "bytedance"],
    ["bytedance", undefined, "bytedance"],
    ["zhipu", undefined, "zhipu"],
    ["bigmodel", undefined, "zhipu"],
    ["glm", undefined, "zhipu"],
    ["moonshot", undefined, "moonshot"],
    ["kimi", undefined, "moonshot"],
    ["minimax", undefined, "minimax"],
    ["xai", undefined, "xai"],
    ["grok", undefined, "xai"],
    ["openrouter", undefined, "openrouter"],
    ["magpie", undefined, "magpie"],
    ["ollama", undefined, "ollama"],
    ["bedrock", undefined, "bedrock"],
    ["aws", undefined, "bedrock"],
    ["new-api", undefined, "new-api"],
    ["newapi", undefined, "new-api"],
    ["one-api", undefined, "new-api"],
    ["oneapi", undefined, "new-api"],
    ["azure", undefined, "microsoft"],
    ["microsoft", undefined, "microsoft"],
    ["mistral", undefined, "mistral"],
    ["meta", undefined, "meta"],
    ["tencent", undefined, "tencent"],
    ["hunyuan", undefined, "tencent"],
    ["openai-main", undefined, "openai"],
    ["magpie-local", undefined, "magpie"],
    ["new-api-2", undefined, "new-api"],
    ["my-proxy", "https://openrouter.ai/api/v1", "openrouter"],
    ["my-proxy", "https://api.anthropic.com/v1", "anthropic"],
    ["my-proxy", "https://api.openai.com/v1", "openai"],
    ["my-proxy", "https://generativelanguage.googleapis.com/v1beta", "google"],
    ["my-proxy", "https://api.deepseek.com", "deepseek"],
    ["my-proxy", "http://127.0.0.1:11434/v1", "ollama"],
    ["my-proxy", "http://localhost:11434/v1", "ollama"],
    ["my-proxy", "http://[::1]:11434/v1", "ollama"],
    ["my-proxy", "https://ollama.internal.example:11434/v1", "ollama"],
    ["my-proxy", "https://relay.example.test:11434/v1", null],
    ["my-proxy", "ftp://api.openai.com/v1", null],
    ["my-proxy", "http://127.0.0.1:3425/v1", "magpie"],
    ["custom-completions", "https://openrouter.ai/api/v1", "openrouter"],
    ["anthropic", "https://openrouter.ai/api/v1", "anthropic"],
    ["my-proxy", "https://relay.internal.example/v1", null],
    ["custom-completions", "not-a-valid-url", null],
    [null, null, null],
  ];

  it.each(presetCases)("resolves (%s, %s) -> %s", (presetID, baseURL, expected) => {
    expect(resolveProviderPresetKey(presetID, baseURL)).toBe(expected);
  });
});

describe("VendorMark SVG invariants and components", () => {
  it("renders every vendor mark with accessible monochrome 24x24 pure-fill official SVG path geometry", () => {
    expect(VENDOR_ICON_KEYS.length).toBeGreaterThanOrEqual(19);
    for (const key of VENDOR_ICON_KEYS) {
      const { container, unmount } = render(<VendorMark vendor={key} size={14} />);
      const svg = container.querySelector("svg");
      expect(svg, `missing svg for ${key}`).not.toBeNull();
      expect(svg?.getAttribute("data-vendor-icon")).toBe(key);
      expect(svg?.getAttribute("viewBox")).toBe("0 0 24 24");
      expect(svg?.getAttribute("width")).toBe("14");
      expect(svg?.getAttribute("height")).toBe("14");
      expect(svg?.getAttribute("fill")).toBe("currentColor");
      expect(svg?.getAttribute("fill-rule")).toBe("evenodd");
      expect(svg?.getAttribute("aria-hidden")).toBe("true");
      expect(svg?.getAttribute("focusable")).toBe("false");
      expect(svg?.hasAttribute("stroke"), `unexpected root stroke on ${key}`).toBe(false);
      expect(svg?.hasAttribute("stroke-width"), `unexpected root stroke-width on ${key}`).toBe(false);
      expect(COLOR_LITERAL_RE.test(svg?.outerHTML ?? ""), `hardcoded color in ${key}`).toBe(false);
      expect(svg?.querySelectorAll("path").length ?? 0, `expected official path geometry for ${key}`).toBeGreaterThan(0);
      expect(
        svg?.querySelectorAll("circle, rect, ellipse, line, polygon, polyline").length ?? 0,
        `expected pure path geometry without legacy SVG primitives for ${key}`,
      ).toBe(0);
      expect(svg?.querySelectorAll("[stroke], [stroke-width]").length ?? 0, `expected pure-fill official mark for ${key}`).toBe(0);
      unmount();
    }
  });

  it("renders dedicated vendor SVG or semantic fallback for ModelVendorIcon and ProviderVendorIcon", () => {
    const modelHit = render(<ModelVendorIcon modelID="anthropic/claude-opus-4.5" size={16} />);
    expect(modelHit.container.querySelector("svg[data-vendor-icon='anthropic']")).not.toBeNull();
    modelHit.unmount();

    const modelMiss = render(<ModelVendorIcon modelID="my-local-model-v1" size={16} />);
    expect(modelMiss.container.querySelector("svg[data-vendor-icon]")).toBeNull();
    const modelFallbackSvg = modelMiss.container.querySelector("svg[data-vendor-fallback='model']");
    expect(modelFallbackSvg).not.toBeNull();
    expect(modelFallbackSvg?.classList.contains("lucide-sparkles")).toBe(true);
    expect(modelFallbackSvg?.classList.contains("lucide-server")).toBe(false);
    modelMiss.unmount();

    const gptqMiss = render(<ModelVendorIcon modelID="my-local-model-GPTQ" size={16} />);
    expect(gptqMiss.container.querySelector("svg[data-vendor-icon]")).toBeNull();
    const gptqFallbackSvg = gptqMiss.container.querySelector("svg[data-vendor-fallback='model']");
    expect(gptqFallbackSvg).not.toBeNull();
    expect(gptqFallbackSvg?.classList.contains("lucide-sparkles")).toBe(true);
    expect(gptqFallbackSvg?.classList.contains("lucide-server")).toBe(false);
    gptqMiss.unmount();

    const providerHit = render(<ProviderVendorIcon presetID="openrouter" size={18} />);
    expect(providerHit.container.querySelector("svg[data-vendor-icon='openrouter']")).not.toBeNull();
    providerHit.unmount();

    const providerMiss = render(<ProviderVendorIcon presetID="my-custom-relay" baseURL="https://relay.example.test/v1" size={16} />);
    expect(providerMiss.container.querySelector("svg[data-vendor-icon]")).toBeNull();
    const providerFallbackSvg = providerMiss.container.querySelector("svg[data-vendor-fallback='provider']");
    expect(providerFallbackSvg).not.toBeNull();
    expect(providerFallbackSvg?.classList.contains("lucide-server")).toBe(true);
    expect(providerFallbackSvg?.classList.contains("lucide-sparkles")).toBe(false);
    providerMiss.unmount();
  });
});
