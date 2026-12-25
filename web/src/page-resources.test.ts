// @vitest-environment node
import { fileURLToPath } from "node:url";
import { ESLint } from "eslint";
import { expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 30_000 });

const eslint = new ESLint({ cwd: fileURLToPath(new URL("../..", import.meta.url)), overrideConfigFile: "web/eslint.config.cjs" });
const fixtures = [
  {
    name: "direct page resources",
    setup: 'import * as React from "react"; import { useLayoutEffect as layout } from "react";',
    calls: ["React.useEffect(() => {})", "layout(() => {})", "window.setTimeout(() => {})", 'self["setInterval"](() => {})', "globalThis[`requestAnimationFrame`](() => {})", 'fetch("/")'],
    messages: ["useEffect", "useLayoutEffect", "setTimeout", "setInterval", "requestAnimationFrame", "fetch"],
  },
  {
    name: "quoted React import",
    setup: 'import { "useLayoutEffect" as layout } from "react";',
    calls: ["layout(() => {})"], messages: ["useLayoutEffect"],
  },
  {
    name: "destructured React hooks",
    setup: 'import React, * as Hooks from "react"; const { useEffect: mount } = Hooks, { useLayoutEffect: layout } = React;',
    calls: ["mount(() => {})", "layout(() => {})"], messages: ["useEffect", "useLayoutEffect"],
  },
  {
    name: "direct const browser aliases",
    setup: 'const getFile = window.fetch, delay = setTimeout, frame = globalThis.requestAnimationFrame, repeat = self["setInterval"];',
    calls: ['getFile("/")', "delay(() => {})", "frame(() => {})", "repeat(() => {})"], messages: ["fetch", "setTimeout", "requestAnimationFrame", "setInterval"],
  },
  {
    name: "same-name local functions and objects",
    setup: 'const fetch = () => {}, window = { setTimeout: fetch }, React = { useEffect: fetch }; const { useEffect: mount } = React, delay = window.setTimeout;',
    calls: ["fetch()", "window.setTimeout()", "React.useEffect()", "mount()", "delay()"], messages: [],
  },
];

async function lint({ setup, calls }: typeof fixtures[number], filePath: string) {
  const source = [setup, "export function Page() {", ...calls.map(call => `  ${call};`), "}"].join("\n");
  const [result] = await eslint.lintText(source, { filePath });
  return result.messages.map(({ ruleId, line, messageId }) => [ruleId, line, messageId]);
}

it.each(fixtures)("lints $name at the call site", async fixture => {
  expect(await lint(fixture, "web/src/pages/files.tsx")).toEqual(fixture.messages.map((message, index) => ["morning/page-resources", index + 3, message]));
});

it.each(["web/src/lib/file-upload.ts", "web/src/components/agent-transcript.tsx"])("allows resource owners in %s", async path => {
  for (const fixture of fixtures) expect(await lint(fixture, path)).toEqual([]);
});
