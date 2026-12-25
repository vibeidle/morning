// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const eslint = new ESLint({ cwd: fileURLToPath(new URL("../..", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });
const ruleId = "morning/no-string-placeholder-replacement";

async function lint(source: string, filePath = "web/src/locales/locale-state.ts") {
  const [result] = await eslint.lintText(source, { filePath });
  return result.messages;
}

it("reports string replacements for named slots and points to formatMessage", async () => {
  const messages = await lint([
    'const name = "$&";',
    '"Delete {name}?".replace("{name}", name);',
    '"{name} · {name}".replaceAll(`{name}`, "Guest");',
    '"Delete {name}?"["replace"]("{name}", String(name));',
  ].join("\n"));
  expect(messages.map(({ ruleId: id, line, message }) => [id, line, message])).toEqual(
    [2, 3, 4].map(line => [ruleId, line, expect.stringContaining("formatMessage")]),
  );
});

it("allows callbacks and replacements that are not named message slots", async () => {
  expect(await lint([
    'const callback = () => "$&";',
    '"Delete {name}?".replace("{name}", callback);',
    '"Delete {name}?".replaceAll("{name}", () => "$&");',
    '"https://example.test".replace("https://", "");',
    '"Hello".replace(/(H)/, "$1");',
  ].join("\n"))).toEqual([]);
});

it("does not apply to the formatter implementation", async () => {
  expect(await lint('"{name}".replace("{name}", "name");', "web/src/locales/format-message.ts")).toEqual([]);
});
