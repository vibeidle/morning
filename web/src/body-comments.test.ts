// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const lint = new ESLint({ cwd: fileURLToPath(new URL("../..", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });
const fix = "Remove the body comment. Express the behavior in code or a test, or document the contract on its owning declaration.";

it.each([
  "web/src/router.tsx", "plugins/sample/src/sample.ts", "plugins/sample/src/sample.js",
  "web/src/body-comments.test.ts", "web/workspace-checks/sample.spec.ts", "web/e2e/helper.ts", "web/e2e/sample.spec.ts",
  "web/shell-checks/helper.ts", "web/plugin-checks/helper.ts", "web/perf-checks/helper.mjs",
  "plugins/sample/sample.test.js", "plugins/sample/__tests__/sample.spec.ts",
])("reports body comments at their line in %s", async (filePath) => {
  const [result] = await lint.lintText(`/** API */
function example() {
  // workaround
  return () => /* temporary */ ("// data");
}
const method = { run() { work(); /* temporary */ } };
function selection() {
  // Ordinary prose before a local variable.
  const partition = {};
  write(partition); // Trailing statement comment.
  function next() {}
}`, { filePath });
  expect(result.messages.map(({ line, column, message }) => [line, column, message])).toEqual([
    [3, 3, fix], [4, 16, fix], [6, 34, fix], [8, 3, fix], [10, 21, fix],
  ]);
});

it("keeps JSDoc on an object field and a later declarator", async () => {
  const [result] = await lint.lintText(`export function startMethod(writing) {
  const workUnits = {
    /** Includes one unit for a write. */
    total: Number(writing),
  };
  const entries = [],
    /** Maps each sender to its resolved contact. */
    senders = new Map(entries);
  return { workUnits, senders };
}`, { filePath: "plugins/sample/src/fields.js" });
  expect(result.messages.map(({ line, column, message }) => [line, column, message])).toEqual([]);
});

const readBranch = "    function read() { return 1; }\n    return read();";
it.each([
  { label: "before a declaration", body: ` // workaround\n${readBranch}`, expected: [[2, 18, fix]] },
  { label: "before a return", body: " // workaround\n    return 1;", expected: [[2, 18, fix]] },
  { label: "with trailing JSDoc", body: ` /** temporary */\n${readBranch}`, expected: [[2, 18, fix]] },
  { label: "with an own-line declaration doc", body: `\n    // Reads the current value.\n${readBranch}`, expected: [] },
])("checks branch comments $label", async ({ body, expected }) => {
  const [result] = await lint.lintText(`export function choose(enabled) {
  if (enabled) {${body}
  }
}`, { filePath: "plugins/sample/src/fields.js" });
  expect(result.messages.map(({ line, column, message }) => [line, column, message])).toEqual(expected);
});

it("keeps declaration and field docs, directives, annotations and licence headers", async () => {
  const [result] = await lint.lintText(`/* SPDX-License-Identifier: MIT */
/** API */
const example = () => {
  // Local row.
  interface Row {
    // Rounded to whole seconds.
    seconds: number; // Always positive.
  }
  /** Initial duration. */
  const local: Row = { seconds: 1 };
  // eslint-disable-next-line @typescript-eslint/no-explicit-any -- Accepts arbitrary fixture values.
  function read(value: any) { return value; }
  /* @vitest-environment node */
  // @Summary A Swag operation
  return read(local);
};`, { filePath: "plugins/sample/src/sample.ts" });
  expect(result.messages).toEqual([]);
});

it("reports copyright prose in a function and keeps license headers", async () => {
  const [result] = await lint.lintText(`/* Copyright 2026 Morning contributors. */
/* SPDX-License-Identifier: MIT */
export function material(row) {
  // Copyright information travels with the source material.
  return row;
}`, { filePath: "plugins/sample/src/fields.js" });
  expect(result.messages.map(({ line, column, message }) => [line, column, message])).toEqual([[4, 3, fix]]);
});

it.each([
  { condition: "size", expected: [] },
  { condition: "true", expected: [[4, 7, "no-constant-condition"]] },
])("honors inline ESLint configuration for if ($condition)", async ({ condition, expected }) => {
  const [result] = await lint.lintText(`export function byteLength() {
  /* eslint no-constant-condition: "error" */
  let size = 0;
  if (${condition}) return 0;
  return size;
}`, { filePath: "plugins/sample/src/fields.js" });
  expect(result.messages.map(({ line, column, ruleId }) => [line, column, ruleId])).toEqual(expected);
});

it("distinguishes ESLint directives from unsupported comment types and labels", async () => {
  const [result] = await lint.lintText(`export function read() {
  /* global first: readonly */
  /* globals second: readonly */
  /* exported read */
  /* eslint no-debugger: "error" */
  /* eslint-disable no-debugger */
  debugger;
  /* eslint-enable no-debugger */
  // eslint-disable-next-line no-debugger
  debugger;
  debugger; // eslint-disable-line no-debugger
  // eslint-disable no-debugger
  /* globals-extra third */
  return first + second;
}`, { filePath: "plugins/sample/src/fields.js" });
  expect(result.messages.map(({ line, column, message }) => [line, column, message])).toEqual([[12, 3, fix], [13, 3, fix]]);
});

it.each([
  "plugins/sample/src/testdata/sample.test.js", "plugins/sample/src/testdata/sample.js",
  "plugins/sample/src/testdata/sample.spec.ts", "web/src/testdata/sample.test.js",
])("leaves product-root testdata fixtures out of the body-comment rule in %s", async (filePath) => {
  const [result] = await lint.lintText("function example() { /* temporary */ }", { filePath });
  expect(result.messages).toEqual([]);
});

it.each([
  "web/e2e/testdata/example.spec.ts", "web/e2e/testdata/incomplete.ts", "web/shell-checks/nested/testdata/helper.ts",
  "web/workspace-checks/testdata/sample.spec.ts", "plugins/sample/testdata/sample.test.js",
])("skips %s without parsing the fixture as source", async (filePath) => {
  expect(await lint.lintText("export const payload = ;", { filePath, warnIgnored: false })).toHaveLength(0);
});

it("leaves generated sources out of the product rule", async () => {
  const [result] = await lint.lintText("/* @generated */\nconst sample = () => { /* temporary */ };", { filePath: "plugins/sample/src/sample.js" });
  expect(result.messages).toEqual([]);
});
