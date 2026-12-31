// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ModelListbox } from "@/components/model-listbox";
import { type AvailableModel } from "@/lib/api";
import { resolveModelSelection } from "@/lib/model-selection";
import { expandAvailableModels } from "@/lib/models";
import { chooseLocale } from "@/locales/locale-state";
import { operationsControlsEnglish } from "@/locales/operations-controls";

vi.hoisted(() => {
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => chooseLocale("en"));
afterEach(() => {
  cleanup();
  chooseLocale("");
});

function makeModel(id: string, name: string): AvailableModel {
  const info = {
    id,
    name,
    kind: "llm" as const,
    contextWindow: 128000,
    maxOutputTokens: 8192,
    thinking: false,
    reasoningLevels: [] as string[],
    fast: false,
    inputModalities: ["text"],
    streaming: true,
    toolCalling: true,
    structuredOutput: true,
    assumed: [],
  };
  return {
    info,
    providers: [{ providerID: "p1", providerName: "Provider One", disabled: false, weight: 1, info }],
  };
}

it("disables macOS auto-capitalization, auto-correct, spellcheck, and autocomplete on the search input", () => {
  const expanded = expandAvailableModels([makeModel("openai/sol-mini", "Sol Mini")]);
  const selection = resolveModelSelection(expanded, "", "first-enabled");

  render(
    <ModelListbox
      open={true}
      listboxID="model-listbox-test"
      ariaLabel="Models"
      selection={selection}
      groupHeaderMode="collapse-short-search"
      onSelect={() => {}}
      onClose={() => {}}
    />,
  );

  const searchInput = screen.getByPlaceholderText(operationsControlsEnglish.searchIdsOrNames);
  expect(searchInput.getAttribute("autocapitalize")).toBe("none");
  expect(searchInput.getAttribute("autocorrect")).toBe("off");
  expect(searchInput.getAttribute("spellcheck")).toBe("false");
  expect(searchInput.getAttribute("autocomplete")).toBe("off");
});
